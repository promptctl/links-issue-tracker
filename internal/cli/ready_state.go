package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/annotation"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// newBlockingLabelAnnotator returns an annotator that emits one annotation per
// reserved blocking label the issue carries, with the label as its message, in
// declaration order. The label is a neutral fact on the issue; the kind's
// registered role is what makes it block, and ClassifyReadiness is where that
// role is interpreted.
// [LAW:one-source-of-truth] Which labels are reserved, and which kind each
// raises, is read off the kinds' declared Blockers.
// [LAW:dataflow-not-control-flow] The annotator runs unconditionally for
// every issue; carrying none of the labels produces a nil slice (Annotate
// normalizes to an empty slice at the row level), not a skipped operation.
func newBlockingLabelAnnotator() annotation.Annotator {
	return func(_ context.Context, issue model.Issue) ([]annotation.Annotation, error) {
		var out []annotation.Annotation
		for _, kind := range annotation.Kinds() {
			by, _ := kind.Blocker()
			reserved, ok := by.(annotation.ReservedLabel)
			if ok && slices.Contains(issue.Labels, model.Text(reserved.Label)) {
				out = append(out, annotation.Annotation{Kind: kind, Message: reserved.Label})
			}
		}
		return out, nil
	}
}

// orphanedThreshold is the quiet window after which an active issue
// is flagged as orphaned. Both `lit backlog`'s in-progress rows and `lit
// orphaned` read from this single value, so the two surfaces agree on when a
// row has gone quiet. They differ in one deliberate respect: the backlog
// prints a claim line beneath each row and withdraws the word where that
// line names a live holder (inProgressSuffix), while `lit orphaned` reads
// the row's clock alone and describes the row, not its lane.
// [LAW:one-source-of-truth] Single threshold for orphan detection.
const orphanedThreshold = 6 * time.Hour

// newFieldAnnotator validates requiredFields against the fields a ready
// policy can require (model.RequirableWireFields), then returns an annotator
// that checks those fields on each issue.
// [LAW:one-source-of-truth] The wire struct behind Issue.MarshalJSON is the
// ready-field schema. Issue's struct fields are the in-memory shape and
// diverge from the wire (status, closed_at, resolution, and the retention pair
// exist only on the wire), so validation and the check read the set
// serialization writes, and the two cannot drift.
func newFieldAnnotator(requiredFields []string) (annotation.Annotator, error) {
	// [LAW:dataflow-not-control-flow] exception: with no required fields there is
	// nothing to check, so skip the per-issue JSON marshal (issueFieldValues)
	// entirely and return a no-op annotator. Output is identical — the general
	// closure below returns nil for an empty policy anyway — so this is a pure
	// efficiency short-circuit for the common case (no required_fields configured,
	// and every store the cross-project rollup opens with a nil policy), and it
	// drops the speculative marshal error path that could turn a clean read into
	// an error.
	if len(requiredFields) == 0 {
		return func(context.Context, model.Issue) ([]annotation.Annotation, error) {
			return nil, nil
		}, nil
	}
	requirable := model.RequirableWireFields()
	for _, field := range requiredFields {
		if _, ok := requirable[field]; !ok {
			return nil, model.ValidationError{Message: fmt.Sprintf("required field %q does not exist on issue", field)}
		}
	}
	return func(_ context.Context, issue model.Issue) ([]annotation.Annotation, error) {
		fields, err := issueFieldValues(issue)
		if err != nil {
			return nil, err
		}
		var annotations []annotation.Annotation
		for _, field := range requiredFields {
			held := slices.ContainsFunc(requirable[field], func(name string) bool { return isRequiredFieldSet(fields[name]) })
			if issue.HoldsWireField(field) && !held {
				annotations = append(annotations, annotation.Annotation{
					Kind:    annotation.MissingField,
					Message: field,
				})
			}
		}
		return annotations, nil
	}, nil
}

// fetchIssueRelations batch-loads the structural relations for every listed
// issue, at the cost GetRelationsByIDs states.
// [LAW:single-enforcer] One pre-pass is the single source of per-row relation
// data for the ready pipeline; both annotation and enrichment read from it.
// [LAW:one-source-of-truth] Uses the same store accessor the epic view does, so
// "an issue's open blockers / parent epic" has one definition across consumers.
// [LAW:dataflow-not-control-flow] The fetch is unconditional and happens once;
// downstream stages are pure map lookups over the result.
func fetchIssueRelations(ctx context.Context, st storage.Store, issues []model.Issue) (map[model.ID]storage.IssueRelations, error) {
	ids := make([]model.ID, len(issues))
	for i, issue := range issues {
		ids[i] = issue.ID
	}
	relations, err := st.GetRelationsByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	// GetRelationsByIDs omits subjects that don't exist; the ready pipeline
	// requires every workable issue to resolve, so a hole is a NotFound, not a
	// silent zero-value row.
	// [LAW:no-defensive-null-guards] Fail loudly at the store boundary.
	for _, issue := range issues {
		if _, ok := relations[issue.ID]; !ok {
			return nil, storage.NotFoundError{Entity: "issue", ID: issue.ID}
		}
	}
	return relations, nil
}

// issueRelationsOf reads one issue's relations. GetRelationsByIDs omits subjects
// that don't exist; a caller naming one issue means it to resolve, so its
// absence is a NotFound, not a zero-value render.
// [LAW:no-defensive-null-guards] This fails loudly at the store boundary rather
// than skipping silently.
func issueRelationsOf(ctx context.Context, st storage.Store, id model.ID) (storage.IssueRelations, error) {
	relations, err := st.GetRelationsByIDs(ctx, []model.ID{id})
	if err != nil {
		return storage.IssueRelations{}, err
	}
	rel, ok := relations[id]
	if !ok {
		return storage.IssueRelations{}, storage.NotFoundError{Entity: "issue", ID: id}
	}
	return rel, nil
}

// newRankInversionAnnotator flags each open dependency of an issue that is
// ranked below it. The annotator is pure: it reads from the shared relations
// map rather than fetching from the store, so fetch cost is paid once
// upstream in fetchIssueRelations.
//
// An inversion is rank hygiene, not a reason the issue is blocked, so it is
// not among the blocking annotators an epic is judged by (annotateIssues):
// judging an epic never asks the question, and never makes the whole-store
// read that answers it.
func newRankInversionAnnotator(details map[model.ID]storage.IssueRelations, dependencyOrder func() (storage.DependencyOrder, error)) annotation.Annotator {
	// [LAW:dataflow-not-control-flow] The question is asked of every open
	// direct dependency, and dependencyOrder answers it from one whole-store
	// read made on the first ask (dependencyOrderOnce), so a pass that meets
	// none reads nothing.
	return func(_ context.Context, issue model.Issue) ([]annotation.Annotation, error) {
		var annotations []annotation.Annotation
		for _, dep := range openDependencies(details[issue.ID]) {
			dependencies, err := dependencyOrder()
			if err != nil {
				return nil, err
			}
			if dependencies.Inverted(issue, dep) {
				annotations = append(annotations, annotation.Annotation{
					Kind:    annotation.RankInversion,
					Message: dep.ID.Raw(),
				})
			}
		}
		return annotations, nil
	}
}

// prerequisite is one open ticket an issue waits on for itself, and the kind
// of blocking reason it raises.
type prerequisite struct {
	kind   annotation.Kind
	ticket model.ID
}

// prerequisitesOf is the open tickets rel's issue waits on for itself: its
// unfinished blockers (openDependencies) and the one earlier lane-mate ahead
// of it (lanePrerequisites).
// [LAW:one-source-of-truth] The one list of an issue's own prerequisites:
// newPrerequisiteAnnotator raises it on every issue, an epic among them, and
// an epic's gates — the blockers settleWaits settles before it passes them
// down — are it, so the reasons an epic passes down and the gates settled for
// them cannot name different tickets.
func prerequisitesOf(rel storage.IssueRelations, pending map[model.ID][]model.Issue) []prerequisite {
	var out []prerequisite
	for _, dep := range openDependencies(rel) {
		out = append(out, prerequisite{kind: annotation.OpenDependency, ticket: dep.ID})
	}
	for _, sib := range lanePrerequisites(pending[model.LaneOf(rel.Issue, rel.Parent).Epic()], rel.Issue) {
		out = append(out, prerequisite{kind: annotation.EarlierSiblingPending, ticket: sib.ID})
	}
	return out
}

// newPrerequisiteAnnotator raises each of an issue's own prerequisites
// (prerequisitesOf) as a blocking annotation naming its ticket.
// [LAW:one-type-per-behavior] "explicit dep unfinished" and "earlier same-lane
// sibling unfinished" are the same blocking fact behind the same enforcer,
// ClassifyReadiness, so they gate membership in ready/queue/next alike.
func newPrerequisiteAnnotator(details map[model.ID]storage.IssueRelations, pending map[model.ID][]model.Issue) annotation.Annotator {
	return func(_ context.Context, issue model.Issue) ([]annotation.Annotation, error) {
		var out []annotation.Annotation
		for _, p := range prerequisitesOf(details[issue.ID], pending) {
			out = append(out, annotation.Annotation{Kind: p.kind, Message: p.ticket.Raw()})
		}
		return out, nil
	}
}

// openDependencies is the unfinished tickets rel's own blocked-by edges point
// at, sorted by id for stable annotation order.
// [LAW:one-source-of-truth] InPlay is the one definition of "unfinished", and
// it reads both axes. State() != StateClosed consults the status sum alone, so
// a soft-deleted dependency would keep blocking while every transition that
// could discharge it (close/open/start all refuse a frozen issue) is
// unreachable: a dependent blocked forever by a blocker no listing shows. Read
// and write must agree on retention.
func openDependencies(rel storage.IssueRelations) []model.Issue {
	var open []model.Issue
	for _, dep := range rel.BlockedBy {
		if dep.InPlay() {
			open = append(open, dep)
		}
	}
	sort.Slice(open, func(i, j int) bool { return open[i].ID < open[j].ID })
	return open
}

// newEpicBlockAnnotator raises on an issue every reason an epic above it is
// blocked for, as the same kind with Via naming the epic: the one rule
// "what blocks an epic blocks everything under it". Each epic is judged by
// blocking, the annotators that judge whether the issue itself is blocked, so
// no blocking kind can hold an epic back without holding back what it holds.
//
// A reason that is another ticket — a dependency of the epic, its earlier
// lane-mate — does not hold back an issue that ticket itself waits on
// (heldAncestry): holding it would leave the two waiting on each other. Every
// epic above names its own reasons, so one reason two epics hold is raised
// twice, each naming the epic it clears on.
// [LAW:single-enforcer] [LAW:one-type-per-behavior]
//
// Each epic is judged once per pass, however many issues sit under it: its own
// reasons do not depend on which issue asks.
func newEpicBlockAnnotator(details map[model.ID]storage.IssueRelations, held heldAncestry, blocking []annotation.Annotator) annotation.Annotator {
	judged := map[model.ID][]BlockingReason{}
	reasonsOf := func(ctx context.Context, epic model.ID) ([]BlockingReason, error) {
		if reasons, ok := judged[epic]; ok {
			return reasons, nil
		}
		annotated, err := annotation.Annotate(ctx, []model.Issue{held.ancestry.epic(epic).Issue}, blocking...)
		if err != nil {
			return nil, err
		}
		judged[epic] = ClassifyReadiness(annotated[0].Annotations).BlockingReasons()
		return judged[epic], nil
	}
	return func(ctx context.Context, issue model.Issue) ([]annotation.Annotation, error) {
		subject := details[issue.ID]
		var out []annotation.Annotation
		for _, epic := range held.ancestry.above.of(issue.ID) {
			reasons, err := reasonsOf(ctx, epic)
			if err != nil {
				return nil, err
			}
			for _, reason := range reasons {
				if reason.waitsOnOtherWork() && !held.holdsBack(reason.ticket(), subject) {
					continue
				}
				out = append(out, annotation.Annotation{Kind: reason.Kind, Message: reason.Detail, Via: epic})
			}
		}
		return out, nil
	}
}

// relationsFetch loads relations by id: the store itself, or a walk's memo
// over it.
type relationsFetch func(context.Context, []model.ID) (map[model.ID]storage.IssueRelations, error)

// epicAncestry is what the readiness gates read about the epics above a set of
// issues: each epic's relations, keyed by epic id, each epic's unfinished
// children (pendingSiblingsByEpic), each epic's gates, and the chain of epics
// above each issue. One fetchContainerAncestry call builds them all, so the
// gates and the chains always describe the epics they are read beside.
// [LAW:one-source-of-truth]
type epicAncestry struct {
	relations map[model.ID]storage.IssueRelations
	pending   map[model.ID][]model.Issue
	gates     map[model.ID][]model.ID
	above     epicChains
}

// epic is the relations of an epic the ancestry loaded. Every epic on a chain
// was loaded (climbContainers), so asking for one it did not load is a bug in
// that walk, not an epic with no relations. [LAW:no-silent-failure]
func (a epicAncestry) epic(id model.ID) storage.IssueRelations {
	rel, loaded := a.relations[id]
	if !loaded {
		panic(fmt.Sprintf("epicAncestry: epic %s was never loaded", id))
	}
	return rel
}

// epicChains is the epics above each issue one fetchContainerAncestry call
// was given, nearest first (storage.EpicsAbove), keyed by issue id.
type epicChains map[model.ID][]model.ID

// of is the epics above id. Every issue the call was given has a chain, empty
// for one under no epic, so an id without one was never read: a caller asking
// about an issue outside the pass, not an issue under no epic.
// [LAW:no-silent-failure]
func (c epicChains) of(id model.ID) []model.ID {
	chain, read := c[id]
	if !read {
		panic(fmt.Sprintf("epicChains: %s was not among the issues the epics above were read for", id))
	}
	return chain
}

// fetchContainerAncestry loads the epics above the given issues and their
// gates: the tickets each epic waits on for itself (prerequisitesOf).
func fetchContainerAncestry(ctx context.Context, fetch relationsFetch, subjects map[model.ID]storage.IssueRelations) (epicAncestry, error) {
	relations, err := climbContainers(ctx, fetch, subjects)
	if err != nil {
		return epicAncestry{}, err
	}
	pending := pendingSiblingsByEpic(relations)
	gates := make(map[model.ID][]model.ID, len(relations))
	for epicID, epic := range relations {
		for _, p := range prerequisitesOf(epic, pending) {
			gates[epicID] = append(gates[epicID], p.ticket)
		}
	}
	above, err := chainsAbove(subjects, relations)
	if err != nil {
		return epicAncestry{}, err
	}
	return epicAncestry{relations: relations, pending: pending, gates: gates, above: above}, nil
}

// chainsAbove climbs from each subject through the epics climbContainers
// loaded: storage.EpicsAbove, the climb the labels a ticket inherits are read
// along too. A parent that is not an epic ends the walk, and lit backlog draws
// a row whose chain is empty at the margin. climbContainers loads every epic above a subject, so a
// step onto one it did not load is a bug in that walk, not the top of a chain.
func chainsAbove(subjects, epics map[model.ID]storage.IssueRelations) (epicChains, error) {
	parentOf := func(child model.ID) (storage.Parent, bool) {
		rel, read := subjects[child]
		if !read {
			rel, read = epics[child]
		}
		if !read {
			panic(fmt.Sprintf("chainsAbove: %s is on a chain but climbContainers never loaded it", child))
		}
		if rel.Parent == nil {
			return storage.Parent{}, false
		}
		return storage.Parent{ID: rel.Parent.ID, Container: rel.Parent.IsContainer()}, true
	}
	above := make(epicChains, len(subjects))
	for id := range subjects {
		chain, err := storage.EpicsAbove(id, parentOf)
		if err != nil {
			return nil, err
		}
		above[id] = chain
	}
	return above, nil
}

// climbContainers loads the relations of every epic above the given issues, one
// batched query per nesting level, keyed by epic id. An issue's parent is one
// level; an epic can itself sit under an epic, so the walk climbs until no level
// names a parent epic it has not loaded. A top-level epic has no parent, so the
// common one-level workspace costs exactly one query.
func climbContainers(ctx context.Context, fetch relationsFetch, subjects map[model.ID]storage.IssueRelations) (map[model.ID]storage.IssueRelations, error) {
	ancestry := make(map[model.ID]storage.IssueRelations)
	for level := subjects; ; {
		var ids []model.ID
		for _, id := range parentEpicIDs(level) {
			if _, loaded := ancestry[id]; !loaded {
				ids = append(ids, id)
			}
		}
		if len(ids) == 0 {
			return ancestry, nil
		}
		fetched, err := fetch(ctx, ids)
		if err != nil {
			return nil, err
		}
		for id, rel := range fetched {
			ancestry[id] = rel
		}
		level = fetched
	}
}

// inheritedGates returns the gates of every epic above subject, sorted by id,
// each named once. An issue that gates an epic it sits under is not among its
// own: nothing waits on itself.
func (a epicAncestry) inheritedGates(subject storage.IssueRelations) []model.ID {
	named := map[model.ID]bool{subject.Issue.ID: true}
	var gates []model.ID
	for _, epicID := range a.above.of(subject.Issue.ID) {
		for _, gate := range a.gates[epicID] {
			if !named[gate] {
				named[gate] = true
				gates = append(gates, gate)
			}
		}
	}
	slices.Sort(gates)
	return gates
}

// heldAncestry is an epicAncestry together with what each epic's blocker
// already waits on. An epic's blocker holds back every issue under the epic
// except one it waits on itself, directly or through other issues: holding that
// one back would leave the two waiting on each other forever. That covers the
// blocker itself when it sits under the epic, its earlier lane-mates and
// dependencies there, and every issue under an epic the blocker contains. The
// exception is read from the relations as they are now, so no write can leave a
// loop behind it: not a new edge, a move, a lane or rank change, a reopen, nor
// an import.
type heldAncestry struct {
	ancestry epicAncestry
	waitsOn  map[model.ID]map[model.ID]bool
}

// fetchHeldAncestry loads the epics above the given issues, their blockers, and
// what each blocker waits on. It costs no further query when no epic has an
// unfinished blocker.
// [LAW:effects-at-boundaries] The wait graph is loaded once; which links hold
// is settled over it in memory.
func fetchHeldAncestry(ctx context.Context, fetch relationsFetch, subjects map[model.ID]storage.IssueRelations) (heldAncestry, error) {
	ancestry, err := fetchContainerAncestry(ctx, fetch, subjects)
	if err != nil {
		return heldAncestry{}, err
	}
	var gates []model.ID
	for _, blockers := range ancestry.gates {
		gates = append(gates, blockers...)
	}
	graph, err := fetchWaitGraph(ctx, fetch, gates)
	if err != nil {
		return heldAncestry{}, err
	}
	return heldAncestry{ancestry: ancestry, waitsOn: settleWaits(graph, gates)}, nil
}

// holdsBack reports whether an epic's gate holds subject back: every issue
// under the epic but one the gate already waits on, the gate itself included.
// settleWaits settles every gate, so a reason naming a ticket that was never
// settled as one came from somewhere other than prerequisitesOf, and passing
// it down unsettled could close a wait loop. [LAW:no-silent-failure]
func (h heldAncestry) holdsBack(gate model.ID, subject storage.IssueRelations) bool {
	waits, settled := h.waitsOn[gate]
	if !settled {
		panic(fmt.Sprintf("heldAncestry: %s is passed down as an epic's gate but was never settled as one", gate))
	}
	return !waits[subject.Issue.ID]
}

// fetchWaitGraph loads the links that can hold of every issue reachable from
// starts through them, keyed by waiter.
func fetchWaitGraph(ctx context.Context, fetch relationsFetch, starts []model.ID) (map[model.ID][]waitLink, error) {
	graph := make(map[model.ID][]waitLink)
	seen := make(map[model.ID]bool)
	var frontier []model.ID
	enqueue := func(id model.ID) {
		if !seen[id] {
			seen[id] = true
			frontier = append(frontier, id)
		}
	}
	for _, id := range starts {
		enqueue(id)
	}
	for len(frontier) > 0 {
		links, err := fetchWaitLinks(ctx, fetch, frontier)
		if err != nil {
			return nil, err
		}
		frontier = nil
		for _, link := range links {
			if link.holds {
				graph[link.waiter] = append(graph[link.waiter], link)
				enqueue(link.prereq)
			}
		}
	}
	return graph, nil
}

// settleWaits returns what each blocker waits on through the links of graph
// that hold, and the blocker itself: nothing is held back by itself. The gates are the
// blockers of the subjects' epics; every blocker graph passes down is settled
// alongside them.
//
// A passed-down blocker holds its issue back unless the blocker waits on that
// issue, and what a blocker waits on depends in turn on which passed-down links
// hold. The answer is the alternating fixpoint, which depends on no order:
// upper is what each blocker could wait on, read from the links lower lets
// hold, and lower what it surely waits on, read from the links upper lets hold,
// until upper stops shrinking. A link upper lets hold closes no loop, since an
// enforced loop through it would put its issue in upper. Two links that could
// each hold only while the other does not, as when two epics are each blocked
// by a child of the other, both drop.
func settleWaits(graph map[model.ID][]waitLink, gates []model.ID) map[model.ID]map[model.ID]bool {
	blockers := make(map[model.ID]bool, len(gates))
	for _, gate := range gates {
		blockers[gate] = true
	}
	for _, links := range graph {
		for _, link := range links {
			if link.kind == waitInherited {
				blockers[link.prereq] = true
			}
		}
	}
	closures := func(follows func(waitLink) bool) map[model.ID]map[model.ID]bool {
		waitsOn := make(map[model.ID]map[model.ID]bool, len(blockers))
		for blocker := range blockers {
			reached := map[model.ID]bool{blocker: true}
			for frontier := []model.ID{blocker}; len(frontier) > 0; {
				var next []model.ID
				for _, waiter := range frontier {
					for _, link := range graph[waiter] {
						if follows(link) && !reached[link.prereq] {
							reached[link.prereq] = true
							next = append(next, link.prereq)
						}
					}
				}
				frontier = next
			}
			waitsOn[blocker] = reached
		}
		return waitsOn
	}
	upper := closures(func(waitLink) bool { return true })
	for {
		lower := closures(heldAgainst(upper))
		next := closures(heldAgainst(lower))
		if maps.EqualFunc(next, upper, maps.Equal) {
			return upper
		}
		upper = next
	}
}

// heldAgainst reports whether a link holds, given what each blocker waits on:
// every link does except a passed-down blocker that waits on its own waiter.
func heldAgainst(waitsOn map[model.ID]map[model.ID]bool) func(waitLink) bool {
	return func(link waitLink) bool {
		return link.kind != waitInherited || !waitsOn[link.prereq][link.waiter]
	}
}

// lanePrerequisites is the intra-epic prerequisite of leaf: the ONE unfinished
// lane-mate standing directly between leaf and the front of its lane — the
// latest-ranked sibling still ahead of it — or none when the lane ahead is
// clear.
//
// The rule: leaf L waits iff ∃ sibling S under the same epic with
// S.Lane == L.Lane, S.Rank < L.Rank, and S unfinished. Lane is a plain string;
// the empty lane is one value among many, so all-keyless children form a single
// fully-sequential lane and a per-child distinct lane is fully parallel.
// [LAW:dataflow-not-control-flow] Grouping is by lane value, never a branch on
// "has a lane": model.LaneOf answers for a leaf with no epic parent with a solo
// lane whose Epic() is "", pending has no such key, and that leaf flows through
// the same lookup to no prerequisite. pending holds only unfinished siblings
// (pendingSiblingsByEpic applies that predicate once), so this compares lane
// and rank alone.
//
// One witness, not all of them, because the gate is an existential: "∃ an
// earlier unfinished lane-mate" is proved by one, and the rest of the prefix is
// the lane's own rank order.
// [LAW:one-source-of-truth] The lane order is the authority on the prefix; the
// annotation carries the edge, never a second copy of the order. Carrying all
// of them would make a sequential lane's blocking text grow quadratically down
// the epic — the tenth child restating the nine facts its nine predecessors
// had each already stated.
//
// The lane order is not always in front of the reader: the pending set is
// deliberately unfiltered (pendingSiblingsByEpic), so under a filtered or
// limited `lit backlog` the named sibling can be absent from the visible list.
// It is still the true prerequisite — a gate that consulted only the rows a
// filter let through would call a blocked leaf ready, which is the worse
// failure — so the edge is named either way and no view promises the chain.
//
// The nearest predecessor, not the earliest, because it is the edge that is
// locally true and locally actionable: close it and this leaf is next. The
// earliest would make every row in a lane carry the identical id, which is the
// same restatement in a shorter costume.
func lanePrerequisites(pending []model.Issue, leaf model.Issue) []model.Issue {
	var nearest *model.Issue
	for i := range pending {
		sib := &pending[i]
		if !isEarlierSameLaneSibling(*sib, leaf) {
			continue
		}
		// Rank is a lexicographic fractional index, so ">" is the same ordering
		// isEarlierSameLaneSibling reads; the id breaks a rank tie so two
		// equally-ranked lane-mates cannot make the rendered row flap.
		if nearest == nil || sib.Rank > nearest.Rank || (sib.Rank == nearest.Rank && sib.ID > nearest.ID) {
			nearest = sib
		}
	}
	if nearest == nil {
		return nil
	}
	return []model.Issue{*nearest}
}

// isEarlierSameLaneSibling reports whether sib precedes leaf within the same
// lane — the ONE intra-epic implicit-prerequisite rule. Both the lane gate
// (lanePrerequisites) and the focus-path derivation
// (fetchFocusPathGoals) read it, so "earlier sibling" cannot drift between the
// consumer that blocks a row and the one that admits it to the focus scope.
// [LAW:single-enforcer] Single definition of the intra-epic prerequisite edge.
func isEarlierSameLaneSibling(sib, leaf model.Issue) bool {
	return sib.ID != leaf.ID && sib.Lane == leaf.Lane && sib.Rank < leaf.Rank
}

// parentEpicIDs returns the distinct ids of the container parents referenced by
// the workable leaves. These are the epics whose full child set the lane gate
// must inspect.
func parentEpicIDs(details map[model.ID]storage.IssueRelations) []model.ID {
	seen := make(map[model.ID]struct{})
	ids := make([]model.ID, 0)
	for _, rel := range details {
		parent := rel.Parent
		if parent == nil || !parent.IsContainer() {
			continue
		}
		if _, ok := seen[parent.ID]; ok {
			continue
		}
		seen[parent.ID] = struct{}{}
		ids = append(ids, parent.ID)
	}
	return ids
}

// pendingSiblingsByEpic indexes each epic's UNFINISHED children by epic id. The
// lane gate must see siblings hidden by the CLI's assignee/type/label filters,
// so the source is the unfiltered GetRelationsByIDs child set, not the workable
// list — an unassigned earlier sibling still gates its later lane-mates.
// [LAW:single-enforcer] "an earlier sibling still needs work" is decided over
// every sibling, not only the ones this invocation's filters let through.
func pendingSiblingsByEpic(relations map[model.ID]storage.IssueRelations) map[model.ID][]model.Issue {
	out := make(map[model.ID][]model.Issue, len(relations))
	for epicID, rel := range relations {
		for _, child := range rel.Children {
			if child.InPlay() {
				out[epicID] = append(out[epicID], child)
			}
		}
	}
	return out
}

// FocusLabel is the reserved label that marks an issue as a focused goal.
// The focus fact is stored on the ONE goal ticket only; "what is on the path
// to it" is derived from the dependency DAG on every gather
// (fetchFocusPathGoals), never written onto chain members — derived state
// auto-advances as items close, with nothing to synchronize.
// [LAW:one-source-of-truth] Single definition of the focus label.
const FocusLabel = "focus"

// focusGraphSource is the exact store surface the focus-path walk consumes:
// listing the focus-labeled goals and batch-loading structural relations. The
// walk depends on this two-method seam rather than the whole storage.Store, so
// its real input is nameable and a memo/decorator can stand in.
// [LAW:decomposition] The seam carries the whole truth of what the part needs.
type focusGraphSource interface {
	ListIssues(ctx context.Context, filter storage.ListIssuesFilter) ([]model.Issue, error)
	GetRelationsByIDs(ctx context.Context, ids []model.ID) (map[model.ID]storage.IssueRelations, error)
}

// fetchFocusPathGoals returns issueID -> focused-goal ID for every unfinished
// issue on the prerequisite closure of a focus-labeled goal, the goal itself
// included. An issue's prerequisites are its links from fetchWaitLinks — the
// same implicit edges the membership gate blocks on — every one of them, an
// epic blocker that closes a loop included, since the path scopes a view rather
// than proving a wait.
// [LAW:one-type-per-behavior] Explicit deps and intra-epic rank order are the
// same prerequisite fact here, exactly as they are for the membership gate.
// [LAW:dataflow-not-control-flow] The walk is a pure expansion over relation
// values; no caller mode decides whether it runs — an empty focus set yields
// an empty map through the same code path.
//
// seeds donate relations the caller already fetched (the listing pipeline loads
// the workable leaves and their parent epics before this runs). They prime a
// per-invocation memo so subjects fetched once — by the caller or an earlier
// BFS level — are never re-queried. The memo is a derived cache over one
// read-only pass with no intervening writes, so a hit is byte-identical to a
// refetch; an empty seed set leaves behavior unchanged.
// [LAW:one-source-of-truth] The memo is derived, never authoritative.
func fetchFocusPathGoals(ctx context.Context, src focusGraphSource, seeds ...map[model.ID]storage.IssueRelations) (map[model.ID]model.ID, error) {
	labeled, err := src.ListIssues(ctx, storage.ListIssuesFilter{
		Statuses:  storage.CategoryCriteria(model.CategoryNotStarted, model.CategoryActive),
		LabelsAll: []string{FocusLabel},
	})
	if err != nil {
		return nil, err
	}
	// A goal carries the label itself. The issues under a focused epic have
	// it by inheritance, and reach the path below as the epic's children, so
	// they are on the path without each being a goal of its own.
	goals := slices.DeleteFunc(labeled, func(issue model.Issue) bool {
		return !slices.Contains(issue.Labels, model.Text(FocusLabel))
	})
	memo, _ := memoizeRelations(src.GetRelationsByIDs, seeds...)
	path := make(map[model.ID]model.ID, len(goals))
	frontier := make([]model.ID, 0, len(goals))
	for _, goal := range goals {
		path[goal.ID] = goal.ID
		frontier = append(frontier, goal.ID)
	}
	// Breadth-first over the prerequisite DAG, one batched fetch per level.
	// The path map doubles as the visited set, so shared prerequisites are
	// attributed to the first goal that reaches them and cycles terminate.
	for len(frontier) > 0 {
		links, err := fetchWaitLinks(ctx, memo, frontier)
		if err != nil {
			return nil, err
		}
		var next []model.ID
		for _, link := range links {
			if _, seen := path[link.prereq]; seen {
				continue
			}
			path[link.prereq] = path[link.waiter]
			next = append(next, link.prereq)
		}
		frontier = next
	}
	return path, nil
}

// waitLink is one prerequisite edge: waiter cannot finish before prereq does.
// holds reports whether the link can keep its waiter from ever finishing. An
// epic is finished by its children alone, and what blocks an epic holds back its
// children instead, so an epic's other links scope a focus path but never hold
// the epic itself.
type waitLink struct {
	waiter, prereq model.ID
	holds          bool
	kind           waitKind
}

// waitKind is the readiness rule a waitLink comes from. heldAncestry drops the
// inherited links that would close a loop, and lit doctor names each link of a
// loop by its rule, so the reader knows which edge to cut.
type waitKind int

const (
	// waitDependency is the waiter's own blocked-by edge.
	waitDependency waitKind = iota
	// waitInherited is a blocker an epic above the waiter passes down.
	waitInherited
	// waitChild is a container waiting on its unfinished child.
	waitChild
	// waitEarlierSibling is an unfinished same-lane sibling ranked ahead.
	waitEarlierSibling
)

// fetchWaitLinks returns the prerequisite links of every issue in frontier, in
// frontier order: its unfinished explicit dependencies, the unfinished blockers
// of the epics above it, the unfinished children of a container, and its earlier
// same-lane unfinished siblings. These are the edges readiness gates on, read
// through the same epicAncestry, isEarlierSameLaneSibling and
// model.Issue.InPlay, before heldAncestry drops the epic blockers that would
// close a loop. [LAW:one-source-of-truth] The focus walk and each blocker's
// wait walk both expand prerequisites here.
func fetchWaitLinks(ctx context.Context, fetch relationsFetch, frontier []model.ID) ([]waitLink, error) {
	rels, err := fetch(ctx, frontier)
	if err != nil {
		return nil, err
	}
	ancestry, err := fetchContainerAncestry(ctx, fetch, rels)
	if err != nil {
		return nil, err
	}
	var links []waitLink
	for _, id := range frontier {
		rel, ok := rels[id]
		if !ok {
			// Frontier ids are hydrated issues from this same connection; a
			// hole means the store lied. [LAW:no-silent-failure]
			return nil, storage.NotFoundError{Entity: "issue", ID: id}
		}
		leaf := !rel.Issue.IsContainer()
		link := func(prereq model.ID, holds bool, kind waitKind) {
			links = append(links, waitLink{waiter: id, prereq: prereq, holds: holds, kind: kind})
		}
		for _, dep := range rel.BlockedBy {
			if dep.InPlay() {
				link(dep.ID, leaf, waitDependency)
			}
		}
		for _, gate := range ancestry.inheritedGates(rel) {
			link(gate, leaf, waitInherited)
		}
		if !leaf {
			for _, child := range rel.Children {
				if child.InPlay() {
					link(child.ID, true, waitChild)
				}
			}
		}
		if rel.Parent != nil && rel.Parent.IsContainer() {
			for _, sib := range ancestry.pending[rel.Parent.ID] {
				if isEarlierSameLaneSibling(sib, rel.Issue) {
					link(sib.ID, leaf, waitEarlierSibling)
				}
			}
		}
	}
	return links, nil
}

// memoizeRelations returns a fetch that loads each subject at most once, and
// the map it loads into, primed with seeds so a subject the caller already holds
// is never queried.
func memoizeRelations(fetch relationsFetch, seeds ...map[model.ID]storage.IssueRelations) (relationsFetch, map[model.ID]storage.IssueRelations) {
	cache := make(map[model.ID]storage.IssueRelations)
	for _, seed := range seeds {
		maps.Copy(cache, seed)
	}
	return func(ctx context.Context, ids []model.ID) (map[model.ID]storage.IssueRelations, error) {
		return relationsByID(ctx, fetch, cache, ids)
	}, cache
}

// relationsByID returns the relations for ids, fetching only the subjects not
// already in cache and recording new fetches back into it, so a subject is
// loaded at most once per walk. Nonexistent subjects stay absent (mirroring
// GetRelationsByIDs), so callers' presence checks still fire; only positive
// results are memoized.
// [LAW:single-enforcer] Every relation load on a walk goes through this one
// memo, so cross-level repeats and caller-donated subjects never re-query.
func relationsByID(ctx context.Context, fetch relationsFetch, cache map[model.ID]storage.IssueRelations, ids []model.ID) (map[model.ID]storage.IssueRelations, error) {
	missing := make([]model.ID, 0, len(ids))
	for _, id := range ids {
		if _, ok := cache[id]; !ok {
			missing = append(missing, id)
		}
	}
	if len(missing) > 0 {
		fetched, err := fetch(ctx, missing)
		if err != nil {
			return nil, err
		}
		for id, rel := range fetched {
			cache[id] = rel
		}
	}
	out := make(map[model.ID]storage.IssueRelations, len(ids))
	for _, id := range ids {
		if rel, ok := cache[id]; ok {
			out[id] = rel
		}
	}
	return out, nil
}

// focusedQueue is the workable queue as the focused views receive it: the rows
// with the focus walk's FocusPath facts stamped on, and the scope that walk
// derived. Only `lit next` and `lit backlog` are handed one, so a surface that
// answers no focus question — the rollup, the epic plan — holds no scope it
// could misread as "unfocused". [LAW:types-are-the-program]
type focusedQueue struct {
	workableGather
	scope focusScope
	// graph is the read of the store the queue was drawn from, which the
	// claim evidence beside the queue reads too.
	graph storage.IssueGraph
}

// focusQueue runs the focus walk over the full dependency DAG (unfiltered by the
// CLI narrowing) and stamps a FocusPath annotation, carrying its goal's id, on
// every queue row on a focused goal's path. The focus fact lives on the one goal
// ticket and chain membership is derived on every gather, never stored, so it
// cannot drift. [LAW:one-source-of-truth]
//
// FocusPath is the fact focusScope.holds reads to decide which rows a VIEW
// answers over, and it stays invisible to ClassifyReadiness: scoping a view and
// gating readiness are different memberships, so a blocked path item is still
// listed and still blocked. The stamp goes after every readiness annotation, so
// a row's annotations read in the order they always have.
//
// The walk is seeded with every relation the readiness pass already loaded —
// the workable leaves, the epics above them, and the blockers' wait walks — so
// it fetches only what lies beyond them; a seeded hit is byte-identical to a
// refetch. The queue must not have been narrowed (keepRows releases the
// loads), which gatherWorkableQueue guarantees by stamping before any filter.
// [LAW:dataflow-not-control-flow] An unfocused workspace yields an empty path
// through the same code, and every row passes the same lookup.
func focusQueue(ctx context.Context, src focusGraphSource, queue workableGather) (focusedQueue, error) {
	pathGoals, err := fetchFocusPathGoals(ctx, src, queue.loaded)
	if err != nil {
		return focusedQueue{}, err
	}
	for i, row := range queue.rows {
		if goalID, ok := pathGoals[row.ID]; ok {
			queue.rows[i].Annotations = append(row.Annotations, annotation.Annotation{Kind: annotation.FocusPath, Message: goalID.Raw()})
		}
	}
	return focusedQueue{workableGather: queue, scope: focusScopeOf(pathGoals)}, nil
}

// focusScope is the row set a focused view answers over: the prerequisite
// closure of every focus-labeled goal, or the whole queue when nothing is
// labeled.
//
// Hoisting path rows above every other row BEFORE rank is consulted would be a
// second ordering authority competing with the stored rank: with dozens of
// rows wired to one focused goal, the hoisted set simply is the top of the
// view, and a `lit rank <id> --top` the store honored lands far down it with
// no surface saying why. A scope changes MEMBERSHIP and leaves ordering alone:
// there is no second answer to "what order is this in" left to keep in
// agreement, and `--top` reaches the top of whatever view it is aimed at.
// [LAW:one-source-of-truth] rank is the one ordering authority.
//
// goals is read from the walk's own output and never from the gathered rows,
// because "focus is on" and "some path row survived" are different facts. A goal
// whose path rows are all narrowed away by --type/--labels, or a childless epic
// goal whose only path row is the container that leaf-only membership drops,
// leaves no annotated row behind; a scope derived from the rows would read that
// as "nothing is focused" and silently serve the whole queue back — the exact
// substitution this type exists to make unrepresentable.
// [LAW:parse-dont-validate] the walk's answer is kept, not re-derived downstream.
//
// own is this checkout's own work, which the scope never narrows away: focus
// decides where a fresh session goes, never whether your own work is still
// yours. It is set by owning, from the claim standings, and is the zero value
// on a scope nobody owned — every row the path holds, and no other.
type focusScope struct {
	goals []model.ID
	own   ownWork
}

// focusScopeOf reads the goals out of the walk's path map, where a goal is
// exactly an issue attributed to itself: fetchFocusPathGoals seeds every goal as
// path[id] = id before the BFS and attributes each prerequisite to the goal that
// reached it, so self-attribution is the goal set with no second query and
// nothing to drift. [LAW:one-source-of-truth]
func focusScopeOf(pathGoals map[model.ID]model.ID) focusScope {
	var goals []model.ID
	for id, goal := range pathGoals {
		if id == goal {
			goals = append(goals, id)
		}
	}
	slices.Sort(goals)
	return focusScope{goals: goals}
}

// active reports whether any goal carries the focus label. The zero value is
// the unfocused workspace, whose scope is the whole queue.
func (s focusScope) active() bool { return len(s.goals) > 0 }

// owning returns the scope with this checkout's own work in it, so a focused
// view lists that work wherever the focus path runs. `lit next` and `lit
// backlog` both call it with ownScope's answer, which is how the two agree on
// what a focused view answers over. [LAW:one-source-of-truth]
func (s focusScope) owning(own ownWork) focusScope {
	s.own = own
	return s
}

// holds reports whether a row in the given lane belongs to the scope: every row
// when the scope is inactive, and otherwise a row on the focus path or in this
// checkout's own work. An inactive scope holding every row is what lets callers
// run the same partition over focused and unfocused workspaces alike rather
// than asking first whether focus is on. [LAW:dataflow-not-control-flow]
func (s focusScope) holds(row annotation.AnnotatedIssue, lane model.LaneID) bool {
	return s.onPath(row) || s.own.covers(lane)
}

// onPath reports whether the row is on the focus path, which an inactive scope
// reads as the whole queue. Membership is read off the FocusPath annotation
// the walk already emitted, so the rule that decides what is on the path lives
// in fetchFocusPathGoals alone. [LAW:single-enforcer]
func (s focusScope) onPath(row annotation.AnnotatedIssue) bool {
	return !s.active() || annotation.HasAny(row.Annotations, annotation.FocusPath)
}

// scopeFor answers which scope a run narrows by. --all asks for the whole
// queue, which is exactly the value an unfocused workspace already produces, so
// the flag picks a VALUE here and every stage after it stays unconditional.
// [LAW:dataflow-not-control-flow] the mode dies at the boundary that parsed it.
func (s focusScope) scopeFor(all bool) focusScope {
	if all {
		return focusScope{}
	}
	return s
}

// partition splits rows into the ones the scope answers over and the ones it
// excludes, preserving rank order within each. Both halves come back because
// the excluded half is not discardable: a view that drops it silently cannot
// tell "there is no work" from "there is no work ON YOUR PATH", and those are
// the two facts an agent most needs kept apart. [LAW:parse-dont-validate]
//
// A row's lane is read here, from its parent in details, rather than handed in
// by each caller: `lit next` and `lit backlog` agree on what the scope owns
// only while they derive lanes one way. [LAW:one-source-of-truth]
func (s focusScope) partition(rows []annotation.AnnotatedIssue, details map[model.ID]storage.IssueRelations) (inScope, excluded []annotation.AnnotatedIssue) {
	for _, row := range rows {
		if s.holds(row, model.LaneOf(row.Issue, details[row.ID].Parent)) {
			inScope = append(inScope, row)
			continue
		}
		excluded = append(excluded, row)
	}
	return inScope, excluded
}

// describe names the focused goals for a reader, in the fixed rendering both
// views use. [LAW:one-source-of-truth] one wording for one fact.
func (s focusScope) describe() string { return model.JoinIDs(s.goals, ", ") }

// newOrphanedAnnotator returns an annotator that flags active issues
// with no update in the given threshold as orphaned.
func newOrphanedAnnotator(threshold time.Duration) annotation.Annotator {
	return func(_ context.Context, issue model.Issue) ([]annotation.Annotation, error) {
		if issue.Category() != model.CategoryActive {
			return nil, nil
		}
		age := time.Since(issue.UpdatedAt)
		if age < threshold {
			return nil, nil
		}
		return []annotation.Annotation{{
			Kind:    annotation.Orphaned,
			Message: fmt.Sprintf("%s for %s with no update", issue.StatusName(), age.Truncate(time.Minute)),
		}}, nil
	}
}

func issueFieldValues(issue model.Issue) (map[string]any, error) {
	payload, err := json.Marshal(issue)
	if err != nil {
		return nil, fmt.Errorf("marshal issue fields: %w", err)
	}
	values := map[string]any{}
	if err := json.Unmarshal(payload, &values); err != nil {
		return nil, fmt.Errorf("unmarshal issue fields: %w", err)
	}
	return values, nil
}

func isRequiredFieldSet(value any) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case string:
		return strings.TrimSpace(typed) != ""
	case []any:
		return len(typed) > 0
	case map[string]any:
		return len(typed) > 0
	default:
		return true
	}
}

// enrichWithParentEpic populates ParentEpic on every row whose parent is
// type=epic. Rows with no parent or a non-epic parent get nil — the omitempty
// tag drops them from JSON output and the renderer skips them.
// [LAW:dataflow-not-control-flow] Every row flows through the same lookup;
// variability lives in whether the parent exists and its type, not in whether
// the enrichment step runs.
func enrichWithParentEpic(rows []annotation.AnnotatedIssue, details map[model.ID]storage.IssueRelations) {
	for i := range rows {
		detail := details[rows[i].ID]
		if detail.Parent == nil || !detail.Parent.IsContainer() {
			continue
		}
		rows[i].ParentEpic = &annotation.ParentEpicRef{
			ID:    detail.Parent.ID,
			Title: detail.Parent.Title,
		}
	}
}

// sortByPriority places urgent issues before normal issues, preserving the
// existing ordering within each priority group via stable sort.
// [LAW:dataflow-not-control-flow] Every issue flows through the same comparator;
// the priority value decides ordering, not whether the comparator runs.
func sortByPriority(issues []annotation.AnnotatedIssue) {
	sort.SliceStable(issues, func(i, j int) bool {
		return issues[i].Priority > issues[j].Priority
	})
}

func applyLimit(issues []annotation.AnnotatedIssue, limit int) []annotation.AnnotatedIssue {
	if limit <= 0 || len(issues) <= limit {
		return issues
	}
	return issues[:limit]
}

// printNextSummary renders one workable leaf for `lit next` text output: the
// standard id+state+topic+title line, indented epic context if any, and inline
// dependency annotations so the agent knows what context to load before
// `lit start`.
func printNextSummary(w io.Writer, row annotation.AnnotatedIssue, cc claimContext, lane model.LaneID) error {
	line := formatIssueColumns(row.Issue, defaultColumns(), "  ", nil)
	if _, err := fmt.Fprintln(w, line); err != nil {
		return err
	}
	return printInlineDeps(w, row, cc, lane)
}

// partitionWorkable splits the workable rows into the three buckets the
// cross-project rollup counts: in-progress work, ready leaves (open and
// unblocked), and blocked leaves (carried as their readiness so a caller can
// summarize by reason). An in-progress leaf is in-progress even if it also has
// blockers.
// [LAW:one-source-of-truth] The ready/in-flight/blocked partition is defined
// here once, so a per-project count can never disagree with the classification
// every workable view applies.
func partitionWorkable(issues []annotation.AnnotatedIssue) (inProgress, ready []annotation.AnnotatedIssue, blocked []IssueReadiness) {
	for i := range issues {
		readiness := ClassifyReadiness(issues[i].Annotations)
		switch {
		case issues[i].Category() == model.CategoryActive:
			inProgress = append(inProgress, issues[i])
		case !readiness.IsReady():
			blocked = append(blocked, readiness)
		default:
			ready = append(ready, issues[i])
		}
	}
	return inProgress, ready, blocked
}

// printInlineDeps prints the epic/blocked-by/claim context lines indented
// under a `lit next` row. The backlog says the same facts in its own layout
// (layoutBacklog) through the same formatters — idListLine and the claim line —
// so the two views word one fact alike. [LAW:single-enforcer]
//
// An "unblocks" line is not part of the core: giving `lit next` a line it does
// not print would be a change to that command, not a repair to this one.
// [LAW:polishing-by-subtraction]
func printInlineDeps(w io.Writer, entry annotation.AnnotatedIssue, cc claimContext, lane model.LaneID) error {
	if err := printEpicLine(w, contextIndent, entry.ParentEpic); err != nil {
		return err
	}
	if err := printContextLine(w, contextIndent, idListLine("blocked by", ClassifyReadiness(entry.Annotations).DependencyLabels())); err != nil {
		return err
	}
	line, ok := formatClaimLine(cc, lane, time.Now())
	if !ok {
		return nil
	}
	_, err := fmt.Fprintf(w, "%s%s\n", contextIndent, line)
	return err
}

// inProgressSuffix renders the age of an in-flight row and, when that age has
// crossed the orphan threshold in a lane nobody holds, says so.
//
// The orphan annotation is a clock and only a clock: active, no update in
// the threshold. It is enough to say a ticket has gone quiet and was never
// enough to say its holder left. A lane somebody holds is not orphaned
// whatever the row's own clock reads — the holder's recent work elsewhere in
// the lane verifies its claim, and the claim line printed directly beneath
// names it; "(ORPHANED)" above that line would contradict it. Where
// nobody holds the lane, the word stands: nothing was learned about the
// holder.
//
// The age is read against now, the one clock the row's other ages read.
func inProgressSuffix(entry annotation.AnnotatedIssue, laneHeld bool, now time.Time) string {
	age := now.Sub(entry.UpdatedAt).Truncate(time.Minute).String()
	if laneHeld || !ClassifyReadiness(entry.Annotations).IsOrphaned() {
		return age
	}
	return age + " (ORPHANED)"
}

// printRankInversions prints a count-only warning when dependencies are ranked
// below the issues they block, with instructions to fix.
//
// count comes from queueFacts, which counted the whole workable queue. Rank is
// stored globally, so an inversion is a property of the backlog rather than of
// whichever slice of it is on screen, and a count taken over the rows a view
// kept under-reports the repair `lit doctor --fix` actually makes. Taking an
// int rather than rows is what makes that unstateable here: there is no set to
// pass the wrong one of. [LAW:types-are-the-program]
func printRankInversions(w io.Writer, count int) error {
	if count == 0 {
		return nil
	}
	_, err := fmt.Fprintf(w, "\nWarning: %d rank inversion(s) — dependencies ranked below their dependents. Run `lit doctor --fix` to repair. "+agentInstructionsOpen+"This command is idempotent and safe to run without confirmation."+agentInstructionsClose+"\n", count)
	return err
}
