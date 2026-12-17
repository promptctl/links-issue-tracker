package cli

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/annotation"
	"github.com/promptctl/links-issue-tracker/internal/claims"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// requireInheritedDependency fails unless every dependency annotation on the
// gathered row for id is an epic's edge passed down, onto dep, and there is
// at least one: it returns the epics they name, nearest first.
func requireInheritedDependency(t *testing.T, rows []annotation.AnnotatedIssue, id, dep model.ID) []model.ID {
	t.Helper()
	row := findRow(rows, id)
	var got []annotation.Annotation
	var via []model.ID
	for _, ann := range row.Annotations {
		if ann.Kind == annotation.OpenDependency {
			got = append(got, ann)
			via = append(via, ann.Via)
		}
	}
	if len(got) == 0 || slices.ContainsFunc(got, func(ann annotation.Annotation) bool {
		return ann.Via == "" || ann.Message != dep.Raw()
	}) {
		t.Fatalf("%s dependency annotations = %v, want only epics' edges onto %s", id, got, dep)
	}
	return via
}

// A blocked-by edge onto an epic holds back every child of that epic, in every
// lane. The children sit in two lanes on purpose: the same-lane sibling gate
// already serializes one lane behind its first child, so blocking only that
// first child would hold a one-lane epic and let a second lane straight
// through. The gate is ranked below both children, so rank cannot be what holds
// them.
func TestBlockedEpicGatesEveryLaneOfItsChildren(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epic := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("Epic"), Lane: storage.DefaultLane, Topic: "epic-block", IssueType: "epic"})
	laneA := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("lane a"), Topic: "epic-block", IssueType: "task", ParentID: epic.ID, Lane: storage.MustParseLane("a")})
	laneB := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("lane b"), Topic: "epic-block", IssueType: "task", ParentID: epic.ID, Lane: storage.MustParseLane("b")})
	gates := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("Gates"), Lane: storage.DefaultLane, Topic: "gate", IssueType: "epic"})
	gate := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("gate"), Lane: storage.DefaultLane, Topic: "gate", IssueType: "task", ParentID: gates.ID})
	h.addDependency(epic.ID, gate.ID)

	pullable := h.runPullableAnnotated(workableFilter{})
	if containsID(pullable, laneA.ID) || containsID(pullable, laneB.ID) {
		t.Fatalf("children of a blocked epic are pullable: got=%v", ids(pullable))
	}
	workable := h.runWorkableAnnotated(workableFilter{}, 0)
	requireInheritedDependency(t, workable, laneA.ID, gate.ID)
	requireInheritedDependency(t, workable, laneB.ID, gate.ID)
	if pick := h.runNextRow(); pick.ID != gate.ID {
		t.Fatalf("next = %q, want the gate %q — the only unblocked row", pick.ID, gate.ID)
	}

	// The gate holds every child, so it is the epic's line: said once, on the
	// epic's header, and each child reads blocked without repeating it.
	text := h.runWorkableText()
	if want := "blocked by: " + gate.ID.Raw(); strings.Count(text, want) != 1 {
		t.Fatalf("backlog should name the inherited gate once, on the epic's header, as %q; got:\n%s", want, text)
	}
	for _, child := range []model.ID{laneA.ID, laneB.ID} {
		if got := rowVerdictOf(t, text, child); got != "blocked" {
			t.Fatalf("%s reads %q under an epic blocked by %s, want blocked; got:\n%s", child, got, gate.ID, text)
		}
		if got := headerAbove(t, text, child); got != epic.ID {
			t.Fatalf("%s sits under %q, want the blocked epic %s whose header names the gate; got:\n%s", child, got, epic.ID, text)
		}
	}
	if got := rowVerdictOf(t, text, gate.ID); got != "ready" {
		t.Fatalf("the gate %s reads %q, want ready — it is what next serves; got:\n%s", gate.ID, got, text)
	}
	if !unblocksLineNames(text, laneA.ID) || !unblocksLineNames(text, laneB.ID) {
		t.Fatalf("the gate's row should say closing it unblocks both children; got:\n%s", text)
	}
	if strings.Contains(text, "blocked: depends on") {
		t.Fatalf("an inherited dependency belongs on the \"blocked by:\" line alone; got:\n%s", text)
	}

	h.closeIssue(gate.ID, "done")
	pullable = h.runPullableAnnotated(workableFilter{})
	if !containsID(pullable, laneA.ID) || !containsID(pullable, laneB.ID) {
		t.Fatalf("closing the gate should free both lanes: got=%v", ids(pullable))
	}
}

// The gate reaches every depth: an epic nested under the blocked epic is under
// it too. Every edge that holds an issue is a reason of its own, naming where
// it lives, because each is cut where it lives: an issue under two epics that
// both gate on one ticket names both, and a child that also depends on it
// directly names its own edge beside them.
func TestBlockedEpicGatesNestedEpicsAndNamesEveryEdge(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	outer := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("Outer"), Lane: storage.DefaultLane, Topic: "epic-block", IssueType: "epic"})
	inner := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("Inner"), Lane: storage.DefaultLane, Topic: "epic-block", IssueType: "epic", ParentID: outer.ID})
	deep := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("deep"), Topic: "epic-block", IssueType: "task", ParentID: inner.ID, Lane: storage.MustParseLane("a")})
	direct := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("direct"), Topic: "epic-block", IssueType: "task", ParentID: inner.ID, Lane: storage.MustParseLane("b")})
	gates := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("Gates"), Lane: storage.DefaultLane, Topic: "gate", IssueType: "epic"})
	gate := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("gate"), Lane: storage.DefaultLane, Topic: "gate", IssueType: "task", ParentID: gates.ID})
	h.addDependency(outer.ID, gate.ID)
	h.addDependency(inner.ID, gate.ID)
	h.addDependency(direct.ID, gate.ID)

	workable := h.runWorkableAnnotated(workableFilter{}, 0)
	if via := requireInheritedDependency(t, workable, deep.ID, gate.ID); !slices.Equal(via, []model.ID{inner.ID, outer.ID}) {
		t.Fatalf("%s names the gate via %v, want via each epic that holds it, nearest first: %v", deep.ID, via, []model.ID{inner.ID, outer.ID})
	}
	var got []string
	for _, reason := range ClassifyReadiness(findRow(workable, direct.ID).Annotations).BlockingReasons() {
		got = append(got, reason.Phrase())
	}
	want := []string{
		"blocker " + gate.ID.Raw() + " still open",
		"blocker " + gate.ID.Raw() + " still open (via epic " + inner.ID.Raw() + ")",
		"blocker " + gate.ID.Raw() + " still open (via epic " + outer.ID.Raw() + ")",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("%s blocking reasons = %q, want its own edge and each epic's: %q", direct.ID, got, want)
	}
}

// dependThenReparent reaches a blocked-by edge between an issue and its ancestor
// the one way it still can be reached: the store refuses that edge outright,
// so childID is detached from parentID while the edge is written and put back
// after. Readiness has to stay correct over the shape a reparent leaves.
func (h readyTestHarness) dependThenReparent(dependentID, dependencyID, childID, parentID model.ID) {
	h.t.Helper()
	if err := h.ap.Store.ClearParent(h.ctx, childID); err != nil {
		h.t.Fatalf("ClearParent(%s) error = %v", childID, err)
	}
	h.addDependency(dependentID, dependencyID)
	if _, err := h.ap.Store.SetParent(h.ctx, storage.SetParentInput{ChildID: childID, ParentID: parentID, CreatedBy: "agent"}); err != nil {
		h.t.Fatalf("SetParent(%s under %s) error = %v", childID, parentID, err)
	}
}

// An epic's blocker holds back every issue under the epic except one the
// blocker waits on itself, directly or through other issues, because holding
// that one back would leave the two waiting on each other forever. Every
// workspace below was reachable through `lit dep add`, `lit parent set`,
// `lit parent clear`, `lit rank` or a lane change. The exception is read from
// the workspace as it is, so each case is stated as its final shape. held maps
// a row to the one blocker it must inherit; every other row inherits none, and
// pullable lists rows that must be startable.
func TestAnEpicsBlockerHoldsBackNothingItWaitsOn(t *testing.T) {
	t.Parallel()
	// held is checked over every row, and again over the rows labeled view
	// when it is set, so a blocker no row's epic names is settled too.
	type expectation struct {
		held     map[model.ID]model.ID
		pullable []model.ID
		view     string
	}
	task := func(h readyTestHarness, title string, parent model.ID, lane string) model.Issue {
		return h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle(title), Topic: "epic-block", IssueType: "task", ParentID: parent, Lane: storage.MustParseLane(lane)})
	}
	epic := func(h readyTestHarness, title string, parent model.ID) model.Issue {
		return h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle(title), Lane: storage.DefaultLane, Topic: "epic-block", IssueType: "epic", ParentID: parent})
	}
	// outer holds inner, whose first and second share lane a, and other in its
	// own lane.
	nested := func(h readyTestHarness) (outer, inner, first, second, other model.Issue) {
		outer = epic(h, "Outer", "")
		inner = epic(h, "Inner", outer.ID)
		first = task(h, "first", inner.ID, "a")
		second = task(h, "second", inner.ID, "a")
		other = task(h, "other", outer.ID, "other")
		return
	}
	cases := []struct {
		name  string
		build func(h readyTestHarness) expectation
	}{
		{"a leaf blocks its outer epic behind a lane-mate", func(h readyTestHarness) expectation {
			outer, inner, first, second, other := nested(h)
			h.dependThenReparent(outer.ID, second.ID, inner.ID, outer.ID)
			return expectation{held: map[model.ID]model.ID{other.ID: second.ID}, pullable: []model.ID{first.ID}}
		}},
		{"that leaf also depends on another child of the epic", func(h readyTestHarness) expectation {
			outer, inner, first, second, other := nested(h)
			h.dependThenReparent(outer.ID, second.ID, inner.ID, outer.ID)
			h.addDependency(second.ID, other.ID)
			return expectation{pullable: []model.ID{first.ID, other.ID}}
		}},
		{"a nested epic blocks its outer epic", func(h readyTestHarness) expectation {
			outer, inner, first, _, other := nested(h)
			h.dependThenReparent(outer.ID, inner.ID, inner.ID, outer.ID)
			return expectation{held: map[model.ID]model.ID{other.ID: inner.ID}, pullable: []model.ID{first.ID}}
		}},
		{"the outer epic blocks a nested epic", func(h readyTestHarness) expectation {
			outer, inner, first, _, other := nested(h)
			h.dependThenReparent(inner.ID, outer.ID, inner.ID, outer.ID)
			return expectation{pullable: []model.ID{first.ID, other.ID}}
		}},
		{"a gate that depends on a child of the epic it blocks", func(h readyTestHarness) expectation {
			e := epic(h, "E", "")
			c1 := task(h, "c1", e.ID, "a")
			c2 := task(h, "c2", e.ID, "b")
			g := task(h, "gate", epic(h, "G", "").ID, "")
			h.addDependency(e.ID, g.ID)
			h.addDependency(g.ID, c1.ID)
			return expectation{held: map[model.ID]model.ID{c2.ID: g.ID}, pullable: []model.ID{c1.ID}}
		}},
		{"a leaf blocks the nested epic ahead of it in its lane", func(h readyTestHarness) expectation {
			e0 := epic(h, "E0", "")
			e1 := epic(h, "E1", e0.ID)
			c := task(h, "c", e1.ID, "")
			b := task(h, "b", e0.ID, "")
			h.addDependency(e1.ID, b.ID)
			return expectation{pullable: []model.ID{c.ID}}
		}},
		{"two epics each blocked by a child of the other", func(h readyTestHarness) expectation {
			e := epic(h, "E", "")
			c := task(h, "c", e.ID, "")
			e2 := epic(h, "E2", "")
			c2 := task(h, "c2", e2.ID, "")
			h.addDependency(e.ID, c2.ID)
			h.addDependency(e2.ID, c.ID)
			return expectation{pullable: []model.ID{c.ID, c2.ID}}
		}},
		// g waits on x, and x's own gate h is dropped because h waits on x, so
		// the dropped link never carries g on to s: g holds s back, also in a
		// view that shows s alone.
		{"a dropped blocker carries no wait further", func(h readyTestHarness) expectation {
			e := epic(h, "E", "")
			s := task(h, "s", e.ID, "")
			f := epic(h, "F", "")
			x := task(h, "x", f.ID, "")
			gates := epic(h, "G", "")
			g := task(h, "g", gates.ID, "g")
			gh := task(h, "h", gates.ID, "h")
			h.addDependency(e.ID, g.ID)
			h.addDependency(f.ID, gh.ID)
			h.addDependency(g.ID, x.ID)
			h.addDependency(gh.ID, x.ID)
			h.addDependency(gh.ID, s.ID)
			h.setLabels(s.ID, "shown")
			return expectation{held: map[model.ID]model.ID{s.ID: g.ID}, pullable: []model.ID{x.ID}, view: "shown"}
		}},
		// z waits on epic k, and k stands behind l in their lane, so k's child
		// waits on l too: what holds an epic back holds back what is under it.
		// l depends on c, so z waits on c, and E1's gate z holding c back would
		// close the loop z → k → k child → l → c → z. It does not.
		{"an epic's lane-mate is what the epic's children wait on", func(h readyTestHarness) expectation {
			e0 := epic(h, "E0", "")
			l := task(h, "l", e0.ID, "")
			k := epic(h, "K", e0.ID)
			task(h, "k child", k.ID, "")
			e1 := epic(h, "E1", "")
			c := task(h, "c", e1.ID, "")
			z := task(h, "z", epic(h, "Z", "").ID, "")
			h.addDependency(z.ID, k.ID)
			h.addDependency(l.ID, c.ID)
			h.addDependency(e1.ID, z.ID)
			return expectation{pullable: []model.ID{c.ID}}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newReadyTestHarness(t)
			want := tc.build(h)
			rows := h.runWorkableAnnotated(workableFilter{}, 0)
			if want.view != "" {
				rows = append(rows, h.runWorkableAnnotated(workableFilter{Labels: []string{want.view}}, 0)...)
			}
			for _, row := range rows {
				var got []string
				for _, ann := range row.Annotations {
					if ann.Kind == annotation.OpenDependency && ann.Via != "" {
						got = append(got, ann.Message)
					}
				}
				var wantGates []string
				if gate, held := want.held[row.ID]; held {
					wantGates = []string{gate.Raw()}
				}
				if !slices.Equal(got, wantGates) {
					t.Fatalf("%s inherits %v, want %v", row.ID, got, wantGates)
				}
			}
			// No issue, epics included, is ever its own blocker.
			all, err := h.ap.Store.ListIssues(h.ctx, storage.ListIssuesFilter{})
			if err != nil {
				t.Fatalf("ListIssues error = %v", err)
			}
			annotated, err := annotateIssues(h.ctx, h.ap.Store, nil, all)
			if err != nil {
				t.Fatalf("annotateIssues error = %v", err)
			}
			for _, row := range annotated.rows {
				for _, ann := range row.Annotations {
					if ann.Kind == annotation.OpenDependency && ann.Via != "" && ann.Message == row.ID.Raw() {
						t.Fatalf("%s inherits itself", row.ID)
					}
				}
			}
			pullable := h.runPullableAnnotated(workableFilter{})
			for _, id := range want.pullable {
				if !containsID(pullable, id) {
					t.Fatalf("pullable = %v, want %s among them", ids(pullable), id)
				}
			}
			// A blocker readiness drops closes no loop, so lit doctor, reading
			// the same links, finds none either.
			loops, err := findWaitLoops(h.ctx, h.ap.Store)
			if err != nil {
				t.Fatalf("findWaitLoops error = %v", err)
			}
			if len(loops) != 0 {
				t.Fatalf("findWaitLoops = %v, want none", loops)
			}
		})
	}
}

// Focus on a leaf of a blocked epic puts the epic's gate on the path, so the
// focused queue offers the gate instead of a goal nobody can start.
func TestFocusOnAChildOfABlockedEpicReachesTheGate(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epic := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("Epic"), Lane: storage.DefaultLane, Topic: "epic-block", IssueType: "epic"})
	goal := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("goal"), Lane: storage.DefaultLane, Topic: "epic-block", IssueType: "task", ParentID: epic.ID})
	other := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("Other"), Lane: storage.DefaultLane, Topic: "other", IssueType: "epic"})
	_ = h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("elsewhere"), Lane: storage.DefaultLane, Topic: "other", IssueType: "task", ParentID: other.ID})
	gates := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("Gates"), Lane: storage.DefaultLane, Topic: "gate", IssueType: "epic"})
	gate := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("gate"), Lane: storage.DefaultLane, Topic: "gate", IssueType: "task", ParentID: gates.ID})
	h.addDependency(epic.ID, gate.ID)
	h.setLabels(goal.ID, FocusLabel)

	path, err := storeFocusPath(t, h.ctx, h.ap.Store)
	if err != nil {
		t.Fatalf("fetchFocusPathGoals error = %v", err)
	}
	if path[gate.ID] != goal.ID {
		t.Fatalf("focus path = %v, want the epic's gate %s attributed to goal %s", path, gate.ID, goal.ID)
	}
	if pick := h.runNextRow(); pick.ID != gate.ID {
		t.Fatalf("focused next = %q, want the gate %q", pick.ID, gate.ID)
	}
}

// Routing treats the epic's gate as a dependency of the epic's lanes. A checkout
// holding a lane of the blocked epic is offered the gate as on-path work through
// step 1b, and a checkout that holds only a finished lane of the epic is offered
// it through step 2b. It is never handed the unrelated ready ticket ranked above
// the gate, and never the gated child it would have been handed before the gate
// held.
func TestRouteNextTreatsAnEpicsGateAsOnPath(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epic := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("Epic"), Lane: storage.DefaultLane, Topic: "epic-block", IssueType: "epic"})
	done := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("done"), Topic: "epic-block", IssueType: "task", ParentID: epic.ID, Lane: storage.MustParseLane("done")})
	h.transition(done.ID, model.Start{Assignee: "tester"})
	h.transition(done.ID, model.Done{})
	gated := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("gated"), Topic: "epic-block", IssueType: "task", ParentID: epic.ID, Lane: storage.MustParseLane("gated")})
	other := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("Other"), Lane: storage.DefaultLane, Topic: "other", IssueType: "epic"})
	_ = h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("unrelated"), Lane: storage.DefaultLane, Topic: "other", IssueType: "task", ParentID: other.ID})
	gates := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("Gates"), Lane: storage.DefaultLane, Topic: "gate", IssueType: "epic"})
	gate := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("gate"), Lane: storage.DefaultLane, Topic: "gate", IssueType: "task", ParentID: gates.ID})
	h.addDependency(epic.ID, gate.ID)
	rows, details, epics := h.gather()
	doneLane := model.LaneOf(done, &epic)
	gatedLane := laneOf(t, details, rowByID(t, rows, gated.ID))

	t.Run("holding the gated lane", func(t *testing.T) {
		standings := claims.Standings{doneLane: heldBy(selfAttribution), gatedLane: heldBy(selfAttribution)}
		outcome := routeNext(rows, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, storage.IssueCriteria{})
		// An epic's gate reaches us through step 1b, so it arrives as the
		// dependency outcome and says what it unblocks.
		served, ok := outcome.(ServedFromDependency)
		if !ok || served.Row.ID != gate.ID {
			t.Fatalf("routeNext = %#v (%T), want ServedFromDependency serving the gate %s", outcome, outcome, gate.ID)
		}
		if served.Gates != gated.ID {
			t.Fatalf("served.Gates = %q, want %q — an epic's gate reaches us through the gated child, and a non-empty id is not the assertion: the dependency naming itself would satisfy that", served.Gates, gated.ID)
		}
	})
	t.Run("holding only the epic", func(t *testing.T) {
		standings := claims.Standings{doneLane: heldBy(selfAttribution)}
		outcome := routeNext(rows, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, storage.IssueCriteria{})
		// The gated child sits in a lane we do not hold, so the gate reaches us
		// through step 2b rather than 1b — and still ahead of the unrelated
		// ticket the pool would serve once the epic is exhausted.
		served, ok := outcome.(ServedFromDependency)
		if !ok || served.Row.ID != gate.ID {
			t.Fatalf("routeNext = %#v (%T), want ServedFromDependency serving the gate %s", outcome, outcome, gate.ID)
		}
		if served.Gates != gated.ID {
			t.Fatalf("served.Gates = %q, want %q", served.Gates, gated.ID)
		}
	})
}

// When the dependency on a checkout's path is an epic, the work that clears it
// sits under it: an epic cannot be started, and the gather never returns one as
// a row. Routing therefore descends to the epic's ready ticket, at any depth,
// and serves it as on-path work, naming the epic and the row it frees. When
// nothing under the epic is this checkout's to take, it still reports
// exhaustion naming the epic. Either way it never hops to the unrelated ready
// ticket.
func TestRouteNextDescendsAnEpicBlockerToItsWorkableChild(t *testing.T) {
	t.Parallel()
	for depth := 1; depth <= 2; depth++ {
		t.Run(fmt.Sprintf("the ready ticket %d epic(s) down", depth), func(t *testing.T) {
			h := newReadyTestHarness(t)
			other := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("Other"), Lane: storage.DefaultLane, Topic: "other", IssueType: "epic"})
			_ = h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("unrelated"), Lane: storage.DefaultLane, Topic: "other", IssueType: "task", ParentID: other.ID})
			epicB := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("B"), Lane: storage.DefaultLane, Topic: "epic-block", IssueType: "epic"})
			b1 := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("b1"), Topic: "epic-block", IssueType: "task", ParentID: epicB.ID, Lane: storage.MustParseLane("b1")})
			h.transition(b1.ID, model.Start{Assignee: "tester"})
			h.transition(b1.ID, model.Done{})
			b2 := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("b2"), Topic: "epic-block", IssueType: "task", ParentID: epicB.ID, Lane: storage.MustParseLane("b2")})
			epicA := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("A"), Lane: storage.DefaultLane, Topic: "epic-block", IssueType: "epic"})
			parent := epicA.ID
			for level := 1; level < depth; level++ {
				parent = h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("nested"), Lane: storage.DefaultLane, Topic: "epic-block", IssueType: "epic", ParentID: parent}).ID
			}
			a1 := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("a1"), Lane: storage.DefaultLane, Topic: "epic-block", IssueType: "task", ParentID: parent})
			h.addDependency(epicB.ID, epicA.ID)

			rows, details, epics := h.gather()
			requireInheritedDependency(t, rows, b2.ID, epicA.ID)
			bLane := laneOf(t, details, rowByID(t, rows, b2.ID))
			aLane := laneOf(t, details, rowByID(t, rows, a1.ID))

			outcome := routeNext(rows, details, epics, claims.Standings{bLane: heldBy(selfAttribution)}, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, storage.IssueCriteria{})
			served, ok := outcome.(ServedFromDependency)
			if !ok || served.Row.ID != a1.ID {
				t.Fatalf("routeNext = %#v (%T), want ServedFromDependency serving %s, the ready ticket under the blocking epic %s", outcome, outcome, a1.ID, epicA.ID)
			}
			if served.Gates != b2.ID || served.Blocker != epicA.ID {
				t.Fatalf("served gates %q through %q, want %q through %q — a1 has no edge to b2, so the pick must name the epic between them", served.Gates, served.Blocker, b2.ID, epicA.ID)
			}
			if served.Lane != aLane {
				t.Fatalf("served.Lane = %v, want %v, the lane a start of %s would claim", served.Lane, aLane, a1.ID)
			}

			// With a1 held elsewhere epic B is exhausted, and the unrelated ready
			// ticket is served past it — beside the exhaustion, which is what
			// this half reads.
			held := claims.Standings{bLane: heldBy(selfAttribution), aLane: heldBy(otherAttribution)}
			past, ok := routeNext(rows, details, epics, held, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, storage.IssueCriteria{}).(ServedPastExhaustion)
			if !ok {
				t.Fatalf("with %s's lane held elsewhere, routeNext did not serve past the exhausted epic", a1.ID)
			}
			exhausted := past.Exhaustion
			blockers := make([]model.ID, len(exhausted.Blocked))
			for i, b := range exhausted.Blocked {
				blockers[i] = b.ID
			}
			if !slices.Equal(exhausted.Epics, []model.ID{epicB.ID}) || !slices.Equal(blockers, []model.ID{epicA.ID}) {
				t.Fatalf("Exhausted = epics %v blocked on %v, want epic %s blocked on %s", exhausted.Epics, blockers, epicB.ID, epicA.ID)
			}
			// The epic is read through the work under it: its one ticket is held
			// elsewhere, so it is held, not outside the view — the epic's own
			// row is never gathered, and reading that would repeat the bug.
			if kind := readingOf(t, exhausted.Blocked[0]).Kind; kind != reachHeldFresh {
				t.Fatalf("blocker %s classified as %v, want reachHeldFresh (%s is held by another checkout)", epicA.ID, kind, a1.ID)
			}

			// Holding only b1's closed lane, b2 is ours by epic but not by lane,
			// so step 1b does not look at it and step 2b does. a1 is free, so it
			// is served — a1, the ticket `lit start` can act on, not A, which
			// cannot be started, with A named as what gates b2.
			b1Lane := model.LaneOf(b1, &epicB)
			served, ok = routeNext(rows, details, epics, claims.Standings{b1Lane: heldBy(selfAttribution)}, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, storage.IssueCriteria{}).(ServedFromDependency)
			if !ok || served.Row.ID != a1.ID || served.Gates != b2.ID || served.Blocker != epicA.ID {
				t.Fatalf("holding only %s's lane, routeNext = %#v, want step 2b serving %s through %s for %s", b1.ID, served, a1.ID, epicA.ID, b2.ID)
			}
		})
	}
}

// A ticket under an epic carrying a blocking label is held back, and comes
// free with no step of its own: when the label leaves the epic, and when the
// ticket leaves the epic.
func TestAnEpicsBlockLiftsWithNoStepOnItsChild(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	held := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("Held"), Lane: storage.DefaultLane, Topic: "epic-block", IssueType: "epic", Labels: []string{annotation.NeedsDesignLabel}})
	free := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("Free"), Lane: storage.DefaultLane, Topic: "epic-block", IssueType: "epic"})
	child := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("child"), Topic: "epic-block", IssueType: "task", ParentID: held.ID, Lane: storage.MustParseLane("a")})
	pullable := func(want bool, when string) {
		t.Helper()
		if got := containsID(h.runPullableAnnotated(workableFilter{}), child.ID); got != want {
			t.Fatalf("%s: %s pullable = %v, want %v", when, child.ID, got, want)
		}
	}
	pullable(false, "under a needs-design epic")
	if _, err := h.ap.Store.Apply(h.ctx, held.ID, storage.RemoveLabel{Name: annotation.NeedsDesignLabel, Actor: "agent"}); err != nil {
		t.Fatalf("remove the epic's label: %v", err)
	}
	pullable(true, "the epic's label removed")
	if _, err := h.ap.Store.Apply(h.ctx, held.ID, storage.AddLabel{Name: annotation.NeedsDesignLabel, Actor: "agent"}); err != nil {
		t.Fatalf("label the epic again: %v", err)
	}
	pullable(false, "the epic labeled again")
	if _, err := h.ap.Store.SetParent(h.ctx, storage.SetParentInput{ChildID: child.ID, ParentID: free.ID, CreatedBy: "agent"}); err != nil {
		t.Fatalf("move the child out: %v", err)
	}
	pullable(true, "moved out from under the epic")
}

// A required field holds an epic back only where an epic can hold it: an epic
// has no status, so a policy requiring any field a status writes holds back
// none of its children.
func TestARequiredFieldAnEpicCannotHoldPassesNothingDown(t *testing.T) {
	t.Parallel()
	for _, field := range []string{"status", "closed_at", "resolution", "redirect_target"} {
		t.Run(field, func(t *testing.T) {
			t.Parallel()
			h := newReadyTestHarness(t)
			h.writeReadyConfig(field)
			epic := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("Epic"), Lane: storage.DefaultLane, Topic: "epic-block", IssueType: "epic"})
			child := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("child"), Topic: "epic-block", IssueType: "task", ParentID: epic.ID, Lane: storage.MustParseLane("a")})
			if annotations := findRow(h.runWorkableAnnotated(workableFilter{}, 0), child.ID).Annotations; slices.ContainsFunc(annotations, func(ann annotation.Annotation) bool { return ann.Via == epic.ID }) {
				t.Fatalf("%s is held back by a %s its epic cannot have: %v", child.ID, field, annotations)
			}
		})
	}
}

// A reason passed down for a gate settleWaits never settled could close a wait
// loop with nothing to show for it, so holdsBack refuses to answer for one
// rather than reading the missing settlement as "holds it back".
func TestHoldsBackRefusesAGateThatWasNeverSettled(t *testing.T) {
	t.Parallel()
	held := heldAncestry{waitsOn: map[model.ID]map[model.ID]bool{"gate-settled": {"gate-settled": true}}}
	child := storage.IssueRelations{Issue: model.Issue{ID: "gate-child"}}
	if !held.holdsBack("gate-settled", child) {
		t.Fatalf("holdsBack(settled gate, a child it does not wait on) = false, want true")
	}
	defer func() {
		if recover() == nil {
			t.Fatalf("holdsBack answered for a gate that was never settled")
		}
	}()
	held.holdsBack("gate-unsettled", child)
}

// A label an epic carries holds every row beneath it, nested epics included, so
// the backlog says it once, on the epic's header, and no row repeats it. Each
// row still reads blocked: the verdict is the row's, the reason the epic's.
func TestAnEpicsBlockingLabelIsSaidOnceOnItsHeader(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	outer := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("Outer"), Lane: storage.DefaultLane, Topic: "label", IssueType: "epic", Labels: []string{annotation.NeedsDesignLabel}})
	first := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("first"), Topic: "label", IssueType: "task", ParentID: outer.ID, Lane: storage.MustParseLane("a")})
	second := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("second"), Topic: "label", IssueType: "task", ParentID: outer.ID, Lane: storage.MustParseLane("b")})
	inner := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("Inner"), Lane: storage.DefaultLane, Topic: "label", IssueType: "epic", ParentID: outer.ID})
	nested := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("nested"), Lane: storage.DefaultLane, Topic: "label", IssueType: "task", ParentID: inner.ID})

	text := h.runWorkableText()
	if got := strings.Count(text, "blocked: "+annotation.NeedsDesignLabel); got != 1 {
		t.Fatalf("%q appears %d times, want once — on %s's header, which holds every row beneath it:\n%s", "blocked: "+annotation.NeedsDesignLabel, got, outer.ID, text)
	}
	for _, row := range []model.ID{first.ID, second.ID, nested.ID} {
		if got := rowVerdictOf(t, text, row); got != "blocked" {
			t.Errorf("%s reads %q under an epic labelled %s, want blocked:\n%s", row, got, annotation.NeedsDesignLabel, text)
		}
		if got := rowContext(text, row); strings.Contains(got, annotation.NeedsDesignLabel) {
			t.Errorf("%s repeats its epic's label as %q; the header above it already says it:\n%s", row, got, text)
		}
	}
	if got := headerAbove(t, text, nested.ID); got != inner.ID {
		t.Errorf("%s sits under %q, want %s, nested under %s:\n%s", nested.ID, got, inner.ID, outer.ID, text)
	}
	// On the epic's own line, "via epic <it>" would only repeat the line it
	// sits on, and no row repeats the reason, so the suffix appears nowhere.
	if via := "(via epic " + outer.ID.Raw() + ")"; strings.Contains(text, via) {
		t.Errorf("%q is printed; %s's header words the label as its own:\n%s", via, outer.ID, text)
	}
}

// A row's own reason is not its epic's, even when both say the same thing:
// clearing the epic's label leaves the row's own label holding it, so the
// header saying the epic's does not say the row's.
func TestARowsOwnReasonIsSaidBesideTheSameReasonOnItsHeader(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epic := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("Epic"), Lane: storage.DefaultLane, Topic: "own", IssueType: "epic", Labels: []string{annotation.NeedsDesignLabel}})
	plain := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("plain"), Topic: "own", IssueType: "task", ParentID: epic.ID, Lane: storage.MustParseLane("a")})
	labelled := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("labelled"), Topic: "own", IssueType: "task", ParentID: epic.ID, Lane: storage.MustParseLane("b"), Labels: []string{annotation.NeedsDesignLabel}})

	text := h.runWorkableText()
	if got := rowContext(text, labelled.ID); !strings.Contains(got, "blocked: "+annotation.NeedsDesignLabel) {
		t.Errorf("%s states %q, want its own %s beneath it — the header says only %s's:\n%s", labelled.ID, got, annotation.NeedsDesignLabel, epic.ID, text)
	}
	if got := rowContext(text, plain.ID); strings.Contains(got, annotation.NeedsDesignLabel) {
		t.Errorf("%s states %q; it carries only its epic's label, which the header says:\n%s", plain.ID, got, text)
	}
}

// What an epic's header says holds for every row beneath it, so a reason the
// epic passes to only some of its rows is not the header's to say. An epic
// blocked by one of its own leaves does not hold that leaf, nor the lane-mate
// ahead of it; the reason stays on the row it holds, naming the epic it came
// through, and the rows it spares read as their own reasons make them.
func TestAReasonSomeRowsAreSparedStaysOnTheRowsItHolds(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	// The held row ranks first in the epic's run, so the header cannot be read
	// off whichever row opens the run: only a reason every row carries is the
	// header's.
	outer := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("Outer"), Lane: storage.DefaultLane, Topic: "spare", IssueType: "epic"})
	other := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("other"), Topic: "spare", IssueType: "task", ParentID: outer.ID, Lane: storage.MustParseLane("other")})
	inner := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("Inner"), Lane: storage.DefaultLane, Topic: "spare", IssueType: "epic", ParentID: outer.ID})
	first := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("first"), Topic: "spare", IssueType: "task", ParentID: inner.ID, Lane: storage.MustParseLane("a")})
	second := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("second"), Topic: "spare", IssueType: "task", ParentID: inner.ID, Lane: storage.MustParseLane("a")})
	h.dependThenReparent(outer.ID, second.ID, inner.ID, outer.ID)

	text := h.runWorkableText()
	held := "blocked by: " + second.ID.Raw() + " (via epic " + outer.ID.Raw() + ")"
	if got := rowContext(text, other.ID); !strings.Contains(got, held) {
		t.Fatalf("%s states %q, want %q — the epic's block holds it and not its siblings:\n%s", other.ID, got, held, text)
	}
	if got := rowVerdictOf(t, text, other.ID); got != "blocked" {
		t.Errorf("%s reads %q, want blocked:\n%s", other.ID, got, text)
	}
	if got := rowVerdictOf(t, text, first.ID); got != "ready" {
		t.Errorf("%s reads %q, want ready — the epic's block spares the lane it waits on:\n%s", first.ID, got, text)
	}
	if got := strings.Count(text, "blocked by: "+second.ID.Raw()); got != 1 {
		t.Errorf("%q appears %d times, want once, on the one row it holds — a header saying it would claim it holds %s too:\n%s", "blocked by: "+second.ID.Raw(), got, first.ID, text)
	}
}

// A queued row waits for the row directly above it, and that is all the word
// says: any further reason it has still reaches the reader, beneath it.
func TestAQueuedRowStillSaysItsOtherReasons(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epic := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("Epic"), Lane: storage.DefaultLane, Topic: "queue", IssueType: "epic"})
	first := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("first"), Lane: storage.DefaultLane, Topic: "queue", IssueType: "task", ParentID: epic.ID})
	second := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("second"), Lane: storage.DefaultLane, Topic: "queue", IssueType: "task", ParentID: epic.ID, Labels: []string{annotation.NeedsDesignLabel}})

	text := h.runWorkableText()
	if got := rowVerdictOf(t, text, second.ID); got != "queued" {
		t.Fatalf("%s reads %q, want queued — %s is directly above it:\n%s", second.ID, got, first.ID, text)
	}
	got := rowContext(text, second.ID)
	if !strings.Contains(got, "blocked: "+annotation.NeedsDesignLabel) {
		t.Errorf("%s states %q, want its own %s reason beneath it:\n%s", second.ID, got, annotation.NeedsDesignLabel, text)
	}
	if strings.Contains(got, "earlier sibling") {
		t.Errorf("%s states %q; the sibling it waits for is the row above, which queued already says:\n%s", second.ID, got, text)
	}
}

// A queued row under a blocked epic waits for the row above it and for its
// epic's reason, and the reason is said once, on the epic's header: the legend
// tells the reader a queued row's other reasons are there or beneath it.
func TestAQueuedRowsEpicReasonIsOnItsHeader(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epic := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("Epic"), Lane: storage.DefaultLane, Topic: "queue", IssueType: "epic", Labels: []string{annotation.NeedsDesignLabel}})
	first := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("first"), Lane: storage.DefaultLane, Topic: "queue", IssueType: "task", ParentID: epic.ID})
	second := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("second"), Lane: storage.DefaultLane, Topic: "queue", IssueType: "task", ParentID: epic.ID})

	text := h.runWorkableText()
	if got := rowVerdictOf(t, text, first.ID); got != "blocked" {
		t.Errorf("%s reads %q, want blocked by its epic's label:\n%s", first.ID, got, text)
	}
	if got := rowVerdictOf(t, text, second.ID); got != "queued" {
		t.Errorf("%s reads %q, want queued — %s is directly above it:\n%s", second.ID, got, first.ID, text)
	}
	if got := headerAbove(t, text, second.ID); got != epic.ID {
		t.Errorf("%s sits under %q, want %s:\n%s", second.ID, got, epic.ID, text)
	}
	if got := strings.Count(text, "blocked: "+annotation.NeedsDesignLabel); got != 1 {
		t.Errorf("%q appears %d times, want once, on %s's header:\n%s", "blocked: "+annotation.NeedsDesignLabel, got, epic.ID, text)
	}
	if !strings.Contains(text, "queued: waits for the row directly above it") || !strings.Contains(text, "Any other reason a row waits for is under it or on its epics' lines.") {
		t.Errorf("the legend must send a queued row's reader to its epics' lines too:\n%s", text)
	}
}
