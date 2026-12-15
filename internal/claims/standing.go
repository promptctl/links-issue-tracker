package claims

import (
	"time"

	"github.com/promptctl/links-issue-tracker/internal/model"
)

// Standing is what a lane's evidence says about who is working it. The set is
// sealed to the two variants below by the unexported marker, and it is a sum
// rather than one struct with a kind field because the variants genuinely carry
// different data: an unclaimed lane has no holder to describe, and a held one
// does. A struct with nullable holder fields would make "no
// holder, but here is when they last acted" representable, and every consumer
// would have to know which combinations were real.
// [LAW:types-are-the-program]
//
// There is no third variant for a claim whose evidence has aged out. An
// expired claim is not a weaker claim or the record of one; it is over, and
// the lane is exactly as unclaimed as one nobody ever touched (owner ruling,
// links-claims-y6yz, 2026-09-26). The type says so by having nowhere to put a
// lapsed holder.
type Standing interface{ isStanding() }

// Unclaimed is a lane no checkout holds: finished, never started, or held by a
// claim whose evidence has aged past the freshness window. The three are one
// state, and the derivation collapses them to it deliberately — the readers
// of this value make one decision, whether the lane is somebody's, and nothing
// about how it came to be nobody's bears on that decision. It is the zero
// state the whole design is built around.
type Unclaimed struct{}

// Tenure is the evidence trail behind a holder. Since is when the checkout last
// took the lane — the timestamp of the establishing event that put it there,
// which is what "claim on lane 1 of epic A moved to 7f3a at 14:02" reports.
// LastActivity is
// the newest act of the checkout's unbroken run of work in the lane, the
// evidence freshness is measured against: the moves of a session working one
// ticket keep its claim alive through a long stretch, so it and Since drift
// apart on exactly the lanes someone is really working.
type Tenure struct {
	By           model.Attribution
	Since        time.Time
	LastActivity Activity
}

// Activity is one act of work by a holder in its lane, as a claim's evidence
// names it: what was done, to which ticket, and when — the three facts every
// surface that shows a claim prints. It is not the whole event: what an act
// changed is no part of the evidence, and a reading of one lane carries events
// without it, so a Tenure holding more would read differently from the same
// lane read whole. Action is a verb roles counts as work, never an edit's
// absent one.
type Activity struct {
	Action  model.ActionName
	IssueID model.ID
	At      time.Time
}

// activityOf is the evidence an event of work is.
func activityOf(event model.IssueEvent) Activity {
	return Activity{Action: model.ActionName(event.Action), IssueID: event.IssueID, At: event.CreatedAt}
}

// Held is a lane a checkout holds right now: all four legs of the predicate
// pass. Its Tenure names the checkout and the evidence behind the hold.
type Held struct {
	Tenure
}

func (Unclaimed) isStanding() {}
func (Held) isStanding()      {}

// Standings is every lane's derived standing. Absence and Unclaimed are one
// fact, so Of resolves both to the same value: a caller that looks up a lane the
// derivation never saw gets the zero state rather than a nil interface that
// panics the moment it reaches a type switch. Reading through Of is what makes
// the map total. [LAW:no-silent-failure]
type Standings map[model.LaneID]Standing

func (s Standings) Of(lane model.LaneID) Standing {
	if standing, ok := s[lane]; ok {
		return standing
	}
	return Unclaimed{}
}
