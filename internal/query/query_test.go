package query

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

func boolPtr(b bool) *bool { return &b }

// TestQueryTokenSupersetOfDiscreteFlags is the acceptance: for every filtering
// or list-shaping dimension `lit ls` exposes as a discrete flag, the --query
// token form must produce the identical storage.ListIssuesFilter the flag
// produces. Each want filter below is exactly what runList assembles from the
// named flag; the token column is the superset claim. Every dimension sits in
// the one table so a future token drop is caught here, not in the field.
func TestQueryTokenSupersetOfDiscreteFlags(t *testing.T) {
	// flagStatuses is the status filter runList assembles from --status.
	flagStatuses := func(t *testing.T, value string) []storage.StatusCriterion {
		t.Helper()
		criteria, err := storage.ParseStatusCriteria(value)
		if err != nil {
			t.Fatalf("ParseStatusCriteria(%q) error = %v", value, err)
		}
		return criteria
	}
	updatedTS, err := time.Parse(time.RFC3339, "2026-03-07T10:00:00Z")
	if err != nil {
		t.Fatalf("time.Parse setup error = %v", err)
	}
	updatedUTC := updatedTS.UTC()

	cases := []struct {
		name  string
		flag  string // the discrete flag this token mirrors, for the failure message
		query string
		want  storage.ListIssuesFilter
	}{
		{"status", "--status open", "status:open", storage.ListIssuesFilter{Statuses: flagStatuses(t, "open")}},
		{"status category", "--status active", "status:active", storage.ListIssuesFilter{Statuses: storage.CategoryCriteria(model.CategoryActive)}},
		// The superset claim has to hold at every arity, not just one value. Both
		// spellings route through storage.ParseStatusCriteria, so this row fails
		// the moment one grammar grows a comma rule the other does not.
		{"status set", "--status finished,review", "status:finished,review", storage.ListIssuesFilter{Statuses: flagStatuses(t, "finished,review")}},
		{"type", "--type task", "type:task", storage.ListIssuesFilter{IssueTypes: []model.IssueType{model.TypeTask}}},
		{"type set", "--type bug,task", "type:bug,task", storage.ListIssuesFilter{IssueTypes: []model.IssueType{model.TypeBug, model.TypeTask}}},
		{"assignee", "--assignee bmf", "assignee:bmf", storage.ListIssuesFilter{Assignees: []string{"bmf"}}},
		{"assignee set", "--assignee ann,bob", "assignee:ann,bob", storage.ListIssuesFilter{Assignees: []string{"ann", "bob"}}},
		{"search", "--search login", "login", storage.ListIssuesFilter{SearchTerms: []string{"login"}}},
		{"ids", "--ids issue-123", "id:issue-123", storage.ListIssuesFilter{IDs: []model.ID{"issue-123"}}},
		{"ids set", "--ids issue-123,issue-456", "id:issue-123,issue-456", storage.ListIssuesFilter{IDs: []model.ID{"issue-123", "issue-456"}}},
		{"parent", "--parent epic-1", "parent:epic-1", storage.ListIssuesFilter{ParentIDs: []model.ID{"epic-1"}}},
		{"parent set", "--parent epic-1,epic-2", "parent:epic-1,epic-2", storage.ListIssuesFilter{ParentIDs: []model.ID{"epic-1", "epic-2"}}},
		{"labels", "--labels renderer", "label:renderer", storage.ListIssuesFilter{LabelsAll: []string{"renderer"}}},
		{"labels set", "--labels renderer,gpu", "label:renderer,gpu", storage.ListIssuesFilter{LabelsAll: []string{"renderer", "gpu"}}},
		{"has-comments", "--has-comments", "has:comments", storage.ListIssuesFilter{HasComments: boolPtr(true)}},
		{"updated-after", "--updated-after 2026-03-07T10:00:00Z", "updated>=2026-03-07T10:00:00Z", storage.ListIssuesFilter{UpdatedAfter: &updatedUTC}},
		{"updated-before", "--updated-before 2026-03-07T10:00:00Z", "updated<=2026-03-07T10:00:00Z", storage.ListIssuesFilter{UpdatedBefore: &updatedUTC}},
		{"archived", "--include-archived", "archived", storage.ListIssuesFilter{IncludeArchived: true}},
		{"deleted", "--include-deleted", "deleted", storage.ListIssuesFilter{IncludeDeleted: true}},
		{"sort", "--sort rank:asc", "sort:rank:asc", storage.ListIssuesFilter{SortBy: []storage.SortSpec{{Field: "rank", Desc: false}}}},
		{"limit", "--limit 5", "limit:5", storage.ListIssuesFilter{Limit: 5}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			parsed, err := Parse(tc.query)
			if err != nil {
				t.Fatalf("Parse(%q) error = %v", tc.query, err)
			}
			// Merge onto an empty base is the no-flags path: the query is the sole
			// source, so the result must equal the flag-built filter for %s.
			got, err := Merge(storage.ListIssuesFilter{}, parsed.Filter)
			if err != nil {
				t.Fatalf("Merge(empty, Parse(%q)) error = %v", tc.query, err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("--query %q produced %#v, want the %q form %#v", tc.query, got, tc.flag, tc.want)
			}
		})
	}
}

// TestQueryMultiTokenAppliesAllFourNewTokens exercises one query string
// carrying sort, limit, archived, and deleted together.
func TestQueryMultiTokenAppliesAllFourNewTokens(t *testing.T) {
	parsed, err := Parse(`sort:rank:asc limit:5 archived deleted`)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	got, err := Merge(storage.ListIssuesFilter{}, parsed.Filter)
	if err != nil {
		t.Fatalf("Merge() error = %v", err)
	}
	want := storage.ListIssuesFilter{
		SortBy:          []storage.SortSpec{{Field: "rank", Desc: false}},
		Limit:           5,
		IncludeArchived: true,
		IncludeDeleted:  true,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("multi-token query produced %#v, want %#v", got, want)
	}
}

// TestQueryRefusalsAreValidationErrors pins that every refusal of the query
// text is a model.ValidationError, so none draws retry advice. The name
// terms are the ones a regression would quietly turn into "no filter": an
// id:, parent: or label: naming nothing, or with a blank slot, must be loud
// rather than widen or narrow the listing. [LAW:no-silent-failure]
func TestQueryRefusalsAreValidationErrors(t *testing.T) {
	for _, term := range []string{`parent:`, `id:`, `label:`, `id:,`, `id:a,`, `label:" , "`, `type:bogus`, `type:bug,`, `status:Todo`, `status:open,`, `limit:lots`, `"unterminated`} {
		_, err := Parse(term)
		var refusal model.ValidationError
		if !errors.As(err, &refusal) {
			t.Fatalf("Parse(%s) error = %#v, want a model.ValidationError", term, err)
		}
	}
}

// TestQueryLimitRejectsNonInteger pins that a garbage limit is a loud error, not
// a silent fall-through to the uncapped default. [LAW:no-silent-failure]
func TestQueryLimitRejectsNonInteger(t *testing.T) {
	if _, err := Parse(`limit:lots`); err == nil {
		t.Fatal("expected error for non-integer limit")
	}
}

// TestQuerySortRejectsBadDirection pins that the sort: token reuses the store
// parser's rejection of an unknown direction rather than defaulting silently.
func TestQuerySortRejectsBadDirection(t *testing.T) {
	if _, err := Parse(`sort:rank:sideways`); err == nil {
		t.Fatal("expected error for unsupported sort direction")
	}
}

// TestQueryLimitRejectsNegative pins that a negative limit is a loud error, not
// a value silently swallowed by Merge's `> 0` guard or the store's `<= 0`
// uncap. [LAW:no-silent-failure]
func TestQueryLimitRejectsNegative(t *testing.T) {
	if _, err := Parse(`limit:-5`); err == nil {
		t.Fatal("expected error for negative limit")
	}
}

// TestQueryLimitZeroIsUncappedNotRejected pins that limit:0 stays legal: it is
// the uncapped default, matching `--limit 0`, so rejecting it would break the
// flag/query parity this grammar exists to provide.
func TestQueryLimitZeroIsUncappedNotRejected(t *testing.T) {
	parsed, err := Parse(`limit:0`)
	if err != nil {
		t.Fatalf("Parse(limit:0) error = %v; zero must be accepted as uncapped", err)
	}
	if parsed.Filter.Limit != 0 {
		t.Fatalf("Limit = %d, want 0 (uncapped)", parsed.Filter.Limit)
	}
}

// TestMergeSortByDedupsExactDuplicates pins that a sort key arriving from both
// grammars is absorbed once, like every other merged filter slice, rather than
// emitted twice. [LAW:one-type-per-behavior]
func TestMergeSortByDedupsExactDuplicates(t *testing.T) {
	base, err := Parse(`sort:rank:asc`)
	if err != nil {
		t.Fatalf("Parse(base) error = %v", err)
	}
	incoming, err := Parse(`sort:rank:asc`)
	if err != nil {
		t.Fatalf("Parse(incoming) error = %v", err)
	}
	merged, err := Merge(base.Filter, incoming.Filter)
	if err != nil {
		t.Fatalf("Merge() error = %v", err)
	}
	if len(merged.SortBy) != 1 {
		t.Fatalf("SortBy = %#v, want one entry (exact duplicate absorbed)", merged.SortBy)
	}
}

func TestParseBuildsFilterFromQueryExpression(t *testing.T) {
	result, err := Parse(`status:review type:task assignee:bmf has:comments updated>=2026-03-07T10:00:00Z "render contract" id:issue-123 label:renderer`)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if len(result.Filter.Statuses) != 1 || result.Filter.Statuses[0].String() != "review" {
		t.Fatalf("Statuses = %q", result.Filter.Statuses)
	}
	if len(result.Filter.IssueTypes) != 1 || result.Filter.IssueTypes[0] != "task" {
		t.Fatalf("IssueTypes = %q", result.Filter.IssueTypes)
	}
	if len(result.Filter.Assignees) != 1 || result.Filter.Assignees[0] != "bmf" {
		t.Fatalf("Assignees = %q", result.Filter.Assignees)
	}
	if result.Filter.HasComments == nil || !*result.Filter.HasComments {
		t.Fatalf("HasComments = %#v", result.Filter.HasComments)
	}
	if result.Filter.UpdatedAfter == nil {
		t.Fatal("UpdatedAfter is nil")
	}
	if len(result.Filter.SearchTerms) != 1 || result.Filter.SearchTerms[0] != "render contract" {
		t.Fatalf("SearchTerms = %#v", result.Filter.SearchTerms)
	}
	if len(result.Filter.IDs) != 1 || result.Filter.IDs[0] != "issue-123" {
		t.Fatalf("IDs = %#v", result.Filter.IDs)
	}
	if len(result.Filter.LabelsAll) != 1 || result.Filter.LabelsAll[0] != "renderer" {
		t.Fatalf("LabelsAll = %#v", result.Filter.LabelsAll)
	}
}

func TestMergeMultipleStatusesCombines(t *testing.T) {
	base, err := Parse(`status:open`)
	if err != nil {
		t.Fatalf("Parse(base) error = %v", err)
	}
	incoming, err := Parse(`status:closed`)
	if err != nil {
		t.Fatalf("Parse(incoming) error = %v", err)
	}
	merged, err := Merge(base.Filter, incoming.Filter)
	if err != nil {
		t.Fatalf("Merge() error = %v", err)
	}
	if len(merged.Statuses) != 2 {
		t.Fatalf("Statuses = %q, want [open closed]", merged.Statuses)
	}
}

// A status: term that spells a category is a category criterion, matching
// every ticket and epic in it; any other term is a status name.
func TestStatusTermIsACategoryOrAName(t *testing.T) {
	result, err := Parse(`status:finished,review`)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	got := result.Filter.Statuses
	if len(got) != 2 || got[0] != storage.CategoryCriterion(model.CategoryFinished) {
		t.Fatalf("Statuses = %q, want the finished category first", got)
	}
	for _, c := range model.Categories() {
		if got[1] == storage.CategoryCriterion(c) {
			t.Fatalf("status:review parsed as the %s category, want a status name", c)
		}
	}
	if got[1].String() != "review" {
		t.Fatalf("Statuses[1] = %q, want review", got[1])
	}
}

// A status: term that cannot be a status name is refused at the grammar seam;
// whether a well-spelled name is a status of the workspace is decided where
// the workspace's set is known.
func TestParseRejectsInvalidStatus(t *testing.T) {
	for _, term := range []string{`status:Todo`, `status:`, `status:open,`, `status:open,,closed`, `status:9lives`} {
		if _, err := Parse(term); err == nil {
			t.Fatalf("Parse(%s) error = nil, want an invalid status error", term)
		}
	}
}

// The type: term parses through the sealed gate: a typo'd type is an error at
// the grammar seam, never an empty result, and an empty value is not a
// silent no-op. [LAW:no-silent-failure]
func TestParseRejectsInvalidType(t *testing.T) {
	if _, err := Parse(`type:bogus`); err == nil {
		t.Fatal("expected invalid type error")
	}
	if _, err := Parse(`type:`); err == nil {
		t.Fatal("expected invalid type error for empty value")
	}
}
