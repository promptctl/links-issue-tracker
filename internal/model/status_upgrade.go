package model

import "slices"

// legacyInProgress is the status every started ticket held before statuses
// were named: the one in_progress status, with a phase beside it in history.
const legacyInProgress = "in_progress"

// legacyPhases are the phases a ticket in progress could be in, every one of
// them a status of the default set now, a fresh slice per call so no caller
// can widen it.
func legacyPhases() []string { return []string{"plan", "impl", "review", "merge"} }

// upgradeNamedStatuses carries an export written before statuses were named,
// its rows and its history, onto them, as migration 00013 carries a store:
// each ticket in progress takes the status its phase history puts it in, and
// history is rewritten so it holds one status and no phase. The phase in force at an event is the newest
// event at or before it that set one: a status move into in_progress entered
// plan, a phase event entered the phase it names (one outside the four that
// ever existed reads as plan).
// [LAW:one-source-of-truth] exception: this rule is stated twice, in SQL for a
// store (00013_statuses_are_named.sql) and here for an export decoded in Go,
// because neither path can run the other; TestNamedStatusUpgradeAgreesWithTheMigration
// holds the two to one answer.
func (e *Export) upgradeNamedStatuses(rows []IssueRow) {
	setters := map[ID][]IssueEvent{}
	for _, event := range e.Events {
		if _, ok := phaseSetBy(event); ok {
			setters[event.IssueID] = append(setters[event.IssueID], event)
		}
	}
	// phaseBefore is the phase in force for issue just before event, or at
	// the end of its history when event is nil.
	phaseBefore := func(issue ID, before *IssueEvent) string {
		phase, found := "plan", IssueEvent{}
		for _, setter := range setters[issue] {
			if before != nil && EventOrdering(setter, *before) >= 0 {
				continue
			}
			if found.ID == "" || EventOrdering(found, setter) < 0 {
				found = setter
				phase, _ = phaseSetBy(setter)
			}
		}
		return phase
	}
	for _, row := range rows {
		if row.status != nil && row.status.Value == legacyInProgress {
			row.status.Value = StatusName(phaseBefore(row.issue.ID, nil))
		}
	}
	rewritten := make([]IssueEvent, len(e.Events))
	for i, event := range e.Events {
		changes := slices.Clone(event.Changes)
		for c := range changes {
			switch {
			case event.Action == "phase" && changes[c].Field == "phase":
				changes[c].Field = "status"
			case changes[c].Field != "status":
			case changes[c].From == legacyInProgress:
				changes[c].From = phaseBefore(event.IssueID, &e.Events[i])
				if changes[c].To == legacyInProgress {
					changes[c].To = "plan"
				}
			case changes[c].To == legacyInProgress:
				changes[c].To = "plan"
			}
		}
		event.Changes = changes
		if event.Action == "phase" {
			event.Action = string(ActionMove)
		}
		rewritten[i] = event
	}
	e.Events = rewritten
}

// phaseSetBy is the phase an event written before statuses were named put its
// issue in, if it set one.
func phaseSetBy(event IssueEvent) (string, bool) {
	for _, change := range event.Changes {
		if change.Field == "status" && change.To == legacyInProgress {
			return "plan", true
		}
		if event.Action == "phase" && change.Field == "phase" {
			if slices.Contains(legacyPhases(), change.To) {
				return change.To, true
			}
			return "plan", true
		}
	}
	return "", false
}
