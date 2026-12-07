package storage

import (
	"errors"
	"fmt"

	"github.com/promptctl/links-issue-tracker/internal/model"
)

// SettleOnto is every leaf of leaves, read under prior, that next carries
// somewhere else (model.StatusSet.Carry): each keeps its category and its
// close fields, and takes the status next renames its status to, or next's
// first status of its category when next drops its status. A leaf next keeps
// where it is does not appear. The settles keep the order of leaves. A rename
// next declares across categories is refused, since no carry could honor it:
// prior's category decides for a status prior defines (CheckRenamesOver), and
// the ticket's own for one it does not, which only a ticket holds.
// [LAW:single-enforcer] both engines settle an apply's tickets by this one
// rule, and each writes a settle event for every settle it returns.
// [LAW:no-silent-failure] an apply never declares a rename a ticket's carry
// does not follow.
func SettleOnto(leaves []model.Issue, prior, next model.StatusSet) ([]model.Settle, error) {
	if err := next.CheckRenamesOver(prior); err != nil {
		return nil, err
	}
	var settles []model.Settle
	var faults []error
	for _, leaf := range leaves {
		if leaf.IsContainer() {
			continue
		}
		carried, err := leaf.Carried(next.Carry, next)
		if err != nil {
			return nil, err
		}
		if target, renamed := next.RenamedTo(leaf.StatusName()); renamed && carried.StatusName() != target {
			to, _ := next.CategoryOf(target)
			faults = append(faults, fmt.Errorf("statuses.renamed_from.%s: %s stands in %q, which reads %s, and %q is %s; a rename keeps a ticket's category, and only a verb (start, done, close, open) moves a ticket across one", target, leaf.ID, leaf.StatusName(), leaf.Category().Display(), target, to.Display()))
		}
		if carried.StatusName() != leaf.StatusName() {
			settles = append(settles, model.Settle{Before: leaf, After: carried})
		}
	}
	if err := errors.Join(faults...); err != nil {
		return nil, err
	}
	return settles, nil
}

// ConfigApplySettleReason is the reason a settle event an apply writes
// records, naming the apply.
func ConfigApplySettleReason(apply model.ID) string {
	return "config apply " + apply.Raw() + " carried the ticket onto the statuses it puts in force"
}
