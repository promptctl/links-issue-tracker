package merge

import (
	"slices"

	"github.com/promptctl/links-issue-tracker/internal/model"
)

// statusRule is how a merge settles a status both sides moved: on the status
// set the merged config puts in force, the further category wins, and within
// one category the side whose status event is newer.
type statusRule struct {
	set model.StatusSet
	// newer is the side whose newest status event is the later one for the
	// issue being resolved, zero when neither side's history decides.
	newer side
}

// pick is the Tier-2 status join: the further category, then the newer status
// event, then the symmetric tiebreak both machines agree on.
// [LAW:dataflow-not-control-flow] the category order and the event order are
// the values that decide; the arms only read them in precedence.
func (rule statusRule) pick(r *resolver, ours, theirs model.StatusName) model.StatusName {
	oursRank := slices.Index(model.Categories(), rule.set.CategoryOf(ours))
	theirsRank := slices.Index(model.Categories(), rule.set.CategoryOf(theirs))
	switch {
	case oursRank > theirsRank:
		return ours
	case theirsRank > oursRank:
		return theirs
	case rule.newer == fromLocal:
		return ours
	case rule.newer == fromRemote:
		return theirs
	default:
		return model.StatusName(r.tiebreak(string(ours), string(theirs)))
	}
}

// carriedSide is one side of a merge carried onto the merged config in force,
// with the status each of its tickets stored before the carry.
type carriedSide struct {
	export model.Export
	raw    map[model.ID]model.StatusName
}

// carryOnto carries every ticket of side onto set, from the config side ran
// on to the config to, over the store's applies. [LAW:single-enforcer] every
// side of a merge reaches the merged statuses through this one step.
func carryOnto(side model.Export, applies []model.ConfigApply, to model.ConfigInForce, set model.StatusSet) (carriedSide, error) {
	from, err := model.InForce(side.ConfigApplies)
	if err != nil {
		return carriedSide{}, err
	}
	carry, err := model.CarryBetween(applies, from, to)
	if err != nil {
		return carriedSide{}, err
	}
	out := carriedSide{export: side, raw: map[model.ID]model.StatusName{}}
	out.export.Issues = make([]model.Issue, len(side.Issues))
	for i, issue := range side.Issues {
		out.raw[issue.ID] = issue.StatusName()
		if out.export.Issues[i], err = issue.Carried(carry, set); err != nil {
			return carriedSide{}, err
		}
	}
	return out, nil
}

// newestStatusEvents is each issue's newest event that moved its status by
// someone's decision. A settle is no decision: an apply or a sync carried the
// ticket onto a config's statuses, at whatever instant that happened to run,
// so it never outranks a move another side made.
func newestStatusEvents(events []model.IssueEvent) map[model.ID]model.IssueEvent {
	newest := map[model.ID]model.IssueEvent{}
	for _, event := range events {
		if event.Action == model.ActionSettle || !slices.ContainsFunc(event.Changes, func(c model.FieldChange) bool { return c.Field == "status" }) {
			continue
		}
		if prior, ok := newest[event.IssueID]; !ok || model.EventOrdering(prior, event) < 0 {
			newest[event.IssueID] = event
		}
	}
	return newest
}
