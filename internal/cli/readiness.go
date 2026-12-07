package cli

import (
	"fmt"
	"slices"
	"strings"

	"github.com/promptctl/links-issue-tracker/internal/annotation"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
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
// dependency id (direct or inherited), the pending sibling id, or the
// reserved blocking label (needs-design, external).
type BlockingReason struct {
	Kind   annotation.Kind `json:"kind"`
	Detail string          `json:"detail"`
}

// ticket is Detail read as the id it names, for a reason about other work.
func (r BlockingReason) ticket() model.ID { return model.ID(r.Detail) }

// Phrase renders one blocking reason as the words a reader sees. Every surface
// that names a blocker reads this one vocabulary: the backlog's "blocked:"
// line (minus open dependencies, which it gives their own line), the epic
// plan's blocked marker, and the refusal of a start.
// [LAW:one-source-of-truth] A second surface phrasing kinds for itself is a
// second list to keep current, and the shorter of the two lists is always the
// one nobody notices.
func (r BlockingReason) Phrase() string { return r.words().phrase }

// clears says what makes this reason stop blocking the issue: the work that
// discharges it, and the command that does, worded for the refusal of a start.
func (r BlockingReason) clears(blocked blockedIssue) string { return r.words().clears(blocked) }

// reasonWords is how one blocking reason reads: its phrase, and what clears it
// on the issue it blocks.
type reasonWords struct {
	phrase string
	clears func(blocked blockedIssue) string
}

// words is the one per-kind table of how a blocking reason reads.
// [LAW:one-source-of-truth] A kind's phrase and its clearing act are one entry,
// so a kind cannot gain the one without the other.
// [LAW:no-silent-failure] The default panics rather than rendering a blocking
// kind as empty text: a newly registered kind must fail loudly here instead of
// arriving on screen as a blank reason, or at an agent as a reason it cannot
// act on.
func (r BlockingReason) words() reasonWords {
	if dep, ok := r.dependency(); ok {
		return reasonWords{
			phrase: fmt.Sprintf("blocker %s still open", dep),
			clears: func(blocked blockedIssue) string {
				// Every edge that holds the blocker: the issue's own, unless the
				// reason is inherited, and each epic above whose gate it is. One
				// id is named once, as the direct edge, even where an epic gates
				// on it too, and dropping only that edge would leave the epic's.
				id := blocked.relations.Issue.ID
				edges := blocked.ancestry.gatingEpics(blocked.relations, dep.id)
				if !dep.viaEpic {
					edges = append([]model.ID{id}, edges...)
				}
				drops := make([]string, len(edges))
				for i, edge := range edges {
					drops[i] = fmt.Sprintf("`lit dep rm %s --blocked-by %s`", edge, dep.id)
				}
				return fmt.Sprintf("clears when %s is done or closed, or when %s drops every edge that holds it", dep.id, strings.Join(drops, " and "))
			},
		}
	}
	if label, ok := blockingLabelOf(r.Kind); ok {
		return reasonWords{
			phrase: label,
			clears: func(blocked blockedIssue) string {
				return fmt.Sprintf("clears when `lit label rm %s %s` removes the label, once the work it marks is settled", blocked.relations.Issue.ID, label)
			},
		}
	}
	switch r.Kind {
	case annotation.MissingField:
		return reasonWords{
			phrase: "missing " + r.Detail,
			clears: func(blockedIssue) string { return fmt.Sprintf("clears when the ticket's %s is set", r.Detail) },
		}
	case annotation.EarlierSiblingPending:
		return reasonWords{
			phrase: fmt.Sprintf("earlier sibling %s still open", r.ticket()),
			clears: func(blocked blockedIssue) string {
				id := blocked.relations.Issue.ID
				return fmt.Sprintf("clears when %s is done or closed, or when %s leaves that lane (`lit update %s --lane <key>`) or is ranked ahead of it (`lit rank %s --above %s`)", r.ticket(), id, id, id, r.ticket())
			},
		}
	default:
		panic("BlockingReason.words: blocking kind with no wording: " + r.Kind.String())
	}
}

// blockedIssue is a blocked issue as readiness read it: its own relations, and
// the epics above it with their gates. A reason's clearing act can name another
// ticket — the epic an inherited blocker's edge lives on — and reads it here.
type blockedIssue struct {
	relations storage.IssueRelations
	ancestry  heldAncestry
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
// classified — declared on it directly, or inherited from an epic it sits under
// — and, when it is, how a reader sees it. The two kinds are one fact for
// everything that acts on it (closing the id discharges either), so they share
// every dependency surface; they differ only in where the edge lives, which is
// the one thing the label adds, because the remedy for an inherited edge is on
// the epic, never on this issue.
// [LAW:one-type-per-behavior] [LAW:one-source-of-truth] the one list of which
// kinds are dependencies, read by the ids, the labels, and Phrase alike.
func (r BlockingReason) dependency() (label DependencyLabel, ok bool) {
	switch r.Kind {
	case annotation.OpenDependency:
		return DependencyLabel{id: r.ticket()}, true
	case annotation.InheritedDependency:
		return DependencyLabel{id: r.ticket(), viaEpic: true}, true
	}
	return DependencyLabel{}, false
}

// DependencyLabel is a dependency as a "blocked by:" line names it: its id,
// and whether the edge lives on an epic above. It carries the id typed, so it
// prints held as the id does. [LAW:types-are-the-program]
type DependencyLabel struct {
	id      model.ID
	viaEpic bool
}

// Format prints the id held to its row, marked when the edge is the epic's.
func (l DependencyLabel) Format(f fmt.State, verb rune) {
	rendered := l.id.Raw()
	if l.viaEpic {
		rendered += " (via epic)"
	}
	model.FormatHeld(f, verb, rendered)
}

// DependencyIDs returns the ids of the dependencies among the blocking reasons,
// direct and inherited alike: the ids whose closing unblocks this issue.
func (r IssueReadiness) DependencyIDs() []model.ID {
	var ids []model.ID
	for _, reason := range r.blocking {
		if _, ok := reason.dependency(); ok {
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
// issue waiting on it — an earlier same-lane sibling — so its lane is known
// from the waiter alone, even where the ticket's own row is not to hand.
func (r BlockingReason) inWaitersLane() bool {
	return r.Kind == annotation.EarlierSiblingPending
}

// waitsOnOtherWork reports whether the reason is another ticket still open — a
// dependency or an earlier same-lane sibling — rather than a fact about the
// issue itself, such as a reserved label or a missing field.
func (r BlockingReason) waitsOnOtherWork() bool {
	_, isDependency := r.dependency()
	return isDependency || r.Kind == annotation.EarlierSiblingPending
}

// HeldByItself reports whether a reason about the issue itself blocks it, so
// finishing other work would not make it startable.
func (r IssueReadiness) HeldByItself() bool {
	return slices.ContainsFunc(r.blocking, func(reason BlockingReason) bool {
		return !reason.waitsOnOtherWork()
	})
}

// AwaitsOutside reports whether an external label holds the issue: whatever
// else blocks it, no ticket filed in this repository can make it startable.
func (r IssueReadiness) AwaitsOutside() bool {
	return slices.ContainsFunc(r.blocking, func(reason BlockingReason) bool {
		return reason.Kind == annotation.External
	})
}

// DependencyLabels returns the same dependencies as DependencyIDs, in the same
// order, worded for the "blocked by:" lines a reader sees.
func (r IssueReadiness) DependencyLabels() []DependencyLabel {
	var labels []DependencyLabel
	for _, reason := range r.blocking {
		if label, ok := reason.dependency(); ok {
			labels = append(labels, label)
		}
	}
	return labels
}

// ClassifyReadiness interprets an issue's annotations into a typed readiness
// classification. Pure: one pass over the values, no store access.
// [LAW:dataflow-not-control-flow] Every annotation flows through the same
// classification, keyed on its declared readiness role; RoleNone contributes
// nothing as an explicit case, not a caller-side skip.
// [LAW:no-silent-failure] The default panics: every registry kind has a valid
// role, so the only way here is a zero/corrupt kind — surfaced loudly rather
// than defaulting to ready.
func ClassifyReadiness(anns []annotation.Annotation) IssueReadiness {
	var r IssueReadiness
	for _, a := range anns {
		switch a.Kind.ReadinessRole() {
		case annotation.RoleBlocking:
			r.blocking = append(r.blocking, BlockingReason{Kind: a.Kind, Detail: a.Message})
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
