package lifecycle

// The lifecycle action is a sealed sum: one variant per action, each carrying
// exactly its payload. Start carries the new owner; Close carries the outcome
// (why the work was not finished); every other action carries nothing.
//
// [LAW:types-are-the-program] An assignee on close, a redirect target on a
// terminal outcome, or a resolution on reopen are unconstructible — the
// variant has no field to put them in. ActionName survives only as the
// persisted event-verb encoding (Name()); the sum itself never reaches disk.

// Action is the sealed lifecycle-action sum. Its only implementations are the
// eight variants below; isAction seals the set to this package.
type Action interface {
	// Name is the persisted event verb — the events-table encoding stays a
	// string; the variant exists only in memory.
	Name() ActionName
	isAction()
}

// StatusAction is the subset of actions that drive the status state machine,
// and Target is the one forward action→category map the machine consumes.
// Retention actions (archive/unarchive/delete/restore) act on the orthogonal
// Retention axis and have no status target, so they are deliberately not
// StatusActions — "apply a retention action to the status machine" is
// unrepresentable rather than runtime-rejected. [LAW:one-source-of-truth]
type StatusAction interface {
	Action
	// Target is the category the action moves a ticket into, under the
	// status set in force, or why set gives it none.
	Target(set StatusSet) (Category, error)
}

// RetentionAction is the subset of actions that drive the retention state
// machine — the whole input domain of the Retain transition table. Together
// with StatusAction it partitions the sealed sum, so which axis an action
// belongs to is the sum's own structure: an activity action reaching the
// retention machine is unrepresentable rather than a runtime-rejected table
// row. [LAW:types-are-the-program]
type RetentionAction interface {
	Action
	isRetentionAction()
}

// Start claims the issue: it is the only action that rewrites the assignee,
// so it is the only variant that carries one.
//
// Reclaim says the issue's lane is held by somebody other than the taker,
// even though the issue's own record names the taker. A hold belongs to a
// lane, so a sibling's start can move it while this issue's history stays
// unchanged, and a start that read only that history would take nothing back
// and record nothing. Only a reader of the lane can know this, so the hold
// gate sets it.
type Start struct {
	Assignee string
	Reclaim  bool
}

func (Start) Name() ActionName                   { return ActionStart }
func (Start) Target(StatusSet) (Category, error) { return Active, nil }
func (Start) isAction()                          {}

// Done is the neutral success close: the work finished, no resolution recorded.
type Done struct{}

func (Done) Name() ActionName                   { return ActionDone }
func (Done) Target(StatusSet) (Category, error) { return Finished, nil }
func (Done) isAction()                          {}

// Close ends the work unfinished; the Outcome says why, and carries the
// redirect target exactly when the outcome redirects.
type Close struct{ Outcome Outcome }

func (Close) Name() ActionName                   { return ActionClose }
func (Close) Target(StatusSet) (Category, error) { return Finished, nil }
func (Close) isAction()                          {}

type Reopen struct{}

func (Reopen) Name() ActionName                   { return ActionReopen }
func (Reopen) Target(StatusSet) (Category, error) { return NotStarted, nil }
func (Reopen) isAction()                          {}

// Move moves a ticket to another status of the category it is in: the status
// moves between the steps of one stage of work, never across stages, so the
// verbs that cross a category (start, done, close, open) stay its one door and
// keep their claims and close fields. Its target category is the category of
// the status it names; a status set does not define has none, and the move is
// refused.
// [LAW:single-enforcer] The one refusal of a move to an undefined status, for
// a ticket and an epic alike.
type Move struct{ To StatusName }

func (Move) Name() ActionName { return ActionMove }
func (m Move) Target(set StatusSet) (Category, error) {
	c, defined := set.CategoryOf(m.To)
	if !defined {
		return "", UnknownStatusError{Name: m.To, Set: set}
	}
	return c, nil
}
func (Move) isAction() {}

type Archive struct{}

func (Archive) Name() ActionName   { return ActionArchive }
func (Archive) isAction()          {}
func (Archive) isRetentionAction() {}

type Unarchive struct{}

func (Unarchive) Name() ActionName   { return ActionUnarchive }
func (Unarchive) isAction()          {}
func (Unarchive) isRetentionAction() {}

type Delete struct{}

func (Delete) Name() ActionName   { return ActionDelete }
func (Delete) isAction()          {}
func (Delete) isRetentionAction() {}

type Restore struct{}

func (Restore) Name() ActionName   { return ActionRestore }
func (Restore) isAction()          {}
func (Restore) isRetentionAction() {}

// Outcome is the sealed close reason a Close action carries. The redirecting
// outcomes (Duplicate, Superseded) each carry the canonical ticket they
// redirect to; the terminal outcomes (Obsolete, Wontfix) carry nothing, so a
// redirect target on them cannot be expressed. The target travels through the
// status machine into the closed leaf and persists as its own column beside
// resolution, so write and read are projections of this one shape — there is
// no read-time re-derivation to keep in agreement.
type Outcome interface {
	// Resolution is the persisted column encoding of this outcome.
	Resolution() Resolution
	isOutcome()
}

// Duplicate closes the issue as a duplicate of the canonical ticket Of.
type Duplicate struct{ Of string }

func (Duplicate) Resolution() Resolution { return ResolutionDuplicate }
func (Duplicate) isOutcome()             {}

// Superseded closes the issue in favor of the ticket By that replaced it.
type Superseded struct{ By string }

func (Superseded) Resolution() Resolution { return ResolutionSuperseded }
func (Superseded) isOutcome()             {}

type Obsolete struct{}

func (Obsolete) Resolution() Resolution { return ResolutionObsolete }
func (Obsolete) isOutcome()             {}

type Wontfix struct{}

func (Wontfix) Resolution() Resolution { return ResolutionWontfix }
func (Wontfix) isOutcome()             {}
