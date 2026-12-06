package model_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/model"
)

func apply(id string, at time.Time, content string) model.ConfigApply {
	return model.ConfigApply{ID: model.ID(id), Content: content, CreatedAt: at, CreatedBy: "applier"}
}

func applyOver(id string, at time.Time, content string, over ...model.ConfigApply) model.ConfigApply {
	a := apply(id, at, content)
	for _, o := range over {
		a.Over = append(a.Over, o.ID)
	}
	return a
}

// The config in force is the newest, by lit's recency order, of the applies
// no apply was decided over: an apply decided over another replaces it
// whatever either applier's clock said, and the clock decides only between
// applies made concurrently, ties broken by id. A store holding none runs on
// the defaults.
func TestInForceIsTheNewestApplyNoneWasDecidedOver(t *testing.T) {
	t0 := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	base := apply("cfg-base", t0, "base")
	// Two applies made concurrently over base, one a second after the other.
	older, newer := applyOver("cfg-a", t0.Add(time.Minute), "a", base), applyOver("cfg-b", t0.Add(time.Minute+time.Second), "b", base)
	tiedLow, tiedHigh := applyOver("cfg-c", t0.Add(time.Minute), "c", base), applyOver("cfg-d", t0.Add(time.Minute), "d", base)
	// An apply stamped by a clock running a century ahead, and the apply a
	// later applier decided over it, stamped by a correct one.
	future := applyOver("cfg-future", t0.AddDate(100, 0, 0), "future", base)
	overFuture := applyOver("cfg-over-future", t0.Add(time.Hour), "over future", future)
	// One clone applies three times over base while another applies once,
	// later, over base: the later decision is in force.
	chain1 := applyOver("cfg-chain-1", t0.Add(time.Minute), "chain 1", base)
	chain2 := applyOver("cfg-chain-2", t0.Add(2*time.Minute), "chain 2", chain1)
	chain3 := applyOver("cfg-chain-3", t0.Add(3*time.Minute), "chain 3", chain2)
	later := applyOver("cfg-later", t0.Add(time.Hour), "later", base)
	// An applier who saw two concurrent applies, its clock behind both,
	// decided over both: the one that lost the tie never returns.
	overBoth := applyOver("cfg-over-both", t0, "over both", older, newer)
	for _, tc := range []struct {
		name    string
		applies []model.ConfigApply
		want    model.ConfigInForce
	}{
		{"none", nil, model.ConfigDefaults{}},
		{"one", []model.ConfigApply{base}, model.ConfigApplied{Apply: base}},
		{"concurrent, newest last", []model.ConfigApply{base, older, newer}, model.ConfigApplied{Apply: newer}},
		{"concurrent, newest first", []model.ConfigApply{newer, older, base}, model.ConfigApplied{Apply: newer}},
		{"concurrent, a tie by id", []model.ConfigApply{tiedHigh, base, tiedLow}, model.ConfigApplied{Apply: tiedHigh}},
		{"decided over a future-dated apply", []model.ConfigApply{base, future, overFuture}, model.ConfigApplied{Apply: overFuture}},
		{"concurrent with a longer chain, the later decision", []model.ConfigApply{base, chain1, chain2, chain3, later}, model.ConfigApplied{Apply: later}},
		{"decided over both of two concurrent", []model.ConfigApply{base, older, newer, overBoth}, model.ConfigApplied{Apply: overBoth}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := model.InForce(tc.applies)
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("InForce() = %#v, %v; want %#v", got, err, tc.want)
			}
		})
	}
}

// A store whose every apply was decided over by another holds a loop no
// apply makes: it has no config in force, and says which applies.
func TestInForceRefusesALoopOfApplies(t *testing.T) {
	t0 := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	a, b := apply("cfg-a", t0, "a"), apply("cfg-b", t0, "b")
	a.Over, b.Over = []model.ID{b.ID}, []model.ID{a.ID}
	self := apply("cfg-self", t0, "self")
	self.Over = []model.ID{self.ID}
	for _, applies := range [][]model.ConfigApply{{a, b}, {self}} {
		got, err := model.InForce(applies)
		var loop model.ConfigApplyLoopError
		if !errors.As(err, &loop) || !strings.Contains(err.Error(), applies[0].ID.Raw()) {
			t.Fatalf("InForce(%v) = %#v, %v; want the loop refused, naming its applies", applies, got, err)
		}
	}
}

// One config in force is one arm and, for an apply, one apply: applying
// content an older apply carried is a new config in force, which a write
// decided against the older apply must not mistake for it.
func TestSameInForceIsTheSameApply(t *testing.T) {
	t0 := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	first := model.ConfigApplied{Apply: apply("cfg-a", t0, "same")}
	again := model.ConfigApplied{Apply: apply("cfg-b", t0.Add(time.Minute), "same")}
	for _, tc := range []struct {
		name string
		a, b model.ConfigInForce
		same bool
	}{
		{"defaults", model.ConfigDefaults{}, model.ConfigDefaults{}, true},
		{"one apply", first, first, true},
		{"two applies of one content", first, again, false},
		{"defaults and an apply", model.ConfigDefaults{}, first, false},
		{"defaults and a schema that predates applies", model.ConfigDefaults{}, model.ConfigPredatesApplies{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := model.SameInForce(tc.a, tc.b); got != tc.same {
				t.Fatalf("SameInForce() = %v, want %v", got, tc.same)
			}
		})
	}
	if first.Fact() != again.Fact() || first.Fact() != "applied:"+string(first.Apply.Digest()) {
		t.Fatalf("Fact() = %q and %q, want both to name the one content's digest", first.Fact(), again.Fact())
	}
}
