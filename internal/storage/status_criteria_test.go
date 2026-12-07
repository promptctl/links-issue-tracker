package storage_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

func spelled(criteria []storage.StatusCriterion) []string {
	out := make([]string, len(criteria))
	for i, c := range criteria {
		out[i] = c.String()
	}
	return out
}

// ParseStatusCriteria is the one place a status filter is spelled out, so the
// --status flag and the query grammar's status: term inherit exactly these
// answers. One comma-joined argument and repeated arguments land on the same
// criteria, in the caller's order, repeats kept.
func TestParseStatusCriteriaAcceptsBothSpellingsOfAFilter(t *testing.T) {
	tests := []struct {
		name   string
		inputs []string
		want   []string
	}{
		{"absent", nil, []string{}},
		{"one name", []string{"open"}, []string{"open"}},
		{"one category", []string{"active"}, []string{"active"}},
		{"comma-joined", []string{"finished,review"}, []string{"finished", "review"}},
		{"repeated", []string{"finished", "review"}, []string{"finished", "review"}},
		{"repeated and comma-joined together", []string{"finished,review", "open"}, []string{"finished", "review", "open"}},
		{"spaces around terms", []string{" finished , review "}, []string{"finished", "review"}},
		{"caller order preserved", []string{"review,not_started,closed"}, []string{"review", "not_started", "closed"}},
		{"repeats pass through", []string{"open,open"}, []string{"open", "open"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := storage.ParseStatusCriteria(tt.inputs...)
			if err != nil {
				t.Fatalf("ParseStatusCriteria(%q) error = %v", tt.inputs, err)
			}
			if !slices.Equal(spelled(got), tt.want) {
				t.Fatalf("ParseStatusCriteria(%q) = %q, want %q", tt.inputs, spelled(got), tt.want)
			}
		})
	}
	got, err := storage.ParseStatusCriteria("not_started,active,finished")
	if err != nil {
		t.Fatalf("ParseStatusCriteria(categories) error = %v", err)
	}
	if want := storage.CategoryCriteria(model.CategoryNotStarted, model.CategoryActive, model.CategoryFinished); !slices.Equal(got, want) {
		t.Fatalf("category tokens parsed to %q, want the category criteria", spelled(got))
	}
}

// Every term goes through the status-name gate and none is skipped, so a typo
// anywhere in a filter is loud: an empty term never means "no filter".
// [LAW:no-silent-failure]
func TestParseStatusCriteriaRejectsAnyBadTerm(t *testing.T) {
	for _, inputs := range [][]string{
		{"Open"},
		{"open,Open"},    // a good term must not launder a bad one
		{"Open,open"},    // nor in the other order
		{"open", "Open"}, // nor across repeated arguments
		{""},             // `status:` with nothing after it
		{"open,"},        // a trailing comma is a dropped value, not an empty filter
		{","},
		{"open,,closed"}, // nor a hole in the middle
		{"9lives"},
	} {
		if _, err := storage.ParseStatusCriteria(inputs...); err == nil {
			t.Fatalf("ParseStatusCriteria(%q) error = nil, want a refusal", inputs)
		}
	}
}

// A name the workspace's set does not define is refused where the set is
// known, since nothing can stand in it; a category always passes.
func TestCheckStatusCriteriaRefusesANameTheSetLacks(t *testing.T) {
	custom, err := model.NewStatusSet([]string{"todo"}, []string{"doing", "qa"}, []string{"shipped"}, nil)
	if err != nil {
		t.Fatalf("NewStatusSet() error = %v", err)
	}
	ok, err := storage.ParseStatusCriteria("qa,active,finished")
	if err != nil {
		t.Fatal(err)
	}
	if err := storage.CheckStatusCriteria(custom, ok); err != nil {
		t.Fatalf("CheckStatusCriteria(qa, active, finished) error = %v, want none", err)
	}
	unknown, err := storage.ParseStatusCriteria("active,review")
	if err != nil {
		t.Fatal(err)
	}
	var refused model.UnknownStatusError
	if err := storage.CheckStatusCriteria(custom, unknown); !errors.As(err, &refused) || refused.Name != "review" {
		t.Fatalf("CheckStatusCriteria(active, review) error = %v, want UnknownStatusError naming review", err)
	}
}

// A category criterion matches every ticket and epic standing in it, the
// epic by the category its children fold to; a name matches a ticket in that
// status and never an epic, which holds none.
func TestFilterByStatusMatchesCategoriesAndNames(t *testing.T) {
	custom, err := model.NewStatusSet([]string{"todo", "icebox"}, []string{"doing", "qa"}, []string{"shipped", "dropped"}, nil)
	if err != nil {
		t.Fatalf("NewStatusSet() error = %v", err)
	}
	leaf := func(id model.ID, status model.StatusName) model.Issue {
		issue, err := model.HydrateStatus(model.Issue{ID: id, IssueType: model.TypeTask}, model.StatusView{Value: status}, custom)
		if err != nil {
			t.Fatalf("HydrateStatus(%s) error = %v", id, err)
		}
		return issue
	}
	icebox, qa, dropped := leaf("icebox", "icebox"), leaf("qa", "qa"), leaf("dropped", "dropped")
	states, err := model.StatesOf(icebox, qa)
	if err != nil {
		t.Fatalf("StatesOf() error = %v", err)
	}
	epic, err := model.HydrateAllOf(model.Issue{ID: "epic", IssueType: model.TypeEpic}, states)
	if err != nil {
		t.Fatalf("HydrateAllOf() error = %v", err)
	}
	issues := []model.Issue{icebox, qa, dropped, epic}
	for _, tc := range []struct {
		filter string
		want   []model.ID
	}{
		{"active", []model.ID{"qa", "epic"}},
		{"not_started", []model.ID{"icebox"}},
		{"finished", []model.ID{"dropped"}},
		{"qa", []model.ID{"qa"}},
		{"icebox,finished", []model.ID{"icebox", "dropped"}},
	} {
		criteria, err := storage.ParseStatusCriteria(tc.filter)
		if err != nil {
			t.Fatalf("ParseStatusCriteria(%q) error = %v", tc.filter, err)
		}
		var got []model.ID
		for _, issue := range storage.FilterByStatus(issues, criteria) {
			got = append(got, issue.ID)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("FilterByStatus(%s) = %v, want %v", tc.filter, got, tc.want)
		}
	}
	if got := storage.FilterByStatus(issues, nil); len(got) != len(issues) {
		t.Errorf("FilterByStatus(no criteria) kept %d of %d issues, want all", len(got), len(issues))
	}
}
