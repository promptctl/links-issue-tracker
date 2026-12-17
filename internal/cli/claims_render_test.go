package cli

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/claims"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/workspace"
)

var (
	renderNow       = time.Date(2026, 8, 26, 12, 0, 0, 0, time.UTC)
	elsewhereHolder = model.NewAttribution("aaaaaaaabbbb", "ws-local")
	hereHolder      = model.NewAttribution("ccccccccdddd", "ws-local")
)

// laneWithProgress builds an epic-major lane of `total` members, the first
// `done` closed, and — if activeID is non-empty — the member right after
// them active (in plan) under that id; every remaining member is plain open.
func laneWithProgress(t *testing.T, done, total int, activeID model.ID) (claims.Evidence, model.LaneID) {
	t.Helper()
	epic := model.Issue{ID: "E", IssueType: model.TypeEpic}
	children := make([]model.Issue, 0, total)
	for i := 0; i < total; i++ {
		id := model.ID("leaf" + string(rune('0'+i)))
		var state model.StatusName = "open"
		switch {
		case i < done:
			state = "closed"
		case activeID != "" && i == done:
			id, state = activeID, "plan"
		}
		issue, err := model.HydrateStatus(model.Issue{ID: id, Lane: "lane", IssueType: model.TypeTask}, model.StatusView{Value: state}, model.DefaultStatuses())
		if err != nil {
			t.Fatalf("hydrate %s: %v", id, err)
		}
		children = append(children, issue)
	}
	states, err := model.StatesOf(children...)
	if err != nil {
		t.Fatalf("child states: %v", err)
	}
	epicHydrated, err := model.HydrateAllOf(epic, states)
	if err != nil {
		t.Fatalf("hydrate epic: %v", err)
	}
	issues := append([]model.Issue{epicHydrated}, children...)
	parents := map[model.ID]model.ID{}
	for _, c := range children {
		parents[c.ID] = epicHydrated.ID
	}
	evidence, err := claims.NewEvidence(issues, parents, nil)
	if err != nil {
		t.Fatalf("NewEvidence: %v", err)
	}
	lane := model.LaneOf(children[0], &epicHydrated)
	return evidence, lane
}

// TestFormatClaimLineUnclaimedLaneRendersNothing is the zero state: a lane
// nobody holds carries no claim line.
func TestFormatClaimLineUnclaimedLaneRendersNothing(t *testing.T) {
	t.Parallel()
	evidence, lane := laneWithProgress(t, 0, 1, "")
	cc := claimContext{standings: claims.Standings{}, evidence: evidence}
	if _, ok := formatClaimLine(cc, lane, renderNow); ok {
		t.Fatalf("formatClaimLine on an Unclaimed lane rendered a line; want none")
	}
}

// TestFormatClaimLineDossierNeedsNoLocalAddress is the ticket's acceptance
// criterion, half one: the same claimed lane renders the full dossier
// (holder badge, freshness, lane progress) from cc.standings and cc.evidence
// alone — no cc.addresses entry required, which is what a second clone that
// only ever synced the shared database would have.
func TestFormatClaimLineDossierNeedsNoLocalAddress(t *testing.T) {
	t.Parallel()
	evidence, lane := laneWithProgress(t, 1, 2, "active-ticket")
	standings := claims.Standings{lane: claims.Held{Tenure: claims.Tenure{
		By: elsewhereHolder, Since: renderNow.Add(-3 * time.Hour),
		LastActivity: claims.Activity{IssueID: "active-ticket", Action: model.ActionStart, At: renderNow.Add(-2 * time.Hour)},
	}}}
	cc := claimContext{standings: standings, evidence: evidence} // no addresses

	line, ok := formatClaimLine(cc, lane, renderNow)
	if !ok {
		t.Fatalf("formatClaimLine on a Held lane returned ok=false")
	}
	if !strings.Contains(line, "elsewhere") {
		t.Fatalf("line = %q, want it to say the holder is elsewhere (no local address known)", line)
	}
	if strings.Contains(line, "/") && !strings.Contains(line, "1/2 done") {
		t.Fatalf("line = %q, want lane progress 1/2 done", line)
	}
	if !strings.Contains(line, "active-ticket in progress") {
		t.Fatalf("line = %q, want the active member named", line)
	}
	if !strings.Contains(line, "verified: start active-ticket 2 hours ago") {
		t.Fatalf("line = %q, want the evidence that verifies the claim", line)
	}
}

// TestFormatClaimLineNamesOnlyTheCheckout: the holder is the checkout, so the
// line names the checkout's address and nobody acting in it. The reader is
// another checkout, so the line says whose it is before where it is.
func TestFormatClaimLineNamesOnlyTheCheckout(t *testing.T) {
	t.Parallel()
	evidence, lane := laneWithProgress(t, 0, 1, "")
	cc := claimContext{
		standings: claims.Standings{lane: claims.Held{Tenure: claims.Tenure{By: hereHolder, LastActivity: claims.Activity{Action: model.ActionStart, At: renderNow}}}},
		evidence:  evidence,
		addresses: map[model.Attribution]workspace.Checkout{hereHolder: {Path: "../wt", Branch: "topic"}},
	}
	line, ok := formatClaimLine(cc, lane, renderNow)
	if !ok {
		t.Fatalf("formatClaimLine on a Held lane returned ok=false")
	}
	if want := "claimed by another checkout on this machine: ../wt (topic) · "; !strings.HasPrefix(line, want) {
		t.Fatalf("claim line = %q, want it to open with %q", line, want)
	}
}

// TestFormatClaimLineAddressOnlyOnClaimantsOwnMachine is the acceptance
// criterion's other half: the same claimed lane's path/branch render only
// when cc.addresses resolves the holder to a live local worktree — never
// invented, and never shown for a holder this machine cannot prove is here.
func TestFormatClaimLineAddressOnlyOnClaimantsOwnMachine(t *testing.T) {
	t.Parallel()
	evidence, lane := laneWithProgress(t, 0, 1, "")
	standings := claims.Standings{lane: claims.Held{Tenure: claims.Tenure{
		By: hereHolder, Since: renderNow.Add(-time.Hour), LastActivity: claims.Activity{Action: model.ActionStart, At: renderNow.Add(-time.Hour)},
	}}}
	cc := claimContext{
		standings: standings,
		evidence:  evidence,
		addresses: map[model.Attribution]workspace.Checkout{
			hereHolder: {Path: "../links-wt-pgct", Branch: "topic-branch"},
		},
	}

	line, ok := formatClaimLine(cc, lane, renderNow)
	if !ok {
		t.Fatalf("formatClaimLine on a Held lane returned ok=false")
	}
	if !strings.Contains(line, "claimed by another checkout on this machine: ../links-wt-pgct (topic-branch)") {
		t.Fatalf("line = %q, want the resolved local address", line)
	}

	// The same holder, on a machine that never enumerated (or that isn't
	// this holder's machine at all) gets the dossier and nothing more.
	remote := claimContext{standings: standings, evidence: evidence}
	remoteLine, ok := formatClaimLine(remote, lane, renderNow)
	if !ok {
		t.Fatalf("formatClaimLine on a Held lane (no addresses) returned ok=false")
	}
	if strings.Contains(remoteLine, "../links-wt-pgct") {
		t.Fatalf("remoteLine = %q, must not carry a path this machine never resolved", remoteLine)
	}
	if !strings.Contains(remoteLine, "elsewhere") {
		t.Fatalf("remoteLine = %q, want the opaque elsewhere badge", remoteLine)
	}
}

// TestFormatClaimLineExpiredClaimRendersNothingEvenWithAnAddress: the holder's
// worktree is still on this machine and resolvable, but the claim on the lane
// has expired, so the lane is Unclaimed and nothing is printed — not the
// address, not the age, not a badge. An expired claim is not a claim to print.
// The address map is populated on purpose: a renderer that consulted it before
// the standing would still find something to say.
func TestFormatClaimLineExpiredClaimRendersNothingEvenWithAnAddress(t *testing.T) {
	t.Parallel()
	evidence, lane := laneWithProgress(t, 0, 1, "")
	cc := claimContext{
		standings: claims.Standings{lane: claims.Unclaimed{}},
		evidence:  evidence,
		addresses: map[model.Attribution]workspace.Checkout{
			hereHolder: {Path: "../links-wt-pgct", Branch: ""},
		},
	}
	if line, ok := formatClaimLine(cc, lane, renderNow); ok || line != "" {
		t.Fatalf("formatClaimLine on an unclaimed lane with a resolvable address = (%q, %v), want nothing: there is no claim to describe", line, ok)
	}
}

// TestCheckoutAddressNamesAHolder pins how every holder is named — claim
// line, refusal, transfer notice: its checkout's address when this machine has
// one, the opaque name otherwise.
func TestCheckoutAddressNamesAHolder(t *testing.T) {
	t.Parallel()
	addresses := map[model.Attribution]workspace.Checkout{elsewhereHolder: {Path: "../wt", Branch: "topic"}}
	for _, row := range []struct {
		name   string
		holder model.Attribution
		want   string
	}{
		{"no token", model.Attribution{}, "the public checkout"},
		{"an addressable checkout", elsewhereHolder, "../wt (topic)"},
		{"a checkout this machine cannot address", model.NewAttribution("bbbbbbbbbbbb", "ws"), "stream bbbbbbbb"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := checkoutAddress(row.holder, addresses); got != row.want {
				t.Fatalf("checkoutAddress(%+v) = %q, want %q", row.holder, got, row.want)
			}
		})
	}
}

// TestTransferNoticeNamesAPredecessorThatMintedNoToken takes a ticket over from
// a hold recorded with no stream token and reads the notice a reader actually
// sees for the handover Apply reports: the public checkout, then this one.
func TestTransferNoticeNamesAPredecessorThatMintedNoToken(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epic := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "claims", IssueType: "epic"})
	issue := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("unattributed hold"), Lane: storage.DefaultLane, Topic: "claims", IssueType: "task", ParentID: epic.ID})
	h.asCheckout("")
	h.transition(issue.ID, model.Start{})

	h.asCheckout(h.ap.Stream.Value())
	applied, err := h.ap.Store.Apply(h.ctx, issue.ID, storage.Change{Action: model.Start{Assignee: "bravo-agent"}, Actor: "bravo-agent"})
	if err != nil {
		t.Fatalf("Apply takeover error = %v", err)
	}
	// The standing the gate read before Apply: the unattributed start holds the
	// lane, so its holder is the handover's predecessor.
	predecessor := applied.Handover.From.Checkout
	if predecessor.Present() {
		t.Fatalf("predecessor checkout = %v, want the public checkout", predecessor)
	}
	notice := transferNotice(claims.Held{Tenure: claims.Tenure{By: predecessor}}, applied.Handover, nil)
	want := fmt.Sprintf("claim transferred: the public checkout -> %s\n", nameCheckout(ownAttribution(h.ap)))
	if notice != want {
		t.Fatalf("transferNotice = %q, want %q", notice, want)
	}
}

// TestFormatClaimLinePublicCheckoutIsNeverHere pins the rendering half of the
// public-checkout ruling.
//
// Every other standing literal in this file names a holder with a real stream
// token, so none of them could reach the branch an unattributed holder takes.
// A zero Attribution is both a legitimate holder and the zero value of
// claimContext.self, and the two coincide on exactly the reports that build a
// context carrying no Stream at all. Reading that coincidence as proof of
// ownership would announce a foreign lane as "claimed by this checkout".
//
// So cc.self varies down the rows and the expected badge does not: whose lane
// it is, is relationOf's ruling, and a zero self equal to a zero holder proves
// nothing. An identified self must not make the public lane its own, and an
// absent self must not make it ours.
func TestFormatClaimLinePublicCheckoutIsNeverHere(t *testing.T) {
	t.Parallel()
	publicHolder := model.Attribution{}
	for _, row := range []struct {
		name     string
		self     model.Attribution
		standing claims.Standing
		want     string
	}{
		{
			name:     "held, asked by an identified checkout",
			self:     hereHolder,
			standing: claims.Held{Tenure: claims.Tenure{By: publicHolder, LastActivity: claims.Activity{Action: model.ActionStart, At: renderNow.Add(-2 * time.Hour)}}},
			want:     "claimed: the public checkout (unaddressed)",
		},
		{
			name:     "held, asked by a checkout that minted no token of its own",
			self:     model.Attribution{},
			standing: claims.Held{Tenure: claims.Tenure{By: publicHolder, LastActivity: claims.Activity{Action: model.ActionStart, At: renderNow.Add(-2 * time.Hour)}}},
			want:     "claimed: the public checkout (unaddressed)",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			evidence, lane := laneWithProgress(t, 0, 1, "")
			cc := claimContext{standings: claims.Standings{lane: row.standing}, evidence: evidence, self: row.self}

			line, ok := formatClaimLine(cc, lane, renderNow)
			if !ok {
				t.Fatalf("formatClaimLine on a %T lane returned ok=false", row.standing)
			}
			if !strings.Contains(line, row.want) {
				t.Fatalf("line = %q, want it to contain %q", line, row.want)
			}
			if strings.Contains(line, "this checkout") {
				t.Fatalf("line = %q, must never announce the public checkout as this one", line)
			}
		})
	}
}

// The claim line tells its reader whose checkout holds the lane, because an
// agent acts on that word: its own lane it works, any other it leaves. The
// three holders a reader meets read three ways, and none can pass for
// another — above all, another worktree on this machine never reads as this
// checkout, though this machine can address both, and this checkout reads as
// itself even though this machine enumerated its address too.
func TestClaimLineNamesWhoseCheckoutHoldsIt(t *testing.T) {
	t.Parallel()
	addresses := map[model.Attribution]workspace.Checkout{
		hereHolder:      {Path: "../this", Branch: "mine"},
		elsewhereHolder: {Path: "../other", Branch: "theirs"},
	}
	remote := model.NewAttribution("eeeeeeeeffff", "ws-remote")
	for _, row := range []struct {
		name   string
		holder model.Attribution
		want   string
		absent []string
	}{
		{name: "this checkout", holder: hereHolder, want: "claimed by this checkout · ", absent: []string{"../this", "another checkout", "elsewhere"}},
		{name: "another checkout on this machine", holder: elsewhereHolder, want: "claimed by another checkout on this machine: ../other (theirs) · ", absent: []string{"this checkout ·"}},
		{name: "a checkout elsewhere", holder: remote, want: "claimed elsewhere: stream eeeeeeee · ", absent: []string{"this checkout", "this machine"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			evidence, lane := laneWithProgress(t, 0, 1, "")
			cc := claimContext{
				standings: claims.Standings{lane: claims.Held{Tenure: claims.Tenure{By: row.holder, LastActivity: claims.Activity{Action: model.ActionStart, At: renderNow}}}},
				evidence:  evidence,
				self:      hereHolder,
				addresses: addresses,
			}
			line, ok := formatClaimLine(cc, lane, renderNow)
			if !ok {
				t.Fatalf("formatClaimLine on a Held lane returned ok=false")
			}
			if !strings.HasPrefix(line, row.want) {
				t.Fatalf("claim line = %q, want it to open with %q", line, row.want)
			}
			for _, absent := range row.absent {
				if strings.Contains(line, absent) {
					t.Fatalf("claim line = %q, must not say %q", line, absent)
				}
			}
		})
	}
}

// TestClaimEvidenceSaysWhatVerifiedTheClaim: every surface that shows a claim
// prints the work that verifies it — what the holder last did, to which
// ticket, how long ago — and the claim line and the takeover refusal print the
// same words.
func TestClaimEvidenceSaysWhatVerifiedTheClaim(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		last claims.Activity
		want string
	}{
		{
			name: "a completion names its verb",
			last: claims.Activity{IssueID: "E.2", Action: model.ActionDone, At: renderNow.Add(-57 * time.Minute)},
			want: "verified: done E.2 57 minutes ago",
		},
		{
			name: "a move names its verb",
			last: claims.Activity{IssueID: "E.2", Action: model.ActionMove, At: renderNow.Add(-2 * time.Hour)},
			want: "verified: move E.2 2 hours ago",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			held := claims.Held{Tenure: claims.Tenure{By: elsewhereHolder, LastActivity: row.last}}
			evidence, lane := laneWithProgress(t, 0, 1, "")
			line, ok := formatClaimLine(claimContext{standings: claims.Standings{lane: held}, evidence: evidence}, lane, renderNow)
			if !ok || !strings.Contains(line, " · "+row.want+" · ") {
				t.Fatalf("claim line = %q, want it to carry %q", line, row.want)
			}
			refusal := heldByLine("E.3", held, nil, renderNow)
			if want := "E.3 is held by " + nameCheckout(elsewhereHolder) + " (" + row.want + ")"; refusal != want {
				t.Fatalf("refusal = %q, want %q", refusal, want)
			}
		})
	}
}
