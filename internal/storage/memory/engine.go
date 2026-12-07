package memory

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// Engine satisfies the whole storage contract and nothing beside it. The
// assertion is the claim: a contract method added or a signature moved stops
// this engine compiling, rather than surfacing as a failure in whichever test
// run happened to exercise it. [LAW:types-are-the-program]
var _ storage.Store = (*Engine)(nil)

// Engine is one in-memory store. It owns every byte of its state and hands
// none of it out: each read composes a fresh model value, so a caller holding
// an issue it read earlier cannot reach back through it and mutate the
// engine. [LAW:no-shared-mutable-globals]
//
// The mutex makes the engine safe to share the way the Dolt store is safe to
// share, and the discipline that keeps it honest is structural: every exported
// method locks and immediately delegates to an unexported one, and no
// unexported method ever locks. That is what lets BulkApply drive CreateIssue
// and Apply for a whole batch under one hold without deadlocking on itself.
type Engine struct {
	mu sync.Mutex

	// workspaceID scopes the attribution stamp. It is taken at construction
	// because a stream token with no workspace to scope it is a half-fact
	// model.NewAttribution refuses to carry.
	workspaceID string
	attribution model.Attribution

	// observers hear every change that lands, through notify; see
	// storage.ChangeObserver.
	observers []func(storage.Change, model.Issue)
	// hearing is the queue of changes a running batch owes its observers, nil
	// outside a batch.
	hearing *[]heardChange

	// clock is where this engine learns the instant it stamps a write with.
	// It is taken at construction rather than read from the write path, so a
	// caller that needs two issues whose timestamps no real clock would hand
	// out in that order can say so. [LAW:effects-at-boundaries]
	clock storage.Clock
	// stamps turns a clock reading into the instant a write stamps, held past
	// the history the write was planned against, and counts each hold.
	stamps storage.StampTally

	// records is the record collections this engine holds, the registry its
	// state's rows are built, cloned, cut and exported by.
	records model.Registry

	// state is everything the engine stores, as one value, so a batch can
	// take it whole and put it back whole. [LAW:one-source-of-truth]
	state
}

// state is the engine's stored data: every row, edge and event it holds. It is
// one value so the copy a batch restores on refusal is taken where the fields
// are declared, and a field added here is a field clone must copy, beside it.
type state struct {
	issues map[model.ID]*record

	// order is THE total rank order, top first. Issue.Rank is rendered from a
	// position in this slice at read time and stored nowhere, so a rank value
	// that contradicts the order it claims to encode is unrepresentable —
	// which is also why nothing here needs the inversion repair the Dolt
	// engine offers as a capability. [LAW:one-source-of-truth]
	order []model.ID

	// relations is the edge table, in the order it was written; a read
	// orders it by storage.RelationOrdering. Write order is not instant
	// order: a row merged in from another store can carry an instant earlier
	// than rows already held.
	relations []model.Relation

	// labels are keyed by issue and kept sorted by name, because the sorted
	// set is what every label read returns and re-sorting on each read would
	// be deriving the same fact twice.
	labels map[model.ID][]model.Label

	// rows is every declared record collection's rows: comments, history,
	// plan reviews and purge records. An owned collection's rows are kept by
	// issue, so one issue's history — the read the status path makes on every
	// transition — costs that issue's events, as the Dolt engine's indexed
	// query does, rather than a scan of the whole store's. A purged ticket
	// holds no row anywhere in the state, and its id is never minted again.
	rows model.RecordSet
}

// clone is a deep copy of s: no map, slice or record it holds is shared with
// s, so writes to either never reach the other. A batch restores it on
// refusal, which is what makes a refused batch write nothing. records is the
// registry s's rows were built by.
func (s state) clone(records model.Registry) state {
	issues := make(map[model.ID]*record, len(s.issues))
	for id, rec := range s.issues {
		copied := *rec
		issues[id] = &copied
	}
	return state{
		issues:    issues,
		order:     slices.Clone(s.order),
		relations: slices.Clone(s.relations),
		labels:    cloneRuns(s.labels),
		rows:      records.CloneSet(s.rows),
	}
}

// cloneRuns copies a map of per-issue runs, each run its own slice.
func cloneRuns[T any](runs map[model.ID][]T) map[model.ID][]T {
	copied := make(map[model.ID][]T, len(runs))
	for id, run := range runs {
		copied[id] = slices.Clone(run)
	}
	return copied
}

// withBatch runs fn as one batch: on fn's error the engine's state is put back
// as it was before fn ran, so a refused batch writes nothing, whatever wrote
// before the refusal, returns the zero result, and the changes it made are
// heard only once it lands. fn builds the batch's result in place. The caller
// holds e.mu. [LAW:single-enforcer] the one owner of a batch's atomicity in
// this engine, and of what a refused batch returns.
func withBatch[R any](e *Engine, fn func(result *R) error) (R, error) {
	saved := e.state.clone(e.records)
	var heard []heardChange
	e.hearing = &heard
	var result R
	err := fn(&result)
	e.hearing = nil
	if err != nil {
		e.state = saved
		var zero R
		return zero, err
	}
	for _, h := range heard {
		e.notify(h.change, h.issue)
	}
	return result, nil
}

// record is one stored issue: what an engine must keep to answer with a
// model.Issue, and nothing more.
//
// Rank is absent on purpose. Position lives in Engine.order, and a rank string
// beside it would be a second representation of one fact — the exact
// divergence the Dolt engine's FixRankInversions exists to repair.
// [LAW:one-source-of-truth]
type record struct {
	id          model.ID
	title       string
	description string
	prompt      string
	plan        string
	issueType   model.IssueType
	topic       string
	assignee    string
	lane        string
	priority    model.Priority
	// followsUp is the ticket this one was filed as a follow-up of, or "". A
	// birth fact: createIssue writes it and writeIssue never touches it.
	followsUp model.ID
	createdAt time.Time
	updatedAt time.Time

	// status is the leaf status view. A container's state derives from its
	// children, so its view stays zero and hydration never reads it — the same
	// place Dolt writes a NULL status column.
	status    model.StatusView
	retention model.Retention
}

// New mints an empty engine whose work is attributed under workspaceID.
//
// The workspace id is required rather than defaulted: attribution is a
// complete pair or nothing, so an engine built without one could only ever
// record unattributed events, and it would do so silently — a store that
// looks like it is stamping and is not. [LAW:parse-dont-validate] The check is
// here, at the one place an Engine comes into existence, so no method below
// asks again.
func New(workspaceID string, clock storage.Clock) (*Engine, error) {
	id := strings.TrimSpace(workspaceID)
	if id == "" {
		return nil, errors.New("workspace id is required")
	}
	// An engine with no clock could not stamp anything, so the absence is
	// refused here rather than surviving to the first write as a nil call.
	// [LAW:parse-dont-validate] construction is the boundary; nothing below
	// re-asks.
	if clock == nil {
		return nil, errors.New("clock is required")
	}
	records := model.Declared()
	return &Engine{
		workspaceID: id,
		clock:       clock,
		records:     records,
		state: state{
			issues: map[model.ID]*record{},
			labels: map[model.ID][]model.Label{},
			rows:   records.NewSet(),
		},
	}, nil
}

// AttributeTo names the checkout whose work this engine records from here on.
// An empty token leaves it unattributed rather than half-attributed, which is
// model.NewAttribution's contract and why this takes no presence flag.
func (e *Engine) AttributeTo(streamToken string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.attribution = model.NewAttribution(streamToken, e.workspaceID)
}

// StampCorrections is the account of every stamp this engine handed out
// that history held back from its clock.
func (e *Engine) StampCorrections() storage.StampCorrections {
	return e.stamps.StampCorrections()
}

// StrandedWritesCommits is the account StrandedWritesReporter asks for: this
// engine holds no working set, so it strands nothing and never looks.
func (e *Engine) StrandedWritesCommits() ([]storage.StrandedWritesCommit, bool) {
	return nil, false
}

// ScratchDeletes is the account ScratchDeleteReporter asks for: this engine
// has no branches, so it makes no scratch and never looks.
func (e *Engine) ScratchDeletes() ([]storage.ScratchDelete, bool) {
	return nil, false
}

// stamp is the instant a write planned against family's history takes.
func (e *Engine) stamp(family map[model.ID]bool) time.Time {
	return e.stamps.Stamp(e.clock, e.newestIn(family))
}

// newestIn is the newest instant in the history of the issues of family.
func (e *Engine) newestIn(family map[model.ID]bool) time.Time {
	var seen []model.IssueEvent
	for id := range family {
		seen = append(seen, model.Events().In(e.rows)[id]...)
	}
	return model.NewestInstant(seen)
}

// ObserveChanges adds observe to the observers notify calls, once for every
// change this engine makes to an issue: Apply's, and a landed BulkApply's
// updates.
func (e *Engine) ObserveChanges(observe func(storage.Change, model.Issue)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.observers = append(e.observers, observe)
}

// Close releases what the engine holds, which is nothing: its state is Go
// memory the garbage collector owns. It is in the contract because a caller
// must be able to hand any engine back without knowing what it was.
func (e *Engine) Close() error { return nil }

// --- state access ---------------------------------------------------------

// mustRecord returns the stored issue or the contract's absence error. It is
// the one place "you named an issue that isn't here" is decided, so no caller
// below re-checks the map. [LAW:single-enforcer]
func (e *Engine) mustRecord(id model.ID) (*record, error) {
	rec, ok := e.issues[id]
	if !ok {
		return nil, storage.NotFoundError{Entity: "issue", ID: id}
	}
	return rec, nil
}

// snapshot is what every hydration in one read derives from the whole store:
// the rank order as an id → index lookup, and each child's parent
// (parentByChild). One read builds it once and hands it down, so hydrating N
// issues climbs N chains over one parent map rather than rebuilding it per
// issue.
//
// It is derived on every read rather than maintained beside the slice: a
// cached index is a second representation of the order that every mutation
// site would have to remember to keep true. [LAW:one-source-of-truth]
type snapshot struct {
	position map[model.ID]int
	parent   map[model.ID]model.ID
}

func (e *Engine) snapshot() snapshot {
	position := make(map[model.ID]int, len(e.order))
	for i, id := range e.order {
		position[id] = i
	}
	return snapshot{position: position, parent: e.parentByChild()}
}

// rankAt renders a position as the issue's Rank. Any encoding whose ascending
// string order matches the engine's order satisfies the contract — the suite
// observes rank only through the order of an unsorted listing — and a
// zero-padded position is the one encoding that cannot drift from the order it
// describes. The width is fixed so the comparison stays lexicographic.
func rankAt(index int) string { return fmt.Sprintf("%09d", index) }

// --- hydration ------------------------------------------------------------

// hydrate composes the model.Issue a caller sees from a stored record. Every
// derived fact — rank, labels, a container's state — is computed here and
// stored nowhere, so a read is the record plus its derivations and never a
// snapshot that could have gone stale.
func (e *Engine) hydrate(rec *record, snap snapshot, set model.StatusSet) (model.Issue, error) {
	issue := model.Issue{
		ID:          rec.id,
		Title:       model.Text(rec.title),
		Description: rec.description,
		Prompt:      rec.prompt,
		Plan:        rec.plan,
		Priority:    rec.priority,
		IssueType:   rec.issueType,
		Topic:       model.Text(rec.topic),
		Assignee:    model.Text(rec.assignee),
		Rank:        rankAt(snap.position[rec.id]),
		Lane:        model.Text(rec.lane),
		Labels:      model.Texts(e.labelNames(rec.id)),
		FollowsUp:   rec.followsUp,
		CreatedAt:   rec.createdAt,
		UpdatedAt:   rec.updatedAt,
	}
	epics, err := e.epicsAbove(rec.id, snap.parent)
	if err != nil {
		return model.Issue{}, err
	}
	issue.Inherited = model.InheritedLabels(epics, func(epic model.ID) []model.Text { return model.Texts(e.labelNames(epic)) })
	issue.SetRetention(rec.retention)
	children, err := e.lifecycleChildren(rec, snap, set)
	if err != nil {
		return model.Issue{}, err
	}
	return model.HydrateRow(issue, rec.status, children, set)
}

// hydrateAll composes the issues for a list of records, preserving input
// order.
func (e *Engine) hydrateAll(recs []*record, snap snapshot, set model.StatusSet) ([]model.Issue, error) {
	out := make([]model.Issue, 0, len(recs))
	for _, rec := range recs {
		issue, err := e.hydrate(rec, snap, set)
		if err != nil {
			return nil, err
		}
		out = append(out, issue)
	}
	return out, nil
}

// lifecycleChildren returns the children whose lifecycles compose a
// container's state, rank-ordered. A leaf has none — its state is its own
// primitive — so it always returns an empty set rather than a case that skips
// the call. [LAW:dataflow-not-control-flow]
func (e *Engine) lifecycleChildren(rec *record, snap snapshot, set model.StatusSet) ([]model.Issue, error) {
	if !rec.issueType.IsContainer() {
		return nil, nil
	}
	kids := make([]*record, 0)
	for _, child := range e.childRecords(rec.id, snap) {
		if visibleUnder(rec.retention, child.retention) {
			kids = append(kids, child)
		}
	}
	return e.hydrateAll(kids, snap, set)
}

// visibleUnder decides whether a child counts toward its container's derived
// state. A live container shows only live children, so archiving a child
// removes it from the epic's progress; a container that is itself out of the
// flow keeps its whole child set, so an archived epic's state stays the state
// it had when it left rather than collapsing to an empty container's open.
func visibleUnder(parent, child model.Retention) bool {
	return model.Frozen(parent) || !model.Frozen(child)
}

// childRecords returns the parent-child children of parentID in rank order.
func (e *Engine) childRecords(parentID model.ID, snap snapshot) []*record {
	out := make([]*record, 0)
	for _, rel := range e.relations {
		if rel.Type != model.RelParentChild || rel.DstID != parentID {
			continue
		}
		if child, ok := e.issues[rel.SrcID]; ok {
			out = append(out, child)
		}
	}
	slices.SortStableFunc(out, func(a, b *record) int { return snap.position[a.id] - snap.position[b.id] })
	return out
}

// epicsAbove is storage.EpicsAbove over this engine's parent edges, each
// parent the one parentByChild names (parents), whatever its retention.
func (e *Engine) epicsAbove(issueID model.ID, parents map[model.ID]model.ID) ([]model.ID, error) {
	return storage.EpicsAbove(issueID, func(child model.ID) (storage.Parent, bool) {
		parent, ok := parents[child]
		rec, present := e.issues[parent]
		return storage.Parent{ID: parent, Container: present && rec.issueType.IsContainer()}, ok && present
	})
}

// labelNames returns an issue's label set, sorted by name.
func (e *Engine) labelNames(issueID model.ID) []string {
	rows := e.labels[issueID]
	names := make([]string, 0, len(rows))
	for _, row := range rows {
		names = append(names, row.Name)
	}
	return names
}

// --- history --------------------------------------------------------------

// eventSpec is a mutation's account of itself: what verb was applied, why, by
// whom, and which fields actually moved. It carries no id, timestamp, or
// attribution, because those belong to the recording rather than to the
// mutation — fileEvents stamps them at the single point below.
type eventSpec struct {
	action  string
	reason  string
	actor   string
	changes []model.FieldChange
}

// fileEvents is every event a mutation owes, in the order it owes them, each
// filed through the events declaration. A mutation files its events before it
// touches anything, so an event the declaration refuses refuses the mutation
// whole. A mutation that moved nothing owes none, which is how a pure no-op
// leaves the history untouched without anybody testing for it.
//
// Attribution is read off the engine here rather than passed in, so "every
// work mutation carries its checkout's attribution pair" is a property of this
// write path and not an obligation on every call site that could be forgotten
// at one of them. [LAW:single-enforcer]
func (e *Engine) fileEvents(issueID model.ID, specs []eventSpec, now time.Time) ([]model.Filed[model.IssueEvent], error) {
	filed := make([]model.Filed[model.IssueEvent], 0, len(specs))
	for _, spec := range specs {
		event, err := model.Events().File(model.IssueEvent{
			ID:          storage.NewEventID(),
			IssueID:     issueID,
			Action:      strings.TrimSpace(spec.action),
			Reason:      model.Text(strings.TrimSpace(spec.reason)),
			Actor:       model.Text(storage.Actor(spec.actor)),
			CreatedAt:   now,
			Attribution: e.attribution,
			Changes:     spec.changes,
		})
		if err != nil {
			return nil, err
		}
		filed = append(filed, event)
	}
	return filed, nil
}

// recordEvents is the one place history is written.
func (e *Engine) recordEvents(events []model.Filed[model.IssueEvent]) {
	for _, event := range events {
		model.Events().Add(e.rows, event)
	}
}

// statuses is the status set the config in force puts in force, read once per
// operation: a ticket's category is that set's to say. Called with e.mu held.
func (e *Engine) statuses() (model.StatusSet, error) {
	held, err := model.InForce(*model.ConfigApplies().In(e.rows))
	if err != nil {
		return model.StatusSet{}, err
	}
	return held.Statuses()
}
