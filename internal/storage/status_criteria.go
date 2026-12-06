package storage

import (
	"fmt"
	"strings"

	"github.com/promptctl/links-issue-tracker/internal/model"
)

// StatusCriterion is one term of a status filter: a category, which matches a
// ticket or an epic standing in it, or a status name, which matches a ticket
// in that status. An epic holds no status, so a name never matches one.
// [LAW:types-are-the-program] the two kinds are one sealed value, and the
// filter grammar and the --status flag both produce it.
type StatusCriterion struct {
	category model.Category
	name     model.StatusName
}

// CategoryCriterion matches every ticket and epic in category c.
func CategoryCriterion(c model.Category) StatusCriterion { return StatusCriterion{category: c} }

// CategoryCriteria matches every ticket and epic in any of the categories.
func CategoryCriteria(categories ...model.Category) []StatusCriterion {
	out := make([]StatusCriterion, len(categories))
	for i, c := range categories {
		out[i] = CategoryCriterion(c)
	}
	return out
}

// ParseStatusCriteria turns however a caller spelled a status filter into its
// criteria: a comma list, a repeated flag, or both, each term a category token
// or a status name. No inputs is no criteria, which constrains nothing.
// Whether a name is a status of the workspace is the set's to say, at the read
// (CheckStatusCriteria). [LAW:single-enforcer] the --status flag and the
// query grammar's status: term split and spell terms here and nowhere else.
// [LAW:no-silent-failure] an empty term is an error, never "no filter".
func ParseStatusCriteria(inputs ...string) ([]StatusCriterion, error) {
	var out []StatusCriterion
	for _, input := range inputs {
		for _, term := range strings.Split(input, ",") {
			term = strings.TrimSpace(term)
			if category, err := model.ParseCategory(term); err == nil {
				out = append(out, CategoryCriterion(category))
				continue
			}
			name, err := model.ParseStatusName(term)
			if err != nil {
				return nil, err
			}
			out = append(out, StatusCriterion{name: name})
		}
	}
	return out, nil
}

// String is the criterion as it was spelled.
func (c StatusCriterion) String() string {
	if c.category != "" {
		return string(c.category)
	}
	return string(c.name)
}

// matches reports whether issue meets the criterion.
func (c StatusCriterion) matches(issue model.Issue) bool {
	if c.category != "" {
		return issue.Category() == c.category
	}
	return !issue.IsContainer() && issue.StatusName() == c.name
}

// CheckStatusCriteria refuses a criterion naming a status set does not define:
// a filter on a status nothing can be in is a mistake, never an empty answer.
func CheckStatusCriteria(set model.StatusSet, criteria []StatusCriterion) error {
	for _, c := range criteria {
		if c.category == "" && !set.Defines(c.name) {
			return model.UnknownStatusError{Name: c.name, Set: set}
		}
	}
	return nil
}

// CheckUnfinishedCriteria is CheckStatusCriteria for a listing of unfinished
// work, the backlog and next: it refuses as well a criterion only a finished
// ticket meets, the finished category or a status set puts there, since that
// filter is empty by construction. [LAW:no-silent-failure]
func CheckUnfinishedCriteria(set model.StatusSet, criteria []StatusCriterion) error {
	if err := CheckStatusCriteria(set, criteria); err != nil {
		return err
	}
	for _, c := range criteria {
		if c.category == model.CategoryFinished || (c.category == "" && set.CategoryOf(c.name) == model.CategoryFinished) {
			return fmt.Errorf("%s matches only finished tickets, and this lists unfinished work: name not_started, active, or a status in one", c)
		}
	}
	return nil
}
