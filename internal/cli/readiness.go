package cli

import (
	"slices"

	"github.com/promptctl/links-issue-tracker/internal/annotation"
	"github.com/promptctl/links-issue-tracker/internal/model"
)

// This file is the annotation→policy boundary. Each annotation kind declares
// its readiness ROLE where the kind is defined (annotation.ReadinessRole);
// ClassifyReadiness is the ONLY place those roles are INTERPRETED into a pull
// decision — every ready/blocked/orphaned/inversion consumer reads the typed
// result instead of re-walking annotation.Kind.
// [LAW:single-enforcer] Single annotation→readiness interpreter.
//
// RoleNone kinds (e.g. FocusPath, the view-scope fact) contribute nothing here.
// That is an explicit, classified case — not an unhandled default — so folding
// view scope back into readiness would require a deliberate role change, not a
// silent omission.

// BlockingReason is one classified fact that prevents pulling an issue now.
// Detail carries the annotation message: the missing field name, the open
// dependency id, the pending sibling id, or the reserved blocking label
// (needs-design, external). Via is the epic above that holds the reason for
// itself and passes it down, and empty for a reason about the issue itself.
//
// by is how the kind holds the issue back: the Blocker ClassifyReadiness
// found on the kind when it classified the annotation as blocking. The reason
// keeps that proof, so nothing reading it asks the kind again.
// [LAW:parse-dont-validate]
type BlockingReason struct {
	Kind   annotation.Kind `json:"kind"`
	Detail string          `json:"detail"`
	Via    model.ID        `json:"via,omitempty"`
	by     annotation.Blocker
}

// ticket is Detail read as the id it names, for a reason about other work.
func (r BlockingReason) ticket() model.ID { return model.ID(r.Detail) }

// Phrase renders one blocking reason as the words a reader sees. Every surface
// that names a blocker reads this one vocabulary: the backlog's "blocked:"
// line (minus open dependencies, which it gives their own line), the epic
// plan's blocked marker, the blocked column, and the refusal of a start.
// [LAW:one-source-of-truth] A second surface phrasing kinds for itself is a
// second list to keep current, and the shorter of the two lists is always the
// one nobody notices.
func (r BlockingReason) Phrase() string { return annotation.PassedPhrase(r.by, r.Detail, r.Via) }

// clearing is the reason as a line that says what makes it stop blocking
// subject — "<phrase>: <the work that discharges it, and the command that
// does>" — the line a start's refusal and the epic plan both print, so the
// two surfaces an agent reads to learn what clears a block read alike.
// [LAW:one-source-of-truth]
func (r BlockingReason) clearing(subject model.ID) string {
	return r.Phrase() + ": " + annotation.PassedClears(r.by, r.Detail, subject, r.Via)
}

// blockedBy is every reason readiness holds an issue back for, head plus tail:
// IssueReadiness.Blocked builds it, from a non-empty list, and hands it out
// only on its true arm, so a verdict of blocked always carries a reason. Its
// claim is "not startable, and here is why". [LAW:types-are-the-program]
type blockedBy struct {
	first BlockingReason
	more  []BlockingReason
}

// all is every reason, in annotation order.
func (b blockedBy) all() []BlockingReason {
	return append([]BlockingReason{b.first}, b.more...)
}

// IssueReadiness is the sealed readiness classification of one issue's
// annotations. The three fields mirror the three interpretation families:
// membership (blocking), staleness (orphaned), and rank hygiene (inversions).
// Only ClassifyReadiness produces values; consumers read the methods.
// [LAW:types-are-the-program] Ready-ness is len(blocking)==0 by construction —
// emptiness of the raw annotation slice is never a proxy for ready.
type IssueReadiness struct {
	blocking       []BlockingReason
	orphaned       bool
	rankInversions []string
}

// IsReady reports whether nothing blocks pulling the issue. Status gating
// (e.g. "don't start an active leaf") stays at the consumer — readiness
// speaks only for the annotation facts.
func (r IssueReadiness) IsReady() bool { return len(r.blocking) == 0 }

// BlockingReasons returns the classified blocking facts, in annotation order:
// a copy, so no caller can edit the verdict, and empty rather than nil when
// nothing blocks.
func (r IssueReadiness) BlockingReasons() []BlockingReason {
	return append([]BlockingReason{}, r.blocking...)
}

// Blocked returns every reason the issue is held back for, and false when
// nothing holds it back.
func (r IssueReadiness) Blocked() (blockedBy, bool) {
	if len(r.blocking) == 0 {
		return blockedBy{}, false
	}
	return blockedBy{first: r.blocking[0], more: r.blocking[1:]}, true
}

// IsOrphaned reports whether the issue carries the orphaned staleness fact.
func (r IssueReadiness) IsOrphaned() bool { return r.orphaned }

// RankInversions returns the ids of dependencies ranked below this issue.
func (r IssueReadiness) RankInversions() []string { return r.rankInversions }

// dependency answers whether this reason is an unfinished issue gating the one
// classified — declared on it directly, or on an epic it sits under — and,
// when it is, how a reader sees it. The two are one fact for everything that
// acts on it (closing the id discharges either), so they share every
// dependency surface; they differ only in where the edge lives, which is the
// one thing the label adds, because the remedy for an epic's edge is on the
// epic, never on this issue.
// [LAW:one-type-per-behavior] [LAW:one-source-of-truth] the reason's arm being
// a Dependency is the one answer to which reasons are dependencies, read by
// the ids, the labels, and Phrase alike.
func (r BlockingReason) dependency() (label annotation.DependencyLabel, ok bool) {
	dependency, ok := r.by.(annotation.Dependency)
	if !ok {
		return annotation.DependencyLabel{}, false
	}
	return dependency.Label(r.Detail, r.Via), true
}

// DependencyIDs returns the ids of the dependencies among the blocking reasons,
// direct and passed down alike, each once: the ids whose closing unblocks this
// issue. One id can hold it by several edges — its own and an epic's.
func (r IssueReadiness) DependencyIDs() []model.ID {
	var ids []model.ID
	for _, reason := range r.blocking {
		if _, ok := reason.dependency(); ok && !slices.Contains(ids, reason.ticket()) {
			ids = append(ids, reason.ticket())
		}
	}
	return ids
}

// Prerequisites returns the blocking reasons that are open tickets — the
// dependencies DependencyIDs names, and an earlier same-lane sibling — each
// with its ticket's id as Detail, so finishing them is everything that stands
// between this issue and ready but the reasons about the issue itself.
// [LAW:one-source-of-truth] waitsOnOtherWork is the one list of which reasons
// those are.
func (r IssueReadiness) Prerequisites() []BlockingReason {
	var prerequisites []BlockingReason
	for _, reason := range r.blocking {
		if reason.waitsOnOtherWork() {
			prerequisites = append(prerequisites, reason)
		}
	}
	return prerequisites
}

// inWaitersLane reports whether the reason's ticket sits in the lane of the
// issue waiting on it — its own earlier same-lane sibling — so its lane is
// known from the waiter alone, even where the ticket's own row is not to hand.
// An epic's earlier sibling passed down sits in the epic's lane, not the
// waiter's.
func (r BlockingReason) inWaitersLane() bool {
	_, ok := r.by.(annotation.EarlierSibling)
	return ok && r.Via == ""
}

// waitsOnOtherWork reports whether the reason is another ticket still open — a
// dependency or an earlier same-lane sibling — rather than a fact about the
// issue itself, such as a reserved label or a missing field.
func (r BlockingReason) waitsOnOtherWork() bool {
	_, isDependency := r.dependency()
	_, isSibling := r.by.(annotation.EarlierSibling)
	return isDependency || isSibling
}

// HeldByItself reports whether a reason about the issue itself blocks it, so
// finishing other work would not make it startable.
func (r IssueReadiness) HeldByItself() bool {
	return slices.ContainsFunc(r.blocking, func(reason BlockingReason) bool {
		return !reason.waitsOnOtherWork()
	})
}

// AwaitsOutside reports whether a reason only an outside event settles holds
// the issue (the external label): whatever else blocks it, no ticket filed in
// this repository can make it startable.
func (r IssueReadiness) AwaitsOutside() bool {
	return slices.ContainsFunc(r.blocking, func(reason BlockingReason) bool {
		label, ok := reason.by.(annotation.ReservedLabel)
		return ok && label.SettledOutside
	})
}

// DependencyLabels returns the same dependencies as DependencyIDs, in the same
// order, worded for the "blocked by:" lines a reader sees.
func (r IssueReadiness) DependencyLabels() []annotation.DependencyLabel {
	return dependencyLabels(r.blocking)
}

// dependencyLabels is the dependencies among reasons, in order, worded for a
// "blocked by:" line: what DependencyLabels reads off a whole verdict, and the
// backlog reads off the part of one a row or an epic's header still has to say.
// [LAW:one-source-of-truth]
func dependencyLabels(reasons []BlockingReason) []annotation.DependencyLabel {
	var labels []annotation.DependencyLabel
	for _, reason := range reasons {
		if label, ok := reason.dependency(); ok {
			labels = append(labels, label)
		}
	}
	return labels
}

// ClassifyReadiness interprets an issue's annotations into a typed readiness
// classification. Pure: one pass over the values, no store access.
// [LAW:dataflow-not-control-flow] Every annotation flows through the same
// classification. A kind with a Blocker blocks — that is what RoleBlocking
// means — and the reason keeps the Blocker it was classified by; every other
// kind is keyed on its signal's role, and RoleNone contributes nothing as an
// explicit case, not a caller-side skip.
// [LAW:no-silent-failure] The default panics: a zero or corrupt kind, or a
// role added to the registry without a case here, is surfaced loudly rather
// than defaulting to ready.
func ClassifyReadiness(anns []annotation.Annotation) IssueReadiness {
	var r IssueReadiness
	for _, a := range anns {
		if by, blocks := a.Kind.Blocker(); blocks {
			r.blocking = append(r.blocking, BlockingReason{Kind: a.Kind, Detail: a.Message, Via: a.Via, by: by})
			continue
		}
		switch a.Kind.ReadinessRole() {
		case annotation.RoleOrphaned:
			r.orphaned = true
		case annotation.RoleRankInversion:
			r.rankInversions = append(r.rankInversions, a.Message)
		case annotation.RoleNone:
			// ordering/advisory fact; deliberately invisible to readiness
		default:
			panic("ClassifyReadiness: annotation carries an unclassified kind: " + a.Kind.String())
		}
	}
	return r
}
