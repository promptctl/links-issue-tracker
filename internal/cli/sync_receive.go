package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/app"
	"github.com/promptctl/links-issue-tracker/internal/deadline"
	"github.com/promptctl/links-issue-tracker/internal/environ"
	"github.com/promptctl/links-issue-tracker/internal/merge"
	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/store"
	"github.com/promptctl/links-issue-tracker/internal/telemetry"
	"github.com/promptctl/links-issue-tracker/internal/workspace"
)

// receiveTraceCommand and receiveTraceSideEffect label every trace the
// automatic receive leaves, whatever it decided. [LAW:one-source-of-truth]
const (
	receiveTraceCommand    = "lit sync receive"
	receiveTraceSideEffect = "receive Dolt data from the configured git remote"
)

// The receive decisions that are the cli's own rather than a storage receive
// state: the question answered "unmoved" and no fetch ran, or the question
// could not be answered and the fetch ran regardless, or another worker held
// the receive. Every other decision is a syncTargetSkip, the
// storage.SyncReceiveState the fetch reached, or "error".
const (
	receiveDecisionRemoteUnmoved     = "remote_unmoved"
	receiveDecisionRemoteCheckFailed = "remote_check_failed"
	// receiveDecisionLockHeld: another receive worker holds the receive lock,
	// and it fetches what this one would have.
	receiveDecisionLockHeld = "receive_lock_held"
)

// backgroundReceiveSubcommand is the hidden top-level command
// scheduleReceive spawns: the automatic receive's detached worker. Like the
// mirror's, it never appears in help.
const backgroundReceiveSubcommand = "__receive-bg"

// ReceiveLogName is the receive worker's durable output sink: one start and
// one end line per receive, each naming the worker's pid — the pid a write
// refused while the receive holds the store names as the holder. Exported so
// the cmd/lit acceptance tests find the worker through the one canonical name.
// [LAW:one-source-of-truth]
const ReceiveLogName = "receive.log"

// receiveBlockPendingName holds the sync-failure block the last automatic
// receive reached and no command has printed yet. The receive runs detached,
// with no terminal of its own, so the block waits here for the next command
// on this checkout to print it (deliverPendingReceiveBlock). One slot: a later
// receive replaces an unprinted block with its own, current one.
const receiveBlockPendingName = "receive-block.pending"

func receiveBlockPendingPath(ws workspace.Info) string {
	return filepath.Join(ws.StorageDir, receiveBlockPendingName)
}

// scheduleReceive starts the automatic receive when one is due, and returns
// without waiting for it: the command's cost is a marker stat, a marker write,
// a local `git remote` read, the worker's handoff (handoffOf: the launcher's
// config in force and, with two or more remotes, the branch's upstream) and a
// process spawn, never a round trip to the remote. The remote check, the fetch it may lead to and the reconcile behind
// that all run in the detached worker (backgroundReceiveLeaf) once this
// process has exited. [LAW:effects-at-boundaries] the network is the
// worker's, never the command's.
//
// Debounced so a command burst spawns at most one receive per interval, and
// the debounce marker is written before the spawn so a burst never spawns
// twice. [LAW:single-enforcer] The debounce marker has one writer — this owner.
// A workspace with no git remote has nothing to receive from, so it spawns
// nothing, the same precondition the mirror's spawn checks.
func scheduleReceive(ctx context.Context, inv Invocation, ws workspace.Info, launch configRead) {
	stderr, env := inv.Stderr, inv.Env
	if !shouldReceiveNow(ws, time.Now(), receiveDebounceInterval) {
		return
	}
	if err := markReceiveAttempt(ws); err != nil {
		fmt.Fprintf(stderr, "lit: automatic receive debounce marker not written: %v\n", err)
	}
	hasRemote, err := workspaceHasGitRemote(ctx, ws)
	if err != nil {
		// Couldn't read remotes — unexpected; surface it loudly rather than treat
		// it as "no remote". [LAW:no-silent-failure]
		recordReceiveError(ctx, stderr, env, ws, storage.RemoteName{}, fmt.Errorf("check git remotes: %w", err))
		return
	}
	if !hasRemote {
		return
	}
	if err := spawnDetachedWorker(ctx, inv.withEnv(receiveEnv(env)), ws, launch, backgroundReceiveSubcommand, ReceiveLogName, spawningProcess()); err != nil {
		cause := fmt.Errorf("start the background receive: %w", err)
		fmt.Fprintf(stderr, "lit: automatic receive not started: %v\n", err)
		recordReceiveError(ctx, stderr, env, ws, storage.RemoteName{}, cause)
	}
}

// receiveEnv is the receive worker's environment: the parent's, keeping the
// automation trigger the command ran under — the receive's traces are that
// occasion's — and dropping only the trace-ref file (workerEnv).
func receiveEnv(parent environ.Env) environ.Env {
	return workerEnv(parent, []string{automationTraceRefFileEnvVar})
}

// backgroundReceiveLeaf is the receive's detached worker. It waits, in order,
// for two things before it receives:
//
//   - the spawning command to exit, so the one read-write engine embedded Dolt
//     permits on this path is never the command's and the worker's at once;
//   - every owed or live mirror to finish (awaitNoLiveMirror). A write command
//     spawns its mirror and its receive together, and the mirror records the
//     advertisement its push left on the remote. Asked after that record, the
//     question finds the remote unmoved; asked mid-push, it finds it moved and
//     clones the store to fetch what this checkout just pushed.
//
// It writes its start and end to receive.log, the end line carrying how long
// it waited for a mirror. [LAW:no-ambient-temporal-coupling] the parent's exit,
// the mirror-pending claim and the beacon are the ordering witnesses, not a
// sleep.
func backgroundReceiveLeaf() bareLeaf {
	return detachedWorkerLeaf(backgroundReceiveSubcommand, "PID of the spawning command; the receive waits for it to exit", func(ctx context.Context, inv Invocation, built workerWorkspace, from spawner) error {
		start := time.Now()
		pid := os.Getpid()
		fmt.Fprintf(inv.Stdout, "%s receive start pid=%d%s\n", start.UTC().Format(time.RFC3339), pid, handedReceiveDeadline(built))
		mirrorWait := receiveWhenQuiet(ctx, inv, built, from)
		// The decision is in the receive's sync trace; this line is the worker's
		// own lifetime, which the trace does not carry.
		fmt.Fprintf(inv.Stdout, "%s receive end pid=%d mirror_wait=%s elapsed=%s\n", time.Now().UTC().Format(time.RFC3339), pid,
			mirrorWait.Round(time.Millisecond), time.Since(start).Round(time.Millisecond))
		return nil
	})
}

// handedReceiveDeadline is the start line's account of the receive deadline
// the spawner handed: a built worker's, and none for a build that failed,
// which was handed nothing. [LAW:types-are-the-program]
func handedReceiveDeadline(built workerWorkspace) string {
	b, ok := built.(builtWorker)
	if !ok {
		return " deadline=none (no handoff was read)"
	}
	return " deadline=" + b.env.Deadlines().Receive().String()
}

// receiveWhenQuiet runs one receive once the spawning command has exited and
// no mirror is live, and returns how long it waited on the mirror. A wait that
// cannot finish says why in the receive's trace: a worker torn down by its own
// context records that, and a parent that outlived the wait records that — two
// causes, never one joined sentence. A workspace that could not be built is
// recorded once the parent has exited, like the receive's other
// could-not-attempt failures, so no receive state is written while the
// spawning command may still be writing its own. [LAW:no-silent-failure]
// [LAW:no-ambient-temporal-coupling]
func receiveWhenQuiet(ctx context.Context, inv Invocation, built workerWorkspace, from spawner) time.Duration {
	stderr, env, ws := inv.Stderr, inv.Env, built.info()
	parentWait := workerParentWait(env.Deadlines())
	if !from.awaitExit(ctx, os.Getppid, parentWait, workerParentPollDelay) {
		if ctx.Err() != nil {
			recordReceiveError(ctx, stderr, env, ws, storage.RemoteName{}, fmt.Errorf("receive torn down while waiting for the spawning command to exit: %w", ctx.Err()))
			return 0
		}
		recordReceiveError(ctx, stderr, env, ws, storage.RemoteName{}, fmt.Errorf(
			"spawning command (%s) still running after %s; skipping the receive to avoid racing its engine",
			from, parentWait))
		return 0
	}
	if failed, ok := built.(failedWorker); ok {
		recordReceiveError(ctx, stderr, env, ws, storage.RemoteName{}, failed.err)
		return 0
	}
	waited, err := awaitNoLiveMirror(ctx, ws, receiveMirrorWait(env.Deadlines()))
	if err != nil {
		if ctx.Err() != nil {
			recordReceiveError(ctx, stderr, env, ws, storage.RemoteName{}, fmt.Errorf("receive torn down while waiting for the mirror: %w", ctx.Err()))
			return waited
		}
		// A mirror that will not finish, or a beacon that cannot be read, costs
		// the ordering, not the receive: say so and receive anyway.
		fmt.Fprintf(stderr, "lit: receiving without waiting for the mirror: %v\n", err)
	}
	receiveOnce(ctx, inv, ws, built.launcher())
	return waited
}

// receiveMirrorWait bounds the receive's wait for live mirrors: two whole
// mirror cycles' network work, which covers the cycle the spawning command
// started and one more it may re-check into. Past it the mirrors are a burst,
// not the command's own push, and the receive goes ahead. The wait costs no
// command anything; it only delays the worker. Derived from the run's
// deadlines, which the cycle's derive from. [LAW:one-source-of-truth]
func receiveMirrorWait(d deadline.Deadlines) time.Duration { return 2 * mirrorNetworkDeadline(d) }

// mirrorNetworkDeadline is the longest one mirror cycle's network work runs:
// the push under its deadline, then a landed push's history bound under its
// own, then the proof's `git ls-remote` under the proof's. Every term is a
// deadline of the run's, so a deadline no term names cannot be outlived
// unseen. [LAW:one-source-of-truth]
func mirrorNetworkDeadline(d deadline.Deadlines) time.Duration {
	return d.MirrorPush() + d.HistoryBound() + d.PushProof()
}

// mirrorQuietPoll is how often the receive re-reads the mirror liveness
// beacon while it waits. Each read briefly takes the beacon exclusively, and a
// mirror claimant probing at that instant reads it as obstructed and spawns a
// redundant mirror, so the poll is kept coarse; the wait is background time.
const mirrorQuietPoll = 100 * time.Millisecond

// awaitNoLiveMirror waits until no mirror is owed or live and returns how long
// that took. Two witnesses cover a mirror's whole life between them, with no
// gap: the mirror-pending claim a mutating command leaves (mirrorOwed) stands
// from before that command exits until the mirror clears it inside its clone
// hold, and the liveness beacon is held from the mirror's entry to its exit.
// The beacon alone is not enough: a just-spawned mirror may not hold it yet
// when the spawning command has already gone. It fails when bound elapses
// with a mirror still owed or live, when either witness cannot be read, or
// when ctx ends; a claim no mirror will ever clear therefore costs the bound,
// not the receive. A beacon held exclusively by something that is not a
// mirror (BeaconObstructed) answers for no mirror, so it does not hold the
// receive.
func awaitNoLiveMirror(ctx context.Context, ws workspace.Info, bound time.Duration) (time.Duration, error) {
	start := time.Now()
	for {
		// The beacon is probed only once nothing is owed: while a claim stands
		// the answer cannot end the wait, and each probe's brief hold is one
		// more chance to mislead a claimant probing at the same instant.
		live, err := mirrorOwed(ws)
		if err != nil {
			return time.Since(start), err
		}
		if !live {
			verdict, err := store.ProbeMirrorBeacon(ws.DatabasePath)
			if err != nil {
				return time.Since(start), fmt.Errorf("read the mirror liveness beacon: %w", err)
			}
			live = verdict == store.BeaconAnswered
		}
		if !live {
			return time.Since(start), nil
		}
		if waited := time.Since(start); waited >= bound {
			return waited, fmt.Errorf("a mirror is still owed or live after %s", bound)
		}
		select {
		case <-ctx.Done():
			return time.Since(start), ctx.Err()
		case <-time.After(mirrorQuietPoll):
		}
	}
}

// receiveOnce brings the local store up to the remote when the remote has
// moved. It runs in the receive worker, after the spawning command's engine
// is gone, so it is safe to open the one read-write engine embedded Dolt
// permits.
//
// It asks before it fetches: one `git ls-remote` of the remote's refs/dolt/*
// against the advertisement the last successful receive recorded
// (sync_receive_ask.go). The same answer means the remote has not moved and
// the receive ends with no store opened; any other answer — moved, never
// recorded, or unanswerable — runs the fetch and fast-forward. The question is
// asked of the remote the fetch would use, so an unmoved answer is about the
// same store the fetch would have read. [LAW:dataflow-not-control-flow] the
// answer is data; the fetch is the one operation it gates.
//
// It is best-effort and bounded: gated on a configured remote so a
// single-machine repo does no network work, and time-boxed so an offline or
// slow remote cannot keep the worker past the run's receive deadline. A
// failure is
// recorded as a trace and never reaches a command's exit code.
// [LAW:no-silent-failure]
func receiveOnce(ctx context.Context, inv Invocation, ws workspace.Info, handed configRead) {
	stderr, env := inv.Stderr, inv.Env
	// Every receive says whether it owes a push; one that settles nothing
	// owes none. [LAW:nothing-unseen]
	telemetry.Set(ctx, "receive.push_owed", false)
	gitRemotes, err := ws.Remotes.List(ctx)
	if err != nil {
		// Couldn't read remotes — unexpected; surface it loudly rather than treat
		// it as "no remote". [LAW:no-silent-failure]
		recordReceiveError(ctx, stderr, env, ws, storage.RemoteName{}, fmt.Errorf("check git remotes: %w", err))
		return
	}
	if len(gitRemotes) == 0 {
		recordReceiveSkip(ctx, stderr, env, ws, syncTarget{skip: syncTargetNoRemote})
		return
	}

	// One deadline spans the question and the fetch it may lead to, so a remote
	// that hangs costs the receive one deadline, never twice that. The fetch
	// runs on a clone, so the deadline bounds the worker and nothing else
	// waits on it; the live store is held only for the clone's copy, the
	// landing and the settle. [LAW:no-ambient-temporal-coupling]
	timeoutCtx, cancel := context.WithTimeout(ctx, env.Deadlines().Receive())
	defer cancel()

	observed, askErr := askRemote(timeoutCtx, env, ws)
	// Whether the remote answered is a fact of every receive that asked: null
	// when it did, and when it could not tell, why — the fetch that follows
	// reads the same either way. [LAW:nothing-unseen]
	telemetry.Set(ctx, "receive.remote_check_error", telemetry.ErrorText(askErr))
	// A remote lit cannot sync with is known before the remote is asked, and
	// the clone's own sync would refuse it the same way, so the receive fails
	// here, before the lock and the clone, rather than trace "could not tell"
	// and fetch. [LAW:no-silent-failure]
	if refused := (storage.RefusedRemoteError{}); errors.As(askErr, &refused) {
		recordReceiveError(ctx, stderr, env, ws, observed.remote, askErr)
		return
	}
	if askErr != nil {
		// "Could not tell" is not "nothing changed": say so, then fetch.
		// [LAW:no-silent-failure]
		if err := recordReceiveTrace(stderr, env, ws, receiveDecisionRemoteCheckFailed, "error", askErr.Error(),
			map[string]string{"error": askErr.Error()}); err != nil {
			fmt.Fprintf(stderr, "lit: automatic receive trace not recorded: %v\n", err)
		}
	} else if observed.unmoved(readReceivedRefs(stderr, ws)) {
		confirmRemoteUnmoved(ctx, stderr, env, ws, observed)
		return
	} else if skip := observed.skip(); skip != syncTargetReady {
		// No lit data proves what an unmoved answer proves: a fetch would
		// have brought nothing.
		if skip == syncTargetRemoteEmpty {
			markFetchSuccess(stderr, ws, observed.remote)
		}
		recordReceiveSkip(ctx, stderr, env, ws, syncTarget{remote: observed.remote, skip: skip})
		return
	}

	release, acquired, err := store.TryAcquireReceiveLock(ws.DatabasePath)
	if err != nil {
		recordReceiveError(ctx, stderr, env, ws, observed.remote, fmt.Errorf("take the receive lock: %w", err))
		return
	}
	if !acquired {
		recordReceiveDecided(ctx, stderr, env, ws, receiveDecisionLockHeld,
			"another automatic receive holds the receive lock; it fetches what this one would have",
			observed.remote, nil)
		return
	}
	defer func() {
		if err := release(); err != nil {
			fmt.Fprintf(stderr, "lit: automatic receive lock not released: %v\n", err)
		}
	}()
	outcome, err := receiveAndRecord(timeoutCtx, stderr, env, ws, observed, handed)
	if err != nil {
		// Could-not-attempt (the clone, or the clone's own target): record and stop.
		recordReceiveError(ctx, stderr, env, ws, observed.remote, err)
		return
	}
	// The store is closed by now: surfacing can run the owner-notify hook,
	// and nothing waiting on the store should wait on that too.
	surfaceReceiveOutcome(ctx, stderr, env, ws, outcome, time.Now())
	// What the settle left unpushed is owed the push a write's commit is: a
	// refusal over a peer's commits is recorded diverged on the promise that
	// this merge reaches the remote. The mirror waits for this worker to exit.
	access := outcome.access()
	telemetry.Set(ctx, "receive.push_owed", access.Writes())
	mirrorAfterReceive(ctx, inv, access, ws, outcome.config)
}

// receiveAndRecord is the receive proper, run under the receive lock: clone
// the live store, fetch into the clone, land the fetch on the live store, and
// settle there (fast-forward, or reconcile a divergence), then record what that
// established. The live store is held only for the clone's copy, the landing,
// and the settle — none of them on the network. The error
// is a could-not-attempt failure; a receive that ran and failed is in the
// outcome, its trace already written.
func receiveAndRecord(ctx context.Context, stderr io.Writer, env environ.Env, ws workspace.Info, observed remoteAdvertisement, handed configRead) (syncReceiveOutcome, error) {
	clone, err := takeReceiveClone(ctx, stderr, env, ws)
	if err != nil {
		return syncReceiveOutcome{}, err
	}
	defer removeReceiveClone(stderr, clone)
	fetch, err := fetchIntoClone(ctx, stderr, env, ws, clone)
	if err != nil {
		return syncReceiveOutcome{}, err
	}
	return landAndRecord(ctx, stderr, env, ws, clone, fetch, observed, handed), nil
}

// landAndRecord is the receive after its fetch: land the fetch on the live
// store, settle there, and record what that established. Every step from
// here touches the live store; nothing before it did.
func landAndRecord(ctx context.Context, stderr io.Writer, env environ.Env, ws workspace.Info, clone liveClone, fetch receiveFetch, observed remoteAdvertisement, handed configRead) syncReceiveOutcome {
	outcome, closeLive := performSyncReceive(ctx, stderr, env, ws, clone, fetch, ownUnsettledRun(ws.DatabasePath), handed)
	// The live store stays open through the record below, so its workspace
	// hold keeps a rotation of the Dolt directory from landing between the
	// settle and the record that describes it.
	defer func() {
		if err := closeLive(); err != nil {
			fmt.Fprintf(stderr, "lit: automatic receive store not closed cleanly: %v\n", err)
		}
	}()
	// performSyncReceive records its own trace; surface a trace-write failure
	// rather than drop it. [LAW:no-silent-failure]
	if outcome.traceErr != nil {
		fmt.Fprintf(stderr, "lit: automatic receive trace not recorded: %v\n", outcome.traceErr)
	}
	// What the receive established is recorded here, after the receive and its
	// reconcile, by the one owner that also asked: a fetch that landed moves
	// the fetch-success marker, and a receive that settled cleanly makes the
	// advertisement observed before the fetch the record the next question is
	// measured against (sync_receive_ask.go).
	recordReceived(stderr, ws, outcome, observed)
	return outcome
}

// surfaceReceiveOutcome leaves a non-converging reconcile — a held free-text
// conflict or a hard backend failure — as the pending block the next command
// prints, through the one sync-failure contract, and retires any pending block
// once a receive settles cleanly: a block an earlier receive left is no longer
// true then. It keeps receiveOnce a pure orchestrator: the decision of WHETHER
// to surface lives in the outcome's data (inlineSyncFailure), and the surfacing
// itself lives here, behind a named boundary. [LAW:decomposition]
// [LAW:no-silent-failure] [LAW:single-enforcer] one contract, whether the
// failure flows out as a returned error or waits here for a command to print.
//
// The receive runs every interval on every checkout, which makes this seam the
// owner channel's workhorse (links-sync-pgct.4): a surfaced divergence notifies
// the owner out-of-band (de-duplicated per episode), and a receive that settled
// cleanly against the remote ends the divergence episode. The hook is passed the
// worker's ctx, not the receive's timeoutCtx: the receive fetch already
// completed, and its remaining budget must not shorten the notifier's own.
// [LAW:no-ambient-temporal-coupling]
func surfaceReceiveOutcome(ctx context.Context, stderr io.Writer, env environ.Env, ws workspace.Info, outcome syncReceiveOutcome, now time.Time) {
	if failure, ok := outcome.inlineSyncFailure(now); ok {
		block := failure.blockString()
		// The worker's own log keeps every block it reached; the pending file
		// is the copy a command prints.
		fmt.Fprintln(stderr, block)
		if err := writeMarkerAtomic(receiveBlockPendingPath(ws), []byte(block+"\n")); err != nil {
			fmt.Fprintf(stderr, "lit: sync-failure block not left for the next command: %v\n", err)
		}
		notifyOwnerForFailure(ctx, stderr, env, ws, ownerOn(outcome.config), failure)
		return
	}
	if outcome.settledCleanly() {
		endSettleEndedEpisodes(stderr, ws, outcome.remoteSchemaAhead)
	}
}

// receiveBlockProvenance is the line printed above a delivered block: when the
// receive reached it. The block was rendered then, and any age or severity in
// it is as of then; a command that runs hours later must not present it as
// current. [FRAMING:representation] The file's modification time is the
// receive's write, the one clock the block carries.
func receiveBlockProvenance(path string, now time.Time) string {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Sprintf("lit: the automatic receive left this sync-failure block (when is unknown: %v)\n", err)
	}
	return fmt.Sprintf("lit: the automatic receive reached this sync-failure block %s ago (%s); anything it dates is as of then\n",
		humanizeCoarseDuration(now.Sub(info.ModTime())), info.ModTime().UTC().Format(time.RFC3339))
}

// endSettleEndedEpisodes is what every surface does when it has settled against
// the remote or found nothing to settle — this receive, `lit sync pull`,
// `lit sync reconcile` and its take and combine, their not-diverged answers
// included: the owner-notify markers the settle's proofs end reset, so the
// next divergence or schema refusal is a new episode, and a sync-failure block
// still waiting for a command is retired, since the condition it describes is
// gone. remote is the remote head's schema the settle read: a settle that
// landed, or sat on, a head whose schema is ahead of this binary converged,
// and proves nothing about the remote's schema, so that episode stands and
// the next refused reconcile is a repeat of it, not a new page.
// [LAW:single-enforcer] one ending, whichever surface settled.
func endSettleEndedEpisodes(stderr io.Writer, ws workspace.Info, remote storage.RemoteSchemaAhead) {
	clearOwnerNotify(stderr, ws, kindsEndedBy(settleProofs(remote)...)...)
	if err := os.Remove(receiveBlockPendingPath(ws)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		fmt.Fprintf(stderr, "lit: stale sync-failure block not retired: %v\n", err)
	}
}

// deliverPendingReceiveBlock prints, to w, the sync-failure block the last
// automatic receive left, and removes it, so each block a receive reaches is
// printed by exactly one command — the next one to finish on this checkout,
// as the receive once printed it on the command that ran it. The block
// is claimed by renaming it aside first: a receive that leaves a newer block
// between this read and the removal keeps it for the command after.
// [LAW:no-silent-failure] a block that cannot be claimed or read says so.
func deliverPendingReceiveBlock(w io.Writer, ws workspace.Info) {
	pending := receiveBlockPendingPath(ws)
	claimed := fmt.Sprintf("%s.%d", pending, os.Getpid())
	if err := os.Rename(pending, claimed); err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			fmt.Fprintf(w, "lit: pending sync-failure block not claimed: %v\n", err)
		}
		return
	}
	block, err := os.ReadFile(claimed)
	if err != nil {
		fmt.Fprintf(w, "lit: pending sync-failure block unreadable: %v\n", err)
	} else if _, err := w.Write(append([]byte(receiveBlockProvenance(claimed, time.Now())), block...)); err != nil {
		fmt.Fprintf(w, "lit: pending sync-failure block not printed: %v\n", err)
	}
	if err := os.Remove(claimed); err != nil {
		fmt.Fprintf(w, "lit: printed sync-failure block not removed: %v\n", err)
	}
}

// ranThrough reports whether the receive ran and did not stop at or before
// step. [LAW:one-source-of-truth] every reading of how far a receive got is a
// comparison against the one step it stopped at.
func (o syncReceiveOutcome) ranThrough(step receiveStep) bool {
	return o.skip == syncTargetReady && (o.stopped == receiveStepNone || o.stopped > step)
}

// fetched reports whether the receive's DOLT_FETCH returned without error —
// true for every post-fetch state, including a receive that then stopped at
// the landing, the open, the live remotes or the settle; false for a skipped
// target or a failed fetch. It is what the fetch-success marker is
// conditioned on, so a fetch that worked is never blamed by the staleness
// banner for a step after it.
func (o syncReceiveOutcome) fetched() bool {
	return o.ranThrough(receiveStepFetch)
}

// settledCleanly reports whether the receive ran to the end and left no
// unresolved divergence — the condition that ends a divergence episode. A
// skipped receive (no remote, empty remote) and a stopped one carry no such
// information and leave the episode standing. [LAW:dataflow-not-control-flow]
// the outcome's values decide; the caller runs unconditionally.
func (o syncReceiveOutcome) settledCleanly() bool {
	if !o.ranThrough(receiveStepReconcile) {
		return false
	}
	if o.reconcile == nil {
		return true
	}
	return o.reconcile.state == storage.SyncReconcileLinearized || o.reconcile.state == storage.SyncReconcileNotDiverged
}

// access is what the receive did to the branch as the cadence owner reads a
// command: AccessWrite when its settle left commits the remote lacks — a
// re-root follow that replayed local work onto the remote head (ahead), or a
// reconcile that linearized a divergence onto it — and AccessRead otherwise.
// [LAW:types-are-the-program] read off the settle's closed state sets: a
// reconcile reports linearized only once the data branch has advanced (the
// store returns the zero result with any error), and its own counts are taken
// before its replay.
func (o syncReceiveOutcome) access() app.AccessMode {
	if !o.ranThrough(receiveStepSettle) {
		return app.AccessRead
	}
	if o.state == storage.SyncReceiveAhead ||
		(o.reconcile != nil && o.reconcile.state == storage.SyncReconcileLinearized) {
		return app.AccessWrite
	}
	return app.AccessRead
}

// inlineSyncFailure derives the sync-failure contract for a receive that
// could not converge, or reports ok=false when there is nothing to surface.
// Every surfaced outcome routes through the one contract, with the error
// carried as the block's trailing cause rather than as an ignorable headline:
//   - a cause that is one of the store's schema refusals — the remote's
//     schema running ahead of this binary, a lift refused by the schema
//     ceiling — at any step, is its own class: it never clears by retrying,
//     so it never ages into an unsettled receive whose remedy retries it;
//   - a stop at the reconcile is a divergence the reconcile could not resolve;
//   - a run of post-fetch stops that has lasted (unsettledLasting) is an
//     unsettled receive;
//   - a reconcile that held (prose, an id collision, unrelated histories) is
//     its own class;
//   - anything else, a single post-fetch stop included, surfaces nothing: the
//     trace and the event carry it.
//
// The ages are computed here, at the boundary that holds the clock, from the
// timestamps the receive recorded. [LAW:dataflow-not-control-flow]
func (o syncReceiveOutcome) inlineSyncFailure(now time.Time) (SyncFailure, bool) {
	// [LAW:single-enforcer] one adapter, every surface, every step.
	if failure, ok := schemaRefusalFailure(o.err); ok {
		return failure, true
	}
	base := SyncFailure{
		Remote:    o.remote.String(),
		Branch:    o.branch,
		Ahead:     o.ahead,
		Behind:    o.behind,
		Age:       ageFromOldestDivergedUnix(o.oldestDivergedUnix, now),
		BuildNote: resolveBuildStatusNote(now),
	}
	switch {
	case o.stopped == receiveStepReconcile:
		base.Class = syncFailureDivergedUnresolved
		base.Cause = o.err
		return base, true
	case o.unsettledLasting(now):
		base.Class = syncFailureReceiveUnsettled
		base.Cause = o.err
		base.StoppedAt = o.stopped
		base.UnsettledSince = o.unsettledSince
		base.Age = now.Sub(o.unsettledSince)
		return base, true
	case o.stopped != receiveStepNone || o.reconcile == nil:
		return SyncFailure{}, false
	}
	switch o.reconcile.state {
	case storage.SyncReconcileProsePending:
		base.Class = syncFailureProseHeld
		base.Fields = o.reconcile.pending
		return base, true
	case storage.SyncReconcileIDCollision:
		base.Class = syncFailureIDCollision
		base.Collisions = o.reconcile.collisions
		return base, true
	case storage.SyncReconcileUnrelated:
		// A no-common-ancestor divergence is non-transient like a held prose conflict —
		// it will NOT clear on the next receive — so it routes through the same contract
		// rather than falling to the ok=false "settled cleanly" default, which would
		// silently report the auto-sync as fine while the store stayed unmergeably
		// diverged. [LAW:no-silent-failure]
		base.Class = syncFailureUnrelatedHistories
		base.Inventory = o.reconcile.unrelated
		return base, true
	default:
		return SyncFailure{}, false
	}
}

// syncReceiveOutcome is the result of one receive attempt, independent of how it
// was triggered. [LAW:decomposition] Resolving remotes, fetching, and fast-
// forwarding are one part; the inline scheduling that invokes it is another.
type syncReceiveOutcome struct {
	// skip is the typed no-op discriminator shared with push and pull:
	// syncTargetReady means the receive ran; a non-empty skip names why it did
	// not. [LAW:types-are-the-program]
	skip               syncTargetSkip
	remote             storage.RemoteName
	branch             string
	state              storage.SyncReceiveState
	ahead              int64
	behind             int64
	oldestDivergedUnix int64 // Unix time the divergence began; 0 unless diverged
	// remoteSchemaAhead is the remote head's schema against this binary as the
	// settle read it, in every state; zero when within support or not settled.
	remoteSchemaAhead storage.RemoteSchemaAhead
	traceErr          error
	// landed is what the landing did to the tracking ref (store.LandFetchedHead),
	// zero when the receive stopped before it.
	landed store.FetchedHeadRecord
	// stopped is the step the receive stopped at, receiveStepNone when it ran
	// to the end, and err is that step's failure; the trace is already
	// recorded when it is set. [LAW:one-source-of-truth] the one record of
	// where a receive stopped, the reconcile included.
	stopped receiveStep
	err     error
	// config is the config the receive ran on as it ended: the config in
	// force of the live store it landed on, or the launcher's when it stopped
	// before it held that store. The steps after it — the owner's page, the
	// push it owes — run on it.
	config configRead
	// unsettledSince is when the current run of post-fetch stops began, zero
	// when no run is current; unsettledPreviousStop is the latest stop in that
	// run before this receive's, zero when none.
	unsettledSince        time.Time
	unsettledPreviousStop time.Time
	// reconcile carries the inline reconcile that runs when the receive found a
	// divergence the fast-forward could not absorb. Zero-valued unless state was
	// SyncReceiveDiverged. [LAW:decomposition] Receiving and reconciling are
	// distinct steps; the receive owns fetch+ff, the reconcile owns the field-
	// aware three-way merge.
	reconcile *reconcileOutcome
}

// reconcileOutcome is the inline reconcile result the diverged receive triggers.
type reconcileOutcome struct {
	state      storage.SyncReconcileState
	pending    []merge.ProsePending
	unrelated  *storage.UnrelatedInventory // the both-sides partition; set only for SyncReconcileUnrelated
	collisions []merge.Collision           // both rows of each colliding id; set only for SyncReconcileIDCollision
}

// performSyncReceive takes the fetch that ran on the clone to the live store:
// land it (store.LandFetchedHead), then open the live store and settle —
// fast-forward when the local branch is strictly behind — and reconcile a
// divergence, recording an automation trace for the attempt. A receive that
// ran and stopped — at the fetch, the landing, the open, the live remotes,
// the settle or the reconcile — says where in outcome.stopped, with that
// step's error in outcome.err and its trace already recorded, leaving local
// data untouched. The sync target is the one the fetch resolved on the clone
// through the shared prologue, so push, pull, receive and reconcile never
// disagree about it. [LAW:single-enforcer]
//
// observeRun is the receive's part in the run of post-fetch stops
// (sync_receive_run.go); it runs on every receive that reached its target.
//
// closeLive closes the live store when the settle opened it and is a no-op
// otherwise; it is the caller's to run once it has recorded the outcome.
func performSyncReceive(ctx context.Context, stderr io.Writer, env environ.Env, ws workspace.Info, clone liveClone, fetch receiveFetch, observeRun observeUnsettledRun, handed configRead) (outcome syncReceiveOutcome, closeLive func() error) {
	closeLive = func() error { return nil }
	target := fetch.target
	if target.skip != syncTargetReady {
		// A receive that skips its target settles nothing and says which skip.
		recordReceiveSkip(ctx, stderr, env, ws, target)
		return syncReceiveOutcome{skip: target.skip, remote: target.remote, config: handed}, closeLive
	}
	remoteName, syncBranch := target.remote, target.branch

	// Each step runs while no step before it stopped, and the first that
	// fails is where the receive stopped.
	stopped, stepErr := receiveStepNone, error(nil)
	stopAt := func(step receiveStep, err error) {
		if err != nil && stopped == receiveStepNone {
			stopped, stepErr = step, err
		}
	}
	stopAt(receiveStepFetch, fetch.fetchErr)
	var landed store.LandedFetch
	if stopped == receiveStepNone {
		var err error
		landed, err = landFetch(ctx, stderr, env, ws, clone, fetch)
		stopAt(receiveStepLand, err)
	}
	// The config the receive runs on is the launcher's it was handed until it
	// holds the live store, and from then the config in force of the store it
	// landed on: read as it opens, and again after the settle and any
	// reconcile, either of which can land another clone's apply.
	var session syncSession
	holdsLive := false
	if stopped == receiveStepNone {
		var close func() error
		var err error
		session, close, err = openSyncSession(ctx, env, stderr, ws)
		if err != nil {
			err = fmt.Errorf("open sync store: %w", err)
		}
		stopAt(receiveStepOpen, err)
		if err == nil {
			closeLive, holdsLive = close, true
		}
	}
	before := handed
	if holdsLive {
		before = readConfig(ctx, env, session.engine)
	}
	if stopped == receiveStepNone {
		// The clone's copy of the remotes was reconciled from git when the
		// target was resolved there; the live store's is reconciled here, so
		// a re-pointed git remote reaches it without an explicit sync command.
		// Local only: git's remote config and the store's remote table.
		if err := syncDoltRemotesFromGit(ctx, session, ws); err != nil {
			stopAt(receiveStepLiveRemotes, fmt.Errorf("reconcile the live store's remotes from git: %w", err))
		}
	}
	var result storage.SyncReceiveResult
	if stopped == receiveStepNone {
		var err error
		result, err = session.syncer.SyncSettleReceived(ctx, remoteName, syncBranch)
		stopAt(receiveStepSettle, err)
	}
	outcome = syncReceiveOutcome{
		remote:             remoteName,
		branch:             syncBranch,
		state:              result.State,
		ahead:              result.Ahead,
		behind:             result.Behind,
		oldestDivergedUnix: result.OldestDivergedUnix,
		remoteSchemaAhead:  result.RemoteSchemaAhead,
		landed:             landed.Record,
		stopped:            stopped,
		err:                stepErr,
	}
	run := observeRun(outcome, time.Now())
	outcome.unsettledSince = run.since
	outcome.unsettledPreviousStop = run.previousStop
	if run.err != nil {
		fmt.Fprintf(stderr, "lit: automatic receive's unsettled-run records not read or written: %v\n", run.err)
	}
	traceMetadata := map[string]string{
		"remote":      remoteName.String(),
		"sync_branch": syncBranch,
		"state":       string(result.State),
		"ahead":       strconv.FormatInt(result.Ahead, 10),
		"behind":      strconv.FormatInt(result.Behind, 10),
		"base":        string(result.Base),
		// The remote head's schema when ahead of this binary, 0 otherwise.
		"remote_schema_ahead": strconv.FormatInt(result.RemoteSchemaAhead.RemoteSchema, 10),
		"landed":              landed.Record.String(),
		"fork_point":          joinTrace(landed.ForkPoints, func(r storage.ForkPointRecord) string { return string(r.Outcome) }),
		"land_held":           landed.Held.Round(time.Millisecond).String(),
		// [LAW:nothing-unseen] what the landing deleted, by branch.
		"landed_pruned":              joinTrace(landed.Pruned, func(p storage.PrunedRef) string { return p.Branch }),
		"landed_fork_points_dropped": joinTrace(landed.ForkPointsDropped, func(d storage.ForkPointRecord) string { return d.Branch }),
		"stopped":                    stopped.String(),
		"unsettled_since":            strconv.FormatInt(unixOrZero(run.since), 10),
		"unsettled_previous_stop":    strconv.FormatInt(unixOrZero(run.previousStop), 10),
		"settled_last":               strconv.FormatInt(unixOrZero(run.settledLast), 10),
	}
	if run.err != nil {
		traceMetadata["unsettled_record_error"] = run.err.Error()
	}
	traceStatus := "ok"
	traceReason := receiveReasonForState(result.State)
	receiveDecision := string(result.State)
	if stepErr != nil {
		traceStatus = "error"
		traceReason = stepErr.Error()
		traceMetadata["error"] = stepErr.Error()
		receiveDecision = "error"
	}
	outcome.traceErr = recordReceiveTrace(stderr, env, ws, receiveDecision, traceStatus, traceReason, traceMetadata)
	// The reconcile runs INLINE on this same engine because embedded Dolt permits
	// only one read-write engine per path — a worker would collide with the next
	// foreground command. [LAW:no-ambient-temporal-coupling]
	if stopped == receiveStepNone && result.State == storage.SyncReceiveDiverged {
		reconciled, err := performInlineReconcile(ctx, stderr, env, session, ws, remoteName, syncBranch)
		outcome.reconcile = reconciled
		if err != nil {
			outcome.stopped, outcome.err = receiveStepReconcile, err
		}
	}
	outcome.config = handed
	if holdsLive {
		outcome.config = readConfig(ctx, env, session.engine)
	}
	// The settle's decision lands on the invocation's event too, one value per
	// receive, with where the receive stopped — the reconcile included — and the
	// run's two times. [LAW:nothing-unseen]
	value := receiveOutcomeValue(receiveDecision, remoteName, outcome.err)
	maps.Copy(value, map[string]any{
		"receive.ahead":                   result.Ahead,
		"receive.behind":                  result.Behind,
		"receive.base":                    traceMetadata["base"],
		"receive.remote_schema_ahead":     result.RemoteSchemaAhead.RemoteSchema,
		"receive.remote_schema_read_only": result.RemoteSchemaAhead.ReadOnly,
		"receive.landed":                  landed.Record.String(),
		"receive.stopped":                 outcome.stopped.String(),
		"receive.config_before":           before.fact(),
		"receive.config_after":            outcome.config.fact(),
		"receive.unsettled_since":         unixOrZero(run.since),
		"receive.unsettled_previous_stop": unixOrZero(run.previousStop),
		"receive.settled_last":            unixOrZero(run.settledLast),
	})
	telemetry.Append(ctx, "receive.outcomes", value)
	// What the landing recorded on the live store's fork point and deleted
	// from it, record by record. [LAW:nothing-unseen]
	reportEventValues(ctx, "receive.landed_fork_points", landed.ForkPoints)
	reportEventValues(ctx, "receive.landed_pruned", landed.Pruned)
	reportEventValues(ctx, "receive.landed_fork_points_dropped", landed.ForkPointsDropped)
	return outcome, closeLive
}

// reconcileOnce resolves the reconcile capability and runs it.
//
// The receive that reached here has already fast-forwarded everything it could
// and found a real divergence. An engine that offers sync but declines
// reconcile therefore has nothing left to try, and the decline arrives at the
// caller as an ordinary reconcile error — traced, surfaced, and never quietly
// recorded as a settled divergence. [LAW:no-silent-failure]
//
// It is a unit of its own so that performInlineReconcile keeps one unbranched
// path: the capability question is answered here and never re-asked below.
// [LAW:parse-dont-validate]
func reconcileOnce(ctx context.Context, session syncSession, remote storage.RemoteName, branch string) (storage.SyncReconcileResult, error) {
	reconciler, err := storage.Reconcile.Of(session.engine)
	if err != nil {
		return storage.SyncReconcileResult{}, err
	}
	return reconciler.SyncReconcile(ctx, remote, branch)
}

// performInlineReconcile runs the field-aware reconcile on a diverged clone and
// records its own automation trace. A settled divergence converges to linear
// history transparently (like a fast-forward); a prose divergence is held as
// prose-pending for the agent surface, never auto-committed by picking a side.
// [LAW:single-enforcer] One reconcile entrypoint and one trace writer, whether
// the receive was inline or foreground.
func performInlineReconcile(ctx context.Context, stderr io.Writer, env environ.Env, session syncSession, ws workspace.Info, remote storage.RemoteName, branch string) (*reconcileOutcome, error) {
	result, reconcileErr := reconcileOnce(ctx, session, remote, branch)
	// "replayed" matches the explicit reconcile/take reporters: the durable
	// trace carries the provenance-replay count for every outcome, zero
	// included, so the trail can distinguish a granular fold from a no-op.
	traceMetadata := map[string]string{
		"remote":      remote.String(),
		"sync_branch": branch,
		"state":       string(result.State),
		"replayed":    strconv.Itoa(result.Replayed),
		// The remote head's schema when ahead of this binary, 0 otherwise.
		"remote_schema_ahead": strconv.FormatInt(result.RemoteSchemaAhead.RemoteSchema, 10),
	}
	settleMetadata(traceMetadata, result.Landing, result.WriterRecord)
	// The receive settles silently on success, so its moves go to the worker's
	// own log as well as the trace: a ticket moved out of sight is still named.
	if err := writeLanding(stderr, "the merged backlog", result.Landing); err != nil {
		fmt.Fprintf(stderr, "lit: automatic reconcile moves not reported: %v\n", err)
	}
	traceStatus := "ok"
	traceReason := reconcileReasonForState(result.State)
	if reconcileErr != nil {
		traceStatus = "error"
		traceReason = reconcileErr.Error()
		traceMetadata["error"] = reconcileErr.Error()
		traceMetadata = withRecordConflicts(traceMetadata, reconcileErr)
	} else if result.State == storage.SyncReconcileProsePending {
		traceMetadata["pending"] = strconv.Itoa(len(result.Pending))
	} else if result.State == storage.SyncReconcileIDCollision {
		traceMetadata["collisions"] = strconv.Itoa(len(result.Collisions))
	}
	if _, traceErr := maybeRecordAutomatedCommandTrace(
		env,
		ws,
		"lit sync reconcile",
		"reconcile a diverged clone into linear history with the field-aware merge engine",
		traceStatus,
		traceReason,
		traceMetadata,
	); traceErr != nil {
		fmt.Fprintf(stderr, "lit: automatic reconcile trace not recorded: %v\n", traceErr)
	}
	// The durable, unconditional counterpart — same reasoning as performSyncReceive's:
	// this reconcile is reached from the automatic receive, which commonly runs with no
	// automation trigger set, so without this call it would otherwise leave no
	// durable record of the exact decision (linearized / prose-pending / unrelated).
	reconcileDecision := string(result.State)
	if reconcileErr != nil {
		reconcileDecision = "error"
	}
	recordSyncTraceLogged(stderr, env, ws, syncTraceRecord{
		Command:   "lit sync reconcile",
		Decision:  reconcileDecision,
		Status:    traceStatus,
		Reason:    traceReason,
		BuildNote: resolveBuildStatusNote(time.Now()),
		Metadata:  traceMetadata,
	})

	// The trace above records the attempt out-of-band; the caller (receiveOnce)
	// surfaces a non-converging reconcile — hard failure OR held free-text —
	// through the one sync-failure contract, so both classes read as the
	// unmissable block rather than a raw "will retry" line. This function stays the
	// run-and-record step; the surfacing decision lives with the caller that holds
	// the divergence's counts and age. [LAW:decomposition]
	return &reconcileOutcome{
		state:      result.State,
		pending:    result.Pending,
		unrelated:  result.Unrelated,
		collisions: result.Collisions,
	}, reconcileErr
}

// reconcileReasonForState maps a reconcile outcome to its automation-trace
// reason. [LAW:one-source-of-truth] One mapping over the closed state set.
func reconcileReasonForState(state storage.SyncReconcileState) string {
	switch state {
	case storage.SyncReconcileLinearized:
		return "automatic reconcile merged the divergence into linear history"
	case storage.SyncReconcileProsePending:
		return "automatic reconcile resolved every field but free-text diverged on both sides; held for the agent surface"
	case storage.SyncReconcileUnrelated:
		return "automatic reconcile found unrelated histories (no common ancestor); held for wholesale/union resolution"
	case storage.SyncReconcileIDCollision:
		return "automatic reconcile refused the merge: an id names a different ticket on each side; held for the operator to re-file one"
	case storage.SyncReconcileNotDiverged:
		return "automatic reconcile found the branch no longer diverged; nothing to do"
	default:
		return "automatic reconcile completed with state " + string(state)
	}
}

// receiveReasonForState maps a receive outcome to the human reason recorded on
// its automation trace, so the trace describes what actually happened rather than
// assuming a fast-forward. [LAW:one-source-of-truth] One mapping from state to
// reason; an exhaustive switch over the closed SyncReceiveState set.
func receiveReasonForState(state storage.SyncReceiveState) string {
	switch state {
	case storage.SyncReceiveFastForwarded:
		return "automatic receive landed the local store on the remote head"
	case storage.SyncReceiveUpToDate:
		return "automatic receive found the local store already up to date with the remote"
	case storage.SyncReceiveAhead:
		return "automatic receive found local ahead of the remote; nothing to receive"
	case storage.SyncReceiveDiverged:
		return "automatic receive found local diverged from the remote; left for foreground reconcile"
	case storage.SyncReceiveNeverSynced:
		return "automatic receive found no remote-tracking data on this branch yet"
	default:
		return "automatic receive completed with state " + string(state)
	}
}

// recordReceiveTrace writes the two traces every automatic-receive decision
// leaves: the LNKS_AUTOMATION_TRIGGER-gated automation trace, and the durable
// sync trace an interactive command's receive would otherwise never leave —
// maybeAutoSyncAfterCommand sets no trigger. The automation trace's write
// error is returned for the caller to surface alongside its outcome (the
// receive has no reader for a trace ref, unlike the pre-push hook); the sync
// trace reports its own. [LAW:single-enforcer] one writer, whatever the
// receive decided.
func recordReceiveTrace(stderr io.Writer, env environ.Env, ws workspace.Info, decision, status, reason string, metadata map[string]string) error {
	_, traceRecordErr := maybeRecordAutomatedCommandTrace(env, ws, receiveTraceCommand, receiveTraceSideEffect, status, reason, metadata)
	recordSyncTraceLogged(stderr, env, ws, syncTraceRecord{
		Command:   receiveTraceCommand,
		Decision:  decision,
		Status:    status,
		Reason:    reason,
		BuildNote: resolveBuildStatusNote(time.Now()),
		Metadata:  metadata,
	})
	return traceRecordErr
}

// receiveOutcomeValue is what every value on receive.outcomes carries,
// settled or not: how the receive ended, the remote it chose ("" when it
// ended before choosing one), and its error, null when it had none. A settle
// adds its own keys beside these. [LAW:one-source-of-truth] one shape for
// every receive's value.
func receiveOutcomeValue(decision string, remote storage.RemoteName, cause error) map[string]any {
	return map[string]any{
		"receive.decision": decision,
		"receive.remote":   remote.String(),
		"receive.error":    telemetry.ErrorText(cause),
	}
}

// recordReceiveDecided is the one record of a receive that ended without a
// settle: its decision goes to both traces and, as receiveOutcomeValue, to
// the receive's one value on the event's receive.outcomes. A settle records
// its own value (performSyncReceive), so every receive puts exactly one.
// [LAW:nothing-unseen] [LAW:single-enforcer] A trace-write failure is not
// swallowed — it goes to stderr with the decision beside it.
// [LAW:no-silent-failure]
func recordReceiveDecided(ctx context.Context, stderr io.Writer, env environ.Env, ws workspace.Info, decision, reason string, remote storage.RemoteName, cause error) {
	telemetry.Append(ctx, "receive.outcomes", receiveOutcomeValue(decision, remote, cause))
	status, metadata := "ok", syncTarget{remote: remote}.traceMetadata()
	if cause != nil {
		status, metadata = "error", map[string]string{"error": cause.Error()}
	}
	if traceErr := recordReceiveTrace(stderr, env, ws, decision, status, reason, metadata); traceErr != nil {
		fmt.Fprintf(stderr, "lit: automatic receive could not record its trace (%v); it decided %s: %s\n", traceErr, decision, reason)
	}
}

// recordReceiveError records a could-not-attempt failure, so an automatic
// receive that fails is loud out-of-band rather than silent.
// [LAW:no-silent-failure]
func recordReceiveError(ctx context.Context, stderr io.Writer, env environ.Env, ws workspace.Info, remote storage.RemoteName, cause error) {
	recordReceiveDecided(ctx, stderr, env, ws, "error", cause.Error(), remote, cause)
}

// recordReceiveSkip records a receive that found nothing to sync against,
// under the skip's own name, the one resolveSyncTarget gives it.
// [LAW:one-source-of-truth]
func recordReceiveSkip(ctx context.Context, stderr io.Writer, env environ.Env, ws workspace.Info, target syncTarget) {
	recordReceiveDecided(ctx, stderr, env, ws, string(target.skip), receiveSkipReason(target.skip), target.remote, nil)
}

// receiveSkipReason is a skip's sentence in the receive's trace.
func receiveSkipReason(skip syncTargetSkip) string {
	switch skip {
	case syncTargetNoRemote:
		return "automatic receive found no git remote it can sync with; nothing fetched"
	case syncTargetRemoteEmpty:
		return "automatic receive found the remote holds no lit data; nothing fetched"
	default:
		panic(fmt.Sprintf("receiveSkipReason: %q is not a skip", skip))
	}
}

// joinTrace is one field of each of items, comma-separated, as a trace's
// metadata carries a list: empty when there are none.
func joinTrace[T any](items []T, field func(T) string) string {
	values := make([]string, len(items))
	for i, item := range items {
		values[i] = field(item)
	}
	return strings.Join(values, ",")
}
