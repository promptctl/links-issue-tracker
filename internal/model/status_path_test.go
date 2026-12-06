package model_test

import (
	"testing"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/model"
)

const (
	// qaConfig defines an active `qa`.
	qaConfig = "[statuses]\nnot_started = [\"open\"]\nactive = [\"plan\", \"qa\"]\nfinished = [\"closed\"]\n"
	// reviewConfig renames qaConfig's `qa` to `review`.
	reviewConfig = "[statuses]\nnot_started = [\"open\"]\nactive = [\"plan\", \"review\"]\nfinished = [\"closed\"]\n\n[statuses.renamed_from]\nreview = [\"qa\"]\n"
	// blockedConfig keeps qaConfig's `qa` and adds `blocked`.
	blockedConfig = "[statuses]\nnot_started = [\"open\"]\nactive = [\"plan\", \"qa\", \"blocked\"]\nfinished = [\"closed\"]\n"
)

func mustCarry(t *testing.T, applies []model.ConfigApply, from, to model.ConfigInForce) model.StatusCarrier {
	t.Helper()
	carry, err := model.CarryBetween(applies, from, to)
	if err != nil {
		t.Fatalf("CarryBetween(%s -> %s) error = %v", from.Fact(), to.Fact(), err)
	}
	return carry
}

func checkCarries(t *testing.T, label string, carry model.StatusCarrier, want map[model.StatusName]model.StatusName) {
	t.Helper()
	for from, to := range want {
		if got := carry(from); got != to {
			t.Errorf("%s: carry(%q) = %q, want %q", label, from, got, to)
		}
	}
}

// A step forward takes the renames of the apply it enters: `qa`, renamed to
// `review`, lands as review; a name both define is kept; and a name the target
// set does not define and renames from nothing leaves the ticket with no
// status.
func TestCarryBetweenForwardTakesTheRename(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	c0 := apply("c0", at, qaConfig)
	c1 := applyOver("c1", at.Add(time.Hour), reviewConfig, c0)
	applies := []model.ConfigApply{c0, c1}

	checkCarries(t, "c0 -> c1", mustCarry(t, applies, model.ConfigApplied{Apply: c0}, model.ConfigApplied{Apply: c1}), map[model.StatusName]model.StatusName{
		"qa":     "review",
		"plan":   "plan",
		"closed": "closed",
		"":       "",
	})
	// From the defaults to c0 is a step forward too: the defaults are the root
	// an apply decided over nothing hangs from. `impl` is a default status c0
	// does not define.
	checkCarries(t, "defaults -> c0", mustCarry(t, applies, model.ConfigDefaults{}, model.ConfigApplied{Apply: c0}), map[model.StatusName]model.StatusName{
		"plan": "plan",
		"impl": "",
	})
	// Two steps forward compose.
	checkCarries(t, "defaults -> c1", mustCarry(t, applies, model.ConfigDefaults{}, model.ConfigApplied{Apply: c1}), map[model.StatusName]model.StatusName{
		"open":   "open",
		"review": "",
		"impl":   "",
	})
}

// A step back toward an ancestor undoes the renames of the apply it leaves: a
// ticket written as `review` under the renaming config stands as `qa` under
// the config it renamed from, and a name the older set lacks that the step
// renamed from nothing has no status there.
func TestCarryBetweenBackwardUndoesTheRename(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	c0 := apply("c0", at, qaConfig)
	c1 := applyOver("c1", at.Add(time.Hour), reviewConfig, c0)
	c2 := applyOver("c2", at.Add(2*time.Hour), blockedConfig, c1)
	applies := []model.ConfigApply{c0, c1, c2}

	checkCarries(t, "c1 -> c0", mustCarry(t, applies, model.ConfigApplied{Apply: c1}, model.ConfigApplied{Apply: c0}), map[model.StatusName]model.StatusName{
		"review": "qa",
		"plan":   "plan",
		"open":   "open",
	})
	// c2 decided over c1 and defines `qa` again without renaming from it, so
	// stepping back c2 -> c1 leaves `blocked` with no status and keeps nothing
	// c1 lacks; c1 -> c0 then undoes c1's rename.
	checkCarries(t, "c2 -> c0", mustCarry(t, applies, model.ConfigApplied{Apply: c2}, model.ConfigApplied{Apply: c0}), map[model.StatusName]model.StatusName{
		"blocked": "",
		"plan":    "plan",
		"qa":      "",
	})
}

// Two applies decided concurrently over one config are joined through it: a
// ticket left in `qa` under the apply that kept qa lands as review on the side
// that renamed it, and the reverse carries review back to qa. A status only one
// head defines has no status on the other.
func TestCarryBetweenConcurrentHeadsJoinThroughTheirCommonAncestor(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	c0 := apply("c0", at, qaConfig)
	renamed := applyOver("c1", at.Add(time.Hour), reviewConfig, c0)
	added := applyOver("c2", at.Add(2*time.Hour), blockedConfig, c0)
	applies := []model.ConfigApply{c0, renamed, added}

	checkCarries(t, "added -> renamed", mustCarry(t, applies, model.ConfigApplied{Apply: added}, model.ConfigApplied{Apply: renamed}), map[model.StatusName]model.StatusName{
		"qa":      "review",
		"blocked": "",
		"plan":    "plan",
	})
	checkCarries(t, "renamed -> added", mustCarry(t, applies, model.ConfigApplied{Apply: renamed}, model.ConfigApplied{Apply: added}), map[model.StatusName]model.StatusName{
		"review": "qa",
		"plan":   "plan",
	})
}

// A config the store's applies do not hold has no path, and the carrier says
// so rather than guessing.
func TestCarryBetweenRefusesAConfigTheStoreDoesNotHold(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	c0 := apply("c0", at, qaConfig)
	stranger := apply("c9", at, reviewConfig)
	if _, err := model.CarryBetween([]model.ConfigApply{c0}, model.ConfigApplied{Apply: stranger}, model.ConfigApplied{Apply: c0}); err == nil {
		t.Fatal("CarryBetween from an apply the store does not hold succeeded, want an error")
	}
}
