package annotation

import (
	"fmt"

	"github.com/promptctl/links-issue-tracker/internal/model"
)

// NeedsDesignLabel is the reserved label that flags an issue as awaiting
// design work.
const NeedsDesignLabel = "needs-design"

// ExternalLabel is the reserved label that flags an issue whose resolution is
// an event outside this repository — an upstream fix, a vendor release. The
// issue is correct and open, but no work here can move it; its description
// names the event and how to re-check it, and whatever waits on it depends on
// it with an ordinary blocked-by edge.
const ExternalLabel = "external"

// Blocker is how a blocking kind holds an issue back: how the reason reads,
// and what clears it. A blocking kind is minted with its Blocker as its
// disposition (register), so the kind and how it blocks are one declaration.
//
// via is the epic a reason was passed down from, for the ViaEpic arm, and
// empty for every other arm: ClassifyReadiness refuses a reason whose via
// disagrees with its arm, so a direct arm never reads one.
//
// [LAW:types-are-the-program] Routing reads the arm's type — a Dependency, an
// EarlierSibling, a ReservedLabel settled outside, any of them passed down
// ViaEpic — rather than flags each arm answers, so one reason cannot be two of
// those at once. An arm that leaves out Phrase or Clears does not satisfy
// Blocker, and the unexported disposition method keeps every arm in this
// package, beside the kinds that declare them. An arm says nothing about its
// readiness role: being a Blocker is what makes its kind RoleBlocking.
// [LAW:one-type-per-behavior] Kinds that behave alike share an arm: the two
// label kinds differ only in the label and who settles it, and every reason an
// epic passes down is one arm wrapping the epic's own.
type Blocker interface {
	// Phrase is the reason as a reader sees it, from the annotation's message.
	Phrase(message string, via model.ID) string
	// Clears says what makes the reason stop blocking subject: the work that
	// discharges it, and the command that does.
	Clears(message string, subject, via model.ID) string
	disposition
}

// Dependency is an open ticket the issue depends on by its own blocked-by
// edge. The message is the ticket's id.
type Dependency struct{}

// EarlierSibling is an earlier ticket in the issue's own lane, under the same
// epic, still open. The message is the ticket's id.
type EarlierSibling struct{}

// ReservedLabel is a reserved label on the issue, settled by work in this
// repository or, SettledOutside, only by an event outside it. It is phrased
// from Label, not from the message, so a reason that crossed a boundary
// without its message still names its label.
type ReservedLabel struct {
	Label          string
	SettledOutside bool
}

// RequiredField is a required field of the issue left empty. The message is
// the field's name.
type RequiredField struct{}

// ViaEpic is a reason an epic above the issue holds for itself, passed down to
// everything under it: Of is how it holds the epic back, and the annotation's
// via names the epic. An epic is finished by its children, so whatever blocks
// it blocks them, until it clears on the epic or the issue leaves it.
type ViaEpic struct{ Of Blocker }

func (Dependency) disposition()     {}
func (EarlierSibling) disposition() {}
func (ReservedLabel) disposition()  {}
func (RequiredField) disposition()  {}
func (ViaEpic) disposition()        {}

// Arm is the reason as it holds whichever issue holds it: b itself, or for a
// reason passed down, the epic's own. What a reason waits on or who settles it
// is the same wherever it was raised; only its phrasing and its clearing act
// say where. [LAW:one-source-of-truth]
func Arm(b Blocker) Blocker {
	if passed, ok := b.(ViaEpic); ok {
		return passed.Of
	}
	return b
}

// Label is the dependency as a "blocked by:" line names it.
func (Dependency) Label(message string, via model.ID) DependencyLabel {
	return DependencyLabel{ID: model.ID(message), Via: via}
}

func (d Dependency) Phrase(message string, via model.ID) string {
	return fmt.Sprintf("blocker %s still open", d.Label(message, via))
}

func (Dependency) Clears(message string, subject, _ model.ID) string {
	blocker := model.ID(message)
	return fmt.Sprintf("clears when %s is done or closed, or when `lit dep rm %s --blocked-by %s` drops the edge", blocker, subject, blocker)
}

func (EarlierSibling) Phrase(message string, _ model.ID) string {
	return fmt.Sprintf("earlier sibling %s still open", model.ID(message))
}

func (EarlierSibling) Clears(message string, subject, _ model.ID) string {
	sibling := model.ID(message)
	return fmt.Sprintf("clears when %s is done or closed, or when %s leaves that lane (`lit update %s --lane <key>`) or is ranked ahead of it (`lit rank %s --above %s`)", sibling, subject, subject, subject, sibling)
}

func (l ReservedLabel) Phrase(string, model.ID) string { return l.Label }

func (l ReservedLabel) Clears(_ string, subject, _ model.ID) string {
	return fmt.Sprintf("clears when `lit label rm %s %s` removes the label, once the work it marks is settled", subject, l.Label)
}

func (RequiredField) Phrase(message string, _ model.ID) string { return "missing " + message }

func (RequiredField) Clears(message string, subject, _ model.ID) string {
	return fmt.Sprintf("clears when %s's %s is set", subject, message)
}

// Phrase is the epic's own reason, naming the epic it holds.
func (v ViaEpic) Phrase(message string, via model.ID) string {
	return fmt.Sprintf("%s (via epic %s)", v.Of.Phrase(message, ""), via)
}

// Clears is the epic's own clearing act, or subject leaving the epic.
func (v ViaEpic) Clears(message string, subject, via model.ID) string {
	return fmt.Sprintf("%s; or when %s moves out from under %s (`lit parent set --child %s --parent <epic>`)", v.Of.Clears(message, via, ""), subject, via, subject)
}

// DependencyLabel is a dependency as a "blocked by:" line names it: its id,
// and the epic above whose edge it is, empty for the issue's own. It carries
// the ids typed, so it prints held as an id does. [LAW:types-are-the-program]
type DependencyLabel struct {
	ID  model.ID
	Via model.ID
}

// Format prints the id held to its row, naming the epic whose edge it is.
func (l DependencyLabel) Format(f fmt.State, verb rune) {
	rendered := l.ID.Raw()
	if l.Via != "" {
		rendered += fmt.Sprintf(" (via epic %s)", l.Via)
	}
	model.FormatHeld(f, verb, rendered)
}
