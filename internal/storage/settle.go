package storage

import "github.com/promptctl/links-issue-tracker/internal/model"

// Settle is one leaf an apply carries onto the statuses it puts in force: the
// leaf as it stood, and as it lands.
type Settle struct{ Before, After model.Issue }

// Changes is the history rows of the carry.
func (s Settle) Changes() []model.FieldChange { return StatusChanges(s.Before, s.After) }

// Record is the carry as its caller reports it.
func (s Settle) Record() model.StatusSettle {
	return model.StatusSettle{IssueID: s.After.ID, From: s.Before.StatusName(), To: s.After.StatusName()}
}

// SettleOnto is every leaf of leaves, read under prior, that next carries
// somewhere else (model.StatusSet.Carry): each keeps its category and its
// close fields, and takes the status next renames its status to, or next's
// first status of its category when next drops its status. A leaf next keeps
// where it is does not appear. The settles keep the order of leaves. A rename
// next declares across categories is refused, since no carry could honor it.
// [LAW:single-enforcer] both engines settle an apply's tickets by this one
// rule, and each writes a settle event for every settle it returns.
func SettleOnto(leaves []model.Issue, prior, next model.StatusSet) ([]Settle, error) {
	if err := next.CheckRenamesOver(prior); err != nil {
		return nil, err
	}
	var settles []Settle
	for _, leaf := range leaves {
		if leaf.IsContainer() {
			continue
		}
		carried, err := leaf.Carried(next.Carry, next)
		if err != nil {
			return nil, err
		}
		if carried.StatusName() != leaf.StatusName() {
			settles = append(settles, Settle{Before: leaf, After: carried})
		}
	}
	return settles, nil
}

// ConfigApplySettleReason is the reason a settle event an apply writes
// records, naming the apply.
func ConfigApplySettleReason(apply model.ID) string {
	return "config apply " + apply.Raw() + " carried the ticket onto the statuses it puts in force"
}
