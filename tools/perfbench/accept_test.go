package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/cli"
	"github.com/promptctl/links-issue-tracker/internal/deadline"
	"github.com/promptctl/links-issue-tracker/internal/environ"
	"github.com/promptctl/links-issue-tracker/internal/runfacts"
	"github.com/promptctl/links-issue-tracker/internal/version"
)

// The plan is only a plan if lit carries it out: every generation step must
// succeed and every probe must exit with a code that proves it did its work.
// Nothing else here runs lit, so a rule lit gains (a ticket must live inside an
// epic, say) breaks `just perf` with every other test green. This runs the
// plan through lit's own entry point at the empty control, at a size with more
// than one epic and a dependency between them, and at one whose mid-store
// epic's head the generator blocks, which `lit start` refuses.
// [LAW:behavior-not-structure]
//
// The fleet case is a scale point of three stores, one of them a copy: lit
// must read every store, the copy included, as a store of its own, which is
// what `stores --counts` over the fleet root reports.
func TestLitCarriesOutThePlan(t *testing.T) {
	for _, sz := range []size{{name: "empty", rows: 0}, {name: "small", rows: 25}, {name: "blocked head", rows: 60}, {name: "fleet", rows: 25, beside: []int{0, 25}}} {
		t.Run(sz.name, func(t *testing.T) {
			state := t.TempDir()
			env := hermeticEnv(os.Environ(), filepath.Join(state, "config"), filepath.Join(state, "state"))
			bin := litBinary{path: "lit"}
			members, err := generate(bin, t.TempDir(), sz, env, inProcess(t, bin))
			if err != nil {
				t.Fatalf("generating %d rows: %v", sz.rows, err)
			}
			if len(members) != len(sz.members()) {
				t.Fatalf("generated %d stores, want %d", len(members), len(sz.members()))
			}
			// Every workspace, copies included, carries a working tree's
			// worth of directories for `lit stores` to not walk into.
			for _, m := range members {
				last := filepath.Join(m.root, "node_modules", fmt.Sprintf("pkg-%03d", dependencyPackages-1), "src")
				if info, err := os.Stat(last); err != nil || !info.IsDir() {
					t.Fatalf("%s lacks its dependency tree: %v", m, err)
				}
			}
			store := members[0]
			if len(store.ids) != sz.rows {
				t.Fatalf("generation read %d ids back from the import, want one per row (%d)", len(store.ids), sz.rows)
			}
			// The fleet root holds the workspaces and nothing else, so the
			// fleet probes time lit's walk over workspaces alone.
			entries, err := os.ReadDir(store.fleetRoot)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != len(members) {
				t.Errorf("the fleet root holds %d entries for %d stores: %v", len(entries), len(members), entries)
			}
			code, stdout, stderr := runLitIn(t, store.root, env, gateLimits.kill(), []string{"stores", "--counts", store.fleetRoot})
			if code != 0 {
				t.Fatalf("stores --counts over the fleet root exited %d:\n%s%s", code, stdout, stderr)
			}
			// A header, one row per store, and the TOTAL row.
			if rows := len(strings.Split(strings.TrimSpace(stdout), "\n")) - 2; rows != len(members) {
				t.Errorf("stores --counts over the fleet root lists %d stores, want %d:\n%s", rows, len(members), stdout)
			}
			for _, phase := range phasesOf(invocationsFor(probes, store), invocation.probeOf) {
				for _, inv := range phase {
					code, stdout, stderr := runLitIn(t, store.root, env, gateLimits.kill(), inv.args)
					if !slices.Contains(inv.okCodes, code) {
						t.Errorf("probe %q exited %d at %d rows, want one of %v:\n%s%s",
							inv.probe.name, code, sz.rows, inv.okCodes, stdout, stderr)
					}
				}
			}
		})
	}
}

// inProcess runs a generation step through runQuiet, except that a lit step
// calls lit's entry point in this process rather than a built binary. Like
// runQuiet it answers stdout alone, which is where the import's id mapping is.
func inProcess(t *testing.T, bin litBinary) stepRunner {
	return func(dir string, env []string, st step) ([]byte, error) {
		if st.argv[0] != bin.path {
			return runQuiet(dir, env, st)
		}
		code, stdout, stderr := runLitIn(t, dir, env, st.budget, st.argv[1:])
		if code != 0 {
			return nil, fmt.Errorf("%s exited %d:\n%s%s", strings.Join(st.argv, " "), code, stdout, stderr)
		}
		return []byte(stdout), nil
	}
}

// runLitIn is one lit invocation with dir as its working directory and env
// as its environment, what a probe's subprocess would run under, answering
// the exit code cmd/lit would have exited with and the two streams apart. The
// budget is the context's
// deadline, as runQuiet's is the subprocess's, so a write wedged on the store
// lock fails this test instead of hanging it.
func runLitIn(t *testing.T, dir string, env []string, budget time.Duration, args []string) (int, string, string) {
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	var stdout, stderr bytes.Buffer
	// hermeticEnv disables automatic sync, so no step spawns a worker, and one
	// that did fails the test rather than start a lit nobody measured.
	// [LAW:no-silent-failure]
	noWorkers := cli.RefuseWorkers("the plan's lit runs with automatic sync disabled, so it starts no worker", func(err error) { t.Error(err) })
	// The run facts a lit built from this tree runs with, composed as cmd/lit
	// composes them: the build stamp's ceiling and policy, the shipped
	// deadlines.
	released, err := version.ReadReleasedSchemaCeiling()
	if err != nil {
		t.Fatalf("read the released-schema stamp: %v", err)
	}
	facts, err := runfacts.Of(deadline.Shipped(), released, version.RaisePolicyOf(version.Origin), "perfbench", version.History{})
	if err != nil {
		t.Fatalf("compose the run's facts: %v", err)
	}
	inv := cli.Invocation{
		Dir: cli.WorkingDirOf(dir, nil), Args: args, Env: environ.Of(env).WithFacts(facts),
		Stdin: strings.NewReader(""), Stdout: &stdout, Stderr: &stderr,
		Workers: noWorkers,
	}
	if err := cli.Run(ctx, inv); err != nil {
		return cli.WriteCommandError(&stderr, err), stdout.String(), stderr.String()
	}
	return 0, stdout.String(), stderr.String()
}
