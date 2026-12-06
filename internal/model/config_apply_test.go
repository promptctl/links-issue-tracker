package model_test

import (
	"testing"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/model"
)

func apply(id string, at time.Time, content string) model.ConfigApply {
	return model.ConfigApply{ID: model.ID(id), Content: content, CreatedAt: at, CreatedBy: "applier"}
}

func applyOver(over model.ConfigApply, id string, at time.Time, content string) model.ConfigApply {
	a := apply(id, at, content)
	a.Over = over.ID
	return a
}

// The config in force is the apply an applier decided over every other: the
// highest generation on the Over chains, whatever its clock said, and among
// applies of one generation, made concurrently, the newest by lit's recency
// order, ties broken by id. A store holding none runs on the defaults.
func TestInForceIsTheApplyDecidedOverTheOthers(t *testing.T) {
	t0 := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	base := apply("cfg-base", t0, "base")
	// Two applies decided concurrently over base, one a second after the other.
	older, newer := applyOver(base, "cfg-a", t0.Add(time.Minute), "a"), applyOver(base, "cfg-b", t0.Add(time.Minute+time.Second), "b")
	tiedLow, tiedHigh := applyOver(base, "cfg-c", t0.Add(time.Minute), "c"), applyOver(base, "cfg-d", t0.Add(time.Minute), "d")
	// An apply stamped by a clock running a century ahead, and the apply a
	// later applier decided over it, stamped by a correct one.
	future := applyOver(base, "cfg-future", t0.AddDate(100, 0, 0), "future")
	overFuture := applyOver(future, "cfg-over-future", t0.Add(time.Hour), "over future")
	// An applier who saw older and decided over it, behind newer's clock.
	overOlder := applyOver(older, "cfg-over-older", t0.Add(time.Minute), "over older")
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
		{"decided over the older of two concurrent", []model.ConfigApply{base, older, newer, overOlder}, model.ConfigApplied{Apply: overOlder}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := model.InForce(tc.applies); got != tc.want {
				t.Fatalf("InForce() = %#v, want %#v", got, tc.want)
			}
		})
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
