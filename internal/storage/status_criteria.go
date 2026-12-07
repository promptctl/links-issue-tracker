package storage

import (
	"fmt"
	"strings"

	"github.com/promptctl/links-issue-tracker/internal/model"
)

// StatusCriterion is one term of a status filter: a category, which matches a
// ticket or an epic standing in it, or a status name, which matches a ticket
// in that status. An epic holds no status, so a name never matches one.
// [LAW:types-are-the-program] a sealed sum of the two kinds, minted only by
// this package (ParseStatusCriteria, CategoryCriterion), so no criterion is
// neither kind or both.
type StatusCriterion interface {
	// String is the criterion as it was spelled.
	String() string
	matches(issue model.Issue) bool
	// check refuses the criterion when set holds no status it could match.
	check(set model.StatusSet) error
	// finishedOnly reports whether only a finished ticket meets the
	// criterion under set.
	finishedOnly(set model.StatusSet) bool
}

type categoryCriterion struct{ category model.Category }

func (c categoryCriterion) String() string                 { return string(c.category) }
func (c categoryCriterion) matches(issue model.Issue) bool { return issue.Category() == c.category }
func (categoryCriterion) check(model.StatusSet) error      { return nil }
func (c categoryCriterion) finishedOnly(model.StatusSet) bool {
	return c.category == model.CategoryFinished
}

type nameCriterion struct{ name model.StatusName }

func (c nameCriterion) String() string { return string(c.name) }
func (c nameCriterion) matches(issue model.Issue) bool {
	return !issue.IsContainer() && issue.StatusName() == c.name
}

// check refuses a name set does not define: a filter on a status nothing can
// be in is a mistake, never an empty answer.
func (c nameCriterion) check(set model.StatusSet) error {
	if !set.Defines(c.name) {
		return model.UnknownStatusError{Name: c.name, Set: set}
	}
	return nil
}

func (c nameCriterion) finishedOnly(set model.StatusSet) bool {
	category, _ := set.CategoryOf(c.name)
	return category == model.CategoryFinished
}

// CategoryCriterion matches every ticket and epic in category c.
func CategoryCriterion(c model.Category) StatusCriterion { return categoryCriterion{category: c} }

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
// Whether a name is a status of the workspace is the set's to say, at the
// listing (CheckStatusCriteria). [LAW:single-enforcer] the --status flag and
// the query grammar's status: term split and spell terms here and nowhere
// else. [LAW:no-silent-failure] an empty term is an error, never "no filter".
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
			out = append(out, nameCriterion{name: name})
		}
	}
	return out, nil
}

// CheckStatusCriteria refuses a criterion naming a status set does not
// define. [LAW:single-enforcer] each listing runs it once on the criteria it
// narrows by: each engine's on every filter it is handed, whichever flag or
// query term spelled it, and the backlog's on its --status
// (CheckUnfinishedCriteria).
func CheckStatusCriteria(set model.StatusSet, criteria []StatusCriterion) error {
	for _, c := range criteria {
		if err := c.check(set); err != nil {
			return err
		}
	}
	return nil
}

// CheckUnfinishedCriteria is CheckStatusCriteria for a listing of unfinished
// work, the backlog and next: it refuses as well a criterion only a finished
// ticket meets — the finished category or a status set puts there — since
// that filter is empty by construction. [LAW:no-silent-failure]
func CheckUnfinishedCriteria(set model.StatusSet, criteria []StatusCriterion) error {
	if err := CheckStatusCriteria(set, criteria); err != nil {
		return err
	}
	for _, c := range criteria {
		if c.finishedOnly(set) {
			return fmt.Errorf("%s matches only finished tickets, and this lists unfinished work: name not_started, active, or a status in one", c)
		}
	}
	return nil
}
