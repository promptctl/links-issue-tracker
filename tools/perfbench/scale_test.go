package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The ten-times store is ten times the largest store counted.
func TestTheTenfoldStoreIsTenTimesTheLargestCensusStore(t *testing.T) {
	if want := 10 * slices.Max(fleetCensus); tenfoldStore.rows != want {
		t.Errorf("10x-store = %d rows, want %d", tenfoldStore.rows, want)
	}
}

func TestParseSizesTakesEveryNamedScalePoint(t *testing.T) {
	for _, named := range namedSizes {
		got, err := parseSizes(named.name)
		if err != nil || len(got) != 1 || got[0] != named {
			t.Errorf("parseSizes(%q) = (%v, %v), want the named scale point", named.name, got, err)
		}
	}
	_, err := parseSizes("11x-store")
	for _, named := range namedSizes {
		if err == nil || !strings.Contains(err.Error(), `"`+named.name+`"`) {
			t.Errorf("parseSizes of an unknown name = %v, want an error listing %q among the names it takes", err, named.name)
		}
	}
}

// The nightly verdict groups breaches by limit key, so two limits must never
// share one: their measurements would merge under one limit.
func TestEveryLimitKeyIsDistinct(t *testing.T) {
	seen := map[string]string{}
	for _, sz := range namedSizes {
		var whats []string
		for _, p := range probes {
			whats = append(whats, p.name)
		}
		for _, in := range ceilingInputs {
			whats = append(whats, in.name)
		}
		whats = append(whats, "storm")
		for _, what := range whats {
			key := limitKey(sz, what)
			if other, dup := seen[key]; dup {
				t.Errorf("limit key %q names both %s and %s/%s", key, other, sz.name, what)
			}
			seen[key] = sz.name + "/" + what
		}
	}
}

// A failed writer names the store it wrote to and files under the scale
// point's one storm limit.
func TestAFailedWriterNamesTheStoreItWroteTo(t *testing.T) {
	point := size{name: "f", rows: 3}
	store := generatedStore{root: "/f/store-000", fleetRoot: "/f", ids: []string{"a", "b", "c"}}
	run := func(dir string, env []string, st step) ([]byte, error) {
		if slices.Contains(st.argv, "perfbench storm writer 2") {
			return nil, errors.New("workspace_busy")
		}
		return nil, nil
	}
	failed := storm(litBinary{path: "lit"}, point, store, latencyBudget, run)
	if len(failed) != 1 {
		t.Fatalf("failed writers = %v, want writer 2 alone", failed)
	}
	if got, want := failed[0].String(), "store f/store-000 (3 rows): writer 2 of 100 did not complete: workspace_busy"; got != want {
		t.Errorf("verdict = %q, want %q", got, want)
	}
	if got, want := failed[0].limit().Limit, limitKey(point, "storm"); got != want {
		t.Errorf("limit key = %q, want the scale point's %q", got, want)
	}
}

// The stores probes name the fleet root; every other probe names nothing
// outside its store.
func TestTheStoresProbesNameTheFleetRoot(t *testing.T) {
	store := generatedStore{root: "/f/store-000", fleetRoot: "/f", ids: []string{"bench-a"}}
	for _, inv := range invocationsFor(probes, store) {
		over := strings.HasPrefix(inv.probe.name, "stores")
		if names := slices.Contains(inv.args, store.fleetRoot); names != over {
			t.Errorf("probe %q runs %v; naming the fleet root is %v, want %v", inv.probe.name, inv.args, names, over)
		}
	}
}

// --limits holds this run's verdicts alone: a file left by an earlier run is
// emptied, or the lane would file its limits again as tonight's.
func TestTheLimitsFileStartsEmpty(t *testing.T) {
	path := filepath.Join(t.TempDir(), "limits.jsonl")
	if err := os.WriteFile(path, []byte(`{"limit":"stale"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, done, err := limitsSink(path)
	if err != nil {
		t.Fatal(err)
	}
	done()
	if got, _ := os.ReadFile(path); len(got) != 0 {
		t.Errorf("--limits kept an earlier run's records: %q", got)
	}
}
