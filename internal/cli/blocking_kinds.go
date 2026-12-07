package cli

import (
	"fmt"
	"slices"
	"strings"

	"github.com/promptctl/links-issue-tracker/internal/annotation"
	"github.com/promptctl/links-issue-tracker/internal/model"
)

// blockingKind is the one declaration of a blocking readiness kind: the kind,
// and what holds an issue it blocks. Every phrase, clearing act and routing
// answer about a reason is read off its kind's holder, so a kind behaves the
// same on every surface that reports or enforces a block.
// [LAW:one-source-of-truth] One entry per kind, not one lookup per property.
type blockingKind struct {
	kind  annotation.Kind
	holds holder
}

// holder is what holds an issue back, and everything lit says and decides
// about that: how the reason reads, what clears it, and how routing treats
// it. Each arm is one behavior, and answers every method, so an arm missing an
// answer does not compile.
// [LAW:types-are-the-program] Whether a reason is a dependency, waits behind
// a lane-mate, carries a reserved label, or awaits an outside event are not
// independent facts — a dependency is never a label and never outside — so
// they are answered per arm, not declared as flags that could contradict.
// [LAW:one-type-per-behavior] Kinds that behave alike share an arm: the two
// dependency kinds differ only in where the edge lives, the two label kinds
// only in the label and who settles it.
type holder interface {
	phrase(r BlockingReason) string
	clears(r BlockingReason, blocked blockedIssue) string
	// dependency reports the reason as a dependency — another open ticket
	// gating the issue by a blocked-by edge — and false when it is not one.
	dependency(r BlockingReason) (DependencyLabel, bool)
	// inWaitersLane reports whether the reason is an earlier ticket in the
	// issue's own lane.
	inWaitersLane() bool
	// reservedLabel reports the reserved label that raises the kind, and false
	// when no label does.
	reservedLabel() (string, bool)
	// settledOutside reports whether only an event outside this repository
	// settles the reason.
	settledOutside() bool
}

// blockingKinds declares every blocking readiness kind. It is a slice, not a
// map: the label annotator raises reserved labels in this order, and every
// surface prints reasons in annotation order. Its literals are unkeyed, so a
// declaration that leaves out its holder does not compile.
var blockingKinds = []blockingKind{
	{annotation.MissingField, missingField{}},
	{annotation.OpenDependency, dependsOn{viaEpic: false}},
	{annotation.InheritedDependency, dependsOn{viaEpic: true}},
	{annotation.NeedsDesign, raisedByLabel{NeedsDesignLabel, settledHere}},
	{annotation.External, raisedByLabel{ExternalLabel, settledOutside}},
	{annotation.EarlierSiblingPending, earlierInLane{}},
}

// declarationOf returns kind's declaration.
// [LAW:no-silent-failure] A blocking kind with no declaration panics rather
// than routing as nothing; TestEveryBlockingKindIsDeclared fails first.
func declarationOf(kind annotation.Kind) blockingKind {
	i := slices.IndexFunc(blockingKinds, func(declared blockingKind) bool { return declared.kind == kind })
	if i < 0 {
		panic("blocking kind with no declaration: " + kind.String())
	}
	return blockingKinds[i]
}

// dependsOn is an open ticket the issue depends on: by its own blocked-by
// edge, or by the edge of an epic above it. The reason's Detail is the
// ticket's id.
type dependsOn struct{ viaEpic bool }

func (d dependsOn) phrase(r BlockingReason) string {
	label, _ := d.dependency(r)
	return fmt.Sprintf("blocker %s still open", label)
}

// clears names every edge that holds the blocker: the issue's own, unless the
// reason is inherited, and each epic above whose gate it is. One id is named
// once, as the direct edge, even where an epic gates on it too, and dropping
// only that edge would leave the epic's.
func (d dependsOn) clears(r BlockingReason, blocked blockedIssue) string {
	edges := blocked.ancestry.gatingEpics(blocked.relations, r.ticket())
	if !d.viaEpic {
		edges = append([]model.ID{blocked.relations.Issue.ID}, edges...)
	}
	drops := make([]string, len(edges))
	for i, edge := range edges {
		drops[i] = fmt.Sprintf("`lit dep rm %s --blocked-by %s`", edge, r.ticket())
	}
	return fmt.Sprintf("clears when %s is done or closed, or when %s drops every edge that holds it", r.ticket(), strings.Join(drops, " and "))
}

func (d dependsOn) dependency(r BlockingReason) (DependencyLabel, bool) {
	return DependencyLabel{id: r.ticket(), viaEpic: d.viaEpic}, true
}
func (dependsOn) inWaitersLane() bool           { return false }
func (dependsOn) reservedLabel() (string, bool) { return "", false }
func (dependsOn) settledOutside() bool          { return false }

// earlierInLane is an earlier ticket in the issue's own lane, under the same
// epic, still open. The reason's Detail is the ticket's id.
type earlierInLane struct{}

func (earlierInLane) phrase(r BlockingReason) string {
	return fmt.Sprintf("earlier sibling %s still open", r.ticket())
}

func (earlierInLane) clears(r BlockingReason, blocked blockedIssue) string {
	id := blocked.relations.Issue.ID
	return fmt.Sprintf("clears when %s is done or closed, or when %s leaves that lane (`lit update %s --lane <key>`) or is ranked ahead of it (`lit rank %s --above %s`)", r.ticket(), id, id, id, r.ticket())
}

func (earlierInLane) dependency(BlockingReason) (DependencyLabel, bool) {
	return DependencyLabel{}, false
}
func (earlierInLane) inWaitersLane() bool           { return true }
func (earlierInLane) reservedLabel() (string, bool) { return "", false }
func (earlierInLane) settledOutside() bool          { return false }

// settlement is where the work that settles a reserved label's reason
// happens.
type settlement int

const (
	settlementInvalid settlement = iota // zero value: never a declared settlement
	settledHere                         // work in this repository
	settledOutside                      // an event outside this repository
)

// raisedByLabel is a reserved label on the issue. It is phrased from the
// label, not from the annotation's message, so a reason that crossed a
// boundary without its message still names its label.
type raisedByLabel struct {
	label   string
	settles settlement
}

func (l raisedByLabel) phrase(BlockingReason) string { return l.label }

func (l raisedByLabel) clears(_ BlockingReason, blocked blockedIssue) string {
	return fmt.Sprintf("clears when `lit label rm %s %s` removes the label, once the work it marks is settled", blocked.relations.Issue.ID, l.label)
}

func (raisedByLabel) dependency(BlockingReason) (DependencyLabel, bool) {
	return DependencyLabel{}, false
}
func (raisedByLabel) inWaitersLane() bool             { return false }
func (l raisedByLabel) reservedLabel() (string, bool) { return l.label, true }
func (l raisedByLabel) settledOutside() bool          { return l.settles == settledOutside }

// missingField is a required field of the issue left empty. The reason's
// Detail is the field's name.
type missingField struct{}

func (missingField) phrase(r BlockingReason) string { return "missing " + r.Detail }

func (missingField) clears(r BlockingReason, _ blockedIssue) string {
	return fmt.Sprintf("clears when the ticket's %s is set", r.Detail)
}

func (missingField) dependency(BlockingReason) (DependencyLabel, bool) {
	return DependencyLabel{}, false
}
func (missingField) inWaitersLane() bool           { return false }
func (missingField) reservedLabel() (string, bool) { return "", false }
func (missingField) settledOutside() bool          { return false }
