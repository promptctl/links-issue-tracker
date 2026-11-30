package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// scriptLit is a fake lit: a shell script standing in for the real binary,
// alone in a directory of its own, so a test exercises perfbench without
// building lit or generating a store. A script reaches a file beside itself
// through "$(dirname "$0")", or one in the store through its working
// directory, rather than through a path spliced into its text, which Go's
// quoting does not quote for sh.
func scriptLit(t *testing.T, script string) litBinary {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake binary is a shell script")
	}
	path := filepath.Join(t.TempDir(), "lit")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("writing fake binary: %v", err)
	}
	return litBinary{path: path}
}

// fakeLit is a fake lit that exits with the given code, so the exit-code
// contract can be exercised. It appends its own argv to a log, which is the
// only way a test can see the ORDER invocations actually happened in — the
// samples measure returns are built from the probe list and would look
// identical however the runs were interleaved.
func fakeLit(t *testing.T, exitCode int) (litBinary, string) {
	t.Helper()
	bin := scriptLit(t, fmt.Sprintf("#!/bin/sh\necho \"$@\" >> \"$(dirname \"$0\")/invocations.log\"\necho stdout noise\necho stderr detail >&2\nexit %d\n", exitCode))
	return bin, filepath.Join(filepath.Dir(bin.path), "invocations.log")
}

// invocations reads back what the fake binary was actually asked to run, in
// order.
func invocations(t *testing.T, log string) []string {
	t.Helper()
	blob, err := os.ReadFile(log)
	if err != nil {
		t.Fatalf("reading invocation log: %v", err)
	}
	return strings.Split(strings.TrimSpace(string(blob)), "\n")
}

// fakeStore is a store of seven rows that exist only as ids, so every probe,
// `show` included, has an invocation against it.
func fakeStore(t *testing.T) generatedStore {
	t.Helper()
	return generatedStore{root: t.TempDir(),
		ids: []string{"bench-a", "bench-b", "bench-c", "bench-d", "bench-e", "bench-f", "bench-g"}}
}

// resolve is p's one invocation against store, failing the test if the store
// admits none.
func resolve(t *testing.T, p probe, store generatedStore) invocation {
	t.Helper()
	invs := invocationsFor([]probe{p}, store)
	if len(invs) != 1 {
		t.Fatalf("probe %q has %d invocations against store %s, want 1", p.name, len(invs), store)
	}
	return invs[0]
}

func devNull(t *testing.T) *os.File {
	t.Helper()
	f, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("opening %s: %v", os.DevNull, err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

// The whole tool rests on this: a command that failed returns faster than a
// command that worked, so an unchecked exit code turns every breakage into the
// best measurement in the table. An undeclared exit code must therefore produce
// no sample at all.
//
// The codes here are written out rather than read from the probes list, so this
// test cannot agree with a wrong okCodes value by construction.
func TestRunProbeRefusesAnUndeclaredExitCode(t *testing.T) {
	bin, _ := fakeLit(t, 6)
	store := fakeStore(t)
	probeUnderTest := resolve(t, probe{name: "next", argv: fixed("next"), okCodes: exits(0)}, store)
	elapsed, err := runProbe(bin, store, probeUnderTest, devNull(t), gateLimits, wallTimer)
	if err == nil {
		t.Fatalf("runProbe accepted exit 6 for a probe declaring only {0}, returning %s; "+
			"a failed invocation must not become a measurement", elapsed)
	}
	if elapsed != 0 {
		t.Errorf("runProbe returned a duration (%s) alongside its error; a refused "+
			"invocation has no timing to report", elapsed)
	}
	for _, want := range []string{"exited 6", "[0]", "stderr detail"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q — the reader cannot tell what the command did instead of its job", err, want)
		}
	}
}

// The complement, and the reason the check is a declared set rather than a
// comparison against zero: `lit next` exits 6 on an empty store because there
// is genuinely no ready work, and the empty store is the control the epic reads
// first. Treating nonzero as failure would make it unmeasurable.
func TestRunProbeAcceptsADeclaredNonZeroExitCode(t *testing.T) {
	bin, _ := fakeLit(t, 6)
	store := fakeStore(t)
	probeUnderTest := resolve(t, probe{name: "next", argv: fixed("next"), okCodes: exits(0, 6)}, store)
	elapsed, err := runProbe(bin, store, probeUnderTest, devNull(t), gateLimits, wallTimer)
	if err != nil {
		t.Fatalf("runProbe(exit 6, okCodes {0,6}) error = %v, want a sample", err)
	}
	if elapsed <= 0 {
		t.Errorf("runProbe returned %s, want a positive wall clock", elapsed)
	}
}

// The accepted set is judged against the store the probe ran on, not against a
// fixed list. `lit next` exiting 6 proves it ran on the empty store and proves
// it did NOT on a populated one, where every generated row is open: a routing
// regression that passes over every row exits 6 in ~30ms, and a size-blind set
// would record it as that command's fastest time.
//
// This uses the real `next` probe deliberately, with the expected verdicts
// written out: it pins the shipped rule, not a fixture that mirrors it.
func TestRunProbeJudgesTheExitAgainstTheStoreSize(t *testing.T) {
	bin, _ := fakeLit(t, 6)
	var next probe
	for _, p := range probes {
		if p.name == "next" {
			next = p
		}
	}
	if next.name == "" {
		t.Fatal("no probe named next")
	}
	empty := generatedStore{root: t.TempDir()}
	if _, err := runProbe(bin, empty, resolve(t, next, empty), devNull(t), gateLimits, wallTimer); err != nil {
		t.Errorf("exit 6 on the empty store is the honest answer, got error: %v", err)
	}
	populated := generatedStore{root: t.TempDir(), ids: make([]string, 590)}
	if _, err := runProbe(bin, populated, resolve(t, next, populated), devNull(t), gateLimits, wallTimer); err == nil {
		t.Error("exit 6 on a 590-row store, where every row is open, was accepted as a measurement")
	}
}

// The probe runs under the store's hermetic environment, not the harness's.
// A developer's LIT_DISABLE_AUTO_SYNC or global lit config would otherwise
// select a different code path on their machine than on everyone else's, with
// nothing in the table to say so.
func TestRunProbeRunsLitUnderTheStoresEnvironment(t *testing.T) {
	bin := scriptLit(t, "#!/bin/sh\necho \"${LIT_DISABLE_AUTO_SYNC:-unset} ${XDG_CONFIG_HOME:-unset}\" > seen\nexit 0\n")
	t.Setenv("LIT_DISABLE_AUTO_SYNC", "1")
	dir := t.TempDir()
	configHome := filepath.Join(dir, "config-home")
	store := generatedStore{root: dir, env: hermeticEnv(os.Environ(), configHome, filepath.Join(dir, "state-home"))}
	if _, err := runProbe(bin, store, resolve(t, probe{name: "ls", argv: fixed("ls"), okCodes: exits(0)}, store), devNull(t), gateLimits, wallTimer); err != nil {
		t.Fatalf("runProbe error = %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "seen"))
	if err != nil {
		t.Fatal(err)
	}
	if want := "unset " + configHome + "\n"; string(got) != want {
		t.Errorf("the probe saw %q, want %q: lit ran under the harness's environment rather than the store's", got, want)
	}
}

// The wall clock kills: a run still going at the kill limit ends as a kill at
// that limit, and not before it. The fake never ends on its own and nothing it
// writes is asserted, so where in its start the kill lands cannot change the
// verdict, and a kill armed at the limit cannot land early, so the lower bound
// holds however loaded the machine.
func TestRunProbeKillsARunStillGoingAtTheKillLimit(t *testing.T) {
	bin := scriptLit(t, "#!/bin/sh\nexec sleep 30\n")
	store := fakeStore(t)
	lim := limits{budget: 5 * time.Millisecond}
	start := time.Now()
	_, err := runProbe(bin, store, resolve(t, probe{name: "ls", argv: fixed("ls"), okCodes: exits(0)}, store), devNull(t), lim, wallTimer)
	took := time.Since(start)
	var kill *killedRun
	if !errors.As(err, &kill) {
		t.Fatalf("runProbe error = %v, want a killed run", err)
	}
	if kill.after != lim.kill() {
		t.Errorf("the kill records the limit %s, want the kill limit %s", kill.after, lim.kill())
	}
	if took < lim.kill() {
		t.Errorf("the run was killed %s in, before the kill limit %s", took, lim.kill())
	}
}

// A kill that fires the moment it is armed still lands on the run: the kill is
// armed only once the command has started, so whatever the timer, there is a
// process for it to kill.
func TestRunProbeKillsARunWhoseKillFiresAtOnce(t *testing.T) {
	bin := scriptLit(t, "#!/bin/sh\nexec sleep 30\n")
	store := fakeStore(t)
	atOnce := func(d time.Duration, f func()) func() bool {
		f()
		return func() bool { return false }
	}
	_, err := runProbe(bin, store, resolve(t, probe{name: "ls", argv: fixed("ls"), okCodes: exits(0)}, store), devNull(t), gateLimits, atOnce)
	var kill *killedRun
	if !errors.As(err, &kill) {
		t.Fatalf("runProbe error = %v, want a killed run", err)
	}
}

// A run that exits as its kill fires is a measurement: a kill counts only when
// the process ended on its signal. The timer here fires as the run is reaped,
// after the fake has already exited 0.
func TestRunProbeMeasuresARunThatExitsAsItsKillFires(t *testing.T) {
	bin, _ := fakeLit(t, 0)
	store := fakeStore(t)
	asItEnds := func(d time.Duration, f func()) func() bool {
		return func() bool {
			f()
			return false
		}
	}
	if _, err := runProbe(bin, store, resolve(t, probe{name: "ls", argv: fixed("ls"), okCodes: exits(0)}, store), devNull(t), gateLimits, asItEnds); err != nil {
		t.Fatalf("runProbe error = %v, want a measurement: the run exited 0 before the kill landed", err)
	}
}

func TestRunProbeReportsAMissingBinaryAsAHarnessFailure(t *testing.T) {
	bin := litBinary{path: filepath.Join(t.TempDir(), "absent")}
	store := fakeStore(t)
	_, err := runProbe(bin, store, resolve(t, probe{name: "ls", argv: fixed("ls"), okCodes: exits(0)}, store), devNull(t), gateLimits, wallTimer)
	if err == nil {
		t.Fatal("runProbe with a nonexistent binary returned no error")
	}
	if !strings.Contains(err.Error(), "could not start the binary") {
		t.Errorf("error %q does not distinguish a harness failure from lit exiting nonzero", err)
	}
}

// Every read must be measured before anything writes, so that every read
// figure and the store's byte count describe a store of the size the column
// claims.
//
// This asserts on the ORDER OF EXECUTION, read back from the fake binary's own
// log, and not on the order of the returned samples. The distinction is the
// whole test: samples are built from the probe list, so they report
// reads-before-writes no matter how the invocations were interleaved.
func TestMeasureRunsEveryReadBeforeAnyWrite(t *testing.T) {
	bin, log := fakeLit(t, 0)
	store := fakeStore(t)
	samples, err := measure(bin, store, gateLimits, wallTimer, io.Discard)
	if err != nil {
		t.Fatalf("measure() error = %v", err)
	}
	measured := invocationsFor(probes, store)
	if len(samples) != len(measured) {
		t.Fatalf("measure() returned %d samples, want one per invocation the store admits (%d)", len(samples), len(measured))
	}

	writeArgs := map[string]bool{}
	for _, inv := range measured {
		if inv.probe.mutates {
			writeArgs[strings.Join(inv.args, " ")] = true
		}
	}
	if len(writeArgs) == 0 {
		t.Fatal("no probe mutates, so this test would pass vacuously")
	}

	ran := invocations(t, log)
	// One unrecorded warm-up per probe, then the recorded repeats.
	if len(ran) != len(measured)*(repeats+1) {
		t.Errorf("fake binary ran %d times, want %d (%d probes x (1 warm-up + %d repeats))",
			len(ran), len(measured)*(repeats+1), len(measured), repeats)
	}
	firstWrite := -1
	for i, line := range ran {
		if writeArgs[line] {
			firstWrite = i
			break
		}
	}
	if firstWrite < 0 {
		t.Fatalf("no write invocation in the log: %v", ran)
	}
	for i, line := range ran[firstWrite:] {
		if !writeArgs[line] {
			t.Errorf("invocation %d (%q) is a read that ran after the first write at %d; "+
				"every read after a write measures a store one or more rows larger than "+
				"its column claims\nfull order: %v", firstWrite+i, line, firstWrite, ran)
			break
		}
	}
	for _, s := range samples {
		c, ok := s.outcome.(completed)
		if !ok {
			t.Errorf("sample %q is %#v, want completed: no run was slow", s.probe.name, s.outcome)
			continue
		}
		if c.min > c.max {
			t.Errorf("sample %q has min %s above max %s", s.probe.name, c.min, c.max)
		}
	}
}

// The warm-up is not a sample. A probe whose every invocation is slow but
// whose warm-up is the slowest must report the max of its RECORDED rounds, or
// the max the report tells a reader to take as a contention signal carries the
// cold start it exists to exclude. The fake sleeps on its first invocation
// only, so the cold cost is on the warm-up and nowhere else.
func TestMeasureDoesNotRecordTheWarmUp(t *testing.T) {
	bin := scriptLit(t, "#!/bin/sh\nif [ ! -e warmed ]; then touch warmed; sleep 0.3; fi\nexit 0\n")
	store := fakeStore(t)
	only := []invocation{resolve(t, probe{name: "ls", argv: fixed("ls"), okCodes: exits(0)}, store)}
	samples, err := measurePhase(bin, store, only, devNull(t), gateLimits, wallTimer, io.Discard)
	if err != nil {
		t.Fatalf("measurePhase error = %v", err)
	}
	if got := samples[0].outcome.(completed).max; got >= 300*time.Millisecond {
		t.Errorf("recorded max is %s; the 300ms cold invocation was recorded rather than discarded as the warm-up", got)
	}
}

// The reported samples must also be ordered reads-first, because the report
// prints them in slice order and a table listing the write among the reads
// would misdescribe what it measured.
func TestMeasureReturnsReadSamplesFirst(t *testing.T) {
	bin, _ := fakeLit(t, 0)
	samples, err := measure(bin, fakeStore(t), gateLimits, wallTimer, io.Discard)
	if err != nil {
		t.Fatalf("measure() error = %v", err)
	}
	seenWrite := false
	for _, s := range samples {
		if s.probe.mutates {
			seenWrite = true
			continue
		}
		if seenWrite {
			t.Errorf("read sample %q is reported after a write sample", s.probe.name)
		}
	}
}

// A probe list containing a command the binary refuses must fail the whole run
// rather than yield a table missing a row, because a table read as complete
// while a column silently lost an entry is worse than no table.
func TestMeasureFailsTheRunWhenAnyProbeFails(t *testing.T) {
	bin, _ := fakeLit(t, 3)
	if _, err := measure(bin, fakeStore(t), gateLimits, wallTimer, io.Discard); err == nil {
		t.Fatal("measure() with a binary exiting 3 returned no error")
	}
}

// waitingTimer is a timer on which every armed d passes when the probe says it
// is waiting, by writing a line to the stdout it was handed, and at no other
// moment: a kill armed on it cannot land before whatever the probe wrote ahead
// of that line, however slowly the probe started. A line is the probe asking
// for its kill, so a probe that writes one must not end on its own. armed is
// every d armed on it, in order. [LAW:no-ambient-temporal-coupling]
type waitingTimer struct {
	waiting chan struct{}
	armed   []time.Duration
}

// newWaitingTimer returns the timer and the stdout its probes must be handed.
func newWaitingTimer(t *testing.T) (*waitingTimer, *os.File) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	c := &waitingTimer{waiting: make(chan struct{})}
	done := t.Context().Done()
	read := make(chan struct{})
	go func() {
		defer close(read)
		lines := bufio.NewScanner(r)
		for lines.Scan() {
			select {
			case c.waiting <- struct{}{}:
			case <-done:
				return
			}
		}
		if err := lines.Err(); err != nil {
			t.Errorf("reading the probes' stdout: %v; no later line can fire a kill", err)
		}
	}()
	// The reader ends on the write end's EOF and is waited for, so a read
	// error it reports lands while the test can still fail.
	t.Cleanup(func() {
		w.Close()
		<-read
		r.Close()
	})
	return c, w
}

// arm arms one run's kill. Its stop waits for the arming to end, so no arming
// outlives its run: runs are sequential, and a line reaches only the run armed
// when it arrives, which is the run that wrote it.
func (c *waitingTimer) arm(d time.Duration, f func()) func() bool {
	c.armed = append(c.armed, d)
	stopped := make(chan struct{})
	fired := make(chan bool)
	go func() {
		select {
		case <-c.waiting:
			f()
			fired <- true
		case <-stopped:
			fired <- false
		}
	}()
	return func() bool {
		close(stopped)
		return !<-fired
	}
}

// A probe that outlives the kill limit is a verdict, not a crash: it is
// recorded as killed, the kill reaches progress when it happens, and the phase
// goes on to measure every other probe. Before this, one hung command ended
// the run and named only itself, so a regression slowing two commands showed
// one of them. The fake hangs on `backlog` only; `exec` replaces the shell so
// the kill reaches the sleeping process rather than orphaning it.
//
// The kill comes from the fake's own line, written after its stderr, so the
// kill line's stderr is there however slowly the fake starts. Its first run
// starts slower than the kill limit on purpose: a kill counted on the wall
// clock would land before the stderr line and fail this test on every run,
// rather than pass at idle and flake under load.
func TestAKilledProbeIsRecordedAndTheRunContinues(t *testing.T) {
	waiting, stdout := newWaitingTimer(t)
	lim := limits{budget: 5 * time.Millisecond}
	bin := scriptLit(t, fmt.Sprintf(`#!/bin/sh
if [ "$1" = backlog ]; then
  if [ ! -e started ]; then touch started; sleep %.3f; fi
  echo 'waiting on lock' >&2
  echo waiting
  exec sleep 30
fi
exit 0
`, (2*lim.kill()).Seconds()))
	store := fakeStore(t)
	phase := []invocation{
		resolve(t, probe{name: "backlog", argv: fixed("backlog"), okCodes: exits(0)}, store),
		resolve(t, probe{name: "ls", argv: fixed("ls"), okCodes: exits(0)}, store),
	}
	var progress strings.Builder
	samples, err := measurePhase(bin, store, phase, stdout, lim, waiting.arm, &progress)
	if err != nil {
		t.Fatalf("measurePhase error = %v; a kill must not end the run", err)
	}
	for _, d := range waiting.armed {
		if d != lim.kill() {
			t.Errorf("a kill was armed at %s, want the kill limit %s", d, lim.kill())
		}
	}
	if got, want := samples[0].outcome, (killed{round: 0, after: lim.kill()}); got != want {
		t.Errorf("backlog outcome = %#v, want %#v: killed in its warm-up, once its line reached the timer", got, want)
	}
	if _, ok := samples[1].outcome.(completed); !ok {
		t.Errorf("ls outcome = %#v, want completed: the kill of another probe stopped it being measured", samples[1].outcome)
	}
	if got := strings.Count(progress.String(), "killed: "); got != 1 {
		t.Errorf("progress names %d kills, want 1 (the first kill of backlog, as it happened):\n%s", got, progress.String())
	}
	for _, want := range []string{`"backlog"`, "warm-up", lim.kill().String(), "waiting on lock"} {
		if !strings.Contains(progress.String(), want) {
			t.Errorf("kill line does not mention %q:\n%s", want, progress.String())
		}
	}
}

// A store's verdicts reach progress before anything after its probes runs, so
// a later failure (here, the compaction the history measurement starts with)
// cannot erase them. The fake lit does just enough to be generated: init makes
// the store directory, import prints the id mapping, and `sync` fails.
// `next` is slow enough to break a budget lowered for the test.
func TestAStoresVerdictsAreLoggedBeforeItsLaterStepsRun(t *testing.T) {
	bin := scriptLit(t, `#!/bin/sh
case "$1" in
  init) mkdir -p .git/links/dolt ;;
  import) printf 'imported 1 issues\n  r0 -> bench-x\n' ;;
  next) sleep 0.2 ;;
  sync) echo "compaction broke" >&2; exit 1 ;;
esac
exit 0
`)
	dir := t.TempDir()
	var progress, recorded strings.Builder
	env := hermeticEnv(os.Environ(), filepath.Join(dir, "config"), filepath.Join(dir, "state"))
	lim := limits{budget: 100 * time.Millisecond}
	_, _, err := measureSize(bin, dir, size{name: "one", rows: 1}, env, lim, wallTimer, runQuiet, &progress, &recorded)
	if err == nil || !strings.Contains(err.Error(), "compaction broke") {
		t.Fatalf("measureSize error = %v, want the failed compaction", err)
	}
	if !strings.Contains(progress.String(), "OVER BUDGET: store one (1 rows): next took") {
		t.Errorf("the store's verdict on next was not logged before the compaction failed:\n%s", progress.String())
	}
	// The record is what the nightly verdict reads, so it must survive the
	// same failure the log line does, saying the same thing.
	var rec limitRecord
	if err := json.Unmarshal([]byte(recorded.String()), &rec); err != nil {
		t.Fatalf("the verdict on next was not recorded before the compaction failed: %v\n%q", err, recorded.String())
	}
	if rec.Limit != "one-next" || !strings.Contains(progress.String(), rec.Measured) {
		t.Errorf("record = %+v, want limit one-next measuring what the log printed:\n%s", rec, progress.String())
	}
}

// History the edits did not grow is a broken measurement, and the run fails
// on it: a zero bytes/commit would otherwise print as a figure and pass the
// ceiling's allowance. The fake lit's compaction leaves the store one fixed
// size however many commits it holds.
func TestAHistoryTheEditsDidNotGrowFailsTheRun(t *testing.T) {
	bin := scriptLit(t, `#!/bin/sh
case "$1" in
  init) mkdir -p .git/links/dolt ;;
  import) printf 'imported 1 issues\n  r0 -> bench-x\n' ;;
  sync) truncate -s 1000000 .git/links/dolt/store ;;
esac
exit 0
`)
	dir := t.TempDir()
	var progress strings.Builder
	env := hermeticEnv(os.Environ(), filepath.Join(dir, "config"), filepath.Join(dir, "state"))
	_, _, err := measureSize(bin, dir, size{name: "one", rows: 1}, env, limits{budget: time.Minute}, wallTimer, runQuiet, &progress, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "grew the compacted store by 0 bytes") {
		t.Fatalf("measureSize error = %v, want the history that did not grow", err)
	}
}

func TestExitCodeSeparatesChildStatusFromHarnessFailure(t *testing.T) {
	if code, err := exitCode(nil); code != 0 || err != nil {
		t.Errorf("exitCode(nil) = (%d, %v), want (0, nil)", code, err)
	}
	if _, err := exitCode(os.ErrNotExist); err == nil {
		t.Error("exitCode(non-exit error) returned no error; a binary that could not run is not a measurement")
	}
}
