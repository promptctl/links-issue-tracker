package conformance

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/config/configtest"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// customStatuses is a set that shares no name with the default set, so a case
// run under it proves behavior by category, never by a default name.
const customStatuses = `
[statuses]
not_started = ["todo", "icebox"]
active = ["doing", "qa"]
finished = ["shipped", "dropped"]
`

// verbsFollowCategoriesUnderACustomSet: under a workspace's own statuses,
// create, start, done, close and open each enter the first status of their
// category, a start on active work reclaims it in place, a move stays inside
// a category and names the verb that crosses one, a move between finished
// statuses keeps the close, and listing and ordering read categories.
func verbsFollowCategoriesUnderACustomSet(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	configtest.Apply(t, st, customStatuses)
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.SharedLane, Topic: "core", IssueType: model.TypeEpic})
	work := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("work"), Lane: storage.SharedLane, Topic: "core", ParentID: epic.ID})
	idle := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("idle"), Lane: storage.SharedLane, Topic: "core", ParentID: epic.ID})
	if work.StatusName() != "todo" {
		t.Fatalf("create entered %q, want todo", work.StatusName())
	}
	apply := func(id model.ID, action model.Action) (model.Issue, error) {
		t.Helper()
		applied, err := st.Apply(ctx, id, storage.Change{Action: action, Actor: "ada"})
		return applied.Issue, err
	}
	must := func(issue model.Issue, err error) model.Issue {
		t.Helper()
		if err != nil {
			t.Fatalf("Apply error = %v", err)
		}
		return issue
	}

	if got := must(apply(work.ID, model.Start{Assignee: "ada"})).StatusName(); got != "doing" {
		t.Errorf("start entered %q, want doing", got)
	}
	var crossing model.CategoryMoveError
	if _, err := apply(idle.ID, model.Move{To: "doing"}); !errors.As(err, &crossing) {
		t.Errorf("move from todo to doing error = %v, want a CategoryMoveError naming lit start", err)
	}
	if got := must(apply(idle.ID, model.Move{To: "icebox"})).StatusName(); got != "icebox" {
		t.Errorf("move inside not started entered %q, want icebox", got)
	}
	if got := must(apply(work.ID, model.Move{To: "qa"})).StatusName(); got != "qa" {
		t.Errorf("move inside active entered %q, want qa", got)
	}
	if got := must(apply(work.ID, model.Start{Assignee: "ada"})).StatusName(); got != "qa" {
		t.Errorf("a start on active work moved it to %q, want it kept in qa", got)
	}
	assertState(t, ctx, st, epic.ID, model.CategoryActive, "one child active")

	listed := mustList(t, ctx, st, storage.ListIssuesFilter{Statuses: storage.CategoryCriteria(model.CategoryActive)})
	assertIssueIDs(t, "active category", listed, []model.ID{epic.ID, work.ID})
	byName, err := storage.ParseStatusCriteria("qa")
	if err != nil {
		t.Fatal(err)
	}
	assertIssueIDs(t, "status qa", mustList(t, ctx, st, storage.ListIssuesFilter{Statuses: byName}), []model.ID{work.ID})
	unknown, err := storage.ParseStatusCriteria("review")
	if err != nil {
		t.Fatal(err)
	}
	var undefined model.UnknownStatusError
	if _, err := st.ListIssues(ctx, storage.ListIssuesFilter{Statuses: unknown}); !errors.As(err, &undefined) {
		t.Errorf("listing by a status the set lacks error = %v, want an UnknownStatusError", err)
	}

	done := must(apply(work.ID, model.Done{}))
	if done.StatusName() != "shipped" || done.ClosedAtValue() == nil || done.ResolutionValue() != nil {
		t.Errorf("done left %q closed_at=%v resolution=%v; want shipped, a close time, no resolution", done.StatusName(), done.ClosedAtValue(), done.ResolutionValue())
	}
	dropped := must(apply(work.ID, model.Move{To: "dropped"}))
	if dropped.StatusName() != "dropped" || dropped.ClosedAtValue() == nil {
		t.Errorf("a move between finished statuses left %q closed_at=%v; want dropped with its close time kept", dropped.StatusName(), dropped.ClosedAtValue())
	}
	reopened := must(apply(work.ID, model.Reopen{}))
	if reopened.StatusName() != "todo" || reopened.ClosedAtValue() != nil {
		t.Errorf("open left %q closed_at=%v; want todo with no close time", reopened.StatusName(), reopened.ClosedAtValue())
	}
	closed := must(apply(idle.ID, model.Close{Outcome: model.Wontfix{}}))
	if closed.StatusName() != "shipped" || closed.ResolutionValue() == nil {
		t.Errorf("close left %q resolution=%v; want shipped with its resolution", closed.StatusName(), closed.ResolutionValue())
	}
}

// anApplyCarriesTicketsOntoItsStatuses: an apply that renames a status moves
// every ticket in it to the new name, one that removes a status leaves its
// tickets with no status (not started, close fields dropped), each move is a
// settle event in the ticket's history, and a ticket in a kept status is not
// touched.
func anApplyCarriesTicketsOntoItsStatuses(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.SharedLane, Topic: "core", IssueType: model.TypeEpic})
	renamed := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("renamed"), Lane: storage.SharedLane, Topic: "core", ParentID: epic.ID})
	removed := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("removed"), Lane: storage.SharedLane, Topic: "core", ParentID: epic.ID})
	kept := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("kept"), Lane: storage.SharedLane, Topic: "core", ParentID: epic.ID})
	for id, to := range map[model.ID]model.StatusName{renamed.ID: "review", removed.ID: "merge"} {
		if _, err := st.Apply(ctx, id, storage.Change{Action: model.Start{Assignee: "ada"}, Actor: "ada"}); err != nil {
			t.Fatalf("Apply start error = %v", err)
		}
		if _, err := st.Apply(ctx, id, storage.Change{Action: model.Move{To: to}, Actor: "ada"}); err != nil {
			t.Fatalf("Apply move error = %v", err)
		}
	}

	over, err := st.ConfigInForce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, moved, err := st.ApplyConfig(ctx, storage.ApplyConfigInput{By: "ada", Against: over, Content: configtest.Project(t, `
[statuses]
not_started = ["open"]
active = ["plan", "impl", "qa"]
finished = ["closed"]

[statuses.renamed_from]
qa = ["review"]
`)})
	if err != nil {
		t.Fatalf("ApplyConfig error = %v", err)
	}
	wantMoved := []model.StatusSettle{{IssueID: renamed.ID, From: "review", To: "qa"}, {IssueID: removed.ID, From: "merge", To: ""}}
	slices.SortFunc(wantMoved, func(a, b model.StatusSettle) int { return strings.Compare(a.IssueID.Raw(), b.IssueID.Raw()) })
	if !slices.Equal(moved, wantMoved) {
		t.Errorf("ApplyConfig moved %+v, want %+v", moved, wantMoved)
	}

	for id, want := range map[model.ID]model.StatusName{renamed.ID: "qa", removed.ID: "", kept.ID: "open"} {
		read, err := st.GetIssue(ctx, id)
		if err != nil {
			t.Fatalf("GetIssue error = %v", err)
		}
		if read.StatusName() != want {
			t.Errorf("%s after the apply is in %q, want %q", id, read.StatusName(), want)
		}
	}
	read, err := st.GetIssue(ctx, removed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if read.Category() != model.CategoryNotStarted {
		t.Errorf("a ticket whose status was removed stands %s, want not_started", read.Category())
	}
	settles := func(id model.ID) [][]model.FieldChange {
		var out [][]model.FieldChange
		for _, event := range mustEvents(t, ctx, st) {
			if event.IssueID == id && event.Action == model.ActionSettle {
				out = append(out, event.Changes)
			}
		}
		return out
	}
	for id, want := range map[model.ID][][]model.FieldChange{
		renamed.ID: {{{Field: "status", From: "review", To: "qa"}}},
		removed.ID: {{{Field: "status", From: "merge", To: ""}}},
		kept.ID:    nil,
	} {
		if got := settles(id); !slices.EqualFunc(got, want, slices.Equal[[]model.FieldChange]) {
			t.Errorf("%s settle events = %+v, want %+v", id, got, want)
		}
	}
}
