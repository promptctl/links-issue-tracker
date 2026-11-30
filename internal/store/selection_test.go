package store

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/suiteenv"
)

// selecting is the listing of what text selects, read against the real clock.
func selecting(t testing.TB, text string) storage.Listing {
	t.Helper()
	sel, err := storage.ParseSelector(text, time.Now())
	if err != nil {
		t.Fatalf("ParseSelector(%q) error = %v", text, err)
	}
	return storage.Listing{Selection: storage.Selection{Selector: sel}}
}

// A selection that reads an epic's state reads it from the walk hydration
// reads, and an epic on a stored loop has no state to read. So the selection
// refuses, naming the loop, wherever in it the state is read — and whether or
// not the looped epics are among what it selects, since every epic's state
// decides what it selects. A selection that reads no state has nothing the
// loop decides, and answers. The in-memory engine refuses a loop at the write,
// so this is the one engine that can hold one.
func TestASelectionReadingAStateRefusesAStoredLoop(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), suiteenv.StallBound)
	defer cancel()
	st := openIssueStore(t, ctx)
	loop := parentChain(t, ctx, st, "E", "F")
	parentChain(t, ctx, st, "Outside")
	seedParentEdge(t, ctx, st, loop[0].ID, loop[1].ID)

	for _, text := range []string{"status=open", "status!=closed", "title=Outside status=open", "children(status=open)", "/issues(status=closed)/count=0"} {
		_, err := st.SelectIssueIDs(ctx, selecting(t, text).Selection)
		var refusal storage.ParentCycleError
		if !errors.As(err, &refusal) {
			t.Errorf("SelectIssueIDs(%q) over a loop error = %v, want a ParentCycleError", text, err)
			continue
		}
		if !slices.Contains(refusal.Cycle, loop[0].ID) || !slices.Contains(refusal.Cycle, loop[1].ID) || len(refusal.Cycle) != 2 {
			t.Errorf("SelectIssueIDs(%q) refusal names %v, want exactly %s and %s", text, refusal.Cycle, loop[0].ID, loop[1].ID)
		}
	}
	ids, err := st.SelectIssueIDs(ctx, selecting(t, "title=Outside").Selection)
	if err != nil || len(ids) != 1 {
		t.Errorf("SelectIssueIDs(title=Outside) = %v, %v; want the one issue, since no state is read", ids, err)
	}
}

// strayLeaf is one task whose row the test then writes as no writer would,
// the state a sync merge of two clones' cells can leave behind, which the
// in-memory engine cannot hold.
func strayLeaf(t *testing.T, ctx context.Context, st *Store, title, set string, args ...any) model.Issue {
	t.Helper()
	home := parentChain(t, ctx, st, title+" home")[0]
	issue, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle(title), Lane: storage.SharedLane, Topic: "stray", IssueType: "task", Placement: storage.RankBottom, ParentID: home.ID})
	if err != nil {
		t.Fatalf("CreateIssue(%s) error = %v", title, err)
	}
	if _, err := st.db.ExecContext(ctx, `UPDATE issues SET `+set+` WHERE id = ?`, append(args, issue.ID)...); err != nil {
		t.Fatalf("write %s on %s: %v", set, issue.ID, err)
	}
	return issue
}

func selectedIDs(t *testing.T, ctx context.Context, st *Store, selection storage.Selection) []model.ID {
	t.Helper()
	ids, err := st.SelectIssueIDs(ctx, selection)
	if err != nil {
		t.Fatalf("SelectIssueIDs error = %v", err)
	}
	return ids
}

// A row with both retention stamps is deleted, as model.RetentionFromTimestamps
// reads it, so the selection admits it exactly where Selection.Admits admits
// the issue hydration hands back.
func TestARowArchivedAndDeletedIsSelectedAsDeleted(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), suiteenv.StallBound)
	defer cancel()
	st := openIssueStore(t, ctx)
	stamp := model.StampText(time.Now())
	both := strayLeaf(t, ctx, st, "Both", "archived_at = ?, deleted_at = ?", stamp, stamp)
	hydrated, err := st.GetIssue(ctx, both.ID)
	if err != nil {
		t.Fatalf("GetIssue error = %v", err)
	}
	for _, universe := range []storage.Selection{{}, {IncludeArchived: true}, {IncludeDeleted: true}, {IncludeArchived: true, IncludeDeleted: true}} {
		universe.Selector = selecting(t, "title=Both").Selector
		got := selectedIDs(t, ctx, st, universe)
		if want := universe.Admits(hydrated.Retention()); slices.Contains(got, both.ID) != want {
			t.Errorf("SelectIssueIDs(archived %v, deleted %v) = %v; want the row selected: %v", universe.IncludeArchived, universe.IncludeDeleted, got, want)
		}
	}
}

// A close's time and resolution on a row that is not closed are cells the
// model reads as no value (lifecycle.NewStatus), so a selection reads them as
// none too, and answers as hydration does.
func TestTheClosePayloadOfAnUnclosedRowIsNoValue(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), suiteenv.StallBound)
	defer cancel()
	st := openIssueStore(t, ctx)
	stray := strayLeaf(t, ctx, st, "Reopened", "resolution = 'wontfix', closed_at = ?", model.StampText(time.Now().Add(-time.Hour)))
	hydrated, err := st.GetIssue(ctx, stray.ID)
	if err != nil {
		t.Fatalf("GetIssue error = %v", err)
	}
	if hydrated.ResolutionValue() != nil || hydrated.ClosedAtValue() != nil {
		t.Fatalf("hydrated open row has resolution %v, closed at %v; want neither", hydrated.ResolutionValue(), hydrated.ClosedAtValue())
	}
	for text, want := range map[string]bool{
		"title=Reopened resolution=wontfix":  false,
		"title=Reopened resolution":          false,
		"title=Reopened !resolution":         true,
		"title=Reopened closed_at<now":       false,
		"title=Reopened !closed_at":          true,
		"title=Reopened resolution!=wontfix": true,
	} {
		if got := selectedIDs(t, ctx, st, selecting(t, text).Selection); slices.Contains(got, stray.ID) != want {
			t.Errorf("SelectIssueIDs(%q) = %v; want the row selected: %v", text, got, want)
		}
	}
}

// A leaf counts in its epic's progress as itself, as the model counts it
// (model.ProgressOf), whatever a stored edge files under it. Only a restore
// or an older lit leaves an issue under a leaf, which the in-memory engine
// cannot hold, so the walk is held to the model here: it descends only
// through containers.
func TestAnEpicCountsALeafAsItselfWhateverIsFiledUnderIt(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), suiteenv.StallBound)
	defer cancel()
	st := openIssueStore(t, ctx)
	epic := parentChain(t, ctx, st, "Holder")[0]
	create := func(title string) model.Issue {
		t.Helper()
		issue, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle(title), Lane: storage.SharedLane, Topic: "hier", IssueType: "task", ParentID: epic.ID, Placement: storage.RankBottom})
		if err != nil {
			t.Fatalf("CreateIssue(%s) error = %v", title, err)
		}
		return issue
	}
	leaf, under := create("Finished"), create("Filed under")
	if _, err := st.Apply(ctx, leaf.ID, storage.Change{Action: model.Done{}, Actor: "ada"}); err != nil {
		t.Fatalf("Apply(done) error = %v", err)
	}
	if _, err := st.db.ExecContext(ctx, `UPDATE relations SET dst_id = ? WHERE src_id = ? AND type = 'parent-child'`, leaf.ID, under.ID); err != nil {
		t.Fatalf("file %s under %s: %v", under.ID, leaf.ID, err)
	}
	hydrated, err := st.GetIssue(ctx, epic.ID)
	if err != nil {
		t.Fatalf("GetIssue error = %v", err)
	}
	if got := hydrated.Progress(); got.Total != 1 || got.Closed != 1 {
		t.Fatalf("epic progress = %+v; want its one leaf, closed", got)
	}
	if got := selectedIDs(t, ctx, st, selecting(t, "title=Holder status=closed").Selection); !slices.Contains(got, epic.ID) {
		t.Errorf("SelectIssueIDs(title=Holder status=closed) = %v; want the epic, whose one leaf is closed", got)
	}
}

// A redirect target is what a closed duplicate or superseded issue points to;
// beside no resolution that redirects, the model reads none
// (lifecycle.NewStatus), though the schema's CHECK lets the cell stand. A
// selection reads it as none too.
func TestARedirectTargetBesideNoRedirectingResolutionIsNoValue(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), suiteenv.StallBound)
	defer cancel()
	st := openIssueStore(t, ctx)
	target := parentChain(t, ctx, st, "Canonical")[0]
	stray := strayLeaf(t, ctx, st, "Pointing", "status = 'closed', closed_at = ?, resolution = NULL, redirect_target = ?", model.StampText(time.Now()), target.ID)
	hydrated, err := st.GetIssue(ctx, stray.ID)
	if err != nil {
		t.Fatalf("GetIssue error = %v", err)
	}
	if hydrated.RedirectTargetValue() != nil {
		t.Fatalf("hydrated row has redirect target %v; want none beside no resolution", *hydrated.RedirectTargetValue())
	}
	for text, want := range map[string]bool{
		"title=Pointing redirect_target":                    false,
		"title=Pointing redirect_target=" + target.ID.Raw(): false,
		"title=Pointing !redirect_target":                   true,
	} {
		if got := selectedIDs(t, ctx, st, selecting(t, text).Selection); slices.Contains(got, stray.ID) != want {
			t.Errorf("SelectIssueIDs(%q) = %v; want the row selected: %v", text, got, want)
		}
	}
}
