package conformance

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/config"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// An apply is decided against the config in force: a store with none runs on
// the defaults, each apply names the one it replaced, one decided against a
// config no longer in force writes nothing, and applying content an older
// apply carried is a new apply, in force.
func aConfigApplyIsDecidedAgainstTheConfigInForce(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	inForce := func() model.ConfigInForce {
		t.Helper()
		held, err := st.ConfigInForce(ctx)
		if err != nil {
			t.Fatalf("ConfigInForce() error = %v", err)
		}
		return held
	}
	apply := func(content string, over model.ConfigInForce) (model.ConfigApplied, error) {
		t.Helper()
		checked, faults := config.Check([]byte(content))
		if faults != nil {
			t.Fatalf("Check(%q) faults = %v", content, faults)
		}
		applied, _, err := st.ApplyConfig(ctx, storage.ApplyConfigInput{Content: checked, By: "ada", Against: over})
		return applied, err
	}
	at := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	clk.Pin(at)
	if held := inForce(); !model.SameInForce(held, model.ConfigDefaults{}) {
		t.Fatalf("a new store's config in force = %#v, want the defaults", held)
	}

	first, err := apply("[snapshot]\nretention_budget = 3\n", model.ConfigDefaults{})
	if err != nil {
		t.Fatalf("ApplyConfig(first) error = %v", err)
	}
	if len(first.Apply.Over) != 0 || first.Apply.Content != "[snapshot]\nretention_budget = 3\n" || first.Apply.CreatedBy != "ada" || first.Apply.ID == "" {
		t.Fatalf("first apply = %+v, want ada's content over the defaults, with an id", first.Apply)
	}
	if held := inForce(); !model.SameInForce(held, first) {
		t.Fatalf("config in force = %#v, want the first apply", held)
	}

	_, err = apply("[snapshot]\nretention_budget = 4\n", model.ConfigDefaults{})
	var changed storage.ConfigChangedError
	if !errors.As(err, &changed) {
		t.Fatalf("ApplyConfig(over the defaults, with an apply in force) error = %v, want ConfigChangedError", err)
	}
	if held := inForce(); !model.SameInForce(held, first) {
		t.Fatalf("a refused apply left %#v in force, want the first apply", held)
	}

	clk.Pin(at.Add(time.Minute))
	second, err := apply("[snapshot]\nretention_budget = 5\n", first)
	if err != nil {
		t.Fatalf("ApplyConfig(second) error = %v", err)
	}
	if !slices.Equal(second.Apply.Over, []model.ID{first.Apply.ID}) {
		t.Fatalf("second apply is over %q, want the first, %q", second.Apply.Over, first.Apply.ID)
	}

	clk.Pin(at.Add(2 * time.Minute))
	again, err := apply(first.Apply.Content, second)
	if err != nil {
		t.Fatalf("ApplyConfig(the first content again) error = %v", err)
	}
	if again.Apply.ID == first.Apply.ID || again.Fact() != first.Fact() {
		t.Fatalf("re-applied content = %+v, want a new apply of the first's content", again.Apply)
	}
	if held := inForce(); !model.SameInForce(held, again) {
		t.Fatalf("config in force = %#v, want the re-apply", held)
	}
	export, err := st.Export(ctx)
	if err != nil {
		t.Fatalf("Export() error = %v", err)
	}
	if len(export.ConfigApplies) != 3 {
		t.Fatalf("the store holds %d applies, want all 3", len(export.ConfigApplies))
	}
}
