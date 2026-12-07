package claims

import (
	"slices"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/model"
)

// Freshness is the read-time judgement of what still counts: the clock reading
// this derivation runs against, and how far back evidence remains good for.
// Both travel as data because the derivation reads no clock of its own — the
// same evidence and the same Freshness always yield the same claims, which is
// what makes the predicate testable without waiting for time to pass.
// [LAW:effects-at-boundaries]
//
// Window is the configured freshness window T (claims.freshness_window,
// default 6h), validated positive where the config is loaded.
type Freshness struct {
	Now    time.Time
	Window time.Duration
}

// Covers reports whether evidence recorded at t is still inside the window as
// of Now.
func (f Freshness) Covers(t time.Time) bool {
	return f.Spans(t, f.Now)
}

// Spans reports whether the window reaches from earlier to later: whether
// evidence recorded at earlier still counts at the instant later. Evidence
// exactly on the boundary counts: the window is how long a claim survives, so
// the instant it turns is the last one it holds.
// [LAW:single-enforcer] The one place the window is compared against a
// timestamp, so "inside the window" means one thing whether the far end is now
// or the next act of a run.
func (f Freshness) Spans(earlier, later time.Time) bool {
	return !earlier.Before(later.Add(-f.Window))
}

// Derive reads every lane's standing out of the evidence. It is the whole public
// act of this package, and it writes nothing: Evidence is a value, Freshness is a
// value, LocalCheckouts is a value, and Standings is a value.
func Derive(evidence Evidence, fresh Freshness, local LocalCheckouts) Standings {
	standings := make(Standings, len(evidence.members))
	for lane := range evidence.members {
		standings[lane] = evidence.Lane(lane).Standing(fresh, local)
	}
	return standings
}

// standingOf applies the four-legged predicate to one lane. Each failure returns
// the variant that failure means rather than a flag some later step interprets:
// the shape of the answer is the answer.
//
// The legs run 1, 4, 2, 3 — dependency order, not the order the design numbers
// them. Leg 4 is a filter over the evidence rather than a test of a holder, so
// it has to run before leg 2 asks which establishing event is the *latest* one:
// run afterwards, leg 2 would be answering that question over events leg 4 was
// about to disprove, and the lane would read unclaimed where it should have
// reverted to the checkout still working it.
//
// events arrive in the total order NewEvidence imposed, oldest first; "latest"
// throughout this file means "last in that order."
func standingOf(members []model.Issue, events []model.IssueEvent, fresh Freshness, local LocalCheckouts) Standing {
	// Leg 1 — the lane is unfinished. A lane with nothing left in play is over,
	// and a claim on finished work would route other streams around a lane that
	// has no work in it to take.
	if !slices.ContainsFunc(members, model.Issue.InPlay) {
		return Unclaimed{}
	}

	// Leg 4 — the holder is live as far as this machine can tell. It applies
	// here, as a filter, because a checkout this machine has proven deleted did
	// not merely stop holding the lane: its evidence is disproven, so the lane
	// reverts to whoever else has standing rather than to nobody. See
	// LocalCheckouts.Void for why this is the one kind of missing producer the
	// derivation reads past.
	//
	// Cloned because DeleteFunc compacts in place: without it, deriving once
	// would strip the void events out of the Evidence itself, and a second
	// derivation over the same reading — a different freshness window, a
	// re-enumerated machine — would answer from a backlog quietly missing the
	// events the first call decided to ignore. Evidence is a reading, and a
	// reading that changes when you read it is not one. [LAW:one-source-of-truth]
	admissible := slices.DeleteFunc(slices.Clone(events), func(event model.IssueEvent) bool {
		return local.Void(event.Attribution)
	})

	// Leg 2 — the holder produced the latest admissible establishing event. With
	// none left, nobody holds the lane.
	//
	// An establishing event with no attribution belongs to the public checkout
	// (model.Attribution.Present) and holds the lane like any other. Derivation
	// stops at it rather than scanning back to an older attributed event,
	// because that older event is one we have positive evidence was superseded.
	run, found := latestRun(admissible)
	if !found {
		return Unclaimed{}
	}
	establisher := run.establisher()
	tenure := Tenure{By: establisher.Attribution, Since: establisher.CreatedAt, LastActivity: run.lastWork(fresh)}

	// Leg 3 — the claim is verified: its holder's last work in the lane is
	// inside the window. That work is the evidence that the claim is being
	// worked, and it is the only evidence lit reads: a session that has gone
	// quiet longer than the window may be working or may be dead, lit cannot
	// tell which, and a wrong refusal stops the next session outright while a
	// wrong release costs at most two sessions on one ticket, which the second
	// notices. It is measured from the last work, not the establishing event,
	// so the moves of a session working one ticket for a long stretch carry the
	// claim through it. A claim it does not verify is over, and the lane is
	// Unclaimed — the same value a lane nobody ever started derives, because an
	// expired claim is not a claim and nothing downstream is owed the fact that
	// one existed.
	// [LAW:single-enforcer] This is the one place a claim's liveness is
	// decided; consumers read Held or Unclaimed and never a clock of their own.
	if !fresh.Covers(tenure.LastActivity.At) {
		return Unclaimed{}
	}
	return Held{Tenure: tenure}
}

// establishedRun is a lane's events from its latest establishing event on,
// oldest first: the establisher, then everything recorded after it. Only
// latestRun makes one, so it is never empty and always opens on the event that
// took the lane.
type establishedRun []model.IssueEvent

// latestRun is the run of the latest establishing event among events, which
// are in model.EventOrdering as a Lane's are; found is false when nothing in
// them takes the lane.
func latestRun(events []model.IssueEvent) (establishedRun, bool) {
	at, found := latestEstablisherAt(events)
	if !found {
		return nil, false
	}
	return establishedRun(events[at:]), true
}

// establisher is the event that took the lane.
func (r establishedRun) establisher() model.IssueEvent { return r[0] }

// lastWork is the newest act of the establisher's checkout's unbroken run of
// work in the lane, read forward from the establisher: each later event of the
// same checkout whose verb is work on the claim (roles) continues the run,
// provided the window spans the gap from the act before. The first gap it does
// not span ends the run, because the claim lapsed in that gap and a lapsed
// claim is over: only a new establishing event takes the lane again. Any
// session's work in the checkout continues the run; another checkout's work,
// and every act that is not work, neither continues it nor breaks it.
func (r establishedRun) lastWork(fresh Freshness) Activity {
	establisher := r.establisher()
	last := establisher
	for _, event := range r[1:] {
		if event.Attribution != establisher.Attribution || roleOf(event) == none {
			continue
		}
		if !fresh.Spans(last.CreatedAt, event.CreatedAt) {
			break
		}
		last = event
	}
	return activityOf(last)
}
