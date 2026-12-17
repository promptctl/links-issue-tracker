package cli

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/annotation"
	"github.com/promptctl/links-issue-tracker/internal/claims"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/telemetry"
)

// gateFixture is one epic of tasks, each in a lane of its own unless a test
// puts two in one, so no sibling gate holds any of them by accident, and a
// second epic the blockers live in.
type gateFixture struct {
	readyTestHarness
	epic, elsewhere model.Issue
}

func newGateFixture(t *testing.T) gateFixture {
	t.Helper()
	h := holdHarness(t)
	epic := h.createIssue(storage.CreateIssueInput{Prefix: "gate", Title: storage.MustParseTitle("Gate epic"), Lane: storage.DefaultLane, Topic: "gate", IssueType: "epic"})
	elsewhere := h.createIssue(storage.CreateIssueInput{Prefix: "gate", Title: storage.MustParseTitle("Blockers epic"), Lane: storage.DefaultLane, Topic: "gate", IssueType: "epic"})
	return gateFixture{readyTestHarness: h, epic: epic, elsewhere: elsewhere}
}

// task files a task under the fixture's epic in lane.
func (f gateFixture) task(title, lane string, labels ...string) model.Issue {
	f.t.Helper()
	return f.createIssue(storage.CreateIssueInput{Prefix: "gate", Title: storage.MustParseTitle(title), Topic: "gate", IssueType: "task", ParentID: f.epic.ID, Lane: storage.MustParseLane(lane), Labels: labels})
}

// loose files a task outside the fixture's epic, in the blockers' epic.
func (f gateFixture) loose(title string) model.Issue {
	f.t.Helper()
	return f.createIssue(storage.CreateIssueInput{Prefix: "gate", Title: storage.MustParseTitle(title), Lane: storage.DefaultLane, Topic: "gate", IssueType: "task", ParentID: f.elsewhere.ID})
}

// edit applies plan to id through the store, as the command that plans it would.
func (f gateFixture) edit(id model.ID, plan storage.ChangePlan) {
	f.t.Helper()
	if _, err := f.ap.Store.Apply(f.ctx, id, plan); err != nil {
		f.t.Fatalf("Apply(%T, %s): %v", plan, id, err)
	}
}

// refusal runs `lit start id` and returns the readiness gate's refusal, failing
// the test on any other outcome, and on any output: a take is refused before
// the lane is read, so it prints nothing, the takeover prompt included.
func (f gateFixture) refusal(id model.ID, args ...string) blockedStartError {
	f.t.Helper()
	out, refusal := f.refused("agent", id, args...)
	if out != "" {
		f.t.Fatalf("refused start %s printed %q, want nothing", id, out)
	}
	return refusal
}

// repeatRefusal is refusal for a start by `by` whose record says it takes
// nothing: one by a session of the checkout the record names. It reads the lane
// before the gate, to decide whether it takes the lane back, so the one line it
// may print is the warning that reading owes where it cannot enumerate the
// machine's checkouts, as this harness, outside git, cannot.
func (f gateFixture) repeatRefusal(by string, id model.ID, args ...string) blockedStartError {
	f.t.Helper()
	out, refusal := f.refused(by, id, args...)
	if printed := strings.TrimPrefix(out, enumerationWarning(out)); printed != "" {
		f.t.Fatalf("refused start %s printed %q, want nothing past the enumeration warning", id, printed)
	}
	return refusal
}

// refused runs `lit start id --by by` and returns what it printed and the
// readiness gate's refusal, failing the test on any other outcome.
func (f gateFixture) refused(by string, id model.ID, args ...string) (string, blockedStartError) {
	f.t.Helper()
	out, err := f.runTransitionAs(startSpec, id, by, args...)
	var refusal blockedStartError
	if !errors.As(err, &refusal) {
		f.t.Fatalf("start %s: error = %v (%T), want a blockedStartError", id, err, err)
	}
	if got := commandErrorReason(err); got != reasonTicketBlocked {
		f.t.Fatalf("start %s: error reason = %v, want %v", id, got, reasonTicketBlocked)
	}
	return out, refusal
}

// enumerationWarning is the leading line of out when it is the warning an
// enumeration of the machine's checkouts prints on failing, and "" otherwise.
func enumerationWarning(out string) string {
	line, _, _ := strings.Cut(out, "\n")
	if !strings.HasPrefix(line, "warning: could not enumerate local checkouts") {
		return ""
	}
	return line + "\n"
}

// started runs `lit start id` and fails the test unless it landed.
func (f gateFixture) started(id model.ID, args ...string) {
	f.t.Helper()
	if _, err := f.runTransitionAs(startSpec, id, "agent", args...); err != nil {
		f.t.Fatalf("start %s: %v", id, err)
	}
}

// Each kind of reason is named in the words every surface uses, beside the
// command that clears it, with the ids it concerns.
func TestARefusedStartNamesEveryReasonAndWhatClearsIt(t *testing.T) {
	t.Parallel()
	f := newGateFixture(t)
	f.writeReadyConfig("description")
	blocker := f.loose("Blocker")
	first := f.task("First of the lane", "shared")
	held := f.task("Held four ways", "shared", annotation.NeedsDesignLabel, annotation.ExternalLabel)
	f.addDependency(held.ID, blocker.ID)

	got := f.refusal(held.ID).Error()
	for _, want := range []string{
		held.ID.Raw() + " is blocked and cannot be started until every reason below clears:",
		"missing description: clears when " + held.ID.Raw() + "'s description is set",
		"blocker " + blocker.ID.Raw() + " still open: clears when " + blocker.ID.Raw() + " is done or closed, or when `lit dep rm " + held.ID.Raw() + " --blocked-by " + blocker.ID.Raw() + "` drops the edge",
		"earlier sibling " + first.ID.Raw() + " still open: clears when " + first.ID.Raw() + " is done or closed, or when " + held.ID.Raw() + " leaves that lane (`lit update " + held.ID.Raw() + " --lane <key>`) or is ranked ahead of it (`lit rank " + held.ID.Raw() + " --above " + first.ID.Raw() + "`)",
		"needs-design: clears when `lit label rm " + held.ID.Raw() + " needs-design` removes the label",
		"external: clears when `lit label rm " + held.ID.Raw() + " external` removes the label",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("refusal lacks %q:\n%s", want, got)
		}
	}
}

// An epic's blocker holds back every issue under it, at any depth, and the
// refusal names each edge that holds it as its own reason, with its own
// clearing act: an epic's edge clears on the epic or by moving out from under
// it, the issue's own edge on the issue. Dropping one edge leaves the others
// holding, so each is named.
func TestARefusalNamesEveryEdgeThatHoldsABlocker(t *testing.T) {
	t.Parallel()
	f := newGateFixture(t)
	blocker := f.loose("Blocker")
	inner := f.createIssue(storage.CreateIssueInput{Prefix: "gate", Title: storage.MustParseTitle("Inner epic"), Lane: storage.MustParseLane("inner"), Topic: "gate", IssueType: "epic", ParentID: f.epic.ID})
	child := f.createIssue(storage.CreateIssueInput{Prefix: "gate", Title: storage.MustParseTitle("Deep child"), Lane: storage.DefaultLane, Topic: "gate", IssueType: "task", ParentID: inner.ID})
	open := "blocker " + blocker.ID.Raw() + " still open"
	clears := "clears when " + blocker.ID.Raw() + " is done or closed, or when `lit dep rm "
	edge := func(holder model.ID) string {
		return holder.Raw() + " --blocked-by " + blocker.ID.Raw() + "` drops the edge"
	}
	passed := func(epic model.ID) string {
		return open + " (via epic " + epic.Raw() + "): " + clears + edge(epic) + "; or when " + child.ID.Raw() + " moves out from under " + epic.Raw()
	}
	own := open + ": " + clears + edge(child.ID)
	requireReasons := func(stage string, want ...string) {
		t.Helper()
		got := f.refusal(child.ID).Error()
		for _, reason := range want {
			if !strings.Contains(got, reason) {
				t.Fatalf("%s: refusal lacks %q:\n%s", stage, reason, got)
			}
		}
		if n := strings.Count(got, open); n != len(want) {
			t.Fatalf("%s: refusal names %d edges onto %s, want %d:\n%s", stage, n, blocker.ID, len(want), got)
		}
	}

	f.addDependency(inner.ID, blocker.ID)
	requireReasons("one gating epic", passed(inner.ID))
	f.addDependency(f.epic.ID, blocker.ID)
	requireReasons("two gating epics", passed(inner.ID), passed(f.epic.ID))
	f.addDependency(child.ID, blocker.ID)
	requireReasons("its own edge too", own, passed(inner.ID), passed(f.epic.ID))
}

// A refused start writes nothing: the ticket keeps its status and assignee,
// gains no event, and its lane no taker.
func TestARefusedStartLeavesTheTicketAsItWas(t *testing.T) {
	t.Parallel()
	f := newGateFixture(t)
	held := f.task("Needs design", "solo", annotation.NeedsDesignLabel)
	before := f.issueDetail(held.ID)
	events := f.events(held.ID)

	f.refusal(held.ID)

	after := f.issueDetail(held.ID)
	if after.StatusName() != before.StatusName() || after.AssigneeValue() != before.AssigneeValue() {
		t.Fatalf("refused start moved %s from %s/%q to %s/%q", held.ID, before.StatusName(), before.AssigneeValue(), after.StatusName(), after.AssigneeValue())
	}
	if got := f.events(held.ID); got != events {
		t.Fatalf("refused start left %s with %d events, had %d", held.ID, got, events)
	}
	family, err := f.ap.Store.LaneFamily(f.ctx, held.ID)
	if err != nil {
		t.Fatalf("LaneFamily: %v", err)
	}
	lane, err := claims.NewLane(held.ID, family)
	if err != nil {
		t.Fatalf("NewLane: %v", err)
	}
	if taker, taken := lane.LastTaker(); taken {
		t.Fatalf("refused start left %s's lane taken by %v", held.ID, taker)
	}
}

func (f gateFixture) events(id model.ID) int {
	f.t.Helper()
	events, err := f.ap.Store.ListEvents(f.ctx, id)
	if err != nil {
		f.t.Fatalf("ListEvents(%s): %v", id, err)
	}
	return len(events)
}

// The readiness refusal answers before the hold is weighed: taking a lane over
// cannot unblock it, so no --take is asked for, and --take does not get past it.
// The issue's own refusals still answer first.
func TestTheReadinessRefusalComesAfterTheIssuesOwnAndBeforeTheHold(t *testing.T) {
	t.Parallel()
	f := newGateFixture(t)
	_, held := f.heldTicket(foreignStream, "other")
	f.edit(held.ID, storage.AddLabel{Name: annotation.NeedsDesignLabel, Actor: "tester"})
	f.refusal(held.ID)
	f.refusal(held.ID, "--take")

	archived := f.task("Archived and blocked", "archived", annotation.NeedsDesignLabel)
	f.applyAction(archived.ID, model.Archive{}, "")
	var frozen model.FrozenIssueError
	if _, err := f.runTransitionAs(startSpec, archived.ID, "agent"); !errors.As(err, &frozen) {
		t.Fatalf("start of an archived blocked ticket: error = %v (%T), want a FrozenIssueError", err, err)
	}
}

// A ticket becomes startable the moment its last reason clears, with no other
// step: here, its blocker closes and its label comes off.
func TestClearingTheLastReasonMakesTheTicketStartable(t *testing.T) {
	t.Parallel()
	f := newGateFixture(t)
	blocker := f.loose("Blocker")
	held := f.task("Held twice", "solo", annotation.NeedsDesignLabel)
	f.addDependency(held.ID, blocker.ID)

	if got := len(f.refusal(held.ID).reasons.all()); got != 2 {
		t.Fatalf("refused for %d reasons, want 2", got)
	}
	f.closeIssue(blocker.ID, "")
	if got := f.refusal(held.ID).reasons.all(); len(got) != 1 || got[0].Kind != annotation.NeedsDesign {
		t.Fatalf("after the blocker closed, refused for %v, want needs-design alone", got)
	}
	f.edit(held.ID, storage.RemoveLabel{Name: annotation.NeedsDesignLabel, Actor: "tester"})
	f.started(held.ID)
}

// Every start that takes blocked work is refused, in flight or finished: taking
// it over, reopening it closed, and taking back the lane another checkout's
// start of a lane-mate moved away. The holder's own repeat start takes nothing
// and lands, and the holder still finishes it.
func TestAStartThatTakesBlockedWorkInAnyStatusIsRefused(t *testing.T) {
	t.Parallel()
	f := newGateFixture(t)
	blocker := f.loose("Blocker")

	_, theirs := f.heldTicket(foreignStream, "other")
	f.addDependency(theirs.ID, blocker.ID)
	f.refusal(theirs.ID, "--take")

	closed := f.task("Closed", "closed")
	f.addDependency(closed.ID, blocker.ID)
	f.closeIssue(closed.ID, "")
	f.refusal(closed.ID)

	reclaimed := f.task("Reclaimed", "reclaimed")
	laneMate := f.task("Its lane-mate", "reclaimed")
	f.started(reclaimed.ID)
	f.startIn(foreignStream, laneMate.ID, "other")
	f.addDependency(reclaimed.ID, blocker.ID)
	f.repeatRefusal("agent", reclaimed.ID)

	ours := f.task("Ours", "ours")
	f.started(ours.ID)
	f.addDependency(ours.ID, blocker.ID)
	f.started(ours.ID)
	if _, err := f.runTransitionAs(doneSpec, ours.ID, "agent"); err != nil {
		t.Fatalf("done of our own blocked work: %v", err)
	}
}

// Every session of the checkout that holds a ticket is the same holder, so
// another session's start of it, blocked in flight, takes nothing and lands —
// recording the new assignee — as the first session's repeat does. Once a
// lane-mate's start moved the lane to another checkout, the same start takes
// the lane back, so it is refused, --take or not, and the ticket keeps its
// assignee. The run clears the inherited session id so each --by is its own
// identity.
func TestAnotherSessionOfTheHoldingCheckoutStartsBlockedWorkInFlight(t *testing.T) {
	t.Parallel()
	setRunEnv(t, "CLAUDE_CODE_SESSION_ID", "")
	f := newGateFixture(t)
	blocker := f.loose("Blocker")
	ours := f.task("Ours", "ours")
	f.started(ours.ID)
	f.addDependency(ours.ID, blocker.ID)
	if _, err := f.runTransitionAs(startSpec, ours.ID, "second-session"); err != nil {
		t.Fatalf("another session's start of the checkout's own blocked work: %v", err)
	}
	if got := f.issueDetail(ours.ID).AssigneeValue(); got != "second-session" {
		t.Fatalf("assignee after the second session's start = %q, want second-session", got)
	}

	f.startIn(foreignStream, f.task("Its lane-mate", "ours").ID, "other")
	f.repeatRefusal("third-session", ours.ID, "--take")
	if got := f.issueDetail(ours.ID).AssigneeValue(); got != "second-session" {
		t.Fatalf("assignee after a refused start = %q, want second-session", got)
	}
}

// An expired claim is not a claim, for the checkout that made it as for any
// other, as `lit next` reads it: a start of its own work by any of that
// checkout's sessions takes the lane back, so it is refused while the work is
// blocked, and otherwise records the reclaim that renews the claim. A 1ns
// window has expired every claim by the next call. The run clears the
// inherited session id so each --by is its own identity.
func TestAStartAfterTheCheckoutsOwnClaimExpiredTakesTheLaneBack(t *testing.T) {
	t.Parallel()
	setRunEnv(t, "CLAUDE_CODE_SESSION_ID", "")
	f := newGateFixture(t)
	f.useProjectConfig("[claims]\nfreshness_window = \"1ns\"\n")
	blocker := f.loose("Blocker")
	held := f.task("Held", "held")
	f.started(held.ID)
	f.addDependency(held.ID, blocker.ID)
	f.repeatRefusal("agent", held.ID)
	f.repeatRefusal("second-session", held.ID)

	free := f.task("Free", "free")
	f.started(free.ID)
	events := f.events(free.ID)
	f.started(free.ID)
	if got := f.events(free.ID); got != events+1 {
		t.Fatalf("a start after its own claim expired left %s with %d events, had %d: it renewed no claim", free.ID, got, events)
	}
}

// startUnderCheckouts runs the hold gate on a start of id by this checkout as
// the machine's enumeration finds live — the seam an enumeration fills — and
// returns the action Apply would write.
func (f gateFixture) startUnderCheckouts(id model.ID, live []string) (model.Action, error) {
	f.t.Helper()
	ctx := telemetry.With(f.ctx, telemetry.Begin(telemetry.Event{}))
	prior, err := readTicketState(ctx, f.ap.Store, f.issueDetail(id))
	if err != nil {
		f.t.Fatalf("readTicketState(%s): %v", id, err)
	}
	freshness := func() (claims.Freshness, error) { return readFreshness(ctx, runEnv(f.t), f.ap) }
	gather := func() (checkoutFacts, error) {
		fresh, err := freshness()
		return checkoutFacts{fresh: fresh, local: claims.NewLocalCheckouts(f.ap.Workspace.WorkspaceID, live)}, err
	}
	var out bytes.Buffer
	action, _, _, err := authorizeHold(ctx, dirInvocation(f.t, f.t.TempDir(), &out, &out, nil), f.ap, id, prior, model.Start{Assignee: "agent"}, refuseBlockedStart, false, freshness, gather)
	return action, err
}

// Whether this checkout holds its lane is the standing the machine's checkouts
// give, as `lit next` reads it: a deleted checkout's later start is voided, so
// this checkout still holds the lane, and its start of its own blocked work in
// flight takes nothing — no reclaim — and lands.
func TestTheMachinesCheckoutsDecideWhetherThisCheckoutHoldsItsLane(t *testing.T) {
	t.Parallel()
	self := func(f gateFixture) string { return ownAttribution(f.ap).Stream().Raw() }
	held := func(t *testing.T, f gateFixture, id model.ID, live []string) {
		t.Helper()
		action, err := f.startUnderCheckouts(id, live)
		if err != nil {
			t.Fatalf("this checkout's start of its own blocked work: %v", err)
		}
		if action.(model.Start).Reclaim {
			t.Fatalf("this checkout's start of work in a lane it holds came back a reclaim")
		}
	}

	t.Run("a deleted checkout's later start", func(t *testing.T) {
		t.Parallel()
		f := newGateFixture(t)
		blocker := f.loose("Blocker")
		ours := f.task("Ours", "ours")
		laneMate := f.task("Its lane-mate", "ours")
		f.started(ours.ID)
		f.startIn(foreignStream, laneMate.ID, "other")
		f.addDependency(ours.ID, blocker.ID)
		held(t, f, ours.ID, []string{self(f)})
	})
}

// A start's event says whether it takes the ticket and every reason the ticket
// is blocked for, with the blocker, label or field each names — a refused
// start's and a landed one's alike, the landed one's list empty.
func TestAStartsEventNamesWhatItTakesAndWhatBlocksIt(t *testing.T) {
	t.Parallel()
	f := newGateFixture(t)
	blocker := f.loose("Blocker")
	held := f.task("Held", "solo", annotation.NeedsDesignLabel)
	f.addDependency(held.ID, blocker.ID)
	facts := func(id model.ID) map[string]any {
		t.Helper()
		var out bytes.Buffer
		event, _ := recordLeaf(transitionLeaf(startSpec), f.ctx, dirInvocation(t, t.TempDir(), &out, &out, nil), f.ap, []string{id.Raw(), "--by", "agent"})
		got := map[string]any{}
		for key, value := range writtenFacts(t, event) {
			if key == "start.takes" || key == "start.blocking" {
				got[key] = value
			}
		}
		return got
	}

	refused := map[string]any{"start.takes": true, "start.blocking": []any{
		map[string]any{"kind": annotation.OpenDependency.String(), "detail": blocker.ID.Raw()},
		map[string]any{"kind": annotation.NeedsDesign.String(), "detail": annotation.NeedsDesignLabel},
	}}
	if got := facts(held.ID); !reflect.DeepEqual(got, refused) {
		t.Fatalf("refused start's facts = %v, want %v", got, refused)
	}
	f.closeIssue(blocker.ID, "")
	f.edit(held.ID, storage.RemoveLabel{Name: annotation.NeedsDesignLabel, Actor: "tester"})
	if got, want := facts(held.ID), map[string]any{"start.takes": true, "start.blocking": []any{}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("landed start's facts = %v, want %v", got, want)
	}
}

// `lit bulk start` runs the same gate per id: the ready one lands, the blocked
// one is refused in the single verb's words.
func TestBulkStartRefusesEachBlockedTicket(t *testing.T) {
	t.Parallel()
	f := newGateFixture(t)
	ready := f.task("Ready", "ready")
	held := f.task("Needs design", "held", annotation.NeedsDesignLabel)

	var out bytes.Buffer
	err := runLeaf(t, bulkTransitionLeaf(startSpec)(), f.ctx, &out, f.ap, []string{"--ids", ready.ID.Raw() + "," + held.ID.Raw(), "--by", "agent"})
	var bulk BulkError
	if !errors.As(err, &bulk) || len(bulk.Unlanded) != 1 || bulk.Unlanded[0].IssueID != held.ID {
		t.Fatalf("bulk start error = %v, want %s alone unlanded", err, held.ID)
	}
	var refusal blockedStartError
	if !errors.As(bulk.Unlanded[0].Err, &refusal) {
		t.Fatalf("%s unlanded for %v (%T), want a blockedStartError", held.ID, bulk.Unlanded[0].Err, bulk.Unlanded[0].Err)
	}
	if !strings.Contains(out.String(), ready.ID.Raw()+" ok") {
		t.Fatalf("bulk output lacks %s ok:\n%s", ready.ID, out.String())
	}
}

// Prerequisites hold work in flight as they hold work not started, so routing
// descends a blocked row in flight to the ready ticket that clears it, rather
// than serving the row a start would refuse. This checkout holds a finished
// lane of epic A; A's other lane holds abandoned work blocked by a ready
// ticket of epic D, which is what `lit next` serves.
func TestNextServesTheReadyPrerequisiteOfBlockedWorkInFlight(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epicA := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic A"), Lane: storage.DefaultLane, Topic: "next", IssueType: "epic"})
	done := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A done"), Topic: "next", IssueType: "task", ParentID: epicA.ID, Lane: storage.MustParseLane("ours")})
	abandoned := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A abandoned"), Topic: "next", IssueType: "task", ParentID: epicA.ID, Lane: storage.MustParseLane("theirs")})
	epicD := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic D"), Lane: storage.DefaultLane, Topic: "next", IssueType: "epic"})
	prerequisite := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("D ready"), Lane: storage.DefaultLane, Topic: "next", IssueType: "task", ParentID: epicD.ID})
	h.addDependency(abandoned.ID, prerequisite.ID)
	h.transition(abandoned.ID, model.Start{Assignee: "other"})
	h.closeIssue(done.ID, "")

	rows, details, epics := h.gather()
	standings := claims.Standings{
		model.LaneOf(done, &epicA):                         heldBy(selfAttribution),
		laneOf(t, details, rowByID(t, rows, abandoned.ID)): expired,
	}
	outcome := routeNext(rows, details, epics, standings, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, storage.IssueCriteria{})
	served, ok := outcome.(ServedFromDependency)
	if !ok {
		t.Fatalf("routeNext = %#v (%T), want ServedFromDependency", outcome, outcome)
	}
	if served.Row.ID != prerequisite.ID || served.Gates != abandoned.ID {
		t.Fatalf("served %s gating %s, want %s gating %s", served.Row.ID, served.Gates, prerequisite.ID, abandoned.ID)
	}
}

// countingOrder counts the store's whole-graph dependency-order reads.
type countingOrder struct {
	storage.Store
	reads *int
}

func (c countingOrder) DependencyOrder(ctx context.Context) (storage.DependencyOrder, error) {
	*c.reads++
	return c.Store.DependencyOrder(ctx)
}

// The gate stays off the store's size: a ready start reads no whole-graph
// dependency order, and neither does one held only through its epic's open
// dependency, since a rank inversion is no reason an epic passes down. One
// blocked by an open dependency of its own reads it once, which proves the
// counter sees the read it is there to rule out.
func TestTheStartGateReadsNoDependencyOrderForAReadyTicket(t *testing.T) {
	t.Parallel()
	f := newGateFixture(t)
	ready := f.task("Ready", "ready")
	blocker := f.loose("Blocker")
	held := f.task("Held", "held")
	f.addDependency(held.ID, blocker.ID)
	blockedEpic := f.createIssue(storage.CreateIssueInput{Prefix: "gate", Title: storage.MustParseTitle("Blocked epic"), Lane: storage.DefaultLane, Topic: "gate", IssueType: "epic"})
	f.addDependency(blockedEpic.ID, blocker.ID)
	heldViaEpic := f.createIssue(storage.CreateIssueInput{Prefix: "gate", Title: storage.MustParseTitle("Held via epic"), Topic: "gate", IssueType: "task", ParentID: blockedEpic.ID, Lane: storage.DefaultLane})

	reads := 0
	counted := *f.ap
	counted.Store = countingOrder{Store: f.ap.Store, reads: &reads}
	start := func(id model.ID) error {
		var out bytes.Buffer
		return runLeaf(t, transitionLeaf(startSpec), f.ctx, &out, &counted, []string{id.Raw(), "--by", "agent"})
	}
	if err := start(ready.ID); err != nil {
		t.Fatalf("start of a ready ticket: %v", err)
	}
	if reads != 0 {
		t.Fatalf("a ready start read the dependency order %d times, want none", reads)
	}
	if err := start(heldViaEpic.ID); err == nil {
		t.Fatalf("start let %s through under an epic with an open blocker", heldViaEpic.ID)
	}
	if reads != 0 {
		t.Fatalf("a start held only through its epic read the dependency order %d times, want none", reads)
	}
	if err := start(held.ID); err == nil {
		t.Fatalf("start let %s through with an open blocker", held.ID)
	}
	if reads != 1 {
		t.Fatalf("a start blocked by an open dependency read the order %d times, want 1", reads)
	}
}

// capacityFor serves nothing a start would refuse: a blocked row in flight in a
// lane nobody holds is routed around, while the holder's own is resumed.
func TestCapacityForRoutesAroundBlockedWorkInFlightThatIsNotOurs(t *testing.T) {
	t.Parallel()
	f := newGateFixture(t)
	ticket := f.task("In flight", "solo", annotation.NeedsDesignLabel)
	f.transition(ticket.ID, model.Start{Assignee: "tester"})
	rows, _, _ := f.gather()
	row := rowByID(t, rows, ticket.ID)
	if got := ClassifyReadiness(row.Annotations); got.IsReady() {
		t.Fatalf("fixture %s is ready; the verdicts below need it blocked", ticket.ID)
	}
	if got := capacityFor(row, claims.Unclaimed{}, selfAttribution); got != routeAround {
		t.Errorf("capacityFor(blocked in flight, unclaimed) = %v, want %v", got, routeAround)
	}
	if got := capacityFor(row, heldBy(selfAttribution), selfAttribution); got != resumeWork {
		t.Errorf("capacityFor(blocked in flight, ours) = %v, want %v", got, resumeWork)
	}
}
