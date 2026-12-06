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

// SettleOnto is every leaf of leaves that the status set next carries
// somewhere else (model.StatusSet.Carry): renamed to the name next declares for
// its status, or left with no status when next drops it, its close fields
// following the category it lands in. A leaf next keeps where it is does not
// appear. The settles keep the order of leaves. [LAW:single-enforcer] both
// engines settle an apply's tickets by this one rule, and each writes a settle
// event for every settle it returns.
func SettleOnto(leaves []model.Issue, next model.StatusSet) ([]Settle, error) {
	var settles []Settle
	for _, leaf := range leaves {
		if leaf.IsContainer() {
			continue
		}
		carried, err := leaf.Carried(next.Carry, next)
		if err != nil {
			return nil, err
		}
		if carried.StatusName() != leaf.StatusName() || carried.Category() != leaf.Category() {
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
