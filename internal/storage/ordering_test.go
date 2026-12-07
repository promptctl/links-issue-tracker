package storage

import (
	"slices"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/model"
)

// The conformance suite asserts the trailing id key through each engine, but
// it inherits the order rows reach the fold in, and the Dolt engine hands them
// back in primary-key order — id order already — so there the rule's absence
// would pass. Here the rows arrive in the reverse of the answer and a stable
// sort keeps whatever order it is handed, so the tie-break is the only thing
// that can produce it.
func TestIssueOrderingBreaksTiesByIDWhateverOrderTheRowsArriveIn(t *testing.T) {
	handed := []model.Issue{{ID: "c", Title: "same"}, {ID: "b", Title: "same"}, {ID: "a", Title: "same"}}
	for _, desc := range []bool{false, true} {
		order, err := IssueOrdering([]SortSpec{{Field: "title", Desc: desc}}, RankAncestry{}, model.DefaultStatuses())
		if err != nil {
			t.Fatalf("IssueOrdering error = %v", err)
		}
		sorted := slices.Clone(handed)
		slices.SortStableFunc(sorted, order)
		got := make([]model.ID, 0, len(sorted))
		for _, issue := range sorted {
			got = append(got, issue.ID)
		}
		// Descending reverses the named key, never the tie-break.
		if want := []model.ID{"a", "b", "c"}; !slices.Equal(got, want) {
			t.Errorf("desc=%v: tied rows ordered %v, want %v", desc, got, want)
		}
	}
}

// Ordering by status orders by category as work moves through them, then by
// the set's declared order inside a category, never by the names' spelling:
// under this set `todo` sorts before `icebox` and `qa` before `doing`. An epic
// sorts by the category its children fold to, first within it.
func TestIssueOrderingByStatusFollowsCategoryThenDeclaredOrder(t *testing.T) {
	set, err := model.NewStatusSet([]string{"todo", "icebox"}, []string{"qa", "doing"}, []string{"shipped", "dropped"}, nil)
	if err != nil {
		t.Fatalf("NewStatusSet() error = %v", err)
	}
	leaf := func(id model.ID, status model.StatusName) model.Issue {
		issue, err := model.HydrateStatus(model.Issue{ID: id, IssueType: model.TypeTask}, model.StatusView{Value: status}, set)
		if err != nil {
			t.Fatalf("HydrateStatus(%s) error = %v", id, err)
		}
		return issue
	}
	doing, qa := leaf("f-doing", "doing"), leaf("e-qa", "qa")
	states, err := model.StatesOf(doing, leaf("x", "todo"))
	if err != nil {
		t.Fatalf("StatesOf() error = %v", err)
	}
	epic, err := model.HydrateAllOf(model.Issue{ID: "z-epic", IssueType: model.TypeEpic}, states)
	if err != nil {
		t.Fatalf("HydrateAllOf() error = %v", err)
	}
	handed := []model.Issue{leaf("a-dropped", "dropped"), doing, leaf("c-icebox", "icebox"), leaf("b-shipped", "shipped"), qa, leaf("d-todo", "todo"), epic}
	order, err := IssueOrdering([]SortSpec{{Field: "status"}}, RankAncestry{}, set)
	if err != nil {
		t.Fatalf("IssueOrdering error = %v", err)
	}
	sorted := slices.Clone(handed)
	slices.SortStableFunc(sorted, order)
	got := make([]model.ID, 0, len(sorted))
	for _, issue := range sorted {
		got = append(got, issue.ID)
	}
	if want := []model.ID{"d-todo", "c-icebox", "z-epic", "e-qa", "f-doing", "b-shipped", "a-dropped"}; !slices.Equal(got, want) {
		t.Errorf("ordered by status = %v, want %v", got, want)
	}
}
