package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/deadline"
)

// [LAW:single-enforcer] All commit-lock acquisition, transient-retry, and
// commitWorkingSet sequencing live here so writer serialization is enforced
// at exactly one boundary.
//
// The commit lock is one slot in a multi-lock acquisition order — workspace,
// Dolt's own LOCK, commit, beacon — so deadlock reasoning lives with
// the declared discipline in this package's doc (doc.go), not in a
// single-resource story here. The lock is an flock through acquireStoreLock: the hold lives
// on an open file description, so exclusion covers goroutines and foreign
// processes through the one primitive, and any process death releases it —
// no staleness heuristic exists to evict a live holder. Re-entrancy is a
// context marker (acquireCommitLock), so a held mutation's nested
// commitWorkingSet never queues behind its own hold.

// ErrTransientGCContention marks a failure caused by concurrent Dolt online
// garbage collection — either the manifest going read-only mid-run or the
// active connection being invalidated ("please reconnect"). Both are
// recoverable by rotating the poisoned connection and retrying.
var ErrTransientGCContention = errors.New("transient online-gc contention")

type retryOperation func(context.Context) error

// connectionRotator rotates a poisoned SQL connection before the retry. Online
// GC invalidates the connection that observed it, so the retry must run on a
// fresh handle. [LAW:effects-at-boundaries] The retry stays pure; the
// reconnect effect is injected here. It takes ctx because the
// rotation opens a real engine (a bounded wait on Dolt's journal lock), and a
// cancelled mutation must be able to abandon that wait.
type connectionRotator func(context.Context) error

// commitLockContextKey marks a context whose caller holds the commit lock; its
// value is the time the hold began, so anything spending that hold can budget
// against all of it rather than only the part it saw.
type commitLockContextKey struct{}

// commitLockHeldSince reports when the commit lock ctx carries was taken, and
// whether ctx carries one at all. [LAW:one-source-of-truth] the hold's start
// lives with the marker that says the hold exists.
func commitLockHeldSince(ctx context.Context) (time.Time, bool) {
	since, held := ctx.Value(commitLockContextKey{}).(time.Time)
	return since, held
}

// commitStamp is everything a mutation may declare about the Dolt commit it
// produces. The zero value beyond Message is the ordinary mutation: stamped
// now, authored by the session identity, skipped when the working set already
// equals HEAD. The reconcile's provenance replay sets the rest — a folded
// commit lands under its ORIGINAL message, timestamp, and author, and the
// settling marker commit lands even when it changes nothing.
// [LAW:types-are-the-program] the stamp is a value crossing the one commit
// boundary; zero means exactly today's behavior, so no caller changes meaning
// by ignoring it. [LAW:dataflow-not-control-flow] per-commit variability is
// data through one pipeline, never a second commit path.
type commitStamp struct {
	Message string
	// Date, when non-zero, becomes the commit timestamp via --date. Dolt's
	// date parsing is second-granular (RFC3339 without fractional seconds), so
	// sub-second precision truncates.
	Date time.Time
	// Author, when non-empty, is passed as --author "Name <email>", replacing
	// the session identity Dolt would otherwise stamp.
	Author string
	// AllowEmpty lands a commit even when the working set equals HEAD — for
	// marker commits whose existence, not diff, is the point.
	AllowEmpty bool
}

// withMutation runs a mutation under a held commit lock with the ordinary
// message-only stamp. It is the high-traffic spelling of withStampedMutation;
// the reconcile's provenance replay is the one caller that needs the full
// stamp.
func (s *Store) withMutation(ctx context.Context, message string, fn func(ctx context.Context, tx *sql.Tx) error) error {
	return s.withStampedMutation(ctx, commitStamp{Message: message}, fn)
}

// withStampedMutation runs a mutation under a held commit lock. It begins a
// tx, invokes fn, and commits the tx as a Dolt commit — all as ONE
// retried unit (re-entrant: the lock is already held, so acquireCommitLock
// short-circuits). The lock is acquired and released exactly once.
//
// [LAW:dataflow-not-control-flow] Every mutation runs the same sequence;
// per-site variability is carried in `stamp` and `fn`, not in branches.
// [LAW:single-enforcer] Lock acquisition, tx lifecycle, and transient-retry
// are all owned at their respective single boundaries; withStampedMutation
// composes them rather than duplicating any of them.
//
// The whole attempt (attemptMutation) is inside retryTransientGCContention
// because it is one atomic step: a failure before its commit lands rolls fn's
// writes back, so a retry re-runs fn on the state it first read.
func (s *Store) withStampedMutation(ctx context.Context, stamp commitStamp, fn func(ctx context.Context, tx *sql.Tx) error) error {
	return s.withCommitLock(ctx, func(ctx context.Context) error {
		return retryTransientGCContention(ctx, s.stderr, s.env.Deadlines(), func(ctx context.Context) error {
			return s.attemptMutation(ctx, stamp, fn)
		}, s.reconnect)
	})
}

// attemptMutation runs fn and its DOLT_COMMIT in one transaction, so the
// writes, the branch head and the working set land in a single root update and
// one journal flush makes them durable. The caller holds the commit lock.
//
// The transaction and its commit run on a context the caller cannot cancel, as
// landScratch does: a commit that applied and then read the caller's cancel
// would report a landed write as not landed, and running it again would apply it
// twice. So a cancel stops the attempt up to the commit, through fn's statements
// and the check before it, and past that the commit runs out.
//
// tx.Commit then ends a transaction the DOLT_COMMIT left empty: it writes
// nothing, and it clears the session's explicit-transaction state, which the
// store's one pooled connection would otherwise carry into every later
// statement. The commit step has finished by then, so a failure here is settled
// the way SettleCommitLockRelease settles one. [LAW:no-silent-failure] loud, but
// not a false failure.
func (s *Store) attemptMutation(ctx context.Context, stamp commitStamp, fn func(ctx context.Context, tx *sql.Tx) error) error {
	landing := context.WithoutCancel(ctx)
	tx, err := s.db.BeginTx(landing, nil)
	if err != nil {
		return fmt.Errorf("begin %s tx: %w", stamp.Message, err)
	}
	defer tx.Rollback()
	var heard []owed
	if err := fn(context.WithValue(ctx, hearingKey{}, &heard), tx); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.commitWorkingSetOnce(landing, tx, stamp); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		fmt.Fprintf(s.stderr, "lit: %s: ending its transaction failed after its commit (nothing to redo): %v\n", stamp.Message, err)
	}
	hear(ctx, heard...)
	return nil
}

// rotationReserve is the longest one connection rotation can hold the commit
// lock while the holder in front of its re-open stands still: the new
// engine's open, waited out against a co-resident holder for
// HolderWait, plus the old engine's close, which Store.reconnect runs before
// the open and which takes no context, so HolderWait — bounding only the new
// engine's ping — says nothing about it: the run's engine close reserve
// (d.EngineCloseReserve). The retry reserves it before its rotation.
//
// It bounds the stand-still part, not the wall time. A routine holder that
// took LOCK in the rotation's gap heartbeats through its own open
// (lockHold), and the re-open waits that out too, until the holder reaches
// for this commit lock: a wait in lit, outside its engine, where its
// heartbeat stops (after at most one more, a holdHeartbeatInterval) and
// HolderWait runs. The order doc.go needs still holds, since that
// holder's own commit-lock wait starts only then and runs
// commitLockWaiterBudget, longer than the re-open's by a whole
// HolderWait, which the one late heartbeat's quarter of it fits
// inside. The one commit-lock
// waiter holding no LOCK, `lit snapshots new`'s prune, can fail naming the
// rotating writer when a rotation meets a slow gap-taker's open: a named
// long operation failing the way it already fails.
func rotationReserve(d deadline.Deadlines) time.Duration {
	return d.HolderWait() + d.EngineCloseReserve()
}

// commitLockWaiterBudget is how long a commit-lock waiter lets the holder in
// front of it stand still before giving up: the one home for that figure,
// which the holder states on the lock under its run's deadlines and its
// waiters read there. [LAW:one-source-of-truth]
//
// It is the ordinary holder's whole allowance and nothing more. The ordinary
// holder is a mutation, and the longest one is a mutation that suffered a
// GC-contention rotation: HolderWait for its own work, both runs of
// it (retryTransientGCContention refuses the rotation past that), plus one
// rotation (rotationReserve). Strictly more than an engine open's wait, and
// that order is load-bearing: a rotation re-opens LOCK under the held commit
// lock, and a peer that took LOCK in the gap is by then waiting on this
// lock — the package's tolerated inversion — so the holder's re-open must
// give up first, releasing the commit lock to the peer, rather than both
// failing at once. Every longer hold — a snapshot copy, a restore, a
// retention prune — is not ordinary and fails a waiter naming it, the same
// answer every store lock gives (holdWait).
//
// Derived from the holder's run's deadlines (d), so a contention test that
// hands its holder a short hold is measured against that holder's budget,
// not production's.
func commitLockWaiterBudget(d deadline.Deadlines) time.Duration {
	return d.HolderWait() + rotationReserve(d)
}

// retryTransientGCContention runs operation, and on a transient online-GC
// contention failure rotates the connection once and runs it once more.
// [LAW:single-enforcer] All GC-contention recovery lives here; callers supply
// the rotate effect.
//
// One rotation, and no sleep before it, because both shapes that classify as
// transient are cured by a fresh connection and neither by time. A GC reset
// poisons the one connection that saw it, and the only GC that runs on a live
// store is lit's own DOLT_GC, under this process's commit lock, which rotates
// the connection itself (compactWithinLock); the embedded driver runs no
// auto-GC. A read-only manifest means the engine opened without Dolt's LOCK,
// which a write engine cannot do: its open waits for LOCK (holdWait) and
// fails naming the holder rather than falling back to read-only. So there is
// no settle window to wait through, and a transient failure on the fresh
// connection is a condition another rotation would not change: it surfaces.
// [LAW:no-ambient-temporal-coupling] the open's own wait is the one owner of
// "until the holder lets go"; a sleep here would be a second, unowned one.
//
// Measured 2026-09-27 rather than argued alone, with every call through this
// function logged: 0 of 8,826 calls met a transient failure Dolt produced.
// 8,437 came from the store and cli test suites, every contention test among
// them. 389 came from 960 lit processes contending for one workspace with a
// local remote, in 40 rounds that each started 12 `lit comment add`, 4
// `lit new`, 6 reads, a `lit sync compact` (DOLT_GC, --full every fifth
// round) and a `lit sync push` at once; 14 of those compactions ran. The same
// log recorded every failure the tests inject, so it could see one.
//
// The rotation is refused when the hold would not fit what every commit-lock
// waiter is sized to tolerate (commitLockWaiterBudget). The hold is counted
// from when the commit lock was taken (commitLockHeldSince), not from this
// call, because callers do work under the lock before they get here. The
// check reserves what runs after it: the new engine's open (bounded by
// HolderWait), the PREVIOUS engine's close (d.EngineCloseReserve),
// and the second run, projected at what the first one cost, since it is the
// same operation. The close is the term to be careful about: Store.reconnect
// closes the old engine before pinging the new one, `*sql.DB.Close()` takes
// no context, so no deadline can cut it and HolderWait does not
// cover it. Its cost is reserved rather than bounded, so the hold is "the
// budget, plus at most one engine close". A refused rotation ends the way a
// failed retry does: the manifest never cleared, which is what
// exhaustedContentionError already says.
//
// It is only ever called under the commit lock, since the rotation swaps the
// Store's connection (Store.reconnect), and a context without the lock's
// marker is refused rather than budgeted from a guess.
//
// [LAW:nothing-unseen] A rotation is announced on the operator channel before
// it runs, so a write that recovered here can be told apart from one that
// never needed to.
func retryTransientGCContention(ctx context.Context, stderr io.Writer, d deadline.Deadlines, operation retryOperation, rotate connectionRotator) error {
	heldSince, held := commitLockHeldSince(ctx)
	if !held {
		return errors.New("retryTransientGCContention called without the commit lock held; its rotation swaps the store's connection, which only the lock's holder may do")
	}
	runStart := time.Now()
	err := classifyTransientGCError(operation(ctx))
	if !retryable(err) {
		return err
	}
	firstRun := time.Since(runStart)
	if time.Since(heldSince)+rotationReserve(d)+firstRun >= commitLockWaiterBudget(d) {
		return exhaustedContentionError(err)
	}
	fmt.Fprintf(stderr, "lit: the store connection failed (%v); reopening it and retrying once\n", err)
	if rotateErr := rotate(ctx); rotateErr != nil {
		return rotateErr
	}
	return exhaustedContentionError(classifyTransientGCError(operation(ctx)))
}

// WorkspaceWriteBlockedError is the terminal, cross-process refusal a mutation
// hits when another process holds the embedded Dolt store open for writing: the
// manifest stayed read-only across the entire transient-retry budget, which no
// amount of in-process reconnecting can clear — only the foreign holder releasing
// does. It is the exhausted counterpart to the recoverable ErrTransientGCContention
// (intra-process, clears on retry). [FRAMING:representation] "database is read
// only" maps a lock-holder situation onto a permission one; this type carries the
// holder truth so the CLI renders "another lit process holds this workspace"
// instead of the raw backend line. The backend error is preserved as the cause
// for diagnosis, never dropped. [LAW:no-silent-failure]
type WorkspaceWriteBlockedError struct {
	Cause error
}

func (e WorkspaceWriteBlockedError) Error() string {
	// The holder sentence is the headline; the backend string is demoted to a
	// parenthetical for diagnosis, mirroring the sync-failure contract so the raw
	// "read only" line can never read as the whole (misleading) message.
	return fmt.Sprintf(
		"another lit process is holding this workspace open for writing; the store stayed read-only across every retry, so this write could not proceed (backend detail: %v)",
		e.Cause)
}

// Unwrap preserves the backend cause chain so errors.Is/As still see the
// underlying transient classification for diagnosis, while errors.As at the
// surface recognizes this terminal type first.
func (e WorkspaceWriteBlockedError) Unwrap() error { return e.Cause }

// exhaustedContentionError promotes a manifest-read-only that survived the
// retry into the terminal WorkspaceWriteBlockedError. The discriminator is
// exhaustion: an intra-process online-GC hiccup clears on the rotated
// connection, so a manifest STILL read-only after the rotation is a foreign
// writer holding the store — not a transient this process can clear. A
// persistent GC-reset or any non-manifest error passes through unchanged, so
// only the genuinely cross-process case is reclassified. It promotes only
// what the classifier's verdict calls retryable, so a nonRetryableError (a
// lost push answer) keeps its own headline.
// [LAW:types-are-the-program] the accept/reject decision lives in the type the
// surface dispatches on, not in message-string matching at the CLI.
func exhaustedContentionError(err error) error {
	if retryable(err) && isManifestReadOnlyError(err) {
		return WorkspaceWriteBlockedError{Cause: err}
	}
	return err
}

func (s *Store) commitWorkingSet(ctx context.Context, message string) error {
	// [LAW:single-enforcer] commitWorkingSet is the single mutation boundary that owns transient commit retry behavior.
	// [LAW:one-source-of-truth] A process-shared commit lock at this boundary is the canonical writer serialization mechanism.
	return s.withCommitLock(ctx, func(ctx context.Context) error {
		return retryTransientGCContention(ctx, s.stderr, s.env.Deadlines(), func(ctx context.Context) error {
			return s.commitWorkingSetOnce(ctx, s.db, commitStamp{Message: message})
		}, s.reconnect)
	})
}

// commitWorkingSetOnce is the single function that hands a commit to Dolt, so
// it owns what a valid commit looks like: the message trimmed and never empty,
// and the stamp's optional date/author/allow-empty rendered as DOLT_COMMIT
// flags. A "nothing to commit" outcome is success-with-no-commit — the value
// diff is empty, so there is no change to version (and the reconcile's
// provenance replay leans on exactly this to drop folded commits whose
// projection changed nothing). [LAW:single-enforcer] One trim+default rule and
// one flag rendering for Dolt commits.
func (s *Store) commitWorkingSetOnce(ctx context.Context, q rowQueryer, stamp commitStamp) error {
	if s.commitWorkingSetHookForTest != nil {
		if err := s.commitWorkingSetHookForTest(); err != nil {
			return err
		}
	}
	trimmed := strings.TrimSpace(stamp.Message)
	if trimmed == "" {
		trimmed = "links mutation"
	}
	args := []any{"-Am", trimmed}
	if stamp.AllowEmpty {
		args = append(args, "--allow-empty")
	}
	if !stamp.Date.IsZero() {
		// RFC3339 in UTC is one of Dolt's supported date layouts; formatting in
		// UTC keeps the stored instant independent of this machine's zone.
		args = append(args, "--date", stamp.Date.UTC().Format(time.RFC3339))
	}
	if stamp.Author != "" {
		args = append(args, "--author", stamp.Author)
	}
	// [LAW:single-enforcer] buildProcedureCall owns the CALL-with-N-placeholders
	// spelling; this renders no second copy of it.
	var commitHash string
	err := q.QueryRowContext(ctx, buildProcedureCall("DOLT_COMMIT", len(args)), args...).Scan(&commitHash)
	if err == nil {
		return nil
	}
	normalized := strings.ToLower(err.Error())
	if strings.Contains(normalized, "nothing to commit") {
		return nil
	}
	return wrapCommitWorkingSetError(err)
}

func (s *Store) withCommitLock(ctx context.Context, operation retryOperation) (err error) {
	lockedCtx, release, err := s.acquireCommitLock(ctx)
	if err != nil {
		return err
	}
	// The deferred release must fire on panic too; SettleCommitLockRelease
	// owns how its outcome combines with the operation's.
	defer func() {
		err = SettleCommitLockRelease(s.stderr, err, release())
	}()
	return operation(lockedCtx)
}

// SettleCommitLockRelease combines a commit-locked operation's outcome with
// its release's. A failed operation keeps the release failure joined beside
// it for diagnosis. A succeeded operation is durable — and the hold is gone
// even when the unlock reported an error, because closing the descriptor
// releases an flock and a failed close self-heals at process exit — so
// failing it retroactively would invite the operator to retry a mutation
// that already landed (minting a duplicate issue, re-running a consumed
// restore). The release failure is loud on stderr instead: the reconcile
// prune's established post-durable-success demotion. [LAW:no-silent-failure]
// loud, but not a false failure. [LAW:single-enforcer] Exported so the CLI's
// LockCommitPath spelling settles by the same rule.
func SettleCommitLockRelease(stderr io.Writer, opErr, releaseErr error) error {
	if releaseErr == nil {
		return opErr
	}
	if opErr != nil {
		return errors.Join(opErr, releaseErr)
	}
	fmt.Fprintf(stderr, "lit: commit lock release failed after the operation completed (the hold is gone; nothing to redo): %v\n", releaseErr)
	return nil
}

func (s *Store) acquireCommitLock(ctx context.Context) (context.Context, func() error, error) {
	if _, held := commitLockHeldSince(ctx); held {
		return ctx, func() error { return nil }, nil
	}
	release, err := acquireCommitLockAtPath(ctx, s.stderr, s.env.Deadlines(), s.commitLockStorageDir, s.commitLockPath)
	if err != nil {
		return ctx, nil, err
	}
	return context.WithValue(ctx, commitLockContextKey{}, time.Now()), release, nil
}

// LockCommitPath acquires the writer-exclusion commit lock for the workspace
// at databasePath without requiring an open Store. Callers outside the Store
// (e.g. `lit snapshots new`/`restore`, which must operate without a Dolt SQL
// connection) use this to quiesce concurrent mutations for the duration of a
// filesystem operation. Returns a release function that the caller must defer;
// its error reports a failed unlock or FD close and must not be discarded.
// [LAW:no-silent-failure]
//
// It takes the database path rather than a prepared lock path so that the lock
// file and the directory its holder records live in are drawn from the one
// pair of helpers below. Handed a lock path, this boundary could only recover
// the second fact by inverting the first — a derivation that agrees with
// commitLockPathForDolt today and nothing enforces tomorrow.
// [LAW:one-source-of-truth]
//
// [LAW:single-enforcer] Routes through the same acquireCommitLockAtPath
// primitive Store uses, so writer serialization stays at one boundary.
func LockCommitPath(ctx context.Context, stderr io.Writer, d deadline.Deadlines, databasePath string) (func() error, error) {
	return acquireCommitLockAtPath(ctx, stderr, d, workspaceStorageDir(databasePath), commitLockPathForDolt(databasePath))
}

// CommitLockPath returns the conventional commit-lock path for a workspace's
// Dolt root directory. The lock sits one level above the dolt directory (i.e.
// in the workspace storage dir) so that `lit snapshots restore` — which
// rotates the dolt directory itself — does not move the lock file out from
// under concurrent acquirers. Exposed so callers outside the Store don't
// reconstruct the path independently.
//
// [LAW:one-source-of-truth] The lock-file naming convention lives here; if it
// ever changes, Store and external callers move together.
func CommitLockPath(databasePath string) string {
	return commitLockPathForDolt(databasePath)
}

func commitLockPathForDolt(databasePath string) string {
	// The historical name .links-commit.lock is burned: O_EXCL-era binaries
	// os.Remove that path on release (and on 10-minute age eviction), and an
	// unlink under a live flock splits the lock across two inodes — the next
	// acquirer opens a fresh inode and runs concurrently with the orphaned
	// holder. A name no historical binary ever touches makes that split
	// unrepresentable; do not "restore" the old spelling.
	return filepath.Join(workspaceStorageDir(databasePath), ".links-commit-flock.lock")
}

// acquireCommitLockAtPath takes the exclusive commit flock, waiting out a
// co-resident writer up to the budget it states, and stating the run's own. Liveness needs no probe: the
// hold dies with its holder's file description, so acquisition succeeding IS
// the proof every prior holder is gone — and nothing here can evict a live
// one. Release unlocks the holder's own descriptor and never touches the lock
// file's path, so releasing yours cannot free anyone else's.
//
// [LAW:parse-dont-validate] acquireStoreLock stamps contention with
// ErrWorkspaceBusy; this boundary only adds the commit-specific operator
// guidance, so errors.Is(err, ErrWorkspaceBusy) discriminates commit
// contention exactly as it does every other store lock's.
func acquireCommitLockAtPath(ctx context.Context, stderr io.Writer, d deadline.Deadlines, storageDir, lockPath string) (func() error, error) {
	release, err := acquireStoreLock(ctx, stderr, storageDir, lockPath, true,
		holderStatement{standStill: commitLockWaiterBudget(d)}, judgedByHolder(commitLockWaiterBudget(deadline.Shipped())))
	if err != nil {
		return nil, wrapCommitLockContention(err)
	}
	return release, nil
}

// wrapCommitLockContention attaches the commit lock's operator guidance to a
// contention outcome, preserving the errors.Is(err, ErrWorkspaceBusy)
// discriminator; every other error — cancellation included — passes through
// untouched. Its own unit because the guidance text must never dress a
// non-contention failure. [LAW:no-silent-failure]
func wrapCommitLockContention(err error) error {
	if errors.Is(err, ErrWorkspaceBusy) {
		return fmt.Errorf("another lit process is writing to this workspace (a concurrent mutation or snapshot still running); retry after it completes: %w", err)
	}
	return err
}

type transientGCContentionError struct {
	err error
}

func (e transientGCContentionError) Error() string {
	return e.err.Error()
}

func (e transientGCContentionError) Unwrap() error {
	return e.err
}

func (e transientGCContentionError) Is(target error) bool {
	return target == ErrTransientGCContention
}

func wrapCommitWorkingSetError(err error) error {
	wrapped := fmt.Errorf("dolt commit working set: %w", err)
	if !isTransientGCContentionError(err) {
		return wrapped
	}
	// [LAW:one-source-of-truth] Store commit wrapping is the canonical transient classifier for online-GC contention failures.
	return transientGCContentionError{err: wrapped}
}

// nonRetryableError is a failure after the operation's effect may have left
// this store: a leased edit whose push's answer was lost, which the remote
// may have taken. Running the operation again would judge the remote afresh
// on a view that push made stale, and report that judgment in place of the
// effect, so it is never retried, whatever its text.
type nonRetryableError struct{ err error }

func (e nonRetryableError) Error() string { return e.err.Error() }

func (e nonRetryableError) Unwrap() error { return e.err }

// classifyTransientGCError is the retry's verdict on an operation's failure:
// online-GC contention, typed or in Dolt's text, comes back as a
// transientGCContentionError at its top, and anything else, a
// nonRetryableError whatever its chain holds among them, comes back as it
// was. [LAW:single-enforcer] the one place the marker is read.
func classifyTransientGCError(err error) error {
	switch {
	case err == nil, errors.As(err, new(nonRetryableError)):
		return err
	case retryable(err):
		return err
	case errors.Is(err, ErrTransientGCContention), isTransientGCContentionError(err):
		return transientGCContentionError{err: err}
	}
	return err
}

// retryable reads the verdict classifyTransientGCError returned: its type at
// the top, never a transient class deeper in the chain, which a
// nonRetryableError may wrap.
func retryable(classified error) bool {
	_, ok := classified.(transientGCContentionError)
	return ok
}

// isTransientGCContentionError is the single predicate deciding whether a raw
// Dolt error is recoverable online-GC contention. The two shapes are distinct
// symptoms of the same cause, kept as single-purpose predicates and composed
// here. [LAW:decomposition] [LAW:single-enforcer]
func isTransientGCContentionError(err error) bool {
	return isManifestReadOnlyError(err) || isOnlineGCResetError(err)
}

func isManifestReadOnlyError(err error) bool {
	if err == nil {
		return false
	}
	normalized := strings.ToLower(err.Error())
	return strings.Contains(normalized, "cannot update manifest") && strings.Contains(normalized, "read only")
}

// isOnlineGCResetError matches Dolt's online-GC connection invalidation
// (ErrServerPerformedGC). It requires the GC-specific phrase so the unrelated
// cluster-role transition error — which also says "please reconnect" — is not
// misclassified as transient. [FRAMING:representation]
func isOnlineGCResetError(err error) bool {
	if err == nil {
		return false
	}
	normalized := strings.ToLower(err.Error())
	return strings.Contains(normalized, "online garbage collection") && strings.Contains(normalized, "reconnect")
}
