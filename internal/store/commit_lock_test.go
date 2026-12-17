package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/deadline"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/suiteenv"
)

// TestAcquireCommitLockNeverEvictsLiveHolderByAge: the lock is held by flock,
// so the file's age carries no meaning at all — a backdated lock file with a
// live holder must block a second acquirer until that holder releases, and
// nothing may remove the hold out from under it.
func TestAcquireCommitLockNeverEvictsLiveHolderByAge(t *testing.T) {
	t.Parallel()
	lockPath := filepath.Join(t.TempDir(), ".links-commit.lock")
	s := &Store{env: testEnv(), commitLockPath: lockPath, commitLockStorageDir: storageDirOf(lockPath)}

	holderRelease, err := acquireStoreLock(context.Background(), testStderr(), storageDirOf(lockPath), lockPath, true, suiteHolder(), refuseHeld)
	if err != nil {
		t.Fatalf("holder acquisition error = %v", err)
	}

	// Cross the historical 10-minute age-eviction cutoff; a live flock must
	// remain held regardless of the lock file's age.
	backdated := time.Now().Add(-11 * time.Minute)
	if err := os.Chtimes(lockPath, backdated, backdated); err != nil {
		t.Fatalf("Chtimes(lock) error = %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, _, err := s.acquireCommitLock(ctx); err == nil {
		t.Fatal("acquireCommitLock() succeeded against a live holder; age-based eviction is back")
	}

	// The contender's failed attempts must not have broken the holder's hold.
	if _, err := acquireStoreLock(context.Background(), testStderr(), storageDirOf(lockPath), lockPath, true, suiteHolder(), refuseHeld); !errors.Is(err, ErrWorkspaceBusy) {
		t.Fatalf("probe after failed contender = %v, want ErrWorkspaceBusy (hold intact)", err)
	}

	if err := holderRelease(); err != nil {
		t.Fatalf("holder release error = %v", err)
	}
	lockedCtx, release, err := s.acquireCommitLock(context.Background())
	if err != nil {
		t.Fatalf("acquireCommitLock() after holder release error = %v", err)
	}
	if _, held := commitLockHeldSince(lockedCtx); !held {
		t.Fatal("acquireCommitLock() did not set commit lock context value")
	}
	if err := release(); err != nil {
		t.Fatalf("release error = %v", err)
	}
}

// TestAcquireCommitLockIgnoresDeadResidue pins the other half of the flock
// contract: a leftover lock file with no living holder — an old binary's PID
// payload, an ancient mtime, any content at all — is not a lock. Acquisition
// succeeds immediately with no staleness classification and no reclamation
// step, because absence of a kernel hold IS the death certificate.
func TestAcquireCommitLockIgnoresDeadResidue(t *testing.T) {
	t.Parallel()
	lockPath := filepath.Join(t.TempDir(), ".links-commit.lock")
	if err := os.WriteFile(lockPath, []byte("99999\n"), 0o600); err != nil {
		t.Fatalf("WriteFile(lock) error = %v", err)
	}
	ancient := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(lockPath, ancient, ancient); err != nil {
		t.Fatalf("Chtimes(lock) error = %v", err)
	}
	s := &Store{env: testEnv(), commitLockPath: lockPath, commitLockStorageDir: storageDirOf(lockPath)}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, release, err := s.acquireCommitLock(ctx)
	if err != nil {
		t.Fatalf("acquireCommitLock() over dead residue error = %v", err)
	}
	if err := release(); err != nil {
		t.Fatalf("release error = %v", err)
	}

	// Release frees the hold for the next acquirer; the file itself persists
	// (an flock release never removes the path, so it cannot delete a lock
	// file a newer holder has already re-locked).
	if _, err := os.Stat(lockPath); err != nil {
		t.Fatalf("lock file should persist after release, stat err = %v", err)
	}
	probeRelease, err := acquireStoreLock(context.Background(), testStderr(), storageDirOf(lockPath), lockPath, true, suiteHolder(), refuseHeld)
	if err != nil {
		t.Fatalf("probe after release error = %v (lock should be free)", err)
	}
	if err := probeRelease(); err != nil {
		t.Fatalf("probe release error = %v", err)
	}
}

// TestWrapCommitLockContention pins the commit lock's contention boundary:
// budget exhaustion (acquireStoreLock's ErrWorkspaceBusy) gains the
// commit-specific operator guidance with the errors.Is discriminator intact,
// and every other failure — a cancellation above all — passes through
// untouched, so "retry after it completes" can never dress an abort. The
// mapping is tested directly rather than by exhausting the real ~15-minute
// budget: the budget is part of the lock's declared identity, not a knob,
// and TestAcquireCommitLockNeverEvictsLiveHolderByAge already proves a live
// holder drives this path's acquisition into contention.
func TestWrapCommitLockContention(t *testing.T) {
	t.Parallel()
	wrapped := wrapCommitLockContention(ErrWorkspaceBusy)
	if !errors.Is(wrapped, ErrWorkspaceBusy) {
		t.Fatalf("wrapped contention lost the ErrWorkspaceBusy discriminator: %v", wrapped)
	}
	if !strings.Contains(wrapped.Error(), "another lit process is writing to this workspace") {
		t.Fatalf("wrapped contention missing operator guidance: %v", wrapped)
	}

	cancellation := context.Canceled
	if got := wrapCommitLockContention(cancellation); got != cancellation {
		t.Fatalf("non-contention error must pass through untouched, got %v", got)
	}
}

// TestSettleCommitLockRelease pins the settle rule for a commit-locked
// operation's release: a release failure joins beside an operation failure
// for diagnosis, but after a durable success it demotes (loud on stderr,
// nil return) — failing a mutation that already landed would invite the
// operator to retry it into a duplicate.
func TestSettleCommitLockRelease(t *testing.T) {
	t.Parallel()
	opErr := errors.New("operation failed")
	relErr := errors.New("release failed")

	if got := SettleCommitLockRelease(testStderr(), nil, nil); got != nil {
		t.Fatalf("settle(nil, nil) = %v, want nil", got)
	}
	if got := SettleCommitLockRelease(testStderr(), opErr, nil); got != opErr {
		t.Fatalf("settle(opErr, nil) = %v, want opErr untouched", got)
	}
	joined := SettleCommitLockRelease(testStderr(), opErr, relErr)
	if !errors.Is(joined, opErr) || !errors.Is(joined, relErr) {
		t.Fatalf("settle(opErr, relErr) = %v, want both joined", joined)
	}
	if got := SettleCommitLockRelease(testStderr(), nil, relErr); got != nil {
		t.Fatalf("settle(nil, relErr) = %v, want nil — a durable success must not report as failure", got)
	}
}

// TestATransientCommitFailureRerunsTheMutationOnce pins that a mutation and its
// commit are one atomic step: when DOLT_COMMIT fails transiently the mutation's
// writes roll back and the retry re-runs the body on the state it first read.
// A write that outlived the failure would meet its own row on the retry — for
// CreateIssue, the in-tx collision check would mint a SECOND issue under a
// higher nonce — so the discriminating assertion is that exactly one issue
// exists afterward beyond the epic it is filed into.
func TestATransientCommitFailureRerunsTheMutationOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)

	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Sync epic"), Lane: storage.DefaultLane, Topic: "sync", IssueType: "epic"})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}

	fires := 0
	st.commitWorkingSetHookForTest = func() error {
		fires++
		if fires == 1 {
			return transientGCContentionError{err: errors.New("simulated: this connection was established when this server performed an online garbage collection. please reconnect.")}
		}
		return nil
	}

	created, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("survives a commit retry"), Lane: storage.DefaultLane, Topic: "sync", ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue() error = %v", err)
	}
	if created.ID == "" {
		t.Fatalf("CreateIssue() returned an empty id")
	}
	if fires < 2 {
		t.Fatalf("the commit ran %d time(s); want the transient failure to have forced a retry", fires)
	}
	st.commitWorkingSetHookForTest = nil

	count, err := st.LocalIssueCount(ctx)
	if err != nil {
		t.Fatalf("LocalIssueCount() error = %v", err)
	}
	if count != 2 {
		t.Fatalf("LocalIssueCount() = %d, want exactly 2 (the epic and the one task) — more means a write outlived the failed commit", count)
	}
}

// TestADoltCommitThatFailsLeavesNothing pins the atomic step against Dolt itself
// refusing the commit, inside the CALL: the write is gone, the working set is
// clean, and the connection still commits.
func TestADoltCommitThatFailsLeavesNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)

	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("before"), Lane: storage.DefaultLane, Topic: "sync", IssueType: "epic"})
	if err != nil {
		t.Fatalf("CreateIssue() error = %v", err)
	}

	refused := commitStamp{Message: "refused", Author: "not a name and email"}
	err = st.withStampedMutation(ctx, refused, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE issues SET title = 'after' WHERE id = ?`, epic.ID)
		return err
	})
	if err == nil {
		t.Fatal("withStampedMutation() with a malformed author returned nil; want DOLT_COMMIT's refusal")
	}

	got, err := st.GetIssue(ctx, epic.ID)
	if err != nil {
		t.Fatalf("GetIssue() error = %v", err)
	}
	if got.Title != "before" {
		t.Fatalf("title = %q after a refused commit, want the write rolled back", got.Title)
	}
	var dirty int
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM dolt_status`).Scan(&dirty); err != nil {
		t.Fatalf("read dolt_status: %v", err)
	}
	if dirty != 0 {
		t.Fatalf("dolt_status holds %d row(s) after a refused commit, want a clean working set", dirty)
	}

	if _, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("next write"), Lane: storage.DefaultLane, Topic: "sync", IssueType: "epic"}); err != nil {
		t.Fatalf("CreateIssue() after a refused commit error = %v", err)
	}
}

// TestACancelDuringACommitIsNotAFailure pins that a write which stands is
// reported as standing: the commit runs out, the observers hear it, and the
// answer reads what landed. An error here would invite the operator to run a
// mutation that already landed a second time.
func TestACancelDuringACommitIsNotAFailure(t *testing.T) {
	t.Parallel()
	st := openIssueStore(t, context.Background())

	epic, err := st.CreateIssue(context.Background(), storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("before"), Lane: storage.DefaultLane, Topic: "sync", IssueType: "epic"})
	if err != nil {
		t.Fatalf("CreateIssue() error = %v", err)
	}
	heard := false
	st.ObserveChanges(func(storage.Change, model.Issue) { heard = true })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st.commitWorkingSetHookForTest = func() error {
		cancel()
		return nil
	}
	after := "after"
	applied, err := st.Apply(ctx, epic.ID, storage.Change{Fields: storage.UpdateIssueInput{Title: &after}})
	st.commitWorkingSetHookForTest = nil
	if err != nil {
		t.Fatalf("Apply() cancelled during its commit error = %v, want nil", err)
	}
	if applied.Issue.Title.Raw() != after {
		t.Fatalf("Apply() answered title %q, want the landed write", applied.Issue.Title)
	}
	if !heard {
		t.Fatal("the observers were not told of a write that stands")
	}

	got, err := st.GetIssue(context.Background(), epic.ID)
	if err != nil {
		t.Fatalf("GetIssue() error = %v", err)
	}
	if got.Title.Raw() != after {
		t.Fatalf("title = %q, want the landed write", got.Title)
	}
}

// A create cancelled during its commit stands, and is answered with what it
// inherits from the epic it was filed under: the inherited labels are read
// after the commit, and the caller's cancel must not turn the create into a
// failure that a retry would file a second time.
func TestACancelDuringACreateIsNotAFailure(t *testing.T) {
	t.Parallel()
	st := openIssueStore(t, context.Background())
	epic, err := st.CreateIssue(context.Background(), storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic"), Lane: storage.DefaultLane, Topic: "sync", IssueType: "epic", Labels: []string{"perf"}})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st.commitWorkingSetHookForTest = func() error {
		cancel()
		return nil
	}
	created, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Child"), Lane: storage.DefaultLane, Topic: "sync", IssueType: "task", ParentID: epic.ID})
	st.commitWorkingSetHookForTest = nil
	if err != nil {
		t.Fatalf("CreateIssue() cancelled during its commit error = %v, want nil", err)
	}
	if len(created.Inherited) != 1 || created.Inherited[0].From != epic.ID || !slices.Equal(created.Inherited[0].Labels, []model.Text{"perf"}) {
		t.Fatalf("CreateIssue() answered inherited %v, want perf from %s", created.Inherited, epic.ID)
	}
}

// TestAWriteLeavesTheManifestAlone pins what the fork's patch 18 gives lit (see
// FORKS.md), so a repin that loses it fails here rather than as slow writes in a
// slow-flush window: a root commit reaches the journal alone, and neither the
// open nor the close around it rewrites the manifest.
func TestAWriteLeavesTheManifestAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := migratedDoltDir(t)

	writeOnce := func(title string) {
		t.Helper()
		st, err := Open(ctx, testEnv(), testStderr(), dir, "test-workspace-id")
		if err != nil {
			t.Fatalf("Open() error = %v", err)
		}
		if _, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle(title), Lane: storage.DefaultLane, Topic: "sync", IssueType: "epic"}); err != nil {
			t.Fatalf("CreateIssue() error = %v", err)
		}
		if err := st.Close(); err != nil {
			t.Fatalf("Close() error = %v", err)
		}
	}
	manifest := filepath.Join(nomsDir(dir), "manifest")

	writeOnce("first")
	before, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	writeOnce("second")
	after, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	if string(before) != string(after) {
		t.Fatalf("a write rewrote the manifest:\nbefore %s\nafter  %s", before, after)
	}
}

// TestAMutationLeavesItsConnectionInAutocommit pins the session a landed mutation
// hands back: a statement on the one pooled connection commits by itself, so it
// reaches a fresh connection. A session still inside an explicit transaction
// would hold it back in its own memory and drop it at the rotation.
func TestAMutationLeavesItsConnectionInAutocommit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)

	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("before"), Lane: storage.DefaultLane, Topic: "sync", IssueType: "epic"})
	if err != nil {
		t.Fatalf("CreateIssue() error = %v", err)
	}
	if err := st.ExecRawForTest(ctx, `UPDATE issues SET title = 'after' WHERE id = ?`, epic.ID); err != nil {
		t.Fatalf("raw update: %v", err)
	}
	if err := st.withCommitLock(ctx, st.reconnect); err != nil {
		t.Fatalf("reconnect() error = %v", err)
	}

	got, err := st.GetIssue(ctx, epic.ID)
	if err != nil {
		t.Fatalf("GetIssue() error = %v", err)
	}
	if got.Title != "after" {
		t.Fatalf("title = %q on a fresh connection, want the autocommitted write", got.Title)
	}
}

// TestCommitWorkingSetOnceRendersStamp pins the commit-stamp flag rendering the
// reconcile's provenance replay depends on: a non-default Author lands verbatim
// as the commit's committer/email (not the session identity), a fixed past Date
// lands to the second, and AllowEmpty lands a commit even on a clean working
// set. The replay tests cannot see a dropped --author on their own — the
// original and the replayed commit share the session identity there — so this
// test stamps an identity the session does not have.
func TestCommitWorkingSetOnceRendersStamp(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)

	date := time.Date(2025, 3, 7, 9, 30, 45, 0, time.UTC)
	stamp := commitStamp{
		Message:    "stamped provenance probe",
		Date:       date,
		Author:     "prov-author <prov@example.test>",
		AllowEmpty: true,
	}
	if err := st.commitWorkingSetOnce(ctx, st.db, stamp); err != nil {
		t.Fatalf("commitWorkingSetOnce(stamp) error = %v", err)
	}

	var committer, email, message string
	var got time.Time
	err := st.db.QueryRowContext(ctx, `SELECT committer, email, date, message FROM dolt_log('HEAD') LIMIT 1`).Scan(&committer, &email, &got, &message)
	if err != nil {
		t.Fatalf("read stamped head: %v", err)
	}
	if committer != "prov-author" || email != "prov@example.test" {
		t.Fatalf("stamped author = %s <%s>, want prov-author <prov@example.test>", committer, email)
	}
	if !got.UTC().Equal(date) {
		t.Fatalf("stamped date = %s, want %s", got.UTC(), date)
	}
	if message != "stamped provenance probe" {
		t.Fatalf("stamped message = %q, want %q", message, stamp.Message)
	}
}

// TestCommitLockWaiterOutlastsARotation pins the order the package's tolerated
// lock inversion depends on: a mutation's GC-contention rotation re-opens
// LOCK under the held commit lock, and a peer that took LOCK in the gap waits
// on that commit lock. The re-open gives up after the run's holder wait plus
// the old engine's close; the peer's wait must be strictly longer, or both
// fail at once where the holder alone was meant to. Both derive from the
// run's deadlines, so the order is checked for the shipped ones and the
// suite's.
func TestCommitLockWaiterOutlastsARotation(t *testing.T) {
	t.Parallel()
	for name, d := range map[string]deadline.Deadlines{"shipped": deadline.Shipped(), "suite": suiteenv.Deadlines()} {
		if commitLockWaiterBudget(d) <= rotationReserve(d) {
			t.Errorf("%s: commitLockWaiterBudget (%s) does not outlast rotationReserve (%s); a commit-lock waiter gives up before the holder's rotation does",
				name, commitLockWaiterBudget(d), rotationReserve(d))
		}
	}
}
