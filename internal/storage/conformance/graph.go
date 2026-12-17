package conformance

import (
	"context"
	"reflect"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// theGraphAnswersAsTheEngineDoes pins ReadIssueGraph to its definition: one
// read of the whole store whose every answer is the answer the engine's own
// reads give. Issues is ListIssues of everything, Live is the live listing with
// GetRelationsByIDs' answer for each row, GetRelationsByIDs and DependencyOrder
// answer as the engine's do, and ParentByChild is the engine's.
//
// The fixture holds what a whole-store read could get wrong: containers nested
// two deep whose states read their children's, a finished and an archived
// child under a live epic, an archived epic and a deleted one (which frames
// nothing) each keeping a live child, dependencies that cross frames both ways
// and one on a finished issue, labels on epics their children inherit, a dependency of the deleted epic's child
// (which the deleted epic does not frame), a related-to edge no relation slot
// holds, and labels.
func theGraphAnswersAsTheEngineDoes(t *testing.T, ctx context.Context, st storage.Store, _ *clock) {
	create := func(title string, parent model.Issue, issueType model.IssueType, labels ...string) model.Issue {
		return mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle(title), Lane: storage.DefaultLane, Topic: "core", ParentID: parent.ID, IssueType: issueType, Labels: labels})
	}
	none := model.Issue{}
	outer := create("outer", none, model.TypeEpic, "infra")
	inner := create("inner", outer, model.TypeEpic, "ux")
	innerLive := create("inner live", inner, "", "perf")
	innerDone := create("inner done", inner, "")
	innerShelved := create("inner shelved", inner, "")
	outerLive := create("outer live", outer, "")
	other := create("other", none, model.TypeEpic)
	otherFirst := create("other first", other, "")
	otherSecond := create("other second", other, "", "ux", "perf")
	shelf := create("shelf", none, model.TypeEpic)
	shelved := create("shelved", shelf, "")
	gone := create("gone", none, model.TypeEpic)
	orphan := create("orphan", gone, "")
	for _, edge := range []storage.AddRelationInput{
		{SrcID: innerLive.ID, DstID: otherFirst.ID, Type: model.RelBlockedBy, CreatedBy: "ada"},
		{SrcID: otherSecond.ID, DstID: outerLive.ID, Type: model.RelBlockedBy, CreatedBy: "ada"},
		{SrcID: outerLive.ID, DstID: innerDone.ID, Type: model.RelBlockedBy, CreatedBy: "ada"},
		{SrcID: shelved.ID, DstID: innerLive.ID, Type: model.RelBlockedBy, CreatedBy: "ada"},
		{SrcID: otherFirst.ID, DstID: orphan.ID, Type: model.RelRelatedTo, CreatedBy: "ada"},
		{SrcID: orphan.ID, DstID: otherFirst.ID, Type: model.RelBlockedBy, CreatedBy: "ada"},
	} {
		if _, err := st.AddRelation(ctx, edge); err != nil {
			t.Fatalf("AddRelation(%+v): %v", edge, err)
		}
	}
	for _, change := range []struct {
		id     model.ID
		action model.Action
	}{{innerDone.ID, model.Done{}}, {innerShelved.ID, model.Archive{}}, {shelf.ID, model.Archive{}}, {gone.ID, model.Delete{}}} {
		if _, err := st.Apply(ctx, change.id, storage.Change{Action: change.action, Actor: "ada"}); err != nil {
			t.Fatalf("Apply(%s, %T) error = %v", change.id, change.action, err)
		}
	}

	graph, err := st.ReadIssueGraph(ctx)
	if err != nil {
		t.Fatalf("ReadIssueGraph error = %v", err)
	}
	everything := mustList(t, ctx, st, storage.ListIssuesFilter{IncludeArchived: true, IncludeDeleted: true})
	if got := graph.Issues(); !reflect.DeepEqual(got, everything) {
		t.Errorf("graph Issues = %+v\nwant ListIssues of every issue %+v", got, everything)
	}
	ids := make([]model.ID, len(everything))
	for i, issue := range everything {
		ids[i] = issue.ID
	}
	wantRelations, err := st.GetRelationsByIDs(ctx, append(ids, "missing-id"))
	if err != nil {
		t.Fatalf("GetRelationsByIDs error = %v", err)
	}
	gotRelations, err := graph.GetRelationsByIDs(ctx, append(ids, "missing-id"))
	if err != nil {
		t.Fatalf("graph GetRelationsByIDs error = %v", err)
	}
	if !reflect.DeepEqual(gotRelations, wantRelations) {
		t.Errorf("graph GetRelationsByIDs = %+v\nwant the engine's %+v", gotRelations, wantRelations)
	}
	live := mustList(t, ctx, st, storage.ListIssuesFilter{Statuses: storage.CategoryCriteria(model.CategoryNotStarted, model.CategoryActive)})
	wantLive := make([]storage.IssueRelations, len(live))
	for i, issue := range live {
		wantLive[i] = wantRelations[issue.ID]
	}
	if got := graph.Live(); !reflect.DeepEqual(got, wantLive) {
		t.Errorf("graph Live = %+v\nwant the live listing with each row's relations %+v", got, wantLive)
	}
	assertIssueIDs(t, "the live listing", live, []model.ID{outer.ID, inner.ID, innerLive.ID, outerLive.ID, other.ID, otherFirst.ID, otherSecond.ID, shelved.ID, orphan.ID})

	wantOrder, err := st.DependencyOrder(ctx)
	if err != nil {
		t.Fatalf("DependencyOrder error = %v", err)
	}
	gotOrder, err := graph.DependencyOrder(ctx)
	if err != nil {
		t.Fatalf("graph DependencyOrder error = %v", err)
	}
	if !reflect.DeepEqual(gotOrder.Constraints(), wantOrder.Constraints()) || !reflect.DeepEqual(gotOrder.Interleaved(), wantOrder.Interleaved()) {
		t.Errorf("graph DependencyOrder constraints %v, interleaved %v\nwant the engine's %v, %v", gotOrder.Constraints(), gotOrder.Interleaved(), wantOrder.Constraints(), wantOrder.Interleaved())
	}
	for _, dependent := range everything {
		for _, dependency := range everything {
			if got, want := gotOrder.Inverted(dependent, dependency), wantOrder.Inverted(dependent, dependency); got != want {
				t.Errorf("graph DependencyOrder Inverted(%s, %s) = %v, want the engine's %v", dependent.ID, dependency.ID, got, want)
			}
		}
	}

	wantParents, err := st.ParentByChild(ctx)
	if err != nil {
		t.Fatalf("ParentByChild error = %v", err)
	}
	if got := graph.ParentByChild(); !reflect.DeepEqual(got, wantParents) {
		t.Errorf("graph ParentByChild = %v, want the engine's %v", got, wantParents)
	}

	// The graph hands out copies: a caller that writes into what Live or
	// Issues returned has not changed what the next caller reads.
	first := graph.Live()
	first[0] = storage.IssueRelations{}
	if again := graph.Live(); !reflect.DeepEqual(again, wantLive) {
		t.Errorf("graph Live after a caller wrote into its answer = %+v, want it unchanged", again)
	}
	issues := graph.Issues()
	issues[0] = model.Issue{}
	if again := graph.Issues(); !reflect.DeepEqual(again, everything) {
		t.Errorf("graph Issues after a caller wrote into its answer = %+v, want it unchanged", again)
	}
}
