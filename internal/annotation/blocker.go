package annotation

import (
	"fmt"
	"strings"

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
// readinessRole keeps every arm in this package, beside the kinds that
// declare them.
// [LAW:one-type-per-behavior] Kinds that behave alike share an arm: the two
// dependency kinds differ only in where the edge lives, the two label kinds
// only in the label and who settles it.
type Blocker interface {
	// Phrase is the reason as a reader sees it, from the annotation's message.
	Phrase(message string) string
	// Clears says what makes the reason stop blocking the issue: the work that
	// discharges it, and the command that does.
	Clears(message string, blocked Blocked) string
	disposition
}

// Blocked is the issue a reason holds back, as a clearing act reads it: the
// issue's id, and the epics above it whose gates hold it. The readiness layer
// implements it; this package only asks.
type Blocked interface {
	ID() model.ID
	// GatingEpics returns the epics above the issue, nearest first, whose
	// blocked-by edge on blocker holds it.
	GatingEpics(blocker model.ID) []model.ID
}

// Dependency is an open ticket the issue depends on, by its own blocked-by
// edge or, ViaEpic, by the edge of an epic above it. The message is the
// ticket's id.
type Dependency struct{ ViaEpic bool }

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

func (Dependency) readinessRole() ReadinessRole     { return RoleBlocking }
func (EarlierSibling) readinessRole() ReadinessRole { return RoleBlocking }
func (ReservedLabel) readinessRole() ReadinessRole  { return RoleBlocking }
func (RequiredField) readinessRole() ReadinessRole  { return RoleBlocking }

// Label is the dependency as a "blocked by:" line names it.
func (d Dependency) Label(message string) DependencyLabel {
	return DependencyLabel{ID: model.ID(message), ViaEpic: d.ViaEpic}
}

func (d Dependency) Phrase(message string) string {
	return fmt.Sprintf("blocker %s still open", d.Label(message))
}

// Clears names every edge that holds the blocker: the issue's own, unless the
// edge is inherited, and each epic above whose gate it is. One id is named
// once, as the direct edge, even where an epic gates on it too, and dropping
// only that edge would leave the epic's.
func (d Dependency) Clears(message string, blocked Blocked) string {
	blocker := model.ID(message)
	edges := blocked.GatingEpics(blocker)
	if !d.ViaEpic {
		edges = append([]model.ID{blocked.ID()}, edges...)
	}
	drops := make([]string, len(edges))
	for i, edge := range edges {
		drops[i] = fmt.Sprintf("`lit dep rm %s --blocked-by %s`", edge, blocker)
	}
	return fmt.Sprintf("clears when %s is done or closed, or when %s drops every edge that holds it", blocker, strings.Join(drops, " and "))
}

func (EarlierSibling) Phrase(message string) string {
	return fmt.Sprintf("earlier sibling %s still open", model.ID(message))
}

func (EarlierSibling) Clears(message string, blocked Blocked) string {
	sibling, id := model.ID(message), blocked.ID()
	return fmt.Sprintf("clears when %s is done or closed, or when %s leaves that lane (`lit update %s --lane <key>`) or is ranked ahead of it (`lit rank %s --above %s`)", sibling, id, id, id, sibling)
}

func (l ReservedLabel) Phrase(string) string { return l.Label }

func (l ReservedLabel) Clears(_ string, blocked Blocked) string {
	return fmt.Sprintf("clears when `lit label rm %s %s` removes the label, once the work it marks is settled", blocked.ID(), l.Label)
}

func (RequiredField) Phrase(message string) string { return "missing " + message }

func (RequiredField) Clears(message string, _ Blocked) string {
	return fmt.Sprintf("clears when the ticket's %s is set", message)
}

// DependencyLabel is a dependency as a "blocked by:" line names it: its id,
// and whether the edge lives on an epic above. It carries the id typed, so it
// prints held as the id does. [LAW:types-are-the-program]
type DependencyLabel struct {
	ID      model.ID
	ViaEpic bool
}

// Format prints the id held to its row, marked when the edge is the epic's.
func (l DependencyLabel) Format(f fmt.State, verb rune) {
	rendered := l.ID.Raw()
	if l.ViaEpic {
		rendered += " (via epic)"
	}
	model.FormatHeld(f, verb, rendered)
}
