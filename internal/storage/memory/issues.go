package memory

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/issueid"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

func (e *Engine) CreateIssue(ctx context.Context, in storage.CreateIssueInput) (model.Issue, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.createIssue(in)
}

// createIssue records a new issue and returns it as stored, id minted.
//
// The order of the checks below is contract, not housekeeping: the parent must
// be resolved before the cosmetic prefix is, so that naming a parent that is
// not there reports the missing issue rather than whatever the caller left out
// of a call it was never going to complete.
func (e *Engine) createIssue(in storage.CreateIssueInput) (model.Issue, error) {
	set, err := e.statuses()
	if err != nil {
		return model.Issue{}, err
	}
	title, err := in.Title.Text()
	if err != nil {
		return model.Issue{}, err
	}
	lane, err := in.Lane.Text()
	if err != nil {
		return model.Issue{}, err
	}
	labels, err := model.CanonicalizeLabels(in.Labels)
	if err != nil {
		return model.Issue{}, err
	}
	topic, err := issueid.NormalizeTopicForCreate(in.Topic)
	if err != nil {
		return model.Issue{}, err
	}
	assignee, err := model.NormalizeAssignee(in.Assignee)
	if err != nil {
		return model.Issue{}, err
	}
	// [LAW:dataflow-not-control-flow] The zero value is data meaning
	// "unspecified"; resolving it to the product default here keeps every
	// caller's input flowing through the one construction below.
	issueType := in.IssueType
	if issueType == "" {
		issueType = model.TypeTask
	}
	parentID := in.ParentID.Trim()
	// Containment: a leaf is never created outside an epic, and the parent it
	// names is one. The parent's record answers both its presence and its
	// type in one lookup. [LAW:single-enforcer]
	if err := storage.RejectLeafWithoutParent(issueType, parentID); err != nil {
		return model.Issue{}, err
	}
	if parentID != "" {
		parent, err := e.mustRecord(parentID)
		if err != nil {
			return model.Issue{}, err
		}
		if err := storage.RejectParentThatIsNotAContainer(parentID, parent.issueType); err != nil {
			return model.Issue{}, err
		}
	}
	// The followed-up ticket must exist when the link is written, as the
	// parent must; a dangling follows_up is refused here, never stored.
	// Retained records pass. [LAW:single-enforcer] [LAW:no-silent-failure]
	followsUp := in.FollowsUp.Trim()
	if followsUp != "" {
		if _, err := e.mustRecord(followsUp); err != nil {
			return model.Issue{}, err
		}
	}
	prefix, err := issueid.NormalizeConfiguredPrefix(in.Prefix)
	if err != nil {
		return model.Issue{}, fmt.Errorf("normalize issue prefix: %w", err)
	}
	now := e.stamp(model.FiledUnder([]model.ID{parentID}, e.relations))
	actor := storage.Actor(in.Actor)
	id, err := e.mintID(prefix, topic, title, strings.TrimSpace(in.Description), actor, now, parentID)
	if err != nil {
		return model.Issue{}, err
	}

	rec := &record{
		id:          id,
		title:       title,
		description: strings.TrimSpace(in.Description),
		prompt:      strings.TrimSpace(in.Prompt),
		plan:        strings.TrimSpace(in.Plan),
		issueType:   issueType,
		topic:       topic,
		assignee:    assignee,
		lane:        lane,
		priority:    in.Priority,
		followsUp:   followsUp,
		createdAt:   now,
		updatedAt:   now,
		status:      model.StatusView{Value: set.First(model.CategoryNotStarted)},
		retention:   model.Live{},
	}
	// The create event records the initial status as one field-change row. A
	// container has no status of its own to record, so it records none.
	changes := []model.FieldChange{}
	if !issueType.IsContainer() {
		changes = append(changes, model.FieldChange{Field: "status", From: "", To: string(set.First(model.CategoryNotStarted))})
	}
	// A follow-up's origin is a birth fact no later event can record, so the
	// create event carries it, as the Dolt engine's does. [LAW:nothing-unseen]
	if rec.followsUp != "" {
		changes = append(changes, model.FieldChange{Field: "follows_up", From: "", To: rec.followsUp.Raw()})
	}
	created, err := e.fileEvents(id, []eventSpec{{action: model.ActionCreated, reason: "issue created", actor: actor, changes: changes}}, now)
	if err != nil {
		return model.Issue{}, err
	}
	// Placement runs before the record is committed to e.issues. A failure
	// after the map write would strand the record in e.issues while absent from
	// e.order — findable by GetIssue, hydrated through a missing position, and so
	// reported at a fabricated rank. place reads only e.order, so ordering the
	// two this way removes that state rather than unwinding it.
	// [LAW:polishing-by-subtraction]
	if err := e.place(id, e.filingFrame(parentID), in.Placement); err != nil {
		return model.Issue{}, err
	}
	e.issues[id] = rec
	e.setLabels(id, labels, now, actor)
	if parentID != "" {
		e.relations = append(e.relations, model.Relation{
			SrcID: id, DstID: parentID, Type: model.RelParentChild, CreatedAt: now, CreatedBy: model.Text(actor),
		})
	}
	e.recordEvents(created)

	return e.hydrate(rec, e.snapshot(), set)
}

// place files a newly created issue in the rank order. RankBottom is the zero
// value, so a create that says nothing about placement appends — which is what
// keeps an authored batch in the order its file states it.
//
// The two ends are taken among different populations, and the asymmetry is the
// contract rather than an oversight. The bottom is the whole order's: landing
// after everything that exists is also landing after every frame-mate, so the
// default satisfies the frame-local reading for free, and scoping it would
// drop a first child into the middle of the order instead. The top is the
// frame's: leading the whole order is not leading my siblings, and a child
// filed at slot zero would lead the backlog while claiming only to lead its
// epic. Each edge carries its own population, so the choice is made once, in
// orderEdgeFor, rather than tested again here.
// [LAW:dataflow-not-control-flow]
func (e *Engine) place(id model.ID, f storage.Frame, placement storage.RankPlacement) error {
	// The placement is dispatched before the population is even built, so an
	// unrecognized one is refused the same way whether the workspace is empty or
	// full. [LAW:dataflow-not-control-flow]
	edge, err := orderEdgeFor(placement)
	if err != nil {
		return err
	}
	// The population comes from the edge — the same edge dispatch the rank
	// verbs use, asked about filing instead of moving.
	positions := edge.filingPositions(e, f, id)
	if len(positions) == 0 {
		// A frame holding nothing has no order to lead, so its two ends asked
		// for the same thing and the placement cannot decide the slot. What
		// can is the frame itself: a first child belongs beside the issue that
		// contains it, so it lands immediately after it. Filing it at the end
		// of the whole order instead reads as "last" in every view that sorts
		// a non-epic parent's child by its own position, which is the opposite
		// of what --top asked for. The SQL engine says the same thing in keys:
		// the container's own key is the one an empty frame offers to sit
		// beside. [LAW:one-source-of-truth]
		slot, err := e.slotInsideContainer(f)
		if err != nil {
			return err
		}
		e.insertAt(slot, id)
		return nil
	}
	e.insertAt(edge.positionIn(positions), id)
	return nil
}

// slotInsideContainer is where the first member of a frame goes: immediately
// after the issue that frames it.
//
// The top level has no such issue and needs none: slot zero is the head of the
// order, which is where a first member belongs when nothing contains it. The
// population it is asked about reads empty whenever no LIVE issue resolves to
// the top level — not only in a fresh workspace, since e.order keeps a deleted
// issue's slot forever and only frameMateIndexes filters it out — and zero is
// the right answer in both.
func (e *Engine) slotInsideContainer(f storage.Frame) (int, error) {
	if f == storage.TopLevel {
		return 0, nil
	}
	container := slices.Index(e.order, model.ID(f))
	// A frame names a live issue — filingFrame returns a container only when
	// e.live says so — and every live issue holds a position. A frame missing
	// from the order is those two facts having come apart, which is a
	// resolution bug and is said out loud: appending at the tail instead would
	// file the issue at the bottom of the backlog and call it a placement, the
	// silent clamp insertAt refuses for the same reason.
	// [LAW:no-silent-failure] [LAW:no-defensive-null-guards]
	if container < 0 {
		return 0, fmt.Errorf("frame %s holds no position in the order; an issue cannot be filed inside one that is not there", f)
	}
	return container + 1, nil
}

// mintID names a new issue. Top-level and child ids differ only in the
// namespace they hang under and the population that sets their hash length;
// the minting rule itself is one function in issueid, reached the same way
// from both, so this engine and the Dolt store cannot drift apart on what an
// id is. [LAW:one-type-per-behavior]
func (e *Engine) mintID(prefix, topic, title, description, creator string, createdAt time.Time, parentID model.ID) (model.ID, error) {
	content := issueid.Content{
		Topic:       topic,
		Title:       title,
		Description: description,
		Creator:     creator,
		CreatedAt:   createdAt,
	}
	namespace, population := e.idSpace(prefix, topic, parentID)
	// A purged id is taken for good: other tickets' text, follow-ups and
	// redirects still name it, and a new ticket wearing it would answer for
	// the purged one.
	minted, err := issueid.Mint(namespace, content, population, func(candidate string) (bool, error) {
		_, live := e.issues[model.ID(candidate)]
		purged := slices.ContainsFunc(*model.Purges().In(e.rows), func(p model.Purge) bool { return p.IssueID.Raw() == candidate })
		return live || purged, nil
	})
	return model.ID(minted), err
}

// idSpace resolves which id-space a new issue is minted into and how populated
// that space already is. The population sets a starting hash length and never a
// position: an id derived from a count over the LOCAL rows is a claim about
// every row that exists anywhere, and two disconnected stores holding the same
// rows make that claim identically. [LAW:one-source-of-truth]
func (e *Engine) idSpace(prefix, topic string, parentID model.ID) (issueid.Namespace, int) {
	if parentID == "" {
		return issueid.TopLevelNamespace(prefix, topic), e.topLevelCount()
	}
	return issueid.ChildNamespace(parentID.Raw()), e.childCount(parentID)
}

func (e *Engine) topLevelCount() int {
	count := 0
	for id := range e.issues {
		if !strings.Contains(id.Raw(), ".") {
			count++
		}
	}
	return count
}

// childCount counts the direct children already recorded under parentID.
// Parentage is read from the relation edges, the only place it lives — an id
// prefix scan would also sweep up grandchildren and would take the id shape as
// evidence of structure it does not own. [LAW:one-source-of-truth]
func (e *Engine) childCount(parentID model.ID) int {
	count := 0
	for _, rel := range e.relations {
		if rel.Type == model.RelParentChild && rel.DstID == parentID {
			count++
		}
	}
	return count
}

func (e *Engine) GetIssue(ctx context.Context, id model.ID) (model.Issue, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.getIssue(id)
}

func (e *Engine) getIssue(id model.ID) (model.Issue, error) {
	set, err := e.statuses()
	if err != nil {
		return model.Issue{}, err
	}
	rec, err := e.mustRecord(id)
	if err != nil {
		return model.Issue{}, err
	}
	return e.hydrate(rec, e.snapshot(), set)
}

func (e *Engine) GetIssueDetail(ctx context.Context, id model.ID) (model.IssueDetail, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	set, err := e.statuses()
	if err != nil {
		return model.IssueDetail{}, err
	}

	adjacency, err := e.adjacency(id)
	if err != nil {
		return model.IssueDetail{}, err
	}
	snap := e.snapshot()
	followUps := []model.Issue{}
	for _, rec := range e.issues {
		if rec.followsUp != id {
			continue
		}
		hydrated, err := e.hydrate(rec, snap, set)
		if err != nil {
			return model.IssueDetail{}, err
		}
		followUps = append(followUps, hydrated)
	}
	e.rankAncestry(snap).Sort(followUps)
	return adjacency.Detail(model.Comments().Of(e.rows, id), e.eventsFor(id), model.PlanReviews().Of(e.rows, id), followUps), nil
}

func (e *Engine) GetIssueAdjacency(ctx context.Context, id model.ID) (storage.IssueAdjacency, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.adjacency(id)
}

func (e *Engine) adjacency(id model.ID) (storage.IssueAdjacency, error) {
	set, err := e.statuses()
	if err != nil {
		return storage.IssueAdjacency{}, err
	}
	issue, err := e.getIssue(id)
	if err != nil {
		return storage.IssueAdjacency{}, err
	}
	snap := e.snapshot()
	ancestry := e.rankAncestry(snap)
	relations := e.incidentRelations(id)
	structural, err := e.bucketRelations(id, relations, snap, set, ancestry)
	if err != nil {
		return storage.IssueAdjacency{}, err
	}
	structural.Issue = issue
	related, err := e.relatedIssues(id, relations, snap, set, ancestry)
	if err != nil {
		return storage.IssueAdjacency{}, err
	}
	// Siblings are the parent's other children — derived from the same
	// rank-ordered child set every other consumer reads, minus self, so an
	// only child yields the empty group rather than a special case.
	siblings := []model.Issue{}
	if structural.Parent != nil {
		children, err := e.hydrateAll(e.childRecords(structural.Parent.ID, snap), snap, set)
		if err != nil {
			return storage.IssueAdjacency{}, err
		}
		for _, child := range children {
			if child.ID != id {
				siblings = append(siblings, child)
			}
		}
	}
	// The redirect target hydrates from the issue's own close payload, never
	// from the relations graph: a related-to edge means exactly one thing
	// (a manual peer link), so the two render as two facts.
	var redirectTarget *model.Issue
	if target := issue.RedirectTargetValue(); target != nil {
		if rec, ok := e.issues[model.ID(*target)]; ok {
			hydrated, err := e.hydrate(rec, snap, set)
			if err != nil {
				return storage.IssueAdjacency{}, err
			}
			redirectTarget = &hydrated
		}
	}
	// The followed-up ticket hydrates from the record, never from the graph;
	// one whose record is gone hydrates as absent. [LAW:one-source-of-truth]
	var followsUp *model.Issue
	if rec, ok := e.issues[issue.FollowsUp]; ok {
		hydrated, err := e.hydrate(rec, snap, set)
		if err != nil {
			return storage.IssueAdjacency{}, err
		}
		followsUp = &hydrated
	}
	return storage.IssueAdjacency{
		IssueRelations: structural,
		Relations:      relations,
		Siblings:       siblings,
		Related:        related,
		RedirectTarget: redirectTarget,
		FollowsUp:      followsUp,
	}, nil
}

func (e *Engine) ListTopics(ctx context.Context) ([]string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	seen := map[string]struct{}{}
	topics := []string{}
	for _, rec := range e.issues {
		// Deletion takes an issue's topic out of the vocabulary with it;
		// archival does not, because archived work is still work that was
		// filed under that topic.
		if _, gone := rec.retention.(model.Deleted); gone || rec.topic == "" {
			continue
		}
		if _, dup := seen[rec.topic]; dup {
			continue
		}
		seen[rec.topic] = struct{}{}
		topics = append(topics, rec.topic)
	}
	slices.Sort(topics)
	return topics, nil
}

// ListAllEvents returns the whole history, oldest first, ties broken by event
// id — the contract's ordering, on storage.IssueReader.ListAllEvents.
//
// Each issue's run already holds true recording order, which is a BETTER
// answer, and it is deliberately not the one given. A same-tick tie is exactly
// where the two engines would otherwise part company, and the differential
// oracle compares whole event lists: an engine that is right where the other
// is arbitrary reads as divergence, and the campaign would spend the signal it
// needs for real faults on a known, catalogued one. Happens-before ordering
// arrives with the event store's Lamport positions, for both engines at once.
func (e *Engine) ListAllEvents(ctx context.Context) ([]model.IssueEvent, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.allEvents(), nil
}

// allEvents is the whole history in model.EventOrdering, for callers already
// holding e.mu.
func (e *Engine) allEvents() []model.IssueEvent {
	return model.Events().All(e.rows)
}

// ListEvents is eventsFor behind the lock, for callers outside the engine.
// Callers already holding e.mu — the apply path — use eventsFor directly.
func (e *Engine) ListEvents(ctx context.Context, issueID model.ID) ([]model.IssueEvent, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.eventsFor(issueID), nil
}

// ListIssueIdentities reads every record's id and topic, retention ignored.
func (e *Engine) ListIssueIdentities(ctx context.Context) ([]storage.IssueIdentity, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	identities := make([]storage.IssueIdentity, 0, len(e.issues))
	for _, rec := range e.issues {
		identities = append(identities, storage.IssueIdentity{ID: rec.id, Topic: rec.topic})
	}
	slices.SortFunc(identities, func(a, b storage.IssueIdentity) int { return cmp.Compare(a.ID, b.ID) })
	return identities, nil
}

// LocalIssueCount reports how many issues this store holds — the adopt-safety
// signal, so it counts what would be lost rather than what is in the flow.
func (e *Engine) LocalIssueCount(ctx context.Context) (int64, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return int64(len(e.issues)), nil
}

// eventsFor is one issue's history in model.EventOrdering, a copy a caller
// can keep: the declaration orders every read of history, so ListAllEvents
// and a single issue's cannot drift. [LAW:single-enforcer]
func (e *Engine) eventsFor(issueID model.ID) []model.IssueEvent {
	return model.Events().Of(e.rows, issueID)
}
