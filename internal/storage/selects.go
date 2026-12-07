package storage

import (
	"slices"
	"strings"

	"github.com/promptctl/links-issue-tracker/internal/model"
)

// IssueCriteria is a ListIssuesFilter reduced to the criteria that are
// properties of an issue itself, with the one step of selection that can fail
// — label canonicalization — already taken. [LAW:parse-dont-validate] the
// predicate below is therefore total: it answers yes or no about every issue
// and has no error to return.
//
// [LAW:decomposition] The joint is between what an issue IS and where it sits:
// status, type, assignee, labels, retention, text and timestamps are readable
// from the issue alone, while parentage and comment-presence are readable only
// from the graph around it. Everything on this side of the joint is shared, so
// a caller narrowing rows it already holds applies the SAME rule the store
// applies rather than a second, similar-looking one of its own.
// [LAW:single-enforcer]
type IssueCriteria struct {
	filter ListIssuesFilter
	labels []string
}

// ParseIssueCriteria canonicalizes the filter's label criteria. It rejects a
// label the vocabulary cannot express, which is the only way selection can
// fail. [LAW:no-silent-failure]
func ParseIssueCriteria(filter ListIssuesFilter) (IssueCriteria, error) {
	labels, err := model.CanonicalizeLabels(filter.LabelsAll)
	if err != nil {
		return IssueCriteria{}, err
	}
	return IssueCriteria{filter: filter, labels: labels}, nil
}

// Selects reports whether the issue satisfies every criterion the value
// carries: each criterion ANDs against the others, each slice ORs within
// itself. The zero value selects every live issue, so a caller asked to
// narrow on nothing runs the same path as one that was.
// [LAW:dataflow-not-control-flow]
//
// Live rather than everything, because retention is the one criterion whose
// empty value is not "no opinion": an unset IncludeArchived excludes archived
// issues rather than admitting them, so the zero value is already a filter.
// Every construction path runs through ParseIssueCriteria with a real filter,
// so nothing builds a raw zero value today -- but this comment is the contract
// that would tell someone it was safe to.
func (c IssueCriteria) Selects(issue model.Issue) bool {
	switch issue.Retention().(type) {
	case model.Archived:
		if !c.filter.IncludeArchived {
			return false
		}
	case model.Deleted:
		if !c.filter.IncludeDeleted {
			return false
		}
	}
	if !matchesStatuses(issue, c.filter.Statuses) {
		return false
	}
	if !matchesResolutions(issue, c.filter.Resolutions) {
		return false
	}
	if !matchesAny(string(issue.IssueType), issueTypeNames(c.filter.IssueTypes)) {
		return false
	}
	if len(c.filter.ExcludeIssueTypes) > 0 && matchesAny(string(issue.IssueType), issueTypeNames(c.filter.ExcludeIssueTypes)) {
		return false
	}
	if !matchesAny(issue.Assignee.Raw(), TrimmedNonEmpty(c.filter.Assignees)) {
		return false
	}
	if !matchesAny(issue.ID, TrimmedNonEmpty(c.filter.IDs)) {
		return false
	}
	if c.filter.UpdatedAfter != nil && issue.UpdatedAt.Before(*c.filter.UpdatedAfter) {
		return false
	}
	if c.filter.UpdatedBefore != nil && issue.UpdatedAt.After(*c.filter.UpdatedBefore) {
		return false
	}
	// A label is had by inheritance as well as carried, so the criterion
	// reads every label the issue has.
	if !HasEveryLabel(issue.AllLabels(), c.labels) {
		return false
	}
	for _, term := range c.filter.SearchTerms {
		if !matchesSearch(issue, term) {
			return false
		}
	}
	return true
}

// matchesAny reports whether value is in criteria, treating an empty criteria
// list as "do not constrain on this axis" — the zero value of every filter
// slice, and why a listing needs no mode flags to say it wants everything.
func matchesAny[T comparable](value T, criteria []T) bool {
	return len(criteria) == 0 || slices.Contains(criteria, value)
}

// matchesStatuses compares a category against the DERIVED category, never a
// stored one: a container's category is a reading of its children, so
// filtering on anything else would answer about an epic with a value nothing
// derives.
func matchesStatuses(issue model.Issue, wanted []StatusCriterion) bool {
	if len(wanted) == 0 {
		return true
	}
	for _, criterion := range wanted {
		if criterion.matches(issue) {
			return true
		}
	}
	return false
}

// matchesResolutions selects on the close outcome the lifecycle carries. An
// issue with no resolution — open, in progress, or closed as plain done —
// matches no non-empty criteria set.
func matchesResolutions(issue model.Issue, wanted []model.Resolution) bool {
	if len(wanted) == 0 {
		return true
	}
	resolution := issue.ResolutionValue()
	if resolution == nil {
		return false
	}
	return slices.Contains(wanted, *resolution)
}

// matchesSearch is the free-text criterion: one case-insensitive substring
// across the fields a searcher means by "the ticket said something about X",
// topic included.
func matchesSearch(issue model.Issue, term string) bool {
	needle := strings.ToLower(strings.TrimSpace(term))
	if needle == "" {
		return true
	}
	for _, haystack := range []string{issue.Title.Raw(), issue.Description, issue.Prompt, issue.Plan, issue.Topic.Raw()} {
		if strings.Contains(strings.ToLower(haystack), needle) {
			return true
		}
	}
	return false
}

func issueTypeNames(types []model.IssueType) []string {
	out := make([]string, 0, len(types))
	for _, t := range types {
		out = append(out, string(t))
	}
	return out
}

// TrimmedNonEmpty drops the blanks a caller may have assembled a criteria
// slice from, so a filter of nothing but whitespace constrains nothing rather
// than selecting nothing.
//
// Exported because both engines have to agree about it, and because a filter
// slice is assembled from CSV flags and query terms at several places that all
// meet the same question: does a whitespace-only filter select everything or
// nothing. A second copy of this rule is a second answer to that. The rule is
// that there is no second site, whoever the readers are — naming them here is
// what would go stale. [LAW:one-source-of-truth] [LAW:single-enforcer]
func TrimmedNonEmpty[T ~string](values []T) []T {
	out := make([]T, 0, len(values))
	for _, value := range values {
		if trimmed := T(strings.TrimSpace(string(value))); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// ParseNames reads a set of free-text names — issue ids, labels — however the
// caller spelled it: each input is a comma list, and the inputs union, so a
// repeated --ids and an id: term both widen one set. Every fragment must name
// something: a blank one (`--ids ""`, `--ids a,`, `label:`) is refused with
// the caller's refusal rather than dropped, because a dropped name narrows or
// unfilters the listing while it keeps the shape of a real answer.
//
// [LAW:single-enforcer] The comma rule for a name set lives here, shared by
// the --ids, --parent and --labels flags and the id:, parent: and label:
// terms; the caller owns only the wording of its refusal.
// [LAW:no-silent-failure]
func ParseNames(refusal string, inputs ...string) ([]string, error) {
	var out []string
	for _, input := range inputs {
		for _, field := range strings.Split(input, ",") {
			name := strings.TrimSpace(field)
			if name == "" {
				return nil, model.ValidationError{Message: refusal}
			}
			out = append(out, name)
		}
	}
	return out, nil
}

// FilterByStatus keeps the issues that meet any of criteria, read off their
// hydrated lifecycle; no criteria keeps every issue.
func FilterByStatus(issues []model.Issue, criteria []StatusCriterion) []model.Issue {
	return slices.DeleteFunc(slices.Clone(issues), func(issue model.Issue) bool { return !matchesStatuses(issue, criteria) })
}

// HasEveryLabel reports whether held, every label an issue has
// (model.HeldLabels), includes each of labels: the label criterion of a
// listing, however the engine reads the labels held.
func HasEveryLabel(held []model.Text, labels []string) bool {
	for _, label := range labels {
		if !slices.Contains(held, model.Text(label)) {
			return false
		}
	}
	return true
}
