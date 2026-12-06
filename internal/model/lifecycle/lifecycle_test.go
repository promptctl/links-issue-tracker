package lifecycle

import (
	"errors"
	"testing"
	"time"
)

// customSet is a workspace's own statuses, two per category, so a test that
// passes under it proves its rule reads the category and not the default
// names.
func customSet(t *testing.T) StatusSet {
	t.Helper()
	return mustSet(t, []string{"todo", "icebox"}, []string{"doing", "qa"}, []string{"shipped", "dropped"}, nil)
}

// TestNewStatusVariantFollowsTheSet pins that the set, not the name, decides
// the variant: each name lands in the category the set gives it and keeps its
// name; a name the set does not define reads in the category its row's close
// gives it, not started without one.
func TestNewStatusVariantFollowsTheSet(t *testing.T) {
	cases := []struct {
		set  StatusSet
		name StatusName
		want Category
	}{
		{DefaultStatuses(), "open", NotStarted},
		{DefaultStatuses(), "plan", Active},
		{DefaultStatuses(), "review", Active},
		{DefaultStatuses(), "closed", Finished},
		{DefaultStatuses(), "gone", NotStarted},
		{customSet(t), "icebox", NotStarted},
		{customSet(t), "qa", Active},
		{customSet(t), "dropped", Finished},
		{customSet(t), "plan", NotStarted},
	}
	for _, tc := range cases {
		got := NewStatus(tc.name, tc.set, nil, nil, nil)
		if got.Category() != tc.want {
			t.Errorf("NewStatus(%q).Category() = %s, want %s", tc.name, got.Category(), tc.want)
		}
		if got.Name() != tc.name {
			t.Errorf("NewStatus(%q).Name() = %q, want the name it was built with", tc.name, got.Name())
		}
	}
	stamp := testAt
	wontfix := ResolutionWontfix
	for _, row := range []struct {
		closedAt   *time.Time
		resolution *Resolution
	}{{&stamp, nil}, {nil, &wontfix}, {&stamp, &wontfix}} {
		if got := NewStatus("gone", DefaultStatuses(), row.closedAt, row.resolution, nil); got.Category() != Finished || got.Name() != "gone" {
			t.Errorf("NewStatus(gone, closed_at %v, resolution %v) = %q %s, want gone, finished: a row that records a close was closed", row.closedAt, row.resolution, got.Name(), got.Category())
		}
		if got := NewStatus("open", DefaultStatuses(), row.closedAt, row.resolution, nil).Category(); got != NotStarted {
			t.Errorf("NewStatus(open, closed_at %v, resolution %v).Category() = %s, want not started: the set decides a status it defines", row.closedAt, row.resolution, got)
		}
	}
}

// TestNewStatusClosedAtBelongsOnlyToFinished pins the sum-type invariant: a
// close timestamp is carried only by the finished variant. The other variants
// have no field to hold it, so ClosedAt() is nil regardless of what gets
// passed in.
func TestNewStatusClosedAtBelongsOnlyToFinished(t *testing.T) {
	stamp := time.Unix(1_700_000_000, 0).UTC()
	set := DefaultStatuses()
	if got := NewStatus("open", set, &stamp, nil, nil).ClosedAt(); got != nil {
		t.Fatalf("open ClosedAt() = %v, want nil — not started carries no close time", got)
	}
	if got := NewStatus("plan", set, &stamp, nil, nil).ClosedAt(); got != nil {
		t.Fatalf("plan ClosedAt() = %v, want nil — active carries no close time", got)
	}
	if got := NewStatus("closed", set, &stamp, nil, nil).ClosedAt(); got == nil || !got.Equal(stamp) {
		t.Fatalf("closed ClosedAt() = %v, want %v", got, stamp)
	}
	if got := NewStatus("qa", customSet(t), &stamp, nil, nil).ClosedAt(); got != nil {
		t.Fatalf("custom qa ClosedAt() = %v, want nil — active carries no close time", got)
	}
	if got := NewStatus("dropped", customSet(t), &stamp, nil, nil).ClosedAt(); got == nil || !got.Equal(stamp) {
		t.Fatalf("custom dropped ClosedAt() = %v, want %v", got, stamp)
	}
	if got := NewStatus("shipped", set, &stamp, nil, nil).ClosedAt(); got == nil || !got.Equal(stamp) {
		t.Fatalf("undefined shipped ClosedAt() = %v, want %v: its close makes it finished, and finished keeps it", got, stamp)
	}
}

// TestApplyVerbMatrix exercises every (from, verb) pair: a verb moves a
// ticket into its category's first status, and a ticket already in that
// category stays in the status it holds. The custom set proves the rule is
// by category: start on `icebox` enters `doing`, reopen on `icebox` keeps it.
// A status the set does not define, on a row with no close, reads as not
// started: reopen leaves it where it stands and done moves it.
func TestApplyVerbMatrix(t *testing.T) {
	start, done, closeIt, reopen := Start{}, Done{}, Close{Outcome: Wontfix{}}, Reopen{}
	cases := []struct {
		set    StatusSet
		from   StatusName
		action StatusAction
		want   StatusName
	}{
		{DefaultStatuses(), "open", start, "plan"},
		{DefaultStatuses(), "open", done, "closed"},
		{DefaultStatuses(), "open", closeIt, "closed"},
		{DefaultStatuses(), "open", reopen, "open"},
		{DefaultStatuses(), "gone", reopen, "gone"},
		{DefaultStatuses(), "gone", done, "closed"},
		{DefaultStatuses(), "plan", start, "plan"},
		{DefaultStatuses(), "review", start, "review"},
		{DefaultStatuses(), "review", done, "closed"},
		{DefaultStatuses(), "review", closeIt, "closed"},
		{DefaultStatuses(), "review", reopen, "open"},
		{DefaultStatuses(), "closed", start, "plan"},
		{DefaultStatuses(), "closed", done, "closed"},
		{DefaultStatuses(), "closed", closeIt, "closed"},
		{DefaultStatuses(), "closed", reopen, "open"},
		{customSet(t), "icebox", start, "doing"},
		{customSet(t), "icebox", reopen, "icebox"},
		{customSet(t), "qa", start, "qa"},
		{customSet(t), "qa", done, "shipped"},
		{customSet(t), "qa", reopen, "todo"},
		{customSet(t), "dropped", done, "dropped"},
		{customSet(t), "dropped", start, "doing"},
		{customSet(t), "dropped", reopen, "todo"},
	}
	for _, tc := range cases {
		next, err := NewStatus(tc.from, tc.set, nil, nil, nil).Apply(tc.action, tc.set, testAt)
		if err != nil {
			t.Fatalf("Apply(%s on %q) error = %v", tc.action.Name(), tc.from, err)
		}
		if got := next.(StatusPrimitive).Name(); got != tc.want {
			t.Errorf("Apply(%s on %q).Name() = %q, want %q", tc.action.Name(), tc.from, got, tc.want)
		}
	}
}

// TestApplySameCategoryReturnsReceiverUnchanged pins the no-op contract that
// downstream store layers depend on: when the action's target category is the
// one the ticket is in, Apply returns the receiver verbatim — its status name,
// and for a re-close its outcome, which the new outcome deliberately does NOT
// rewrite — so the store's plan can recognize same-category calls without
// re-deriving them.
func TestApplySameCategoryReturnsReceiverUnchanged(t *testing.T) {
	closedAt := time.Unix(1_700_000_000, 0).UTC()
	obsolete := ResolutionObsolete
	duplicate := ResolutionDuplicate
	target := "links-abc1"
	set := DefaultStatuses()
	custom := customSet(t)
	cases := []struct {
		set    StatusSet
		from   StatusPrimitive
		action StatusAction
	}{
		{set, NewStatus("open", set, nil, nil, nil), Reopen{}},
		{set, NewStatus("review", set, nil, nil, nil), Start{Assignee: "someone"}},
		{set, NewStatus("closed", set, &closedAt, &obsolete, nil), Done{}},
		{set, NewStatus("closed", set, &closedAt, &obsolete, nil), Close{Outcome: Wontfix{}}},
		// A re-close on a redirecting leaf keeps BOTH halves of the existing
		// close payload — the new outcome's different target must not rewrite
		// the recorded one.
		{set, NewStatus("closed", set, &closedAt, &duplicate, &target), Close{Outcome: Duplicate{Of: "links-other"}}},
		{custom, NewStatus("dropped", custom, &closedAt, &obsolete, nil), Done{}},
		{custom, NewStatus("icebox", custom, nil, nil, nil), Reopen{}},
	}
	for _, tc := range cases {
		next, err := tc.from.Apply(tc.action, tc.set, testAt)
		if err != nil {
			t.Fatalf("Apply(%s on %q) error = %v", tc.action.Name(), tc.from.Name(), err)
		}
		got := next.(StatusPrimitive)
		if got.Name() != tc.from.Name() {
			t.Fatalf("Apply(%s on %q) changed status to %q", tc.action.Name(), tc.from.Name(), got.Name())
		}
		if !timePtrEqual(got.ClosedAt(), tc.from.ClosedAt()) {
			t.Fatalf("Apply(%s on %q) mutated ClosedAt: got %v, want %v", tc.action.Name(), tc.from.Name(), got.ClosedAt(), tc.from.ClosedAt())
		}
		if !resolutionPtrEqual(got.Resolution(), tc.from.Resolution()) {
			t.Fatalf("Apply(%s on %q) mutated Resolution: got %v, want %v", tc.action.Name(), tc.from.Name(), got.Resolution(), tc.from.Resolution())
		}
		if !stringPtrEqual(got.RedirectTarget(), tc.from.RedirectTarget()) {
			t.Fatalf("Apply(%s on %q) mutated RedirectTarget: got %v, want %v", tc.action.Name(), tc.from.Name(), got.RedirectTarget(), tc.from.RedirectTarget())
		}
	}
}

// mustApply is the leaf after action under set, failing the test on a refusal.
func mustApply(t *testing.T, from StatusPrimitive, action StatusAction, set StatusSet) StatusPrimitive {
	t.Helper()
	next, err := from.Apply(action, set, testAt)
	if err != nil {
		t.Fatalf("Apply(%s on %q) error = %v", action.Name(), from.Name(), err)
	}
	return next.(StatusPrimitive)
}

// TestApplyClosedAtBookkeeping locks in the close-timestamp invariant under the
// sum type: a transition into finished stamps a timestamp; every transition out
// of finished lands on a variant that structurally cannot hold one, so the
// timestamp is gone.
func TestApplyClosedAtBookkeeping(t *testing.T) {
	priorClosed := time.Unix(1_700_000_000, 0).UTC()
	set := DefaultStatuses()

	if closedAt := mustApply(t, NewStatus("open", set, nil, nil, nil), Close{Outcome: Wontfix{}}, set).ClosedAt(); closedAt == nil {
		t.Fatal("Apply(close on open).ClosedAt() = nil, want stamped")
	}
	if closedAt := mustApply(t, NewStatus("impl", set, nil, nil, nil), Done{}, set).ClosedAt(); closedAt == nil {
		t.Fatal("Apply(done on impl).ClosedAt() = nil, want stamped")
	}
	if closedAt := mustApply(t, NewStatus("closed", set, &priorClosed, nil, nil), Reopen{}, set).ClosedAt(); closedAt != nil {
		t.Fatalf("Apply(reopen on closed).ClosedAt() = %v, want nil", closedAt)
	}
	if closedAt := mustApply(t, NewStatus("closed", set, &priorClosed, nil, nil), Start{}, set).ClosedAt(); closedAt != nil {
		t.Fatalf("Apply(start on closed).ClosedAt() = %v, want nil — active carries no close time", closedAt)
	}
}

// TestApplyCloseCarriesOutcomeThroughMachine pins the payload threading: a
// close's outcome arrives WITH the close, landing on the finished variant as
// its resolution, instead of being re-attached after the state machine. Done is
// the neutral success close and records none.
func TestApplyCloseCarriesOutcomeThroughMachine(t *testing.T) {
	set := DefaultStatuses()
	open := NewStatus("open", set, nil, nil, nil)
	closed := mustApply(t, open, Close{Outcome: Duplicate{Of: "links-abc1"}}, set)
	if got := closed.Resolution(); got == nil || *got != ResolutionDuplicate {
		t.Fatalf("Apply(close duplicate).Resolution() = %v, want %q", got, ResolutionDuplicate)
	}
	if target := closed.RedirectTarget(); target == nil || *target != "links-abc1" {
		t.Fatalf("Apply(close duplicate).RedirectTarget() = %v, want links-abc1 — the outcome's target travels through the machine", target)
	}

	superseded := mustApply(t, open, Close{Outcome: Superseded{By: "links-new1"}}, set)
	if target := superseded.RedirectTarget(); target == nil || *target != "links-new1" {
		t.Fatalf("Apply(close superseded).RedirectTarget() = %v, want links-new1", target)
	}

	wontfix := mustApply(t, open, Close{Outcome: Wontfix{}}, set)
	if target := wontfix.RedirectTarget(); target != nil {
		t.Fatalf("Apply(close wontfix).RedirectTarget() = %v, want nil — terminal outcomes carry no target", target)
	}

	done := mustApply(t, NewStatus("plan", set, nil, nil, nil), Done{}, set)
	if got := done.Resolution(); got != nil {
		t.Fatalf("Apply(done).Resolution() = %v, want nil — done records no resolution", got)
	}
	if target := done.RedirectTarget(); target != nil {
		t.Fatalf("Apply(done).RedirectTarget() = %v, want nil", target)
	}
}

// TestApplyCloseNormalizesBlankRedirectTarget pins the empty-target
// normalization: a redirecting close whose target is blank lands as absent
// (nil), the one representation the store's validation floor keys on.
func TestApplyCloseNormalizesBlankRedirectTarget(t *testing.T) {
	set := DefaultStatuses()
	open := NewStatus("open", set, nil, nil, nil)
	if target := mustApply(t, open, Close{Outcome: Duplicate{Of: "   "}}, set).RedirectTarget(); target != nil {
		t.Fatalf("Apply(close duplicate of blank).RedirectTarget() = %v, want nil", target)
	}
	if target := mustApply(t, open, Close{Outcome: Duplicate{Of: "  links-abc1  "}}, set).RedirectTarget(); target == nil || *target != "links-abc1" {
		t.Fatalf("Apply(close duplicate of padded).RedirectTarget() = %v, want trimmed links-abc1", target)
	}
}

// TestApplyMoveStaysInsideTheCategory pins move: it changes the status inside
// the category the ticket is in, keeps a finished ticket's close fields,
// refuses a name in another category or outside the set, and moving to the
// status already held is the no-op.
func TestApplyMoveStaysInsideTheCategory(t *testing.T) {
	set := DefaultStatuses()
	custom := customSet(t)
	closedAt := time.Unix(1_700_000_000, 0).UTC()
	wontfix := ResolutionWontfix

	if got := mustApply(t, NewStatus("plan", set, nil, nil, nil), Move{To: "review"}, set); got.Name() != "review" || got.Category() != Active {
		t.Fatalf("move plan->review = %q (%s), want review (active)", got.Name(), got.Category())
	}
	if got := mustApply(t, NewStatus("todo", custom, nil, nil, nil), Move{To: "icebox"}, custom); got.Name() != "icebox" {
		t.Fatalf("move todo->icebox = %q, want icebox", got.Name())
	}
	moved := mustApply(t, NewStatus("shipped", custom, &closedAt, &wontfix, nil), Move{To: "dropped"}, custom)
	if moved.Name() != "dropped" {
		t.Fatalf("move shipped->dropped = %q, want dropped", moved.Name())
	}
	if got := moved.ClosedAt(); got == nil || !got.Equal(closedAt) {
		t.Fatalf("move shipped->dropped ClosedAt() = %v, want %v kept", got, closedAt)
	}
	if got := moved.Resolution(); got == nil || *got != ResolutionWontfix {
		t.Fatalf("move shipped->dropped Resolution() = %v, want wontfix kept", got)
	}
	if got := mustApply(t, NewStatus("qa", custom, nil, nil, nil), Move{To: "qa"}, custom); got.Name() != "qa" {
		t.Fatalf("move qa->qa = %q, want qa", got.Name())
	}

	_, err := NewStatus("plan", set, nil, nil, nil).Apply(Move{To: "closed"}, set, testAt)
	var across CategoryMoveError
	if !errors.As(err, &across) {
		t.Fatalf("move plan->closed error = %v, want CategoryMoveError", err)
	}
	if across != (CategoryMoveError{From: "plan", To: "closed", FromCategory: Active, ToCategory: Finished}) {
		t.Fatalf("move plan->closed error = %#v", across)
	}

	_, err = NewStatus("doing", custom, nil, nil, nil).Apply(Move{To: "review"}, custom, testAt)
	var unknown UnknownStatusError
	if !errors.As(err, &unknown) || unknown.Name != "review" {
		t.Fatalf("move doing->review under a set without review error = %v, want UnknownStatusError for review", err)
	}
}

// TestNewStatusResolutionBelongsOnlyToFinished is the resolution analogue of
// the closed-at invariant: a resolution is carried only by the finished
// variant. The other variants have no field to hold it, so Resolution() is nil
// no matter what gets passed in — a resolution on an unfinished ticket is
// unrepresentable.
func TestNewStatusResolutionBelongsOnlyToFinished(t *testing.T) {
	wontfix := ResolutionWontfix
	set := DefaultStatuses()
	if got := NewStatus("open", set, nil, &wontfix, nil).Resolution(); got != nil {
		t.Fatalf("open Resolution() = %v, want nil — not started carries no resolution", got)
	}
	if got := NewStatus("merge", set, nil, &wontfix, nil).Resolution(); got != nil {
		t.Fatalf("merge Resolution() = %v, want nil — active carries no resolution", got)
	}
	got := NewStatus("closed", set, nil, &wontfix, nil).Resolution()
	if got == nil || *got != ResolutionWontfix {
		t.Fatalf("closed Resolution() = %v, want %q", got, ResolutionWontfix)
	}
}

// TestApplyReopenClearsResolution pins that leaving finished lands on a variant
// that structurally cannot hold a resolution, so reopening drops it — the same
// bookkeeping the close timestamp gets. The redirect target is the
// resolution's payload and drops with it.
func TestApplyReopenClearsResolution(t *testing.T) {
	duplicate := ResolutionDuplicate
	target := "links-abc1"
	set := DefaultStatuses()
	closed := NewStatus("closed", set, nil, &duplicate, &target)
	if got := closed.Resolution(); got == nil || *got != ResolutionDuplicate {
		t.Fatalf("precondition: closed Resolution() = %v, want %q", got, ResolutionDuplicate)
	}
	if got := closed.RedirectTarget(); got == nil || *got != target {
		t.Fatalf("precondition: closed RedirectTarget() = %v, want %q", got, target)
	}
	reopened := mustApply(t, closed, Reopen{}, set)
	if got := reopened.Resolution(); got != nil {
		t.Fatalf("Apply(reopen on closed).Resolution() = %v, want nil — not started carries no resolution", got)
	}
	if got := reopened.RedirectTarget(); got != nil {
		t.Fatalf("Apply(reopen on closed).RedirectTarget() = %v, want nil — not started carries no redirect", got)
	}
}

// TestNewStatusRedirectTargetRequiresRedirectingResolution pins the boundary
// invariant: the redirect target is the redirecting resolution's payload, so
// NewStatus attaches it only beside duplicate/superseded. Any other pairing —
// terminal resolution, no resolution, unfinished ticket — is dropped at the
// boundary, making "a redirect without a redirecting close" unrepresentable
// in a hydrated leaf.
func TestNewStatusRedirectTargetRequiresRedirectingResolution(t *testing.T) {
	target := "links-abc1"
	duplicate := ResolutionDuplicate
	superseded := ResolutionSuperseded
	wontfix := ResolutionWontfix
	set := DefaultStatuses()

	if got := NewStatus("closed", set, nil, &duplicate, &target).RedirectTarget(); got == nil || *got != target {
		t.Fatalf("closed duplicate RedirectTarget() = %v, want %q", got, target)
	}
	if got := NewStatus("closed", set, nil, &superseded, &target).RedirectTarget(); got == nil || *got != target {
		t.Fatalf("closed superseded RedirectTarget() = %v, want %q", got, target)
	}
	if got := NewStatus("closed", set, nil, &wontfix, &target).RedirectTarget(); got != nil {
		t.Fatalf("closed wontfix RedirectTarget() = %v, want nil — terminal resolutions carry no target", got)
	}
	if got := NewStatus("closed", set, nil, nil, &target).RedirectTarget(); got != nil {
		t.Fatalf("closed no-resolution RedirectTarget() = %v, want nil", got)
	}
	if got := NewStatus("open", set, nil, &duplicate, &target).RedirectTarget(); got != nil {
		t.Fatalf("open RedirectTarget() = %v, want nil — not started carries no redirect", got)
	}
	if got := NewStatus("plan", set, nil, &duplicate, &target).RedirectTarget(); got != nil {
		t.Fatalf("plan RedirectTarget() = %v, want nil", got)
	}
	// The hydration boundary applies the same trim-and-nil normalization the
	// close transition does, so a blank target from JSON or a legacy row can
	// never mint a second representation of "no known target".
	blank := "   "
	if got := NewStatus("closed", set, nil, &duplicate, &blank).RedirectTarget(); got != nil {
		t.Fatalf("closed duplicate with blank target RedirectTarget() = %v, want nil (normalized)", got)
	}
	padded := "  links-abc1  "
	if got := NewStatus("closed", set, nil, &duplicate, &padded).RedirectTarget(); got == nil || *got != "links-abc1" {
		t.Fatalf("closed duplicate with padded target RedirectTarget() = %v, want trimmed links-abc1", got)
	}
}

func TestParseResolutionRoundTrips(t *testing.T) {
	for _, want := range []Resolution{ResolutionDuplicate, ResolutionSuperseded, ResolutionObsolete, ResolutionWontfix} {
		got, err := ParseResolution(string(want))
		if err != nil {
			t.Fatalf("ParseResolution(%q) error = %v", want, err)
		}
		if got != want {
			t.Fatalf("ParseResolution(%q) = %q, want %q", want, got, want)
		}
	}
	if got, err := ParseResolution("  wontfix  "); err != nil || got != ResolutionWontfix {
		t.Fatalf("ParseResolution(padded) = %q, %v; want %q, nil", got, err, ResolutionWontfix)
	}
}

func TestParseResolutionRejectsInvalid(t *testing.T) {
	for _, input := range []string{"", "  ", "done", "fixed", "garbage"} {
		if _, err := ParseResolution(input); err == nil {
			t.Fatalf("ParseResolution(%q) = nil error, want rejection", input)
		}
	}
}

// TestRedirectsToCanonical pins the redirect subset: duplicate and superseded
// close in favor of a canonical ticket and carry a target; obsolete and wontfix
// are terminal. This predicate is the single source for "which resolutions take
// a target" — the `lit close` requirement and the store's redirect-edge write
// both key on it, so it must enumerate exactly the two redirect members.
func TestRedirectsToCanonical(t *testing.T) {
	want := map[Resolution]bool{
		ResolutionDuplicate:  true,
		ResolutionSuperseded: true,
		ResolutionObsolete:   false,
		ResolutionWontfix:    false,
	}
	for res, expect := range want {
		if got := res.RedirectsToCanonical(); got != expect {
			t.Fatalf("%s.RedirectsToCanonical() = %v, want %v", res, got, expect)
		}
	}
}

func timePtrEqual(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

func resolutionPtrEqual(a, b *Resolution) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func stringPtrEqual(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func TestAllOfCategory(t *testing.T) {
	set := DefaultStatuses()
	custom := customSet(t)
	leaf := func(s StatusSet, name StatusName) Lifecycle { return NewStatus(name, s, nil, nil, nil) }
	tests := []struct {
		name    string
		members []Lifecycle
		want    Category
	}{
		{name: "all not started", members: []Lifecycle{leaf(set, "open"), leaf(set, "")}, want: NotStarted},
		{name: "some finished", members: []Lifecycle{leaf(set, "open"), leaf(set, "closed")}, want: Active},
		{name: "some active", members: []Lifecycle{leaf(set, "open"), leaf(set, "review")}, want: Active},
		{name: "all finished", members: []Lifecycle{leaf(set, "closed"), leaf(set, "closed")}, want: Finished},
		{name: "no children", members: nil, want: NotStarted},
		{name: "custom all not started", members: []Lifecycle{leaf(custom, "todo"), leaf(custom, "icebox")}, want: NotStarted},
		{name: "custom some active", members: []Lifecycle{leaf(custom, "icebox"), leaf(custom, "qa")}, want: Active},
		{name: "custom all finished", members: []Lifecycle{leaf(custom, "shipped"), leaf(custom, "dropped")}, want: Finished},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := AllOf{Members: tt.members}.Category()
			if got != tt.want {
				t.Fatalf("Category() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestAllOfProgressCountsLeavesByCategory(t *testing.T) {
	set := DefaultStatuses()
	all := AllOf{Members: []Lifecycle{
		NewStatus("open", set, nil, nil, nil),
		AllOf{Members: []Lifecycle{
			NewStatus("impl", set, nil, nil, nil),
			NewStatus("review", set, nil, nil, nil),
			NewStatus("closed", set, nil, nil, nil),
		}},
	}}
	if got, want := all.Progress(), (Progress{NotStarted: 1, Active: 2, Finished: 1, Total: 4}); got != want {
		t.Fatalf("Progress() = %#v, want %#v", got, want)
	}
}

// Containers are structurally non-actionable: the model dispatch boundary
// relies on this to route them to the epic-aware rejection instead.
func TestAllOfIsNotActionable(t *testing.T) {
	var container Lifecycle = AllOf{Members: []Lifecycle{NewStatus("open", DefaultStatuses(), nil, nil, nil)}}
	if _, ok := container.(Actionable); ok {
		t.Fatal("AllOf satisfies Actionable; containers must not be actionable — their category derives from children")
	}
}

func TestWalkVisitsAllPrimitives(t *testing.T) {
	set := DefaultStatuses()
	tree := AllOf{Members: []Lifecycle{
		NewStatus("open", set, nil, nil, nil),
		AllOf{Members: []Lifecycle{
			NewStatus("plan", set, nil, nil, nil),
			NewStatus("closed", set, nil, nil, nil),
		}},
	}}
	var names []StatusName
	Walk(tree, func(current Lifecycle) bool {
		if status, ok := current.(StatusPrimitive); ok {
			names = append(names, status.Name())
		}
		return true
	})
	want := []StatusName{"open", "plan", "closed"}
	if len(names) != len(want) {
		t.Fatalf("visited statuses = %#v, want %#v", names, want)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Fatalf("visited statuses = %#v, want %#v", names, want)
		}
	}
}

type progressOnly struct {
	progress Progress
}

func (p progressOnly) Category() Category {
	return Active
}

func (p progressOnly) Progress() Progress {
	return p.progress
}

func TestAllOfProgressIncludesNonStatusLeafPrimitives(t *testing.T) {
	tree := AllOf{Members: []Lifecycle{
		NewStatus("open", DefaultStatuses(), nil, nil, nil),
		progressOnly{progress: Progress{Active: 2, Total: 2}},
	}}
	if got, want := tree.Progress(), (Progress{NotStarted: 1, Active: 2, Total: 3}); got != want {
		t.Fatalf("Progress() = %#v, want %#v", got, want)
	}
}

func TestParseActionValid(t *testing.T) {
	tests := []struct {
		input string
		want  ActionName
	}{
		{"start", ActionStart},
		{"Done", ActionDone},
		{"  close  ", ActionClose},
		{"REOPEN", ActionReopen},
	}
	for _, tt := range tests {
		got, err := ParseAction(tt.input)
		if err != nil {
			t.Fatalf("ParseAction(%q) error = %v", tt.input, err)
		}
		if got != tt.want {
			t.Fatalf("ParseAction(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

func TestParseActionRoundTrips(t *testing.T) {
	all := []ActionName{
		ActionStart, ActionDone, ActionClose, ActionReopen,
		ActionArchive, ActionUnarchive, ActionDelete, ActionRestore,
		ActionMove,
	}
	for _, a := range all {
		got, err := ParseAction(string(a))
		if err != nil {
			t.Fatalf("ParseAction(%q) unexpected error = %v", a, err)
		}
		if got != a {
			t.Fatalf("ParseAction(%q) = %q, want %q", a, got, a)
		}
	}
}

func TestParseActionRejectsUnknown(t *testing.T) {
	for _, input := range []string{"bogus", "", "transition", "lifecycle"} {
		_, err := ParseAction(input)
		if err == nil {
			t.Fatalf("ParseAction(%q) = nil error, want rejection", input)
		}
	}
}

// TestActionSumEncodings pins the persistence encodings of the sealed action
// sum: each variant's Name (the events-table verb) and, for the status subset,
// its Target — the one forward action→category map. Move's target is the
// category of the status it names, so it is read under a set. The retention
// variants are deliberately absent from the status table: they act on the
// Retention axis and are not StatusActions.
func TestActionSumEncodings(t *testing.T) {
	names := map[ActionName]Action{
		ActionStart:     Start{},
		ActionDone:      Done{},
		ActionClose:     Close{Outcome: Wontfix{}},
		ActionReopen:    Reopen{},
		ActionMove:      Move{To: "review"},
		ActionArchive:   Archive{},
		ActionUnarchive: Unarchive{},
		ActionDelete:    Delete{},
		ActionRestore:   Restore{},
	}
	for want, action := range names {
		if got := action.Name(); got != want {
			t.Fatalf("%T.Name() = %q, want %q", action, got, want)
		}
	}
	set := DefaultStatuses()
	custom := customSet(t)
	targets := []struct {
		action StatusAction
		set    StatusSet
		want   Category
	}{
		{Start{}, set, Active},
		{Reopen{}, set, NotStarted},
		{Done{}, set, Finished},
		{Close{Outcome: Wontfix{}}, set, Finished},
		{Move{To: "review"}, set, Active},
		{Move{To: "closed"}, set, Finished},
		{Move{To: "icebox"}, custom, NotStarted},
		{Move{To: "dropped"}, custom, Finished},
	}
	for _, tc := range targets {
		if got, err := tc.action.Target(tc.set); err != nil || got != tc.want {
			t.Fatalf("%#v.Target() = %q, %v; want %q", tc.action, got, err, tc.want)
		}
	}
	var unknown UnknownStatusError
	if _, err := (Move{To: "gone"}).Target(set); !errors.As(err, &unknown) || unknown.Name != "gone" {
		t.Fatalf("Move{gone}.Target() error = %v, want UnknownStatusError for gone: an undefined status has no category", err)
	}
	for _, retention := range []Action{Archive{}, Unarchive{}, Delete{}, Restore{}} {
		if _, ok := retention.(StatusAction); ok {
			t.Fatalf("%T satisfies StatusAction; retention actions have no status target", retention)
		}
	}
}

// TestOutcomeEncodingsAgreeWithRedirectPredicate pins the two projections of
// "which closes redirect" against each other: the close stamps the target
// structurally off the outcome variant, while the NewStatus hydration boundary
// (which only has the persisted resolution string) admits a target via
// Resolution.RedirectsToCanonical. A variant carries a target field exactly
// when its resolution redirects, so a target the close stamps can never be
// dropped at rehydration.
func TestOutcomeEncodingsAgreeWithRedirectPredicate(t *testing.T) {
	carriesTarget := map[Outcome]bool{
		Duplicate{Of: "links-abc1"}:  true,
		Superseded{By: "links-abc1"}: true,
		Obsolete{}:                   false,
		Wontfix{}:                    false,
	}
	wantResolution := map[Resolution]Outcome{
		ResolutionDuplicate:  Duplicate{Of: "links-abc1"},
		ResolutionSuperseded: Superseded{By: "links-abc1"},
		ResolutionObsolete:   Obsolete{},
		ResolutionWontfix:    Wontfix{},
	}
	for resolution, outcome := range wantResolution {
		if got := outcome.Resolution(); got != resolution {
			t.Fatalf("%T.Resolution() = %q, want %q", outcome, got, resolution)
		}
	}
	for outcome, hasTarget := range carriesTarget {
		if got := outcome.Resolution().RedirectsToCanonical(); got != hasTarget {
			t.Fatalf("%T carries a target = %v but %s.RedirectsToCanonical() = %v — the sum's shape and the read-side predicate drifted", outcome, hasTarget, outcome.Resolution(), got)
		}
	}
}

func TestCategoryDisplay(t *testing.T) {
	tests := []struct {
		category Category
		want     string
	}{
		{NotStarted, "not started"},
		{Active, "active"},
		{Finished, "finished"},
	}
	for _, tt := range tests {
		if got := tt.category.Display(); got != tt.want {
			t.Fatalf("Category(%q).Display() = %q, want %q", tt.category, got, tt.want)
		}
	}
}

// TestEveryActionHasAnInvocationVerb walks Actions(), the sealed enumeration
// that exists precisely so a consumer deciding something for every action can
// assert it covered the set rather than hope. A ninth action added without a
// verb fails here, rather than reaching a reader as a command that does not
// exist. The length check is the other half of coverage: an action removed
// from the sum leaves behind an entry nothing walks.
func TestEveryActionHasAnInvocationVerb(t *testing.T) {
	all := Actions()
	for _, action := range all {
		verb, ok := actionVerbs[action]
		if !ok {
			t.Fatalf("action %q has no invocation verb; add it to actionVerbs", action)
		}
		if verb == "" {
			t.Fatalf("action %q has an empty invocation verb", action)
		}
		if got := action.Verb(); got != verb {
			t.Fatalf("%q.Verb() = %q, want %q", action, got, verb)
		}
	}
	if len(actionVerbs) != len(all) {
		t.Fatalf("actionVerbs has %d entries, Actions() has %d -- every action has exactly one verb and no verb outlives its action", len(actionVerbs), len(all))
	}
}

// TestReopenIsInvokedAsOpenAndPersistedAsReopen pins the one action whose two
// names differ, in both directions, because each direction guards a different
// mistake. Collapsing the verb to the persisted name puts `reopen` into a
// refusal answering `lit open`; renaming the persisted encoding to match the
// command silently changes what the events table means for every row already
// written.
func TestReopenIsInvokedAsOpenAndPersistedAsReopen(t *testing.T) {
	if got := ActionReopen.Verb(); got != "open" {
		t.Fatalf("ActionReopen.Verb() = %q, want %q -- the command an agent types is `lit open`", got, "open")
	}
	if got := string(ActionReopen); got != "reopen" {
		t.Fatalf("ActionReopen = %q, want %q -- this is the encoding the events table already holds", got, "reopen")
	}
}

// TestOnlyReopenDivergesFromItsPersistedName turns "the two names agree for
// every action but one" from a remark into a checked claim. A second divergence
// appearing here is the signal to re-read every message that names an action,
// so the test names the set rather than counting it.
func TestOnlyReopenDivergesFromItsPersistedName(t *testing.T) {
	diverged := []ActionName{}
	for _, action := range Actions() {
		if action.Verb() != string(action) {
			diverged = append(diverged, action)
		}
	}
	want := []ActionName{ActionReopen}
	if len(diverged) != len(want) {
		t.Fatalf("actions whose verb differs from their persisted name = %v, want %v", diverged, want)
	}
	for i, action := range diverged {
		if action != want[i] {
			t.Fatalf("actions whose verb differs from their persisted name = %v, want %v", diverged, want)
		}
	}
}

// TestVerbRefusesAnActionOutsideTheSealedSet: a silent fallback to the
// persisted encoding is indistinguishable from correct output for every action
// whose two names agree. A panic is found by the test above; a fallback is
// found by a reader holding an unrunnable command.
func TestVerbRefusesAnActionOutsideTheSealedSet(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal(`ActionName("bogus").Verb() returned normally, want panic -- a missing verb must never fall back to the persisted encoding`)
		}
	}()
	_ = ActionName("bogus").Verb()
}

// testAt is the instant a test transition lands at, which a close stamps.
var testAt = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

// A close stamps the instant the write lands at, which the caller passes: the
// machine reads no clock, so one action on one state always yields one state.
func TestCloseStampsTheInstantItIsGiven(t *testing.T) {
	t.Parallel()
	at := time.Date(2025, 7, 4, 9, 30, 0, 0, time.FixedZone("x", -6*3600))
	for _, action := range []StatusAction{Done{}, Close{Outcome: Wontfix{}}} {
		next, err := NewStatus("plan", DefaultStatuses(), nil, nil, nil).Apply(action, DefaultStatuses(), at)
		if err != nil {
			t.Fatalf("Apply(%T) error = %v", action, err)
		}
		got := next.(StatusPrimitive).ClosedAt()
		if got == nil || !got.Equal(at) || got.Location() != time.UTC {
			t.Errorf("Apply(%T) ClosedAt() = %v, want %v in UTC", action, got, at.UTC())
		}
	}
}

// A status the set does not define reads in the category its row's close
// gives it, and a move out of it stays in that category, as from any other:
// a closed one moves among finished statuses with its close, and an unclosed
// one cannot reach finished without a verb.
func TestApplyMoveFromAnUndefinedStatusStaysInItsCategory(t *testing.T) {
	set := DefaultStatuses()
	closedAt := testAt.Add(-time.Hour)
	resolution := ResolutionWontfix
	shipped := NewStatus("shipped", set, &closedAt, &resolution, nil)
	closed := mustApply(t, shipped, Move{To: "closed"}, set)
	if closed.Category() != Finished || closed.ClosedAt() == nil || !closed.ClosedAt().Equal(closedAt) || closed.Resolution() == nil || *closed.Resolution() != resolution {
		t.Fatalf("move shipped->closed = %s %v %v, want finished with the row's close", closed.Category(), closed.ClosedAt(), closed.Resolution())
	}
	var crossing CategoryMoveError
	if _, err := shipped.Apply(Move{To: "review"}, set, testAt); !errors.As(err, &crossing) {
		t.Fatalf("move closed shipped->review error = %v, want CategoryMoveError", err)
	}
	qa := NewStatus("qa", set, nil, nil, nil)
	if _, err := qa.Apply(Move{To: "closed"}, set, testAt); !errors.As(err, &crossing) {
		t.Fatalf("move unclosed qa->closed error = %v, want CategoryMoveError: only a verb finishes a ticket", err)
	}
	if got := mustApply(t, qa, Move{To: "open"}, set); got.Category() != NotStarted || got.Name() != "open" {
		t.Fatalf("move unclosed qa->open = %q %s, want open, not started", got.Name(), got.Category())
	}
	var unknown UnknownStatusError
	if _, err := qa.Apply(Move{To: "gone"}, set, testAt); !errors.As(err, &unknown) || unknown.Name != "gone" {
		t.Fatalf("move qa->gone error = %v, want UnknownStatusError for gone", err)
	}
}

// A carry keeps a ticket's category, and a ticket in a status the set does not
// define has the one its row's close gives it: the carry takes it to the
// status the set renames from it in that category, or that category's first.
func TestCarriedByCarriesAnUndefinedStatusInItsRowsCategory(t *testing.T) {
	closedAt := testAt
	renames := mustSet(t, []string{"open", "triage"}, []string{"plan", "review"}, []string{"closed", "shipped"}, map[string][]string{"triage": {"qa"}, "shipped": {"done-elsewhere"}})
	if got := NewStatus("qa", DefaultStatuses(), nil, nil, nil).CarriedBy(renames.Carry); got != "triage" {
		t.Fatalf("carry of unclosed qa = %q, want triage, the not-started status renamed from it", got)
	}
	if got := NewStatus("done-elsewhere", DefaultStatuses(), &closedAt, nil, nil).CarriedBy(renames.Carry); got != "shipped" {
		t.Fatalf("carry of closed done-elsewhere = %q, want shipped, the finished status renamed from it", got)
	}
	if got := NewStatus("gone", DefaultStatuses(), &closedAt, nil, nil).CarriedBy(renames.Carry); got != "closed" {
		t.Fatalf("carry of closed gone = %q, want closed, the first finished status", got)
	}
	if got := NewStatus("gone", DefaultStatuses(), nil, nil, nil).CarriedBy(renames.Carry); got != "open" {
		t.Fatalf("carry of unclosed gone = %q, want open, the first not-started status", got)
	}
}
