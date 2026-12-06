package model_test

import (
	"testing"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/model"
)

func apply(id string, at time.Time, content string) model.ConfigApply {
	return model.ConfigApply{ID: model.ID(id), Content: content, CreatedAt: at, CreatedBy: "applier"}
}

// The config in force is the newest apply by lit's recency order, whatever
// order the store holds them in, ties broken by id; a store holding none runs
// on the defaults.
func TestInForceIsTheNewestApply(t *testing.T) {
	t0 := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	older, newer := apply("cfg-a", t0, "a"), apply("cfg-b", t0.Add(time.Second), "b")
	tiedLow, tiedHigh := apply("cfg-c", t0, "c"), apply("cfg-d", t0, "d")
	for _, tc := range []struct {
		name    string
		applies []model.ConfigApply
		want    model.ConfigInForce
	}{
		{"none", nil, model.ConfigDefaults{}},
		{"newest last", []model.ConfigApply{older, newer}, model.ConfigApplied{Apply: newer}},
		{"newest first", []model.ConfigApply{newer, older}, model.ConfigApplied{Apply: newer}},
		{"a tie by id", []model.ConfigApply{tiedHigh, tiedLow}, model.ConfigApplied{Apply: tiedHigh}},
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
