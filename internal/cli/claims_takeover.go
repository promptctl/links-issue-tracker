package cli

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/app"
	"github.com/promptctl/links-issue-tracker/internal/claims"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/statusline"
	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/telemetry"
	"github.com/promptctl/links-issue-tracker/internal/workspace"
)

// laneRelation is what a lane's standing means TO THIS CHECKOUT — the single
// reading of claims.Standing that every consumer in this package shares.
//
// Read against an identity in several places, a lane's standing can disagree
// with itself. Resolving the reading once here is what lets the hold gate and
// the routing verdict consume a value instead of re-deriving "is this mine, is
// it fresh" inline.
// [LAW:one-source-of-truth] [LAW:types-are-the-program]
//
// An expired claim is not a relation of its own. A lane whose claim has expired is
// laneUnclaimed, indistinguishable here from one nobody ever started, because
// claims.Standing has no variant for it: an expired claim is over, not a
// grade of claim.
type laneRelation int

const (
	// laneUnclaimed: nobody holds it.
	laneUnclaimed laneRelation = iota
	// laneOurs: this checkout holds it right now.
	laneOurs
	// laneHeldForeign: another checkout holds it right now. Routed around, and
	// acted on only through --take.
	laneHeldForeign
)

// relationOf is the one place a Standing is read against this checkout.
//
// Only a minted token can match. The public checkout is every unattributed
// writer at once, and a checkout with no token has recorded nothing, so a zero
// self equal to a zero holder proves nothing about whose lane it is.
// [LAW:single-enforcer]
func relationOf(standing claims.Standing, self model.Attribution) laneRelation {
	held, ok := standing.(claims.Held)
	if !ok {
		return laneUnclaimed
	}
	if self.Present() && held.By == self {
		return laneOurs
	}
	return laneHeldForeign
}

// holdReading is what the hold gate read about the target's lane, handed to
// the transition it gated: the lane, and its standing at the gate. A start
// reads the standing again for its transfer notice and the lane for its rollup
// count, so neither is derived twice. [LAW:one-source-of-truth]
type holdReading struct {
	lane      claims.Lane
	standing  claims.Standing
	addresses map[model.Attribution]workspace.Checkout
}

// heldAuthorizeFunc is the authorize hook of a transition the hold gate
// guards, run after the gate with what it read.
type heldAuthorizeFunc = func(ctx context.Context, inv Invocation, ap *app.App, issueID model.ID, prior ticketState, action model.Action, hold holdReading) (afterApply, error)

// admitFunc is what a transition asks of the plan it would write before it may
// write it: the refusal, or nil. A start asks readiness of the ticket it takes
// (refuseBlockedStart); a transition that asks nothing passes admitAll.
type admitFunc = func(ctx context.Context, inv Invocation, ap *app.App, plan claims.LanePlan) error

// admitAll is the admitFunc of a transition that asks nothing of the issue
// beyond the hold.
func admitAll(context.Context, Invocation, *app.App, claims.LanePlan) error { return nil }

// withHoldGate is the one wiring of the hold gate onto a transition: it
// registers the single --take flag, runs authorizeHold ahead of the
// transition's own hook, and prints the takeover line ahead of whatever that
// hook owes. `start`, `move` and `done` — the verbs that act on work in
// flight — are built through it, so the three cannot disagree about who may
// act or what crossing a hold takes. [LAW:single-enforcer] admit is what the
// transition asks of the plan it would write, run in the gate's fixed order, so
// a verb with a precondition of its own supplies it as a value rather than as a
// branch here. [LAW:dataflow-not-control-flow]
func withHoldGate(admit admitFunc, inner heldAuthorizeFunc) func(*cobraFlagSet) authorizeFunc {
	return func(fs *cobraFlagSet) authorizeFunc {
		take := fs.Bool("take", false, "Confirm acting on a ticket whose lane another checkout holds right now (required for non-interactive callers; without it an interactive terminal is prompted instead)")
		// One read of the freshness window and one enumeration of this
		// machine's checkouts per invocation, each made the first time a gate
		// needs it: `lit bulk` gates every id against the same machine, and the
		// enumeration is a subprocess.
		var read *claims.Freshness
		var gathered *checkoutFacts
		return func(ctx context.Context, inv Invocation, ap *app.App, issueID model.ID, prior ticketState, action model.Action) (model.Action, afterApply, error) {
			freshness := func() (claims.Freshness, error) {
				if read == nil {
					fresh, err := readFreshness(ctx, inv.Env, ap)
					if err != nil {
						return claims.Freshness{}, err
					}
					read = &fresh
				}
				return *read, nil
			}
			checkouts := func() (checkoutFacts, error) {
				if gathered == nil {
					fresh, err := freshness()
					if err != nil {
						return checkoutFacts{}, err
					}
					facts, err := enumerateCheckouts(inv.Env, inv.Stdout, ap, fresh)
					if err != nil {
						return checkoutFacts{}, err
					}
					gathered = &facts
				}
				return *gathered, nil
			}
			action, hold, takeover, err := authorizeHold(ctx, inv, ap, issueID, prior, action, admit, *take, freshness, checkouts)
			if err != nil {
				return nil, nil, err
			}
			owed, err := inner(ctx, inv, ap, issueID, prior, action, hold)
			if err != nil {
				return nil, nil, err
			}
			return action, func(written ticketState, handover *claims.Handover) (string, statusline.Facts) {
				notice, facts := owed(written, handover)
				return takeover + notice, facts
			}, nil
		}
	}
}

// authorizeHold is the boundary a transition on held work calls before it
// writes anything. It derives the target lane's standing and, only when
// another checkout holds the lane right now, demands the deliberate act before
// the transition may proceed. Every other lane — unclaimed, this checkout's
// own, or one whose claim has expired, which is unclaimed — passes with no
// ceremony: when this checkout holds the lane, the gate pays one read of the
// lane's family and of the freshness window, and no enumeration of the
// machine's checkouts.
// Its reads stay off the store's size, because a transition asks about one lane
// — and a start about one issue's readiness; `next` and `backlog` route across
// all of them. The one exception is a start of a ticket with an open direct
// dependency: annotating it reads the store's dependency order, as it does on
// every surface that annotates the ticket (dependencyOrderOnce).
//
// The self it reads against is this checkout, the attribution Store.Apply
// stamps on the event, so "ours" here is exactly the holder the write will
// name. [LAW:one-source-of-truth]
//
// takeover is the line owed once Apply lands when --take crossed a foreign
// hold, so a transition that fails after the gate announces no takeover.
// The action returned is the one Apply writes: a start on a ticket whose own record
// already names this checkout, in a lane this checkout does not hold now —
// somebody took it since, or this checkout's claim expired — comes back as a
// reclaim, so taking the lane back records the event that does it. An expired
// claim is not a claim, for this checkout as for any other.
//
// admit is asked of every transition the gate weighs, whoever holds the lane,
// after the issue's own refusals and before the hold: crossing a hold cannot
// satisfy it, so a takeover is not worth confirming for what it refuses. It is
// handed the plan Apply would write with its lane decided (claims.LanePlan),
// and what that plan takes decides its verdict. [LAW:dataflow-not-control-flow]
func authorizeHold(ctx context.Context, inv Invocation, ap *app.App, issueID model.ID, prior ticketState, action model.Action, admit admitFunc, take bool, freshness func() (claims.Freshness, error), gather func() (checkoutFacts, error)) (model.Action, holdReading, string, error) {
	// A takeover is worth confirming only for a transition that can land. The
	// issue's own rules refuse a frozen issue, a container, and a move across
	// categories whoever holds the lane, so their refusal answers
	// first; gating first would send the caller to --take and then to this
	// same refusal. Store.Apply runs them again on the row it writes.
	// [LAW:single-enforcer]
	//
	// A transition that will record nothing crosses no hold, so it is not
	// gated: demanding --take for it, or announcing one, would describe an act
	// that never happens. A start is the exception the ticket's own record
	// cannot see: its lane may have been taken through a sibling since, or its
	// claim expired, and only the lane read below can tell.
	self := ownAttribution(ap)
	now := time.Now()
	set, err := storage.StatusesInForce(ctx, ap.Store)
	if err != nil {
		return nil, holdReading{}, "", err
	}
	plan, err := landable(prior, action, self, set, now)
	if err != nil {
		return nil, holdReading{}, "", err
	}
	_, starts := action.(model.Start)
	if !plan.Records() && !starts {
		return action, holdReading{}, "", nil
	}
	family, err := ap.Store.LaneFamily(ctx, issueID)
	if err != nil {
		return nil, holdReading{}, "", err
	}
	verb := action.Name().Verb()
	telemetry.Set(ctx, verb+".lane_family_issues", len(family.Issues))
	lane, err := claims.NewLane(issueID, family)
	if err != nil {
		return nil, holdReading{}, "", err
	}
	fresh, err := freshness()
	if err != nil {
		return nil, holdReading{}, "", err
	}
	// Whether this checkout holds the lane is relationOf over the lane's
	// standing, the one reading routing makes. [LAW:one-source-of-truth] The
	// machine's checkouts can only add to what that standing gives this
	// checkout — they void other checkouts' events, and a locked worktree keeps
	// its claim past the window — so a standing read without them that already
	// says ours is final, and only then is the enumeration skipped. The reading
	// is made once, when first asked.
	read := sync.OnceValues(func() (laneReading, error) {
		standing := lane.Standing(fresh, claims.LocalCheckouts{})
		if relationOf(standing, self) == laneOurs {
			return laneReading{standing: standing}, nil
		}
		checkouts, err := gather()
		if err != nil {
			return laneReading{}, err
		}
		return laneReading{standing: lane.Standing(fresh, checkouts.local), addresses: checkouts.addresses}, nil
	})
	// What the transition takes is the plan's, decided on the lane: a start its
	// record says takes nothing asks it, and takes the lane back from whoever
	// holds it now or from an expired claim. Any other transition is decided by
	// its record, so admit refuses it before the hold is read.
	taking, err := plan.OnLane(func() (bool, error) {
		reading, err := read()
		if err != nil {
			return false, err
		}
		return relationOf(reading.standing, self) == laneOurs, nil
	})
	if err != nil {
		return nil, holdReading{}, "", err
	}
	action = taking.Action()
	if err := admit(ctx, inv, ap, taking); err != nil {
		return nil, holdReading{}, "", err
	}
	reading, err := read()
	if err != nil {
		return nil, holdReading{}, "", err
	}
	relation := relationOf(reading.standing, self)
	// Recorded before the takeover is weighed, so a refused takeover's event
	// still says whose lane it met.
	telemetry.Set(ctx, verb+".lane_held", relation != laneUnclaimed)
	takeover := ""
	if relation == laneHeldForeign {
		// relationOf answers laneHeldForeign for a Held standing and nothing else.
		line := heldByLine(issueID, reading.standing.(claims.Held), reading.addresses, now)
		if takeover, err = confirmFreshTakeover(inv.Stdin, inv.Stdout, line, crossingOf(action.Name()), take); err != nil {
			return nil, holdReading{}, "", err
		}
	}
	return action, holdReading{lane: lane, standing: reading.standing, addresses: reading.addresses}, takeover, nil
}

// laneReading is a lane's standing as the hold gate read it, and the addresses
// of the machine's checkouts when the reading needed them.
type laneReading struct {
	standing  claims.Standing
	addresses map[model.Attribution]workspace.Checkout
}

// landable runs the issue's own refusal of action on the state the gate read —
// claims.PlanStatus, the plan both engines run inside Apply — under the status
// set in force, at the gate's instant, taken by self, and returns that plan.
func landable(prior ticketState, action model.Action, self model.Attribution, set model.StatusSet, at time.Time) (claims.StatusPlan, error) {
	switch action := action.(type) {
	case model.StatusAction:
		return claims.PlanStatus(prior.issue, prior.events, action, set, at.UTC(), self)
	}
	// withHoldGate wraps only start, move and done, so anything else is a
	// wiring error, not a caller's mistake. [LAW:no-silent-failure]
	return claims.StatusPlan{}, fmt.Errorf("hold gate: %T is neither a status action nor a phase move", action)
}

// heldByLine names who holds a ticket the caller is about to act on: the
// checkout — its path and branch when this machine can address it — and how
// recently it last acted in the lane.
func heldByLine(issueID model.ID, held claims.Held, addresses map[model.Attribution]workspace.Checkout, now time.Time) string {
	return fmt.Sprintf("%s is held by %s (active %s ago)", issueID, checkoutAddress(held.By, addresses), humanizeCoarseDuration(now.Sub(held.LastActivity)))
}

// authorizeStart is what `lit start` owes once the hold gate has passed: the
// transfer notice when Apply reports the claim changed hands and the lane's
// standing names the predecessor as its holder, the empty string otherwise;
// and, for the statusline file, the start with its lane's count for its rollup
// progress, and the phase the start left the ticket in. A handover from anyone
// the lane does not name — nobody holds it, or somebody else does — goes
// unannounced, and the gate is the one read that knows the lane's standing.
// The count is that same reading with the written ticket in place of the one
// read, so it costs no second read, and a start that reopens a closed ticket
// counts it as no longer done. [LAW:one-source-of-truth]
func authorizeStart(ctx context.Context, _ Invocation, _ *app.App, _ model.ID, _ ticketState, action model.Action, hold holdReading) (afterApply, error) {
	return func(written ticketState, handover *claims.Handover) (string, statusline.Facts) {
		transfer := transferNotice(hold.standing, handover, hold.addresses)
		telemetry.Set(ctx, "start.handover", handover != nil)
		telemetry.Set(ctx, "start.transfer_announced", transfer != "")
		return transfer, statusline.Facts{started(hold.lane.ProgressWith(written.issue), written.issue), statusRead(written)}
	}, nil
}

// confirmFreshTakeover is the deliberate act the design demands before a
// foreign hold may be crossed — never a lock, always an explicit crossing.
// --take is that crossing wherever it is passed, and the line saying so is
// returned for the transition to print once Apply has landed it, so a
// transition that fails after the gate announces no takeover. Without it, an
// interactive terminal is prompted and a non-interactive caller (an agent, a
// script, a test capturing output into a buffer) is refused: "an agent without
// a TTY can take over a fresh-claimed lane only by passing the explicit flag."
// --take is read before the terminal is, so the flag the refusal names works at
// a terminal too. interactive is the same signal openOrPrintWorkflowFile uses,
// so a captured-stdout test never blocks on a stdin read it did not ask for.
//
// line is heldByLine's naming of the holder; how is what crossing it does.
func confirmFreshTakeover(stdin io.Reader, stdout io.Writer, line string, how crossing, take bool) (announcement string, err error) {
	if take {
		return line + how.announce, nil
	}
	if !interactive(stdin, stdout) {
		return "", takeoverUnconfirmedError{Message: line + how.refusal}
	}
	confirmed, err := askYesNo(stdin, stdout, line+how.ask)
	if err != nil {
		return "", err
	}
	if !confirmed {
		return "", takeoverUnconfirmedError{Message: "takeover declined"}
	}
	return "", nil
}

// crossing is what --take does to a hold, in the words the gate says it with.
// An establishing verb (claims.Establishes) makes the caller the holder, so it
// takes the lane over; a phase move records work on the ticket and leaves the
// hold where it was, so it acts on held work and says so rather than claiming
// a transfer that never happens.
type crossing struct {
	announce, refusal, ask string
}

var (
	takesOver = crossing{
		announce: " — taking over (--take)\n",
		refusal:  " — pass --take to take it over",
		ask:      "\ntake it over?",
	}
	actsOnHeld = crossing{
		announce: " — acting on it without taking it over (--take)\n",
		refusal:  " — pass --take to act on it without taking it over",
		ask:      "\nact on it without taking it over?",
	}
)

func crossingOf(verb model.ActionName) crossing {
	if claims.Establishes(verb) {
		return takesOver
	}
	return actsOnHeld
}

// askYesNo asks question at the terminal and reports whether the answer
// starts with y. Anything else — including no answer at all — is a no, so the
// destructive side of every gate that asks is the one a person has to type.
// [LAW:single-enforcer] the takeover and the purge gates ask through here.
//
// The answer is read a byte at a time, never through a buffer, so a run that
// asks more than once — a bulk start meeting two held lanes — leaves each
// later answer on stdin for the question it answers.
func askYesNo(stdin io.Reader, stdout io.Writer, question string) (bool, error) {
	if _, err := fmt.Fprintf(stdout, "%s [y/N] ", question); err != nil {
		return false, err
	}
	var answer []byte
	for b := make([]byte, 1); ; {
		n, err := stdin.Read(b)
		if n == 1 && b[0] == '\n' {
			break
		}
		answer = append(answer, b[:n]...)
		if err == io.EOF {
			break
		}
		if err != nil {
			return false, fmt.Errorf("read confirmation: %w", err)
		}
	}
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(string(answer))), "y"), nil
}

// takeoverUnconfirmedError is the gate's answer when a live foreign hold was
// not crossed: no --take off a terminal, or a "no" at the prompt. Both are the
// gate working, not a fault, so the type carries that to the sinks, which name
// --take instead of the default advice to retry and run `lit doctor`. One type
// for both arms: what each says differs, the act that clears them — --take —
// does not. [LAW:one-type-per-behavior]
type takeoverUnconfirmedError struct {
	Message string
}

func (e takeoverUnconfirmedError) Error() string { return e.Message }
