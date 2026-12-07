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
// [LAW:types-are-the-program] Routing reads the arm's type — a Dependency, an
// EarlierSibling, a ReservedLabel settled outside — rather than flags each arm
// answers, so one reason cannot be two of those at once. An arm that leaves
// out Phrase or Clears does not satisfy Blocker, and the unexported
// disposition method keeps every arm in this package, beside the kinds that
// declare them. An arm says nothing about its readiness role: being a Blocker
// is what makes its kind RoleBlocking. Nor does it say whether the reason was
// passed down from an epic: that is the annotation's Via, and PassedPhrase and
// PassedClears are the one place it is worded.
// [LAW:one-type-per-behavior] Kinds that behave alike share an arm: the two
// label kinds differ only in the label and who settles it.
type Blocker interface {
	// Phrase is the reason as a reader sees it, from the annotation's message.
	Phrase(message string) string
	// Clears says what makes the reason stop blocking holder, the issue that
	// holds it for itself: the work that discharges it, and the command that
	// does.
	Clears(message string, holder model.ID) string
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

func (Dependency) disposition()     {}
func (EarlierSibling) disposition() {}
func (ReservedLabel) disposition()  {}
func (RequiredField) disposition()  {}

// Label is the dependency as a "blocked by:" line names it, passed down from
// via or, when via is empty, the issue's own edge.
func (Dependency) Label(message string, via model.ID) DependencyLabel {
	return DependencyLabel{ID: model.ID(message), Via: via}
}

func (Dependency) Phrase(message string) string {
	return fmt.Sprintf("blocker %s still open", model.ID(message))
}

func (Dependency) Clears(message string, holder model.ID) string {
	blocker := model.ID(message)
	return fmt.Sprintf("clears when %s is done or closed, or when `lit dep rm %s --blocked-by %s` drops the edge", blocker, holder, blocker)
}

func (EarlierSibling) Phrase(message string) string {
	return fmt.Sprintf("earlier sibling %s still open", model.ID(message))
}

func (EarlierSibling) Clears(message string, holder model.ID) string {
	sibling := model.ID(message)
	return fmt.Sprintf("clears when %s is done or closed, or when %s leaves that lane (`lit update %s --lane <key>`) or is ranked ahead of it (`lit rank %s --above %s`)", sibling, holder, holder, holder, sibling)
}

func (l ReservedLabel) Phrase(string) string { return l.Label }

func (l ReservedLabel) Clears(_ string, holder model.ID) string {
	return fmt.Sprintf("clears when `lit label rm %s %s` removes the label, once the work it marks is settled", holder, l.Label)
}

func (RequiredField) Phrase(message string) string { return "missing " + message }

func (RequiredField) Clears(message string, holder model.ID) string {
	return fmt.Sprintf("clears when %s's %s is set", holder, message)
}

// PassedPhrase is a reason as the issue it holds reads it: the arm's phrase,
// naming the epic it was passed down from when via is set.
func PassedPhrase(by Blocker, message string, via model.ID) string {
	return by.Phrase(message) + viaEpic(via)
}

// PassedClears says what makes a reason stop holding subject. A reason about
// subject itself clears on subject. A reason passed down from epic via clears
// as it clears on the epic, or when subject leaves the epic: an epic is
// finished by its children, so whatever blocks it blocks them until then.
func PassedClears(by Blocker, message string, subject, via model.ID) string {
	if via == "" {
		return by.Clears(message, subject)
	}
	return fmt.Sprintf("%s; or when %s moves out from under %s (`lit parent set --child %s --parent <epic>`)", by.Clears(message, via), subject, via, subject)
}

// viaEpic is the words after a reason that name the epic it was passed down
// from, and nothing for a reason about the issue itself.
func viaEpic(via model.ID) string {
	if via == "" {
		return ""
	}
	return fmt.Sprintf(" (via epic %s)", via)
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
	model.FormatHeld(f, verb, l.ID.Raw()+viaEpic(l.Via))
}
