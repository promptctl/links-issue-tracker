package claims

import (
	"strings"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/model"
)

// Claimant is who the record names as holding one ticket: the assignee written
// on the issue row, and the checkout whose establishing event put it there.
//
// The checkout alone is the holder: it is the per-worktree stream token, and
// standingOf reads the latest establishing event's Attribution and never looks
// at an assignee. The assignee is a field the start writes — the human or agent
// identity, routinely EMPTY in a checkout with no agent session. The pair is one
// value because a start owes a write when either half changes: two checkouts of
// one identity taking a lane from each other move the hold although the
// assignee cannot see it, and a new assignee inside one checkout changes the
// row although the hold stays where it is.
// [LAW:one-source-of-truth]
type Claimant struct {
	// Established reports that somebody took this ticket — that the history
	// carries an establishing event at all. It is its own fact because BOTH
	// identity halves go empty on real holders: a checkout driving no agent
	// session resolves no assignee, and an event recorded before attribution
	// existed carries no checkout. Reading a holder off either half alone
	// therefore reads "assignee set by `lit new --assignee`, never started" as
	// a hold, or a genuine pre-attribution hold as nobody.
	Established bool
	Assignee    model.Text
	Checkout    model.Attribution
}

// ClaimantOf reads the claimant a ticket's own record names: the assignee on the
// issue, and the checkout on the newest establishing event among its events.
//
// events is that issue's history — the write side hands over what it read for
// the one row it is about to move, not a lane's run — because the question here
// is "who does the log say last took THIS ticket", which is exactly the event
// a new start supersedes. An issue whose establishing event predates
// attribution carries the public checkout, the same holder Derive reads it as;
// one whose history establishes nothing carries that same zero value with
// Established false, which is why Held reads the flag and not the pair.
func ClaimantOf(issue model.Issue, events []model.IssueEvent) Claimant {
	establisher, found := LatestEstablisher(events)
	return Claimant{Established: found, Assignee: issue.AssigneeValue(), Checkout: establisher.Attribution}
}

// Held reports that the record names a holder, so a caller asking "was this
// ticket already taken" reads it here rather than spelling the question again.
// [LAW:one-source-of-truth]
//
// Note what it does NOT read: the identity halves. An empty assignee is the
// ordinary state of a human checkout, and the public checkout is the ordinary
// state of a record older than attribution — either one read as "nobody" makes
// a real holder vanish. The flag is the only half that separates "somebody took
// this" from "nobody has", because both identity halves go empty on holders
// that are real: announcing a hand-off needs a predecessor to have EXISTED, not
// to have been addressable.
func (c Claimant) Held() bool { return c.Established }

// After returns the claimant a status action installs, taken by the checkout
// performing it. Start is the act of taking a ticket, so it is the only action
// that moves the claimant; every other transition preserves ownership, which is
// orthogonal to the status it drives. [LAW:types-are-the-program] The new owner
// comes from the one variant that carries one, not from a loose parameter every
// other action would have to ignore.
//
// A storage engine compares After's result against ClaimantOf's to decide
// whether a same-state transition owes a write. That comparison is the whole
// reason the pair exists, and it is why a `done` re-run against an already-done
// ticket still records nothing from a new checkout: done does not take, so the
// claimant it installs is the one already there.
func (c Claimant) After(action model.StatusAction, taker model.Attribution) Claimant {
	start, ok := action.(model.Start)
	if !ok {
		return c
	}
	return Claimant{Established: true, Assignee: model.Text(strings.TrimSpace(start.Assignee)), Checkout: taker}
}

// Handover is a ticket's claim passing from one holder to another: the
// claimant the record named before a start, and the one that start installed.
type Handover struct {
	From, To Claimant
}

// HandoverTo is the handover a write moving the claimant from c to next
// records, and nil when it records none: nobody had taken the ticket, so there
// was no claim to pass on, or the holder — the checkout — did not change. A new
// assignee in the same checkout is a write and no handover.
//
// A storage engine asks it of the same pair it compares to decide whether the
// write is owed, and reports the answer, so the handover a caller announces is
// the one the write was decided on rather than a second reading of the rule.
// [LAW:one-source-of-truth]
func (c Claimant) HandoverTo(next Claimant) *Handover {
	if !c.Held() || next.Checkout == c.Checkout {
		return nil
	}
	return &Handover{From: c, To: next}
}

// Live reports that the claim a handover passed on was still a claim: the
// lane's standing names the handover's predecessor as its holder. A ticket's
// record goes on naming whoever last started it after that claim is over —
// it expired, the ticket finished, or a later start elsewhere in the lane
// superseded it — and a predecessor who holds nothing hands nothing over.
//
// The public checkout matches like any holder: it is the predecessor's real
// identity, not a claim of ownership by whoever asks, so the minted-token rule
// that guards "is this lane mine" does not apply.
func (h Handover) Live(lane Standing) bool {
	held, ok := lane.(Held)
	return ok && held.By == h.From.Checkout
}

// StatusPlan is what a status action does to one ticket: the issue before and
// after it, and the claimant on each side. Both storage engines and the CLI's
// hold gate read it, so "does this transition record anything" has one owner.
// [LAW:one-source-of-truth]
type StatusPlan struct {
	Current, Updated model.Issue
	Prior, Post      Claimant
	action           model.StatusAction
}

// PlanStatus runs action against issue, whose own history is events, under
// the status set in force, at the instant at the write would land, as taken by
// taker — the checkout the event it would record will name.
func PlanStatus(issue model.Issue, events []model.IssueEvent, action model.StatusAction, set model.StatusSet, at time.Time, taker model.Attribution) (StatusPlan, error) {
	updated, err := issue.Apply(action, set, at)
	if err != nil {
		return StatusPlan{}, err
	}
	prior := ClaimantOf(issue, events)
	post := prior.After(action, taker)
	updated.Assignee = post.Assignee
	return StatusPlan{Current: issue, Updated: updated, Prior: prior, Post: post, action: action}, nil
}

// LanePlan is a StatusPlan with what it does to the ticket's lane decided: the
// one fact the ticket's own record cannot hold. Only OnLane builds one, so what
// a transition takes cannot be read off a plan whose lane went unasked.
// [LAW:types-are-the-program]
type LanePlan struct {
	plan StatusPlan
}

// OnLane decides what the transition takes, from the ticket's record and, where
// the record leaves it open, from holdsLane: whether the taker holds the
// ticket's lane now. A start that moves the status or the holder takes the
// ticket whatever the lane says, so holdsLane is asked only of a start that
// moves neither, a start whose record already names the taker. In a lane the
// taker does not hold — a sibling's start moved it, or the claim expired — that
// start takes the lane back, and becomes the reclaim (model.Start.Reclaim) Apply
// records. [LAW:one-source-of-truth]
func (p StatusPlan) OnLane(holdsLane func() (bool, error)) (LanePlan, error) {
	start, starts := p.action.(model.Start)
	if !starts || p.recordTakes() {
		return LanePlan{plan: p}, nil
	}
	holds, err := holdsLane()
	if err != nil {
		return LanePlan{}, err
	}
	start.Reclaim = !holds
	p.action = start
	return LanePlan{plan: p}, nil
}

// recordTakes reports that the ticket's record alone says the transition takes
// it: into a new status, or to a holder that did not hold it — nobody's claim
// before, or another checkout's. A new assignee in the holding checkout moves
// neither, because the checkout is the holder and every session in it the same
// one.
func (p StatusPlan) recordTakes() bool {
	holderMoves := p.Post.Established != p.Prior.Established || p.Post.Checkout != p.Prior.Checkout
	return p.Updated.StatusValue() != p.Current.StatusValue() || holderMoves
}

// Takes reports that the transition is a start that takes the ticket: by its
// record, or back with a lane the taker does not hold.
func (p LanePlan) Takes() bool {
	start, starts := p.plan.action.(model.Start)
	return starts && (p.plan.recordTakes() || start.Reclaim)
}

// Plan is the plan Apply writes, the lane's reclaim included.
func (p LanePlan) Plan() StatusPlan { return p.plan }

// Action is the action Apply writes: the one planned, or that start as the
// reclaim its lane made it.
func (p LanePlan) Action() model.StatusAction { return p.plan.action }

// Records reports that the transition writes: it moves the status, the
// claimant, or the lane's hold. A call whose target status and claimant both
// already hold is the documented no-op — history records mutations that
// happened, not calls that were made. A same-category start that moves the
// claimant records who took the ticket. So does a start that takes back a
// lane the taker does not hold (model.Start.Reclaim, which OnLane decides),
// even though this ticket's own claimant has not changed.
func (p StatusPlan) Records() bool {
	start, starts := p.action.(model.Start)
	return p.Updated.StatusValue() != p.Current.StatusValue() || p.Post != p.Prior || starts && start.Reclaim
}

// Handover is the claim passing hands this transition records, nil for none.
func (p StatusPlan) Handover() *Handover { return p.Prior.HandoverTo(p.Post) }
