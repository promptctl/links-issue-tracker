package cli

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/annotation"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// `blocked` is one column name printed by two commands. If `lit backlog` asked
// the annotation registry and `lit ls` asked the dependency edges, a ticket
// held up by nothing but an earlier sibling would print `blocked` on one and
// `-` on the other, and neither would say so. The registry is the single
// authority on what blocks and rendering may not carry a shorter list, so the
// column has one producer.
//
// This file is the pin for that. It is deliberately an AGREEMENT test rather
// than a pair of expectations: it reads the same cell off both surfaces and
// requires them to match, so a future predicate that drifts from the registry
// fails here whatever the two happen to say — including in the direction where
// backlog is the one that went wrong.
//
// `lit start` is held to the same verdict: it refuses exactly the rows the
// column calls blocked, naming the reason each was seeded with, so what lit
// reports as blocked and what it lets an agent pull cannot part ways.

// blockedCellFromLS runs `lit ls --columns id,blocked` and returns the cell for
// id. It routes through runListWithStore with the harness's own ready policy,
// built exactly as runList builds it for a workspace store, so the
// required-field reason is genuinely in play rather than configured away.
func blockedCellFromLS(h readyTestHarness, id model.ID) string {
	h.t.Helper()
	var out bytes.Buffer
	if err := runListWithStore(h.t, h.ctx, &out, h.ap.Store, workspaceReadyPolicy(h.ctx, runEnv(h.t), h.ap), []string{"--columns", "id,blocked"}); err != nil {
		h.t.Fatalf("ls --columns id,blocked: %v", err)
	}
	cells := fieldsOf(lineForID(h.t, out.String(), id))
	if len(cells) != 2 {
		h.t.Fatalf("ls row for %s: want 2 cells, got %d: %v\nfull output:\n%s", id, len(cells), cells, out.String())
	}
	return cells[1]
}

// blockedCellFromBacklog runs `lit backlog --columns id,blocked` and returns the
// cell for id, alongside the whole output so a caller can prove the reason it
// seeded actually fired.
func blockedCellFromBacklog(h readyTestHarness, id model.ID) (cell, out string) {
	h.t.Helper()
	rendered, err := runBacklogColumns(h, "id,blocked")
	if err != nil {
		h.t.Fatalf("backlog --columns id,blocked: %v", err)
	}
	cells := backlogCells(h.t, rendered, id)
	if len(cells) != 2 {
		h.t.Fatalf("backlog row for %s: want 2 cells, got %d: %v\nfull output:\n%s", id, len(cells), cells, rendered)
	}
	return cells[1], rendered
}

// startRefusalKinds runs `lit start id` and returns the kinds of the reasons
// the readiness gate refused it for, or nil when the start landed. Any other
// error fails the test: a start refused for something else is not the gate's
// verdict.
// reasonHeld is a blocking reason as these tests compare it: its kind, and the
// epic it was passed down from, empty for a reason about the issue itself.
type reasonHeld struct {
	kind annotation.Kind
	via  model.ID
}

func startRefusalKinds(h readyTestHarness, id model.ID) []reasonHeld {
	h.t.Helper()
	_, err := h.runTransitionAs(startSpec, id, "agent")
	if err == nil {
		return nil
	}
	var refusal blockedStartError
	if !errors.As(err, &refusal) {
		h.t.Fatalf("start %s: error = %v (%T), want a blockedStartError or none", id, err, err)
	}
	if got := commandErrorReason(err); got != reasonTicketBlocked {
		h.t.Fatalf("start %s: error reason = %v, want %v", id, got, reasonTicketBlocked)
	}
	var kinds []reasonHeld
	for _, reason := range refusal.reasons.all() {
		kinds = append(kinds, reasonHeld{reason.Kind, reason.Via})
	}
	return kinds
}

// epicPlanBlockingKinds builds the epic plan `lit show` prints for epicID, under
// the repo's ready policy as `lit show` reads it, and returns the kinds the
// plan marks id blocked for, or nil when it marks it anything else.
func epicPlanBlockingKinds(h readyTestHarness, epicID, id model.ID) []reasonHeld {
	h.t.Helper()
	requiredFields, err := readyRequiredFields(h.ctx, runEnv(h.t), h.ap)
	if err != nil {
		h.t.Fatalf("readyRequiredFields: %v", err)
	}
	plan, err := buildEpicContext(h.ctx, h.ap.Store, requiredFields, epicID, "")
	if err != nil {
		h.t.Fatalf("buildEpicContext(%s): %v", epicID, err)
	}
	for _, child := range plan.Children {
		if child.Issue.ID != id {
			continue
		}
		blocked, ok := child.Status.(statusBlocked)
		if !ok {
			return nil
		}
		var kinds []reasonHeld
		for _, reason := range blocked.reasons.all() {
			kinds = append(kinds, reasonHeld{reason.Kind, reason.Via})
		}
		return kinds
	}
	h.t.Fatalf("epic %s plan has no child %s", epicID, id)
	return nil
}

// TestBlockedColumnAgreesAcrossSurfaces is the acceptance pin: one fixture
// carrying every blocking kind, and for each of them `lit ls` and
// `lit backlog` print the same `blocked` cell, and the epic plan `lit show`
// prints and `lit start`'s refusal both name exactly the kind it was seeded with.
//
// One fixture rather than one per kind, because the kinds have to coexist to
// prove anything. All but the dependency (the sibling gate, the missing field,
// the reserved blocking labels) leave no dependency edge at all, so a
// dependency-only predicate cannot see them — a per-kind fixture would let a
// regression that restored that predicate keep passing most of the tests
// while the whole column went back to meaning less than its name.
//
// Each row is blocked by exactly ONE kind. A row blocked by two would still
// print `blocked` after a regression removed one of them, so the assertion
// would survive the bug it exists to catch.
func TestBlockedColumnAgreesAcrossSurfaces(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	h.writeReadyConfig("description")

	// Every row but the sibling-gate pair lives in this epic, each in a lane
	// of its own, so no sibling gate reaches any of them. It carries a
	// description so the field gate stays out of it too.
	home := h.createIssue(storage.CreateIssueInput{
		Prefix: "agree", Title: storage.MustParseTitle("Home epic"),
		Lane: storage.SharedLane, Topic: "agree", IssueType: "epic", Description: "d",
	})

	// The dependency reason, standing alone: its own lane, so no sibling gate.
	depBlocker := h.createIssue(storage.CreateIssueInput{
		Prefix: "agree", Title: storage.MustParseTitle("Dependency"), Topic: "agree", IssueType: "task", Description: "d", ParentID: home.ID, Lane: storage.MustParseLane("dep-blocker"),
	})
	byDependency := h.createIssue(storage.CreateIssueInput{
		Prefix: "agree", Title: storage.MustParseTitle("Blocked by a dependency"), Topic: "agree", IssueType: "task", Description: "d", ParentID: home.ID, Lane: storage.MustParseLane("by-dependency"),
	})
	h.addDependencyWithinEpic(byDependency.ID, depBlocker.ID)

	// The sibling gate: two children of one epic, the later one gated by the
	// earlier. Both carry a description so the field gate stays out of it.
	epic := h.createIssue(storage.CreateIssueInput{
		Prefix: "agree", Title: storage.MustParseTitle("Epic"),
		Lane: storage.SharedLane, Topic: "agree", IssueType: "epic", Description: "d",
	})
	firstSibling := h.createIssue(storage.CreateIssueInput{
		Prefix: "agree", Title: storage.MustParseTitle("First sibling"),
		Lane: storage.SharedLane, Topic: "agree", IssueType: "task", ParentID: epic.ID, Description: "d",
	})
	bySibling := h.createIssue(storage.CreateIssueInput{
		Prefix: "agree", Title: storage.MustParseTitle("Second sibling"),
		Lane: storage.SharedLane, Topic: "agree", IssueType: "task", ParentID: epic.ID, Description: "d",
	})

	// The required-field gate: the one row with no description.
	byMissingField := h.createIssue(storage.CreateIssueInput{
		Prefix: "agree", Title: storage.MustParseTitle("Missing the required field"), Topic: "agree", IssueType: "task", ParentID: home.ID, Lane: storage.MustParseLane("by-missing-field"),
	})

	// needs-design, carried by a label.
	byNeedsDesign := h.createIssue(storage.CreateIssueInput{
		Prefix: "agree", Title: storage.MustParseTitle("Needs design"), Topic: "agree", IssueType: "task",
		Description: "d", Labels: []string{annotation.NeedsDesignLabel}, ParentID: home.ID, Lane: storage.MustParseLane("by-needs-design"),
	})

	// external, carried by a label.
	byExternal := h.createIssue(storage.CreateIssueInput{
		Prefix: "agree", Title: storage.MustParseTitle("Waits on an upstream fix"), Topic: "agree", IssueType: "task",
		Description: "d", Labels: []string{annotation.ExternalLabel}, ParentID: home.ID, Lane: storage.MustParseLane("by-external"),
	})

	// The inherited dependency: an epic's blocker reaches its child, which has
	// no edge of its own. The child sits in its own lane of an epic holding
	// nothing else, so no sibling gate reaches it.
	epicBlocker := h.createIssue(storage.CreateIssueInput{
		Prefix: "agree", Title: storage.MustParseTitle("Blocks an epic"), Topic: "agree", IssueType: "task", Description: "d", ParentID: home.ID, Lane: storage.MustParseLane("epic-blocker"),
	})
	gatedEpic := h.createIssue(storage.CreateIssueInput{
		Prefix: "agree", Title: storage.MustParseTitle("Gated epic"),
		Lane: storage.SharedLane, Topic: "agree", IssueType: "epic", Description: "d",
	})
	h.addDependency(gatedEpic.ID, epicBlocker.ID)
	byInherited := h.createIssue(storage.CreateIssueInput{
		Prefix: "agree", Title: storage.MustParseTitle("Under a gated epic"), Topic: "agree", IssueType: "task", Description: "d", ParentID: gatedEpic.ID, Lane: storage.MustParseLane("by-inherited"),
	})

	// What an epic is blocked for, passed down two epics deep: each outer epic
	// holds one reason for itself, an inner epic sits under it, and the row
	// sits in its own lane of the inner epic, so the outer epic's reason is the
	// only one that reaches it.
	underTwo := func(outer storage.CreateIssueInput, title string) (model.Issue, model.Issue) {
		outerEpic := h.createIssue(outer)
		inner := h.createIssue(storage.CreateIssueInput{
			Prefix: "agree", Title: storage.MustParseTitle("Inner of " + title), Lane: storage.SharedLane, Topic: "agree", IssueType: "epic", Description: "d", ParentID: outerEpic.ID,
		})
		row := h.createIssue(storage.CreateIssueInput{
			Prefix: "agree", Title: storage.MustParseTitle("Under " + title), Topic: "agree", IssueType: "task", Description: "d", ParentID: inner.ID, Lane: storage.MustParseLane("own"),
		})
		return outerEpic, row
	}
	designEpic, byEpicDesign := underTwo(storage.CreateIssueInput{
		Prefix: "agree", Title: storage.MustParseTitle("Needs-design epic"), Lane: storage.SharedLane, Topic: "agree", IssueType: "epic", Description: "d", Labels: []string{annotation.NeedsDesignLabel},
	}, "a needs-design epic")
	externalEpic, byEpicExternal := underTwo(storage.CreateIssueInput{
		Prefix: "agree", Title: storage.MustParseTitle("External epic"), Lane: storage.SharedLane, Topic: "agree", IssueType: "epic", Description: "d", Labels: []string{annotation.ExternalLabel},
	}, "an external epic")
	bareEpic, byEpicField := underTwo(storage.CreateIssueInput{
		Prefix: "agree", Title: storage.MustParseTitle("Epic missing its description"), Lane: storage.SharedLane, Topic: "agree", IssueType: "epic",
	}, "an epic missing its description")
	// An epic behind an earlier lane-mate: two epics in one lane of an outer
	// epic, the earlier one holding a child so it is unfinished.
	laneEpic := h.createIssue(storage.CreateIssueInput{
		Prefix: "agree", Title: storage.MustParseTitle("Lane epic"), Lane: storage.SharedLane, Topic: "agree", IssueType: "epic", Description: "d",
	})
	aheadEpic := h.createIssue(storage.CreateIssueInput{
		Prefix: "agree", Title: storage.MustParseTitle("Epic ahead"), Lane: storage.SharedLane, Topic: "agree", IssueType: "epic", Description: "d", ParentID: laneEpic.ID,
	})
	h.createIssue(storage.CreateIssueInput{
		Prefix: "agree", Title: storage.MustParseTitle("Work ahead"), Topic: "agree", IssueType: "task", Description: "d", ParentID: aheadEpic.ID, Lane: storage.MustParseLane("own"),
	})
	behindEpic := h.createIssue(storage.CreateIssueInput{
		Prefix: "agree", Title: storage.MustParseTitle("Epic behind"), Lane: storage.SharedLane, Topic: "agree", IssueType: "epic", Description: "d", ParentID: laneEpic.ID,
	})
	byEpicSibling := h.createIssue(storage.CreateIssueInput{
		Prefix: "agree", Title: storage.MustParseTitle("Under the epic behind"), Topic: "agree", IssueType: "task", Description: "d", ParentID: behindEpic.ID, Lane: storage.MustParseLane("own"),
	})
	innerOf := func(row model.Issue) model.ID {
		rel, err := h.ap.Store.GetRelationsByIDs(h.ctx, []model.ID{row.ID})
		if err != nil {
			t.Fatalf("GetRelationsByIDs(%s): %v", row.ID, err)
		}
		return rel[row.ID].Parent.ID
	}

	// The control: nothing holds it up. Without it, a map populated with
	// `blocked` for every row would satisfy every assertion above it.
	unblocked := h.createIssue(storage.CreateIssueInput{
		Prefix: "agree", Title: storage.MustParseTitle("Workable"), Topic: "agree", IssueType: "task", Description: "d", ParentID: home.ID, Lane: storage.MustParseLane("unblocked"),
	})

	type agreementCase struct {
		kind string
		id   model.ID
		want string
		// fired is text the backlog output must contain for the case to mean
		// anything: it proves the reason this row was seeded for is the reason
		// actually holding it up. Without it a fixture that stopped exercising
		// a kind — a renamed label, a required field that no longer applies —
		// would go on agreeing on "-" and passing.
		fired string
		// refusedFor is the kind the row was seeded with, which a start of it
		// must be refused for, alone; none for the control, whose start lands.
		// The control comes last, so its landed start moves no other row.
		refusedFor []reasonHeld
		// epic is the one the row sits under, whose plan in `lit show` marks it.
		epic model.ID
	}
	via := func(phrase string, epic model.Issue) string { return phrase + " (via epic " + epic.ID.Raw() + ")" }
	cases := []agreementCase{
		{kind: "open dependency", id: byDependency.ID, want: "blocker " + depBlocker.ID.Raw() + " still open", fired: "blocked by: " + depBlocker.ID.Raw(), refusedFor: []reasonHeld{{annotation.OpenDependency, ""}}, epic: home.ID},
		{kind: "epic's open dependency", id: byInherited.ID, want: via("blocker "+epicBlocker.ID.Raw()+" still open", gatedEpic), fired: "blocked by: " + epicBlocker.ID.Raw() + " (via epic " + gatedEpic.ID.Raw() + ")", refusedFor: []reasonHeld{{annotation.OpenDependency, gatedEpic.ID}}, epic: gatedEpic.ID},
		{kind: "earlier sibling pending", id: bySibling.ID, want: "earlier sibling " + firstSibling.ID.Raw() + " still open", fired: "earlier sibling " + firstSibling.ID.Raw() + " still open", refusedFor: []reasonHeld{{annotation.EarlierSiblingPending, ""}}, epic: epic.ID},
		{kind: "epic's earlier sibling pending", id: byEpicSibling.ID, want: via("earlier sibling "+aheadEpic.ID.Raw()+" still open", behindEpic), fired: via("earlier sibling "+aheadEpic.ID.Raw()+" still open", behindEpic), refusedFor: []reasonHeld{{annotation.EarlierSiblingPending, behindEpic.ID}}, epic: behindEpic.ID},
		{kind: "missing required field", id: byMissingField.ID, want: "missing description", fired: "missing description", refusedFor: []reasonHeld{{annotation.MissingField, ""}}, epic: home.ID},
		{kind: "epic's missing required field", id: byEpicField.ID, want: via("missing description", bareEpic), fired: via("missing description", bareEpic), refusedFor: []reasonHeld{{annotation.MissingField, bareEpic.ID}}, epic: innerOf(byEpicField)},
		{kind: "needs design", id: byNeedsDesign.ID, want: annotation.NeedsDesignLabel, fired: annotation.NeedsDesignLabel, refusedFor: []reasonHeld{{annotation.NeedsDesign, ""}}, epic: home.ID},
		{kind: "epic's needs design", id: byEpicDesign.ID, want: via(annotation.NeedsDesignLabel, designEpic), fired: via(annotation.NeedsDesignLabel, designEpic), refusedFor: []reasonHeld{{annotation.NeedsDesign, designEpic.ID}}, epic: innerOf(byEpicDesign)},
		{kind: "external", id: byExternal.ID, want: annotation.ExternalLabel, fired: "blocked: " + annotation.ExternalLabel, refusedFor: []reasonHeld{{annotation.External, ""}}, epic: home.ID},
		{kind: "epic's external", id: byEpicExternal.ID, want: via(annotation.ExternalLabel, externalEpic), fired: via(annotation.ExternalLabel, externalEpic), refusedFor: []reasonHeld{{annotation.External, externalEpic.ID}}, epic: innerOf(byEpicExternal)},
		{kind: "nothing", id: unblocked.ID, want: "-", epic: home.ID},
	}
	// Every kind the registry calls blocking has a row here held for it, and
	// one held for it by an epic above, so a kind it adds fails this test until
	// the fixture seeds both, rather than passing unseen.
	for _, kind := range blockingKinds() {
		for _, passed := range []bool{false, true} {
			if !slices.ContainsFunc(cases, func(tc agreementCase) bool {
				return len(tc.refusedFor) == 1 && tc.refusedFor[0].kind == kind && (tc.refusedFor[0].via != "") == passed
			}) {
				t.Errorf("blocking kind %s (passed down: %t) has no row in this fixture", kind, passed)
			}
		}
	}
	for _, tc := range cases {
		t.Run(tc.kind, func(t *testing.T) {
			fromBacklog, rendered := blockedCellFromBacklog(h, tc.id)
			if tc.fired != "" && !strings.Contains(rendered, tc.fired) {
				t.Fatalf("the %s reason never fired for %s, so agreeing about it proves nothing "+
					"— wanted %q in:\n%s", tc.kind, tc.id, tc.fired, rendered)
			}
			fromLS := blockedCellFromLS(h, tc.id)
			if fromLS != fromBacklog {
				t.Errorf("blocked cell for %s (%s): ls says %q, backlog says %q — one column name, "+
					"two answers\nbacklog output:\n%s", tc.id, tc.kind, fromLS, fromBacklog, rendered)
			}
			if fromLS != tc.want {
				t.Errorf("blocked cell for %s (%s) = %q on both surfaces, want %q — they agree on "+
					"the wrong answer", tc.id, tc.kind, fromLS, tc.want)
			}
			if got := epicPlanBlockingKinds(h, tc.epic, tc.id); !slices.Equal(got, tc.refusedFor) {
				t.Errorf("epic plan marks %s (%s) blocked for %v, want %v — the column says %q",
					tc.id, tc.kind, got, tc.refusedFor, fromLS)
			}
			if got := startRefusalKinds(h, tc.id); !slices.Equal(got, tc.refusedFor) {
				t.Errorf("start %s (%s) refused for %v, want %v — the column says %q",
					tc.id, tc.kind, got, tc.refusedFor, fromLS)
			}
		})
	}
}

// TestBlockedColumnOnListIsTheRegistrysVerdictNotTheEdges states the same rule
// as the narrowest regression it prevents, on `lit ls`. The row here carries NO
// dependency edge, so a dependency-only predicate —
// `len(liveIssues(rel.BlockedBy)) > 0` — could only ever answer "-" for it.
//
// It exists beside the agreement test because agreement is satisfiable from
// either side: if a future change made `lit backlog` answer the dependency-only
// question too, both surfaces would agree on "-" and only this assertion would
// notice the column had quietly gone back to meaning less.
func TestBlockedColumnOnListIsTheRegistrysVerdictNotTheEdges(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epic := h.createIssue(storage.CreateIssueInput{Prefix: "edge", Title: storage.MustParseTitle("Epic"), Lane: storage.SharedLane, Topic: "edge", IssueType: "epic"})
	first := h.createIssue(storage.CreateIssueInput{Prefix: "edge", Title: storage.MustParseTitle("First"), Lane: storage.SharedLane, Topic: "edge", IssueType: "task", ParentID: epic.ID})
	gated := h.createIssue(storage.CreateIssueInput{Prefix: "edge", Title: storage.MustParseTitle("Second"), Lane: storage.SharedLane, Topic: "edge", IssueType: "task", ParentID: epic.ID})

	detail, err := h.ap.Store.GetIssueDetail(h.ctx, gated.ID)
	if err != nil {
		t.Fatalf("GetIssueDetail(%s): %v", gated.ID, err)
	}
	if len(detail.BlockedBy) != 0 {
		t.Fatalf("%s has %d dependency edges; this test is only meaningful with none, "+
			"since the old predicate read exactly those", gated.ID, len(detail.BlockedBy))
	}

	want := "earlier sibling " + first.ID.Raw() + " still open"
	if got := blockedCellFromLS(h, gated.ID); got != want {
		t.Errorf("ls blocked cell for %s = %q, want %q: it is gated by earlier sibling %s, which "+
			"the annotation registry reports and dependency edges cannot",
			gated.ID, got, want, first.ID)
	}
	if got := blockedCellFromLS(h, first.ID); got != "-" {
		t.Errorf("ls blocked cell for %s = %q, want %q — the ungated sibling proves the cell is "+
			"computed rather than set for every row in an epic", first.ID, got, "-")
	}
}
