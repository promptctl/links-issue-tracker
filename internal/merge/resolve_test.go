package merge

import (
	"testing"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/model"
)

var (
	t0 = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	t1 = time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	t2 = time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
)

// leaf builds a hydrated leaf issue; mut tailors the scalar fields before the
// lifecycle is attached so status/assignee/closed_at travel through the real
// model API the resolver depends on.
func leaf(t *testing.T, id model.ID, view model.StatusView, mut func(*model.Issue)) model.Issue {
	t.Helper()
	iss := model.Issue{ID: id, IssueType: "task", CreatedAt: t0, UpdatedAt: t0}
	if mut != nil {
		mut(&iss)
	}
	hydrated, err := model.HydrateStatus(iss, view, model.DefaultStatuses())
	if err != nil {
		t.Fatalf("HydrateStatus(%s): %v", id, err)
	}
	return hydrated
}

func open(t *testing.T, id model.ID) model.Issue {
	return leaf(t, id, model.StatusView{Value: "open"}, nil)
}

// same routes a fixture through the real checkpoint on its way to ResolveIssue,
// so a triple a test MEANT as one diverged ticket cannot quietly reach the field
// merge as two colliding ones. The t.Fatalf is the point: it fires only when a
// fixture accidentally plants two birth certificates.
func same(t *testing.T, base, ours, theirs *model.Issue, oursWS, theirsWS string) SameEntity {
	t.Helper()
	in, collision := Classify(base, *ours, *theirs, oursWS, theirsWS)
	if collision != nil {
		t.Fatalf("fixture %s is a collision, not a divergence: born %v (ours) vs %v (theirs)",
			collision.IssueID, collision.Ours.CreatedAt, collision.Theirs.CreatedAt)
	}
	return in
}

// TestResolveIssueStatusTwoTier pins the status merge: a status only one side
// moved is taken from that side (Tier 1); a status both moved goes to the
// further category, and within one category to the side whose newest status
// event is newer, with the workspace tiebreak when neither history decides.
// The custom set proves the join reads categories, not default names.
func TestResolveIssueStatusTwoTier(t *testing.T) {
	custom, err := model.NewStatusSet([]string{"todo", "icebox"}, []string{"doing", "qa"}, []string{"shipped", "dropped"}, nil)
	if err != nil {
		t.Fatalf("NewStatusSet() error = %v", err)
	}
	def := model.DefaultStatuses()
	cases := []struct {
		name               string
		set                model.StatusSet
		newer              side
		base, ours, theirs model.StatusName
		want               model.StatusName
	}{
		{"unchanged keeps base", def, 0, "plan", "plan", "plan", "plan"},
		{"reopen via tier1 (only ours moved off closed)", def, 0, "closed", "open", "closed", "open"},
		{"only theirs moved -> take theirs", def, 0, "open", "open", "plan", "plan"},
		{"only theirs moved inside active -> take theirs", def, fromLocal, "plan", "plan", "review", "review"},
		{"concurrent finished vs active -> finished", def, fromLocal, "open", "plan", "closed", "closed"},
		{"concurrent not started vs active (off closed) -> active", def, fromLocal, "closed", "open", "plan", "plan"},
		{"concurrent inside active, ours newer -> ours", def, fromLocal, "plan", "impl", "review", "impl"},
		{"concurrent inside active, theirs newer -> theirs", def, fromRemote, "plan", "impl", "review", "review"},
		{"concurrent inside active, no history -> workspace tiebreak", def, 0, "plan", "impl", "review", "review"},
		{"custom: concurrent active vs finished -> finished", custom, fromLocal, "todo", "qa", "dropped", "dropped"},
		{"custom: concurrent not started vs active -> active", custom, fromLocal, "doing", "icebox", "qa", "qa"},
		{"custom: concurrent inside not started, theirs newer -> theirs", custom, fromRemote, "doing", "todo", "icebox", "icebox"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hydrate := func(name model.StatusName) model.Issue {
				issue, err := model.HydrateStatus(model.Issue{ID: "i1", IssueType: "task", CreatedAt: t0, UpdatedAt: t0}, model.StatusView{Value: name}, tc.set)
				if err != nil {
					t.Fatalf("HydrateStatus(%q) error = %v", name, err)
				}
				return issue
			}
			base, ours, theirs := hydrate(tc.base), hydrate(tc.ours), hydrate(tc.theirs)
			got := ResolveIssue(same(t, &base, &ours, &theirs, "wsA", "wsB"), statusRule{set: tc.set, newer: tc.newer})
			if got.Provisional().StatusName() != tc.want {
				t.Fatalf("status = %q, want %q", got.Provisional().StatusName(), tc.want)
			}
			if len(got.Pending) != 0 {
				t.Fatalf("status is code-resolvable; unexpected pending = %#v", got.Pending)
			}
		})
	}
}

func TestResolveIssuePriorityUrgentWins(t *testing.T) {
	base := leaf(t, "i1", model.StatusView{Value: "open"}, func(i *model.Issue) { i.Priority = model.PriorityNormal })
	ours := leaf(t, "i1", model.StatusView{Value: "open"}, func(i *model.Issue) { i.Priority = model.PriorityUrgent })
	theirs := leaf(t, "i1", model.StatusView{Value: "open"}, func(i *model.Issue) { i.Priority = model.PriorityNormal })
	got := ResolveIssue(same(t, &base, &ours, &theirs, "wsA", "wsB"), defaultRule)
	if got.Provisional().Priority != model.PriorityUrgent {
		t.Fatalf("priority = %d, want urgent", got.Provisional().Priority)
	}
}

func TestResolveIssueProseTier1TakesMover(t *testing.T) {
	base := leaf(t, "i1", model.StatusView{Value: "open"}, func(i *model.Issue) { i.Title = "a"; i.Description = "d" })
	ours := leaf(t, "i1", model.StatusView{Value: "open"}, func(i *model.Issue) { i.Title = "b"; i.Description = "d" })
	theirs := leaf(t, "i1", model.StatusView{Value: "open"}, func(i *model.Issue) { i.Title = "a"; i.Description = "d" })
	got := ResolveIssue(same(t, &base, &ours, &theirs, "wsA", "wsB"), defaultRule)
	if len(got.Pending) != 0 {
		t.Fatalf("only one side rewrote title; should not need the agent: %#v", got.Pending)
	}
	if got.Provisional().Title != "b" {
		t.Fatalf("title = %q, want b", got.Provisional().Title)
	}
}

func TestIssueResolutionSettledGatesOnPending(t *testing.T) {
	// No prose conflict -> Settled hands back a committable row.
	base := leaf(t, "i1", model.StatusView{Value: "open"}, nil)
	ours := leaf(t, "i1", model.StatusView{Value: "closed"}, nil)
	theirs := leaf(t, "i1", model.StatusView{Value: "closed"}, nil)
	if row, ok := ResolveIssue(same(t, &base, &ours, &theirs, "wsA", "wsB"), defaultRule).Settled(); !ok || row.StatusValue() != "closed" {
		t.Fatalf("Settled() = (%v, %v), want a committable closed row", row.StatusValue(), ok)
	}

	// Concurrent prose rewrite -> Settled refuses; only Provisional yields the row.
	pbase := leaf(t, "i1", model.StatusView{Value: "open"}, func(i *model.Issue) { i.Title = "a" })
	pours := leaf(t, "i1", model.StatusView{Value: "open"}, func(i *model.Issue) { i.Title = "ours" })
	ptheirs := leaf(t, "i1", model.StatusView{Value: "open"}, func(i *model.Issue) { i.Title = "theirs" })
	res := ResolveIssue(same(t, &pbase, &pours, &ptheirs, "wsA", "wsB"), defaultRule)
	if _, ok := res.Settled(); ok {
		t.Fatalf("Settled() ok=true with prose pending; the autonomous-commit path must refuse unresolved prose")
	}
}

func TestResolveIssueProseTier2EmitsPendingNeverAutoPicks(t *testing.T) {
	base := leaf(t, "i1", model.StatusView{Value: "open"}, func(i *model.Issue) { i.Title = "a"; i.Description = "base d"; i.Prompt = "p" })
	ours := leaf(t, "i1", model.StatusView{Value: "open"}, func(i *model.Issue) { i.Title = "a"; i.Description = "ours d"; i.Prompt = "p" })
	theirs := leaf(t, "i1", model.StatusView{Value: "open"}, func(i *model.Issue) { i.Title = "a"; i.Description = "theirs d"; i.Prompt = "p" })
	got := ResolveIssue(same(t, &base, &ours, &theirs, "wsA", "wsB"), defaultRule)
	if len(got.Pending) != 1 {
		t.Fatalf("pending = %#v, want exactly the description", got.Pending)
	}
	p := got.Pending[0]
	if p.Field != ProseDescription || p.IssueID != "i1" {
		t.Fatalf("pending ref = %#v", p)
	}
	if p.Base != "base d" || p.Ours != "ours d" || p.Theirs != "theirs d" {
		t.Fatalf("pending carries all three versions for the agent: %#v", p)
	}
}

func TestResolveIssueTiebreakSymmetry(t *testing.T) {
	// Topic diverged on both sides: a single-valued field with no semantic winner.
	mk := func(topic string) func(*model.Issue) {
		return func(i *model.Issue) { i.Topic = model.Text(topic) }
	}
	base := leaf(t, "i1", model.StatusView{Value: "open"}, mk("root"))
	alice := leaf(t, "i1", model.StatusView{Value: "open"}, mk("alice"))
	bob := leaf(t, "i1", model.StatusView{Value: "open"}, mk("bob"))

	forward := ResolveIssue(same(t, &base, &alice, &bob, "wsA", "wsB"), defaultRule)
	swapped := ResolveIssue(same(t, &base, &bob, &alice, "wsB", "wsA"), defaultRule)
	if forward.Provisional().Topic != swapped.Provisional().Topic {
		t.Fatalf("tiebreak not symmetric: forward=%q swapped=%q", forward.Provisional().Topic, swapped.Provisional().Topic)
	}
	if forward.Provisional().Topic != "bob" {
		t.Fatalf("tiebreak winner = %q, want the value from the greater workspace id (wsB->bob)", forward.Provisional().Topic)
	}
}

func TestResolveIssueAssigneeTiebreakSymmetry(t *testing.T) {
	// Both sides reassign to different agents off a shared base: a single-valued
	// field with no semantic winner, settled by the symmetric workspace-id
	// tiebreak. Swapping ours/theirs (and their workspace ids) must yield the
	// same winner, or the two machines would converge to different assignees.
	// Assignee is an issue-level field, set via the mutator rather than the
	// status view.
	mk := func(assignee string) func(*model.Issue) {
		return func(i *model.Issue) { i.Assignee = model.Text(assignee) }
	}
	active := model.StatusView{Value: "plan"}
	base := leaf(t, "i1", active, mk("root"))
	alice := leaf(t, "i1", active, mk("alice"))
	bob := leaf(t, "i1", active, mk("bob"))

	forward := ResolveIssue(same(t, &base, &alice, &bob, "wsA", "wsB"), defaultRule)
	swapped := ResolveIssue(same(t, &base, &bob, &alice, "wsB", "wsA"), defaultRule)
	if forward.Provisional().AssigneeValue() != swapped.Provisional().AssigneeValue() {
		t.Fatalf("assignee tiebreak not symmetric: forward=%q swapped=%q",
			forward.Provisional().AssigneeValue(), swapped.Provisional().AssigneeValue())
	}
	if forward.Provisional().AssigneeValue() != "bob" {
		t.Fatalf("assignee tiebreak winner = %q, want the value from the greater workspace id (wsB->bob)",
			forward.Provisional().AssigneeValue())
	}
	if len(forward.Pending) != 0 {
		t.Fatalf("assignee is code-resolvable; unexpected pending = %#v", forward.Pending)
	}
}

func TestThreeWayUnionsConcurrentNonParentRelations(t *testing.T) {
	// blocked-by / related-to are additively unioned: a blocked-by edge added on one side
	// and a related-to edge added on the other both survive. They are different
	// keys with no single-valued constraint, so unlike parent-child neither is
	// pruned — concurrent links from two machines accrue rather than overwrite.
	issues := []model.Issue{open(t, "a"), open(t, "b"), open(t, "c")}
	base := model.Export{WorkspaceID: "wsA", Issues: issues}
	local := model.Export{
		WorkspaceID: "wsA",
		Issues:      issues,
		Relations:   []model.Relation{{SrcID: "a", DstID: "b", Type: model.RelBlockedBy, CreatedAt: t1}},
	}
	remote := model.Export{
		WorkspaceID: "wsB",
		Issues:      issues,
		Relations:   []model.Relation{{SrcID: "a", DstID: "c", Type: model.RelRelatedTo, CreatedAt: t2}},
	}
	got := mustThreeWay(t, model.Declared(), base, local, remote)
	var hasBlocks, hasRelated bool
	for _, relation := range provisional(t, got).Relations {
		if relation.SrcID == "a" && relation.DstID == "b" && relation.Type == model.RelBlockedBy {
			hasBlocks = true
		}
		if relation.SrcID == "a" && relation.DstID == "c" && relation.Type == model.RelRelatedTo {
			hasRelated = true
		}
	}
	if !hasBlocks || !hasRelated || len(provisional(t, got).Relations) != 2 {
		t.Fatalf("relations = %#v, want both concurrent non-parent edges unioned", provisional(t, got).Relations)
	}
}

func TestResolveIssueClosedAtSlavedToStatus(t *testing.T) {
	// Both sides closed concurrently -> closed; closed_at is the earliest close.
	base := leaf(t, "i1", model.StatusView{Value: "open"}, nil)
	ours := leaf(t, "i1", model.StatusView{Value: "closed", ClosedAt: &t2}, nil)
	theirs := leaf(t, "i1", model.StatusView{Value: "closed", ClosedAt: &t1}, nil)
	got := ResolveIssue(same(t, &base, &ours, &theirs, "wsA", "wsB"), defaultRule)
	if got.Provisional().StatusValue() != "closed" {
		t.Fatalf("status = %q, want closed", got.Provisional().StatusValue())
	}
	closedAt := got.Provisional().ClosedAtValue()
	if closedAt == nil || !closedAt.Equal(t1) {
		t.Fatalf("closed_at = %v, want earliest close %v", closedAt, t1)
	}

	// Reopen wins -> closed_at must be cleared even though theirs still carries one.
	reopenBase := leaf(t, "i1", model.StatusView{Value: "closed", ClosedAt: &t1}, nil)
	reopenOurs := leaf(t, "i1", model.StatusView{Value: "open"}, nil)
	reopenTheirs := leaf(t, "i1", model.StatusView{Value: "closed", ClosedAt: &t1}, nil)
	reopened := ResolveIssue(same(t, &reopenBase, &reopenOurs, &reopenTheirs, "wsA", "wsB"), defaultRule)
	if reopened.Provisional().StatusValue() != "open" {
		t.Fatalf("reopen status = %q, want open", reopened.Provisional().StatusValue())
	}
	if reopened.Provisional().ClosedAtValue() != nil {
		t.Fatalf("closed_at = %v, want nil (slaved to the unfinished status)", reopened.Provisional().ClosedAtValue())
	}
}

// closedLeaf builds a closed leaf carrying a close payload — resolution and
// (optionally) its redirect target — through the real hydration boundary.
func closedLeaf(t *testing.T, id model.ID, resolution model.Resolution, target string) model.Issue {
	t.Helper()
	view := model.StatusView{Value: "closed", ClosedAt: &t1, Resolution: &resolution}
	if target != "" {
		view.RedirectTarget = &target
	}
	return leaf(t, id, view, nil)
}

// TestResolveClosePayloadAtomicity pins resolveClosePayload branch by branch:
// the resolution and its redirect target settle as ONE atom, so the winner's
// own target always rides along and a merged close can never pair one side's
// resolution with the other side's target.
func TestResolveClosePayloadAtomicity(t *testing.T) {
	duplicate := model.ResolutionDuplicate
	// The resolver's real tiebreak is workspace-symmetric; for the unit test a
	// deterministic "larger string wins" stands in — the property under test is
	// which PAYLOAD the choice selects, not how the choice is made.
	tiebreak := func(ours, theirs string) string {
		if ours >= theirs {
			return ours
		}
		return theirs
	}
	cases := []struct {
		name           string
		ours, theirs   model.Issue
		wantResolution string
		wantTarget     string
	}{
		{
			name:   "both absent stays absent",
			ours:   leaf(t, "i1", model.StatusView{Value: "closed", ClosedAt: &t1}, nil),
			theirs: leaf(t, "i1", model.StatusView{Value: "closed", ClosedAt: &t1}, nil),
		},
		{
			name:           "one-sided resolution wins with its target",
			ours:           leaf(t, "i1", model.StatusView{Value: "closed", ClosedAt: &t1}, nil),
			theirs:         closedLeaf(t, "i1", duplicate, "links-canon"),
			wantResolution: "duplicate",
			wantTarget:     "links-canon",
		},
		{
			name:           "different resolutions: winner contributes its OWN target",
			ours:           closedLeaf(t, "i1", model.ResolutionObsolete, ""),
			theirs:         closedLeaf(t, "i1", duplicate, "links-canon"),
			wantResolution: "obsolete", // tiebreak: "obsolete" > "duplicate"
			wantTarget:     "",         // obsolete's payload carries no target — never duplicate's
		},
		{
			name:           "same resolution, one absent target: real target wins",
			ours:           closedLeaf(t, "i1", duplicate, ""),
			theirs:         closedLeaf(t, "i1", duplicate, "links-canon"),
			wantResolution: "duplicate",
			wantTarget:     "links-canon",
		},
		{
			name:           "same resolution, different targets: target tiebreak",
			ours:           closedLeaf(t, "i1", duplicate, "links-aaa"),
			theirs:         closedLeaf(t, "i1", duplicate, "links-bbb"),
			wantResolution: "duplicate",
			wantTarget:     "links-bbb",
		},
		{
			name:           "identical payloads pass through",
			ours:           closedLeaf(t, "i1", duplicate, "links-canon"),
			theirs:         closedLeaf(t, "i1", duplicate, "links-canon"),
			wantResolution: "duplicate",
			wantTarget:     "links-canon",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			check := func(ours, theirs model.Issue, side string) {
				resolution, target := resolveClosePayload(ours, theirs, tiebreak)
				gotResolution := ""
				if resolution != nil {
					gotResolution = string(*resolution)
				}
				gotTarget := ""
				if target != nil {
					gotTarget = *target
				}
				if gotResolution != tc.wantResolution || gotTarget != tc.wantTarget {
					t.Fatalf("resolveClosePayload(%s) = (%q, %q), want (%q, %q)", side, gotResolution, gotTarget, tc.wantResolution, tc.wantTarget)
				}
			}
			check(tc.ours, tc.theirs, "ours,theirs")
			// The chooser is symmetric in its inputs, so both machines converge
			// on the same payload regardless of which side each calls its own.
			check(tc.theirs, tc.ours, "theirs,ours")
		})
	}
}

// TestResolveIssueRedirectTargetSlavedToResolution is the end-to-end guard:
// through ResolveIssue, a redirecting close on one side merges with a reopen
// or a competing close such that the surviving payload is internally
// consistent — target present iff its redirecting resolution won.
func TestResolveIssueRedirectTargetSlavedToResolution(t *testing.T) {
	base := leaf(t, "i1", model.StatusView{Value: "open"}, nil)
	ours := leaf(t, "i1", model.StatusView{Value: "open"}, nil)
	theirs := closedLeaf(t, "i1", model.ResolutionDuplicate, "links-canon")
	got := ResolveIssue(same(t, &base, &ours, &theirs, "wsA", "wsB"), defaultRule).Provisional()
	if got.StatusValue() != "closed" {
		t.Fatalf("status = %q, want closed (the further category wins)", got.StatusValue())
	}
	if target := got.RedirectTargetValue(); target == nil || *target != "links-canon" {
		t.Fatalf("RedirectTargetValue() = %v, want links-canon riding with the winning duplicate resolution", target)
	}

	// Reopen wins on status -> the whole close payload clears, target included.
	reopenBase := closedLeaf(t, "i1", model.ResolutionDuplicate, "links-canon")
	reopenOurs := leaf(t, "i1", model.StatusView{Value: "open"}, nil)
	reopenTheirs := closedLeaf(t, "i1", model.ResolutionDuplicate, "links-canon")
	reopened := ResolveIssue(same(t, &reopenBase, &reopenOurs, &reopenTheirs, "wsA", "wsB"), defaultRule).Provisional()
	if reopened.StatusValue() != "open" {
		t.Fatalf("reopen status = %q, want open", reopened.StatusValue())
	}
	if reopened.RedirectTargetValue() != nil {
		t.Fatalf("RedirectTargetValue() = %v, want nil (slaved to the unfinished status)", reopened.RedirectTargetValue())
	}
}

func TestResolveIssueArchivedAtEarliestWhenBothArchive(t *testing.T) {
	base := leaf(t, "i1", model.StatusView{Value: "open"}, nil)
	ours := leaf(t, "i1", model.StatusView{Value: "open"}, func(i *model.Issue) { i.SetRetention(model.Archived{At: t2}) })
	theirs := leaf(t, "i1", model.StatusView{Value: "open"}, func(i *model.Issue) { i.SetRetention(model.Archived{At: t1}) })
	got := ResolveIssue(same(t, &base, &ours, &theirs, "wsA", "wsB"), defaultRule)
	if archived, ok := got.Provisional().Retention().(model.Archived); !ok || !archived.At.Equal(t1) {
		t.Fatalf("retention = %#v, want Archived at earliest %v", got.Provisional().Retention(), t1)
	}

	// Only ours archived -> tier1 takes the archive; timestamp is ours.
	soloBase := leaf(t, "i1", model.StatusView{Value: "open"}, nil)
	soloOurs := leaf(t, "i1", model.StatusView{Value: "open"}, func(i *model.Issue) { i.SetRetention(model.Archived{At: t2}) })
	soloTheirs := leaf(t, "i1", model.StatusView{Value: "open"}, nil)
	solo := ResolveIssue(same(t, &soloBase, &soloOurs, &soloTheirs, "wsA", "wsB"), defaultRule)
	if archived, ok := solo.Provisional().Retention().(model.Archived); !ok || !archived.At.Equal(t2) {
		t.Fatalf("solo archive = %#v, want Archived at %v", solo.Provisional().Retention(), t2)
	}
}

// The retention axis merges per flag on its two-timestamp wire projection and
// folds the result back through the one decoder, so a cross-workspace
// archive-vs-delete race resolves the way every read boundary resolves the
// encoding: deletion dominates. These rows pin the fold and the per-flag
// two-tier rule for each concurrent-retention shape.
func TestResolveIssueRetentionRaces(t *testing.T) {
	open := model.StatusView{Value: "open"}

	// Concurrent archive vs delete (no base): both flags win their per-flag
	// merge; the fold resolves the pair to Deleted.
	ours := leaf(t, "i1", open, func(i *model.Issue) { i.SetRetention(model.Archived{At: t1}) })
	theirs := leaf(t, "i1", open, func(i *model.Issue) { i.SetRetention(model.Deleted{At: t2}) })
	got := ResolveIssue(same(t, nil, &ours, &theirs, "wsA", "wsB"), defaultRule)
	if deleted, ok := got.Provisional().Retention().(model.Deleted); !ok || !deleted.At.Equal(t2) {
		t.Fatalf("archive vs delete = %#v, want Deleted at %v", got.Provisional().Retention(), t2)
	}

	// Archive vs delete with a real base: each flag resolves by tier 1 to a
	// different side, producing a both-set timestamp pair from two independent
	// winners — the decoder fold is the only thing standing between that pair
	// and the domain, and resolves it to Deleted.
	liveBase := leaf(t, "i1", open, nil)
	ours = leaf(t, "i1", open, func(i *model.Issue) { i.SetRetention(model.Archived{At: t1}) })
	theirs = leaf(t, "i1", open, func(i *model.Issue) { i.SetRetention(model.Deleted{At: t2}) })
	got = ResolveIssue(same(t, &liveBase, &ours, &theirs, "wsA", "wsB"), defaultRule)
	if deleted, ok := got.Provisional().Retention().(model.Deleted); !ok || !deleted.At.Equal(t2) {
		t.Fatalf("archive vs delete with base = %#v, want Deleted at %v", got.Provisional().Retention(), t2)
	}

	// Concurrent delete vs delete: the timestamp is slaved to the resolved flag
	// as the earliest of the two stamps.
	ours = leaf(t, "i1", open, func(i *model.Issue) { i.SetRetention(model.Deleted{At: t2}) })
	theirs = leaf(t, "i1", open, func(i *model.Issue) { i.SetRetention(model.Deleted{At: t1}) })
	got = ResolveIssue(same(t, nil, &ours, &theirs, "wsA", "wsB"), defaultRule)
	if deleted, ok := got.Provisional().Retention().(model.Deleted); !ok || !deleted.At.Equal(t1) {
		t.Fatalf("delete vs delete = %#v, want Deleted at earliest %v", got.Provisional().Retention(), t1)
	}

	// Solo restore off a deleted base: tier 1 takes the lone mover; the delete
	// is not resurrected by the unchanged side.
	base := leaf(t, "i1", open, func(i *model.Issue) { i.SetRetention(model.Deleted{At: t1}) })
	ours = leaf(t, "i1", open, nil)
	theirs = leaf(t, "i1", open, func(i *model.Issue) { i.SetRetention(model.Deleted{At: t1}) })
	got = ResolveIssue(same(t, &base, &ours, &theirs, "wsA", "wsB"), defaultRule)
	if _, ok := got.Provisional().Retention().(model.Live); !ok {
		t.Fatalf("solo restore = %#v, want Live", got.Provisional().Retention())
	}

	// Solo unarchive off an archived base: same tier-1 rule on the archive flag.
	base = leaf(t, "i1", open, func(i *model.Issue) { i.SetRetention(model.Archived{At: t1}) })
	ours = leaf(t, "i1", open, nil)
	theirs = leaf(t, "i1", open, func(i *model.Issue) { i.SetRetention(model.Archived{At: t1}) })
	got = ResolveIssue(same(t, &base, &ours, &theirs, "wsA", "wsB"), defaultRule)
	if _, ok := got.Provisional().Retention().(model.Live); !ok {
		t.Fatalf("solo unarchive = %#v, want Live", got.Provisional().Retention())
	}

	// Both sides unarchive off an archived base: tier 2 reached with both flags
	// cleared; the convergent clear holds.
	base = leaf(t, "i1", open, func(i *model.Issue) { i.SetRetention(model.Archived{At: t1}) })
	ours = leaf(t, "i1", open, nil)
	theirs = leaf(t, "i1", open, nil)
	got = ResolveIssue(same(t, &base, &ours, &theirs, "wsA", "wsB"), defaultRule)
	if _, ok := got.Provisional().Retention().(model.Live); !ok {
		t.Fatalf("both unarchive = %#v, want Live", got.Provisional().Retention())
	}

	// Both sides restore off a deleted base: same convergent clear on the
	// delete flag.
	base = leaf(t, "i1", open, func(i *model.Issue) { i.SetRetention(model.Deleted{At: t1}) })
	ours = leaf(t, "i1", open, nil)
	theirs = leaf(t, "i1", open, nil)
	got = ResolveIssue(same(t, &base, &ours, &theirs, "wsA", "wsB"), defaultRule)
	if _, ok := got.Provisional().Retention().(model.Live); !ok {
		t.Fatalf("both restore = %#v, want Live", got.Provisional().Retention())
	}
}

func TestResolveIssueLabelsUnion(t *testing.T) {
	base := leaf(t, "i1", model.StatusView{Value: "open"}, func(i *model.Issue) { i.Labels = model.Texts([]string{"keep"}) })
	ours := leaf(t, "i1", model.StatusView{Value: "open"}, func(i *model.Issue) { i.Labels = model.Texts([]string{"keep", "ours"}) })
	theirs := leaf(t, "i1", model.StatusView{Value: "open"}, func(i *model.Issue) { i.Labels = model.Texts([]string{"keep", "theirs"}) })
	got := ResolveIssue(same(t, &base, &ours, &theirs, "wsA", "wsB"), defaultRule)
	want := []string{"keep", "ours", "theirs"}
	if len(got.Provisional().Labels) != len(want) {
		t.Fatalf("labels = %#v, want union %#v", got.Provisional().Labels, want)
	}
	for idx, label := range want {
		if got.Provisional().Labels[idx].Raw() != label {
			t.Fatalf("labels = %#v, want sorted union %#v", got.Provisional().Labels, want)
		}
	}
}

func TestResolveIssueLabelRemovalNotResurrected(t *testing.T) {
	// base=[a,b]; ours removed b; theirs left both -> b stays removed (Tier 1),
	// a survives. A naive union would resurrect b.
	base := leaf(t, "i1", model.StatusView{Value: "open"}, func(i *model.Issue) { i.Labels = model.Texts([]string{"a", "b"}) })
	ours := leaf(t, "i1", model.StatusView{Value: "open"}, func(i *model.Issue) { i.Labels = model.Texts([]string{"a"}) })
	theirs := leaf(t, "i1", model.StatusView{Value: "open"}, func(i *model.Issue) { i.Labels = model.Texts([]string{"a", "b"}) })
	got := ResolveIssue(same(t, &base, &ours, &theirs, "wsA", "wsB"), defaultRule).Provisional()
	if len(got.Labels) != 1 || got.Labels[0] != "a" {
		t.Fatalf("labels = %#v, want [a] (b removed by ours must not be resurrected)", got.Labels)
	}
}

func TestThreeWayLabelTableHonorsConcurrentRemoval(t *testing.T) {
	issues := []model.Issue{open(t, "i1")}
	base := model.Export{
		WorkspaceID: "wsA",
		Issues:      issues,
		Labels:      []model.Label{{IssueID: "i1", Name: "a"}, {IssueID: "i1", Name: "b"}},
	}
	local := model.Export{ // local removed b
		WorkspaceID: "wsA",
		Issues:      issues,
		Labels:      []model.Label{{IssueID: "i1", Name: "a"}},
	}
	remote := model.Export{ // remote left both untouched
		WorkspaceID: "wsB",
		Issues:      issues,
		Labels:      []model.Label{{IssueID: "i1", Name: "a"}, {IssueID: "i1", Name: "b"}},
	}
	got := mustThreeWay(t, model.Declared(), base, local, remote)
	names := map[string]bool{}
	for _, label := range provisional(t, got).Labels {
		names[label.Name] = true
	}
	if names["b"] || !names["a"] {
		t.Fatalf("labels = %#v, want only [a] (authoritative table must honor removal)", provisional(t, got).Labels)
	}
}

// TestResolveIssueImmutableIDAndCreatedAt pins that the resolver reproduces the id
// and the birth instant instead of merging them as fields. Both bases that can
// reach it are covered: a true ancestor, and the stranger Classify drops when an id
// was reused — where the instant can only come from the two rows that agree on it.
func TestResolveIssueImmutableIDAndCreatedAt(t *testing.T) {
	for _, tc := range []struct {
		name   string
		baseAt time.Time
	}{
		{"true ancestor", t0},
		{"base dropped as a reused id", t2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := leaf(t, "i1", model.StatusView{Value: "open"}, func(i *model.Issue) { i.CreatedAt = tc.baseAt })
			ours := leaf(t, "i1", model.StatusView{Value: "plan"}, func(i *model.Issue) { i.CreatedAt = t0 })
			theirs := leaf(t, "i1", model.StatusView{Value: "open"}, func(i *model.Issue) { i.CreatedAt = t0 })
			got := ResolveIssue(same(t, &base, &ours, &theirs, "wsA", "wsB"), defaultRule)
			if got.Provisional().ID != "i1" {
				t.Fatalf("id = %q, want i1", got.Provisional().ID)
			}
			if !got.Provisional().CreatedAt.Equal(t0) {
				t.Fatalf("created_at = %v, want the shared birth instant %v", got.Provisional().CreatedAt, t0)
			}
		})
	}
}

func TestResolveIssueNoMergeBaseTreatsEveryFieldAsChanged(t *testing.T) {
	// ONE ticket reached from two histories that share no merge-base — the
	// unrelated-history combine, where the base is empty by construction and the
	// matching birth certificates are what prove the rows are the same ticket.
	// (Two rows created INDEPENDENTLY under one id do not land here at all: that
	// is a Collision, and Classify keeps it away from this path entirely.) The
	// resolver must not touch the zero-value base's lifecycle accessors, and must
	// converge every field as "both changed".
	ours := leaf(t, "i1", model.StatusView{Value: "plan"}, func(i *model.Issue) { i.Title = "ours" })
	theirs := leaf(t, "i1", model.StatusView{Value: "closed"}, func(i *model.Issue) { i.Title = "theirs" })
	got := ResolveIssue(same(t, nil, &ours, &theirs, "wsA", "wsB"), defaultRule)
	if got.Provisional().StatusValue() != "closed" {
		t.Fatalf("status = %q, want closed (the further category, with no base)", got.Provisional().StatusValue())
	}
	if len(got.Pending) != 1 || got.Pending[0].Field != ProseTitle {
		t.Fatalf("pending = %#v, want concurrent title", got.Pending)
	}
}

func TestMergeResultSettledGatesOnPending(t *testing.T) {
	mk := func(title string) model.Export {
		return model.Export{WorkspaceID: "ws", Issues: []model.Issue{
			leaf(t, "i1", model.StatusView{Value: "open"}, func(i *model.Issue) { i.Title = model.Text(title) }),
		}}
	}
	// Concurrent title rewrite -> export carries provisional prose -> Settled refuses.
	base, local, remote := mk("a"), mk("ours"), mk("theirs")
	local.WorkspaceID, remote.WorkspaceID = "wsA", "wsB"
	res := mustThreeWay(t, model.Declared(), base, local, remote)
	if len(res.Pending) == 0 {
		t.Fatalf("expected pending prose")
	}
	if _, ok := res.Settled(); ok {
		t.Fatalf("Settled() ok=true with prose pending; a provisional export must not reach the autonomous-commit path")
	}
	// Clean merge -> Settled hands back the export.
	clean := mustThreeWay(t, model.Declared(), mk("a"), mk("a"), mk("a"))
	if _, ok := clean.Settled(); !ok {
		t.Fatalf("Settled() ok=false for a clean merge; want a committable export")
	}
}

func TestThreeWayDetectsPromptAndLaneOnlyEdits(t *testing.T) {
	// A change to a field ResolveIssue merges must be seen by ThreeWay's change
	// detection, or the edit is silently dropped.
	cases := []struct {
		name  string
		mut   func(*model.Issue)
		check func(model.Issue) bool
	}{
		{"prompt-only", func(i *model.Issue) { i.Prompt = "new prompt" }, func(i model.Issue) bool { return i.Prompt == "new prompt" }},
		{"lane-only", func(i *model.Issue) { i.Lane = "fast" }, func(i model.Issue) bool { return i.Lane == "fast" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base := model.Export{WorkspaceID: "wsA", Issues: []model.Issue{open(t, "i1")}}
			edited := leaf(t, "i1", model.StatusView{Value: "open"}, tc.mut)
			local := model.Export{WorkspaceID: "wsA", Issues: []model.Issue{edited}}
			remote := model.Export{WorkspaceID: "wsB", Issues: []model.Issue{open(t, "i1")}}
			got := mustThreeWay(t, model.Declared(), base, local, remote)
			if len(provisional(t, got).Issues) != 1 || !tc.check(provisional(t, got).Issues[0]) {
				t.Fatalf("%s edit dropped: merged = %#v", tc.name, provisional(t, got).Issues)
			}
		})
	}
}

func TestThreeWayDeleteVsEditPreservesSurvivingEdit(t *testing.T) {
	base := model.Export{WorkspaceID: "wsA", Issues: []model.Issue{open(t, "i1")}}
	local := model.Export{WorkspaceID: "wsA"} // local removed the whole row
	edited := leaf(t, "i1", model.StatusView{Value: "open"}, func(i *model.Issue) { i.Title = "edited" })
	remote := model.Export{WorkspaceID: "wsB", Issues: []model.Issue{edited}}
	got := mustThreeWay(t, model.Declared(), base, local, remote)
	if len(provisional(t, got).Issues) != 1 || provisional(t, got).Issues[0].Title != "edited" {
		t.Fatalf("issues = %#v, want the surviving remote edit kept (no silent drop)", provisional(t, got).Issues)
	}
}

func TestThreeWayBothRemovedBaseRowAppendsNothing(t *testing.T) {
	// Regression guard: a base-only id absent on both sides must converge to a
	// removal, never an appended zero-value issue.
	base := model.Export{WorkspaceID: "wsA", Issues: []model.Issue{open(t, "i1")}}
	local := model.Export{WorkspaceID: "wsA"}
	remote := model.Export{WorkspaceID: "wsB"}
	got := mustThreeWay(t, model.Declared(), base, local, remote)
	if len(provisional(t, got).Issues) != 0 {
		t.Fatalf("issues = %#v, want none (both removed; no zero-value row)", provisional(t, got).Issues)
	}
}

func TestThreeWayUnionsConcurrentComments(t *testing.T) {
	base := model.Export{WorkspaceID: "wsA", Issues: []model.Issue{open(t, "i1")}}
	local := model.Export{
		WorkspaceID: "wsA",
		Issues:      []model.Issue{open(t, "i1")},
		Comments:    []model.Comment{{ID: "c-ours", IssueID: "i1", Body: "ours", CreatedAt: t1}},
	}
	remote := model.Export{
		WorkspaceID: "wsB",
		Issues:      []model.Issue{open(t, "i1")},
		Comments:    []model.Comment{{ID: "c-theirs", IssueID: "i1", Body: "theirs", CreatedAt: t2}},
	}
	got := mustThreeWay(t, model.Declared(), base, local, remote)
	ids := map[model.ID]bool{}
	for _, comment := range provisional(t, got).Comments {
		ids[comment.ID] = true
	}
	if !ids["c-ours"] || !ids["c-theirs"] || len(provisional(t, got).Comments) != 2 {
		t.Fatalf("comments = %#v, want both concurrent comments kept", provisional(t, got).Comments)
	}
}

func TestThreeWayKeepsSingleParentOnConcurrentReparent(t *testing.T) {
	issues := []model.Issue{open(t, "c1"), open(t, "p1"), open(t, "p2")}
	base := model.Export{WorkspaceID: "wsA", Issues: issues}
	local := model.Export{
		WorkspaceID: "wsA",
		Issues:      issues,
		Relations:   []model.Relation{{SrcID: "c1", DstID: "p1", Type: model.RelParentChild, CreatedAt: t1}},
	}
	remote := model.Export{
		WorkspaceID: "wsB",
		Issues:      issues,
		Relations:   []model.Relation{{SrcID: "c1", DstID: "p2", Type: model.RelParentChild, CreatedAt: t2}},
	}
	got := mustThreeWay(t, model.Declared(), base, local, remote)
	parents := 0
	for _, relation := range provisional(t, got).Relations {
		if relation.SrcID == "c1" && relation.Type == model.RelParentChild {
			parents++
		}
	}
	if parents != 1 {
		t.Fatalf("parent-child edges for c1 = %d, want exactly one parent preserved", parents)
	}
}
