package store

import (
	"context"
	"database/sql"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/storage/storagetest"
)

// The delta is the reconcile replay's write path, and a delta that is subtly
// wrong does not fail loudly — it lands a commit whose contents quietly
// disagree with the history it claims to replay. So the contract asserted here
// is total and behavioral: applying the delta must leave the tables in EXACTLY
// the state the wholesale rewrite would have left them in, for every shape of
// change. A caller can then never tell which path ran, which is the only
// property that makes the fast path safe to prefer.

// TestExportDeltaMatchesFullRewriteAcrossEveryChangeShape drives the delta and
// the clear-and-rewrite down two identical stores through the same sequence of
// backlog states, and after EVERY transition demands the two exports agree.
// Divergence at any step fails, so a bug is reported at the transition that
// caused it rather than at whatever later state exposed it.
func TestExportDeltaMatchesFullRewriteAcrossEveryChangeShape(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	states := buildDeltaScenarioStates(t, ctx)
	if len(states) < 2 {
		t.Fatalf("scenario built %d states, want several transitions to exercise", len(states))
	}

	// Two stores stepped through the same states by different means: one always
	// rewrites wholesale, the other always applies the delta from the state it
	// last held. [LAW:behavior-not-structure] the assertion is the observable
	// export, never which statements ran.
	rewritten := openIssueStore(t, ctx)
	delta := openIssueStore(t, ctx)
	held := model.Export{}

	for i, state := range states {
		if err := rewritten.rebuildFromExport(ctx, state.export, commitStamp{Message: "rewrite"}); err != nil {
			t.Fatalf("step %d (%s): full rewrite: %v", i, state.name, err)
		}
		if err := applyDeltaForTest(ctx, delta, held, state.export); err != nil {
			t.Fatalf("step %d (%s): apply delta: %v", i, state.name, err)
		}
		held = state.export

		want, err := rewritten.Export(ctx)
		if err != nil {
			t.Fatalf("step %d (%s): export rewritten store: %v", i, state.name, err)
		}
		got, err := delta.Export(ctx)
		if err != nil {
			t.Fatalf("step %d (%s): export delta store: %v", i, state.name, err)
		}
		assertSameRows(t, i, state.name, want, got)
		// The two paths share applyExportDelta, so their agreeing cannot catch a
		// table that body skips. Purge records reference nothing and are not
		// re-derived on export, so the state's own are checked directly.
		if !reflect.DeepEqual(got.Purges, state.export.Purges) {
			t.Errorf("step %d (%s): purges = %+v, want the state's %+v", i, state.name, got.Purges, state.export.Purges)
		}
	}
}

// TestExportDeltaRewritesARelationChangedOutsideItsKey pins the enumeration gap
// a key-only diff would leak: relations carry created_at/created_by OUTSIDE
// their (src_id, dst_id, type) primary key, so two relations can share a key
// and still differ. A diff that matched on the key alone would call this pair
// unchanged and silently keep the stale row forever.
func TestExportDeltaRewritesARelationChangedOutsideItsKey(t *testing.T) {
	t.Parallel()
	relation := model.Relation{SrcID: "a", DstID: "b", Type: model.RelBlockedBy, CreatedAt: time.Unix(0, 0).UTC(), CreatedBy: "first"}
	restamped := relation
	restamped.CreatedBy = "second"

	issues := []model.Issue{
		hydratedIssue(t, model.Issue{ID: "a", IssueType: model.TypeTask}, "open"),
		hydratedIssue(t, model.Issue{ID: "b", IssueType: model.TypeTask}, "open"),
	}
	prev := model.Export{Issues: issues, Relations: []model.Relation{relation}}
	next := model.Export{Issues: issues, Relations: []model.Relation{restamped}}

	got := declaredDelta(t, prev, next)
	if !got.issues.empty() {
		t.Fatalf("issues delta = %+v, want untouched: only the relation changed", got.issues)
	}
	if len(got.relations.change) != 1 || got.relations.change[0].now.CreatedBy != "second" || got.relations.change[0].was.CreatedBy != "first" {
		t.Fatalf("relation changes = %+v, want exactly the restamped row, written in place", got.relations.change)
	}
	if len(got.relations.remove) != 0 || len(got.relations.add) != 0 {
		t.Fatalf("relation delta = remove %v add %v, want neither: a value change under a stable key is written in place", got.relations.remove, got.relations.add)
	}
}

// A changed issue is written in place, so nothing cascades: its comments,
// labels, events and relations, including one whose other endpoint never
// changed, stand as they are and get no work. A delete would take them with
// it, and with them the rows of any table a newer schema hangs off issues,
// which no delta of this binary's tables could put back.
func TestExportDeltaWritesAChangedIssueInPlaceAndLeavesItsChildren(t *testing.T) {
	t.Parallel()
	touched := hydratedIssue(t, model.Issue{ID: "touched", IssueType: model.TypeTask, Title: "before"}, "open")
	retitled := touched
	retitled.Title = "after"
	untouched := hydratedIssue(t, model.Issue{ID: "untouched", IssueType: model.TypeTask}, "open")

	comment := model.Comment{ID: "c1", IssueID: "touched", Body: "unchanged"}
	label := model.Label{IssueID: "touched", Name: "keep"}
	event := model.IssueEvent{ID: "e1", IssueID: "touched"}
	// Spans the changed issue and the untouched one.
	spanning := model.Relation{SrcID: "touched", DstID: "untouched", Type: model.RelBlockedBy}

	prev := model.Export{
		Issues:    []model.Issue{touched, untouched},
		Relations: []model.Relation{spanning},
		Comments:  []model.Comment{comment},
		Labels:    []model.Label{label},
		Events:    []model.IssueEvent{event},
	}
	next := prev
	next.Issues = []model.Issue{retitled, untouched}

	got := declaredDelta(t, prev, next)
	if len(got.issues.change) != 1 || got.issues.change[0].now.Title != "after" || len(got.issues.remove) != 0 || len(got.issues.add) != 0 {
		t.Fatalf("issues delta = %+v, want the retitled row written in place and nothing deleted or inserted", got.issues)
	}
	if !got.relations.empty() || !got.labels.empty() || !rowsOf(t, got, model.Comments()).empty() || !rowsOf(t, got, model.Events()).empty() {
		t.Fatalf("children deltas = relations %+v labels %+v comments %+v events %+v, want no work: nothing cascaded",
			got.relations, got.labels, rowsOf(t, got, model.Comments()), rowsOf(t, got, model.Events()))
	}
}

// TestExportDeltaLeavesAnUnchangedBacklogAlone is the property the whole
// optimization rests on: a folded commit that changed nothing in the backlog
// must produce no SQL at all. If this regresses, every step pays a full rewrite
// again and the replay is back to O(chain × backlog) writes with no test
// failing to say so.
func TestExportDeltaLeavesAnUnchangedBacklogAlone(t *testing.T) {
	t.Parallel()
	export := model.Export{
		Issues: []model.Issue{
			hydratedIssue(t, model.Issue{ID: "a", IssueType: model.TypeTask, Title: "t"}, "open"),
			hydratedIssue(t, model.Issue{ID: "b", IssueType: model.TypeTask}, "open"),
		},
		Relations: []model.Relation{{SrcID: "a", DstID: "b", Type: model.RelBlockedBy}},
		Comments:  []model.Comment{{ID: "c", IssueID: "a"}},
		Labels:    []model.Label{{IssueID: "a", Name: "l"}},
		Events:    []model.IssueEvent{{ID: "e", IssueID: "a"}},
	}
	if got := declaredDelta(t, export, export); !got.empty() {
		t.Fatalf("diff of an export against itself = %+v, want no work", got)
	}
}

// The equivalence test above pins correctness only — a delta that rewrites the
// whole backlog every step is perfectly correct and perfectly useless — and the
// scale fixture is a flat backlog edited lane-wise, so neither a label nor a
// container ever moves in it. Minimality needs its own subject: not "did the
// tables end up right" but "how little did we write to get there". The next
// two tests compare the persisted ROW, not a hydrated VIEW, which is the
// distinction issueRowValues exists to draw.

// TestExportDeltaLeavesTheIssueRowAloneWhenOnlyALabelMoves pins the first half
// of that view: Export denormalizes an issue's labels onto model.Issue, so
// adding a label moves the issue value while no issues COLUMN moves. Diffing
// the value would rewrite the issue — and every child table being ON DELETE
// CASCADE, that rewrite would drag its comments and its surviving labels
// through a needless delete-and-reinsert.
func TestExportDeltaLeavesTheIssueRowAloneWhenOnlyALabelMoves(t *testing.T) {
	t.Parallel()
	before := hydratedIssue(t, model.Issue{ID: "a", IssueType: model.TypeTask, Title: "t", Labels: model.Texts([]string{"keep"})}, "open")
	after := before
	after.Labels = model.Texts([]string{"keep", "urgent"})

	kept := model.Label{IssueID: "a", Name: "keep"}
	added := model.Label{IssueID: "a", Name: "urgent"}
	// Both hang off issue "a", so both are rows the cascade would take if the
	// issue's row were rewritten — which is what makes asserting them untouched
	// mean something rather than merely being true of an empty table.
	comment := model.Comment{ID: "c", IssueID: "a", Body: "untouched"}
	event := model.IssueEvent{ID: "e", IssueID: "a"}

	prev := model.Export{
		Issues:   []model.Issue{before},
		Labels:   []model.Label{kept},
		Comments: []model.Comment{comment},
		Events:   []model.IssueEvent{event},
	}
	next := prev
	next.Issues = []model.Issue{after}
	next.Labels = []model.Label{kept, added}

	got := declaredDelta(t, prev, next)
	if !got.issues.empty() {
		t.Fatalf("issues delta = remove %v add %v, want no work: a label is not an issues column", got.issues.remove, got.issues.add)
	}
	if len(got.labels.remove) != 0 || len(got.labels.add) != 1 || got.labels.add[0] != added {
		t.Fatalf("labels delta = remove %v add %v, want exactly %v added", got.labels.remove, got.labels.add, added)
	}
	// The cascade an issue rewrite would have dragged. Its emptiness is what
	// makes the delta proportional to the change instead of to the backlog.
	if !rowsOf(t, got, model.Comments()).empty() || !rowsOf(t, got, model.Events()).empty() {
		t.Fatalf("cascade tables = comments %+v events %+v, want no work: the issue row never moved", rowsOf(t, got, model.Comments()), rowsOf(t, got, model.Events()))
	}
}

// TestExportDeltaLeavesAnEpicsRowAloneWhenAChildCloses pins the second half. A
// container's state is composed from its children (model.HydrateAllOf), so
// closing one child moves the EPIC's value too — while the epic's row holds a
// NULL status and no closed_at and does not move at all. Diffing values would
// rewrite the epic on every child transition, which on a real backlog is
// exactly the shape of change a folded commit makes.
func TestExportDeltaLeavesAnEpicsRowAloneWhenAChildCloses(t *testing.T) {
	t.Parallel()
	openChild := hydratedIssue(t, model.Issue{ID: "child", IssueType: model.TypeTask, Title: "c"}, "open")
	closedChild := hydratedIssue(t, model.Issue{ID: "child", IssueType: model.TypeTask, Title: "c"}, "closed")

	epic := model.Issue{ID: "epic", IssueType: model.TypeEpic, Title: "e"}
	comment := model.Comment{ID: "c1", IssueID: "epic", Body: "untouched"}

	prev := model.Export{
		Issues:   []model.Issue{hydratedEpic(t, epic, openChild), openChild},
		Comments: []model.Comment{comment},
	}
	next := model.Export{
		Issues:   []model.Issue{hydratedEpic(t, epic, closedChild), closedChild},
		Comments: []model.Comment{comment},
	}

	got := declaredDelta(t, prev, next)
	if len(got.issues.change) != 1 || got.issues.change[0].now.ID != "child" || len(got.issues.remove) != 0 || len(got.issues.add) != 0 {
		t.Fatalf("issues delta = %+v, want the child alone written in place: an epic's row is invariant to its children", got.issues)
	}
}

// TestExportDeltaDropsARemovedIssueWithoutResurrectingItsChildren checks the
// deletion direction: the issue goes, and nothing that hung off it is queued
// for re-insertion (which would fail the foreign key) or for deletion (which
// the cascade already did).
func TestExportDeltaDropsARemovedIssueWithoutResurrectingItsChildren(t *testing.T) {
	t.Parallel()
	gone := hydratedIssue(t, model.Issue{ID: "gone", IssueType: model.TypeTask}, "open")
	stays := hydratedIssue(t, model.Issue{ID: "stays", IssueType: model.TypeTask}, "open")
	prev := model.Export{
		Issues:   []model.Issue{gone, stays},
		Comments: []model.Comment{{ID: "c", IssueID: "gone"}},
		Events:   []model.IssueEvent{{ID: "e", IssueID: "gone"}},
	}
	next := model.Export{Issues: []model.Issue{stays}}

	got := declaredDelta(t, prev, next)
	if len(got.issues.remove) != 1 || got.issues.remove[0] != "gone" {
		t.Fatalf("issue removals = %v, want [gone]", got.issues.remove)
	}
	if len(got.issues.add) != 0 {
		t.Fatalf("issue additions = %v, want none", got.issues.add)
	}
	if !rowsOf(t, got, model.Comments()).empty() || !rowsOf(t, got, model.Events()).empty() {
		t.Fatalf("children delta = comments %+v events %+v, want no work: the cascade owns them", rowsOf(t, got, model.Comments()), rowsOf(t, got, model.Events()))
	}
}

// A model.Issue can be SPELLED as a bare literal but not READ as one: its
// lifecycle is unexported and hydration-only, so every accessor issueRowValues
// reaches through — statusForStorage, ClosedAtValue, ResolutionValue — panics on
// an issue that never crossed a hydrator. That panic is the loud failure arm of
// the model's hydration boundary, not a gap to soften here
// [LAW:parse-dont-validate]: a fixture must cross the same boundary the store's
// read path crosses, because every issue the delta ever sees comes from Export.
//
// Leaf and container are two constructions, not one with a flag: a leaf hydrates
// from its own status, a container from its children. The model cuts there
// (HydrateStatus vs HydrateAllOf) and so do these, so no call site has to pass an
// argument that means nothing to it. [LAW:decomposition]

// hydratedIssue returns a leaf issue carrying the given status.
func hydratedIssue(t *testing.T, issue model.Issue, status model.StatusName) model.Issue {
	t.Helper()
	hydrated, err := model.HydrateStatus(issue, model.StatusView{Value: status}, model.DefaultStatuses())
	if err != nil {
		t.Fatalf("HydrateStatus(%s): %v", issue.ID, err)
	}
	return hydrated
}

// hydratedEpic returns a container issue whose lifecycle is composed from the
// given children — the shape that makes an epic's VALUE move whenever any child
// moves, while its persisted row stands still.
func hydratedEpic(t *testing.T, issue model.Issue, children ...model.Issue) model.Issue {
	t.Helper()
	states, err := model.StatesOf(children...)
	if err != nil {
		t.Fatalf("StatesOf(%s): %v", issue.ID, err)
	}
	hydrated, err := model.HydrateAllOf(issue, states)
	if err != nil {
		t.Fatalf("HydrateAllOf(%s): %v", issue.ID, err)
	}
	return hydrated
}

// deltaScenarioState is one backlog state in the sequence the equivalence test
// walks, named so a failure reports which transition broke.
type deltaScenarioState struct {
	name   string
	export model.Export
}

// buildDeltaScenarioStates drives a real store through the change shapes a
// folded chain produces — creation, field edits, comments, labels, relations,
// re-parenting, and removal — snapshotting the export after each. Building the
// states through the ordinary API rather than by hand keeps them valid,
// hydrated, and representative of what the replay will actually diff.
func buildDeltaScenarioStates(t *testing.T, ctx context.Context) []deltaScenarioState {
	t.Helper()
	st := openIssueStore(t, ctx)
	var states []deltaScenarioState
	snapshot := func(name string) {
		t.Helper()
		export, err := st.Export(ctx)
		if err != nil {
			t.Fatalf("export after %q: %v", name, err)
		}
		states = append(states, deltaScenarioState{name: name, export: export})
	}

	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic"), Lane: storage.DefaultLane, Topic: "delta", IssueType: "epic"})
	if err != nil {
		t.Fatalf("CreateIssue(epic): %v", err)
	}
	first, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("First"), Lane: storage.DefaultLane, Topic: "delta", IssueType: "task", ParentID: epic.ID, Placement: storage.RankBottom})
	if err != nil {
		t.Fatalf("CreateIssue(first): %v", err)
	}
	// A sub-epic, so first may be blocked by it below: between two leaves of
	// one epic a blocked-by edge is refused.
	second, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Second"), Lane: storage.DefaultLane, Topic: "delta", IssueType: "epic", ParentID: epic.ID, Placement: storage.RankBottom})
	if err != nil {
		t.Fatalf("CreateIssue(second): %v", err)
	}
	snapshot("epic with two children")

	if _, err := st.Apply(ctx, first.ID, storage.Change{Fields: storage.UpdateIssueInput{Lane: strptr("alpha")}}); err != nil {
		t.Fatalf("Apply(lane): %v", err)
	}
	snapshot("one field edited on one issue")

	if _, _, err := st.AddComment(ctx, storage.AddCommentInput{IssueID: first.ID, Body: storagetest.CommentBody(t, "a comment"), CreatedBy: "tester"}); err != nil {
		t.Fatalf("AddComment: %v", err)
	}
	snapshot("comment added")

	if _, err := st.Apply(ctx, second.ID, storage.AddLabel{Name: "urgent", Actor: "tester"}); err != nil {
		t.Fatalf("AddLabel: %v", err)
	}
	snapshot("label added")

	if _, err := st.AddRelation(ctx, storage.AddRelationInput{SrcID: first.ID, DstID: second.ID, Type: model.RelBlockedBy, CreatedBy: "tester"}); err != nil {
		t.Fatalf("AddRelation(blocks): %v", err)
	}
	snapshot("relation spanning two issues added")

	// Retitling the BLOCKING endpoint cascades the edge away — the case a
	// key-wise diff gets wrong — so the delta must restore it.
	if _, err := st.Apply(ctx, first.ID, storage.Change{Fields: storage.UpdateIssueInput{Title: strptr("First, retitled")}}); err != nil {
		t.Fatalf("Apply(title): %v", err)
	}
	snapshot("relation endpoint rewritten")

	third, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Third"), Lane: storage.DefaultLane, Topic: "delta", IssueType: "task", ParentID: epic.ID, Placement: storage.RankBottom})
	if err != nil {
		t.Fatalf("CreateIssue(third): %v", err)
	}
	snapshot("issue added")

	// Whole-row removal without a purge record has no ordinary API — routine
	// deletion is a soft DeletedAt stamp, and a purge leaves its record — but a
	// merge projection reaches it whenever an id exists on only one side, so
	// the delta must handle it. Derive that state by dropping the issue and
	// everything hanging off it from the last export, which is precisely the
	// shape merge.ThreeWay would hand the replay.
	states = append(states, deltaScenarioState{
		name:   "issue removed outright",
		export: withoutIssue(states[len(states)-1].export, third.ID),
	})

	// A purge as a merge hands it on: the record lands and every row of the
	// issue goes, its edge to the first issue and its label included.
	prev := states[len(states)-1].export
	purged := model.Purge{IssueID: second.ID, IssueCreatedAt: second.CreatedAt, PurgedAt: time.Date(2026, 10, 13, 0, 0, 0, 0, time.UTC), PurgedBy: "tester"}
	states = append(states, deltaScenarioState{
		name:   "issue purged",
		export: model.Declared().ApplyPurges(prev, append(slices.Clone(prev.Purges), purged)),
	})

	return states
}

// withoutIssue drops an issue and every row that hangs off it, producing the
// export a merge projection yields for an id that exists on only one side.
func withoutIssue(export model.Export, id model.ID) model.Export {
	export.Issues = filterRows(export.Issues, func(i model.Issue) bool { return i.ID != id })
	export.Relations = filterRows(export.Relations, func(r model.Relation) bool { return r.SrcID != id && r.DstID != id })
	export.Comments = filterRows(export.Comments, func(c model.Comment) bool { return c.IssueID != id })
	export.Labels = filterRows(export.Labels, func(l model.Label) bool { return l.IssueID != id })
	export.Events = filterRows(export.Events, func(e model.IssueEvent) bool { return e.IssueID != id })
	return export
}

// declaredDelta is the delta between two exports over the declared record
// collections.
func declaredDelta(t *testing.T, prev, next model.Export) exportDelta {
	t.Helper()
	delta, err := diffExports(model.Declared(), prev, next)
	if err != nil {
		t.Fatalf("diffExports: %v", err)
	}
	return delta
}

// rowsOf is the delta's work on one record collection's rows. A delta carries
// an entry for every declared collection, so one without c is a failure.
func rowsOf(t *testing.T, delta exportDelta, c model.Collection) tableDelta[model.RowKey, model.Row] {
	t.Helper()
	for _, r := range delta.records {
		if r.shape.Main.Table == c.Shape().Main.Table {
			return r.rows
		}
	}
	t.Fatalf("delta has no entry for %s", c.Name())
	return tableDelta[model.RowKey, model.Row]{}
}

// prev is a claim about what the tables hold, and every statement the delta
// runs names a row it read there. When prev holds a row the tables lack,
// writing its change or deleting it changes no row, and the delta fails naming
// the table and the key rather than landing a commit that silently lacks the
// change.
func TestADeltaFailsWhenARowItNamesIsAbsent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic"), Lane: storage.DefaultLane, Topic: "delta", IssueType: model.TypeEpic, Placement: storage.RankBottom})
	if err != nil {
		t.Fatalf("CreateIssue: %v", err)
	}
	live := exportOrFatal(t, ctx, st)

	ghost := epic
	ghost.ID = "test-ghost"
	retitled := ghost
	retitled.Title = "Retitled"
	changed := live
	changed.Issues = append(slices.Clone(live.Issues), ghost)
	changedNext := changed
	changedNext.Issues = append(slices.Clone(live.Issues), retitled)

	removed := live
	removed.Labels = append(slices.Clone(live.Labels), model.Label{IssueID: epic.ID, Name: "ghost"})

	for _, tc := range []struct {
		name       string
		prev, next model.Export
		want       string
	}{
		{"an issue written in place", changed, changedNext, "write issues [test-ghost]: changed 0 rows, want 1"},
		{"a label deleted", removed, live, "delete labels [" + string(epic.ID) + " ghost]: changed 0 rows, want 1"},
	} {
		if err := applyDeltaForTest(ctx, st, tc.prev, tc.next); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s, absent from the tables: error = %v, want one containing %q", tc.name, err, tc.want)
		}
	}
}

// applyDeltaForTest lands the prev->next transition on a store through the same
// pure diff and applier the replay uses, under the ordinary mutation pipeline.
func applyDeltaForTest(ctx context.Context, st *Store, prev, next model.Export) error {
	return st.withMutation(ctx, "apply delta", func(ctx context.Context, tx *sql.Tx) error {
		delta, err := diffExports(st.records, prev, next)
		if err != nil {
			return err
		}
		return applyExportDelta(ctx, tx, delta)
	})
}

// assertSameRows compares the two exports' ROWS. The envelope (workspace id,
// export timestamp) legitimately differs between two stores and is not what the
// delta is responsible for.
func assertSameRows(t *testing.T, step int, name string, want, got model.Export) {
	t.Helper()
	for _, table := range []struct {
		table string
		want  any
		got   any
	}{
		{"issues", want.Issues, got.Issues},
		{"relations", want.Relations, got.Relations},
		{"comments", want.Comments, got.Comments},
		{"labels", want.Labels, got.Labels},
		{"events", want.Events, got.Events},
		{"purges", want.Purges, got.Purges},
	} {
		if !reflect.DeepEqual(table.want, table.got) {
			t.Errorf("step %d (%s): %s after the delta differ from the full rewrite\n full rewrite: %+v\n       delta: %+v", step, name, table.table, table.want, table.got)
		}
	}
}

// A replay lands onto a head a newer schema migrated: an issues column, a
// column of a nested record table, and a table whose rows cascade from issues,
// none of which this binary names. The delta changes an issue, a label and an
// event's nested rows, and removes an issue. Every row the delta wrote in
// place, and every row it never touched, keeps the newer columns' values; the
// newer table keeps its rows, except the removed issue's, which cascade away
// as they would at any schema. The rows this binary names land as a full
// rewrite of next would leave them.
func TestADeltaLeavesWhatANewerSchemaAddedStanding(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	create := func(title, kind string, parent model.ID) model.ID {
		t.Helper()
		issue, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle(title), Lane: storage.DefaultLane, Topic: "delta", IssueType: model.IssueType(kind), ParentID: parent, Placement: storage.RankBottom})
		if err != nil {
			t.Fatalf("CreateIssue(%s): %v", title, err)
		}
		return issue.ID
	}
	epic := create("Epic", "epic", "")
	changed, kept, removed := create("Changed", "task", epic), create("Kept", "task", epic), create("Removed", "task", epic)
	if _, err := st.Apply(ctx, changed, storage.Change{Fields: storage.UpdateIssueInput{Title: strptr("Changed once")}}); err != nil {
		t.Fatalf("Apply(title): %v", err)
	}
	for _, id := range []model.ID{changed, kept} {
		if _, err := st.Apply(ctx, id, storage.AddLabel{Name: "keep", Actor: "first"}); err != nil {
			t.Fatalf("AddLabel(%s): %v", id, err)
		}
	}
	prev := exportOrFatal(t, ctx, st)

	for _, stmt := range []string{
		`ALTER TABLE issues ADD COLUMN future_note VARCHAR(64) NOT NULL DEFAULT 'unset'`,
		`UPDATE issues SET future_note = CONCAT('kept-', id)`,
		`ALTER TABLE issue_event_changes ADD COLUMN future_note VARCHAR(64) NOT NULL DEFAULT 'unset'`,
		`UPDATE issue_event_changes SET future_note = 'kept'`,
		`CREATE TABLE future_child (issue_id VARCHAR(191) PRIMARY KEY, FOREIGN KEY (issue_id) REFERENCES issues(id) ON DELETE CASCADE)`,
		`INSERT INTO future_child (issue_id) SELECT id FROM issues`,
	} {
		if _, err := st.db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}

	next := prev
	next.Issues = nil
	for _, issue := range prev.Issues {
		switch issue.ID {
		case removed:
		case changed:
			issue.Title = "Changed twice"
			next.Issues = append(next.Issues, issue)
		default:
			next.Issues = append(next.Issues, issue)
		}
	}
	next.Labels = nil
	for _, label := range prev.Labels {
		if label.IssueID == changed {
			label.CreatedBy = "second"
		}
		next.Labels = append(next.Labels, label)
	}
	next.Relations = filterRows(prev.Relations, func(r model.Relation) bool { return r.SrcID != removed && r.DstID != removed })
	next.Comments = filterRows(prev.Comments, func(c model.Comment) bool { return c.IssueID != removed })
	next.Events = nil
	var rewritten model.ID
	wantEventNotes := map[string]string{"zz_added": "unset"}
	for _, event := range prev.Events {
		switch {
		case event.IssueID == removed:
			continue
		case event.IssueID == changed && len(event.Changes) > 0 && rewritten == "":
			rewritten = event.ID
			for _, c := range event.Changes {
				wantEventNotes[c.Field] = "kept"
			}
			event.Changes = append(slices.Clone(event.Changes), model.FieldChange{Field: "zz_added", To: "added"})
			event.Changes[0].To = "rewritten"
		}
		next.Events = append(next.Events, event)
	}
	if rewritten == "" {
		t.Fatalf("no event of %s records a change to rewrite", changed)
	}

	if err := applyDeltaForTest(ctx, st, prev, next); err != nil {
		t.Fatalf("apply delta: %v", err)
	}

	wantStore := openIssueStore(t, ctx)
	if err := wantStore.rebuildFromExport(ctx, next, commitStamp{Message: "next"}); err != nil {
		t.Fatalf("rebuild next: %v", err)
	}
	assertSameRows(t, 0, "a delta onto a newer schema", exportOrFatal(t, ctx, wantStore), exportOrFatal(t, ctx, st))

	notes := map[model.ID]string{}
	rows, err := st.db.QueryContext(ctx, `SELECT id, future_note FROM issues`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id model.ID
		var note string
		if err := rows.Scan(&id, &note); err != nil {
			t.Fatal(err)
		}
		notes[id] = note
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, id := range []model.ID{epic, changed, kept} {
		if notes[id] != "kept-"+string(id) {
			t.Errorf("issues.future_note of %s = %q, want %q: the replay reset a column it does not name", id, notes[id], "kept-"+string(id))
		}
	}
	eventNotes := map[string]string{}
	eventRows, err := st.db.QueryContext(ctx, `SELECT field, future_note FROM issue_event_changes WHERE event_id = ? ORDER BY field`, string(rewritten))
	if err != nil {
		t.Fatal(err)
	}
	for eventRows.Next() {
		var field, note string
		if err := eventRows.Scan(&field, &note); err != nil {
			t.Fatal(err)
		}
		eventNotes[field] = note
	}
	if err := eventRows.Err(); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(eventNotes, wantEventNotes) {
		t.Errorf("issue_event_changes.future_note of %s = %v, want %v: each row the event kept keeps its value, the added one takes the default", rewritten, eventNotes, wantEventNotes)
	}
	var children []model.ID
	childRows, err := st.db.QueryContext(ctx, `SELECT issue_id FROM future_child ORDER BY issue_id`)
	if err != nil {
		t.Fatal(err)
	}
	for childRows.Next() {
		var id model.ID
		if err := childRows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		children = append(children, id)
	}
	if err := childRows.Err(); err != nil {
		t.Fatal(err)
	}
	want := []model.ID{epic, changed, kept}
	slices.Sort(want)
	if !slices.Equal(children, want) {
		t.Errorf("future_child rows = %v, want %v: only the removed issue's row cascades away", children, want)
	}
}

// A record's rows are counted under their own tables, by the diff its write
// runs: an added record is its main row and every nested row, a changed one is
// what each of its tables' diffs writes, its main row only when the main row's
// own cells changed, and a removed one is its main row, whose nested rows
// cascade with it.
func TestARecordsRowsAreCountedUnderTheirOwnTables(t *testing.T) {
	t.Parallel()
	named := func(name string) model.ColumnSpec { return model.ColumnSpec{Name: name, Kind: model.TextColumn} }
	shape := model.TableShape{
		Main:   model.Shape{Table: "parents", Columns: []model.ColumnSpec{named("id"), named("v")}, Key: []string{"id"}},
		Nested: []model.Shape{{Table: "kids", Columns: []model.ColumnSpec{named("parent"), named("n"), named("v")}, Key: []string{"parent", "n"}, Parent: "parent"}},
	}
	cells := func(texts ...string) model.Cells {
		row := make(model.Cells, len(texts))
		for i, text := range texts {
			row[i] = model.TextCell(text)
		}
		return row
	}
	records := func(main, kids []model.Cells) []model.Row {
		t.Helper()
		stored, orphans := shape.Group(main, [][]model.Cells{kids})
		if len(orphans) > 0 {
			t.Fatalf("orphans %v", orphans)
		}
		rows := make([]model.Row, len(stored))
		for i, s := range stored {
			rows[i] = model.Row{Key: shape.Main.KeyOf(s.Cells), Stored: s}
		}
		return rows
	}
	live := records(
		[]model.Cells{cells("a", "1"), cells("b", "1"), cells("c", "1")},
		[]model.Cells{cells("a", "1", "x"), cells("a", "2", "x"), cells("b", "1", "x"), cells("c", "1", "x")})
	wanted := records(
		[]model.Cells{cells("a", "1"), cells("b", "2"), cells("d", "1")},
		[]model.Cells{cells("a", "1", "y"), cells("a", "3", "x"), cells("b", "1", "x"), cells("d", "1", "x"), cells("d", "2", "x")})
	delta := exportDelta{records: []recordDelta{{shape: shape, rows: diffTable(live, wanted, func(r model.Row) model.RowKey { return r.Key }, sameStored)}}}

	// a keeps its main row and changes, drops and adds one nested row each;
	// b changes only its main row; c goes, its nested row cascading; d lands
	// with two nested rows.
	want := map[string]storage.RowWrites{
		"issues": {}, "relations": {}, "labels": {},
		"parents": {Removed: 1, Changed: 1, Added: 1},
		"kids":    {Removed: 1, Changed: 1, Added: 3},
	}
	if got := delta.rowWrites(); !maps.Equal(got, want) {
		t.Fatalf("rowWrites() = %+v, want %+v", got, want)
	}
}

// A replay reports, by table, every row its landings removed, wrote in place
// and added, summed over the landings, every table present and zero where no
// landing touched it: a retitle is one issue written in place, a new label is
// one label added.
func TestASpineWriterCountsTheRowsItsLandingsWrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic"), Lane: storage.DefaultLane, Topic: "delta", IssueType: model.TypeEpic, Placement: storage.RankBottom})
	if err != nil {
		t.Fatalf("CreateIssue: %v", err)
	}
	if _, err := st.db.ExecContext(ctx, `CALL DOLT_BRANCH('spine')`); err != nil {
		t.Fatalf("branch the spine: %v", err)
	}
	writer, err := st.newSpineWriter(ctx, "spine")
	if err != nil {
		t.Fatalf("newSpineWriter: %v", err)
	}
	retitled := writer.landed
	retitled.Issues = slices.Clone(writer.landed.Issues)
	for i := range retitled.Issues {
		retitled.Issues[i].Title = "Retitled"
	}
	if _, err := writer.land(ctx, retitled, commitStamp{Message: "retitle"}, nil); err != nil {
		t.Fatalf("land(retitle): %v", err)
	}
	labelled := writer.landed
	labelled.Labels = append(slices.Clone(writer.landed.Labels), model.Label{IssueID: epic.ID, Name: "added", CreatedAt: time.Unix(0, 0).UTC(), CreatedBy: "test"})
	if _, err := writer.land(ctx, labelled, commitStamp{Message: "label"}, nil); err != nil {
		t.Fatalf("land(label): %v", err)
	}

	want := map[string]storage.RowWrites{"issues": {Changed: 1}, "relations": {}, "labels": {Added: 1}}
	for _, c := range model.Declared().All() {
		for _, table := range append([]model.Shape{c.Shape().Main}, c.Shape().Nested...) {
			want[table.Table] = storage.RowWrites{}
		}
	}
	if !maps.Equal(writer.rows, want) {
		t.Fatalf("rows = %+v, want %+v", writer.rows, want)
	}
}
