package lifecycle

import (
	"fmt"
	"strings"
	"time"
)

// The leaf lifecycle of a single issue is a sum type: one variant per
// category, each carrying the status name it is in and exactly the fields
// meaningful in that category — the close timestamp, resolution and redirect
// target only when finished — and one for a status the set in force does not
// define, whose category is unknown, so it keeps whatever its row holds.
//
// [LAW:types-are-the-program] A close timestamp on a ticket the set calls
// unfinished is unrepresentable: only finishedState and undefinedState have
// the field, so the illegal state cannot be constructed. Ownership (assignee) is deliberately absent here — it
// is orthogonal to the status state machine and lives on the issue itself, not
// in the lifecycle. [LAW:decomposition]

// StatusPrimitive is the sealed leaf lifecycle carrying a single issue's status.
// Its only implementations are the four variants below; AllOf (a
// container, whose category derives from children) is deliberately not one,
// since it does not satisfy Actionable.
// [LAW:one-type-per-behavior] One contract identifies "this lifecycle is an
// own-able leaf status" so the projection boundary discriminates on it instead
// of enumerating concrete variants.
type StatusPrimitive interface {
	Actionable
	// Name is the status the ticket is in.
	Name() StatusName
	// ClosedAt is the close timestamp, present only on a finished ticket and
	// nil on every other. The projection seam reads it without knowing the
	// variant.
	ClosedAt() *time.Time
	// Resolution is the close reason, present only on a finished ticket and nil
	// on every other; on an unfinished one it is structurally absent.
	Resolution() *Resolution
	// RedirectTarget is the canonical ticket a duplicate/superseded close
	// redirects to, present only on a finished ticket whose resolution
	// redirects. NewStatus attaches it only beside a redirecting resolution, so
	// a target on a terminal or absent resolution is unrepresentable.
	RedirectTarget() *string
	// CarriedBy is the status the ticket stands in once carry carries it onto
	// another config's statuses.
	CarriedBy(carry StatusCarrier) StatusName
}

type notStartedState struct{ name StatusName }

func (notStartedState) Category() Category { return NotStarted }
func (notStartedState) Progress() Progress { return progressOf(NotStarted) }
func (n notStartedState) Name() StatusName { return n.name }
func (n notStartedState) CarriedBy(carry StatusCarrier) StatusName {
	return carry(n.name, NotStarted)
}
func (notStartedState) ClosedAt() *time.Time    { return nil }
func (notStartedState) Resolution() *Resolution { return nil }
func (notStartedState) RedirectTarget() *string { return nil }
func (n notStartedState) Apply(action StatusAction, set StatusSet, at time.Time) (Lifecycle, error) {
	return applyStatusAction(n, action, set, at)
}

type activeState struct{ name StatusName }

func (activeState) Category() Category { return Active }
func (activeState) Progress() Progress { return progressOf(Active) }
func (a activeState) Name() StatusName { return a.name }
func (a activeState) CarriedBy(carry StatusCarrier) StatusName {
	return carry(a.name, Active)
}
func (activeState) ClosedAt() *time.Time    { return nil }
func (activeState) Resolution() *Resolution { return nil }
func (activeState) RedirectTarget() *string { return nil }
func (a activeState) Apply(action StatusAction, set StatusSet, at time.Time) (Lifecycle, error) {
	return applyStatusAction(a, action, set, at)
}

// closeFields is what a close records: when, why, and the ticket a
// redirecting close points to.
type closeFields struct {
	// closedAt is a pointer because legacy rows and field-wise merges can settle
	// on a finished ticket without a known timestamp; the strongest TRUE theorem
	// is "finished may carry a close time," not "finished always has one".
	closedAt *time.Time
	// resolution is a pointer for the same reason closedAt is: a `done`, a
	// legacy row, or a field-wise merge can finish a ticket with no resolution.
	// `lit close` requires one at its command boundary, but the type does not.
	resolution *Resolution
	// redirectTarget is the canonical ticket a redirecting resolution points to.
	// It is a pointer because a legacy redirecting close (backfill-ambiguous, or
	// pre-column) may carry no recoverable target. The store's close-validation
	// floor requires one for every NEW redirecting close, and closeFieldsOf
	// drops a target beside a non-redirecting resolution, so the pairings this
	// type leaves representable are exactly the legal ones.
	redirectTarget *string
}

// closeFieldsOf is the close a row records, copied, with the redirect target
// kept only beside a redirecting resolution — the target is that
// resolution's payload.
func closeFieldsOf(closedAt *time.Time, resolution *Resolution, redirectTarget *string) closeFields {
	if resolution == nil || !resolution.RedirectsToCanonical() {
		redirectTarget = nil
	}
	return closeFields{closedAt: cloneTime(closedAt), resolution: cloneResolution(resolution), redirectTarget: normalizeRedirectTarget(redirectTarget)}
}

func (f closeFields) ClosedAt() *time.Time    { return cloneTime(f.closedAt) }
func (f closeFields) Resolution() *Resolution { return cloneResolution(f.resolution) }
func (f closeFields) RedirectTarget() *string { return cloneString(f.redirectTarget) }

type finishedState struct {
	name StatusName
	closeFields
}

func (finishedState) Category() Category { return Finished }
func (finishedState) Progress() Progress { return progressOf(Finished) }
func (f finishedState) Name() StatusName { return f.name }
func (f finishedState) CarriedBy(carry StatusCarrier) StatusName {
	return carry(f.name, Finished)
}
func (f finishedState) Apply(action StatusAction, set StatusSet, at time.Time) (Lifecycle, error) {
	return applyStatusAction(f, action, set, at)
}

// undefinedState is a ticket in a status the set in force does not define,
// which only a source written outside lit holds (a recovery rebuild writes its
// source as it was). Its category is unknown, so it keeps the close its row
// records, whatever that is, and lit doctor names it. It reads as not
// started, so it stands in the backlog, where it is seen. A carry leaves it
// where it stands (Carried), so a config that defines its status restores it
// whole; a move to any status the set defines, or a verb, repairs it.
type undefinedState struct {
	name StatusName
	closeFields
}

func (undefinedState) Category() Category { return NotStarted }
func (undefinedState) Progress() Progress { return progressOf(NotStarted) }
func (u undefinedState) Name() StatusName { return u.name }

// CarriedBy is where the ticket stands: a carry keeps a ticket's category,
// and this one has none to keep.
func (u undefinedState) CarriedBy(StatusCarrier) StatusName { return u.name }

// Apply repairs the ticket. A move enters the status it names in whatever
// category the set gives that status, keeping the row's close where that
// category is finished (NewStatus); a verb enters the first status of its
// category, as it would from anywhere else in another category.
func (u undefinedState) Apply(action StatusAction, set StatusSet, at time.Time) (Lifecycle, error) {
	if move, ok := action.(Move); ok {
		if !set.Defines(move.To) {
			return nil, UnknownStatusError{Name: move.To, Set: set}
		}
		return NewStatus(move.To, set, u.closedAt, u.resolution, u.redirectTarget), nil
	}
	return enter(action, set, at), nil
}

// NewStatus builds the leaf variant for status name under set: the category
// set gives the name decides the variant, and closedAt, resolution and
// redirectTarget attach only to a finished one, or to an undefined one, whose
// category nobody knows, so it loses nothing its row holds.
// [LAW:single-enforcer] The one place flat (name, closedAt, resolution,
// redirectTarget) row data becomes a typed leaf lifecycle, so no caller can
// mint a variant with a field meaningless in its category.
func NewStatus(name StatusName, set StatusSet, closedAt *time.Time, resolution *Resolution, redirectTarget *string) StatusPrimitive {
	category, defined := set.CategoryOf(name)
	switch {
	case !defined:
		return undefinedState{name: name, closeFields: closeFieldsOf(closedAt, resolution, redirectTarget)}
	case category == Finished:
		return finishedState{name: name, closeFields: closeFieldsOf(closedAt, resolution, redirectTarget)}
	case category == Active:
		return activeState{name: name}
	default:
		return notStartedState{name: name}
	}
}

// applyStatusAction is the transition shared by every leaf. A move names the
// status it goes to (applyMove); every other action names the category it
// moves the ticket into, and the ticket enters that category's first status in
// set. A ticket already in the category is returned as it is, so the store
// recognizes a no-op — a start on active work reclaims it in the status it
// reached, a re-close keeps its resolution. Entering finished stamps the close
// time, at, and attaches the action's outcome, resolution and redirect target both;
// every other category carries none of them, so a close time, resolution, or
// redirect target can never linger on an unfinished ticket.
// [LAW:one-source-of-truth] The action→category mapping is the variant's
// Target; this function maintains no parallel table.
func applyStatusAction(current StatusPrimitive, action StatusAction, set StatusSet, at time.Time) (Lifecycle, error) {
	if move, ok := action.(Move); ok {
		return applyMove(current, move, set)
	}
	if current.Category() == action.Target(set) {
		return current, nil
	}
	return enter(action, set, at), nil
}

// enter is a ticket action moves into the category it targets, at that
// category's first status in set.
func enter(action StatusAction, set StatusSet, at time.Time) StatusPrimitive {
	target := action.Target(set)
	name := set.First(target)
	switch target {
	case Finished:
		closedAt := at.UTC()
		return finishedState{name: name, closeFields: closeFields{closedAt: &closedAt, resolution: closeResolution(action), redirectTarget: closeRedirectTarget(action)}}
	case Active:
		return activeState{name: name}
	default:
		return notStartedState{name: name}
	}
}

// applyMove moves current to the status move names, inside its category: the
// category and, for a finished ticket, its close fields are kept, so only the
// name changes. A name set does not define, and one in another category, are
// refused; the same name is the no-op.
func applyMove(current StatusPrimitive, move Move, set StatusSet) (Lifecycle, error) {
	to, defined := set.CategoryOf(move.To)
	if !defined {
		return nil, UnknownStatusError{Name: move.To, Set: set}
	}
	if to != current.Category() {
		return nil, CategoryMoveError{From: current.Name(), To: move.To, FromCategory: current.Category(), ToCategory: to}
	}
	switch c := current.(type) {
	case finishedState:
		c.name = move.To
		return c, nil
	case activeState:
		return activeState{name: move.To}, nil
	default:
		return notStartedState{name: move.To}, nil
	}
}

// UnknownStatusError is a move to a status the set in force does not define.
type UnknownStatusError struct {
	Name StatusName
	Set  StatusSet
}

// RefusesCommand marks the move refused for the command as issued: no rerun
// of it can name a status the set does not define (model.Refusal).
func (UnknownStatusError) RefusesCommand() {}

func (e UnknownStatusError) Error() string {
	names := make([]string, 0, len(e.Set.Names()))
	for _, name := range e.Set.Names() {
		names = append(names, string(name))
	}
	return fmt.Sprintf("%q is not a status of this workspace (statuses: %s)", e.Name, strings.Join(names, ", "))
}

// CategoryMoveError is a move across categories, which only the verbs that
// cross a category make: it names the verb that does.
type CategoryMoveError struct {
	From, To                 StatusName
	FromCategory, ToCategory Category
}

// RefusesCommand marks the move refused for the command as issued; its
// message names the verb that does cross (model.Refusal).
func (CategoryMoveError) RefusesCommand() {}

func (e CategoryMoveError) Error() string {
	return fmt.Sprintf("%s is %s and %s is %s; `move` stays inside a category, and %s moves a ticket to %s", e.From, e.FromCategory.Display(), e.To, e.ToCategory.Display(), crossingVerb(e.ToCategory), e.ToCategory.Display())
}

// crossingVerb is the command that moves a ticket into category c.
func crossingVerb(c Category) string {
	switch c {
	case Active:
		return "`lit start`"
	case Finished:
		return "`lit done` (or `lit close`)"
	default:
		return "`lit open`"
	}
}

// closeResolution projects the resolution a closing action records: Close
// carries its outcome's resolution; Done is the neutral success close and
// records none. [LAW:dataflow-not-control-flow] The variant is the value the
// one transition varies on. A Close minted without an outcome is a
// constructor bug, and it panics here the same way impostor Retention values
// do — loud at the source, never nil-guarded at readers. [LAW:no-silent-failure]
func closeResolution(action StatusAction) *Resolution {
	if c, ok := action.(Close); ok {
		if c.Outcome == nil {
			panic("lifecycle: Close action requires an Outcome; use Done for the neutral success close")
		}
		r := c.Outcome.Resolution()
		return &r
	}
	return nil
}

// closeRedirectTarget projects the redirect target a closing action records:
// only the redirecting Outcome variants carry one, read structurally off the
// variant's field.
// [LAW:dataflow-not-control-flow] Like closeResolution, the variant is the
// value the one transition varies on.
func closeRedirectTarget(action StatusAction) *string {
	c, ok := action.(Close)
	if !ok {
		return nil
	}
	var target string
	switch o := c.Outcome.(type) {
	case Duplicate:
		target = o.Of
	case Superseded:
		target = o.By
	default:
		return nil
	}
	return normalizeRedirectTarget(&target)
}

// normalizeRedirectTarget is the one definition of the target's canonical
// form: trimmed, with blank as nil, so "a redirecting close whose target is
// unknown" has exactly one representation for the store's validation floor
// and every reader to key on. Both leaf-construction boundaries — the close
// transition and NewStatus hydration (which can receive an empty string from
// JSON or a legacy row) — route through it, so a second representation of
// absence cannot reach a leaf. Returns a fresh pointer, never an alias of
// the input. [LAW:one-source-of-truth]
func normalizeRedirectTarget(target *string) *string {
	if target == nil {
		return nil
	}
	trimmed := strings.TrimSpace(*target)
	if trimmed == "" {
		return nil
	}
	return &trimmed
}

func cloneTime(value *time.Time) *time.Time {
	if value == nil {
		return nil
	}
	clone := *value
	return &clone
}

func cloneString(value *string) *string {
	if value == nil {
		return nil
	}
	clone := *value
	return &clone
}
