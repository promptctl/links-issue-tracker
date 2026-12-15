//go:build !windows

package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/deadline"
	"github.com/promptctl/links-issue-tracker/internal/suiteenv"
	"github.com/promptctl/links-issue-tracker/internal/workspace"
	"github.com/promptctl/links-issue-tracker/internal/workspace/workspacetest"
)

// lockedBuffer is a bytes.Buffer whose every access holds one mutex, so the
// test can read output while an abandoned in-process Run may still write it.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// TestMirrorPushHoldsNothingOnTheLiveStore is the contract in test form: the
// background mirror's push runs from a clone, so while the push is mid-flight
// — held, here, at the remote, which never answers the push's first request —
// a foreground mutation on the live store opens, commits and returns. A mirror
// pushing under the live store's one read-write engine (and its journal lock)
// would make the same `lit new` wait out the whole hold.
//
// The same run pins the deadline: the test expires the push deadline once the
// push is held and the mutation has returned, and the cut reaches the push's
// git, which hangs up on the remote; the cycle log says so, and the attempt's
// own trace record names the deadline — the single-flight mirror must not sit
// on a stalled transport forever, or every mirror spawned meanwhile loses the
// race and pushes stop silently.
//
// The test reproduces the field topology with no network: a real git remote
// served over HTTP (remoteWedge), and the mirror's hidden subcommand run
// in-process against a real unpushed commit. The remote holding the push's
// request is the proof the push was genuinely mid-flight when the mutation
// ran, so the pass cannot come from a push that short-circuited before
// reaching the remote.
func TestMirrorPushHoldsNothingOnTheLiveStore(t *testing.T) {
	t.Parallel()
	rig, remote := setupWedgedRemoteRepo(t)
	mirror := rig.holdMirror(remote, "git-receive-pack", "the mirror's push reached the remote")

	// The proof: with the push held at the remote, a foreground mutation on
	// the live store completes.
	if out, err := rig.run("new", "--type", "epic", "--title", "mid-push probe", "--topic", "demo"); err != nil {
		t.Fatalf("foreground mutation during the held push failed — the live store is still held across the push: %v\noutput:\n%s", err, out)
	}
	select {
	case <-mirror.done:
		t.Fatalf("the mirror had already finished when the mutation returned, so nothing was proven about a push in flight:\noutput:\n%s", mirror.out.String())
	case <-mirror.released:
		t.Fatalf("the push hung up on the remote before its deadline expired, so nothing was proven about a push in flight")
	default:
	}

	rig.cut(mirror, "the cut push hung up on the remote")
	// The clone the push ran from is gone with the cycle — success or cut.
	ws := workspacetest.Resolved(t, runEnv(t), rig.root)
	assertNoMirrorClone(t, ws)

	// The cut left the durable record that makes the next field episode
	// attributable: a sync trace naming the push deadline, folded into the
	// push attempt's own record (the one carrying the push metadata), never as
	// a second stand-alone record beside it.
	if records := traceRecordsNaming(t, ws, "deadline"); len(records) != 1 || !strings.Contains(records[0], "sync_branch") {
		t.Fatalf("sync traces naming the deadline = %q; want the push attempt's one record, carrying its push metadata", records)
	}
	assertOutcomeRecordsTheCut(t, ws, "origin", "master")
}

// assertOutcomeRecordsTheCut pins that the marker and event preserve the
// attempt's known destination and deadline verdict.
func assertOutcomeRecordsTheCut(t *testing.T, ws workspace.Info, wantRemote, wantBranch string) {
	t.Helper()
	rec, _, ok := lastPushOutcome(testStderr(t), ws, time.Now())
	if !ok {
		t.Fatalf("no push-outcome record after a cut attempt")
	}
	if !rec.PushDeadlineCut || !strings.Contains(rec.Reason, "before blaming the remote") {
		t.Fatalf("push-outcome record = %+v; want push_deadline_cut and a reason naming the push deadline", rec)
	}
	if rec.Remote != wantRemote || rec.Branch != wantBranch {
		t.Fatalf("push-outcome record destination = %q/%q; want %q/%q", rec.Remote, rec.Branch, wantRemote, wantBranch)
	}
	outcomes := lastEvent(t).Occurrences["push.outcomes"]
	if len(outcomes) != 1 {
		t.Fatalf("push.outcomes = %v; want one attempt", outcomes)
	}
	entry, ok := outcomes[0].(map[string]any)
	if !ok || entry["push.remote"] != wantRemote || entry["push.branch"] != wantBranch {
		t.Fatalf("push.outcomes destination = %v; want %q/%q", outcomes[0], wantRemote, wantBranch)
	}
}

// TestMirrorPushDeadlineCutsHungResolveJoinsOneTrace pins the
// could-not-attempt arm of the deadline cut: the clone's session opens, but
// the pre-push remote resolution (git ls-remote) is held at the remote and
// the test expires the push deadline inside it, so performSyncPush records no
// trace of its own and mirrorOnce's out-of-band record is the event's one
// owner — the deadline explanation joined onto the resolve failure where the
// resolve returned. Exactly one record must carry the deadline text, it must
// be the join, not a push record, and the push-outcome record must read the
// same verdict.
func TestMirrorPushDeadlineCutsHungResolveJoinsOneTrace(t *testing.T) {
	t.Parallel()
	rig, remote := setupWedgedRemoteRepo(t)
	mirror := rig.holdMirror(remote, "git-upload-pack", "the mirror's remote resolution reached the remote")
	rig.cut(mirror, "the cut resolution hung up on the remote")

	ws := workspacetest.Resolved(t, runEnv(t), rig.root)
	assertNoMirrorClone(t, ws)
	records := traceRecordsNaming(t, ws, "deadline")
	if len(records) != 1 {
		t.Fatalf("want exactly one trace record owning the deadline cut, got %d — the could-not-attempt arm is double- or under-recording", len(records))
	}
	// The join, not a push record: the resolve failure rides in the same
	// record as the deadline explanation, and no push metadata exists because
	// no push was attempted.
	if !strings.Contains(records[0], "check remote refs") {
		t.Fatalf("the deadline record does not carry the joined resolve failure:\n%s", records[0])
	}
	if strings.Contains(records[0], "sync_branch") {
		t.Fatalf("the deadline record carries push metadata for a push that never ran:\n%s", records[0])
	}
	assertOutcomeRecordsTheCut(t, ws, "origin", "")
}

// TestMirrorPushDeadlineCutsTheOpen pins the open arm of the deadline cut: the
// clone's session opens under the push deadline, so a deadline already spent
// when the open begins ends the attempt there, before any transport. The
// cycle log, the push-outcome record and its reason all read the one verdict.
// The deadline has expired by the time it starts, so the cut is certain, not
// a race against the open's cost.
func TestMirrorPushDeadlineCutsTheOpen(t *testing.T) {
	t.Parallel()
	rig := setupMirrorDeadlineRepo(t)
	push := deadlineSpentAtStart(t)
	mirror := rig.startMirror(push)
	if err := mirror.wait(t); err != nil {
		t.Fatalf("mirror run returned error (the mirror is best-effort and must exit 0): %v\noutput:\n%s", err, mirror.out.String())
	}
	rig.startedAtTheRunsFigure(push)
	if !strings.Contains(mirror.out.String(), "attempted=false push_deadline_cut=true") {
		t.Fatalf("cycle log does not report the open the deadline cut:\noutput:\n%s", mirror.out.String())
	}
	ws := workspacetest.Resolved(t, runEnv(t), rig.root)
	assertNoMirrorClone(t, ws)
	assertOutcomeRecordsTheCut(t, ws, "", "")
	rec, _, _ := lastPushOutcome(testStderr(t), ws, time.Now())
	if !strings.Contains(rec.Reason, "open sync store on the clone") {
		t.Fatalf("push-outcome reason %q does not name the open the deadline cut", rec.Reason)
	}
}

// traceRecordsNaming is every durable sync trace in ws whose text holds
// text. A record that cannot be read fails the test: a count that skipped it
// would read as fewer records than there are.
func traceRecordsNaming(t *testing.T, ws workspace.Info, text string) []string {
	t.Helper()
	entries, err := os.ReadDir(syncTraceDir(ws))
	if err != nil {
		t.Fatalf("read sync trace dir: %v", err)
	}
	var records []string
	for _, entry := range entries {
		content, err := os.ReadFile(filepath.Join(syncTraceDir(ws), entry.Name()))
		if err != nil {
			t.Fatalf("read sync trace %s: %v", entry.Name(), err)
		}
		if strings.Contains(string(content), text) {
			records = append(records, string(content))
		}
	}
	return records
}

// mirrorRun is a run in-process on its own goroutine, so a test can act on
// the live store while the mirror's push is in flight. done carries the
// run's error when it ends; out is everything it wrote.
type mirrorRun struct {
	done chan error
	out  *lockedBuffer
}

// wait is the run's error. A run still going at the suite's stall bound is
// hung, and fails the test.
func (r mirrorRun) wait(t *testing.T) error {
	t.Helper()
	select {
	case err := <-r.done:
		return err
	case <-time.After(suiteenv.StallBound):
		t.Fatalf("the run was still going after %s:\noutput:\n%s", suiteenv.StallBound, r.out.String())
		return nil
	}
}

// heldMirror is a mirror run whose request to the remote is held, with the
// push deadline it started and the held request's hang-up.
type heldMirror struct {
	mirrorRun
	deadline cuedStart
	released <-chan struct{}
}

// mirrorRig is the field topology of the mirror deadline tests: a workspace
// at root, under base, with a real git remote and one real unpushed commit.
// Its mirror runs in-process, as the run's own hidden subcommand, and so does
// every command; each is handed the test's environment.
type mirrorRig struct {
	t          *testing.T
	base, root string
}

// startMirror starts the mirror's hidden subcommand, handed what a command in
// root hands the mirror it spawns, with its push deadline started on timer.
func (r *mirrorRig) startMirror(timer deadline.Timer) mirrorRun {
	out := &lockedBuffer{}
	inv := dirInvocation(r.t, r.root, out, out, workerArgv(r.t, r.root, backgroundMirrorSubcommand))
	inv.Stdin = strings.NewReader(workerHandoffStdin(r.t, r.root))
	inv.PushDeadline = timer
	return r.start(inv, out)
}

// run runs args in root to its end. A run still going at the suite's stall
// bound is hung, and fails the test.
func (r *mirrorRig) run(args ...string) (string, error) {
	r.t.Helper()
	out := &lockedBuffer{}
	err := r.start(dirInvocation(r.t, r.root, out, out, args), out).wait(r.t)
	return out.String(), err
}

// start runs inv in-process on its own goroutine, writing to out. The run is
// cancelled when the test ends and waited for, so no run outlives the test
// that started it; one still going the stall bound after that fails it.
func (r *mirrorRig) start(inv Invocation, out *lockedBuffer) mirrorRun {
	ctx, cancel := context.WithCancel(context.Background())
	done, finished := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(finished)
		done <- Run(ctx, inv)
	}()
	r.t.Cleanup(func() {
		cancel()
		select {
		case <-finished:
		case <-time.After(suiteenv.StallBound):
			r.t.Errorf("Run(%v) outlived its test by %s", inv.Args, suiteenv.StallBound)
		}
	})
	return mirrorRun{done: done, out: out}
}

// await waits for signal, the moment what happened. A mirror run that ends
// first, or a signal that does not come by the stall bound, fails the test;
// the zero mirrorRun ends never.
func (r *mirrorRig) await(signal <-chan struct{}, mirror mirrorRun, what string) {
	r.t.Helper()
	select {
	case <-signal:
	case <-mirror.done:
		r.t.Fatalf("the mirror finished before %s:\noutput:\n%s", what, mirror.out.String())
	case <-time.After(suiteenv.StallBound):
		r.t.Fatalf("%s did not happen within %s", what, suiteenv.StallBound)
	}
}

// holdMirror starts the mirror on a deadline the test expires, with the
// remote holding the mirror's first request for service, and returns once
// that request is held (what) and the push deadline has started at the run's
// figure.
func (r *mirrorRig) holdMirror(remote *remoteWedge, service, what string) heldMirror {
	r.t.Helper()
	engaged, released := remote.hold(service)
	push := deadlineOnCue(r.t)
	mirror := r.startMirror(push)
	r.await(engaged, mirror, what)
	return heldMirror{mirrorRun: mirror, deadline: r.startedAtTheRunsFigure(push), released: released}
}

// cut expires a held mirror's push deadline and waits for the cut to reach
// the remote (what) and the run to end. The mirror is best-effort and exits
// 0, and its cycle log reports the attempted push the deadline cut: the
// held request came after the clone's session opened.
func (r *mirrorRig) cut(mirror heldMirror, what string) {
	r.t.Helper()
	mirror.deadline.expire()
	r.await(mirror.released, mirrorRun{}, what)
	if err := mirror.wait(r.t); err != nil {
		r.t.Fatalf("mirror run returned error (the mirror is best-effort and must exit 0): %v\noutput:\n%s", err, mirror.out.String())
	}
	if !strings.Contains(mirror.out.String(), "attempted=true push_deadline_cut=true") {
		r.t.Fatalf("cycle log does not report the attempted push the deadline cut:\noutput:\n%s", mirror.out.String())
	}
}

// startedAtTheRunsFigure is push's one start, which must be at the push
// deadline the rig's runs are handed: the suite's.
func (r *mirrorRig) startedAtTheRunsFigure(push *cuedDeadline) cuedStart {
	r.t.Helper()
	start := push.started(r.t)
	if want := runEnv(r.t).Deadlines().MirrorPush(); start.d != want {
		r.t.Fatalf("the mirror started its push deadline at %s; want the run's %s", start.d, want)
	}
	return start
}

// setupMirrorDeadlineRepo seeds the rig over a file remote.
func setupMirrorDeadlineRepo(t *testing.T) *mirrorRig {
	t.Helper()
	return seedMirrorRepo(t, func(bare string) string { return bare })
}

// setupWedgedRemoteRepo seeds the rig over a remote served by remoteWedge,
// which every request of the seeding passes through.
func setupWedgedRemoteRepo(t *testing.T) (*mirrorRig, *remoteWedge) {
	t.Helper()
	var remote *remoteWedge
	rig := seedMirrorRepo(t, func(bare string) string {
		remote = serveRemote(t, bare)
		return remote.url
	})
	return rig, remote
}

// seedMirrorRepo seeds the field topology of the mirror deadline tests: a
// workspace whose origin is the bare repository at the URL origin gives for
// it, lit initialized, the remote's dolt ref established with real git, and
// one real unpushed commit so a mirror cycle has work to push.
func seedMirrorRepo(t *testing.T, origin func(bare string) string) *mirrorRig {
	t.Helper()
	base := t.TempDir()
	root := filepath.Join(base, "workspace")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatalf("mkdir workspace: %v", err)
	}
	runGit(t, root, "init")
	runGit(t, root, "config", "user.email", "hold-budget@test.co")
	runGit(t, root, "config", "user.name", "hold-budget")
	if err := os.WriteFile(filepath.Join(root, "readme.md"), []byte("seed\n"), 0o644); err != nil {
		t.Fatalf("write seed file: %v", err)
	}
	runGit(t, root, "add", "-A")
	runGit(t, root, "commit", "-m", "seed")

	runGit(t, base, "init", "--bare", "remote.git")
	runGit(t, root, "remote", "add", "origin", origin(filepath.Join(base, "remote.git")))
	runGit(t, root, "push", "-u", "origin", "HEAD")
	setRunEnv(t, "HOME", base)

	rig := &mirrorRig{t: t, base: base, root: root}
	if out, err := rig.run("init", "--skip-hooks"); err != nil {
		t.Fatalf("lit init: %v\noutput:\n%s", err, out)
	}
	// First dolt push establishes the remote's dolt ref and upstream, so the
	// mirror's is the ordinary incremental push.
	if out, err := rig.run("sync", "push", "--set-upstream"); err != nil {
		t.Fatalf("bootstrap lit sync push: %v\noutput:\n%s", err, out)
	}
	// A real unpushed commit, so the mirror's push has work and must reach the
	// remote rather than short-circuiting as up-to-date.
	if out, err := rig.run("new", "--type", "epic", "--title", "hold-budget probe", "--topic", "demo"); err != nil {
		t.Fatalf("lit new: %v\noutput:\n%s", err, out)
	}
	return rig
}

// TestDeadlineCutFramingSurvivesTheBanner pins the claim the two cut
// explanations make about their own word order: the FAILING banner renders
// them through oneLineReason, which keeps the first line and caps it at 160
// runes, so the part that stops a reader blaming the network (or the disk) has
// to survive that cut. A reword, or a deadline whose Duration formats longer
// than "40s", would otherwise truncate the framing away silently and leave the
// banner saying only that a budget was exceeded.
//
// The duration cases are the enumeration this needs: a value as short as the
// shipped "1s", and a value in minutes, which Go renders as "1h40m0s" — more
// than twice the runes of the shipped "40s".
func TestDeadlineCutFramingSurvivesTheBanner(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		explain func(time.Duration) error
		blame   string
	}{
		{"push deadline", pushDeadlineCutExplanation, "before blaming the remote"},
		{"hold budget, clone step", func(hold time.Duration) error { return holdBudgetCutExplanation("cloning the store", heldFor(t, hold)) }, "before blaming the disk"},
		{"hold budget, record step", func(hold time.Duration) error {
			return holdBudgetCutExplanation("recording the pushed head", heldFor(t, hold))
		}, "before blaming the disk"},
	}
	for _, tc := range cases {
		for _, value := range []time.Duration{time.Second, 100 * time.Minute} {
			banner := oneLineReason(tc.explain(value).Error())
			for _, want := range []string{
				value.String(),
				"a deadline, not a diagnosis",
				"mirror.log",
			} {
				if !strings.Contains(banner, want) {
					t.Fatalf("%s at %s: the banner dropped %q — the 160-rune cut landed before the framing, so the one line a reader sees says a deadline was exceeded and nothing about how to tell a slow operation from an undersized bound.\nbanner: %s",
						tc.name, value, want, banner)
				}
			}
			if strings.HasSuffix(banner, "…") && !strings.Contains(banner, tc.blame) {
				t.Fatalf("%s at %s: the banner truncated mid-framing: %s", tc.name, value, banner)
			}
		}
	}
}

// heldFor is the shipped deadlines with hold as the mirror's hold budget.
func heldFor(t *testing.T, hold time.Duration) deadline.Deadlines {
	t.Helper()
	figures := deadline.Shipped().Figures()
	figures.MirrorHold = hold
	d, err := deadline.Of(figures)
	if err != nil {
		t.Fatalf("deadlines with a hold of %s: %v", hold, err)
	}
	return d
}
