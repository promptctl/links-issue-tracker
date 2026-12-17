package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/dbsnapshot"
	"github.com/promptctl/links-issue-tracker/internal/deadline"
	"github.com/promptctl/links-issue-tracker/internal/environ"
	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/store"
	"github.com/promptctl/links-issue-tracker/internal/telemetry"
	"github.com/promptctl/links-issue-tracker/internal/workerlock"
	"github.com/promptctl/links-issue-tracker/internal/workspace"
	"github.com/promptctl/primitives/filelock"
)

// backgroundMirrorSubcommand is the hidden top-level command the on-change
// cadence owner spawns. It never appears in help; it exists only as the
// detached worker's entrypoint.
const backgroundMirrorSubcommand = "__mirror-bg"

// mirrorLogName is the detached mirror's durable output sink. A detached
// process owns no terminal, so its stdout/stderr must land somewhere inspectable
// rather than /dev/null — otherwise a trace-write failure or a panic vanishes.
const mirrorLogName = "mirror.log"

// workerLogMaxBytes caps a detached worker's log: every cycle logs a
// start/end line. Rotation keeps one previous generation so the recent window
// survives each cut; the log is diagnostics, not state, so older lines are
// free to go.
const workerLogMaxBytes = 256 * 1024

// A rotation hold spans one stat and at most one rename, so a holder still in
// front after half a second is stalled, and the caller's run matters more
// than this rotation.
const (
	logRotationLockAttempts   = 50
	logRotationLockRetryDelay = 10 * time.Millisecond
)

// rotateLog moves an append-only log past maxBytes aside (one kept generation)
// before the next append, for the worker logs and the invocation events file
// alike, and reports whether it did. The size check and the rename are one
// step under the log's lock: two appenders that both saw the file over its cap
// would otherwise rotate twice, and the second rename would move the first's
// fresh file over the generation it had just kept.
// [LAW:no-ambient-temporal-coupling] the kernel flock owns the ordering.
// Only a log that looks over its cap takes the lock, so the append that
// needs no rotation — nearly all of them — never depends on a filesystem
// whose flock fails or stalls.
// A rotation problem is reported, never fatal: the worst outcome of skipping
// it is a log that keeps growing, which must not cost the caller its run.
// [LAW:no-silent-failure]
func rotateLog(path string, maxBytes int64) (bool, error) {
	if !logOverCap(path, maxBytes) {
		return false, nil
	}
	lockPath := path + ".lock"
	release, acquired, err := filelock.Acquire(context.Background(), lockPath, true, logRotationLockAttempts, logRotationLockRetryDelay)
	if err != nil {
		return false, fmt.Errorf("lock %s: %w", lockPath, err)
	}
	if !acquired {
		return false, fmt.Errorf("another lit process held %s for over %s", lockPath, time.Duration(logRotationLockAttempts)*logRotationLockRetryDelay)
	}
	rotated, rotateErr := rotateLogLocked(path, maxBytes)
	if relErr := release(); relErr != nil {
		return rotated, errors.Join(rotateErr, fmt.Errorf("release %s: %w", lockPath, relErr))
	}
	return rotated, rotateErr
}

// rotateLogLocked rotates under the log's lock, checking the size again: an
// appender that held the lock first may already have rotated.
func rotateLogLocked(path string, maxBytes int64) (bool, error) {
	if !logOverCap(path, maxBytes) {
		return false, nil
	}
	if err := os.Rename(path, path+".1"); err != nil {
		return false, err
	}
	return true, nil
}

func logOverCap(path string, maxBytes int64) bool {
	st, err := os.Stat(path)
	// Absent is the common first-append case and needs no rotation; any other
	// stat failure will resurface loudly from OpenFile just after.
	return err == nil && st.Size() > maxBytes
}

// parentPostSpawnTail is how long a HEALTHY parent can legitimately live after
// spawning a detached worker: every bounded step maybeAutoSyncAfterCommand has
// scheduled for after the spawn, summed from those steps' own deadlines, the
// spawner's run's (d). The receive is not one of them: it is a detached worker
// itself, and spawning it returns at once. A receive worker that owes its
// settle a mirror (mirrorAfterReceive) spawns it as its last step and exits,
// so its tail is inside a command's.
//
// It is a sum rather than a number because prose does not fail to compile
// when a step joins the tail. A step left unsummed here lets a pass slower
// than the leftover margin make a perfectly healthy parent outlive the wait
// below — abandoning a mirror that owes a push, for work the parent was
// designed to do. Adding a step to the tail means adding its deadline to
// deadline.Deadlines and here. [LAW:one-source-of-truth]
func parentPostSpawnTail(d deadline.Deadlines) time.Duration {
	return d.Compaction() // the compaction backstop
}

// workerParentWait bounds the wait for the spawning command to release its
// engine: the spawner's tail and a margin. The wait ends the instant the
// parent exits; the cap only guards a parent that never exits (e.g. a
// long-lived REPL), in which case the worker gives up rather than hang
// forever.
func workerParentWait(d deadline.Deadlines) time.Duration {
	return parentPostSpawnTail(d) + workerParentWaitMargin
}

const (
	// workerParentWaitMargin is the headroom above the parent's designed tail:
	// scheduling slop on a loaded machine, not another step. A bound inside the
	// tail would manufacture parent-wait failures out of the parent's own work,
	// so the margin exists to keep the two clearly separated.
	workerParentWaitMargin = 30 * time.Second
	workerParentPollDelay  = 20 * time.Millisecond
)

// spawnBackgroundMirror starts the detached mirror and returns immediately,
// without waiting for it. [LAW:effects-at-boundaries] The mutating command's
// change is already durable in the local Dolt store; getting it to the remote
// is an effect pushed entirely off the command's own latency path into a
// separate process. The automation-trace env is set here so a push that runs
// and fails records a trace through the one shared writer the pre-push hook
// already uses. [LAW:one-source-of-truth]
func spawnBackgroundMirror(ctx context.Context, inv Invocation, ws workspace.Info, launch configRead, from spawner) error {
	return spawnDetachedWorker(ctx, inv.withEnv(mirrorEnv(inv.Env)), ws, launch, backgroundMirrorSubcommand, mirrorLogName, from)
}

// detachedWorkerLeaf is the worker side of spawnDetachedWorker, the one entry
// every detached worker runs through: its --store and --parent-pid flags, the
// inherited hold made this process's alone, and only then the build of its
// workspace from the store and the handoff on stdin. The worker waits for its
// own children, so close-on-exec drops only descendants that outlive it — a
// backgrounded owner-notify hook, a git credential daemon — which would keep
// the lock held, and every join waiting, long after this worker is gone.
// [LAW:single-enforcer]
//
// It acquires nothing before its work, because nothing that can fail may run
// before the worker's own ordering: the store's Location is pure geometry, and
// a build that fails is handed to the worker, which ends it through its
// completion seam. [LAW:no-ambient-temporal-coupling]
//
// A built worker runs under the run facts its spawner handed it — the
// deadlines, the released-schema ceiling and the raise policy — not its own
// process's, and hands them on to any worker it spawns: a run's facts are the
// run's whole tree of processes. A build that failed was handed none, so it
// ends under its own process's. [LAW:one-source-of-truth]
func detachedWorkerLeaf(subcommand, parentPIDUsage string, work func(ctx context.Context, inv Invocation, built workerWorkspace, from spawner) error) bareLeaf {
	fs := newCobraFlagSet(subcommand)
	storageDir := fs.String("store", "", "storage directory of the store the spawning command ran against")
	parentPID := fs.String("parent-pid", "", parentPIDUsage)
	return bareLeaf{fs: fs, positionals: 0, work: func(ctx context.Context, inv Invocation, _ struct{}, _ []string) error {
		if !filepath.IsAbs(*storageDir) {
			return UsageError{Message: fmt.Sprintf("lit %s: --store must name the store's absolute storage directory, got %q", subcommand, *storageDir)}
		}
		from, err := parseSpawner(*parentPID)
		if err != nil {
			return UsageError{Message: fmt.Sprintf("lit %s: %v", subcommand, err)}
		}
		loc := workspace.LocationFromStorageDir(*storageDir)
		workerlock.KeepFromChildren()
		built := buildWorkerWorkspace(ctx, inv.Stderr, inv.Env, loc, inv.Stdin)
		err = work(ctx, built.runOf(inv), built, from)
		// The workspace's store, once, after the worker's own closes: the clones
		// a worker pushes and fetches through are its means, not the store it
		// ran against, and one fact read at each of their closes would keep only
		// whichever closed last.
		recordStoreBytes(ctx, loc.DatabasePath)
		return err
	}}
}

// spawnDetachedWorker starts one of the hidden worker commands as a detached
// process of its own, told which store it runs against and which process
// spawned it, so it can wait for that process's engine to be released, and
// returns without waiting. The worker runs in the store's directory, which
// lives exactly as long as the store, and reads the handoff (workerHandoff)
// from its stdin. [LAW:one-type-per-behavior] the mirror and the receive are
// two instances of one detached worker; what differs is the subcommand, the
// log and the environment (inv.Env, the worker's own), all values.
//
// What it starts is workerSpecOf's to decide, from the handoff; the effects
// are here, at the spawn: the reads the handoff is made of (handoffOf), the
// hold the worker inherits, the log it writes, and the start, which
// inv.Workers performs, so which program it runs as is the run's composition
// root's to say. [LAW:effects-at-boundaries]
func spawnDetachedWorker(ctx context.Context, inv Invocation, ws workspace.Info, launch configRead, subcommand, logName string, from spawner) error {
	stderr := inv.Stderr
	handoff, err := handoffOf(ctx, ws, inv.Env, launch)
	if err != nil {
		return err
	}
	worker, err := workerSpecOf(handoff, ws.StorageDir, subcommand, inv.Env, from)
	if err != nil {
		return err
	}
	// The worker is joinable from before it exists: the shared hold is taken
	// here and inherited, so there is no instant at which the worker is alive
	// and unheld. A worker nobody can join is the race the hold exists to
	// close, so a hold that cannot be taken fails the spawn.
	// [LAW:no-ambient-temporal-coupling]
	hold, err := workerlock.HoldShared(ws.StorageDir)
	if err != nil {
		return err
	}
	// The child shares the hold's open file description, so closing the
	// parent's copy once the worker is started leaves the lock held by the
	// worker; after a failed start it is the release.
	// [LAW:no-silent-failure] exception: a close frees the descriptor even
	// when it reports an error, so the hold is released either way, and the
	// worker is already running or already failed to start.
	defer func() { _ = hold.Close() }()
	log, err := openWorkerLog(stderr, filepath.Join(ws.StorageDir, logName), logName)
	if err != nil {
		return err
	}
	// The child inherits its own dup of the fd at exec; the parent's copy is
	// not needed past the start. Closing it cannot affect the child's logging.
	defer func() { _ = log.Close() }()
	return inv.Workers.start(worker, hold, log)
}

// openWorkerLog opens the detached worker's durable log at path, rotated
// first. [LAW:no-silent-failure] If the log cannot be opened, that is said on
// the command's terminal-attached stderr and the worker's output goes to the
// null device instead — the worker's run matters more than its log, and the
// inability to log is itself loud here rather than swallowed. Only a null
// device that cannot be opened either fails the spawn.
func openWorkerLog(stderr io.Writer, path, logName string) (*os.File, error) {
	if _, rotateErr := rotateLog(path, workerLogMaxBytes); rotateErr != nil {
		fmt.Fprintf(stderr, "lit: %s rotation failed (%v); the log keeps growing past its cap\n", logName, rotateErr)
	}
	log, logErr := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if logErr == nil {
		return log, nil
	}
	fmt.Fprintf(stderr, "lit: %s unavailable (%v); background worker output will be discarded\n", logName, logErr)
	discard, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		return nil, fmt.Errorf("open %s for the worker's output, its log being unavailable: %w", os.DevNull, err)
	}
	return discard, nil
}

// mirrorEnv builds the detached mirror's environment: the parent's environment
// with every automation-trace variable stripped, then the mirror's own trigger
// and reason set. The mirror has no reader for a trace-ref file, so it carries
// none — it records traces by trigger alone.
func mirrorEnv(parent environ.Env) environ.Env {
	return workerEnv(parent,
		[]string{automationTriggerEnvVar, automationReasonEnvVar, automationTraceRefFileEnvVar},
		automationTriggerEnvVar+"=on-change",
		automationReasonEnvVar+"=on-change cadence mirrored after a mutating command",
	)
}

// workerEnv is the parent's environment with the named variables removed and
// set appended. Every detached worker strips LNKS_AUTOMATION_TRACE_REF_FILE:
// it points at a file the parent's caller reads to learn which trace the
// command recorded, and a worker that inherited it would overwrite that file
// with its own trace path after the command has returned.
// [LAW:one-source-of-truth]
func workerEnv(parent environ.Env, strip []string, set ...string) environ.Env {
	return parent.Without(strip...).With(set...)
}

// backgroundMirrorLeaf is the detached worker. It runs as its own process after
// the spawning command has returned, so it establishes the engine-release
// invariant first (wait-for-parent), then runs single-flight push cycles until
// no mirror-pending claim remains. [LAW:no-ambient-temporal-coupling]
//
// The cycle loop is what makes losing the single-flight race safe to treat as a
// silent exit: the loser's spawner claimed the mirror-pending marker, and the
// current lock holder is obligated to re-check that marker AFTER releasing — a
// claim it cannot have covered (stamped while its engine was open, or after)
// triggers another full cycle on a fresh engine, whose open then postdates the
// claimant's commit. Custody of the marker passes from holder to holder at the
// lock, never resting on timing. Losing therefore never strands a claim, and
// the loser still exits without opening a store, writing a trace, or creating a
// file — the quiescence property test cleanups rely on.
func backgroundMirrorLeaf() bareLeaf {
	return detachedWorkerLeaf(backgroundMirrorSubcommand, "PID of the spawning command; the mirror waits for it to exit", func(ctx context.Context, inv Invocation, built workerWorkspace, from spawner) error {
		ws := built.info()
		handed := built.launcher()
		owner := ownerOn(handed)
		// A live mirror IS the coverage the claim protocol counts on, and its
		// liveness is proven by the kernel: hold the beacon shared from entry —
		// before the parent-exit wait, so mutations claiming during that wait read
		// this mirror as alive — until the process ends, when the kernel releases
		// it on any death mode. A mirror that cannot take the hold must not run:
		// its work would be invisible to every claimant's probe, so each would
		// spawn a redundant sibling anyway. [LAW:no-ambient-temporal-coupling]
		// stopAnswering is the idempotent release the dying paths run BEFORE their
		// completion effects (see the helpers); a no-op until the hold exists.
		stopAnswering := func() {}
		releaseBeacon, beaconErr := store.HoldMirrorBeacon(ctx, inv.Stderr, inv.Env.Deadlines(), ws.DatabasePath)
		if beaconErr != nil {
			if ctx.Err() != nil {
				return teardownMirror(inv.Stderr, inv.Env, ws, ctx.Err(), stopAnswering)
			}
			completeMirrorWithoutAttempt(ctx, inv.Stderr, inv.Env, ws, owner, fmt.Errorf("hold mirror liveness beacon: %w", beaconErr), stopAnswering)
			return nil
		}
		var stopOnce sync.Once
		stopAnswering = func() {
			stopOnce.Do(func() {
				// A failed release matters on the stop-before-effects path: the
				// dying mirror keeps reading as a live answerer through the
				// completion effects (the owner-notify hook's cap included) until
				// process exit finally drops the hold. Loud, not fatal — the
				// kernel's on-exit release remains the backstop.
				// [LAW:no-silent-failure]
				if relErr := releaseBeacon(); relErr != nil {
					fmt.Fprintf(inv.Stderr, "lit: mirror beacon not released (%v); concurrent claims may read this dying mirror as live until process exit\n", relErr)
				}
			})
		}
		defer stopAnswering()

		// Wait for the spawning command's embedded engine to be released. Opening
		// a second engine on the same path while the first is live collides on
		// Dolt's online garbage collection. If the parent outlives the timeout, the
		// precondition is unmet — abort rather than race a live engine. A wait cut
		// short by teardown is not that failure: it ends as a teardown, below.
		// [LAW:no-ambient-temporal-coupling]
		if parentWait := workerParentWait(inv.Env.Deadlines()); !from.awaitExit(ctx, os.Getppid, parentWait, workerParentPollDelay) {
			if ctx.Err() != nil {
				return teardownMirror(inv.Stderr, inv.Env, ws, ctx.Err(), stopAnswering)
			}
			completeMirrorWithoutAttempt(ctx, inv.Stderr, inv.Env, ws, owner, fmt.Errorf(
				"spawning command (%s) still running after %s; skipping mirror to avoid racing its engine",
				from, parentWait), stopAnswering)
			return nil
		}
		// A workspace that could not be built ends like the mirror's other
		// pre-attempt deaths, once the parent has exited, so no push outcome is
		// written while the spawning command may still be writing its own.
		// [LAW:no-ambient-temporal-coupling]
		// Its page reads the config in force of its own store, peeked, since
		// nothing was handed; before the spawner exited that store was the
		// spawner's to hold.
		if failed, ok := built.(failedWorker); ok {
			completeMirrorWithoutAttempt(ctx, inv.Stderr, inv.Env, ws, ownerOn(peekConfig(ctx, inv, ws)), failed.err, stopAnswering)
			return nil
		}

		// The loop ends on exactly six paths, each a return below: teardown
		// (ctx done), a sync-push lock that cannot be read, a lost
		// single-flight race, a cycle that never reached its attempt, a
		// re-check that cannot give a verdict, and a re-check that finds no
		// claim landed after the cycle began. One path does not end it: a
		// claim that did land runs another whole cycle.
		for {
			// Teardown owns the loop's lifetime: once the context is done (the
			// SIGTERM grace window), starting another engine cycle would fight the
			// shutdown for its last seconds. [LAW:no-ambient-temporal-coupling]
			if ctx.Err() != nil {
				return teardownMirror(inv.Stderr, inv.Env, ws, ctx.Err(), stopAnswering)
			}
			release, acquired, err := store.TryAcquireSyncPushLock(ws.DatabasePath)
			if err != nil {
				completeMirrorWithoutAttempt(ctx, inv.Stderr, inv.Env, ws, owner, fmt.Errorf("acquire sync-push lock: %w", err), stopAnswering)
				return nil
			}
			if !acquired {
				// Lost the single-flight race: the holder's post-release re-check
				// below now owns any claim this mirror was spawned for. Exit with
				// no store open, no trace, no file — see the function comment.
				return nil
			}
			// The cycle-start instant is the re-check's ordering witness: any
			// marker older than it existed before this cycle's entry-clear ran,
			// so its survival means the clear is failing, not that a claim landed.
			cycleStart := time.Now()
			// A cycle is a unit of work of its own, so it reads git's remote
			// configuration afresh: a remote added while this worker kept
			// cycling is pushed to by the next cycle, not the worker's next life.
			// Replaced on the worker's one Info, so the cycle and everything after
			// it read the same remotes. [LAW:one-source-of-truth]
			ws.Remotes = ws.Remotes.Reread()
			attempted := mirrorCycle(ctx, inv, ws, handed, stopAnswering)
			// Released only after the cycle's engine has closed (mirrorCycle's
			// deferred Close), so the lock brackets the whole session. The kernel
			// drops the flock on process exit, so an unlock error cannot strand
			// the lock; surfacing it would only add noise to a detached worker.
			_ = release()
			if !attempted {
				// The failure was already completed through the push-outcome seam;
				// looping again would hot-spin on the same broken precondition.
				// Any surviving claim ages into crash recovery.
				return nil
			}
			again, recheckErr := recheckMirrorPending(ws, cycleStart)
			if recheckErr != nil {
				// A re-check that cannot give a truthful verdict (unreadable
				// marker, or a marker this cycle's own clear failed to remove) is
				// terminal, loudly: cycling on it would push forever against a
				// marker that never goes away. [LAW:no-silent-failure]
				recordMirrorTraceError(inv.Stderr, inv.Env, ws, "recheck", recheckErr)
				return nil
			}
			if !again {
				return nil
			}
			// A claim landed after this cycle began, so its claimant's commit may
			// postdate this cycle's HEAD read (its commit preceded this cycle's
			// open only if its command's session did — a claim alone cannot prove
			// that). Run another cycle on a fresh engine: its open postdates the
			// claimant's closed session, which is the proof. An extra cycle for a
			// claim that WAS already covered is an up-to-date push — cheap, and
			// always on the correct side. [LAW:dataflow-not-control-flow] every
			// cycle runs the same path; the marker is what decides between this
			// path and the re-check's ending above.
		}
	})
}

// teardownMirror is the ending for a mirror dismantled by its own context (the
// SIGTERM grace window) rather than by a failure: it releases the claim so the
// NEXT mutation re-claims and re-spawns immediately without even needing its
// beacon probe, traces the ending for the audit log, and deliberately
// writes NO push-outcome record — the teardown attempted nothing, so the last
// COMPLETED attempt's record (possibly a healthy "pushed" from this very
// process's previous cycle) remains the truthful answer to "where do things
// stand". [FRAMING:representation] Recording the teardown as an outcome would
// overwrite that answer with a non-event.
//
// stopAnswering runs FIRST: a mirror being dismantled will never push, so it
// must stop reading as an answerer before any teardown effect — the same
// ordering contract completeMirrorWithoutAttempt enforces.
func teardownMirror(stderr io.Writer, env environ.Env, ws workspace.Info, cause error, stopAnswering func()) error {
	stopAnswering()
	clearMirrorPending(stderr, ws)
	recordMirrorTraceError(stderr, env, ws, "teardown", cause)
	return nil
}

// mirrorCloneDirName is the directory under the workspace storage dir that
// holds the mirror's clone of the Dolt directory while a cycle pushes from it:
// <StorageDir>/mirror-clone/<cycle-stamp>/dolt, with the clone's own lock files
// beside it in <cycle-stamp>/. One cycle stamp per cycle, never reused, so a
// handle a dolt-internal load left open on a previous cycle's tree can never
// be mistaken for this cycle's. [LAW:one-source-of-truth] One naming
// convention; the sweep and the take both read it from here.
const mirrorCloneDirName = "mirror-clone"

// mirrorCloneBase is the parent of every cycle's clone.
func mirrorCloneBase(ws workspace.Info) string {
	return filepath.Join(ws.StorageDir, mirrorCloneDirName)
}

// mirrorClone is one cycle's clone of the live store: the tree the push runs
// from. It is minted only by takeMirrorClone, which is what makes holding one
// the proof that the clone was taken under the live store's locks and the
// mirror-pending marker cleared inside that hold — the custody precondition
// performSyncPush states. [LAW:parse-dont-validate]
type mirrorClone struct {
	liveClone
}

// liveClone is a clone of the live store taken under the live store's locks by
// cloneLiveStore: the tree a network operation runs from so that the live
// store is not held across the network. The mirror pushes from one and the
// automatic receive fetches into one.
type liveClone struct {
	// dir is the clone's directory: the clone's dolt root and the lock files
	// its own engine mints live under it, and removing it removes them all.
	dir string
	// databasePath is the cloned dolt root, an engine-openable store.
	databasePath string
	// taken is the clone as it was taken, read before any session opened on
	// it: what a landing of its fetch requires the live store to still hold
	// (store.LandFetchedHead).
	taken store.TakenClone
	// mirrorRoot is where the clone's git mirror base lives
	// (store.MirrorBase), outside dir.
	mirrorRoot string
}

// remove discards the clone: its tree and its git mirror base, together, so
// no mirror outlives the clone that made it. [LAW:single-enforcer] every
// ending of a clone removes it here.
func (c liveClone) remove() error {
	return errors.Join(store.RemoveCloneMirrors(c.mirrorRoot, c.databasePath), os.RemoveAll(c.dir))
}

// cloneLiveStore sweeps base, then clones the live store into a fresh
// directory under it, holding exactly what a file-by-file copy of the Dolt
// directory needs (withDoltDirectoryHeld: workspace shared, Dolt's journal
// lock, commit lock) and running underHold inside that same hold after the
// copy. The caller must hold the single-flight lock that owns base: that lock
// is what proves any tree already under base belongs to a holder that died,
// and so what makes the sweep safe.
//
// The copy runs under the run's mirror hold (env's deadline.Deadlines), and
// only the copy: the lock waits before it are bounded by their own retry budgets and
// are waiting, not holding. The take's account of its hold (cloneHold) comes
// back whether the take succeeded or not; the wording of a cut is the
// caller's. A failed take returns the zero liveClone: there is no clone.
// [LAW:single-enforcer] one take, whoever clones.
//
// Once the hold is released the clone is read as taken (store.ReadTakenClone),
// before anything runs on it; a clone that will not open for that read fails
// the take, since the session the caller opens on it next would not open
// either.
func cloneLiveStore(ctx context.Context, stderr io.Writer, env environ.Env, ws workspace.Info, base string, underHold func()) (clone liveClone, hold cloneHold, err error) {
	mirrorRoot, err := store.MirrorRootOf(env)
	if err != nil {
		return liveClone{}, cloneHold{}, err
	}
	// A dead holder's clone keeps its git mirror base outside base, so the
	// base goes first, by the same sweep, on the same schedule.
	if err := store.SweepMirrorBasesUnder(mirrorRoot, base); err != nil {
		return liveClone{}, cloneHold{}, fmt.Errorf("collect a dead holder's clone mirrors under %s: %w", base, err)
	}
	if err := os.RemoveAll(base); err != nil {
		return liveClone{}, cloneHold{}, fmt.Errorf("collect a dead holder's clone under %s: %w", base, err)
	}
	dir := filepath.Join(base, strconv.FormatInt(time.Now().UnixNano(), 10))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return liveClone{}, cloneHold{}, fmt.Errorf("create clone dir: %w", err)
	}
	clone = liveClone{dir: dir, databasePath: filepath.Join(dir, "dolt"), mirrorRoot: mirrorRoot}
	var holdStart time.Time
	err = withDoltDirectoryHeld(ctx, stderr, env.Deadlines(), ws, func() error {
		holdStart = time.Now()
		holdCtx, cancel := context.WithTimeout(ctx, env.Deadlines().MirrorHold())
		defer cancel()
		if err := dbsnapshot.CloneTree(holdCtx, ws.DatabasePath, clone.databasePath); err != nil {
			hold.cut = holdCtx.Err() != nil && ctx.Err() == nil
			return fmt.Errorf("clone the store: %w", err)
		}
		if err := store.SeedCloneMirrors(holdCtx, mirrorRoot, ws.DatabasePath, clone.databasePath); err != nil {
			hold.cut = holdCtx.Err() != nil && ctx.Err() == nil
			return fmt.Errorf("clone the store: %w", err)
		}
		underHold()
		return nil
	})
	if !holdStart.IsZero() {
		hold.held = time.Since(holdStart)
	}
	if err == nil {
		clone.taken, err = store.ReadTakenClone(ctx, clone.databasePath)
	}
	if err != nil {
		// A failed take leaves nothing for the caller to remove. A removal
		// that fails here travels with the failure — the next take's sweep
		// collects the tree, but a sweep that keeps failing the same way
		// would otherwise fill the disk with no trail. [LAW:no-silent-failure]
		if rmErr := clone.remove(); rmErr != nil {
			err = errors.Join(err, fmt.Errorf("remove the failed take's clone %s: %w", dir, rmErr))
		}
		// The hold's cost travels with the failure: a cut hold reported as
		// hold=0s is the one reading a cut's explanation tells the operator
		// to consult, erased. [LAW:no-silent-failure]
		return liveClone{}, hold, err
	}
	return clone, cloneHold{held: hold.held}, nil
}

// cloneHold is a take's account of its hold on the live store, kept whether
// the take succeeded or not.
type cloneHold struct {
	// held is how long the live store was held for the take: from the last
	// lock acquired to the first released, measured inside the hold.
	held time.Duration
	// cut says the hold budget, not the work, ended a take that failed.
	cut bool
}

// takeMirrorClone takes this cycle's clone of the live store under exactly
// the holds a file-by-file copy of the Dolt directory needs (withDoltDirectoryHeld:
// workspace shared, Dolt's journal lock, commit lock), clears the
// mirror-pending marker inside that same hold, and releases everything before
// returning. The live store is held for the clone and nothing else — the
// network round trip runs from the clone with none of them held.
//
// The clear is inside the hold on purpose. Every commit lands through a write
// engine, and a write engine holds Dolt's journal lock for its lifetime, so
// no commit can land between the clone and the clear: a claim stamped before
// the clear belongs to a commit the clone holds (its command's session
// closed before this hold was taken), and a claim stamped after it survives
// for the caller's post-release re-check, which runs another cycle for it.
// Clearing after the release would open a window in which a commit lands,
// claims, and has its claim erased by a clone that does not hold it — the
// stranded tail.
// [LAW:no-ambient-temporal-coupling]
//
// Residue first: the caller holds the single-flight sync-push lock, so any
// tree under the clone base belongs to a mirror that died holding it (a
// SIGKILL, power loss — every code-running ending removes its own clone), and
// the kernel-proven exclusivity of that lock is what makes the sweep safe.
// The take is the one point every cycle reaches before new disk is consumed,
// which is why collection lives here and not on some later path a crash can
// skip. [LAW:no-ambient-temporal-coupling]
//
// The clone itself runs under the run's mirror hold, and only the clone:
// the lock waits before it are bounded by their own retry budgets and are
// waiting, not holding. A clone still running at the deadline is not a slow
// copy, it is a stalled one, and the cut is reported as such through the
// could-not-attempt seam — the hold explanation names the step so the reader
// does not go looking for a network fault. held is how long the take held the
// live store, whether it succeeded or not.
func takeMirrorClone(ctx context.Context, stderr io.Writer, env environ.Env, ws workspace.Info) (clone mirrorClone, held time.Duration, err error) {
	taken, hold, err := cloneLiveStore(ctx, stderr, env, ws, mirrorCloneBase(ws), func() { clearMirrorPending(stderr, ws) })
	if err != nil {
		err = fmt.Errorf("take the push's clone: %w", err)
		if hold.cut {
			err = fmt.Errorf("%w: %w", holdBudgetCutExplanation("cloning the store", env.Deadlines()), err)
		}
		return mirrorClone{}, hold.held, err
	}
	return mirrorClone{taken}, hold.held, nil
}

// remove discards the cycle's clone. Loud on the log, never fatal: the push
// this clone served has already completed and been recorded (or the clone
// never served one), and a tree left behind is collected by the next cycle's
// sweep. [LAW:no-silent-failure]
func (c mirrorClone) remove(log io.Writer) {
	if err := c.liveClone.remove(); err != nil {
		fmt.Fprintf(log, "%s mirror clone not removed (%v); the next cycle's sweep collects it\n", time.Now().UTC().Format(time.RFC3339), err)
	}
}

// pushedHead is what a landed push established at the peer, read from the
// clone that pushed: the remote-tracking ref the live store must now carry.
// The zero value means no push landed this cycle, so there is nothing to
// record. [LAW:types-are-the-program]
type pushedHead struct {
	remote storage.RemoteName
	branch string
	head   string
	// proven is what the push proved it left the remote advertising, recorded
	// on the live store with the head; zero when it proved nothing.
	proven remoteAdvertisement
	// followedReRoot says the clone followed a re-root of the remote, a
	// peer's before the push or its own history bound's after it, so the
	// live store must follow the same re-root to reach where the clone is.
	followedReRoot bool
	// reRoot is how far the clone's history bound got its re-root toward the
	// remote after the push (SyncPushResult.Bound.Publication): published or
	// possibly so, the remote may carry it in head's place.
	reRoot storage.ReRootPublication
	// pruned is every tracking ref the clone's fetches pruned, for the
	// receive that lands a re-rooted push (receivePushedReRoot) to carry
	// over. RecordPushedHead moves the sync ref alone, so after any other push
	// the next receive's own fetch prunes the live store.
	pruned []storage.PrunedRef
}

// landed reports whether a push landed and its head is known.
func (p pushedHead) landed() bool { return p.head != "" }

// liveStoreStep is how the live store learns where a mirror cycle left the
// remote. [LAW:types-are-the-program] the cycle's facts decide it once,
// and mirrorCycle runs what it names.
type liveStoreStep int

const (
	// liveStoreWaits leaves it to the next receive, which fetches.
	liveStoreWaits liveStoreStep = iota
	// liveStoreReceives lands the clone's fetch and follows its re-root.
	liveStoreReceives
	// liveStoreRecords records the pushed head on the live store.
	liveStoreRecords
)

// String is the step's name on the event.
func (s liveStoreStep) String() string {
	switch s {
	case liveStoreWaits:
		return "wait"
	case liveStoreReceives:
		return "receive"
	case liveStoreRecords:
		return "record"
	default:
		panic(fmt.Sprintf("liveStoreStep: unknown step %d", int(s)))
	}
}

// liveStoreStep is the step for p: nothing landed waits; a clone that
// followed a re-root is received, since the live store holds none of the
// rewritten commits; a push whose bound published its re-root, or may have,
// with the clone not following, waits, since the remote may no longer carry
// its head; a landed push whose bound's re-root never reached the remote, or
// that the remote does not carry, records its head.
func (p pushedHead) liveStoreStep() liveStoreStep {
	switch {
	case !p.landed():
		return liveStoreWaits
	case p.followedReRoot:
		return liveStoreReceives
	}
	switch p.reRoot {
	case storage.ReRootPublished, storage.ReRootPossiblyPublished:
		return liveStoreWaits
	case storage.ReRootNotPushed, storage.ReRootNotCarried:
		return liveStoreRecords
	default:
		panic(fmt.Sprintf("liveStoreStep: unknown re-root publication %d", int(p.reRoot)))
	}
}

// mirrorCycle is one full cycle of the mirror: take the clone under the live
// store's locks and release them, push from the clone under the push
// deadline, record the pushed head on the live store, discard the clone. It
// reports whether the push attempt was reached; false means the failure was
// already completed through the push-outcome seam and the caller must stop
// rather than loop on a broken precondition.
//
// The push — performSyncPush clears nothing here (the take already did, see
// takeMirrorClone) and completes the attempt's outcome record on every path —
// runs under the run's push deadline, started on the run's timer
// (Invocation.PushDeadline). Nothing on the live store waits on it,
// but the mirror process holds the single-flight lock for its whole run and
// every mirror spawned meanwhile loses that race and exits, so a transport
// that stalls would stop pushes for as long as it cared to. The deadline
// bounds the clone session's open and its push alike: each statement runs on
// the ctx it is called with, so the push's deadline reaches the engine's git
// subprocesses (TestMirrorPushHoldsNothingOnTheLiveStore cuts a wedged
// `git push` this way). Completion effects (the outcome marker, the
// owner-notify hook) run under the parent ctx: a cut push needs them most at
// exactly the moment its own deadline has expired.
// [LAW:no-ambient-temporal-coupling]
//
// log receives one line at cycle start, one per hold on the live store as it
// is released (`hold released step=clone|record elapsed=`), and one at cycle
// end carrying every phase's cost — the detached worker's stdout is
// mirror.log, and those lines are the durable record that the contract
// "every hold under one second" is checked against in the field. push= is
// the clone session end to end — the open and the push, which the push
// deadline bounds, and the close after them, which it does not — so a cut
// reads against it directly; open= is the open's share of it, so a push=
// that grew is attributable to the open or to the network from the log
// alone. [LAW:nothing-unseen] A landed push's history bound runs inside
// push= too, under its own deadline; its share is history_bound.elapsed_ms.
// Only a cycle that holds the single-flight lock writes: a mirror that loses
// the race stays silent, as the quiescence property requires.
func mirrorCycle(ctx context.Context, inv Invocation, ws workspace.Info, handed configRead, stopAnswering func()) (attempted bool) {
	stderr, env, log := inv.Stderr, inv.Env, inv.Stdout
	owner := ownerOn(handed)
	deadlines := env.Deadlines()
	start := time.Now()
	fmt.Fprintf(log, "%s mirror cycle start (hold budget %s, push deadline %s)\n", start.UTC().Format(time.RFC3339), deadlines.MirrorHold(), deadlines.MirrorPush())
	clone, held, err := takeMirrorClone(ctx, stderr, env, ws)
	if err != nil {
		completeMirrorWithoutAttempt(ctx, stderr, env, ws, owner, err, stopAnswering)
		fmt.Fprintf(log, "%s mirror cycle end attempted=false push_deadline_cut=false hold=%s elapsed=%s\n",
			time.Now().UTC().Format(time.RFC3339), held.Round(time.Millisecond), time.Since(start).Round(time.Millisecond))
		return false
	}
	defer clone.remove(log)
	fmt.Fprintf(log, "%s mirror hold released step=clone elapsed=%s\n", time.Now().UTC().Format(time.RFC3339), held.Round(time.Millisecond))

	span := pushSpan{start: time.Now()}
	pushCtx, cancel := inv.PushDeadline.Start(ctx, deadlines.MirrorPush())
	defer cancel()
	// ending is the error the attempt ended on, every step's verdict on the
	// push deadline already taken inside it where that step returned. A push
	// that dies of ITS OWN deadline (not the process's teardown) names the
	// deadline in every record of it, so the next hung-remote episode is
	// attributable. [LAW:no-silent-failure] [LAW:single-enforcer]
	var ending error
	var landed pushedHead
	attempted = func() bool {
		session, closeStore, err := openSyncSessionAt(pushCtx, inv, clone.databasePath, ws.WorkspaceID)
		span.opened = time.Now()
		if err != nil {
			ending = cutByPushDeadline(pushCtx, ctx, deadlines, fmt.Errorf("open sync store on the clone: %w", err))
			completeMirrorWithoutAttempt(ctx, stderr, env, ws, owner, ending, stopAnswering)
			return false
		}
		defer func() {
			if closeErr := closeStore(); closeErr != nil {
				closeErr = fmt.Errorf("close sync store on the clone: %w", closeErr)
				// The push may already have its own trace; the session's failed
				// close is a separate ending that must also be visible.
				// [LAW:no-silent-failure]
				recordMirrorTraceError(stderr, env, ws, "close", closeErr)
			}
		}()
		landed, ending = mirrorOnce(pushCtx, ctx, stderr, env, session, ws)
		return true
	}()
	span.closed = time.Now()

	record, recordHeld := liveStoreLearns(ctx, inv, ws, clone.liveClone, landed, handed)
	fmt.Fprintf(log, "%s mirror cycle end attempted=%t push_deadline_cut=%t hold=%s record=%s ref=%s open=%s push=%s elapsed=%s\n",
		time.Now().UTC().Format(time.RFC3339), attempted, pushDeadlineCutOf(ending),
		held.Round(time.Millisecond), recordHeld.Round(time.Millisecond), record, span.open().Round(time.Millisecond), span.push().Round(time.Millisecond), time.Since(start).Round(time.Millisecond))
	return attempted
}

// pushSpan is when a mirror cycle's clone session began opening, finished
// opening, and closed. The cycle-end line's open= and push= are both read
// from its one start, so the open is a share of the push however fast either
// ran. [LAW:types-are-the-program]
type pushSpan struct{ start, opened, closed time.Time }

// open is the clone session's open: open= on the cycle-end line.
func (s pushSpan) open() time.Duration { return s.opened.Sub(s.start) }

// push is the clone session end to end, its open, push and close: push= on
// the cycle-end line.
func (s pushSpan) push() time.Duration { return s.closed.Sub(s.start) }

// liveStoreLearns runs the live-store step a cycle's facts chose
// (pushedHead.liveStoreStep) and puts the step, and how it ended, on the
// event: one value per cycle, since a mirror invocation can run several.
// [LAW:nothing-unseen] It returns the pushed head it recorded and how long
// the record held the live store, both zero unless the step records.
//
// A push of a re-root the clone followed is received on the live store
// rather than recorded: the live store holds none of the rewritten commits,
// so it lands the clone's fetch and follows the same re-root, which arrives
// at the hashes the clone pushed. [LAW:one-source-of-truth] the tracking ref
// still says where the remote is, through the receive's own landing.
func liveStoreLearns(ctx context.Context, inv Invocation, ws workspace.Info, clone liveClone, landed pushedHead, handed configRead) (record store.PushedHeadRecord, recordHeld time.Duration) {
	stderr, env, log := inv.Stderr, inv.Env, inv.Stdout
	step := landed.liveStoreStep()
	var stepErr error
	switch step {
	case liveStoreReceives:
		stepErr = receivePushedReRoot(ctx, inv, ws, clone, landed, handed)
		fmt.Fprintf(log, "%s mirror step=receive_reroot received=%t err=%v\n", time.Now().UTC().Format(time.RFC3339), stepErr == nil, stepErr)
	case liveStoreRecords:
		recordStart := time.Now()
		var recordErr error
		record, recordErr = store.RecordPushedHead(ctx, stderr, env.Deadlines(), ws.DatabasePath, landed.remote, landed.branch, landed.head, landed.proven.record())
		recordHeld = time.Since(recordStart)
		if recordErr != nil {
			// The push landed and its outcome stands; what failed is the
			// live store's bookkeeping of it, which the next fetch repairs.
			// Loud in the trail, never a re-coloring of the push. A cut is
			// named as the budget's doing, through the one wording the clone
			// step uses. [LAW:no-silent-failure] [LAW:one-source-of-truth]
			if errors.Is(recordErr, store.ErrHoldCut) {
				recordErr = fmt.Errorf("%w: %w", holdBudgetCutExplanation("recording the pushed head", env.Deadlines()), recordErr)
			}
			// Which write failed decides the consequence: the tracking ref's
			// (freshness reads are wrong until the next fetch) or only the
			// received-refs record's (the next receive fetches), which says so
			// in its own error.
			if errors.Is(recordErr, store.ErrReceivedRefsNotRecorded) {
				stepErr = fmt.Errorf("record the push on the live store: %w", recordErr)
			} else {
				stepErr = fmt.Errorf("record the pushed head on the live store (freshness reads say \"not pushed\" until the next fetch): %w", recordErr)
			}
			recordMirrorTraceError(stderr, env, ws, "record", stepErr)
		}
		fmt.Fprintf(log, "%s mirror hold released step=record elapsed=%s ref=%s\n", time.Now().UTC().Format(time.RFC3339), recordHeld.Round(time.Millisecond), record)
	}
	telemetry.Append(ctx, "mirror.live_store_steps", map[string]any{
		"mirror.live_store_step":  step.String(),
		"mirror.live_store_error": telemetry.ErrorText(stepErr),
	})
	return record, recordHeld
}

// receivePushedReRoot brings the live store to a push its clone made after
// following a re-root of the remote: the clone's fetch is landed and settled
// on the live store exactly as the automatic receive does it
// (performSyncReceive), and the settle follows the re-root the clone followed.
// What it established is surfaced through the receive's one contract, and
// where it stopped — the landing, the open, the remotes, the settle or the
// reconcile (outcome.err, already traced by performSyncReceive) — is returned,
// for the mirror's log. It does not hold the receive lock, so it reads the run
// of post-fetch stops and leaves writing it to the automatic receive, which
// fetches past the head this push moved and counts its own stop
// (leaveUnsettledRun). The landing holds under the receive's own deadline.
func receivePushedReRoot(ctx context.Context, inv Invocation, ws workspace.Info, clone liveClone, landed pushedHead, handed configRead) error {
	stderr, env := inv.Stderr, inv.Env
	target := syncTarget{remote: landed.remote, branch: landed.branch, skip: syncTargetReady}
	outcome, closeLive := performSyncReceive(ctx, inv, ws, clone, receiveFetch{target: target, pruned: landed.pruned}, leaveUnsettledRun(ws.DatabasePath), handed)
	if err := closeLive(); err != nil {
		fmt.Fprintf(stderr, "lit: on-change mirror: live store not closed cleanly after receiving its re-rooted push: %v\n", err)
	}
	if outcome.traceErr != nil {
		fmt.Fprintf(stderr, "lit: on-change mirror: receive trace not recorded: %v\n", outcome.traceErr)
	}
	surfaceReceiveOutcome(ctx, stderr, env, ws, outcome, time.Now())
	if outcome.err != nil {
		return fmt.Errorf("receive the re-rooted push on the live store: stopped at %s: %w", outcome.stopped, outcome.err)
	}
	return nil
}

// holdBudgetCutExplanation is the one wording of "the holder cut itself
// loose": the fact that explains a hold killed by the hold budget, for either
// hold the mirror takes on the live store — step names which ("cloning the
// store", "recording the pushed head"). It refuses to name a cause beyond
// what the deadline established — the hold ran past twice the slowest healthy
// one ever measured — and names the evidence that separates a stalled disk
// from an undersized budget; the run's mirror hold is the one that cut it.
// [LAW:one-source-of-truth] [FRAMING:representation]
func holdBudgetCutExplanation(step string, deadlines deadline.Deadlines) error {
	return fmt.Errorf(
		"mirror hold exceeded its %s budget %s — a deadline, not a diagnosis: check %s before blaming the disk. Its hold= and record= values say which: holds clustered just under the budget mean the budget is sized under this store's real cost; one hold far past it means the work stopped making progress. The live store is released as the cut unwinds, and the next mutation's mirror retries",
		deadlines.MirrorHold(), step, mirrorLogName)
}

// pushDeadlineCut is an attempt's ending error once the push deadline is
// known to have cut it: the verdict and its explanation are one value, so no
// record can name the deadline without the verdict or carry the verdict
// without naming it. It unwraps to the cause, so every classification of
// the ending (canceled, busy, diverged, remote schema ahead) still reads it.
// The explanation is rendered when the cut is taken, so it names the deadline
// that cut the attempt, not whatever the deadline reads when the error is.
// cutByPushDeadline is its one constructor. [LAW:types-are-the-program]
type pushDeadlineCut struct{ explanation, cause error }

func (c pushDeadlineCut) Error() string {
	return c.explanation.Error() + ": " + c.cause.Error()
}

func (c pushDeadlineCut) Unwrap() error { return c.cause }

// cutByPushDeadline takes an attempt's one verdict on whether its push
// deadline cut it, at the moment a step that deadline bounds returns on err:
// the operation lifetime (ctx) has ended while the completion lifetime has
// not. Foreground callers pass one lifetime twice, so it never holds for
// them. Every later reader — the log line, the trace, the outcome record —
// reads the verdict off the error with pushDeadlineCutOf, never off a clock,
// whose reading would drift with whatever ran after the step. A cut names
// the push deadline of the deadlines ctx runs under.
// [LAW:single-enforcer]
func cutByPushDeadline(ctx, completionCtx context.Context, deadlines deadline.Deadlines, err error) error {
	if err == nil || ctx.Err() == nil || completionCtx.Err() != nil {
		return err
	}
	return pushDeadlineCut{explanation: pushDeadlineCutExplanation(deadlines.MirrorPush()), cause: err}
}

// pushDeadlineCutOf reads the verdict cutByPushDeadline took for the
// attempt err ended it.
func pushDeadlineCutOf(err error) bool {
	var cut pushDeadlineCut
	return errors.As(err, &cut)
}

// pushDeadlineCutExplanation is the one wording of "the push cut itself
// loose": the fact that explains a raw transport error killed by the push
// deadline. pushDeadlineCut says it through this function, so the durable
// trail names the deadline identically wherever the cut landed.
// [LAW:one-source-of-truth]
//
// It refuses to name a cause, and that refusal is the point. A deadline knows
// only that the work ran long. Naming a cause such as "a hung or slow remote
// transport" would be a diagnosis nothing had observed, and it reads as
// environmental and transient — something to retry past rather than a defect to
// file. The text names what the deadline actually established, names every
// cause that lands here — an undersized deadline, a stalled transport, a
// stalled open of the clone (the open runs under the same deadline) — and
// points at the evidence that separates them.
// [FRAMING:representation] a message that asserts more than its signal carries
// is a map of a territory nobody visited.
//
// Order matters as much as content: the FAILING banner prints this through
// oneLineReason, which keeps the first line and caps it at 160 runes, so the
// honest framing has to arrive before the truncation rather than after it —
// and with enough margin that a reworded lead or a deadline that formats
// longer (a value in minutes renders as "1h40m0s", not "40s") cannot push it
// over. TestDeadlineCutFramingSurvivesTheBanner pins that, because a margin
// nobody measures is how an invariant asserted in a comment stops being one.
func pushDeadlineCutExplanation(deadline time.Duration) error {
	return fmt.Errorf(
		"mirror push exceeded its %s deadline — a deadline, not a diagnosis: check %s's push= values before blaming the remote. Pushes clustered just under the deadline mean it is sized under this workspace's real push cost; one push far past it means the transport stopped answering, or the clone's open did when open= carries the time. Nothing on the live store waits on the push, and the next mutation's mirror retries it",
		deadline, mirrorLogName)
}

// mirrorOnce runs the one shared push path from the clone's session, without
// compaction, and reports the head a landed push established, or the error
// the attempt ended on — recorded already, its push-deadline verdict taken
// inside it — when it landed nothing; a skip ends on neither. It is a single
// path with no freshness branch: [LAW:dataflow-not-control-flow] the skip
// decisions (no remote, empty remote) already live in performSyncPush, and an
// up-to-date push is a cheap no-op, so the mirror does not pre-decide whether
// to push. It never re-pushes in the same session, either: the clone is a
// frozen copy, so an in-session HEAD re-read can never see a newer commit —
// commits land on the live store, between cycles. Coalescing of a burst comes
// from dolt push sending the clone's HEAD (commits that landed before the
// clone was taken go out with it) funnelled through the single-flight lock; a
// commit that lands after the clone is a fresh mirror-pending claim, and the
// caller's post-release re-check answers it with another whole cycle. The
// unsynced window shrinks toward zero without ever blocking a mutation.
func mirrorOnce(ctx, completionCtx context.Context, stderr io.Writer, env environ.Env, session syncSession, ws workspace.Info) (pushedHead, error) {
	// The mirror pushes without compaction, from a clone: SyncPushFromClone,
	// never the compact-and-push variant the explicit command uses. The clone
	// variant is what makes a race with that explicit command safe — nothing
	// serializes the two, so the explicit push can land a later commit while
	// this one is in flight, and the rejection that follows is judged by
	// whether the remote carries the clone's head, not reported as a failure
	// over a remote that is fully up to date.
	outcome, err := performSyncPush(ctx, completionCtx, stderr, env, session, ws, "", syncPushCommand, false, false, session.syncer.SyncPushFromClone)
	if err != nil {
		// Could-not-attempt (reconcile/remote resolution): performSyncPush's
		// own deferred completion already recorded the outcome, but no trace,
		// so this is the event's one trace owner. [LAW:single-enforcer]
		recordMirrorTraceError(stderr, env, ws, "resolve", err)
		return pushedHead{}, err
	}
	// performSyncPush records its own trace (push-ok, push-failure, or skip). If
	// that trace write itself failed, surface it rather than drop it. [LAW:no-silent-failure]
	if outcome.traceErr != nil {
		fmt.Fprintf(stderr, "lit: on-change mirror trace not recorded: %v\n", outcome.traceErr)
	}
	// A schema refusal is NOT the "next push retries" case: none clears until
	// the binary changes, so surface the one sync-failure contract to stderr
	// instead of letting it read as a transient hiccup.
	// [LAW:single-enforcer] one adapter, one contract. Other pushErr (e.g. offline)
	// is already captured in the trace; the mutation is durable locally and the next
	// push retries, so the mirror stops cleanly either way.
	if failure, ok := schemaRefusalFailure(outcome.pushErr); ok {
		fmt.Fprintln(stderr, failure.blockString())
	}
	if outcome.skip != syncTargetReady || outcome.pushErr != nil {
		return pushedHead{}, outcome.pushErr
	}
	// The head the push reports is the clone's HEAD — the push is
	// HEAD:<branch> and the clone is frozen, so nothing moved it but a follow
	// of a re-root, a peer's or the one the clone's history bound published,
	// which followedReRoot reports. The live store learns it through
	// RecordPushedHead, or by receiving a re-rooted push.
	return pushedHead{remote: outcome.remote, branch: outcome.branch, head: outcome.head, proven: outcome.proven, followedReRoot: len(session.syncer.FollowedReRoots()) > 0, reRoot: outcome.reRoot, pruned: session.syncer.PrunedRefs()}, nil
}

// completeMirrorWithoutAttempt is the completion path for a mirror that died
// BEFORE reaching a push attempt (parent-wait timeout, sync-push-lock error,
// engine-open failure). These endings flow through the same completePushAttempt
// seam as an attempt that ran, so the push-outcome marker and the owner
// notification hear "the push layer could not even start" from the one record
// they already share — never a second representation of push health.
// [LAW:one-source-of-truth] The trace half stays: it is the ordered audit log,
// not the "where do things stand" marker. Always returns nil: the mutation is
// already durable, so the mirror is best-effort and never reports a non-zero
// exit.
//
// The dying mirror also stops answering on the beacon and releases the
// mirror-pending claim it was spawned to answer — both FIRST, before the
// completion effects, because the completion can run the owner-notify hook
// for up to its cap and every mutation landing in that window would
// otherwise read live coverage from a mirror already known dead: a beacon
// still held would make the probe truthfully answer "alive" about a process
// that will never push, and a claim still present would read as covered
// under it. Running both up front bounds that exposure to the inherent
// instants of the release and removal; the next mutation then re-claims and
// re-spawns at once. (The endings that run no code at all — SIGKILL, power
// loss — drop the beacon with the process instead, and the next claim's
// probe recovers the marker the moment it runs.) Racing a newer live claim
// errs toward the safe side: a claim removed early only makes some mutation
// spawn a redundant mirror, while a claim left behind would falsely read as
// coverage. [LAW:no-ambient-temporal-coupling] [LAW:single-enforcer] the
// stop-before-effects ordering lives here and in teardownMirror, not at the
// call sites, so every current and future pre-attempt death gets it by
// construction.
func completeMirrorWithoutAttempt(ctx context.Context, stderr io.Writer, env environ.Env, ws workspace.Info, owner ownerConfig, cause error, stopAnswering func()) {
	stopAnswering()
	clearMirrorPending(stderr, ws)
	completePushAttempt(ctx, stderr, env, ws, owner, syncPushOutcome{}, cause)
	recordMirrorTraceError(stderr, env, ws, "prepare", cause)
}

// recordMirrorTraceError writes a mirror failure to the shared automation
// trace so a detached mirror's ending is loud out-of-band rather than silent.
// [LAW:no-silent-failure] If the trace write itself fails, the error is not
// swallowed — it goes to stderr, the worker's only remaining channel
// (discarded when detached, visible when the hidden subcommand is run in the
// foreground for debugging). Traces only: the push-outcome completion either
// already ran inside performSyncPush (a failure after the attempt started) or
// is completeMirrorWithoutAttempt's job (a failure before it) — this function
// writing it too would double-complete one attempt.
func recordMirrorTraceError(stderr io.Writer, env environ.Env, ws workspace.Info, stage string, cause error) {
	if _, traceErr := maybeRecordAutomatedCommandTrace(
		env,
		ws,
		"lit sync push",
		"mirror Dolt data to the configured git remote",
		"error",
		cause.Error(),
		map[string]string{"stage": stage, "error": cause.Error()},
	); traceErr != nil {
		fmt.Fprintf(stderr,
			"lit: on-change mirror could not record failure trace (%v); original error: %v\n",
			traceErr, cause)
	}
	// recordSyncCommandTrace already sets Reason from cause; no metadata needed
	// to carry the same string a second time.
	recordSyncCommandTrace(stderr, env, ws, "lit sync push", "error", cause, map[string]string{"stage": stage})
}
