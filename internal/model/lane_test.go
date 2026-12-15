package model_test

import (
	"strings"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/model"
)

func epic(id model.ID) *model.Issue {
	return &model.Issue{ID: id, IssueType: model.TypeEpic, Topic: "core"}
}

func unfiledEpic(id model.ID) *model.Issue {
	return &model.Issue{ID: id, IssueType: model.TypeEpic, Topic: model.UnfiledTopic}
}

func task(id model.ID, lane string) model.Issue {
	return model.Issue{ID: id, Lane: model.Text(lane), IssueType: model.TypeTask}
}

// TestLaneOfGroupsSiblingsBySpelling: same epic, same lane string — including
// the empty spelling, which is why an epic that declares no lanes is one lane
// rather than a case anyone has to special-case.
func TestLaneOfGroupsSiblingsBySpelling(t *testing.T) {
	parent := epic("E")
	cases := []struct {
		name  string
		left  model.Issue
		right model.Issue
		same  bool
	}{
		{name: "same declared lane", left: task("A", "bugs"), right: task("B", "bugs"), same: true},
		{name: "the unnamed default lane", left: task("A", ""), right: task("B", ""), same: true},
		{name: "different lanes", left: task("A", "bugs"), right: task("B", "docs"), same: false},
		{name: "named vs unnamed", left: task("A", "bugs"), right: task("B", ""), same: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if same := model.LaneOf(tc.left, parent) == model.LaneOf(tc.right, parent); same != tc.same {
				t.Fatalf("same lane = %v, want %v", same, tc.same)
			}
		})
	}
}

// TestLaneOfScopesToTheEpic: Issue.Lane is a bare string, so two unrelated epics
// may spell a lane identically without sharing it. Half of a lane's name is the
// epic, and that is what stops one epic's "bugs" from being held by a checkout
// working another's.
func TestLaneOfScopesToTheEpic(t *testing.T) {
	if model.LaneOf(task("A", "bugs"), epic("E1")) == model.LaneOf(task("B", "bugs"), epic("E2")) {
		t.Fatal("lanes spelled alike under different epics collided")
	}
}

func TestLaneOfGivesUnfiledChildrenIndependentDefaultLanes(t *testing.T) {
	parent := unfiledEpic("E")
	first := task("A", "")
	second := task("B", "")
	firstLane := model.LaneOf(first, parent)
	secondLane := model.LaneOf(second, parent)
	if firstLane == secondLane {
		t.Fatal("two laneless children of an Unfiled-style epic shared a lane")
	}
	if model.LaneOf(task("A", "same"), parent) != model.LaneOf(task("B", "same"), parent) {
		t.Fatal("children with the same explicit lane name did not share a lane")
	}
	namedLane := model.LaneOf(task("B", "A"), parent)
	if firstLane == namedLane {
		t.Fatal("a ticket-specific lane collided with a named lane matching its ticket id")
	}
	if firstLane.String() == namedLane.String() {
		t.Fatalf("ticket-specific and named lanes rendered alike: %q", firstLane.String())
	}
	if firstLane.Epic() != parent.ID {
		t.Fatalf("ticket-specific lane epic = %q, want %q", firstLane.Epic(), parent.ID)
	}
}

// TestLaneOfWithoutAnEpicIsALaneOfOne covers the two shapes that scope nothing:
// no parent at all, and a parent that is not a container. Lanes partition an
// epic's children, so an issue parented to a leaf is in its own lane exactly as
// a parentless one is.
func TestLaneOfWithoutAnEpicIsALaneOfOne(t *testing.T) {
	solo := task("A", "ignored")
	leafParent := task("P", "")

	if model.LaneOf(solo, nil) != model.LaneOf(solo, &leafParent) {
		t.Fatal("a non-container parent scoped a lane")
	}
	if model.LaneOf(solo, nil) == model.LaneOf(task("B", "ignored"), nil) {
		t.Fatal("two parentless tickets shared a lane")
	}
}

// TestSoloLaneCannotCollideWithAnEpicLane: a lane of one is keyed by an issue id
// under no epic, and an epic-scoped lane always names a real epic, so the two
// namespaces cannot meet however a lane happens to be spelled.
func TestSoloLaneCannotCollideWithAnEpicLane(t *testing.T) {
	if model.LaneOf(task("E", ""), nil) == model.LaneOf(task("A", ""), epic("E")) {
		t.Fatal("a parentless ticket named E collided with epic E's default lane")
	}
	if model.LaneOf(task("A", ""), nil) == model.LaneOf(task("B", "A"), epic("")) {
		t.Fatal("a parentless ticket collided with a lane spelled after it")
	}
}

// TestLaneStringDistinguishesTheEpicFromItsDefaultLane: an epic's unnamed lane
// must not render as the bare epic id, or a log line about a lane would read as
// one about the epic that contains it.
func TestLaneStringDistinguishesTheEpicFromItsDefaultLane(t *testing.T) {
	if got, want := model.LaneOf(task("A", ""), epic("E")).String(), `lane "" of epic "E"`; got != want {
		t.Fatalf("default lane string = %q, want %q", got, want)
	}
	if got, want := model.LaneOf(task("A", "bugs"), epic("E")).String(), `lane "bugs" of epic "E"`; got != want {
		t.Fatalf("lane string = %q, want %q", got, want)
	}
	if got, want := model.LaneOf(task("A", "ignored"), nil).String(), `ticket "A"`; got != want {
		t.Fatalf("solo lane string = %q, want %q", got, want)
	}
	if got, want := model.LaneOf(task("A", ""), unfiledEpic("E")).String(), `ticket "A" of epic "E"`; got != want {
		t.Fatalf("ticket-specific lane string = %q, want %q", got, want)
	}
}

// TestLaneDescribeUsesProseWhereStringLabelsKind: String names lane identity
// for logs and test failures; Describe names an epic lane in words for a reader.
//
// A ticket-specific lane holds exactly the ticket that names it, so describing
// it would only repeat the id the sentence has already said.
func TestLaneDescribeUsesProseWhereStringLabelsKind(t *testing.T) {
	for _, tc := range []struct {
		name string
		lane model.LaneID
		want string
		ok   bool
	}{
		{"a named lane", model.LaneOf(task("A", "bugs"), epic("E")), "lane bugs of epic E", true},
		{"an epic's default lane", model.LaneOf(task("A", ""), epic("E")), "the default lane of epic E", true},
		{"a lane of one", model.LaneOf(task("A", "ignored"), nil), "", false},
		{"an Unfiled ticket's lane of one", model.LaneOf(task("A", ""), unfiledEpic("E")), "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := tc.lane.Describe()
			if got != tc.want || ok != tc.ok {
				t.Fatalf("Describe() = (%q, %v), want (%q, %v)", got, ok, tc.want, tc.ok)
			}
			if strings.Contains(got, `"`) {
				t.Fatalf("Describe() = %q, want prose rather than String()'s quoted fields", got)
			}
		})
	}
}

// TestLaneAccessorsReportBothHalves keeps Epic/Key honest for the renderers that
// will read them.
func TestLaneAccessorsReportBothHalves(t *testing.T) {
	lane := model.LaneOf(task("A", "bugs"), epic("E"))
	if lane.Epic() != "E" || lane.Key() != "bugs" {
		t.Fatalf("lane halves = (%q, %q), want (E, bugs)", lane.Epic(), lane.Key())
	}
	solo := model.LaneOf(task("A", "bugs"), nil)
	if solo.Epic() != "" || solo.Key() != "A" {
		t.Fatalf("solo lane halves = (%q, %q), want (\"\", A)", solo.Epic(), solo.Key())
	}
}

// TestInPlayIsTheOneUnfinishedRule: a finished leaf leaves the flow, and so
// does freezing an unfinished issue by archiving or deleting it. The custom set
// proves the rule reads the category, not the default names.
func TestInPlayIsTheOneUnfinishedRule(t *testing.T) {
	custom, err := model.NewStatusSet([]string{"todo", "icebox"}, []string{"doing", "qa"}, []string{"shipped", "dropped"}, nil)
	if err != nil {
		t.Fatalf("NewStatusSet() error = %v", err)
	}
	hydrate := func(t *testing.T, status model.StatusName, set model.StatusSet) model.Issue {
		t.Helper()
		issue, err := model.HydrateStatus(task("A", ""), model.StatusView{Value: status}, set)
		if err != nil {
			t.Fatalf("hydrate: %v", err)
		}
		return issue
	}

	for _, tc := range []struct {
		status model.StatusName
		set    model.StatusSet
		want   bool
	}{
		{"open", model.DefaultStatuses(), true},
		{"", model.DefaultStatuses(), true},
		{"review", model.DefaultStatuses(), true},
		{"closed", model.DefaultStatuses(), false},
		{"icebox", custom, true},
		{"qa", custom, true},
		{"dropped", custom, false},
	} {
		if got := hydrate(t, tc.status, tc.set).InPlay(); got != tc.want {
			t.Errorf("InPlay() of a %q issue = %v, want %v", tc.status, got, tc.want)
		}
	}
	for name, frozen := range map[string]model.Retention{"archived": model.Archived{}, "deleted": model.Deleted{}} {
		issue := hydrate(t, "open", model.DefaultStatuses())
		issue.SetRetention(frozen)
		if issue.InPlay() {
			t.Errorf("an open but %s issue is still in play", name)
		}
	}
}
