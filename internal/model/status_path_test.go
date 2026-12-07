package model_test

import (
	"strings"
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

// carries is one ticket carried: its status and category before, and the
// status it must land in.
type carries struct {
	from model.StatusName
	in   model.Category
	to   model.StatusName
}

func checkCarries(t *testing.T, label string, carry model.StatusCarrier, want []carries) {
	t.Helper()
	for _, c := range want {
		if got := carry(c.from, c.in); got != c.to {
			t.Errorf("%s: carry(%q, %s) = %q, want %q", label, c.from, c.in, got, c.to)
		}
	}
}

const (
	notStarted = model.CategoryNotStarted
	active     = model.CategoryActive
	finished   = model.CategoryFinished
)

// A step forward takes the renames of the apply it enters: `qa`, renamed to
// `review`, lands as review; a name both define is kept; and a name the target
// set does not define and renames from nothing enters the target's first
// status of the ticket's category.
func TestCarryBetweenForwardTakesTheRename(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	c0 := apply("c0", at, qaConfig)
	c1 := applyOver("c1", at.Add(time.Hour), reviewConfig, c0)
	applies := []model.ConfigApply{c0, c1}

	checkCarries(t, "c0 -> c1", mustCarry(t, applies, model.ConfigApplied{Apply: c0}, model.ConfigApplied{Apply: c1}), []carries{
		{"qa", active, "review"},
		{"plan", active, "plan"},
		{"closed", finished, "closed"},
	})
	// From the defaults to c0 is a step forward too: the defaults are the root
	// an apply decided over nothing hangs from. `impl` is a default status c0
	// does not define.
	checkCarries(t, "defaults -> c0", mustCarry(t, applies, model.ConfigDefaults{}, model.ConfigApplied{Apply: c0}), []carries{
		{"plan", active, "plan"},
		{"impl", active, "plan"},
	})
	// Two steps forward compose.
	checkCarries(t, "defaults -> c1", mustCarry(t, applies, model.ConfigDefaults{}, model.ConfigApplied{Apply: c1}), []carries{
		{"open", notStarted, "open"},
		{"review", active, "plan"},
		{"impl", active, "plan"},
	})
}

// A step back toward an ancestor undoes the renames of the apply it leaves: a
// ticket written as `review` under the renaming config stands as `qa` under
// the config it renamed from, and a name the older set lacks that the step
// renamed from nothing enters the older set's first status of its category.
func TestCarryBetweenBackwardUndoesTheRename(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	c0 := apply("c0", at, qaConfig)
	c1 := applyOver("c1", at.Add(time.Hour), reviewConfig, c0)
	c2 := applyOver("c2", at.Add(2*time.Hour), blockedConfig, c1)
	applies := []model.ConfigApply{c0, c1, c2}

	checkCarries(t, "c1 -> c0", mustCarry(t, applies, model.ConfigApplied{Apply: c1}, model.ConfigApplied{Apply: c0}), []carries{
		{"review", active, "qa"},
		{"plan", active, "plan"},
		{"open", notStarted, "open"},
	})
	// c2 decided over c1 and defines `qa` again without renaming from it, so
	// stepping back c2 -> c1 puts both `blocked` and c2's new `qa`, which c1
	// lacks, in c1's first active status, plan, which c0 keeps.
	checkCarries(t, "c2 -> c0", mustCarry(t, applies, model.ConfigApplied{Apply: c2}, model.ConfigApplied{Apply: c0}), []carries{
		{"blocked", active, "plan"},
		{"plan", active, "plan"},
		{"qa", active, "plan"},
	})
}

// Two applies decided concurrently over one config are joined through it: a
// ticket left in `qa` under the apply that kept qa lands as review on the side
// that renamed it, and the reverse carries review back to qa. A status only one
// head defines enters the other's first status of its category.
func TestCarryBetweenConcurrentHeadsJoinThroughTheirCommonAncestor(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	c0 := apply("c0", at, qaConfig)
	renamed := applyOver("c1", at.Add(time.Hour), reviewConfig, c0)
	added := applyOver("c2", at.Add(2*time.Hour), blockedConfig, c0)
	applies := []model.ConfigApply{c0, renamed, added}

	checkCarries(t, "added -> renamed", mustCarry(t, applies, model.ConfigApplied{Apply: added}, model.ConfigApplied{Apply: renamed}), []carries{
		{"qa", active, "review"},
		{"blocked", active, "plan"},
		{"plan", active, "plan"},
	})
	checkCarries(t, "renamed -> added", mustCarry(t, applies, model.ConfigApplied{Apply: renamed}, model.ConfigApplied{Apply: added}), []carries{
		{"review", active, "qa"},
		{"plan", active, "plan"},
	})
}

// An apply decided over one the store does not hold leaves a gap no path may
// route around, and the carrier names it.
func TestCarryBetweenRefusesAnApplyOverOneTheStoreLacks(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	c0 := apply("c0", at, qaConfig)
	gone := apply("c8", at, qaConfig)
	c1 := applyOver("c1", at.Add(time.Hour), reviewConfig, c0, gone)
	_, err := model.CarryBetween([]model.ConfigApply{c0, c1}, model.ConfigApplied{Apply: c0}, model.ConfigApplied{Apply: c1})
	if err == nil || !strings.Contains(err.Error(), "decided over apply c8, which the store does not hold") {
		t.Fatalf("CarryBetween over a missing apply error = %v, want the missing apply named", err)
	}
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

// Two configs join through the nearest config both descend from, never through
// one that descends from both: siblings over c0, with a merge apply over both
// that drops `qa` and, its clock behind, orders before c0. A ticket in `qa`
// carried from one sibling to the other keeps qa, which c0 and both siblings
// define, rather than entering the first active status the merge apply's set
// would give it; and a ticket in `blocked`, which c0 lacks, steps back into
// c0's first active status, where the merge apply, which defines blocked,
// would have kept it.
func TestCarryBetweenSiblingsJoinThroughTheirAncestorNotADescendant(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	c0 := apply("c0", at, qaConfig)
	left := applyOver("c1", at.Add(time.Hour), blockedConfig, c0)
	right := applyOver("c2", at.Add(2*time.Hour), blockedConfig, c0)
	dropped := "[statuses]\nnot_started = [\"open\"]\nactive = [\"plan\", \"blocked\"]\nfinished = [\"closed\"]\n"
	merged := applyOver("c3", at.Add(-time.Hour), dropped, left, right)
	applies := []model.ConfigApply{c0, left, right, merged}

	checkCarries(t, "left -> right", mustCarry(t, applies, model.ConfigApplied{Apply: left}, model.ConfigApplied{Apply: right}), []carries{
		{"qa", active, "qa"},
		{"blocked", active, "plan"},
	})
}

// An apply whose rename crosses categories reaches a carry only from outside
// this lit's own apply, which refuses it; the carrier refuses it too, naming
// the apply, rather than send its tickets to the first status of their
// category as though the rename were not there.
func TestCarryBetweenRefusesARenameAcrossCategories(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	c0 := apply("c0", at, qaConfig)
	across := applyOver("c1", at.Add(time.Hour), "[statuses]\nnot_started = [\"open\"]\nactive = [\"plan\"]\nfinished = [\"closed\", \"shipped\"]\n\n[statuses.renamed_from]\nshipped = [\"qa\"]\n", c0)
	_, err := model.CarryBetween([]model.ConfigApply{c0, across}, model.ConfigApplied{Apply: c0}, model.ConfigApplied{Apply: across})
	if err == nil || !strings.Contains(err.Error(), "config apply c1") || !strings.Contains(err.Error(), `"qa" is active and "shipped" is finished`) {
		t.Fatalf("CarryBetween over a rename across categories error = %v, want it refused naming the apply", err)
	}
}
