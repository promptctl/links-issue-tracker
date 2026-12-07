package claims

import (
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/model"
)

// TestRolesCoverEveryAction is the reason roles is a map and not a switch. A
// new lifecycle verb is a claims decision — does performing it take the lane,
// or keep a claim on it alive? — and a default arm would answer "neither" on
// the author's behalf, silently, in a package they were not editing. Here it
// fails instead, naming the verb nobody classified.
func TestRolesCoverEveryAction(t *testing.T) {
	for _, action := range model.Actions() {
		if _, classified := roles[action]; !classified {
			t.Errorf("lifecycle action %q is not classified in roles: decide what performing it does to a claim", action)
		}
	}
	if len(roles) != len(model.Actions()) {
		t.Errorf("roles classifies %d actions, but the sealed set has %d: it names a verb that no longer exists", len(roles), len(model.Actions()))
	}
}

// TestTheRoleOfEachVerb pins the classification itself, so widening it is a
// deliberate edit to a test that says why the set is narrow rather than an
// unremarked change of one map entry.
func TestTheRoleOfEachVerb(t *testing.T) {
	want := map[model.ActionName]role{
		model.ActionStart: establishes,
		model.ActionDone:  establishes,
		model.ActionMove:  refreshes,
	}
	for _, action := range model.Actions() {
		if got := roles[action]; got != want[action] {
			t.Errorf("roles[%q] = %v, want %v", action, got, want[action])
		}
	}
}

// TestAVerbOutsideTheSetIsNoPartOfAClaim: a plain field edit records no verb,
// a creation and a settle record verbs outside the lifecycle set, and a newer
// lit may write one this lit has never heard of. None of them takes a lane or
// keeps a claim on one alive.
func TestAVerbOutsideTheSetIsNoPartOfAClaim(t *testing.T) {
	for _, action := range []string{"", model.ActionCreated, model.ActionSettle, "nonsense"} {
		if got := roleOf(model.IssueEvent{Action: action}); got != none {
			t.Errorf("roleOf(%q) = %v, want none", action, got)
		}
	}
}
