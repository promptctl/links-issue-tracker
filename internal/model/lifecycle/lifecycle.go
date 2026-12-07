// Package lifecycle defines the internal lifecycle expression primitives used
// by model.Issue. Callers outside internal/model must use the model package
// hydration, capability, and action APIs instead of importing this package.
//
// Container Progress aggregation is leaf-primitive based: AllOf.Progress folds
// over Progresses(a), which walks through Containers and collects every
// non-Container descendant's Progress. New primitive kinds that need to
// contribute to Progress should be leaf primitives or should implement
// Container so traversal reaches their children. Adding a wrapper primitive
// without Container semantics will make it contribute only its own Progress.
package lifecycle

import (
	"fmt"
	"strings"
	"time"
)

// Progress counts leaves by category: how many of a container's tickets have
// not started, are active, and have finished.
type Progress struct {
	NotStarted int `json:"not_started"`
	Active     int `json:"active"`
	Finished   int `json:"finished"`
	Total      int `json:"total"`
}

// progressOf is one leaf's progress: a one in its category's bucket.
func progressOf(c Category) Progress {
	p := Progress{Total: 1}
	switch c {
	case NotStarted:
		p.NotStarted = 1
	case Active:
		p.Active = 1
	case Finished:
		p.Finished = 1
	}
	return p
}

type ActionName string

const (
	ActionStart  ActionName = "start"
	ActionDone   ActionName = "done"
	ActionClose  ActionName = "close"
	ActionReopen ActionName = "reopen"

	// [LAW:types-are-the-program] Retention actions complete the sealed set so
	// every legal lifecycle event verb is a named constant, not a raw string.
	ActionArchive   ActionName = "archive"
	ActionUnarchive ActionName = "unarchive"
	ActionDelete    ActionName = "delete"
	ActionRestore   ActionName = "restore"

	// ActionMove moves a ticket to another status of its category.
	ActionMove ActionName = "move"
)

// actionVerbs pairs each action's persisted event encoding with the word a
// caller types to invoke it. The two are different names for one action, and
// for one action they disagree: the event log records `reopen`, while the
// command is `lit open`. Action.Name is documented as the persisted event
// verb, so a message interpolating it where the reader expects a command
// quotes the wrong name -- and it reads correctly for seven of the eight
// actions, which is exactly why the eighth goes unnoticed.
// [LAW:one-source-of-truth] Both names for an action are declared here, on one
// line each, so neither can be changed with the other out of view.
//
// Every action is listed, including the seven whose two names agree. A default
// arm would be shorter and would hand any future action its persisted encoding
// silently, quoting the wrong name for the next verb whose names diverge.
// [LAW:no-silent-failure]
var actionVerbs = map[ActionName]string{
	ActionStart:     "start",
	ActionDone:      "done",
	ActionClose:     "close",
	ActionReopen:    "open",
	ActionArchive:   "archive",
	ActionUnarchive: "unarchive",
	ActionDelete:    "delete",
	ActionRestore:   "restore",
	ActionMove:      "move",
}

// Verb is the word a caller types to invoke this action: the name to use in
// any message a reader may copy back as a command. Name is the other name for
// the same action, and the right one for the event log.
//
// An action missing from actionVerbs panics rather than falling back to its
// persisted encoding. A silent fallback is indistinguishable from correct
// output for every action whose two names agree, so it would be found by a
// reader holding an unrunnable command rather than by a test. Actions()
// anchors the coverage test that keeps the panic unreachable.
// [LAW:no-silent-failure]
func (n ActionName) Verb() string {
	verb, ok := actionVerbs[n]
	if !ok {
		// string(n), not n: Verb() is what is missing, so calling it here would
		// recurse forever. The conversion says the persisted encoding is meant.
		panic(fmt.Sprintf("lifecycle: action %q has no invocation verb; add it to actionVerbs", string(n)))
	}
	return verb
}

type Lifecycle interface {
	Category() Category
	Progress() Progress
}

// Container marks lifecycle combinators that own child lifecycle expressions.
// [LAW:one-type-per-behavior] Recursive traversal depends on one container contract instead of ad hoc structural assertions per combinator.
type Container interface {
	Lifecycle
	Children() []Lifecycle
}

// Actionable marks lifecycle expressions a status action can be applied to,
// under the status set in force, which names the status each category's verb
// enters, at the instant at the write lands, which a close stamps. The
// actor/reason of a transition are event provenance owned by the store's write
// boundary, and the instant is the write's own — the machine computes the next
// state and nothing else. [LAW:effects-at-boundaries]
type Actionable interface {
	Lifecycle
	Apply(action StatusAction, set StatusSet, at time.Time) (Lifecycle, error)
}

// Walk visits the lifecycle tree depth-first. Recursion is the substrate;
// the model package's capability and action APIs deliberately do NOT use
// Walk because they are root-only by policy. Only call Walk when you know
// you want full-tree traversal, such as Progresses for progress aggregation.
// [LAW:dataflow-not-control-flow] Tree traversal is one primitive that receives variable lifecycle data instead of scattering recursive special cases across callers.
func Walk(l Lifecycle, visit func(Lifecycle) bool) {
	if l == nil || !visit(l) {
		return
	}
	if container, ok := l.(Container); ok {
		for _, child := range container.Children() {
			Walk(child, visit)
		}
	}
}

// Actions returns the sealed set of transition verbs in canonical order — the
// status four, the retention four, then the move. It exists so that consumers which
// must decide something for *every* action can assert they have covered the set
// rather than hoping: claim derivation classifies each verb as establishing or
// not, and an action added here without a claims decision fails that
// package's coverage test instead of silently defaulting.
//
// [LAW:one-source-of-truth] ParseAction's admissible set derives from this list,
// so the parser and every exhaustiveness check read the same enumeration.
// [LAW:no-shared-mutable-globals] A fresh slice per call, exactly as IssueTypes
// does and for the same reason: an exported slice variable is a sealed set any
// package could widen at runtime.
func Actions() []ActionName {
	return []ActionName{
		ActionStart, ActionDone, ActionClose, ActionReopen,
		ActionArchive, ActionUnarchive, ActionDelete, ActionRestore,
		ActionMove,
	}
}

// ParseAction maps an untrusted action string into the sealed set of all
// transition actions.
// [LAW:single-enforcer] The only string-to-ActionName gate; all trust
// boundaries call this instead of carrying their own string comparisons.
func ParseAction(value string) (ActionName, error) {
	normalized := ActionName(strings.TrimSpace(strings.ToLower(value)))
	for _, action := range Actions() {
		if normalized == action {
			return normalized, nil
		}
	}
	return "", fmt.Errorf("unsupported lifecycle action %q", value)
}

// Progresses collects every non-Container Progress reachable from l by walking
// through Containers. Used by AllOf.Progress to aggregate container progress;
// see the package doc for the leaf-primitive aggregation contract.
func Progresses(l Lifecycle) []Progress {
	out := []Progress{}
	Walk(l, func(current Lifecycle) bool {
		if _, ok := current.(Container); ok {
			return true
		}
		out = append(out, current.Progress())
		return true
	})
	return out
}
