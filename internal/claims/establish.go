package claims

import "github.com/promptctl/links-issue-tracker/internal/model"

// role is what performing a verb does to a claim on the lane of the ticket it
// acts on. The three roles nest: a verb that takes the lane is work on it too,
// so one value per verb answers both questions and no verb can take a lane
// without counting as work on the claim it takes. [LAW:types-are-the-program]
type role int

const (
	// none: the verb is no part of working the lane. It neither takes the
	// lane nor keeps a claim on it alive.
	none role = iota
	// refreshes: the verb is work on a ticket of a lane already held. Its
	// checkout's claim stays verified by it, and it takes nothing.
	refreshes
	// establishes: the verb takes or transfers the lane, and is work on it.
	establishes
)

// roles classifies every verb in model's sealed set. An event carrying no verb
// (a plain field edit), "created", or "settle" is not in the set, and reads
// as none through the same lookup.
//
// Two verbs take a lane. `start` is the act of taking work: the design's whole
// mechanism is "claiming is starting a ticket." `done` is the neutral success
// close, so a checkout whose latest act was completing a ticket mid-lane still
// holds the lane it is halfway through.
//
// One more verb is work: `move`, a ticket advancing through the statuses of
// its category — plan, impl, review, merge — which is the record a session
// working the ticket leaves as it goes. It takes nothing, because it moves a
// ticket already started.
//
// Nothing else is work on a claim, because each of the rest is as much a
// grooming act as an act of execution, and a grooming pass runs in a checkout
// as often as work does. `close` ends work unfinished (duplicate, superseded,
// obsolete, wontfix); `reopen` un-completes; the four retention verbs move an
// issue on an axis orthogonal to work. Filing a ticket and editing its fields
// — labels, priority, description, even its plan — are what a grooming pass
// does as readily as the session working the ticket, so none of them is
// evidence that anyone is; a planning session's own record is the start that
// put the ticket in planning and the move that takes it on. Telling one edit
// from another would also need each event's changed fields, which the lane
// read every `lit next` makes does not carry. Comments, ranking and relations
// record no event at all.
//
// The classification fails safe, which is why the narrow reading is the right
// one: a verb wrongly read as work keeps a dead session's claim alive for as
// long as somebody grooms the lane from its checkout, routing every other
// stream around a lane nobody works, and a verb wrongly read as taking a lane
// hands it to a checkout that is not working it. A verb wrongly left out
// costs at most an early release, which the next session to start in the lane
// notices.
//
// A map rather than a switch so rolesCoverEveryAction can assert this decision
// was made for every verb in model's sealed set; a verb added to
// lifecycle.Actions fails that test instead of falling through a default arm
// into none with nobody having thought about it. [LAW:no-silent-failure]
var roles = map[model.ActionName]role{
	model.ActionStart: establishes,
	model.ActionDone:  establishes,
	model.ActionMove:  refreshes,

	model.ActionClose:     none,
	model.ActionReopen:    none,
	model.ActionArchive:   none,
	model.ActionUnarchive: none,
	model.ActionDelete:    none,
	model.ActionRestore:   none,
}

// roleOf is what an event's verb does to a claim. IssueEvent carries the verb
// as a bare string, so a verb outside the sealed set — absent, "created",
// "settle", or one a newer lit wrote — reads as none through the same lookup a
// known one does.
func roleOf(event model.IssueEvent) role {
	return roles[model.ActionName(event.Action)]
}

// Establishes reports whether performing the named verb takes or transfers a
// lane, so a caller about to perform it can say what its act does to the hold.
func Establishes(name model.ActionName) bool {
	return roles[name] == establishes
}

// LatestEstablisher returns the newest event among events that takes or
// transfers a lane, and reports whether there was one. "Newest" is
// model.EventOrdering, the one order lit means by later.
func LatestEstablisher(events []model.IssueEvent) (model.IssueEvent, bool) {
	at, found := latestEstablisherAt(events)
	if !found {
		return model.IssueEvent{}, false
	}
	return events[at], true
}

// latestEstablisherAt is the index of the newest establishing event in events.
//
// It scans for the maximum rather than walking a sorted slice backwards, so it
// answers the same for a lane's ordered run as for a caller holding an issue's
// events in whatever order it read them. That independence is what lets the
// write side ask this question: ClaimantOf reads one issue's history straight
// out of the store, with no Evidence to have ordered it first.
func latestEstablisherAt(events []model.IssueEvent) (int, bool) {
	latest, found := 0, false
	for i, event := range events {
		if roleOf(event) == establishes && (!found || model.EventOrdering(events[latest], event) < 0) {
			latest, found = i, true
		}
	}
	return latest, found
}
