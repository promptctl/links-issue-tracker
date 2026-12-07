package cli

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/annotation"
	"github.com/promptctl/links-issue-tracker/internal/app"
	"github.com/promptctl/links-issue-tracker/internal/claims"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// These tests exercise routeNext directly against hand-built claims.Standings
// rather than through claims.Derive: the predicate that turns evidence into a
// Standing is already proven by internal/claims's own tests. What routeNext
// adds is the selection precedence GIVEN a Standing per lane, so these tests
// hold the standings fixed and vary only the routing question.
// [LAW:decomposition] one seam, one test surface.
//
// The orphan fact is held the same way, for the same reason: `orphan` below
// attaches the annotation the gather's annotator would attach, rather than
// backdating a store row by six hours to earn it. What is under test is what
// routeNext does GIVEN the fact — newOrphanedAnnotator's threshold is its own
// contract, tested where it lives. [LAW:behavior-not-structure]

var (
	selfAttribution  = model.NewAttribution("self-stream", "ws")
	otherAttribution = model.NewAttribution("other-stream", "ws")

	// publicAttribution is what a checkout that has minted no stream token
	// computes as its own identity. `next` opens in app.AccessRead, which
	// resolves the stream through workspace.ReadStream and never mints, so
	// this is the ordinary self of any checkout before its first write --
	// including a brand-new clone, the design's own headline scenario.
	publicAttribution = model.Attribution{}
)

func heldBy(who model.Attribution) claims.Standing {
	return claims.Held{Tenure: claims.Tenure{By: who, LastActivity: claims.Activity{Action: model.ActionStart}}}
}

// expired is the standing of a lane whose claim has aged out: the same
// Unclaimed every never-started lane derives, because an expired claim is not
// a claim and the type has nowhere to record that one existed.
var expired claims.Standing = claims.Unclaimed{}

func laneOf(t *testing.T, details map[model.ID]storage.IssueRelations, row annotation.AnnotatedIssue) model.LaneID {
	t.Helper()
	return model.LaneOf(row.Issue, details[row.ID].Parent)
}

func rowByID(t *testing.T, rows []annotation.AnnotatedIssue, id model.ID) annotation.AnnotatedIssue {
	t.Helper()
	for _, row := range rows {
		if row.ID == id {
			return row
		}
	}
	t.Fatalf("no row with id %q among %d rows", id, len(rows))
	return annotation.AnnotatedIssue{}
}

// orphan marks a gathered row as orphaned in place.
func orphan(t *testing.T, rows []annotation.AnnotatedIssue, id model.ID) {
	t.Helper()
	for i := range rows {
		if rows[i].ID == id {
			rows[i].Annotations = append(rows[i].Annotations, annotation.Annotation{
				Kind:    annotation.Orphaned,
				Message: "in_progress for 100h0m0s with no update",
			})
			return
		}
	}
	t.Fatalf("no row with id %q to mark orphaned among %d rows", id, len(rows))
}

func (h readyTestHarness) transition(id model.ID, action model.Action) {
	h.t.Helper()
	if _, err := h.ap.Store.Apply(h.ctx, id, storage.Change{Action: action, Actor: "tester"}); err != nil {
		h.t.Fatalf("Apply(%s, %T) error = %v", id, action, err)
	}
}

// evidenceIn is the claim evidence ap's store holds now, read as `next` reads
// it. Routing counts a stopped scope's progress from it; the standings a test
// routes under stay hand-built.
func evidenceIn(t testing.TB, ctx context.Context, ap *app.App) claims.Evidence {
	t.Helper()
	graph, err := ap.Store.ReadIssueGraph(ctx)
	if err != nil {
		t.Fatalf("ReadIssueGraph error = %v", err)
	}
	evidence, err := readEvidence(ctx, ap, graph)
	if err != nil {
		t.Fatalf("readEvidence error = %v", err)
	}
	return evidence
}

func (h readyTestHarness) gather() ([]annotation.AnnotatedIssue, map[model.ID]storage.IssueRelations, epicChains) {
	h.t.Helper()
	gathered, err := gatherWorkableAnnotated(h.ctx, runEnv(h.t), h.ap, workableFilter{})
	if err != nil {
		h.t.Fatalf("gatherWorkableAnnotated error = %v", err)
	}
	return gathered.rows, gathered.details, gathered.epics()
}

// A checkout's own held lane wins over a higher-ranked, entirely unclaimed
// epic — routing step 1 outranks plain backlog order. Without claims, `next`
// would return B.1 (top of rank order); with the checkout's own claim on
// epic A, it must not.
func TestRouteNextServesOwnClaimOverHigherRankedUnclaimedLane(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epicB := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic B"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("B.1"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicB.ID})

	epicA := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic A"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	a1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.1"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID})
	h.transition(a1.ID, model.Start{Assignee: "tester"})
	// A.2 sits in its own lane so the lane gate does not block it behind the
	// in_progress default-lane sibling A.1 — this test's contract is claim
	// precedence over rank, not lane-gate membership.
	a2 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.2"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("a2")})

	rows, details, epics := h.gather()
	standings := claims.Standings{laneOf(t, details, rowByID(t, rows, a2.ID)): heldBy(selfAttribution)}

	outcome := routeNext(rows, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, storage.IssueCriteria{})
	served, ok := outcome.(ServedFromClaim)
	if !ok {
		t.Fatalf("routeNext = %#v (%T), want ServedFromClaim", outcome, outcome)
	}
	if served.Row.ID != a2.ID {
		t.Fatalf("served = %q, want %q (own claim beats higher-ranked unclaimed epic)", served.Row.ID, a2.ID)
	}
}

// A lane held (fresh) by another checkout is routed around silently in the
// global pool, even though it outranks the unclaimed lane behind it — the
// second half of the acceptance scenario: "work another checkout is
// actively driving is routed around, visible but not pullable." This is
// links-claims-1b0p acceptance 4: an expired hold is no hold at all, and a live
// one must be left exactly where it was.
func TestRouteNextRoutesAroundLaneHeldByAnother(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epicB := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic B"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	b1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("B.1"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicB.ID})

	epicC := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic C"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	c1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("C.1"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicC.ID})

	rows, details, epics := h.gather()
	standings := claims.Standings{laneOf(t, details, rowByID(t, rows, b1.ID)): heldBy(otherAttribution)}

	// This checkout holds no claims of its own, so routing starts straight at
	// the global pool, exactly as design-docs/work-claims.md specifies for the
	// zero state.
	outcome := routeNext(rows, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), model.Attribution{}, focusScope{}, storage.IssueCriteria{})
	served, ok := outcome.(ServedFromNewLane)
	if !ok {
		t.Fatalf("routeNext = %#v (%T), want ServedFromNewLane", outcome, outcome)
	}
	if served.Row.ID != c1.ID {
		t.Fatalf("served = %q, want %q (B.1's lane is held elsewhere and must be skipped)", served.Row.ID, c1.ID)
	}
}

// The GRANULARITY RULING (ticket comment, 2026-08-24): once a checkout's own
// held lane has no work left, the rest of that SAME epic's lanes come before
// any other epic, however it ranks — "ALL LANES IN AN EPIC SHOULD BE SURFACED
// BEFORE ANY LANE FROM THE NEXT EPIC."
//
// "No work left" is literal: A.1 is DONE, so its lane holds nothing to serve
// or resume. A lane with work still in flight is handed that work back
// (TestRouteNextResumesOwnInFlightTicket), so epic continuation has to be
// asked with the lane genuinely finished.
func TestRouteNextContinuesEpicBeforeHigherRankedOtherEpic(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epicB := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic B"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("B.1"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicB.ID})

	epicA := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic A"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	a1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.1"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("a1")})
	h.transition(a1.ID, model.Start{Assignee: "tester"})
	h.transition(a1.ID, model.Done{})
	a2 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.2"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("a2")})

	rows, details, epics := h.gather()
	// A.1 is closed, so it is not among the gathered rows — its lane is
	// addressed straight from the issue, which is the shape of the real case:
	// a claim outlives the ticket that established it.
	standings := claims.Standings{model.LaneOf(a1, &epicA): heldBy(selfAttribution)}

	outcome := routeNext(rows, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, storage.IssueCriteria{})
	served, ok := outcome.(ServedFromEpicLane)
	if !ok {
		t.Fatalf("routeNext = %#v (%T), want ServedFromEpicLane", outcome, outcome)
	}
	if served.Row.ID != a2.ID {
		t.Fatalf("served = %q, want %q (epic A's other lane before epic B)", served.Row.ID, a2.ID)
	}
	if served.Lane.Epic() != epicA.ID {
		t.Fatalf("served.Lane.Epic() = %q, want %q", served.Lane.Epic(), epicA.ID)
	}
}

// A checkout's own epic having no reachable work — its held lane holds
// nothing, and the epic has no other lane to offer — does not trap the
// checkout there. `next` serves the top ready ticket outside the epic, carrying
// the exhaustion so the pick is announced beside why the epic stopped, never
// as a silent hop (links-next-5sxz).
//
// This outcome is reachable only while the claim is live.
func TestRouteNextServesPastAnExhaustedEpic(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epicA := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic A"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	a1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.1"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID})
	h.transition(a1.ID, model.Start{Assignee: "tester"})
	h.transition(a1.ID, model.Done{})

	epicB := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic B"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	b1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("B.1"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicB.ID})

	rows, details, epics := h.gather()
	standings := claims.Standings{model.LaneOf(a1, &epicA): heldBy(selfAttribution)}

	outcome := routeNext(rows, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, storage.IssueCriteria{})
	served, ok := outcome.(ServedPastExhaustion)
	if !ok {
		t.Fatalf("routeNext = %#v (%T), want ServedPastExhaustion serving epic B's B.1", outcome, outcome)
	}
	if served.Row.ID != b1.ID {
		t.Fatalf("served = %q, want %q", served.Row.ID, b1.ID)
	}
	if served.Lane.Epic() != epicB.ID {
		t.Fatalf("served.Lane.Epic() = %q, want %q — starting the pick claims epic B's lane", served.Lane.Epic(), epicB.ID)
	}
	if len(served.Exhaustion.Epics) != 1 || served.Exhaustion.Epics[0] != epicA.ID {
		t.Fatalf("exhaustion.Epics = %v, want [%q]", served.Exhaustion.Epics, epicA.ID)
	}
	if len(served.Exhaustion.Blocked) != 0 {
		t.Fatalf("exhaustion.Blocked = %v, want none (epic A has nothing queued)", served.Exhaustion.Blocked)
	}

	// Nothing blocks epic A, so there is nothing a new ticket could clear:
	// moving on is the only route, and it is not phrased as an alternative.
	// Every ticket in epic A is done, so this checkout holds nothing unfinished
	// and, as a linked worktree, starts the pick where it is.
	var out strings.Builder
	if _, err := renderNextOutcome(&out, served, details, claimContext{}, false); err != nil {
		t.Fatalf("renderNextOutcome error = %v", err)
	}
	text := out.String()
	if strings.Contains(text, "to stay") {
		t.Fatalf("rendered = %q, want no stay route — nothing blocks epic A", text)
	}
	if !strings.Contains(text, "\nmove on to the top ready ticket outside it: run `lit start "+b1.ID.Raw()) {
		t.Fatalf("rendered = %q, want the move-on route alone on its line, naming %q", text, b1.ID)
	}
}

// With nothing ready outside the exhausted epic either, exhaustion is the
// answer. Nothing blocks epic A here — its lane is merely done — so no route
// stays: a new ticket would have nothing to clear.
func TestRouteNextExhaustionIsTerminalWhenNothingElseIsReady(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epicA := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic A"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	a1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.1"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID})
	h.transition(a1.ID, model.Start{Assignee: "tester"})
	h.transition(a1.ID, model.Done{})

	epicB := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic B"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	b1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("B.1"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicB.ID})

	rows, details, epics := h.gather()
	standings := claims.Standings{
		model.LaneOf(a1, &epicA):                    heldBy(selfAttribution),
		laneOf(t, details, rowByID(t, rows, b1.ID)): heldBy(otherAttribution),
	}

	outcome := routeNext(rows, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, storage.IssueCriteria{})
	exhausted, ok := outcome.(Exhausted)
	if !ok {
		t.Fatalf("routeNext = %#v (%T), want Exhausted — B.1's lane is held elsewhere, so nothing outside epic A is ready", outcome, outcome)
	}
	msg := exhausted.Error()
	if want := "no ready work in epic(s) " + epicA.ID.Raw() + " (1/1 done) — nothing in it is left to do; `lit next` has nothing ready outside it either"; msg != want {
		t.Fatalf("exhausted.Error() = %q, want exactly %q", msg, want)
	}
}

// A held scope whose tickets were all archived or deleted counts 0/0, and
// nothing stops it. Nothing in it was done and nothing is underway, so the
// message claims neither.
func TestExhaustionOfAnEmptiedScopeClaimsNothingWasDone(t *testing.T) {
	t.Parallel()
	exhausted := Exhausted{Epics: []model.ID{"test-epic"}}
	want := "no ready work in epic(s) test-epic (0/0 done) — nothing in it is left to do; `lit next` has nothing ready outside it either"
	if msg := exhausted.Error(); msg != want {
		t.Fatalf("exhausted.Error() = %q, want exactly %q", msg, want)
	}
}

// A blocked epic with nothing ready outside it names the one route left:
// stay, file the ticket that clears the blocker under the epic — spelled with
// the epic's own id — and make the blocker wait on it, since filing alone
// leaves the blocked work waiting on what it waited on.
func TestRouteNextTerminalExhaustionNamesTheStayRouteAgainstABlock(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epicA := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic A"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	a1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.1"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID})
	h.transition(a1.ID, model.Start{Assignee: "tester"})
	h.transition(a1.ID, model.Done{})
	a2 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.2"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID})
	epicX := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic X"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	blocker := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Outside, theirs"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicX.ID})
	h.addDependency(a2.ID, blocker.ID)

	rows, details, epics := h.gather()
	standings := claims.Standings{
		model.LaneOf(a1, &epicA):                         heldBy(selfAttribution),
		laneOf(t, details, rowByID(t, rows, blocker.ID)): heldBy(otherAttribution),
	}

	outcome := routeNext(rows, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, storage.IssueCriteria{})
	exhausted, ok := outcome.(Exhausted)
	if !ok {
		t.Fatalf("routeNext = %#v (%T), want Exhausted — the only row outside epic A is another checkout's", outcome, outcome)
	}
	want := "no ready work in epic(s) " + epicA.ID.Raw() + " (1/2 done) — blocked by " + blocker.ID.Raw() +
		" (on your path but claimed by another checkout right now — `lit show` it names the holder and the work that verifies the claim); `lit next` has nothing ready outside it either" +
		" — to stay, file the ticket that clears a blocker under the epic with `lit new --parent " + epicA.ID.Raw() + " --top`, then make that blocker blocked by it with `lit dep add " + blocker.ID.Raw() + " --blocked-by <new>`"
	if msg := exhausted.Error(); msg != want {
		t.Fatalf("exhausted.Error() = %q, want exactly %q", msg, want)
	}

	// Follow the route as printed. The edge goes through the CLI's own policy
	// boundary, which refuses a blocked-by edge inside one epic, and the next
	// route serves the new ticket from the lane this checkout holds.
	unblocker := followStayRoute(t, h, []string{"--parent", epicA.ID.Raw(), "--top"}, blocker.ID)
	rows, details, epics = h.gather()
	outcome = routeNext(rows, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, storage.IssueCriteria{})
	if served, ok := outcome.(ServedFromClaim); !ok || served.Row.ID != unblocker {
		t.Fatalf("after following the stay route, routeNext = %#v (%T), want ServedFromClaim serving %s", outcome, outcome, unblocker)
	}
}

// followStayRoute runs the two commands the stay route prints — `lit new` with
// the flags it names, then `lit dep add` making the blocker wait on the new
// ticket — through the CLI's own handlers, so a route naming a placement or an
// edge lit refuses or mis-ranks fails here. It returns the new ticket's id.
func followStayRoute(t *testing.T, h readyTestHarness, newFlags []string, blockerID model.ID) model.ID {
	t.Helper()
	var out strings.Builder
	args := append([]string{"--title", "Clears the blocker", "--topic", "next", "--type", "task"}, newFlags...)
	if err := runNew(t, h.ctx, &out, h.ap, args); err != nil {
		t.Fatalf("lit new %v, as the stay route prints it: %v", newFlags, err)
	}
	newID := strings.Fields(out.String())[0]
	if err := runDepAdd(t, h.ctx, io.Discard, h.ap, []string{blockerID.Raw(), "--blocked-by", newID}); err != nil {
		t.Fatalf("lit dep add %s --blocked-by %s, as the stay route prints it: %v", blockerID, newID, err)
	}
	return model.ID(newID)
}

// When the block is declared on the epic itself, every child inherits it — a
// ticket filed under the epic starts out held back too. The stay route still
// files it there, because the edge it prints next is what frees it: an epic's
// blocker never holds back a child it waits on. Both halves are observed, the
// new child held back before the edge and served after it.
func TestRouteNextStayRouteWorksWhenTheEpicItselfIsBlocked(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epicA := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic A"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	a1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.1"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID})
	h.transition(a1.ID, model.Start{Assignee: "tester"})
	h.transition(a1.ID, model.Done{})
	h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.2"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID})
	epicX := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic X"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	blocker := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Blocks the whole epic, theirs"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicX.ID})
	h.addDependency(epicA.ID, blocker.ID)

	rows, details, epics := h.gather()
	standings := claims.Standings{
		model.LaneOf(a1, &epicA):                         heldBy(selfAttribution),
		laneOf(t, details, rowByID(t, rows, blocker.ID)): heldBy(otherAttribution),
	}

	outcome := routeNext(rows, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, storage.IssueCriteria{})
	exhausted, ok := outcome.(Exhausted)
	if !ok {
		t.Fatalf("routeNext = %#v (%T), want Exhausted — the only row outside epic A is another checkout's", outcome, outcome)
	}
	if want := "under the epic with `lit new --parent " + epicA.ID.Raw() + " --top`, then make that blocker blocked by it"; !strings.Contains(exhausted.Error(), want) {
		t.Fatalf("exhausted.Error() = %q, want it to contain %q", exhausted.Error(), want)
	}

	var out strings.Builder
	if err := runNew(t, h.ctx, &out, h.ap, []string{"--title", "Clears the blocker", "--topic", "next", "--type", "task", "--parent", epicA.ID.Raw(), "--top"}); err != nil {
		t.Fatalf("lit new --parent %s --top: %v", epicA.ID, err)
	}
	unblocker := model.ID(strings.Fields(out.String())[0])
	rows, _, _ = h.gather()
	if ClassifyReadiness(rowByID(t, rows, unblocker).Annotations).IsReady() {
		t.Fatalf("%s under blocked epic %s is ready before the edge, want it held back by %s — else the edge below proves nothing", unblocker, epicA.ID, blocker.ID)
	}

	if err := runDepAdd(t, h.ctx, io.Discard, h.ap, []string{blocker.ID.Raw(), "--blocked-by", unblocker.Raw()}); err != nil {
		t.Fatalf("lit dep add %s --blocked-by %s: %v", blocker.ID, unblocker, err)
	}
	rows, details, epics = h.gather()
	outcome = routeNext(rows, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, storage.IssueCriteria{})
	if served, ok := outcome.(ServedFromClaim); !ok || served.Row.ID != unblocker {
		t.Fatalf("after following the stay route, routeNext = %#v (%T), want ServedFromClaim serving %s", outcome, outcome, unblocker)
	}
}

// A dependency inside the epic is never the blocker exhaustion names. lit
// refuses a blocked-by edge between two tickets of one epic, yet one can exist — an
// import writes it, or it predates the rule — and a stay route named against it
// prints a `lit dep add` lit then refuses. Here the sibling is another
// checkout's work, so the epic waits on work underway and no route stays.
func TestRouteNextExhaustionNeverNamesASiblingAsTheBlocker(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epicA := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic A"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	a1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.1"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("a1")})
	h.transition(a1.ID, model.Start{Assignee: "tester"})
	h.transition(a1.ID, model.Done{})
	a2 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.2, theirs"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("a2")})
	a3 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.3"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("a3")})
	h.addDependencyWithinEpic(a3.ID, a2.ID)

	rows, details, epics := h.gather()
	standings := claims.Standings{
		model.LaneOf(a1, &epicA):                    heldBy(selfAttribution),
		laneOf(t, details, rowByID(t, rows, a2.ID)): heldBy(otherAttribution),
	}

	outcome := routeNext(rows, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, storage.IssueCriteria{})
	exhausted, ok := outcome.(Exhausted)
	if !ok {
		t.Fatalf("routeNext = %#v (%T), want Exhausted — A.2 is another checkout's and A.3 waits on it", outcome, outcome)
	}
	if want := "no ready work in epic(s) " + epicA.ID.Raw() + " (1/3 done) — nothing else is queued behind what's already in progress; `lit next` has nothing ready outside it either"; exhausted.Error() != want {
		t.Fatalf("exhausted.Error() = %q, want exactly %q — sibling %s is not a blocker to clear from outside", exhausted.Error(), want, a2.ID)
	}
}

// A sibling that is itself blocked is not named either: it is an open row of
// the epic, so the walk reaches past it to what holds it back, and the stay
// route names that — an edge lit accepts, followed here as printed.
func TestRouteNextExhaustionNamesTheOutsideBlockerBehindASibling(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epicA := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic A"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	a1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.1"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID})
	h.transition(a1.ID, model.Start{Assignee: "tester"})
	h.transition(a1.ID, model.Done{})
	a2 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.2"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("a2")})
	a3 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.3"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("a3")})
	epicX := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic X"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	blocker := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Outside, theirs"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicX.ID})
	h.addDependencyWithinEpic(a3.ID, a2.ID)
	h.addDependency(a2.ID, blocker.ID)

	rows, details, epics := h.gather()
	standings := claims.Standings{
		model.LaneOf(a1, &epicA):                         heldBy(selfAttribution),
		laneOf(t, details, rowByID(t, rows, blocker.ID)): heldBy(otherAttribution),
	}

	outcome := routeNext(rows, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, storage.IssueCriteria{})
	exhausted, ok := outcome.(Exhausted)
	if !ok {
		t.Fatalf("routeNext = %#v (%T), want Exhausted — the only row outside epic A is another checkout's", outcome, outcome)
	}
	want := "no ready work in epic(s) " + epicA.ID.Raw() + " (1/3 done) — blocked by " + blocker.ID.Raw() +
		" (on your path but claimed by another checkout right now — `lit show` it names the holder and the work that verifies the claim); `lit next` has nothing ready outside it either" +
		" — to stay, file the ticket that clears a blocker under the epic with `lit new --parent " + epicA.ID.Raw() + " --top`, then make that blocker blocked by it with `lit dep add " + blocker.ID.Raw() + " --blocked-by <new>`"
	if msg := exhausted.Error(); msg != want {
		t.Fatalf("exhausted.Error() = %q, want exactly %q — naming %s alone, not sibling %s", msg, want, blocker.ID, a2.ID)
	}
	followStayRoute(t, h, []string{"--parent", epicA.ID.Raw(), "--top"}, blocker.ID)
}

// This checkout finished its own lane of epic A while another checkout still
// holds the epic's open lane, so the epic stops for it with work left — but
// none of that work is this checkout's. Routing counts the two apart, and the
// pick past the scope is new work: started here from a linked worktree, sent
// out of the primary clone.
func TestRouteNextCountsTheCheckoutsOwnLanesApartFromItsEpic(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epicA := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic A"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	a1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.1"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("a1")})
	h.transition(a1.ID, model.Start{Assignee: "tester"})
	h.transition(a1.ID, model.Done{})
	a2 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.2, theirs"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("a2")})
	epicB := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic B"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	b1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("B.1"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicB.ID})

	rows, details, epics := h.gather()
	standings := claims.Standings{
		model.LaneOf(a1, &epicA):                    heldBy(selfAttribution),
		laneOf(t, details, rowByID(t, rows, a2.ID)): heldBy(otherAttribution),
	}
	outcome := routeNext(rows, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, storage.IssueCriteria{})
	served, ok := outcome.(ServedPastExhaustion)
	if !ok || served.Row.ID != b1.ID {
		t.Fatalf("routeNext = %#v (%T), want ServedPastExhaustion serving %s", outcome, outcome, b1.ID)
	}
	if got, want := served.Exhaustion.Progress, (claims.Progress{Done: 1, Total: 2}); got != want {
		t.Fatalf("Progress = %+v, want %+v — the epic's every lane", got, want)
	}
	if got, want := served.Exhaustion.OwnProgress, (claims.Progress{Done: 1, Total: 1}); got != want {
		t.Fatalf("OwnProgress = %+v, want %+v — only the lane this checkout holds", got, want)
	}
	for _, tc := range []struct {
		primary bool
		want    startPlace
	}{{false, startHere}, {true, startOffPrimaryClone}} {
		if got := placeFor(outcome, tc.primary); got != tc.want {
			t.Errorf("placeFor(primary=%v) = %v, want %v", tc.primary, got, tc.want)
		}
	}
}

// Under a focus label the pool is the focus path, so an empty pool is not
// "nothing ready outside the epic": ready rows off the path were never asked
// about. They are named, with the way to ask — and our own epic's rows are
// not among them, since steps 1-2b walk those whether focus is on or not.
func TestRouteNextExhaustionNamesReadyRowsTheFocusWithheld(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epicA := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic A"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	a1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.1"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("a1")})
	h.transition(a1.ID, model.Start{Assignee: "tester"})
	h.transition(a1.ID, model.Done{})
	a2 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.2"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("a2")})
	epicX := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic X"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	offPath := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Ready, off the focus path"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicX.ID})

	rows, details, epics := h.gather()
	standings := claims.Standings{
		model.LaneOf(a1, &epicA):                    heldBy(selfAttribution),
		laneOf(t, details, rowByID(t, rows, a2.ID)): heldBy(otherAttribution),
	}
	// No gathered row carries the FocusPath annotation, so an active scope
	// withholds every one of them from the pool.
	focused := focusScope{goals: []model.ID{"test-goal"}}

	outcome := routeNext(rows, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focused, storage.IssueCriteria{})
	exhausted, ok := outcome.(Exhausted)
	if !ok {
		t.Fatalf("routeNext = %#v (%T), want Exhausted — the focus path holds nothing ready", outcome, outcome)
	}
	if len(exhausted.OffPath) != 1 || exhausted.OffPath[0].ID != offPath.ID {
		t.Fatalf("exhausted.OffPath = %+v, want exactly [%s] — %s is epic A's own, walked by steps 1-2b", exhausted.OffPath, offPath.ID, a2.ID)
	}
	msg := exhausted.Error()
	if strings.Contains(msg, "nothing ready outside it either") {
		t.Fatalf("exhausted.Error() = %q, want no claim that nothing outside is ready — %s is, off the focus path", msg, offPath.ID)
	}
	if want := "nothing on the focus path outside it is ready either: " + offPath.ID.Raw() + " (off the focus path this run answered over — `lit next --all` to route over the whole queue)"; !strings.Contains(msg, want) {
		t.Fatalf("exhausted.Error() = %q, want it to contain %q", msg, want)
	}
}

// This checkout finished one ticket of epic A and walked away, its claim on the
// lane expired, and the backlog ranks another epic's leaf first. An expired
// claim is not a claim, so the checkout holds nothing, and `next` routes by
// rank from the global pool — the unclaimed leaf at the top, not the lane this
// checkout once held. The derivation answers Unclaimed for the expired lane
// (claims_test.go pins that), so what this holds is routing's half: given that
// standing, the lane's history buys it nothing. If the expired lane still
// counted as held, it would outrank the entire backlog for as long as the epic
// stayed open, and with one checkout in the repository nothing could ever
// release it.
func TestRouteNextExpiredOwnLaneDoesNotOutrankTheBacklog(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epicB := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic B"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	b1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("B.1"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 1, ParentID: epicB.ID})

	epicA := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic A"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 0})
	a1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.1"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID})
	h.transition(a1.ID, model.Start{Assignee: "tester"})
	h.transition(a1.ID, model.Done{})
	a2 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.2"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID})

	rows, details, epics := h.gather()
	if rows[0].ID != b1.ID {
		t.Fatalf("fixture rank order = %q first, want %q — this test's premise is that the expired lane ranks below the pool's top", rows[0].ID, b1.ID)
	}
	standings := claims.Standings{laneOf(t, details, rowByID(t, rows, a2.ID)): expired}

	outcome := routeNext(rows, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, storage.IssueCriteria{})
	served, ok := outcome.(ServedFromNewLane)
	if !ok {
		t.Fatalf("routeNext = %#v (%T), want ServedFromNewLane — an expired claim of our own holds nothing", outcome, outcome)
	}
	if served.Row.ID != b1.ID {
		t.Fatalf("served = %q, want %q (the backlog's top, never %q from the lane we let expire)", served.Row.ID, b1.ID, a2.ID)
	}
}

// An out-of-lane dependency that gates the claimed lane's blocked ticket is
// offered as on-path — design-docs/work-claims.md, Routing step 1 — and is
// announced as the claim it establishes. It comes back as ServedFromDependency
// and not ServedFromClaim: the dependency is by definition OUTSIDE the claimed
// lane, so starting it claims a second lane, and ServedFromClaim's contract is
// that nothing is claimed and nothing is said. It is not ServedFromNewLane
// either: that type is the global pool's, and sharing it would leave this pick
// rendering the pool's line verbatim.
func TestRouteNextOffersOnPathDependencyAsANewLane(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epicA := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic A"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	a1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.1"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("a1")})
	h.transition(a1.ID, model.Start{Assignee: "tester"})
	h.transition(a1.ID, model.Done{})
	a2 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.2"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("a2")})
	epicX := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic X"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	dep := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("External blocker"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicX.ID})
	h.addDependency(a2.ID, dep.ID)

	rows, details, epics := h.gather()
	standings := claims.Standings{
		model.LaneOf(a1, &epicA):                    heldBy(selfAttribution),
		laneOf(t, details, rowByID(t, rows, a2.ID)): heldBy(selfAttribution),
	}

	outcome := routeNext(rows, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, storage.IssueCriteria{})
	served, ok := outcome.(ServedFromDependency)
	if !ok {
		t.Fatalf("routeNext = %#v (%T), want ServedFromDependency (on-path dependency)", outcome, outcome)
	}
	if served.Row.ID != dep.ID {
		t.Fatalf("served = %q, want %q (the on-path external dependency)", served.Row.ID, dep.ID)
	}
	// The pick is FOR the blocked row, and naming it is the whole point of the
	// outcome: a step-1b pick that cannot say what it unblocks is the bug.
	if served.Gates != a2.ID {
		t.Fatalf("served.Gates = %q, want %q — the pick must name the blocked row it unblocks, not merely be correct about which dependency to serve", served.Gates, a2.ID)
	}
	if want := laneOf(t, details, served.Row); served.Lane != want {
		t.Fatalf("served.Lane = %v, want %v; the pick would claim a lane this checkout does not hold, and it is the dependency's own lane that gets claimed", served.Lane, want)
	}
}

// One dependency can gate several of our own blocked rows, and only one id fits
// in the announcement. Which one is therefore part of the contract, not an
// accident of the walk: the queue-first gated row. The expectation here is read
// OUT OF the gathered queue rather than written in as an id, so the test pins
// the rule and cannot be satisfied by a fixture that happens to order the two
// rows the way the assertion guessed.
func TestOnPathDependencyNamesTheQueueFirstRowItGates(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epicA := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic A"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	a2 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.2"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("a2")})
	a3 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.3"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("a3")})
	epicX := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic X"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	dep := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("External blocker"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicX.ID})
	h.addDependency(a2.ID, dep.ID)
	h.addDependency(a3.ID, dep.ID)

	rows, details, epics := h.gather()
	standings := claims.Standings{
		laneOf(t, details, rowByID(t, rows, a2.ID)): heldBy(selfAttribution),
		laneOf(t, details, rowByID(t, rows, a3.ID)): heldBy(selfAttribution),
	}

	// The rule's own subject, rendered from the queue: the first of the two
	// gated rows in gather order.
	var queueFirst model.ID
	for _, row := range rows {
		if row.ID == a2.ID || row.ID == a3.ID {
			queueFirst = row.ID
			break
		}
	}
	if queueFirst == "" {
		t.Fatalf("neither %s nor %s is in the gathered queue; the fixture does not exercise the rule", a2.ID, a3.ID)
	}

	outcome := routeNext(rows, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, storage.IssueCriteria{})
	served, ok := outcome.(ServedFromDependency)
	if !ok {
		t.Fatalf("routeNext = %#v (%T), want ServedFromDependency (one dependency gating two of our rows)", outcome, outcome)
	}
	if served.Row.ID != dep.ID {
		t.Fatalf("served = %q, want %q (the shared external dependency)", served.Row.ID, dep.ID)
	}
	if served.Gates != queueFirst {
		t.Fatalf("served.Gates = %q, want %q — a dependency gating several of our rows names the queue-first one, so the announcement is deterministic across runs", served.Gates, queueFirst)
	}
}

// links-claims-1b0p acceptance 5 (finding N8), which involves no staleness at
// all: a checkout holding a FRESH claim, whose lane's only member is the
// in_progress ticket it is working, is handed that ticket back. It must not
// get the Exhausted diagnostic, and it must not hop.
//
// This is the promise `lit quickstart work` makes in writing — "a fresh
// session here routes back to it automatically".
func TestRouteNextResumesOwnInFlightTicket(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epicA := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic A"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	a1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.1"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID})
	h.transition(a1.ID, model.Start{Assignee: "tester"})

	epicB := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic B"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("B.1"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicB.ID})

	rows, details, epics := h.gather()
	standings := claims.Standings{laneOf(t, details, rowByID(t, rows, a1.ID)): heldBy(selfAttribution)}

	outcome := routeNext(rows, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, storage.IssueCriteria{})
	resumed, ok := outcome.(ResumedOwnWork)
	if !ok {
		t.Fatalf("routeNext = %#v (%T), want ResumedOwnWork (the ticket this checkout is on)", outcome, outcome)
	}
	if resumed.Row.ID != a1.ID {
		t.Fatalf("resumed = %q, want %q", resumed.Row.ID, a1.ID)
	}
}

// An orphan of our own in a lane whose claim has expired is not handed back as
// ours to resume. The claim is gone, so the lane is nobody's, and the orphan is
// what it would be in any other lane: abandoned work in flight, offered from
// the global pool by rank. The ticket in flight is still served — it ranks
// first here — but from the pool, never as a resumption of a lane this checkout
// no longer holds.
func TestRouteNextServesOwnOrphanFromAnExpiredLane(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epicA := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic A"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	a1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.1"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID})
	h.transition(a1.ID, model.Start{Assignee: "tester"})

	epicB := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic B"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	b1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("B.1"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicB.ID})

	rows, details, epics := h.gather()
	orphan(t, rows, a1.ID)
	standings := claims.Standings{laneOf(t, details, rowByID(t, rows, a1.ID)): expired}

	outcome := routeNext(rows, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, storage.IssueCriteria{})
	if _, resumed := outcome.(ResumedOwnWork); resumed {
		t.Fatalf("routeNext = %#v, want a pick from the pool — an expired claim holds nothing to resume", outcome)
	}
	served, ok := outcome.(ServedFromNewLane)
	if !ok {
		t.Fatalf("routeNext = %#v (%T), want ServedFromNewLane (%q served by rank; %q ranks below it)", outcome, outcome, a1.ID, b1.ID)
	}
	if served.Row.ID != a1.ID {
		t.Fatalf("served = %q, want %q (the orphan ranks first, so rank serves it)", served.Row.ID, a1.ID)
	}
}

// links-claims-1b0p acceptance 3: the orphan is the only work in a lane
// another checkout let expire, and it is offered to a bare `lit next` here.
// Two facts make this reachable together — an expired foreign claim is no
// hold, and an in_progress row is servable at all — and either alone leaves
// the pick unreachable.
func TestRouteNextServesOrphanInAnExpiredForeignLane(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epicB := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic B"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	b1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("B.1"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicB.ID})
	h.transition(b1.ID, model.Start{Assignee: "other"})

	epicC := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic C"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	c1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("C.1"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicC.ID})

	rows, details, epics := h.gather()
	orphan(t, rows, b1.ID)
	standings := claims.Standings{laneOf(t, details, rowByID(t, rows, b1.ID)): expired}

	outcome := routeNext(rows, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, storage.IssueCriteria{})
	served, ok := outcome.(ServedFromNewLane)
	if !ok {
		t.Fatalf("routeNext = %#v (%T), want ServedFromNewLane (the abandoned row in the expired lane)", outcome, outcome)
	}
	if served.Row.ID != b1.ID {
		t.Fatalf("served = %q, want %q (the orphan outranks unclaimed %q)", served.Row.ID, b1.ID, c1.ID)
	}
}

// The other half of the same rule: an in_progress row in a lane another
// checkout holds is somebody's work in flight, and it is left alone whether or
// not the orphan clock has reached it. A lane nobody holds is proof on its own
// that an in-flight row is takeable
// (TestRouteNextServesUnorphanedInFlightRowInAnUnheldLane), so the live hold is
// the case where "leave it" holds.
func TestRouteNextLeavesUnabandonedInFlightWorkAlone(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epicB := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic B"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	b1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("B.1"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicB.ID})
	h.transition(b1.ID, model.Start{Assignee: "other"})

	epicC := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic C"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	c1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("C.1"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicC.ID})

	rows, details, epics := h.gather()
	standings := claims.Standings{laneOf(t, details, rowByID(t, rows, b1.ID)): heldBy(otherAttribution)}

	outcome := routeNext(rows, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, storage.IssueCriteria{})
	served, ok := outcome.(ServedFromNewLane)
	if !ok {
		t.Fatalf("routeNext = %#v (%T), want ServedFromNewLane", outcome, outcome)
	}
	if served.Row.ID != c1.ID {
		t.Fatalf("served = %q, want %q (B.1 is in flight in a lane held fresh — leave it)", served.Row.ID, c1.ID)
	}
}

// onlyBugs is the filter `lit next --type bug` hands routing.
func onlyBugs(t *testing.T) storage.IssueCriteria {
	t.Helper()
	asked, err := workableFilter{IssueTypes: []model.IssueType{model.TypeBug}}.criteria()
	if err != nil {
		t.Fatalf("criteria error = %v", err)
	}
	return asked
}

// The checkout holds a fresh claim on a lane whose only ticket is a task, and
// asks for bugs. Its epic is not exhausted — the filter left its next ticket
// out — so the bug elsewhere is served beneath the ticket it hid, and nothing
// calls the epic out of work.
func TestRouteNextNamesTheTicketAFilterHidFromTheHeldScope(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epicA := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic A"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	a1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.1"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID})

	epicB := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic B"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	b1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("B.1"), Lane: storage.SharedLane, Topic: "next", IssueType: "bug", Priority: 0, ParentID: epicB.ID})

	rows, details, epics := h.gather()
	standings := claims.Standings{model.LaneOf(a1, &epicA): heldBy(selfAttribution)}

	outcome := routeNext(rows, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, onlyBugs(t))
	served, ok := outcome.(ServedPastNarrowing)
	if !ok {
		t.Fatalf("routeNext = %#v (%T), want ServedPastNarrowing (epic B's bug, beneath the task the filter hid)", outcome, outcome)
	}
	if served.Row.ID != b1.ID || served.Narrowing.Hidden.ID != a1.ID {
		t.Fatalf("served %q past hidden %q, want %q past %q", served.Row.ID, served.Narrowing.Hidden.ID, b1.ID, a1.ID)
	}
}

// With nothing the filter selects ready anywhere, the answer is the hidden
// ticket alone — still not an exhausted epic.
func TestRouteNextNarrowedWhenNothingTheFilterSelectsIsReady(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epicA := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic A"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	a1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.1"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID})

	rows, details, epics := h.gather()
	standings := claims.Standings{model.LaneOf(a1, &epicA): heldBy(selfAttribution)}

	outcome := routeNext(rows, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, onlyBugs(t))
	narrowed, ok := outcome.(Narrowed)
	if !ok {
		t.Fatalf("routeNext = %#v (%T), want Narrowed naming %q", outcome, outcome, a1.ID)
	}
	if narrowed.Hidden.ID != a1.ID {
		t.Fatalf("hidden = %q, want %q", narrowed.Hidden.ID, a1.ID)
	}
}

// A scope whose work is genuinely stuck is exhausted under a filter too, and
// its blocker is classified from the whole queue: the task blocking it is held
// by another checkout, which the filter does not make "outside this view".
func TestRouteNextStillReportsAnExhaustedScopeUnderAFilter(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epicA := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic A"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	a1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.1"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID})
	epicD := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic D"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	dep := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Their task"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicD.ID})
	h.addDependency(a1.ID, dep.ID)
	epicB := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic B"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	b1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("B.1"), Lane: storage.SharedLane, Topic: "next", IssueType: "bug", Priority: 0, ParentID: epicB.ID})

	rows, details, epics := h.gather()
	standings := claims.Standings{
		model.LaneOf(a1, &epicA):                     heldBy(selfAttribution),
		laneOf(t, details, rowByID(t, rows, dep.ID)): heldBy(otherAttribution),
	}

	outcome := routeNext(rows, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, onlyBugs(t))
	served, ok := outcome.(ServedPastExhaustion)
	if !ok {
		t.Fatalf("routeNext = %#v (%T), want ServedPastExhaustion — nothing in epic A is reachable, filter or not", outcome, outcome)
	}
	if served.Row.ID != b1.ID {
		t.Fatalf("served = %q, want %q", served.Row.ID, b1.ID)
	}
	if len(served.Exhaustion.Blocked) != 1 || served.Exhaustion.Blocked[0].ID != dep.ID || readingOf(t, served.Exhaustion.Blocked[0]).Kind != reachHeldFresh {
		t.Fatalf("blocked = %#v, want %q held fresh", served.Exhaustion.Blocked, dep.ID)
	}
}

// A scope that really is stuck, under a filter that also hides the only ready
// ticket outside it: the epic is exhausted, and what lies outside is the task
// the filter left out — not "nothing ready outside it". The control drops that
// task, and the same run then truly has nothing ready outside the epic.
func TestRouteNextExhaustedNamesThePoolTicketAFilterHid(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		readyTask  bool
		wantHidden bool
	}{
		{name: "the filter hid the pool's ready task", readyTask: true, wantHidden: true},
		{name: "nothing ready outside the epic at all", readyTask: false, wantHidden: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newReadyTestHarness(t)
			epicA := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic A"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
			a1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.1"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID})
			epicD := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic D"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
			dep := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Their task"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicD.ID})
			h.addDependency(a1.ID, dep.ID)
			var b1 model.Issue
			if tc.readyTask {
				epicB := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic B"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
				b1 = h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("B.1"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicB.ID})
			}

			rows, details, epics := h.gather()
			standings := claims.Standings{
				model.LaneOf(a1, &epicA):                     heldBy(selfAttribution),
				laneOf(t, details, rowByID(t, rows, dep.ID)): heldBy(otherAttribution),
			}

			outcome := routeNext(rows, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, onlyBugs(t))
			exhausted, ok := outcome.(Exhausted)
			if !ok {
				t.Fatalf("routeNext = %#v (%T), want Exhausted — nothing the filter selects is ready anywhere", outcome, outcome)
			}
			msg := exhausted.Error()
			if !tc.wantHidden {
				if exhausted.Narrowing != nil || !strings.Contains(msg, "`lit next` has nothing ready outside it either") {
					t.Fatalf("narrowing = %#v, message %q; want none, and nothing ready outside the epic", exhausted.Narrowing, msg)
				}
				return
			}
			if exhausted.Narrowing == nil || exhausted.Narrowing.Hidden.ID != b1.ID {
				t.Fatalf("narrowing = %#v, want %q hidden by the filter", exhausted.Narrowing, b1.ID)
			}
			if strings.Contains(msg, "nothing ready outside it either") {
				t.Fatalf("message %q says nothing is ready outside the epic, but %s is", msg, b1.ID)
			}
			if want := "`lit next` without --type, --status, --labels or --assignee hands you " + b1.ID.Raw() + ", which this run's filter leaves out"; !strings.Contains(msg, want) {
				t.Fatalf("message %q, want it to contain %q", msg, want)
			}
		})
	}
}

// The diagnostics answer the run's question, so under a filter they name only
// rows it selects. Off the focus path lie a ready bug and a ready task; asked
// for bugs, the exhausted epic names the bug and not the task.
func TestRouteNextExhaustionUnderAFilterNamesOnlyWithheldRowsItSelects(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epicA := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic A"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	a1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.1"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("a1")})
	h.transition(a1.ID, model.Start{Assignee: "tester"})
	h.transition(a1.ID, model.Done{})
	a2 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.2"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("a2")})
	epicX := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic X"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	offBug := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Bug off the path"), Topic: "next", IssueType: "bug", Priority: 0, ParentID: epicX.ID, Lane: storage.MustParseLane("bug")})
	h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Task off the path"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicX.ID, Lane: storage.MustParseLane("task")})

	rows, details, epics := h.gather()
	standings := claims.Standings{
		model.LaneOf(a1, &epicA):                    heldBy(selfAttribution),
		laneOf(t, details, rowByID(t, rows, a2.ID)): heldBy(otherAttribution),
	}
	focused := focusScope{goals: []model.ID{"test-goal"}}

	outcome := routeNext(rows, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focused, onlyBugs(t))
	exhausted, ok := outcome.(Exhausted)
	if !ok {
		t.Fatalf("routeNext = %#v (%T), want Exhausted — the focus path holds nothing ready", outcome, outcome)
	}
	if len(exhausted.OffPath) != 1 || exhausted.OffPath[0].ID != offBug.ID {
		t.Fatalf("exhausted.OffPath = %v, want exactly [%s] — the task off the path is not what this run asked for", exhausted.OffPath.ids(), offBug.ID)
	}
}

// With nothing ready anywhere, NoWork under a filter names the rows it walked
// past that the filter selects: the bug another checkout holds, not the task.
func TestRouteNextNoWorkUnderAFilterNamesOnlyRowsItSelects(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epic := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	bug := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Their bug"), Topic: "next", IssueType: "bug", Priority: 0, ParentID: epic.ID, Lane: storage.MustParseLane("bug")})
	task := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Their task"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epic.ID, Lane: storage.MustParseLane("task")})

	rows, details, epics := h.gather()
	standings := claims.Standings{
		laneOf(t, details, rowByID(t, rows, bug.ID)):  heldBy(otherAttribution),
		laneOf(t, details, rowByID(t, rows, task.ID)): heldBy(otherAttribution),
	}

	outcome := routeNext(rows, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, onlyBugs(t))
	noWork, ok := outcome.(NoWork)
	if !ok {
		t.Fatalf("routeNext = %#v (%T), want NoWork — nothing is ready, filter or not", outcome, outcome)
	}
	if len(noWork.Unreachable) != 1 || noWork.Unreachable[0].ID != bug.ID {
		t.Fatalf("unreachable = %+v, want exactly [%s] — the task is not what this run asked for", noWork.Unreachable, bug.ID)
	}
}

// A checkout holding no lane, asking for bugs in a backlog whose one ready
// ticket is a task: the filter emptied the pool, not the backlog, so the answer
// is Narrowed naming the task. The control adds a ready bug, which is served.
func TestRouteNextNarrowedForACheckoutHoldingNoLane(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epic := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	task := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Task"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epic.ID, Lane: storage.MustParseLane("task")})

	rows, details, epics := h.gather()
	outcome := routeNext(rows, details, epics, claims.Standings{}, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, onlyBugs(t))
	narrowed, ok := outcome.(Narrowed)
	if !ok || narrowed.Hidden.ID != task.ID {
		t.Fatalf("routeNext = %#v (%T), want Narrowed naming %q", outcome, outcome, task.ID)
	}

	bug := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Bug"), Topic: "next", IssueType: "bug", Priority: 0, ParentID: epic.ID, Lane: storage.MustParseLane("bug")})
	rows, details, epics = h.gather()
	outcome = routeNext(rows, details, epics, claims.Standings{}, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, onlyBugs(t))
	if served, ok := outcome.(ServedFromNewLane); !ok || served.Row.ID != bug.ID {
		t.Fatalf("routeNext = %#v (%T), want ServedFromNewLane serving %q", outcome, outcome, bug.ID)
	}
}

// The filter narrows what is served, never what the walks read: a bug of ours
// waits on a task, which waits on a ready bug. Under --type bug the task is
// not servable, but the walk still goes through it to the bug it waits on.
func TestRouteNextFindsADependencyThroughATicketTheFilterHides(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epicA := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic A"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	a1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.1"), Lane: storage.SharedLane, Topic: "next", IssueType: "bug", Priority: 0, ParentID: epicA.ID})
	epicX := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic X"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	between := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("The task between"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicX.ID})
	epicY := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic Y"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	upstream := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("The bug upstream"), Lane: storage.SharedLane, Topic: "next", IssueType: "bug", Priority: 0, ParentID: epicY.ID})
	h.addDependency(a1.ID, between.ID)
	h.addDependency(between.ID, upstream.ID)

	rows, details, epics := h.gather()
	standings := claims.Standings{model.LaneOf(a1, &epicA): heldBy(selfAttribution)}

	outcome := routeNext(rows, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, onlyBugs(t))
	served, ok := outcome.(ServedFromDependency)
	if !ok {
		t.Fatalf("routeNext = %#v (%T), want ServedFromDependency (%q, through %q)", outcome, outcome, upstream.ID, between.ID)
	}
	if served.Row.ID != upstream.ID || served.Gates != a1.ID || len(served.Via) != 1 || served.Via[0].Prerequisite != between.ID {
		t.Fatalf("served %q gating %q via %v, want %q gating %q via %q", served.Row.ID, served.Gates, served.Via, upstream.ID, a1.ID, between.ID)
	}
}

// An epic blocker is cleared by any ticket under it, so when the filter leaves
// out the first of them, the next one it selects is still work toward the
// blocker and is served as such.
func TestRouteNextServesTheTicketUnderAnEpicBlockerThatTheFilterSelects(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epicA := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic A"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	a1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.1"), Lane: storage.SharedLane, Topic: "next", IssueType: "bug", Priority: 0, ParentID: epicA.ID})
	epicE := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic E"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("E's task"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicE.ID, Lane: storage.MustParseLane("task")})
	eBug := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("E's bug"), Topic: "next", IssueType: "bug", Priority: 0, ParentID: epicE.ID, Lane: storage.MustParseLane("bug")})
	h.addDependency(a1.ID, epicE.ID)

	rows, details, epics := h.gather()
	standings := claims.Standings{model.LaneOf(a1, &epicA): heldBy(selfAttribution)}

	outcome := routeNext(rows, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, onlyBugs(t))
	served, ok := outcome.(ServedFromDependency)
	if !ok {
		t.Fatalf("routeNext = %#v (%T), want ServedFromDependency serving %q", outcome, outcome, eBug.ID)
	}
	if served.Row.ID != eBug.ID || served.Blocker != epicE.ID {
		t.Fatalf("served %q under blocker %q, want %q under %q", served.Row.ID, served.Blocker, eBug.ID, epicE.ID)
	}
}

// A gating dependency sitting in a lane another checkout holds fresh is one
// `lit start` refuses, so offering it would have `next` recommend what `start`
// blocks. It is routed around like any other fresh foreign hold, and
// exhaustion still names it rather than going quiet about why there is nothing
// to do.
// [LAW:no-silent-failure]
func TestRouteNextRoutesAroundOnPathDependencyHeldFresh(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epicA := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic A"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	a1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.1"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("a1")})
	h.transition(a1.ID, model.Start{Assignee: "tester"})
	h.transition(a1.ID, model.Done{})
	a2 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.2"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("a2")})
	epicX := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic X"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	dep := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("External blocker"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicX.ID})
	h.addDependency(a2.ID, dep.ID)

	rows, details, epics := h.gather()
	standings := claims.Standings{
		model.LaneOf(a1, &epicA):                     heldBy(selfAttribution),
		laneOf(t, details, rowByID(t, rows, a2.ID)):  heldBy(selfAttribution),
		laneOf(t, details, rowByID(t, rows, dep.ID)): heldBy(otherAttribution),
	}

	outcome := routeNext(rows, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, storage.IssueCriteria{})
	exhausted, ok := outcome.(Exhausted)
	if !ok {
		t.Fatalf("routeNext = %#v (%T), want Exhausted — the on-path dependency's lane is held fresh elsewhere, so `next` must not offer what `start` would refuse", outcome, outcome)
	}
	named := false
	for _, blocked := range exhausted.Blocked {
		if blocked.ID != dep.ID {
			continue
		}
		named = true
		if readingOf(t, blocked).Kind != reachHeldFresh {
			t.Fatalf("blocked dependency %q classified %v, want reachHeldFresh — another checkout holds its lane fresh", dep.ID, readingOf(t, blocked).Kind)
		}
	}
	if !named {
		t.Fatalf("exhausted.Blocked = %v, want it to name %q — routing around the dependency must not hide it", exhausted.Blocked, dep.ID)
	}
	// The diagnostic must not undo the routing decision one line later: `lit
	// start` on this dependency hits the fresh-takeover gate, so telling the
	// agent to start it is N2 in the message instead of the pick.
	msg := exhausted.Error()
	if !strings.Contains(msg, dep.ID.Raw()) {
		t.Fatalf("exhausted.Error() = %q, want it to name the blocker %q", msg, dep.ID)
	}
	if !strings.Contains(msg, "claimed by another checkout") {
		t.Fatalf("exhausted.Error() = %q, want it to name %q as held elsewhere rather than as work to pick up", msg, dep.ID)
	}
	if strings.Contains(msg, "`lit start` it") {
		t.Fatalf("exhausted.Error() = %q, want no instruction to start %q — `lit start` would hit the fresh-takeover gate", msg, dep.ID)
	}
}

// Whether a hidden ticket is inside the scope does not depend on which chain
// reaches it first. Here our higher-ranked row's chain reaches it through an
// outside blocker's dependency edge, which says nothing of its lane, before our
// other row's lane says it is ours: it is still never named as a blocker, and
// the outside blocker, which clears when our own ticket does, draws no route
// to stay.
func TestExhaustionPlacesAHiddenLaneMateWhicheverChainReachesItFirst(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epicA := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic A"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	first := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Ranked first"), Topic: "next", IssueType: "bug", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("x")})
	hidden := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Earlier in lane l"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("l")})
	later := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Later in lane l"), Topic: "next", IssueType: "bug", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("l")})
	epicX := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic X"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	outside := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Outside blocker"), Lane: storage.SharedLane, Topic: "next", IssueType: "bug", Priority: 0, ParentID: epicX.ID})
	h.addDependency(first.ID, outside.ID)
	h.addDependency(outside.ID, hidden.ID)

	rows, details, epics := h.gather()
	standings := claims.Standings{
		laneOf(t, details, rowByID(t, rows, first.ID)): heldBy(selfAttribution),
		laneOf(t, details, rowByID(t, rows, later.ID)): heldBy(selfAttribution),
	}
	var inView []annotation.AnnotatedIssue
	for _, row := range rows {
		if row.ID != hidden.ID {
			inView = append(inView, row)
		}
	}

	exhausted, ok := routeNext(inView, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, storage.IssueCriteria{}).(Exhausted)
	if !ok {
		t.Fatal("routeNext did not answer Exhausted — every row in view waits on other work")
	}
	if len(exhausted.Blocked) != 1 || exhausted.Blocked[0].ID != outside.ID || readingOf(t, exhausted.Blocked[0]).Kind != reachNotReady {
		t.Fatalf("exhausted.Blocked = %+v, want only %s, not ready — %s sits in our lane l", exhausted.Blocked, outside.ID, hidden.ID)
	}
	if msg := exhausted.Error(); strings.Contains(msg, "to stay, file") {
		t.Fatalf("exhausted.Error() = %q, want no route to stay — %s clears when our own %s does", msg, outside.ID, hidden.ID)
	}
}

// An epic blocking us is reported by the ticket under it that something here
// can move. One of its tickets is held by a label on itself, another waits on
// an outside event — through an external ticket it depends on, or by carrying
// the external label itself: the epic reads as held by itself, through the
// first. It closes only when both do, and the second waits on that event
// whatever is filed here, so no route to stay is offered against the epic.
func TestExhaustionReportsAnEpicBlockerByItsTicketHeldByItself(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// waitOutside makes E.1 wait on an outside event.
		waitOutside func(h readyTestHarness, waits model.Issue)
	}{
		{name: "through an external ticket", waitOutside: func(h readyTestHarness, waits model.Issue) {
			epicU := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic U"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
			upstream := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Upstream release"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicU.ID, Labels: []string{annotation.ExternalLabel}})
			h.addDependency(waits.ID, upstream.ID)
		}},
		{name: "by its own external label", waitOutside: func(h readyTestHarness, waits model.Issue) {
			h.setLabels(waits.ID, annotation.ExternalLabel)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newReadyTestHarness(t)
			epicA := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic A"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
			ours := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.1"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("a")})
			epicE := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic E"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
			waits := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("E.1 waits"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicE.ID, Lane: storage.MustParseLane("e1")})
			held := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("E.2 needs design"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicE.ID, Lane: storage.MustParseLane("e2"), Labels: []string{annotation.NeedsDesignLabel}})
			h.addDependency(ours.ID, epicE.ID)
			tc.waitOutside(h, waits)

			rows, details, epics := h.gather()
			standings := claims.Standings{laneOf(t, details, rowByID(t, rows, ours.ID)): heldBy(selfAttribution)}

			exhausted, ok := routeNext(rows, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, storage.IssueCriteria{}).(Exhausted)
			if !ok {
				t.Fatal("routeNext did not answer Exhausted — nothing on the path is takeable")
			}
			if got := readingOf(t, exhausted.Blocked[0]); got.ID != epicE.ID || got.Row.ID != held.ID || got.Kind != reachHeldByItself {
				t.Fatalf("exhausted.Blocked[0] = {%s via %s, %v}, want {%s via %s, held by itself}", got.ID, got.Row.ID, got.Kind, epicE.ID, held.ID)
			}
			if msg := exhausted.Error(); strings.Contains(msg, "to stay") {
				t.Fatalf("exhausted.Error() = %q, want no route to stay — %s closes only when %s does, which waits on an outside event", msg, epicE.ID, waits.ID)
			}
		})
	}
}

// Blockers are named in the order the walk reached them, which is the rank of
// the rows they gate, whether or not the run could see them. Here the
// higher-ranked row waits on a blocker out of view and the lower-ranked one on
// a blocker another checkout holds: both are clearable, and the route to stay
// offers the out-of-view one first. Gathering the out-of-view blocker last
// would push it past the cap on a busy scope, out of the agent's sight.
func TestExhaustionNamesBlockersInWalkOrderWhetherOrNotInView(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epicA := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic A"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	a2 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.2"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("a2")})
	a3 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.3"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("a3")})
	epicX := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic X"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	gone := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Out of view"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicX.ID, Lane: storage.MustParseLane("gone")})
	theirs := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Theirs"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicX.ID, Lane: storage.MustParseLane("theirs")})

	// The out-of-view blocker gates whichever of ours the queue ranks first.
	rows, _, _ := h.gather()
	first, second := a2, a3
	if slices.IndexFunc(rows, func(r annotation.AnnotatedIssue) bool { return r.ID == a3.ID }) < slices.IndexFunc(rows, func(r annotation.AnnotatedIssue) bool { return r.ID == a2.ID }) {
		first, second = a3, a2
	}
	h.addDependency(first.ID, gone.ID)
	h.addDependency(second.ID, theirs.ID)

	rows, details, epics := h.gather()
	standings := claims.Standings{
		laneOf(t, details, rowByID(t, rows, a2.ID)):     heldBy(selfAttribution),
		laneOf(t, details, rowByID(t, rows, a3.ID)):     heldBy(selfAttribution),
		laneOf(t, details, rowByID(t, rows, theirs.ID)): heldBy(otherAttribution),
	}
	var inView []annotation.AnnotatedIssue
	for _, row := range rows {
		if row.ID != gone.ID {
			inView = append(inView, row)
		}
	}

	outcome := routeNext(inView, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, storage.IssueCriteria{})
	exhausted, ok := outcome.(Exhausted)
	if !ok {
		t.Fatalf("routeNext = %#v (%T), want Exhausted — one blocker is out of view and the other is held elsewhere", outcome, outcome)
	}
	var named []model.ID
	for _, blocked := range exhausted.Blocked {
		named = append(named, blocked.ID)
	}
	if want := []model.ID{gone.ID, theirs.ID}; !slices.Equal(named, want) {
		t.Fatalf("exhausted.Blocked = %v, want %v — the walk reached %s first, through %s", named, want, gone.ID, first.ID)
	}
	if want := fmt.Sprintf("`lit dep add %s --blocked-by <new>` or `lit dep add %s --blocked-by <new>`", gone.ID, theirs.ID); !strings.Contains(exhausted.Error(), want) {
		t.Fatalf("exhausted.Error() = %q, want the route to stay to offer %q", exhausted.Error(), want)
	}
}

// A row of ours waiting behind an earlier ticket of its own lane waits on our
// own work, even when a filter keeps that ticket out of view: its lane is the
// row's own, so it is inside the scope and never a blocker to clear from
// outside. Collected, it would draw a route to stay that files a ticket in our
// epic and asks for a blocked-by edge lit refuses between two of its tickets.
func TestExhaustionNeverNamesAnEarlierLaneMateOutOfViewAsABlocker(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epicA := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic A"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	earlier := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Earlier in our lane"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("ours")})
	later := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Later in our lane"), Topic: "next", IssueType: "bug", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("ours")})

	rows, details, epics := h.gather()
	standings := claims.Standings{
		laneOf(t, details, rowByID(t, rows, later.ID)): heldBy(selfAttribution),
	}
	// The narrowed gather `lit next --type bug` makes: the earlier ticket is
	// open and ready, and simply not in this run's rows.
	var inView []annotation.AnnotatedIssue
	for _, row := range rows {
		if row.ID != earlier.ID {
			inView = append(inView, row)
		}
	}

	outcome := routeNext(inView, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, storage.IssueCriteria{})
	exhausted, ok := outcome.(Exhausted)
	if !ok {
		t.Fatalf("routeNext = %#v (%T), want Exhausted — the only row in view waits on our own lane", outcome, outcome)
	}
	for _, blocked := range exhausted.Blocked {
		if blocked.ID == earlier.ID {
			t.Fatalf("exhausted.Blocked = %+v, want no %s — it is the earlier ticket of our own lane", exhausted.Blocked, earlier.ID)
		}
	}
	if msg := exhausted.Error(); strings.Contains(msg, "to stay, file") {
		t.Fatalf("exhausted.Error() = %q, want no route to stay — nothing outside the scope blocks it", msg)
	}
}

// A blocker this run cannot see. gatherWorkableAnnotated narrows rows by
// --type/--labels/--assignee and to leaves, while the OpenDependency
// annotation comes from the store, so `lit next --type bug` can be gated by a
// task it never gathered. The diagnostic then knows the id and nothing else,
// and saying anything about its standing would be invention.
func TestExhaustionNamesABlockerOutsideThisViewAsSuch(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epicA := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic A"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	a1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.1"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("a1")})
	h.transition(a1.ID, model.Start{Assignee: "tester"})
	h.transition(a1.ID, model.Done{})
	a2 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.2"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("a2")})
	epicX := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic X"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	dep := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("External blocker"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicX.ID})
	h.addDependency(a2.ID, dep.ID)

	rows, details, epics := h.gather()
	standings := claims.Standings{
		model.LaneOf(a1, &epicA):                    heldBy(selfAttribution),
		laneOf(t, details, rowByID(t, rows, a2.ID)): heldBy(selfAttribution),
	}
	// The narrowed gather: the dependency is unclaimed and ready, and simply
	// not in this run's rows.
	var inView []annotation.AnnotatedIssue
	for _, row := range rows {
		if row.ID == dep.ID {
			continue
		}
		inView = append(inView, row)
	}

	outcome := routeNext(inView, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, storage.IssueCriteria{})
	exhausted, ok := outcome.(Exhausted)
	if !ok {
		t.Fatalf("routeNext = %#v (%T), want Exhausted — the gating dependency is not in view, so nothing here is startable", outcome, outcome)
	}
	named := false
	for _, blocked := range exhausted.Blocked {
		if blocked.ID != dep.ID {
			continue
		}
		named = true
		if blocked.Best != nil {
			t.Fatalf("blocked dependency %q read through %q as %v, want it out of view — it is absent from the gathered rows", dep.ID, blocked.Best.Row.ID, blocked.Best.Kind)
		}
	}
	if !named {
		t.Fatalf("exhausted.Blocked = %v, want it to name %q", exhausted.Blocked, dep.ID)
	}
	msg := exhausted.Error()
	if !strings.Contains(msg, "outside this view") {
		t.Fatalf("exhausted.Error() = %q, want %q named as outside this view", msg, dep.ID)
	}
	if strings.Contains(msg, "claimed by another checkout") {
		t.Fatalf("exhausted.Error() = %q, want no claim about who holds %q — this run never gathered it", msg, dep.ID)
	}
	if strings.Contains(msg, "`lit start` it") {
		t.Fatalf("exhausted.Error() = %q, want no instruction to start %q", msg, dep.ID)
	}
}

// A blocker nobody holds, blocked by a further dependency of its own whose lane
// another checkout holds: a chain with nothing takeable anywhere along it. The
// walk descends to the further dependency and offers nothing, so the diagnostic
// is the whole answer, and it names each link by its own reach — the blocker as
// not startable, never as held, since its lane is unclaimed, and the further
// dependency as held. That end is held, not awaiting an outside event, so the
// route to stay is still offered against it.
func TestExhaustionNamesEachLinkOfAStuckChainByItsOwnReach(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epicA := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic A"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	a1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.1"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("a1")})
	h.transition(a1.ID, model.Start{Assignee: "tester"})
	h.transition(a1.ID, model.Done{})
	a2 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.2"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("a2")})
	epicX := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic X"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	dep := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("External blocker"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicX.ID, Lane: storage.MustParseLane("dep")})
	deeper := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Blocker's blocker"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicX.ID, Lane: storage.MustParseLane("deeper")})
	h.addDependency(a2.ID, dep.ID)
	h.addDependencyWithinEpic(dep.ID, deeper.ID)

	rows, details, epics := h.gather()
	standings := claims.Standings{
		model.LaneOf(a1, &epicA):                        heldBy(selfAttribution),
		laneOf(t, details, rowByID(t, rows, a2.ID)):     heldBy(selfAttribution),
		laneOf(t, details, rowByID(t, rows, deeper.ID)): heldBy(otherAttribution),
	}

	outcome := routeNext(rows, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, storage.IssueCriteria{})
	exhausted, ok := outcome.(Exhausted)
	if !ok {
		t.Fatalf("routeNext = %#v (%T), want Exhausted — the on-path dependency is itself blocked", outcome, outcome)
	}
	named := false
	for _, blocked := range exhausted.Blocked {
		if blocked.ID != dep.ID {
			continue
		}
		named = true
		if readingOf(t, blocked).Kind != reachNotReady {
			t.Fatalf("blocked dependency %q classified %v, want reachNotReady — nobody holds its lane; it is blocked by %q", dep.ID, readingOf(t, blocked).Kind, deeper.ID)
		}
	}
	if !named {
		t.Fatalf("exhausted.Blocked = %v, want it to name %q", exhausted.Blocked, dep.ID)
	}
	msg := exhausted.Error()
	if want := "blocked by " + dep.ID.Raw() + " (on your path but not startable right now"; !strings.Contains(msg, want) {
		t.Fatalf("exhausted.Error() = %q, want %q", msg, want)
	}
	if want := "blocked by " + deeper.ID.Raw() + " (on your path but claimed by another checkout right now — `lit show` it names the holder and the work that verifies the claim)"; !strings.Contains(msg, want) {
		t.Fatalf("exhausted.Error() = %q, want %q — the walk reaches the blocker's own blocker and names who holds it", msg, want)
	}
	if strings.Contains(msg, "`lit start` it") {
		t.Fatalf("exhausted.Error() = %q, want no instruction to start %q — it is blocked by %q", msg, dep.ID, deeper.ID)
	}
	if !strings.Contains(msg, "to stay, file the ticket that clears a blocker") {
		t.Fatalf("exhausted.Error() = %q, want the route to stay — the chain ends at %q, which an outside event does not hold", msg, deeper.ID)
	}
}

// A scope stopped by its own ticket, held by a label on that ticket, names the
// ticket and the reason. Nothing in it is in progress, so the in-progress
// sentence would be false; and a ticket inside the epic cannot take a blocks
// edge, so no stay route is offered against it.
func TestExhaustionNamesTheScopesOwnTicketHeldByALabel(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		label string
		note  string
	}{
		{label: annotation.ExternalLabel, note: "on your path but waiting on an event outside this repository"},
		{label: annotation.NeedsDesignLabel, note: "on your path but held by what the brackets name"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			h := newReadyTestHarness(t)
			epicA := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic A"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
			lead := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.1"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("a"), Labels: []string{tc.label}})
			h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.2"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("a")})

			rows, details, epics := h.gather()
			standings := claims.Standings{laneOf(t, details, rowByID(t, rows, lead.ID)): heldBy(selfAttribution)}
			outcome := routeNext(rows, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, storage.IssueCriteria{})
			exhausted, ok := outcome.(Exhausted)
			if !ok {
				t.Fatalf("routeNext = %#v (%T), want Exhausted — A.1 is held by %q and A.2 waits behind it", outcome, outcome, tc.label)
			}
			want := "no ready work in epic(s) " + epicA.ID.Raw() + " (0/2 done) — held here: " + lead.ID.Raw() + " [" + tc.label + "] (" + tc.note
			if msg := exhausted.Error(); !strings.HasPrefix(msg, want) {
				t.Fatalf("exhausted.Error() = %q, want it to start %q", msg, want)
			}
			if msg := exhausted.Error(); strings.Contains(msg, "already in progress") || strings.Contains(msg, "to stay") {
				t.Fatalf("exhausted.Error() = %q, want neither the in-progress sentence nor a stay route — nothing is in progress and %q is inside the epic", msg, lead.ID)
			}
		})
	}
}

// The external label holds a ticket in flight too: it says no work here moves
// the ticket, which starting it did not change. So lit next neither resumes it
// for the checkout that started it nor offers it to another as abandoned work,
// and it serves the plain ticket ranked behind it instead.
func TestAnExternalTicketInFlightIsNeverServed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		ownsLane bool
	}{
		{name: "in this checkout's own lane", ownsLane: true},
		{name: "in a lane nobody holds", ownsLane: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newReadyTestHarness(t)
			// The two sit in different epics: with the waiting ticket's lane
			// held, its epic is the checkout's scope, and the plain ticket
			// has to be outside it to be served past the exhaustion rather
			// than as a sibling lane of the same epic.
			epicW := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic W"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
			waiting := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Upstream fix lands"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicW.ID, Labels: []string{annotation.ExternalLabel}})
			h.transition(waiting.ID, model.Start{Assignee: "tester"})
			epicP := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic P"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
			plain := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Plain work"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicP.ID})

			rows, details, epics := h.gather()
			standings := claims.Standings{}
			if tc.ownsLane {
				standings[laneOf(t, details, rowByID(t, rows, waiting.ID))] = heldBy(selfAttribution)
			}
			outcome := routeNext(rows, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, storage.IssueCriteria{})
			var served annotation.AnnotatedIssue
			switch o := outcome.(type) {
			case ServedFromNewLane:
				served = o.Row
			case ServedPastExhaustion:
				served = o.Row
				if want := waiting.ID.Raw() + " [" + annotation.ExternalLabel + "] (on your path but waiting on an event outside this repository"; !strings.Contains(o.Exhaustion.why(), want) {
					t.Fatalf("exhaustion = %q, want it to contain %q", o.Exhaustion.why(), want)
				}
			default:
				t.Fatalf("routeNext = %#v (%T), want %q served past the external ticket", outcome, outcome, plain.ID)
			}
			if served.ID != plain.ID {
				t.Fatalf("routeNext served %q, want %q — %q is in flight but waits on an outside event", served.ID, plain.ID, waiting.ID)
			}
		})
	}
}

// A blocker the external label holds waits on an event outside the repository,
// so exhaustion names it as such and never tells the agent to file a ticket
// that would clear it: no ticket filed here can. The same holds for a blocker
// that waits on it, whether nobody holds its lane, another checkout does, or a
// label on itself holds it too: a ticket filed against it leaves it waiting on
// the outside event. Beside a blocker a ticket could clear, the route comes
// back, and names that blocker alone.
func TestExhaustionNeverOffersToClearABlockerAwaitingAnOutsideEvent(t *testing.T) {
	t.Parallel()
	// path makes A.2 wait on upstream, the external ticket, by way of a ticket
	// in epic Y when the row has one, and returns it.
	type path func(h readyTestHarness, a2, upstream, epicY model.Issue) model.Issue
	direct := func(h readyTestHarness, a2, upstream, _ model.Issue) model.Issue {
		h.addDependency(a2.ID, upstream.ID)
		return upstream
	}
	through := func(labels ...string) path {
		return func(h readyTestHarness, a2, upstream, epicY model.Issue) model.Issue {
			between := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Waits on upstream"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicY.ID, Lane: storage.MustParseLane("between"), Labels: labels})
			h.addDependency(a2.ID, between.ID)
			h.addDependency(between.ID, upstream.ID)
			return between
		}
	}
	for _, tc := range []struct {
		name string
		path path
		// heldForeign: another checkout holds the lane of the ticket path returns.
		heldForeign bool
		// alsoPlain: A.2 also waits on a ticket another checkout holds, which
		// waits on nothing — the one blocker a ticket filed here could clear.
		alsoPlain bool
	}{
		{name: "external blocker alone", path: direct},
		{name: "external blocker in a lane another checkout holds", path: direct, heldForeign: true},
		{name: "external blocker behind a blocker nobody holds", path: through()},
		{name: "external blocker behind a blocker another checkout holds", path: through(), heldForeign: true},
		{name: "external blocker behind a blocker a label on itself holds", path: through(annotation.NeedsDesignLabel)},
		{name: "external blocker beside a clearable one", path: direct, alsoPlain: true},
		{name: "external blocker behind a blocker, beside a clearable one", path: through(), alsoPlain: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newReadyTestHarness(t)
			epicA := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic A"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
			a1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.1"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("a1")})
			h.transition(a1.ID, model.Start{Assignee: "tester"})
			h.transition(a1.ID, model.Done{})
			a2 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.2"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("a2")})
			epicX := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic X"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
			upstream := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Upstream fix lands"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicX.ID, Lane: storage.MustParseLane("upstream"), Labels: []string{annotation.ExternalLabel}})
			epicY := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic Y"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
			reached := tc.path(h, a2, upstream, epicY)
			var foreign []model.ID
			if tc.heldForeign {
				foreign = append(foreign, reached.ID)
			}
			wantRoute := ""
			if tc.alsoPlain {
				plain := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Theirs"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicY.ID, Lane: storage.MustParseLane("plain")})
				h.addDependency(a2.ID, plain.ID)
				foreign = append(foreign, plain.ID)
				wantRoute = " — to stay, file the ticket that clears a blocker under the epic with `lit new --parent " + epicA.ID.Raw() + " --top`, then make that blocker blocked by it with `lit dep add " + plain.ID.Raw() + " --blocked-by <new>`"
			}
			rows, details, epics := h.gather()
			standings := claims.Standings{model.LaneOf(a1, &epicA): heldBy(selfAttribution)}
			for _, id := range foreign {
				standings[laneOf(t, details, rowByID(t, rows, id))] = heldBy(otherAttribution)
			}

			outcome := routeNext(rows, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, storage.IssueCriteria{})
			exhausted, ok := outcome.(Exhausted)
			if !ok {
				t.Fatalf("routeNext = %#v (%T), want Exhausted — epic A's one open row waits on %q", outcome, outcome, upstream.ID)
			}
			idx := slices.IndexFunc(exhausted.Blocked, func(r blockerReach) bool { return r.ID == upstream.ID })
			if idx < 0 || readingOf(t, exhausted.Blocked[idx]).Kind != reachAwaitingOutside {
				t.Fatalf("exhausted.Blocked = %v, want %q classified reachAwaitingOutside", exhausted.Blocked, upstream.ID)
			}
			msg := exhausted.Error()
			if want := upstream.ID.Raw() + " [" + annotation.ExternalLabel + "] (on your path but waiting on an event outside this repository"; !strings.Contains(msg, want) {
				t.Fatalf("exhausted.Error() = %q, want it to contain %q", msg, want)
			}
			if wantRoute == "" && strings.Contains(msg, "to stay") {
				t.Fatalf("exhausted.Error() = %q, want no route to stay — %q waits only on %q", msg, reached.ID, upstream.ID)
			}
			if !strings.HasSuffix(msg, wantRoute) {
				t.Fatalf("exhausted.Error() = %q, want it to end %q — the route names only the blocker a ticket filed here could free", msg, wantRoute)
			}
		})
	}
}

// Prerequisites hold work in flight as they hold work not started: a blocker
// another checkout has started, with an open dependency of its own, waits on
// that dependency, so the walk descends it and the route to stay offers to
// clear the dependency, never the started blocker a filed ticket could not free.
func TestExhaustionOffersToClearWhatAStartedBlockerStillDependsOn(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epicA := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic A"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	a1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.1"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("a1")})
	h.transition(a1.ID, model.Start{Assignee: "tester"})
	h.transition(a1.ID, model.Done{})
	a2 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.2"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("a2")})
	epicY := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic Y"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	started := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Theirs, underway"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicY.ID, Lane: storage.MustParseLane("started")})
	h.transition(started.ID, model.Start{Assignee: "them"})
	epicZ := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic Z"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	still := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Still open"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicZ.ID, Lane: storage.MustParseLane("still")})
	h.addDependency(a2.ID, started.ID)
	h.addDependency(started.ID, still.ID)

	rows, details, epics := h.gather()
	standings := claims.Standings{
		model.LaneOf(a1, &epicA):                         heldBy(selfAttribution),
		laneOf(t, details, rowByID(t, rows, started.ID)): heldBy(otherAttribution),
		laneOf(t, details, rowByID(t, rows, still.ID)):   heldBy(otherAttribution),
	}
	exhausted, ok := routeNext(rows, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, storage.IssueCriteria{}).(Exhausted)
	if !ok {
		t.Fatal("routeNext did not answer Exhausted — nothing on the path is takeable")
	}
	if len(exhausted.Blocked) != 2 || exhausted.Blocked[0].ID != started.ID || exhausted.Blocked[0].Clearable || exhausted.Blocked[1].ID != still.ID || !exhausted.Blocked[1].Clearable {
		t.Fatalf("exhausted.Blocked = %v, want %q waiting on %q, and %q clearable", exhausted.Blocked, started.ID, still.ID, still.ID)
	}
	if want := "then make that blocker blocked by it with `lit dep add " + still.ID.Raw() + " --blocked-by <new>`"; !strings.HasSuffix(exhausted.Error(), want) {
		t.Fatalf("exhausted.Error() = %q, want it to end %q", exhausted.Error(), want)
	}
}

// Step 2's other admission. Every expired-foreign test for this step uses an
// open row, which announces as a plain start; this is the in-flight disjunct,
// which is the case ServedFromEpicLane's doc comment actually asserts and the
// only one whose announcement says the row is somebody's abandoned work.
func TestRouteNextServesAnAbandonedSiblingLane(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epicA := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic A"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	a1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.1"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("a1")})
	h.transition(a1.ID, model.Start{Assignee: "tester"})
	h.transition(a1.ID, model.Done{})
	a2 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.2"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("a2")})
	h.transition(a2.ID, model.Start{Assignee: "other"})

	rows, details, epics := h.gather()
	orphan(t, rows, a2.ID)
	standings := claims.Standings{
		model.LaneOf(a1, &epicA):                    heldBy(selfAttribution),
		laneOf(t, details, rowByID(t, rows, a2.ID)): expired,
	}

	outcome := routeNext(rows, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, storage.IssueCriteria{})
	served, ok := outcome.(ServedFromEpicLane)
	if !ok {
		t.Fatalf("routeNext = %#v (%T), want ServedFromEpicLane — an abandoned sibling lane of our own epic is servable", outcome, outcome)
	}
	if served.Row.ID != a2.ID || served.Lane.Epic() != epicA.ID {
		t.Fatalf("served = %q in epic %q, want %q in %q", served.Row.ID, served.Lane.Epic(), a2.ID, epicA.ID)
	}
	advice := startAdvice(served.Row, served.Lane, startHere)
	if !strings.Contains(advice, "in progress and nobody holds it") {
		t.Fatalf("startAdvice = %q, want it to say the row is in flight and unheld — this pick inherits %q's unfinished work rather than beginning it", advice, a2.ID)
	}
}

// Design step 6 in its plainest form: an expired claim does not veto an
// otherwise-ready ticket. Nothing here is started and nothing is orphaned, so
// the pick rests on the lane being unheld alone — the `!started && IsReady()`
// half of capacityFor that every other expired-foreign test in this file
// reaches only through an in-progress row.
func TestRouteNextServesOpenTicketInAnExpiredForeignLane(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epicB := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic B"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	b1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("B.1"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicB.ID})

	epicC := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic C"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	c1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("C.1"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicC.ID})

	rows, details, epics := h.gather()
	standings := claims.Standings{laneOf(t, details, rowByID(t, rows, b1.ID)): expired}

	outcome := routeNext(rows, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, storage.IssueCriteria{})
	served, ok := outcome.(ServedFromNewLane)
	if !ok {
		t.Fatalf("routeNext = %#v (%T), want ServedFromNewLane (the expired lane is nobody's, so its ticket is served)", outcome, outcome)
	}
	if served.Row.ID != b1.ID {
		t.Fatalf("served = %q, want %q — an expired claim must not push a ready ticket behind the lower-ranked %q", served.Row.ID, b1.ID, c1.ID)
	}
	if served.Row.Category() != model.CategoryNotStarted {
		t.Fatalf("served row category = %v, want not_started — this pick must rest on the lane being unheld alone, never on an orphan", served.Row.Category())
	}
}

// The same admission at the epic-continuation step: a sibling lane of the
// checkout's own epic whose claim has expired is nobody's, so step 2 continues
// into it rather than declaring the epic exhausted.
func TestRouteNextContinuesEpicIntoAnExpiredForeignLane(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epicA := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic A"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	a1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.1"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("a1")})
	h.transition(a1.ID, model.Start{Assignee: "tester"})
	h.transition(a1.ID, model.Done{})
	a2 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.2"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("a2")})

	epicB := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic B"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("B.1"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicB.ID})

	rows, details, epics := h.gather()
	standings := claims.Standings{
		model.LaneOf(a1, &epicA):                    heldBy(selfAttribution),
		laneOf(t, details, rowByID(t, rows, a2.ID)): expired,
	}

	outcome := routeNext(rows, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, storage.IssueCriteria{})
	served, ok := outcome.(ServedFromEpicLane)
	if !ok {
		t.Fatalf("routeNext = %#v (%T), want ServedFromEpicLane (an expired sibling lane of our own epic is nobody's)", outcome, outcome)
	}
	if served.Row.ID != a2.ID || served.Lane.Epic() != epicA.ID {
		t.Fatalf("served = %q in epic %q, want %q in %q", served.Row.ID, served.Lane.Epic(), a2.ID, epicA.ID)
	}
	if served.Row.Category() != model.CategoryNotStarted {
		t.Fatalf("served row category = %v, want not_started — the pick must rest on the lane being unheld alone, never on an orphan", served.Row.Category())
	}
}

// startAdvice varies on two axes, and this pins every cell of the product.
//
// The lead clause is routing's admission made visible. An in-progress row
// reaches a lane this checkout does not hold only when nobody holds that lane,
// so a bare "claim it" would promise greenfield on a ticket that may carry
// another checkout's unmerged working tree; the clause says the row is in
// flight and unheld, and nothing about who left it — an expired claim is not a
// claim, and the wording carries no provenance.
//
// The object is the lane, and rendering LaneID's three shapes through String()
// would misinform the reader: a solo lane spells the ticket's own id, so the
// line reads "starting X claims X" and no reader can take a tautology as advice
// about a command they have yet to run; an epic's default lane, whose key is
// empty, trails a bare "#" that reads as an unfilled template slot. Only the
// named lane carries information, and it is the rarest of the three.
//
// The solo shape is the type's, not the store's: every leaf lives in an epic,
// so no gathered row derives one (LaneOf keys a solo lane only for a row with
// no container over it, which is now a top-level epic — never a row `next`
// serves). The solo cells build the lane directly, so the arm startAdvice
// keeps for that shape is still pinned.
//
// Whatever else changes here, no cell may contain "#" or say the ticket's id
// where a lane belongs, and a table is the only way to see all three shapes
// fail at once.
func TestStartAdviceNamesTheCommandAndTheLaneShape(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epicA := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic A"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	named := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.1"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("a1")})
	unnamed := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.2"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID})
	solo := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.5, read as a lane of one"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("a5")})
	inFlight := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.3"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("a3")})
	unnamedInFlight := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.4"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID})
	soloInFlight := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.6, read as a lane of one, abandoned"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("a6")})
	for _, abandoned := range []model.ID{inFlight.ID, unnamedInFlight.ID, soloInFlight.ID} {
		h.transition(abandoned, model.Start{Assignee: "other"})
	}

	rows, details, _ := h.gather()

	for _, tc := range []struct {
		name string
		id   model.ID
		want string
		solo bool
	}{
		{"a named lane is the one shape worth naming", named.ID,
			"run `lit start " + named.ID.Raw() + "` to claim lane a1 of epic " + epicA.ID.Raw(), false},
		{"an epic's default lane is words, not a trailing #", unnamed.ID,
			"run `lit start " + unnamed.ID.Raw() + "` to claim the default lane of epic " + epicA.ID.Raw(), false},
		{"a solo lane is the ticket, so the lane goes unnamed", solo.ID,
			"run `lit start " + solo.ID.Raw() + "` to claim it", true},
		{"an in-flight row says so before the same advice", inFlight.ID,
			inFlight.ID.Raw() + " is in progress and nobody holds it — run `lit start " + inFlight.ID.Raw() + "` to claim lane a3 of epic " + epicA.ID.Raw(), false},
		{"a default lane is still words on an in-flight row", unnamedInFlight.ID,
			unnamedInFlight.ID.Raw() + " is in progress and nobody holds it — run `lit start " + unnamedInFlight.ID.Raw() + "` to claim the default lane of epic " + epicA.ID.Raw(), false},
		{"a solo lane still goes unnamed on an in-flight row", soloInFlight.ID,
			soloInFlight.ID.Raw() + " is in progress and nobody holds it — run `lit start " + soloInFlight.ID.Raw() + "` to claim it", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := rowByID(t, rows, tc.id)
			lane := laneOf(t, details, row)
			if tc.solo {
				lane = model.LaneOf(row.Issue, nil)
			}
			got := startAdvice(row, lane, startHere)
			if got != tc.want {
				t.Fatalf("startAdvice = %q, want %q", got, tc.want)
			}
			if strings.Contains(got, "#") {
				t.Fatalf("startAdvice = %q, want no %q — String()'s lane grammar is for logs, not for a sentence", got, "#")
			}
			if !strings.Contains(got, "run `lit start "+tc.id.Raw()+"`") {
				t.Fatalf("startAdvice = %q, want it to name the command the reader would run", got)
			}
		})
	}
}

// The tautology, stated as its own premise rather than left implicit in the
// table above. A solo lane IS its ticket — LaneOf keys a solo lane by the issue
// id — so any advice that names both says one id twice. The table's expected
// string would survive a rename of the phrase "it"; this does not survive
// naming the lane at all. The lane is built directly, as in the table: no leaf
// row derives one now that every leaf lives in an epic.
func TestStartAdviceNeverSpellsASoloTicketTwice(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epicA := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic A"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	solo := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.1, read as a lane of one"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID})

	rows, _, _ := h.gather()
	row := rowByID(t, rows, solo.ID)
	got := startAdvice(row, model.LaneOf(row.Issue, nil), startHere)

	if n := strings.Count(got, solo.ID.Raw()); n != 1 {
		t.Fatalf("startAdvice = %q names %q %d times, want exactly 1 — a solo lane is its ticket, so naming the lane repeats the id and reads as a log line rather than as advice", got, solo.ID, n)
	}
}

// Step 1 competes two capacities in one pick, and the comment above `pick`
// says why ranking them against each other is wrong. Run in both rank orders:
// a preference for either capacity fails one arm.
func TestRouteNextStep1RanksAcrossCapacitiesRatherThanBetweenThem(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		resumeFirst bool
	}{
		{"the resumable lane ranks first", true},
		{"the servable lane ranks first", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newReadyTestHarness(t)
			epicA := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic A"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
			mk := func(title, lane string) model.Issue {
				return h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle(title), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane(lane)})
			}
			var inFlight, ready model.Issue
			if tc.resumeFirst {
				inFlight, ready = mk("A.resume", "r"), mk("A.serve", "s")
			} else {
				ready, inFlight = mk("A.serve", "s"), mk("A.resume", "r")
			}
			h.transition(inFlight.ID, model.Start{Assignee: "tester"})

			rows, details, epics := h.gather()
			standings := claims.Standings{
				laneOf(t, details, rowByID(t, rows, inFlight.ID)): heldBy(selfAttribution),
				laneOf(t, details, rowByID(t, rows, ready.ID)):    heldBy(selfAttribution),
			}

			outcome := routeNext(rows, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, storage.IssueCriteria{})
			if tc.resumeFirst {
				resumed, ok := outcome.(ResumedOwnWork)
				if !ok || resumed.Row.ID != inFlight.ID {
					t.Fatalf("routeNext = %#v (%T), want ResumedOwnWork on %q — rank order decides, never a preference for servable work", outcome, outcome, inFlight.ID)
				}
				return
			}
			served, ok := outcome.(ServedFromClaim)
			if !ok || served.Row.ID != ready.ID {
				t.Fatalf("routeNext = %#v (%T), want ServedFromClaim on %q — rank order decides, never a preference for resumable work", outcome, outcome, ready.ID)
			}
		})
	}
}

// Step 1b applies the verdict itself rather than going through pick/accept, so
// its admission of abandoned work is a path of its own: a dependency gating our
// lane, in flight in a lane nobody holds, is offered here even though the
// global-pool step never sees it.
func TestRouteNextServesAnAbandonedOnPathDependency(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epicA := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic A"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	a1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.1"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("a1")})
	h.transition(a1.ID, model.Start{Assignee: "tester"})
	h.transition(a1.ID, model.Done{})
	a2 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.2"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("a2")})
	epicX := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic X"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	dep := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("External blocker"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicX.ID})
	h.addDependency(a2.ID, dep.ID)
	h.transition(dep.ID, model.Start{Assignee: "other"})

	rows, details, epics := h.gather()
	orphan(t, rows, dep.ID)
	standings := claims.Standings{
		model.LaneOf(a1, &epicA):                     heldBy(selfAttribution),
		laneOf(t, details, rowByID(t, rows, a2.ID)):  heldBy(selfAttribution),
		laneOf(t, details, rowByID(t, rows, dep.ID)): expired,
	}

	outcome := routeNext(rows, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, storage.IssueCriteria{})
	served, ok := outcome.(ServedFromDependency)
	if !ok {
		t.Fatalf("routeNext = %#v (%T), want ServedFromDependency (the abandoned on-path dependency is servable)", outcome, outcome)
	}
	if served.Gates != a2.ID {
		t.Fatalf("served.Gates = %q, want %q — the qualifier must survive the in-flight path naming the row it unblocks, and a merely non-empty id would let the dependency name itself", served.Gates, a2.ID)
	}
	if served.Row.ID != dep.ID {
		t.Fatalf("served = %q, want %q (the dependency gating our own blocked lane)", served.Row.ID, dep.ID)
	}
	if served.Row.Category() != model.CategoryActive {
		t.Fatalf("served row category = %v, want active — the point of this path is that step 1b admits abandoned in-flight work", served.Row.Category())
	}
}

// The two clocks. Orphaning reads the row's last write by anyone; the lane's
// freshness reads its holder's last event. A peer's field write on an in-flight
// row keeps it un-orphaned while the holder's claim expires underneath it. Were
// routing to wait on the orphan clock, the lane would be nobody's to resume and
// the row not yet orphaned, and the ticket would vanish from `next` — served to
// nobody, named by no diagnostic. A lane nobody holds is itself the proof the
// row is abandoned, so the row is served on that fact alone; the orphan clock
// does not enter routing at all (capacityFor).
func TestRouteNextServesUnorphanedInFlightRowInAnUnheldLane(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
	}{
		{"an in-flight row in a lane nobody holds, whoever started it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newReadyTestHarness(t)
			epicA := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic A"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
			a1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.1"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 1, ParentID: epicA.ID})
			h.transition(a1.ID, model.Start{Assignee: "tester"})

			epicB := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic B"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
			b1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("B.1"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 1, ParentID: epicB.ID})

			rows, details, epics := h.gather()
			row := rowByID(t, rows, a1.ID)
			if ClassifyReadiness(row.Annotations).IsOrphaned() {
				t.Fatalf("fixture %q is orphaned; this test's premise is an in-flight row the orphan clock has NOT reached", a1.ID)
			}
			standings := claims.Standings{laneOf(t, details, row): expired}

			outcome := routeNext(rows, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, storage.IssueCriteria{})
			served, ok := outcome.(ServedFromNewLane)
			if !ok {
				t.Fatalf("routeNext = %#v (%T), want ServedFromNewLane serving %q — never %q with %q served to nobody", outcome, outcome, a1.ID, b1.ID, a1.ID)
			}
			if served.Row.ID != a1.ID {
				t.Fatalf("served = %q, want %q (in flight in a lane nobody holds, and ranked first)", served.Row.ID, a1.ID)
			}
		})
	}
}

// This checkout's own lane holds the top-ranked open row, and the claim on it
// has expired. The row is still the pick — it ranks first — but it is served
// from the global pool by rank, as it would be for any checkout, not from step
// 1 as work this checkout holds. The premise check on rank order is what
// separates this from TestRouteNextExpiredOwnLaneDoesNotOutrankTheBacklog: same
// expired own lane, opposite rank, and the pick follows the rank both times.
func TestRouteNextServesTopRankedRowInExpiredOwnLaneByRank(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epicA := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic A"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	a1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.1"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 1, ParentID: epicA.ID})

	epicB := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic B"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	b1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("B.1"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 1, ParentID: epicB.ID})

	rows, details, epics := h.gather()
	if rows[0].ID != a1.ID {
		t.Fatalf("fixture rank order = %q first, want %q — this test's premise is that the expired lane ranks top", rows[0].ID, a1.ID)
	}
	standings := claims.Standings{laneOf(t, details, rowByID(t, rows, a1.ID)): expired}

	outcome := routeNext(rows, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, storage.IssueCriteria{})
	served, ok := outcome.(ServedFromNewLane)
	if !ok {
		t.Fatalf("routeNext = %#v (%T), want ServedFromNewLane — an expired claim is served by rank, never as a lane we hold (%s ranks below)", outcome, outcome, b1.ID)
	}
	if served.Row.ID != a1.ID {
		t.Fatalf("served = %q, want %q (it ranks first)", served.Row.ID, a1.ID)
	}
}

// TestRouteNextDoesNotAdoptExpiredPublicHistory is the routing half of the ruling
// that a bucket identity is a holder but never a proof of identity.
//
// The setup is the normal state of a freshly upgraded repository read by a
// brand-new checkout: pre-attribution history is far older than the window, so
// its lanes derive Unclaimed, and the checkout asking is itself unminted. An
// unminted self and an unclaimed lane meet in the pool, by rank.
//
// What must NOT come back is ResumedOwnWork; that is the load-bearing half.
func TestRouteNextDoesNotAdoptExpiredPublicHistory(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epicA := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic A"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	a1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.1"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID})
	h.transition(a1.ID, model.Start{Assignee: "whoever-came-before"})

	rows, details, epics := h.gather()
	orphan(t, rows, a1.ID)
	standings := claims.Standings{laneOf(t, details, rowByID(t, rows, a1.ID)): expired}

	outcome := routeNext(rows, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), publicAttribution, focusScope{}, storage.IssueCriteria{})
	if resumed, adopted := outcome.(ResumedOwnWork); adopted {
		t.Fatalf("routeNext resumed %q as this checkout's own work; an unminted self shares the public bucket with the history, which proves both unaddressable, not both us", resumed.Row.ID)
	}
	served, ok := outcome.(ServedFromNewLane)
	if !ok {
		t.Fatalf("routeNext = %#v (%T), want ServedFromNewLane: the expired public lane is nobody's, and its orphan is served by rank", outcome, outcome)
	}
	if served.Row.ID != a1.ID {
		t.Fatalf("served = %q, want %q", served.Row.ID, a1.ID)
	}
}

// TestRouteNextRoutesAroundAFreshPublicHold is the fresh half. A checkout with
// no token has recorded nothing, so a fresh unattributed hold is somebody else's
// work in flight — a binary older than attribution, or history from the hours
// before an upgrade — and routing walks around it rather than resuming it.
func TestRouteNextRoutesAroundAFreshPublicHold(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epicA := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic A"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	a1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A.1"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID})
	epicB := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic B"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	b1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("B.1"), Lane: storage.SharedLane, Topic: "next", IssueType: "task", Priority: 1, ParentID: epicB.ID})
	h.transition(a1.ID, model.Start{Assignee: "whoever-is-working-it"})

	rows, details, epics := h.gather()
	standings := claims.Standings{laneOf(t, details, rowByID(t, rows, a1.ID)): heldBy(publicAttribution)}

	outcome := routeNext(rows, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), publicAttribution, focusScope{}, storage.IssueCriteria{})
	served, ok := outcome.(ServedFromNewLane)
	if !ok {
		t.Fatalf("routeNext = %#v (%T), want ServedFromNewLane: a fresh public hold is foreign work in flight", outcome, outcome)
	}
	if served.Row.ID != b1.ID {
		t.Fatalf("served = %q, want %q (the held lane routed around)", served.Row.ID, b1.ID)
	}
}

// reachNotes is indexed by the kind, so no diagnostic can drop a kind's ids the
// way a list of pairs could — but Go fills an unlisted index with "", and the
// renderer would then print those ids under an empty parenthetical. The array
// makes the failure loud; only this makes it impossible. The other direction —
// words for a kind no walk reports — is the compiler's: reachNotes has no slot
// for reachTakeable, and what each walk reports beyond reachOf's answers is a
// list of its own outcome, not a kind.
func TestEveryReachKindHasWordsInBothDiagnostics(t *testing.T) {
	t.Parallel()
	for name, notes := range map[string]reachNotes{"exhausted": exhaustedNotes, "pool": poolNotes} {
		for kind, words := range notes {
			if words == "" {
				t.Errorf("%s notes: reachKind %d has no words — its ids would render under an empty parenthetical", name, kind)
			}
		}
	}
}

// A focus label can withhold every row the pool would have walked. The pool is
// then empty, but the backlog is not, and the bare "no ready work" would say it
// is: the message names the withheld rows as off the path.
func TestNoWorkWithEveryRowOffThePathIsNotAnEmptyBacklog(t *testing.T) {
	t.Parallel()
	msg := NoWork{OffPath: withheldRows{rowFor("test-off")}}.Error()
	if !strings.HasPrefix(msg, "no ready work on the focus path — ") || !strings.Contains(msg, "test-off ("+offFocusPathNote+")") {
		t.Fatalf("NoWork.Error() = %q, want the focus-path lead naming test-off as off the focus path", msg)
	}
}

// readingOf is the reading of a blocker the test expects in view, failing the
// test when the run could not read it.
func readingOf(t *testing.T, blocker blockerReach) rowReach {
	t.Helper()
	row, ok := blocker.read()
	if !ok {
		t.Fatalf("blocker %q is out of view, want it read through work in view", blocker.ID)
	}
	return row
}

// "No ready work" alone would answer two opposite questions in identical
// words: an empty backlog, and a backlog full of work this checkout may not
// have.
//
// Two kinds are put in one pool on purpose. A single-kind fixture passes
// against a renderer that prints one note for everything it went past: the
// message has to say that one row is somebody's live work and the other is
// merely gated, because those call for different acts.
func TestNoWorkNamesEachRowThePoolWalkWentPast(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epicA := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic A"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	held := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Theirs, in flight"), Topic: "next", IssueType: "task", Priority: 1, ParentID: epicA.ID, Lane: storage.MustParseLane("held")})
	h.transition(held.ID, model.Start{Assignee: "tester"})
	// Gated by the row above — in its own lane, so the dependency is the one
	// thing holding it — and the whole pool is unstartable without either
	// row being takeable, for two different reasons.
	gated := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Ours to want, not to start"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epicA.ID, Lane: storage.MustParseLane("gated")})
	h.addDependencyWithinEpic(gated.ID, held.ID)

	rows, details, epics := h.gather()
	standings := claims.Standings{laneOf(t, details, rowByID(t, rows, held.ID)): heldBy(otherAttribution)}

	// This checkout holds nothing, so routing starts straight at the global pool.
	outcome := routeNext(rows, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, storage.IssueCriteria{})
	noWork, ok := outcome.(NoWork)
	if !ok {
		t.Fatalf("routeNext = %#v (%T), want NoWork — nothing in the pool is takeable", outcome, outcome)
	}
	want := map[model.ID]reachKind{held.ID: reachHeldFresh, gated.ID: reachNotReady}
	got := map[model.ID]reachKind{}
	for _, row := range noWork.Unreachable {
		got[row.ID] = row.Kind
	}
	for id, kind := range want {
		if got[id] != kind {
			t.Fatalf("NoWork.Unreachable[%q] = %v, want %v — the walk's own verdict, kept rather than discarded (got %v)", id, got[id], kind, got)
		}
	}

	msg := noWork.Error()
	if msg == "no ready work" {
		t.Fatalf("NoWork.Error() = %q — the bare sentence is the empty-backlog answer, and this backlog has %d rows in it", msg, len(rows))
	}
	if !strings.Contains(msg, "the backlog is not empty") {
		t.Fatalf("NoWork.Error() = %q, want it to refute the empty reading outright", msg)
	}
	for _, id := range []string{held.ID.Raw(), gated.ID.Raw()} {
		if !strings.Contains(msg, id) {
			t.Fatalf("NoWork.Error() = %q, want it to name %q — a row walked past and not named is a row the agent is told does not exist", msg, id)
		}
	}
	if !strings.Contains(msg, "another checkout holds right now") {
		t.Fatalf("NoWork.Error() = %q, want %q reported as another checkout's live work", msg, held.ID)
	}
	if !strings.Contains(msg, "not startable right now") {
		t.Fatalf("NoWork.Error() = %q, want %q reported as gated rather than as somebody's live work", msg, gated.ID)
	}
}

// poolNotes has words for every kind, which holds only because the pool walk
// can report every kind: a kind it could not reach would leave a note nothing
// renders. Held fresh and not ready are reached above, and awaiting outside by
// TestNextLeavesTheRowsItWentPastOnTheEvent; this reaches the fourth, a row
// held by a label on itself.
func TestNoWorkReportsARowHeldByItself(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epic := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic"), Lane: storage.SharedLane, Topic: "next", IssueType: "epic", Priority: 1})
	held := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Needs design"), Topic: "next", IssueType: "task", Priority: 0, ParentID: epic.ID, Lane: storage.MustParseLane("held"), Labels: []string{annotation.NeedsDesignLabel}})

	rows, details, epics := h.gather()
	outcome := routeNext(rows, details, epics, claims.Standings{}, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, storage.IssueCriteria{})
	noWork, ok := outcome.(NoWork)
	if !ok {
		t.Fatalf("routeNext = %#v (%T), want NoWork — the one row is held by a label on itself", outcome, outcome)
	}
	if len(noWork.Unreachable) != 1 || noWork.Unreachable[0].ID != held.ID || noWork.Unreachable[0].Kind != reachHeldByItself {
		t.Fatalf("NoWork.Unreachable = %+v, want exactly %s, held by itself", noWork.Unreachable, held.ID)
	}
	if want := held.ID.Raw() + " [" + annotation.NeedsDesignLabel + "] (" + poolNotes[reachHeldByItself] + ")"; !strings.Contains(noWork.Error(), want) {
		t.Fatalf("NoWork.Error() = %q, want %q", noWork.Error(), want)
	}
}

// The other half of the same type: an empty backlog. The clause is driven
// entirely by the rows the walk went past, so no rows means no clause — pinned
// byte-for-byte, because "no ready work" is still the whole truth when there is
// nothing to say why about.
func TestNoWorkOnAGenuinelyEmptyBacklogIsUnchanged(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)

	rows, details, epics := h.gather()
	outcome := routeNext(rows, details, epics, claims.Standings{}, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, storage.IssueCriteria{})
	noWork, ok := outcome.(NoWork)
	if !ok {
		t.Fatalf("routeNext = %#v (%T), want NoWork for an empty backlog", outcome, outcome)
	}
	if len(noWork.Unreachable) != 0 {
		t.Fatalf("NoWork.Unreachable = %v, want empty — nothing was gathered, so nothing was gone past", noWork.Unreachable)
	}
	if got := noWork.Error(); got != "no ready work" {
		t.Fatalf("NoWork.Error() = %q, want exactly %q unchanged", got, "no ready work")
	}
}

// The pool walk hands NoWork every row it went past, which in a busy workspace
// is the whole filtered backlog rather than the epic-scoped handful Exhausted
// reports. The clause has to stay one readable line at that size without lying
// about how much of it went unnamed.
//
// Asserted per kind rather than per message on purpose: describeReach groups the
// rows by kind and renders a clause each, so a cap applied to the joined message
// would pass a single-kind fixture and still emit an unbounded line the moment a
// second kind appeared.
func TestReachClauseNamesABoundedPrefixAndCountsTheRest(t *testing.T) {
	t.Parallel()

	rowsOfKind := func(kind reachKind, prefix string, n int) []rowReach {
		rows := make([]rowReach, 0, n)
		for i := range n {
			rows = append(rows, rowReach{ID: model.ID(fmt.Sprintf("%s-%03d", prefix, i)), reading: reading{Kind: kind}})
		}
		return rows
	}

	t.Run("a pool over the cap names the cap's worth and counts the remainder", func(t *testing.T) {
		over := 7
		msg := NoWork{Unreachable: rowsOfKind(reachHeldFresh, "held", maxNamedPerKind+over)}.Error()

		if want := fmt.Sprintf("and %d more", over); !strings.Contains(msg, want) {
			t.Fatalf("NoWork.Error() = %q, want %q — a truncation that omits the count tells the agent the backlog is smaller than it is", msg, want)
		}
		if named := fmt.Sprintf("held-%03d", maxNamedPerKind-1); !strings.Contains(msg, named) {
			t.Fatalf("NoWork.Error() = %q, want it to name %q — the last id inside the cap is named, not counted", msg, named)
		}
		if dropped := fmt.Sprintf("held-%03d", maxNamedPerKind); strings.Contains(msg, dropped) {
			t.Fatalf("NoWork.Error() = %q, want %q left to the count — naming it means the cap never bit", msg, dropped)
		}
	})

	t.Run("a pool at the cap is named whole", func(t *testing.T) {
		msg := NoWork{Unreachable: rowsOfKind(reachHeldFresh, "held", maxNamedPerKind)}.Error()

		if strings.Contains(msg, "more") {
			t.Fatalf("NoWork.Error() = %q, want no remainder clause — every row is named, so there is nothing left to count", msg)
		}
		for i := range maxNamedPerKind {
			if id := fmt.Sprintf("held-%03d", i); !strings.Contains(msg, id) {
				t.Fatalf("NoWork.Error() = %q, want it to name %q — a set at the cap loses nothing", msg, id)
			}
		}
	})

	t.Run("the cap is per kind, so one kind cannot spend another's budget", func(t *testing.T) {
		over := 4
		pool := append(
			rowsOfKind(reachHeldFresh, "held", maxNamedPerKind+over),
			rowsOfKind(reachNotReady, "gated", maxNamedPerKind+over)...,
		)
		msg := NoWork{Unreachable: pool}.Error()

		if got := strings.Count(msg, fmt.Sprintf("and %d more", over)); got != 2 {
			t.Fatalf("NoWork.Error() = %q, counted %d remainder clauses, want 2 — each kind reports its own tail, or the second kind's rows vanish into the first kind's count", msg, got)
		}
		for _, id := range []string{"held-000", "gated-000"} {
			if !strings.Contains(msg, id) {
				t.Fatalf("NoWork.Error() = %q, want it to name %q — both kinds get a clause, and each names its own prefix", msg, id)
			}
		}
	})
}

// The route to stay spells a command per blocker it could clear, and is held to
// the same cap as the clause naming those blockers, so a scope gated by many
// clearable blockers still answers in a readable line.
func TestStayRouteNamesABoundedPrefixAndCountsTheRest(t *testing.T) {
	t.Parallel()
	over := 3
	blocked := make([]blockerReach, maxNamedPerKind+over)
	for i := range blocked {
		blocked[i] = blockerReach{depReach: depReach{ID: model.ID(fmt.Sprintf("dep-%03d", i))}, Clearable: true}
	}
	route := strings.Join(Exhausted{Epics: []model.ID{"test-epic"}, Blocked: blocked}.stay(), "")
	if want := fmt.Sprintf("`lit dep add dep-%03d --blocked-by <new>` and %d more", maxNamedPerKind-1, over); !strings.HasSuffix(route, want) {
		t.Fatalf("stay() = %q, want it to end %q", route, want)
	}
}
