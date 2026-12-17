package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/promptctl/links-issue-tracker/tools/internal/gotestjson"
)

// recorded opens a stream that testdata/src/record.sh recorded from a real
// go test -json run of the package of the same name under testdata/src. Each
// test's name states its designed timing, so the expectations below come from
// the package's design, not from this tool's output.
func recorded(t *testing.T, name string) *os.File {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

// report consumes streams and renders every package's violation against a
// budget every package blows, as main writes them to stderr.
func report(t *testing.T, streams ...io.Reader) string {
	t.Helper()
	run, err := gotestjson.Read(io.MultiReader(streams...), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	for _, v := range enforce(run.Packages, nil, time.Second) {
		writeViolation(&out, "", v)
	}
	return out.String()
}

func TestOverBudgetPackageListsItsTenSlowestTopLevelTests(t *testing.T) {
	// slow: thirteen top-level tests, so the three fastest are left off, and
	// subtests that would outrank most of the list if subtests were listed.
	// The parent of two parallel 320ms subtests is listed at its subtests'
	// end, not go test's 0.00s for it: subtest b ends at cont 36.078667 +
	// 0.32s less its 0.000012s before the pause = 36.398655, 0.320067s after
	// the parent's run at 36.078588. TestParallel150msBeforePauseThen100ms
	// counts its 0.15s before the pause once: 0.25s, not 0.40s.
	got := report(t, recorded(t, "slow.jsonl"))
	want := "test runtime budget exceeded: example.com/slowpkg took 2.7s, budget is 1s (over by 1.7s, +170%) — see tools/testbudget/budgets.go before raising the number\n" +
		"  slowest top-level tests, 10 of 13:\n" +
		"      0.60s  parallel  TestParallel600ms\n" +
		"      0.52s  serial    TestSerial520ms\n" +
		"      0.44s  parallel  TestParallel440ms\n" +
		"      0.40s  serial    TestSerialParentOfA400msSubtest\n" +
		"      0.36s  serial    TestSerial360ms\n" +
		"      0.32s  serial    TestSerialParentOfTwoParallel320msSubtests\n" +
		"      0.28s  parallel  TestParallel280ms\n" +
		"      0.25s  parallel  TestParallel150msBeforePauseThen100ms\n" +
		"      0.20s  serial    TestSerial200ms\n" +
		"      0.12s  parallel  TestParallel120ms\n"
	if got != want {
		t.Errorf("violation report:\n%s\nwant:\n%s", got, want)
	}
}

func TestTimedOutPackageListsItsHungTestsAsUnfinished(t *testing.T) {
	// timeout-serial, under -timeout 2s: TestSerialHangs hangs in a subtest
	// and never gets a verdict — go test emits only the package fail. The
	// parallel test is still paused when the timeout fires, so its whole
	// duration is the 300ms before t.Parallel. Hung elapsed = package fail
	// Time 22:46:39.174922 - run Time 22:46:37.572652 = 1.60s.
	got := report(t, recorded(t, "timeout-serial.jsonl"))
	want := "  slowest top-level tests, 3 of 3:\n" +
		"      1.60s  serial    TestSerialHangs  [unfinished]\n" +
		"      0.30s  parallel  TestParallel300msBeforePauseNeverResumed  [unfinished]\n" +
		"      0.10s  serial    TestSerial100ms\n"
	if !strings.HasSuffix(got, want) {
		t.Errorf("violation report:\n%s\nwant it to end:\n%s", got, want)
	}
}

func TestUnfinishedParallelTestCountsTimeBeforeItsPauseAndSinceItsResume(t *testing.T) {
	// timeout-parallel: run 39.332454 → pause 39.533620 (0.20s), then
	// cont 39.634784 → package fail 41.337032 (1.70s): 1.90s, not the
	// 0.20s or 1.70s of either half, nor the 2.00s from run to fail.
	got := report(t, recorded(t, "timeout-parallel.jsonl"))
	want := "  slowest top-level tests, 2 of 2:\n" +
		"      1.90s  parallel  TestParallel200msBeforePauseThenHangs  [unfinished]\n" +
		"      0.10s  serial    TestSerial100ms\n"
	if !strings.HasSuffix(got, want) {
		t.Errorf("violation report:\n%s\nwant it to end:\n%s", got, want)
	}
}

func TestHungTestOutputPrintsWhenItsPackageEnds(t *testing.T) {
	// The -timeout panic is output of the hung test, which never gets a
	// verdict. It must print as its package ends, not after every package
	// that finishes later in a concurrent go test ./... stream.
	var out strings.Builder
	if _, err := gotestjson.Read(io.MultiReader(recorded(t, "timeout-serial.jsonl"), recorded(t, "slow.jsonl")), &out); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	panicAt := strings.Index(got, "panic: test timed out after 2s")
	header := "--- unfinished: example.com/hungpkg TestSerialHangs/blocks (no verdict before its package ended)"
	headerAt := strings.Index(got, header)
	laterPackageAt := strings.Index(got, "ok  \texample.com/slowpkg")
	if panicAt < 0 || headerAt < 0 || laterPackageAt < 0 {
		t.Fatalf("output missing the panic, %q, or the later package's ok line:\n%s", header, got)
	}
	if !(headerAt < panicAt && panicAt < laterPackageAt) {
		t.Errorf("hung test's output not printed under its header before the later package's result:\n%s", got)
	}
}

func TestSlowestBreaksTiesByNameSoTheCutIsStable(t *testing.T) {
	// Eleven tests tied at one second: which ten are listed must not
	// depend on stream order.
	var tests []gotestjson.Test
	for i := 10; i >= 0; i-- {
		tests = append(tests, gotestjson.Test{Name: fmt.Sprintf("Test%02d", i), Elapsed: time.Second})
	}
	var got []string
	for _, r := range slowest(tests) {
		got = append(got, r.Name)
	}
	want := []string{"Test00", "Test01", "Test02", "Test03", "Test04", "Test05", "Test06", "Test07", "Test08", "Test09"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("slowest of eleven tied tests = %v, want %v", got, want)
	}
}

func TestPackageWithinBudgetHasNoViolation(t *testing.T) {
	run, err := gotestjson.Read(recorded(t, "slow.jsonl"), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if viols := enforce(run.Packages, nil, 5*time.Second); len(viols) != 0 {
		t.Errorf("slow against a 5s budget: got violations %+v", viols)
	}
}

func TestPrintTableRendersSlowestFirstWithBudgetsFailureAndCutMarks(t *testing.T) {
	var out strings.Builder
	printTable(&out, gotestjson.Run{
		Packages: []gotestjson.Package{
			{ImportPath: "example.com/fast", Elapsed: 1200 * time.Millisecond},
			{ImportPath: "example.com/slow", Elapsed: 90 * time.Second},
			{ImportPath: "example.com/red", Elapsed: 3 * time.Second, Verdict: gotestjson.Fail},
		},
		Cut: []gotestjson.Cut{{ImportPath: "example.com/killed"}},
	}, map[string]time.Duration{"example.com/slow": 120 * time.Second}, 30*time.Second)
	got := out.String()
	lines := strings.Split(strings.TrimSpace(got), "\n")
	if len(lines) != 5 { // header + four rows
		t.Fatalf("got %d lines, want 5:\n%s", len(lines), got)
	}
	wantRows := []string{
		"    90.0s /  120s  example.com/slow",
		"     3.0s /   30s  example.com/red  [FAILED — not a calibration point]",
		"     1.2s /   30s  example.com/fast",
		"       - /    -  example.com/killed  [CUT — the stream ended inside it]",
	}
	for i, want := range wantRows {
		if lines[i+1] != want {
			t.Errorf("row %d = %q, want %q", i, lines[i+1], want)
		}
	}
}

func TestEnforceFlagsOnlyPackagesOverTheirBudget(t *testing.T) {
	b := map[string]time.Duration{"listed/slow": 10 * time.Second}
	viols := enforce([]gotestjson.Package{
		{ImportPath: "listed/slow", Elapsed: 12 * time.Second},
		{ImportPath: "listed/slow2", Elapsed: 9 * time.Second}, // unlisted: default 5s
		{ImportPath: "fast", Elapsed: time.Second},
	}, b, 5*time.Second)
	if len(viols) != 2 {
		t.Fatalf("got %d violations, want 2: %+v", len(viols), viols)
	}
	if viols[0].ImportPath != "listed/slow" || viols[0].Budget != 10*time.Second {
		t.Errorf("listed package violation wrong: %+v", viols[0])
	}
	if viols[1].ImportPath != "listed/slow2" || viols[1].Budget != 5*time.Second {
		t.Errorf("unlisted package must be held to the default budget: %+v", viols[1])
	}
}

func TestViolationLineNamesPackageOverageAndBudgetHome(t *testing.T) {
	line := violationLine(violation{
		ImportPath: "example.com/store",
		Elapsed:    330 * time.Second,
		Budget:     300 * time.Second,
	})
	for _, want := range []string{
		"example.com/store",
		"330.0s",
		"300s",
		"over by 30.0s",
		"+10%",
		"tools/testbudget/budgets.go",
	} {
		if !strings.Contains(line, want) {
			t.Errorf("violation line missing %q: %s", want, line)
		}
	}
}

func TestEveryBudgetedPackageExists(t *testing.T) {
	// A budget for a package that moved or was deleted is a map with no
	// territory: it would silently enforce nothing. The import paths in
	// budgets.go must resolve in this module.
	// [LAW:one-source-of-truth]
	for path := range budgets {
		rel := strings.TrimPrefix(path, "github.com/promptctl/links-issue-tracker/")
		if rel == path {
			t.Errorf("budget key %q is outside this module", path)
			continue
		}
		if _, err := os.Stat(filepath.Join("..", "..", filepath.FromSlash(rel))); err != nil {
			t.Errorf("budget key %q has no package directory: %v", path, err)
		}
	}
}
