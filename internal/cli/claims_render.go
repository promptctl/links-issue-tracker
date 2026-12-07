package cli

import (
	"fmt"
	"strings"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/claims"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/workspace"
)

// formatClaimLine renders "who has this and how is it going" for one lane,
// per design-docs/work-claims.md's "Finding a claimant". It answers false
// for Unclaimed — the zero state carries no holder to describe, so listings
// render no line at all rather than an empty or placeholder one. A lane whose
// claim has expired IS Unclaimed, so it renders nothing either: there is no
// "(stale)" badge, because there is no claim left to badge.
//
// Two tiers, exactly as the design spells them: the dossier (holder,
// freshness, lane progress) is built entirely from cc.evidence and
// cc.standings — the shared, synced data — so it renders identically on any
// clone. The address (path, branch) renders only when cc.addresses resolves
// the holder to a live worktree THIS machine enumerated; a remote claimant
// gets the dossier and nothing more. [privacy invariant]
func formatClaimLine(cc claimContext, lane model.LaneID, now time.Time) (string, bool) {
	held, ok := cc.standings.Of(lane).(claims.Held)
	if !ok {
		return "", false
	}
	return claimLineOf(held, cc.self, cc.evidence.Lane(lane), cc.addresses, now), true
}

// claimLineOf is formatClaimLine for a lane already known to be held, on the
// values it reads, for a reader holding one lane and no claimContext. It takes
// the hold because a listing asks once a row, so an unclaimed lane has to cost
// nothing and counting a lane's progress has to wait for one. self is the
// reading checkout, because whose claim it is depends on who is asking.
func claimLineOf(held claims.Held, self model.Attribution, lane claims.Lane, addresses map[model.Attribution]workspace.Checkout, now time.Time) string {
	parts := []string{claimPrefix(held, self, addresses), claimEvidence(held, now)}
	if progress := formatLaneProgress(lane.Progress()); progress != "" {
		parts = append(parts, progress)
	}
	return strings.Join(parts, " · ")
}

// claimEvidence is the work that verifies a held claim: the holder's last act
// of work in the lane — the event's verb as `lit history` records it, to which
// ticket, how long ago. The verb prints as recorded rather than through
// ActionName.Verb, which panics on a name outside the lifecycle set, so the
// line renders whatever Activity it is handed. A claim
// that work does not verify is not held, so there is no unverified wording to
// render. Every surface that shows a claim prints it through here, so a
// holder's evidence reads one way wherever it appears. [LAW:single-enforcer]
func claimEvidence(held claims.Held, now time.Time) string {
	last := held.LastActivity
	return fmt.Sprintf("verified: %s %s %s ago", string(last.Action), last.IssueID, humanizeCoarseDuration(now.Sub(last.At)))
}

// claimPrefix is the badge half of the claim line: whose checkout holds the
// lane, as seen from the one reading it. An agent acts on this word — its own
// lane it works, anyone else's it leaves — so the three holders a reader can
// meet read three different ways: this checkout, another checkout this machine
// enumerated (with the path and branch to walk over to), and a holder that
// is neither. "Is this mine" is relationOf's to answer, the same judge the hold
// gate asks, so the line and the gate cannot disagree about whose lane it is,
// and the public checkout — a bucket every unattributed write shares — never
// reads as this checkout. [LAW:single-enforcer]
//
// A holder nobody can address is named, not located: an identified one by its
// stream, and the public checkout as itself, since being unaddressable is a
// fact worth printing rather than a gap.
func claimPrefix(held claims.Held, self model.Attribution, addresses map[model.Attribution]workspace.Checkout) string {
	return holderBadges[holderOf(held, self, addresses)](nameCheckout(held.By), checkoutAddress(held.By, addresses))
}

// claimHolder is who holds a lane, as the reader of the claim line meets it.
// The set is closed, so `lit backlog --help` can be held to every holder a
// claim line names. [LAW:types-are-the-program]
type claimHolder int

const (
	heldByThisCheckout claimHolder = iota
	heldOnThisMachine
	heldElsewhere
	heldByPublicCheckout
	claimHolderCount
)

// holderOf judges who holds the lane, as seen from self. The public checkout
// is judged first and by its definition, the absent attribution, so the
// checks after it only ever see an identified holder.
func holderOf(held claims.Held, self model.Attribution, addresses map[model.Attribution]workspace.Checkout) claimHolder {
	if !held.By.Present() {
		return heldByPublicCheckout
	}
	if relationOf(held, self) == laneOurs {
		return heldByThisCheckout
	}
	if _, ok := addresses[held.By]; ok {
		return heldOnThisMachine
	}
	return heldElsewhere
}

// holderBadges is each holder's badge, from the holder's name and where this
// machine has it checked out. Sized by the holder set, so a holder without a
// badge is a nil entry the help test calls, not a silent gap.
// [LAW:one-source-of-truth]
var holderBadges = [claimHolderCount]func(name, address string) string{
	heldByThisCheckout: func(string, string) string { return "claimed by this checkout" },
	heldOnThisMachine: func(_, address string) string {
		return "claimed by another checkout on this machine: " + address
	},
	heldElsewhere: func(name, _ string) string { return "claimed elsewhere: " + name },
	// holderOf judges the public checkout exactly when the attribution is
	// absent, so it is named as that, not by the name it is handed.
	heldByPublicCheckout: func(string, string) string {
		return "claimed: " + nameCheckout(model.Attribution{}) + " (unaddressed)"
	},
}

// checkoutAddress names a holder as a reader can find it: its path and branch
// when this machine enumerated it, the opaque name otherwise. The claim line,
// the hold gate's refusal, `next`'s in-progress notice and the transfer notice
// all name a holder through here, so one checkout reads one way wherever it
// appears. [LAW:single-enforcer]
func checkoutAddress(by model.Attribution, addresses map[model.Attribution]workspace.Checkout) string {
	if checkout, ok := addresses[by]; ok {
		return fmt.Sprintf("%s (%s)", checkout.Path, branchOf(checkout))
	}
	return nameCheckout(by)
}

// branchOf names a live local checkout's branch, the one spelling the claim
// line and the hold gate share for a detached one. [LAW:one-source-of-truth]
func branchOf(checkout workspace.Checkout) model.Text {
	if checkout.Branch == "" {
		return "detached HEAD"
	}
	return checkout.Branch
}

// formatLaneProgress renders the "how is it going" fraction. A lane with no
// members the evidence saw (the zero LaneProgress) renders nothing — that
// shape cannot happen for a lane with a Held standing, since a holder implies
// at least one member, but the empty string keeps the function total rather
// than assuming its only caller's invariant.
func formatLaneProgress(progress claims.LaneProgress) string {
	if progress.Total == 0 {
		return ""
	}
	if progress.Active != nil {
		return fmt.Sprintf("%s in progress, %s", progress.Active.ID, formatProgress(progress.Progress))
	}
	return formatProgress(progress.Progress)
}

// formatProgress renders the fraction itself, the one spelling the claim line
// and the exhaustion diagnostic share. [LAW:one-source-of-truth]
func formatProgress(progress claims.Progress) string {
	return fmt.Sprintf("%d/%d done", progress.Done, progress.Total)
}

// nameCheckout names a holder for a human, and is the one place either kind of
// holder gets a name — claim lines, the hold gate's refusal, and transfer
// notices all read through here rather than each deciding what an unidentified
// holder looks like. [LAW:single-enforcer]
//
// An identified checkout is named by its stream token, trimmed to a readable
// label. Truncation is a display nicety, not a privacy measure — the full token
// is already opaque and carries nothing identifying — so a shorter label is
// never wrong to show, only occasionally ambiguous against another token
// sharing the same prefix.
//
// The public checkout (model.Attribution.Present) is named rather than
// rendered from its token, because it has none: reading its empty stream
// through the label path would produce "stream " with nothing after it, an
// answer-shaped void that says a checkout was named while naming none. Being
// unaddressable is a fact worth printing, not a gap to paper over — "the public
// checkout" tells a reader both that somebody worked here and that there is
// nobody to go ask. [LAW:parse-dont-validate]
func nameCheckout(a model.Attribution) string {
	if !a.Present() {
		return "the public checkout"
	}
	const labelLen = 8
	stream := a.Stream()
	if len(stream) > labelLen {
		stream = stream[:labelLen]
	}
	return fmt.Sprintf("stream %s", stream)
}
