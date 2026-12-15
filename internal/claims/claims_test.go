package claims_test

import (
	"slices"
	"testing"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/claims"
	"github.com/promptctl/links-issue-tracker/internal/model"
)

const (
	epicID      = "E"
	workspaceID = "ws-local"
	window      = 24 * time.Hour
)

var (
	now = time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)

	// Two checkouts of the same workspace, plus one from a different clone —
	// the pair that makes the local liveness prune's workspace scoping testable.
	streamA = model.NewAttribution("aaaaaaaa", workspaceID)
	streamB = model.NewAttribution("bbbbbbbb", workspaceID)
	foreign = model.NewAttribution("cccccccc", "ws-elsewhere")

	// public is the holder every unattributed event belongs to — the zero
	// Attribution, named here so a case asserting it reads as the ruling it
	// pins rather than as an empty struct nobody filled in.
	public = model.Attribution{}

	fresh = claims.Freshness{Now: now, Window: window}

	// bothLive is a machine that enumerated its worktrees and found both local
	// streams present. assumeLive is the zero value — a machine that cannot
	// check and therefore prunes nothing.
	bothLive   = claims.NewLocalCheckouts(workspaceID, live(streamA.Stream().Raw(), streamB.Stream().Raw()))
	assumeLive = claims.LocalCheckouts{}
)

// live enumerates the given streams as the machine's live checkouts.
func live(streams ...string) []string { return streams }

func ago(d time.Duration) time.Time { return now.Add(-d) }

// leaf builds a hydrated ticket in status under the default set. Claim
// derivation reads the lifecycle, so an unhydrated issue would panic rather
// than answer.
func leaf(t *testing.T, id model.ID, lane string, status model.StatusName) model.Issue {
	t.Helper()
	return leafUnder(t, id, lane, status, model.DefaultStatuses())
}

// leafUnder builds a hydrated ticket in status under set.
func leafUnder(t *testing.T, id model.ID, lane string, status model.StatusName, set model.StatusSet) model.Issue {
	t.Helper()
	issue, err := model.HydrateStatus(
		model.Issue{ID: id, Lane: model.Text(lane), IssueType: model.TypeTask},
		model.StatusView{Value: status},
		set,
	)
	if err != nil {
		t.Fatalf("hydrate %s: %v", id, err)
	}
	return issue
}

// customSet is a workspace's own statuses, two per category, so a test that
// passes under it proves its rule reads the category and not the default
// names.
func customSet(t *testing.T) model.StatusSet {
	t.Helper()
	set, err := model.NewStatusSet([]string{"todo", "icebox"}, []string{"doing", "qa"}, []string{"shipped", "dropped"}, nil)
	if err != nil {
		t.Fatalf("NewStatusSet() error = %v", err)
	}
	return set
}

func container(t *testing.T, id model.ID, children ...model.Issue) model.Issue {
	t.Helper()
	states, err := model.StatesOf(children...)
	if err != nil {
		t.Fatalf("child states of epic %s: %v", id, err)
	}
	issue, err := model.HydrateAllOf(model.Issue{ID: id, IssueType: model.TypeEpic, Topic: "core"}, states)
	if err != nil {
		t.Fatalf("hydrate epic %s: %v", id, err)
	}
	return issue
}

// laneIn and soloLane name a lane the way a caller would, through the only
// constructor there is. Neither needs a hydrated issue, because lane identity is
// a structural fact — the epic's id and the lane's spelling — and reads no
// lifecycle at all.
func laneIn(epic model.ID, key string) model.LaneID {
	parent := model.Issue{ID: epic, IssueType: model.TypeEpic, Topic: "core"}
	return model.LaneOf(model.Issue{ID: "any-member", Lane: model.Text(key)}, &parent)
}

func unfiledLaneIn(epic model.ID, issue model.ID) model.LaneID {
	parent := model.Issue{ID: epic, IssueType: model.TypeEpic, Topic: model.UnfiledTopic}
	return model.LaneOf(model.Issue{ID: issue}, &parent)
}

func soloLane(id model.ID) model.LaneID {
	return model.LaneOf(model.Issue{ID: id}, nil)
}

func event(id, issueID model.ID, action model.ActionName, at time.Time, by model.Attribution) model.IssueEvent {
	return model.IssueEvent{ID: id, IssueID: issueID, Action: string(action), CreatedAt: at, Attribution: by}
}

// epicOf assembles an epic over the given children and returns the parent map
// NewEvidence wants, so every case states only the children it cares about.
func epicOf(t *testing.T, children ...model.Issue) (issues []model.Issue, parents map[model.ID]model.ID) {
	t.Helper()
	epic := container(t, epicID, children...)
	issues = append([]model.Issue{epic}, children...)
	parents = map[model.ID]model.ID{}
	for _, child := range children {
		parents[child.ID] = epic.ID
	}
	return issues, parents
}

func derive(t *testing.T, issues []model.Issue, parents map[model.ID]model.ID, events []model.IssueEvent, local claims.LocalCheckouts) claims.Standings {
	t.Helper()
	evidence, err := claims.NewEvidence(issues, parents, events)
	if err != nil {
		t.Fatalf("NewEvidence() error = %v", err)
	}
	return claims.Derive(evidence, fresh, local)
}

// held is shorthand for the expected standing of a holder: who, since when,
// and the last act of work that verifies the claim.
func held(by model.Attribution, since time.Time, last claims.Activity) claims.Held {
	return claims.Held{Tenure: claims.Tenure{By: by, Since: since, LastActivity: last}}
}

// did is the act of work a claim's evidence names.
func did(action model.ActionName, issue model.ID, at time.Time) claims.Activity {
	return claims.Activity{Action: action, IssueID: issue, At: at}
}

// TestPredicateGrid drops each leg of the claim predicate in turn and watches
// the claim dissolve. Every case shares one shape — an epic with two open
// tickets in its default lane, worked by stream A — so the only thing a row
// changes is the leg it is dropping.
func TestPredicateGrid(t *testing.T) {
	twoOpen := func(t *testing.T) []model.Issue {
		return []model.Issue{leaf(t, "T1", "", "open"), leaf(t, "T2", "", "open")}
	}

	cases := []struct {
		name     string
		children func(*testing.T) []model.Issue
		events   []model.IssueEvent
		local    claims.LocalCheckouts
		want     claims.Standing
	}{
		{
			name:     "all four legs hold: the lane is held",
			children: twoOpen,
			events: []model.IssueEvent{
				event("e1", "T1", model.ActionStart, ago(2*time.Hour), streamA),
			},
			local: bothLive,
			want:  held(streamA, ago(2*time.Hour), did(model.ActionStart, "T1", ago(2*time.Hour))),
		},
		{
			name: "leg 1 dropped — the lane is finished, so there is nothing to hold",
			children: func(t *testing.T) []model.Issue {
				return []model.Issue{leaf(t, "T1", "", "closed"), leaf(t, "T2", "", "closed")}
			},
			events: []model.IssueEvent{
				event("e1", "T1", model.ActionStart, ago(2*time.Hour), streamA),
				event("e2", "T1", model.ActionDone, ago(time.Hour), streamA),
			},
			local: bothLive,
			want:  claims.Unclaimed{},
		},
		{
			name: "leg 1 dropped — the one ticket left is archived out of the flow",
			children: func(t *testing.T) []model.Issue {
				open := leaf(t, "T1", "", "open")
				open.SetRetention(model.Archived{})
				return []model.Issue{open}
			},
			events: []model.IssueEvent{
				event("e1", "T1", model.ActionStart, ago(2*time.Hour), streamA),
			},
			local: bothLive,
			want:  claims.Unclaimed{},
		},
		{
			name:     "leg 2 dropped — only non-establishing events, so nobody took the lane",
			children: twoOpen,
			events: []model.IssueEvent{
				event("e1", "T1", model.ActionReopen, ago(3*time.Hour), streamA),
				event("e2", "T1", model.ActionArchive, ago(2*time.Hour), streamA),
				event("e3", "T1", model.ActionClose, ago(time.Hour), streamA),
				// A plain field edit: no verb at all.
				event("e4", "T1", "", ago(time.Minute), streamA),
			},
			local: bothLive,
			want:  claims.Unclaimed{},
		},
		{
			name:     "leg 3 dropped — the holder has done no work in the lane inside the window",
			children: twoOpen,
			events: []model.IssueEvent{
				event("e1", "T1", model.ActionStart, ago(72*time.Hour), streamA),
				event("e2", "T1", model.ActionMove, ago(48*time.Hour), streamA),
			},
			local: bothLive,
			// The same value as a lane nobody ever started: an expired claim is
			// not a claim, and the standing has nowhere to record that one
			// existed. TestExpiredClaimPresenceGrid below is where the holder's
			// worktree state is the subject rather than a detail.
			want: claims.Unclaimed{},
		},
		{
			name:     "leg 4 dropped — this machine has proven the holder's checkout gone",
			children: twoOpen,
			events: []model.IssueEvent{
				event("e1", "T1", model.ActionStart, ago(2*time.Hour), streamA),
			},
			local: claims.NewLocalCheckouts(workspaceID, live(streamB.Stream().Raw())),
			want:  claims.Unclaimed{},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			issues, parents := epicOf(t, tc.children(t)...)
			got := derive(t, issues, parents, tc.events, tc.local).Of(laneIn(epicID, ""))
			assertStanding(t, got, tc.want)
		})
	}
}

func TestNewEvidenceKeepsUnfiledTicketClaimsIndependent(t *testing.T) {
	first := leaf(t, "T1", "", "open")
	second := leaf(t, "T2", "", "open")
	states, err := model.StatesOf(first, second)
	if err != nil {
		t.Fatalf("StatesOf(children) error = %v", err)
	}
	parent, err := model.HydrateAllOf(model.Issue{ID: epicID, IssueType: model.TypeEpic, Topic: model.UnfiledTopic}, states)
	if err != nil {
		t.Fatalf("HydrateAllOf(parent) error = %v", err)
	}
	parents := map[model.ID]model.ID{first.ID: parent.ID, second.ID: parent.ID}
	evidence, err := claims.NewEvidence(
		[]model.Issue{parent, first, second},
		parents,
		[]model.IssueEvent{event("e1", first.ID, model.ActionStart, ago(time.Hour), streamA)},
	)
	if err != nil {
		t.Fatalf("NewEvidence() error = %v", err)
	}
	standings := claims.Derive(evidence, fresh, assumeLive)
	firstLane := unfiledLaneIn(parent.ID, first.ID)
	secondLane := unfiledLaneIn(parent.ID, second.ID)
	if firstLane == secondLane {
		t.Fatal("laneless Unfiled tickets resolved to one claim lane")
	}
	assertStanding(t, standings[firstLane], held(streamA, ago(time.Hour), did(model.ActionStart, first.ID, ago(time.Hour))))
	assertStanding(t, standings[secondLane], claims.Unclaimed{})
}

// TestUnattributedLatestStopsRatherThanScanning pins the row the migration made
// live: 00005 backfills nothing, so on any repository with history the latest
// establishing event of nearly every lane is unattributed while older, already
// superseded ones may not be. Reading past the unattributed event would hand the
// lane to streamA, a checkout that demonstrably moved on — so derivation stops
// at the newest establisher and reads it as whose it is: the public checkout's.
//
// The assertion is adversarial rather than self-confirming. streamA is present,
// fresh, and an establisher, so a derivation that scanned past the unattributed
// event would report it as the HOLDER; one that stops reports the public
// checkout here instead, and the two answers cannot be confused for each other.
func TestUnattributedLatestStopsRatherThanScanning(t *testing.T) {
	issues, parents := epicOf(t, leaf(t, "T1", "", "closed"), leaf(t, "T2", "", "plan"))
	standings := derive(t, issues, parents, []model.IssueEvent{
		event("e1", "T1", model.ActionStart, ago(3*time.Hour), streamA),
		event("e2", "T1", model.ActionDone, ago(2*time.Hour), streamA),
		// The newest establishing act, by a binary that could not stamp it.
		event("e3", "T2", model.ActionStart, ago(time.Hour), public),
	}, bothLive)

	assertStanding(t, standings.Of(laneIn(epicID, "")), claims.Held{
		Tenure: claims.Tenure{By: public, Since: ago(time.Hour), LastActivity: did(model.ActionStart, "T2", ago(time.Hour))},
	})
}

// TestVoidEvidenceFallsThroughToTheNextEstablisher is the counterpart: a locally
// proven-dead checkout's evidence is disproven rather than unknown, so the lane
// reverts to whoever else has standing instead of stopping at the dead one.
func TestVoidEvidenceFallsThroughToTheNextEstablisher(t *testing.T) {
	issues, parents := epicOf(t, leaf(t, "T1", "", "open"), leaf(t, "T2", "", "open"))
	standings := derive(t, issues, parents, []model.IssueEvent{
		event("e1", "T1", model.ActionStart, ago(4*time.Hour), streamB),
		event("e2", "T2", model.ActionStart, ago(time.Hour), streamA),
	}, claims.NewLocalCheckouts(workspaceID, live(streamB.Stream().Raw())))

	assertStanding(t, standings.Of(laneIn(epicID, "")), held(streamB, ago(4*time.Hour), did(model.ActionStart, "T1", ago(4*time.Hour))))
}

// TestExpiredClaimPresenceGrid runs one expired claim against every state its
// holder's worktree can be in, with the clock held identical across the rows
// so the worktree is the only thing that moves. Checkout A took the lane from
// B and has done no work in it since, while B went on working its own ticket.
//
// Only the absent row changes the answer. A proven-absent holder's evidence is
// voided before any holder is chosen, so A's start is disproven and the lane
// reverts to B, whose run is fresh. A worktree on disk proves nothing about
// work — it outlives its session routinely — and a machine that cannot
// enumerate proves nothing at all, so in both of those rows A's start stands
// as the lane's latest establisher and its claim is as expired as ever.
func TestExpiredClaimPresenceGrid(t *testing.T) {
	events := []model.IssueEvent{
		event("e1", "T1", model.ActionStart, ago(30*time.Hour), streamB),
		event("e2", "T2", model.ActionStart, ago(25*time.Hour), streamA),
		event("e3", "T1", model.ActionMove, ago(20*time.Hour), streamB),
		event("e4", "T1", model.ActionMove, ago(10*time.Hour), streamB),
		event("e5", "T1", model.ActionMove, ago(time.Hour), streamB),
	}
	for _, tc := range []struct {
		name  string
		local claims.LocalCheckouts
		want  claims.Standing
	}{
		{
			name:  "absent — git lists no such worktree, so A's evidence is disproven and the lane reverts to B",
			local: claims.NewLocalCheckouts(workspaceID, live(streamB.Stream().Raw())),
			want:  held(streamB, ago(30*time.Hour), did(model.ActionMove, "T1", ago(time.Hour))),
		},
		{
			name:  "present — a worktree on disk outlives its session routinely, so it sustains nothing",
			local: bothLive,
			want:  claims.Unclaimed{},
		},
		{
			name:  "unenumerable — a machine that checked nothing proves nothing, and freshness alone governs",
			local: assumeLive,
			want:  claims.Unclaimed{},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issues, parents := epicOf(t, leaf(t, "T1", "", "plan"), leaf(t, "T2", "", "plan"))
			standings := derive(t, issues, parents, events, tc.local)
			assertStanding(t, standings.Of(laneIn(epicID, "")), tc.want)
		})
	}
}

// TestForeignWorkspaceIsNeverPruned holds the other half of the liveness rule: a
// different clone on this machine carries a different workspace id, and this
// machine's worktree enumeration says nothing about it.
func TestForeignWorkspaceIsNeverPruned(t *testing.T) {
	issues, parents := epicOf(t, leaf(t, "T1", "", "open"))
	standings := derive(t, issues, parents, []model.IssueEvent{
		event("e1", "T1", model.ActionStart, ago(time.Hour), foreign),
	}, claims.NewLocalCheckouts(workspaceID, nil))

	assertStanding(t, standings.Of(laneIn(epicID, "")), held(foreign, ago(time.Hour), did(model.ActionStart, "T1", ago(time.Hour))))
}

// TestWorkRefreshes covers leg 3's other half: the moves of a session working
// one ticket keep its claim alive through a long stretch, even though the
// establishing event itself has aged well out of the window — as long as no
// gap in the run is longer than the window. The run here spans more than three
// windows, and each step of it is inside one.
func TestWorkRefreshes(t *testing.T) {
	issues, parents := epicOf(t, leaf(t, "T1", "", "plan"))
	standings := derive(t, issues, parents, []model.IssueEvent{
		event("e1", "T1", model.ActionStart, ago(80*time.Hour), streamA),
		event("e2", "T1", model.ActionMove, ago(60*time.Hour), streamA),
		event("e3", "T1", model.ActionMove, ago(40*time.Hour), streamA),
		event("e4", "T1", model.ActionMove, ago(20*time.Hour), streamA),
		event("e5", "T1", model.ActionMove, ago(30*time.Minute), streamA),
	}, bothLive)

	assertStanding(t, standings.Of(laneIn(epicID, "")), held(streamA, ago(80*time.Hour), did(model.ActionMove, "T1", ago(30*time.Minute))))
}

// TestALapsedClaimStaysLapsed: a claim lapses in the first gap of its run that
// is longer than the window, and a lapse is the end of a claim. Work its
// checkout does in the lane after the gap is no work on a claim that no longer
// exists, so the lane is nobody's until an establishing act takes it again.
//
// The gap is read the same way however recent the later work is, so the case
// is derived at that work's own instant, where it is as fresh as work can be.
func TestALapsedClaimStaysLapsed(t *testing.T) {
	issues, parents := epicOf(t, leaf(t, "T1", "", "plan"), leaf(t, "T2", "", "open"))
	events := []model.IssueEvent{
		event("e1", "T1", model.ActionStart, ago(47*24*time.Hour), streamA),
		event("e2", "T1", model.ActionMove, now, streamA),
	}
	evidence, err := claims.NewEvidence(issues, parents, events)
	if err != nil {
		t.Fatalf("NewEvidence() error = %v", err)
	}
	lane := laneIn(epicID, "")

	assertStanding(t, claims.Derive(evidence, fresh, bothLive).Of(lane), claims.Unclaimed{})

	// Taking the lane again is an establishing act, and it holds at once.
	retaken := append(slices.Clone(events), event("e3", "T2", model.ActionStart, now, streamA))
	evidence, err = claims.NewEvidence(issues, parents, retaken)
	if err != nil {
		t.Fatalf("NewEvidence() error = %v", err)
	}
	assertStanding(t, claims.Derive(evidence, fresh, bothLive).Of(lane), held(streamA, now, did(model.ActionStart, "T2", now)))
}

// TestOnlyWorkKeepsAClaimAlive: the holder's own checkout acts in its lane
// inside the window of a start that has since aged out of it. Only work on the
// claim — a move — keeps the claim verified. Every other act leaves it
// expired: a field edit, filing a ticket and closing or reopening one are what
// a grooming pass in that checkout does, a retention verb moves a ticket off
// the axis of work, and a settle is nobody's act at all.
func TestOnlyWorkKeepsAClaimAlive(t *testing.T) {
	issues, parents := epicOf(t, leaf(t, "T1", "", "plan"), leaf(t, "T2", "", "open"))
	lane := laneIn(epicID, "")
	derived := func(action model.ActionName) claims.Standing {
		return derive(t, issues, parents, []model.IssueEvent{
			event("e1", "T1", model.ActionStart, ago(30*time.Hour), streamA),
			event("e2", "T1", action, ago(7*time.Hour), streamA),
		}, bothLive).Of(lane)
	}

	assertStanding(t, derived(model.ActionMove), held(streamA, ago(30*time.Hour), did(model.ActionMove, "T1", ago(7*time.Hour))))
	for _, action := range []model.ActionName{
		"", model.ActionCreated, model.ActionSettle,
		model.ActionClose, model.ActionReopen,
		model.ActionArchive, model.ActionUnarchive, model.ActionDelete, model.ActionRestore,
	} {
		t.Run(string(action), func(t *testing.T) {
			assertStanding(t, derived(action), claims.Unclaimed{})
		})
	}
}

// TestAnActThatIsNotWorkMovesNoEvidence: a fresh claim's evidence is its last
// work, so a grooming edit its checkout makes afterwards is not what the claim
// line names as verifying it.
func TestAnActThatIsNotWorkMovesNoEvidence(t *testing.T) {
	issues, parents := epicOf(t, leaf(t, "T1", "", "plan"))
	standings := derive(t, issues, parents, []model.IssueEvent{
		event("e1", "T1", model.ActionStart, ago(3*time.Hour), streamA),
		event("e2", "T1", model.ActionMove, ago(2*time.Hour), streamA),
		event("e3", "T1", "", ago(time.Hour), streamA),
		event("e4", "T1", model.ActionSettle, ago(30*time.Minute), streamA),
	}, bothLive)

	assertStanding(t, standings.Of(laneIn(epicID, "")), held(streamA, ago(3*time.Hour), did(model.ActionMove, "T1", ago(2*time.Hour))))
}

// TestCompletingEstablishes pins `done` as an establishing verb: a checkout that
// finished a ticket and is halfway through the lane still holds it.
func TestCompletingEstablishes(t *testing.T) {
	issues, parents := epicOf(t, leaf(t, "T1", "", "closed"), leaf(t, "T2", "", "open"))
	standings := derive(t, issues, parents, []model.IssueEvent{
		event("e1", "T1", model.ActionDone, ago(time.Hour), streamA),
	}, bothLive)

	assertStanding(t, standings.Of(laneIn(epicID, "")), held(streamA, ago(time.Hour), did(model.ActionDone, "T1", ago(time.Hour))))
}

// TestDriveByEditsDoNotEstablish is the rule the design names outright: a comment
// or a grooming edit from another checkout must not capture an epic.
func TestDriveByEditsDoNotEstablish(t *testing.T) {
	issues, parents := epicOf(t, leaf(t, "T1", "", "plan"))
	standings := derive(t, issues, parents, []model.IssueEvent{
		event("e1", "T1", model.ActionStart, ago(3*time.Hour), streamA),
		// B edits a field, archives something, and closes a duplicate — all
		// after A started, and none of it a claim on A's lane.
		event("e2", "T1", "", ago(2*time.Hour), streamB),
		event("e3", "T1", model.ActionArchive, ago(90*time.Minute), streamB),
		event("e4", "T1", model.ActionClose, ago(time.Hour), streamB),
	}, bothLive)

	assertStanding(t, standings.Of(laneIn(epicID, "")), held(streamA, ago(3*time.Hour), did(model.ActionStart, "T1", ago(3*time.Hour))))
}

// TestLatestEstablisherHoldsAcrossCheckouts: two checkouts both started work in
// one lane, as an offline race leaves it, and the lane is held by the one whose
// establishing event is latest.
func TestLatestEstablisherHoldsAcrossCheckouts(t *testing.T) {
	issues, parents := epicOf(t, leaf(t, "T1", "", "plan"), leaf(t, "T2", "", "plan"))
	standings := derive(t, issues, parents, []model.IssueEvent{
		event("e1", "T1", model.ActionStart, ago(3*time.Hour), streamA),
		event("e2", "T2", model.ActionStart, ago(time.Hour), streamB),
	}, bothLive)

	assertStanding(t, standings.Of(laneIn(epicID, "")), held(streamB, ago(time.Hour), did(model.ActionStart, "T2", ago(time.Hour))))
}

// TestLaneGranularity is the design's reason for choosing the lane over the
// epic: one started ticket in a deliberately multi-lane catch-all epic must not
// monopolize the independent work beside it.
func TestLaneGranularity(t *testing.T) {
	issues, parents := epicOf(t,
		leaf(t, "T1", "bugs", "plan"),
		leaf(t, "T2", "docs", "open"),
	)
	standings := derive(t, issues, parents, []model.IssueEvent{
		event("e1", "T1", model.ActionStart, ago(time.Hour), streamA),
	}, bothLive)

	assertStanding(t, standings.Of(laneIn(epicID, "bugs")), held(streamA, ago(time.Hour), did(model.ActionStart, "T1", ago(time.Hour))))
	assertStanding(t, standings.Of(laneIn(epicID, "docs")), claims.Unclaimed{})
}

// TestCrossEpicDependencyClaimsOnlyItsOwnLane: pulling a dependency onto a
// stream's path produces evidence in that ticket's lane, never in the
// neighbouring epic that happens to contain it.
func TestCrossEpicDependencyClaimsOnlyItsOwnLane(t *testing.T) {
	dependency := leaf(t, "D1", "", "plan")
	neighbour := leaf(t, "D2", "", "open")
	other := container(t, "E2", dependency, neighbour)

	mine := leaf(t, "T1", "", "open")
	epic := container(t, epicID, mine)

	issues := []model.Issue{epic, other, mine, dependency, neighbour}
	parents := map[model.ID]model.ID{mine.ID: epic.ID, dependency.ID: other.ID, neighbour.ID: other.ID}

	standings := derive(t, issues, parents, []model.IssueEvent{
		event("e1", "D1", model.ActionStart, ago(time.Hour), streamA),
	}, bothLive)

	// The dependency's own lane is held...
	assertStanding(t, standings.Of(laneIn("E2", "")), held(streamA, ago(time.Hour), did(model.ActionStart, "D1", ago(time.Hour))))
	// ...and reaching into E2 claimed nothing in the stream's own epic.
	assertStanding(t, standings.Of(laneIn(epicID, "")), claims.Unclaimed{})
}

// TestParentlessTicketIsItsOwnLane covers the third lane shape.
func TestParentlessTicketIsItsOwnLane(t *testing.T) {
	solo := leaf(t, "S1", "", "plan")
	other := leaf(t, "S2", "", "open")
	standings := derive(t, []model.Issue{solo, other}, nil, []model.IssueEvent{
		event("e1", "S1", model.ActionStart, ago(time.Hour), streamA),
	}, bothLive)

	assertStanding(t, standings.Of(soloLane("S1")), held(streamA, ago(time.Hour), did(model.ActionStart, "S1", ago(time.Hour))))
	assertStanding(t, standings.Of(soloLane("S2")), claims.Unclaimed{})
}

// TestColdStartDerivesThePublicCheckout is the design's graceful-upgrade
// promise: a repository whose whole history predates attribution derives the
// public checkout as holder rather than nothing. Recent history holds the lane;
// real pre-attribution evidence is far older than the freshness window, so
// those lanes are Unclaimed — available to everyone, with nothing said about
// the history behind them.
func TestColdStartDerivesThePublicCheckout(t *testing.T) {
	issues, parents := epicOf(t, leaf(t, "T1", "", "plan"), leaf(t, "T2", "", "open"))
	lane := laneIn(epicID, "")

	recent := derive(t, issues, parents, []model.IssueEvent{
		event("e1", "T1", model.ActionStart, ago(time.Hour), public),
		event("e2", "T2", model.ActionDone, ago(30*time.Minute), public),
	}, assumeLive)
	assertStanding(t, recent.Of(lane), held(public, ago(30*time.Minute), did(model.ActionDone, "T2", ago(30*time.Minute))))

	aged := derive(t, issues, parents, []model.IssueEvent{
		event("e1", "T1", model.ActionStart, ago(90*24*time.Hour), public),
		event("e2", "T2", model.ActionDone, ago(89*24*time.Hour), public),
	}, assumeLive)
	assertStanding(t, aged.Of(lane), claims.Unclaimed{})
}

// TestEvidenceRefusesAPartialRead: the completing event that decides a lane's
// holder can sit on a closed ticket, so a caller that filtered its issue list
// must be told rather than handed a plausible "unclaimed".
func TestEvidenceRefusesAPartialRead(t *testing.T) {
	issues, parents := epicOf(t, leaf(t, "T2", "", "open"))
	if _, err := claims.NewEvidence(issues, parents, []model.IssueEvent{
		event("e1", "T1", model.ActionDone, ago(time.Hour), streamA),
	}); err == nil {
		t.Fatal("NewEvidence() with an event about an unsupplied issue = nil error, want a refusal")
	}
}

// TestEvidenceRefusesAnUnsuppliedParent: an issue's lane is read off its parent,
// so a parent missing from the issues would place its children as solo lanes —
// a plausible partition, and a wrong one.
func TestEvidenceRefusesAnUnsuppliedParent(t *testing.T) {
	child := leaf(t, "T1", "", "open")
	if _, err := claims.NewEvidence([]model.Issue{child}, map[model.ID]model.ID{child.ID: epicID}, nil); err == nil {
		t.Fatal("NewEvidence() with a parent that was not supplied = nil error, want a refusal")
	}
}

// familyOf is the reading of T1's lane family: a lane of T1 and T2, and T3 in
// another lane of the same epic.
func familyOf(t *testing.T, events []model.IssueEvent) claims.Family {
	t.Helper()
	issues, parents := epicOf(t, leaf(t, "T1", "here", "open"), leaf(t, "T2", "here", "closed"), leaf(t, "T3", "there", "open"))
	return claims.Family{
		Issues:        issues[1:],
		ParentByChild: parents,
		ParentMetadata: map[model.ID]claims.ParentMetadata{
			epicID: {IssueType: model.TypeEpic, Topic: "core"},
		},
		Events: events,
	}
}

// TestNewLaneKeepsTheLaneItsIssueIsIn: the family reaches past the lane, and the
// reading stops at it, so a sibling's event moves neither the standing nor the
// count.
func TestNewLaneKeepsTheLaneItsIssueIsIn(t *testing.T) {
	lane, err := claims.NewLane("T1", familyOf(t, []model.IssueEvent{
		event("e1", "T2", model.ActionDone, ago(time.Hour), streamA),
		event("e2", "T3", model.ActionStart, ago(time.Minute), streamB),
	}))
	if err != nil {
		t.Fatalf("NewLane() error = %v", err)
	}
	if lane.ID() != laneIn(epicID, "here") {
		t.Errorf("ID() = %v, want the lane T1 is in", lane.ID())
	}
	assertStanding(t, lane.Standing(fresh, assumeLive), held(streamA, ago(time.Hour), did(model.ActionDone, "T2", ago(time.Hour))))
	if got := lane.Progress().Progress; got != (claims.Progress{Done: 1, Total: 2}) {
		t.Errorf("Progress() = %+v, want 1 of 2", got)
	}
}

// TestNewLaneRefusesWhatNewEvidenceRefuses: an event naming a ticket the issue
// read lost is the wrong answer the type exists to stop, a lane reading
// "unclaimed" while somebody holds it. The events of a family come from a read
// that shares no id list with its issues, so the event is still there to name
// the loss.
func TestNewLaneRefusesWhatNewEvidenceRefuses(t *testing.T) {
	lostTicket := familyOf(t, []model.IssueEvent{event("e1", "T9", model.ActionDone, ago(time.Hour), streamA)})
	if _, err := claims.NewLane("T1", lostTicket); err == nil {
		t.Error("NewLane() with an event naming an unsupplied issue = nil error, want a refusal")
	}
	lostParent := familyOf(t, nil)
	lostParent.ParentMetadata = nil
	if _, err := claims.NewLane("T1", lostParent); err == nil {
		t.Error("NewLane() with no type for a parent = nil error, want a refusal")
	}
	if _, err := claims.NewLane("T9", familyOf(t, nil)); err == nil {
		t.Error("NewLane() for an issue the family does not hold = nil error, want a refusal")
	}
}

// TestDeriveIsOrderIndependent: NewEvidence imposes the total order the
// predicate reads, so a caller handing events over shuffled gets the same claims
// as one handing them over sorted.
func TestDeriveIsOrderIndependent(t *testing.T) {
	issues, parents := epicOf(t, leaf(t, "T1", "", "plan"), leaf(t, "T2", "", "open"))
	ascending := []model.IssueEvent{
		event("e1", "T1", model.ActionStart, ago(5*time.Hour), streamA),
		event("e2", "T2", model.ActionStart, ago(2*time.Hour), streamB),
		event("e3", "T1", model.ActionMove, ago(time.Hour), streamA),
	}
	shuffled := []model.IssueEvent{ascending[2], ascending[0], ascending[1]}

	lane := laneIn(epicID, "")
	assertStanding(t,
		derive(t, issues, parents, shuffled, bothLive).Of(lane),
		derive(t, issues, parents, ascending, bothLive).Of(lane),
	)
}

// TestDeriveDoesNotConsumeItsEvidence: one reading, derived twice — once by a
// machine that has proven the holder gone and once by a machine that cannot
// check — must give each its own answer. A derivation that pruned in place would
// leave the second call reading a backlog quietly missing the events the first
// one decided to ignore.
func TestDeriveDoesNotConsumeItsEvidence(t *testing.T) {
	issues, parents := epicOf(t, leaf(t, "T1", "", "open"))
	evidence, err := claims.NewEvidence(issues, parents, []model.IssueEvent{
		event("e1", "T1", model.ActionStart, ago(time.Hour), streamA),
	})
	if err != nil {
		t.Fatalf("NewEvidence() error = %v", err)
	}

	lane := laneIn(epicID, "")
	pruned := claims.Derive(evidence, fresh, claims.NewLocalCheckouts(workspaceID, nil))
	assertStanding(t, pruned.Of(lane), claims.Unclaimed{})

	// The same reading, asked again by a machine that cannot enumerate.
	assertStanding(t, claims.Derive(evidence, fresh, assumeLive).Of(lane),
		held(streamA, ago(time.Hour), did(model.ActionStart, "T1", ago(time.Hour))))
}

// TestUnknownLaneReadsAsUnclaimed: Standings.Of is total, so a lookup the
// derivation never saw yields the zero state rather than a nil interface.
func TestUnknownLaneReadsAsUnclaimed(t *testing.T) {
	assertStanding(t, claims.Standings{}.Of(laneIn("nope", "")), claims.Unclaimed{})
}

// assertStanding compares two standings by variant and, for Held, by tenure.
// Tenure holds time.Time, which assertTenure compares with Equal rather than ==,
// so Held is not compared with == as a whole.
//
// Spelled out means every field must be spelled: a variant that grows one and
// does not grow a line here goes on passing, and passing is what it will look
// like.
// [LAW:one-source-of-truth]
func assertStanding(t *testing.T, got, want claims.Standing) {
	t.Helper()
	switch expected := want.(type) {
	case claims.Unclaimed:
		if _, ok := got.(claims.Unclaimed); !ok {
			t.Fatalf("standing = %#v, want Unclaimed", got)
		}
	case claims.Held:
		actual, ok := got.(claims.Held)
		if !ok {
			t.Fatalf("standing = %#v, want Held%+v", got, expected.Tenure)
		}
		assertTenure(t, actual.Tenure, expected.Tenure)
	default:
		t.Fatalf("unhandled expected standing %#v", want)
	}
}

func assertTenure(t *testing.T, got, want claims.Tenure) {
	t.Helper()
	if got.By != want.By {
		t.Fatalf("holder = %v, want %v", got.By, want.By)
	}
	if !got.Since.Equal(want.Since) {
		t.Fatalf("since = %s, want %s", got.Since, want.Since)
	}
	if got.LastActivity.Action != want.LastActivity.Action || got.LastActivity.IssueID != want.LastActivity.IssueID || !got.LastActivity.At.Equal(want.LastActivity.At) {
		t.Fatalf("last activity = %s %s at %s, want %s %s at %s", got.LastActivity.Action, got.LastActivity.IssueID, got.LastActivity.At, want.LastActivity.Action, want.LastActivity.IssueID, want.LastActivity.At)
	}
}
