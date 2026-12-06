package store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/deadline"

	"github.com/cenkalti/backoff/v4"
	"github.com/dolthub/dolt/go/libraries/doltcore/dbfactory"
	"github.com/dolthub/dolt/go/libraries/doltcore/doltdb"
	"github.com/dolthub/dolt/go/libraries/doltcore/ref"
	"github.com/dolthub/dolt/go/libraries/utils/filesys"
	"github.com/dolthub/dolt/go/store/hash"
	"github.com/dolthub/dolt/go/store/nbs"
	"github.com/dolthub/dolt/go/store/types"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// PushedHeadRecord is what RecordPushedHead did to the tracking ref: moved it
// to the pushed head, or found it already carrying that head (or a descendant
// of it) and left it alone. [LAW:types-are-the-program] the two outcomes are
// both successes and a caller logging the cycle must tell them apart.
type PushedHeadRecord int

const (
	// PushedHeadMoved: the ref now names the pushed head.
	PushedHeadMoved PushedHeadRecord = iota + 1
	// PushedHeadCarried: the ref already named the pushed head or a descendant
	// of it — a push or a fetch on the live store landed while the clone's
	// push was in flight — so the ref was left where it was. A record is a
	// push's bookkeeping arriving late; it never moves the ref backwards.
	PushedHeadCarried
)

func (r PushedHeadRecord) String() string {
	switch r {
	case PushedHeadMoved:
		return "moved"
	case PushedHeadCarried:
		return "carried"
	}
	return "unrecorded"
}

// ErrHoldCut marks a hold on the live store (holdForRefWrite's) that ran
// past its caller's budget and was cut. It is the discriminator a caller
// reads to say "the budget, not the work"; the mirror's trail does, in a
// wording that is the mirror's. [LAW:one-source-of-truth]
var ErrHoldCut = errors.New("hold on the live store cut at its budget")

// ErrReceivedRefsNotRecorded marks a RecordPushedHead whose ref write landed
// and whose received-refs write did not: the push's bookkeeping stands, and
// what is lost is only the next automatic receive's skip.
var ErrReceivedRefsNotRecorded = errors.New("received-refs record not written, so the next automatic receive fetches")

// RecordPushedHead records, on the store at doltRootDir, what a push run from
// a clone of it established at the peer: the remote-tracking ref
// `remotes/<remote>/<branch>` is set to head — the commit the clone pushed as
// HEAD:<branch> — exactly as a push from this store would have left it. Dolt's
// own push does this last step on the pushing store (SetHeadToCommit on the
// remote ref, env/actions/remotes.go); when the push runs from a clone, the
// clone gets that update and the live store does not, so this carries it back.
//
// It contacts no network and opens no SQL engine. The chunk store is opened
// directly through dolt's own loader with the same journal and lock semantics
// the engine uses (journaling on, singleton cache off, fail-fast on the journal
// lock so the wait is this package's bounded retry and not dolt's read-only
// fallback), the one ref is moved, and the store is closed — the whole hold
// is a few file reads and one journal append. Order of acquisition is the
// package's declared one: workspace shared, then Dolt's LOCK (taken by the
// open, waited out for HolderWait like any write open), then
// the commit lock for the write.
//
// The hold — everything from the open's success to the ref write — runs under
// the run's mirror hold (deadlines.MirrorHold), the same deadline the clone
// step runs under: the lock
// waits before it are waiting, not holding, and a ref write still running at
// the budget is a stalled one. A cut is returned wrapping ErrHoldCut.
// [LAW:no-ambient-temporal-coupling]
//
// Why it exists: the on-change mirror pushes from a clone so the live store is
// held for the clone step rather than the network round trip. Left alone,
// every freshness read on the live store — the staleness banner's "N local
// change(s) not pushed", `lit doctor`'s ahead count — would report pushed
// commits as unpushed until the next fetch, on every read command, for up to
// the receive interval. The tracking ref stays the one source of "where the
// remote is"; this is the push's own bookkeeping moved to the store that owns
// the ref. [LAW:one-source-of-truth]
//
// The ref only ever moves forward. Nothing serializes the clone's push against
// the live store's own network traffic — an explicit `lit sync push` or a
// automatic receive runs while the clone's push is in flight — so
// by the time this runs the ref may already name a descendant of head: the
// explicit push landed a later commit, or a fetch brought a peer's. Setting
// it back to head would have every freshness read report that later commit
// as unpushed, the exact false report this record exists to remove. So the
// ref is compared first: at head or past it, it is left alone and the record
// reports PushedHeadCarried. A ref that has diverged from head — the remote
// was rewritten under the clone — is refused rather than guessed at; the next
// fetch settles it. [LAW:no-silent-failure]
//
// head must be a commit this store already holds — it was cloned from here —
// so a hash the store does not hold is refused, and that refusal surfaces as
// the error. [LAW:no-silent-failure]
//
// receivedRefs, when non-nil, is the received-refs record the push proved: the
// advertisement it left the remote showing (internal/cli/sync_receive_ask.go
// owns its bytes and the proof). It is written here, inside the workspace
// hold and after the ref write has closed cleanly, for two reasons. The hold
// is what keeps a rotation of the Dolt directory from landing between the
// push's bookkeeping and the record, which would let the record describe a
// directory that was swapped out. And the record says "this store holds what
// the remote advertises", so the next receive skips its fetch: written over a
// ref that failed to move or failed to flush, it would stop that fetch from
// ever repairing the ref. It is written only when the ref ends at head; a ref
// already past head was carried there by something that recorded a newer
// advertisement. A nil record leaves the one on disk standing.
// [LAW:one-source-of-truth]
func RecordPushedHead(ctx context.Context, stderr io.Writer, deadlines deadline.Deadlines, doltRootDir string, remote storage.RemoteName, branch string, head string, receivedRefs []byte) (record PushedHeadRecord, err error) {
	root, err := validateDoltRootDir(doltRootDir)
	if err != nil {
		return 0, err
	}
	trimmedBranch, err := requireSyncArg("branch", branch)
	if err != nil {
		return 0, err
	}
	trimmedHead := strings.TrimSpace(head)
	if !isDoltCommitHash(trimmedHead) {
		return 0, fmt.Errorf("record pushed head: %q is not a Dolt commit hash", head)
	}
	releaseWorkspace, err := acquireLiveStoreHold(ctx, stderr, deadlines, root)
	if err != nil {
		return 0, err
	}
	defer func() { err = errors.Join(err, releaseWorkspace()) }()
	record, atHead, err := settlePushedHead(ctx, stderr, deadlines, root, remote, trimmedBranch, trimmedHead)
	if err != nil {
		return 0, err
	}
	// The record is written only once the ref write has closed cleanly, and
	// only when the ref ends at the pushed head: a ref already past it was
	// carried there by a later push or fetch, which recorded something newer
	// than this push's advertisement. [LAW:dataflow-not-control-flow] exception:
	// a nil record, or a ref past head, leaves the record on disk standing.
	if receivedRefs != nil && atHead {
		if writeErr := WriteReceivedRefs(root, receivedRefs); writeErr != nil {
			return record, fmt.Errorf("%w: pushed head %s recorded (%s): %w", ErrReceivedRefsNotRecorded, trimmedHead, record, writeErr)
		}
	}
	return record, nil
}

// settlePushedHead is RecordPushedHead's ref write: the one ref comparison and
// move, run inside holdForRefWrite. atHead reports whether the ref now names
// head, moved there or already there, as against left on a descendant of it.
func settlePushedHead(ctx context.Context, stderr io.Writer, deadlines deadline.Deadlines, root string, remote storage.RemoteName, trimmedBranch, trimmedHead string) (record PushedHeadRecord, atHead bool, err error) {
	err = holdForRefWrite(ctx, stderr, deadlines, root, engineWriteRoutine, deadlines.MirrorHold(), func(holdCtx context.Context, ddb *doltdb.DoltDB) error {
		trackingRef := ref.NewRemoteRef(remote.String(), trimmedBranch)
		pushedCommit, err := readFullCommit(holdCtx, ddb, hash.Parse(trimmedHead))
		if err != nil {
			return fmt.Errorf("record pushed head %s: this store does not hold it as a commit: %w", trimmedHead, err)
		}
		// CanFastForward answers four ways for an existing ref: (true, nil) when
		// the ref is a strict ancestor of head, ErrUpToDate when it IS head,
		// ErrIsAhead when head is a strict ancestor of the ref, and (false, nil)
		// when the two share an ancestor that is neither — divergence. Any other
		// error is the comparison itself failing (a cut hold, an I/O fault, no
		// common ancestor) and says nothing about where the ref stands. An absent
		// ref answers (true, nil) — the first push.
		canMove, ffErr := ddb.CanFastForward(holdCtx, trackingRef, pushedCommit)
		switch {
		case errors.Is(ffErr, doltdb.ErrUpToDate):
			record, atHead = PushedHeadCarried, true
			return nil
		case errors.Is(ffErr, doltdb.ErrIsAhead):
			record, atHead = PushedHeadCarried, false
			return nil
		case ffErr != nil:
			return fmt.Errorf("record pushed head %s on remotes/%s/%s: compare the ref with the pushed head: %w", trimmedHead, remote, trimmedBranch, ffErr)
		case !canMove:
			return fmt.Errorf("record pushed head %s on remotes/%s/%s: the ref has diverged from the pushed head (the remote was rewritten under the clone); the next fetch settles it", trimmedHead, remote, trimmedBranch)
		}
		if setErr := ddb.SetHead(holdCtx, trackingRef, hash.Parse(trimmedHead)); setErr != nil {
			return fmt.Errorf("record pushed head %s on remotes/%s/%s: %w", trimmedHead, remote, trimmedBranch, setErr)
		}
		record, atHead = PushedHeadMoved, true
		return nil
	})
	if err != nil {
		return 0, false, err
	}
	return record, atHead, nil
}

// acquireLiveStoreHold is what a write to the live store from outside its
// engine takes before holdForRefWrite: the same shared hold every reader of
// the Dolt directory takes, so a rotator (snapshots restore, adopt) cannot
// swap the directory under the open, on a workspace that is initialized and
// has no adopt pending. The caller releases it once everything it writes
// under the workspace has landed. [LAW:single-enforcer]
func acquireLiveStoreHold(ctx context.Context, stderr io.Writer, d deadline.Deadlines, root string) (func() error, error) {
	return holdLiveStore(ctx, stderr, d, root, judgedByCoResidentHolder())
}

// holdLiveStore is acquireLiveStoreHold with the patience of its shared hold
// stated: a reader that must answer at once refuses a rebuilding holder
// instead of waiting it out.
func holdLiveStore(ctx context.Context, stderr io.Writer, d deadline.Deadlines, root string, patience lockPatience) (func() error, error) {
	release, err := holdWorkspaceShared(ctx, stderr, d, root, patience)
	if err != nil {
		return nil, err
	}
	if err := requireInitializedWorkspace(root); err != nil {
		return nil, errors.Join(err, release())
	}
	if err := requireNoPendingAdopt(root); err != nil {
		return nil, errors.Join(err, release())
	}
	return release, nil
}

// readFullCommit reads the commit at addr, refusing a ghost commit, which a
// shallow clone holds by hash alone with no root value or metadata to read.
// [LAW:one-source-of-truth] the one place a ghost is refused.
func readFullCommit(ctx context.Context, ddb *doltdb.DoltDB, addr hash.Hash) (*doltdb.Commit, error) {
	optional, err := ddb.ReadCommit(ctx, addr)
	if err != nil {
		return nil, err
	}
	commit, ok := optional.ToCommit()
	if !ok {
		return nil, fmt.Errorf("the store holds %s only as a ghost commit", addr)
	}
	return commit, nil
}

// refuseLOCKUnderCommitLock is the package's lock order where a write from
// outside the engine takes Dolt's LOCK: before the commit lock or not at all.
// holdForRefWrite and withEngineClosed, the two places that take LOCK for
// such a write, both ask it before they take or give up anything. The follow
// and the history bound reach those places only on the runs that rewrite
// history, so they ask it on entry too: a caller holding the commit lock is
// refused on every run, not only on the rare one that re-roots.
// [LAW:single-enforcer]
func refuseLOCKUnderCommitLock(ctx context.Context) error {
	if since, held := commitLockHeldSince(ctx); held {
		return fmt.Errorf("the commit lock is held (since %s), and this write takes Dolt's LOCK, which is taken before the commit lock or not at all", since.Format("15:04:05.000"))
	}
	return nil
}

// holdForRefWrite is the one hold a write to the live store from outside its
// engine takes: the chunk-store open (Dolt's LOCK, waited out like any write
// open), the commit lock, and write, all released before it returns. The
// mirror's pushed-head record, the receive's landing of a fetch and a re-root
// all run through it, so they cannot drift on the lock order.
// [LAW:single-enforcer]
//
// The hold — everything from the open's success to the end of write — runs
// under budget: the lock waits before it are waiting, not holding. A cut is
// returned wrapping ErrHoldCut. What the budget is sized against is the
// caller's to say, because the writes' costs differ in kind: a ref write is one
// journal append, a landing copies whatever the remote moved, a re-root
// rewrites the history the bound keeps. The caller
// holds the workspace shared lock around it, so a rotation of the Dolt
// directory cannot land inside the hold.
//
// access is the hold's kind (engineAccess), the caller's to state because only
// the caller knows its write: a ref write is routine and heartbeats while it
// works, a landing or a re-root grows with what it carries and stays long.
// [LAW:types-are-the-program]
//
// The handle has no SQL connection for executingConnector to watch, so the
// hold's engine work is bracketed here: the load, the write and the close. The
// commit-lock wait between them is not engine work, so a handle waiting on a
// rotating writer's commit lock sends no heartbeat after the one its load
// earned (lockHold.tick).
func holdForRefWrite(ctx context.Context, stderr io.Writer, d deadline.Deadlines, root string, access engineAccess, budget time.Duration, write func(holdCtx context.Context, ddb *doltdb.DoltDB) error) (err error) {
	if err := refuseLOCKUnderCommitLock(ctx); err != nil {
		return err
	}
	hold := newLockHold(ctx, stderr, d, root, access, &longPhase{})
	ddb, releaseRecord, err := openChunkStoreForRefWrite(ctx, root, hold)
	if err != nil {
		return err
	}
	defer func() {
		// The record retires first, then Close releases Dolt's LOCK; a
		// failure in either is the caller's to hear.
		// The hold ends after the close, which Dolt's Released has usually
		// already ended. [LAW:no-silent-failure]
		recordErr := releaseRecord()
		closeErr := withinErr(hold, ddb.Close)
		hold.end()
		err = errors.Join(err, recordErr, closeErr)
	}()
	// The hold starts here: the open above took LOCK. Registered after the
	// Close defer so it runs first and the cut is stamped on the error the
	// hold produced, not on a Close failure after it.
	holdCtx, cancelHold := context.WithTimeout(ctx, budget)
	defer cancelHold()
	defer func() {
		if err != nil && holdCtx.Err() != nil && ctx.Err() == nil {
			err = fmt.Errorf("%w: %w", ErrHoldCut, err)
		}
	}()
	// Commit lock AFTER the open took LOCK — the package's order. It excludes
	// a writer mid-mutation whose GC-contention reconnect has momentarily
	// dropped LOCK (doc.go's tolerated inversion); LOCK alone would let this
	// write land inside that gap.
	releaseCommit, err := acquireCommitLockAtPath(holdCtx, stderr, d, workspaceStorageDir(root), commitLockPathForDolt(root))
	if err != nil {
		return err
	}
	defer func() {
		err = SettleCommitLockRelease(stderr, err, releaseCommit())
	}()
	return withinErr(hold, func() error { return write(holdCtx, ddb) })
}

// openChunkStoreForRefWrite opens the workspace's Dolt database without a SQL
// engine, with the open semantics every lit write engine has: the chunk
// journal on (the store is journaled; a non-journaling open refuses it),
// dolt's in-process singleton cache off (so this handle's lifetime and its
// LOCK hold are one fact), and fail-fast on LOCK contention, which this
// package then retries under the same wait a write engine open uses — so a
// mirror or command holding the store is waited out for exactly
// HolderWait and no longer, and a holder that outlasts it is named.
// [LAW:one-source-of-truth] the wait is the write open's wait, not a second
// figure. The open records this process as LOCK's holder for the life of
// the handle (recordLockHolder, wrapping a no-op release since the hold
// itself ends when the handle closes), exactly as a write engine does; the
// returned release retires the record and must run before the handle closes.
//
// Each load runs under hold (lockHold.under) and inside its executing
// bracket, so the hold announces the instant Dolt takes LOCK and its open
// after that counts as the hold's work, and the hold's wait (lockHold.wait)
// is the retry policy, so the value that waited reports the wait.
func openChunkStoreForRefWrite(ctx context.Context, root string, hold *lockHold) (*doltdb.DoltDB, func() error, error) {
	nomsDir := filepath.Join(root, doltDatabaseName, dbfactory.DoltDataDir)
	urlStr := "file://" + filepath.ToSlash(nomsDir)
	var ddb *doltdb.DoltDB
	open := func() error {
		params := map[string]any{
			dbfactory.ChunkJournalParam:             struct{}{},
			dbfactory.DisableSingletonCacheParam:    struct{}{},
			dbfactory.FailOnJournalLockTimeoutParam: struct{}{},
		}
		opened, err := within(hold, func() (*doltdb.DoltDB, error) {
			return doltdb.LoadDoltDBWithParams(hold.under(ctx), types.Format_Default, urlStr, filesys.LocalFS, params)
		})
		if err != nil {
			if errors.Is(err, nbs.ErrDatabaseLocked) {
				return err
			}
			return backoff.Permanent(err)
		}
		ddb = opened
		return nil
	}
	openErr := backoff.Retry(open, backoff.WithContext(hold.wait, ctx))
	hold.reportWait(ctx, openErr)
	if err := wrapEngineOpenContention(openErr, root); err != nil {
		hold.end()
		return nil, nil, fmt.Errorf("open dolt chunk store at %s: %w", nomsDir, err)
	}
	return ddb, hold.retire, nil
}
