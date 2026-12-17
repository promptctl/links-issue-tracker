package store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dolthub/dolt/go/libraries/doltcore/doltdb"
	"github.com/dolthub/dolt/go/libraries/doltcore/ref"
	"github.com/dolthub/dolt/go/store/datas"
	"github.com/dolthub/dolt/go/store/hash"

	"github.com/promptctl/links-issue-tracker/internal/dbsnapshot"
	"github.com/promptctl/links-issue-tracker/internal/fsperm"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/suiteenv"
)

// reRootedRemote is two checkouts sharing a remote after one of them re-rooted
// it. bravo adopted the remote, then edited the ticket's title without
// pushing; alpha, when it edits concurrently, edited the same ticket's
// description and pushed it, then cut its history at cut — a commit bravo
// holds — and force-pushed the re-rooted history.
type reRootedRemote struct {
	alpha, bravo string
	remoteURL    string
	ticket       model.ID
	cut          string
	// alphaReRoot is alpha's own re-root, so its Root is the remote's root.
	alphaReRoot storage.ReRooted
	// bravoKept is how many commits bravo's branch reaches from its head
	// down to cut, read from dolt_log before anything followed.
	bravoKept int
}

const (
	bravoTitle       = "bravo-title"
	alphaDescription = "alpha-description"
)

// alphaBefore is what alpha does before its re-root, beside bravo's
// unpushed title edit.
type alphaBefore uint8

const (
	// alphaOnlyReRoots leaves bravo's edit the only one above the cut.
	alphaOnlyReRoots alphaBefore = iota
	// alphaEditsConcurrently edits the ticket's description and pushes it,
	// so both sides hold an edit the other lacks.
	alphaEditsConcurrently
)

func newReRootedRemote(t *testing.T, ctx context.Context, before alphaBefore) reRootedRemote {
	t.Helper()
	remoteURL := "file://" + filepath.Join(t.TempDir(), "remote")
	r := reRootedRemote{alpha: migratedDoltDir(t), bravo: unrelatedDoltDir(t), remoteURL: remoteURL}
	epic := seedReconcileRemote(t, ctx, r.alpha, remoteURL)
	st, err := Open(ctx, testEnv(), testStderr(), r.alpha, "ws")
	if err != nil {
		t.Fatalf("Open(alpha) error = %v", err)
	}
	for i := range 4 {
		issue, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle(fmt.Sprintf("t%d", i)), Lane: storage.DefaultLane, Topic: "topic", IssueType: "task", ParentID: epic})
		if err != nil {
			t.Fatalf("CreateIssue(%d) error = %v", i, err)
		}
		r.ticket = issue.ID
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close(alpha) error = %v", err)
	}
	sync := openSyncOrFatal(t, ctx, r.alpha)
	if _, err := sync.SyncPush(ctx, remoteName(t, "origin"), "master", false, false); err != nil {
		t.Fatalf("SyncPush(alpha) error = %v", err)
	}
	if err := sync.Close(); err != nil {
		t.Fatalf("Close(alpha sync) error = %v", err)
	}
	adoptRemote(t, ctx, r.bravo, remoteURL)

	// The cut is two commits below the head bravo adopted, so both sides
	// keep commits above it and drop commits below it.
	withChunkStore(t, r.bravo, func(ddb *doltdb.DoltDB) {
		r.cut = firstParentBelowHead(t, ctx, ddb, 2).String()
	})
	updateLocal(t, ctx, r.bravo, r.ticket, storage.UpdateIssueInput{Title: strptr(bravoTitle)})
	r.bravoKept = logLength(t, ctx, r.bravo, "HEAD") - logLength(t, ctx, r.bravo, r.cut) + 1
	if before == alphaEditsConcurrently {
		updateAndPush(t, ctx, r.alpha, r.ticket, storage.UpdateIssueInput{Description: strptr(alphaDescription)})
	}

	r.alphaReRoot, err = ReRoot(ctx, testStderr(), suiteenv.Deadlines(), r.alpha, "master", r.cut)
	if err != nil {
		t.Fatalf("ReRoot(alpha) error = %v", err)
	}
	sync = openSyncOrFatal(t, ctx, r.alpha)
	if _, err := sync.SyncPush(ctx, remoteName(t, "origin"), "master", false, true); err != nil {
		t.Fatalf("force push of alpha's re-rooted history error = %v", err)
	}
	if err := sync.Close(); err != nil {
		t.Fatalf("Close(alpha force push) error = %v", err)
	}
	return r
}

// assertFollowed checks the one follow st applied: under entry, at the cut,
// arriving at the remote's own root, keeping what dolt_log said it would.
func (r reRootedRemote) assertFollowed(t *testing.T, st *Store, entry storage.SyncEntry) {
	t.Helper()
	followed := st.FollowedReRoots()
	if len(followed) != 1 {
		t.Fatalf("FollowedReRoots() = %+v, want exactly one follow", followed)
	}
	f := followed[0]
	if f.Entry != entry || f.Cut != r.cut || f.Root != r.alphaReRoot.Root {
		t.Fatalf("followed under %q at %s to root %s; want %q at %s to the remote's root %s", f.Entry, f.Cut, f.Root, entry, r.cut, r.alphaReRoot.Root)
	}
	if f.Kept() != r.bravoKept {
		t.Fatalf("the follow kept %d commits; dolt_log counted %d from bravo's head down to the cut", f.Kept(), r.bravoKept)
	}
}

// assertCollectedBaseReadable checks the persisted root of the base used by
// the reconcile after its follow collected the old history.
func assertCollectedBaseReadable(t *testing.T, ctx context.Context, st *Store) {
	t.Helper()
	collections := st.Collections()
	if len(collections) != 1 || !collections[0].Ran || collections[0].Err != nil {
		t.Fatalf("collections = %+v, want one successful collection", collections)
	}
	bases := st.ReconcileBases()
	if len(bases) != 1 {
		t.Fatalf("bases = %+v, want one reconcile base", bases)
	}
	base, found := bases[0].Found()
	if !found {
		t.Fatalf("base not found: %+v", bases[0])
	}
	err := st.withEngineClosed(ctx, func(ctx context.Context, db *doltdb.DoltDB) error {
		commit, err := readFullCommit(ctx, db, hash.Parse(base))
		if err != nil {
			return err
		}
		_, err = commit.GetRootValue(ctx)
		return err
	})
	if err != nil {
		t.Fatalf("read base %s and its root after collection: %v", base, err)
	}
}

// assertMerged checks the ticket on st carries both checkouts' edits and that
// st's history is rooted at the remote's root, which it reached by following
// rather than by any merge with no common ancestor.
func (r reRootedRemote) assertMerged(t *testing.T, ctx context.Context, st *Store) {
	t.Helper()
	issue := getIssueOrFatal(t, ctx, st, r.ticket)
	if issue.Title != bravoTitle || issue.Description != alphaDescription {
		t.Fatalf("ticket title, description = %q, %q; want bravo's %q and alpha's %q", issue.Title, issue.Description, bravoTitle, alphaDescription)
	}
	var root string
	if err := st.db.QueryRowContext(ctx, `SELECT commit_hash FROM dolt_log() ORDER BY commit_order LIMIT 1`).Scan(&root); err != nil {
		t.Fatalf("read the history's root: %v", err)
	}
	if root != r.alphaReRoot.Root {
		t.Fatalf("history is rooted at %s, want the remote's root %s", root, r.alphaReRoot.Root)
	}
}

// TestSyncPullFollowsAReRootedRemote drives `lit sync pull` against a remote
// another checkout re-rooted, with a concurrent edit to one ticket on each
// side. The pull follows the re-root and merges both edits, and the two
// checkouts then sync both ways onto one head, with nothing lit doctor would
// report as diverged.
func TestSyncPullFollowsAReRootedRemote(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newReRootedRemote(t, ctx, alphaEditsConcurrently)

	bravo := openSyncOrFatal(t, ctx, r.bravo)
	defer closeOrFail(t, bravo)
	pulled, err := bravo.SyncPull(ctx, remoteName(t, "origin"), "master")
	if err != nil {
		t.Fatalf("SyncPull(bravo) error = %v", err)
	}
	if pulled.State != storage.SyncPullLinearized || pulled.Unrelated != nil {
		t.Fatalf("pull state = %q (unrelated %+v), want %q", pulled.State, pulled.Unrelated, storage.SyncPullLinearized)
	}
	r.assertFollowed(t, bravo, storage.SyncEntryPull)
	assertCollectedBaseReadable(t, ctx, bravo)
	r.assertMerged(t, ctx, bravo)
	if _, err := bravo.SyncPush(ctx, remoteName(t, "origin"), "master", false, false); err != nil {
		t.Fatalf("bravo's push after the follow error = %v", err)
	}

	alpha := openSyncOrFatal(t, ctx, r.alpha)
	defer closeOrFail(t, alpha)
	back, err := alpha.SyncPull(ctx, remoteName(t, "origin"), "master")
	if err != nil {
		t.Fatalf("SyncPull(alpha) error = %v", err)
	}
	if back.State != storage.SyncPullFastForwarded || back.Base != storage.ReconcileBaseMergeBase || len(alpha.FollowedReRoots()) != 0 {
		t.Fatalf("alpha's pull = %q across base %q with follows %+v, want a fast-forward along shared history (%q) and no follow", back.State, back.Base, alpha.FollowedReRoots(), storage.ReconcileBaseMergeBase)
	}
	r.assertMerged(t, ctx, alpha)
	if a, b := headCommit(t, ctx, alpha), headCommit(t, ctx, bravo); a != b {
		t.Fatalf("heads after syncing both ways: alpha %s, bravo %s", a, b)
	}
	assertNotDiverged(t, ctx, bravo)
}

// TestAFollowCollectsTheHistoryBelowTheCut has bravo follow alpha's re-root
// through `lit sync pull`, holding every kind of local ref that names a commit
// below the cut: its migration checkpoints, the fork point its adopt recorded,
// and a re-root scratch a killed bound left. The follow drops them and runs
// the full GC, so neither bravo's old head nor the cut resolves in its store
// any more, the store shrank, and the follow's event carries both sizes.
func TestAFollowCollectsTheHistoryBelowTheCut(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newReRootedRemote(t, ctx, alphaEditsConcurrently)

	bravo := openSyncOrFatal(t, ctx, r.bravo)
	defer closeOrFail(t, bravo)
	oldHead := headCommit(t, ctx, bravo)
	if err := execProcedureDiscard(ctx, bravo.db, "DOLT_BRANCH", reRootScratchPrefix+"killed", r.cut); err != nil {
		t.Fatal(err)
	}
	pins := []string{migrationCheckpointPrefix + "-", migrationDriftRepairCheckpointPrefix + "-", reconcileScratchPrefix, reRootScratchPrefix}
	if len(branchesUnder(t, ctx, bravo, migrationCheckpointPrefix+"-")) == 0 {
		t.Fatalf("bravo holds no %s checkpoint, so the test cannot show the follow dropping one", migrationCheckpointPrefix)
	}

	if _, err := bravo.SyncPull(ctx, remoteName(t, "origin"), "master"); err != nil {
		t.Fatalf("SyncPull(bravo) error = %v", err)
	}
	r.assertFollowed(t, bravo, storage.SyncEntryPull)
	r.assertMerged(t, ctx, bravo)
	assertCollected(t, ctx, bravo, oldHead, r.cut)
	for _, prefix := range pins {
		if left := branchesUnder(t, ctx, bravo, prefix); len(left) != 0 {
			t.Fatalf("branches under %q still pin the history below the cut: %v", prefix, left)
		}
	}
	if forkPoint, remote := branchesUnder(t, ctx, bravo, forkPointPrefix)["origin/master"], r.alphaReRoot.Head; forkPoint != remote {
		t.Fatalf("bravo's fork point is %q; want it moved onto the remote's re-rooted head %s", forkPoint, remote)
	}

	collections := bravo.Collections()
	if len(collections) != 1 {
		t.Fatalf("Collections() = %+v; want the pull's one collection", collections)
	}
	c := collections[0]
	if c.Entry != storage.SyncEntryPull || !c.Ran || c.BytesAfter >= c.BytesBefore {
		t.Fatalf("the pull's collection = %+v; want the GC run by the pull and the store smaller after it", c)
	}
	event := c.EventValue()
	if event["collection.entry"] != "pull" || event["collection.ran"] != true || event["collection.bytes_before"] != c.BytesBefore || event["collection.bytes_after"] != c.BytesAfter {
		t.Fatalf("the collection's event = %v; want collection.entry pull, collection.ran true and %d -> %d bytes", event, c.BytesBefore, c.BytesAfter)
	}
}

// TestAFollowCarriesAFailedCollection has bravo's collection fail after its
// fetch followed alpha's re-root: a directory under the chunk store that the
// size reading cannot walk. The collection is maintenance, so the follow
// still succeeds, the GC still runs, and the failure rides the collection's
// record and its event's collection.error instead of failing the fetch. The fetch is
// the entry point because it settles nothing: a pull's reconcile snapshots the
// whole store, which the same directory would fail first.
func TestAFollowCarriesAFailedCollection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newReRootedRemote(t, ctx, alphaEditsConcurrently)
	unreadable := filepath.Join(nomsDir(r.bravo), "unreadable")
	if err := os.Mkdir(unreadable, 0o755); err != nil {
		t.Fatal(err)
	}
	fsperm.Deny(t, unreadable, fsperm.Read)

	bravo := openSyncOrFatal(t, ctx, r.bravo)
	defer closeOrFail(t, bravo)
	if err := bravo.SyncFetch(ctx, remoteName(t, "origin")); err != nil {
		t.Fatalf("SyncFetch(bravo) error = %v", err)
	}
	if err := bravo.SyncFollowReRoot(ctx, remoteName(t, "origin"), "master", storage.SyncEntryFetch); err != nil {
		t.Fatalf("SyncFollowReRoot(bravo) error = %v; want the follow to stand whatever its collection did", err)
	}
	r.assertFollowed(t, bravo, storage.SyncEntryFetch)

	collections := bravo.Collections()
	if len(collections) != 1 {
		t.Fatalf("Collections() = %+v; want the follow's one collection", collections)
	}
	c := collections[0]
	if !c.Ran || c.Err == nil || !strings.Contains(c.Err.Error(), "measure the chunk store's size on disk") {
		t.Fatalf("the collection = %+v; want the GC run and the failed size reading carried", c)
	}
	if got, ok := c.EventValue()["collection.error"].(*string); !ok || got == nil || *got != c.Err.Error() {
		t.Fatalf("the collection's event collection.error = %v; want %q", got, c.Err.Error())
	}
}

// TestAFollowWhoseForkPointsDoNotMoveFailsAndCollectsNothing has bravo's
// fork-point move fail once its branch followed alpha's re-root. The branch
// that moved stands and is recorded, the failure is the follow's error, and
// nothing is collected: a fork point left below the cut pins the history a
// GC would free, so the store owes no collection.
func TestAFollowWhoseForkPointsDoNotMoveFailsAndCollectsNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newReRootedRemote(t, ctx, alphaEditsConcurrently)

	bravo := openSyncOrFatal(t, ctx, r.bravo)
	defer closeOrFail(t, bravo)
	if err := bravo.SyncFetch(ctx, remoteName(t, "origin")); err != nil {
		t.Fatalf("SyncFetch(bravo) error = %v", err)
	}
	injected := errors.New("injected fork-point failure")
	bravo.moveForkPointsHookForTest = func() error { return injected }
	err := bravo.SyncFollowReRoot(ctx, remoteName(t, "origin"), "master", storage.SyncEntryFetch)
	if !errors.Is(err, injected) || !strings.Contains(err.Error(), "follow a re-root of origin/master: move fork points across the cut") {
		t.Fatalf("SyncFollowReRoot(bravo) error = %v; want the fork-point move's failure as the follow's error", err)
	}
	r.assertFollowed(t, bravo, storage.SyncEntryFetch)
	if collections := bravo.Collections(); len(collections) != 0 {
		t.Fatalf("Collections() = %+v; want none while a fork point pins the history below the cut", collections)
	}
	if len(branchesUnder(t, ctx, bravo, migrationCheckpointPrefix+"-")) == 0 {
		t.Fatalf("bravo's %s checkpoints are gone; want them standing, since nothing collected", migrationCheckpointPrefix)
	}
	if c := bravo.collectOwedCut(ctx, storage.SyncEntryPush); c.Ran {
		t.Fatalf("collectOwedCut after the failed follow = %+v; want nothing owed", c)
	}
}

// TestAFailedForkPointMoveKeepsAnEarlierDebt has a store already owe a
// collection, as a push's retry follow leaves it before the bound follows,
// when its next follow's fork-point move fails. The earlier cut's history is
// no longer pinned, so the debt stands and the verb's collection runs.
func TestAFailedForkPointMoveKeepsAnEarlierDebt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newReRootedRemote(t, ctx, alphaEditsConcurrently)

	bravo := openSyncOrFatal(t, ctx, r.bravo)
	defer closeOrFail(t, bravo)
	if err := bravo.SyncFetch(ctx, remoteName(t, "origin")); err != nil {
		t.Fatalf("SyncFetch(bravo) error = %v", err)
	}
	bravo.owesCollection = true
	bravo.moveForkPointsHookForTest = func() error { return errors.New("injected fork-point failure") }
	if _, err := bravo.moveOntoRemoteReRoot(ctx, remoteName(t, "origin"), "master", storage.SyncEntryBound); err == nil {
		t.Fatal("moveOntoRemoteReRoot(bravo) error = nil; want the fork-point move's failure")
	}
	if c := bravo.collectOwedCut(ctx, storage.SyncEntryPush); !c.Ran || c.Entry != storage.SyncEntryPush {
		t.Fatalf("collectOwedCut = %+v; want the earlier debt collected under push", c)
	}
}

// TestACollectionIsReportedWhole puts every fact of a collection on its event
// and in its maintenance line, and a collection that did nothing says nothing.
func TestACollectionIsReportedWhole(t *testing.T) {
	t.Parallel()
	c := storage.Collection{Entry: storage.SyncEntryPull, Ran: true, BytesBefore: 3 << 20, BytesAfter: 1 << 20, Sweep: "remote-cache ref sweep: 2 orphaned refs", Err: errors.New("prune pre-migrate checkpoints: refused")}
	want := map[string]any{
		"collection.entry":        "pull",
		"collection.ran":          true,
		"collection.bytes_before": int64(3 << 20),
		"collection.bytes_after":  int64(1 << 20),
		"collection.sweep":        "remote-cache ref sweep: 2 orphaned refs",
	}
	got := c.EventValue()
	errText, ok := got["collection.error"].(*string)
	if !ok || errText == nil || *errText != "prune pre-migrate checkpoints: refused" {
		t.Fatalf("EventValue() collection.error = %v, want the collection's error text", got["collection.error"])
	}
	delete(got, "collection.error")
	if !maps.Equal(got, want) {
		t.Fatalf("EventValue() = %v, want %v", got, want)
	}
	if got, want := collectionReport(c), "store 3.0 MiB -> 1.0 MiB; remote-cache ref sweep: 2 orphaned refs; history below the cut not collected: prune pre-migrate checkpoints: refused"; got != want {
		t.Fatalf("collectionReport() = %q, want %q", got, want)
	}
	if got := collectionReport(storage.Collection{}); got != "" {
		t.Fatalf("collectionReport(zero) = %q, want nothing said", got)
	}
}

// TestSyncReceiveFollowsAReRootedRemote drives the receive: it follows the
// re-root and reports the concurrent edits as an ordinary divergence, which
// the reconcile the receive hands it to merges.
func TestSyncReceiveFollowsAReRootedRemote(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newReRootedRemote(t, ctx, alphaEditsConcurrently)

	bravo := openSyncOrFatal(t, ctx, r.bravo)
	defer closeOrFail(t, bravo)
	received, err := bravo.SyncReceive(ctx, remoteName(t, "origin"), "master")
	if err != nil {
		t.Fatalf("SyncReceive(bravo) error = %v", err)
	}
	if received.State != storage.SyncReceiveDiverged {
		t.Fatalf("receive state = %q, want %q", received.State, storage.SyncReceiveDiverged)
	}
	r.assertFollowed(t, bravo, storage.SyncEntryReceive)
	reconciled, err := bravo.SyncReconcile(ctx, remoteName(t, "origin"), "master")
	if err != nil {
		t.Fatalf("SyncReconcile(bravo) error = %v", err)
	}
	if reconciled.State != storage.SyncReconcileLinearized {
		t.Fatalf("reconcile state = %q, want %q", reconciled.State, storage.SyncReconcileLinearized)
	}
	r.assertFollowed(t, bravo, storage.SyncEntryReceive)
	r.assertMerged(t, ctx, bravo)
}

// TestSyncReconcileFollowsAReRootedRemote drives `lit sync reconcile` over a
// tracking ref a plain fetch moved onto the re-rooted history.
// It follows, merges both edits, and leaves nothing lit doctor would report
// as diverged.
func TestSyncReconcileFollowsAReRootedRemote(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newReRootedRemote(t, ctx, alphaEditsConcurrently)

	bravo := openSyncOrFatal(t, ctx, r.bravo)
	defer closeOrFail(t, bravo)
	if err := bravo.SyncFetch(ctx, remoteName(t, "origin")); err != nil {
		t.Fatalf("SyncFetch(bravo) error = %v", err)
	}
	reconciled, err := bravo.SyncReconcile(ctx, remoteName(t, "origin"), "master")
	if err != nil {
		t.Fatalf("SyncReconcile(bravo) error = %v", err)
	}
	if reconciled.State != storage.SyncReconcileLinearized || reconciled.Unrelated != nil {
		t.Fatalf("reconcile state = %q (unrelated %+v), want %q", reconciled.State, reconciled.Unrelated, storage.SyncReconcileLinearized)
	}
	r.assertFollowed(t, bravo, storage.SyncEntryReconcile)
	assertCollectedBaseReadable(t, ctx, bravo)
	r.assertMerged(t, ctx, bravo)
	assertNotDiverged(t, ctx, bravo)
}

// TestACompactingPushReportsItsFollowsCollection has `lit sync push` refused
// over alpha's re-root: bravo follows, collects below the cut and pushes
// again, and the push's maintenance account carries that collection. The
// retried push lands bravo's edit, so alpha fast-forwards to it, and neither
// side reads a freshness lit doctor would report as diverged.
func TestACompactingPushReportsItsFollowsCollection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newReRootedRemote(t, ctx, alphaOnlyReRoots)
	bravo := openSyncOrFatal(t, ctx, r.bravo)
	defer closeOrFail(t, bravo)

	pushed, err := bravo.SyncCompactAndPush(ctx, ctx, remoteName(t, "origin"), "master", unfiredBound(t), false, false)
	if err != nil {
		t.Fatalf("SyncCompactAndPush(bravo) error = %v", err)
	}
	r.assertFollowed(t, bravo, storage.SyncEntryPush)
	collections := bravo.Collections()
	if len(collections) != 1 {
		t.Fatalf("Collections() = %+v; want the push's one collection", collections)
	}
	c := collections[0]
	if want := fmt.Sprintf("store %s -> %s", storage.FormatBytes(c.BytesBefore), storage.FormatBytes(c.BytesAfter)); c.Entry != storage.SyncEntryPush || !c.Ran || !strings.Contains(pushed.Maintenance, want) {
		t.Fatalf("the push's maintenance = %q; want the push's collection %+v reported as %q", pushed.Maintenance, c, want)
	}
	assertNotDiverged(t, ctx, bravo)
	r.assertAlphaFastForwardsTo(t, ctx, pushed.Head)
}

// TestACompactingPushCollectsOnceForItsRetryAndItsBound has `lit sync push`
// refused over alpha's re-root under a bound the retried push reaches: bravo
// follows alpha's re-root for the retry, then the bound re-roots again and
// bravo follows its own, and the live store collects below the cut once,
// after both.
func TestACompactingPushCollectsOnceForItsRetryAndItsBound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newReRootedRemote(t, ctx, alphaOnlyReRoots)
	bravo := openSyncOrFatal(t, ctx, r.bravo)
	defer closeOrFail(t, bravo)

	pushed, err := bravo.SyncCompactAndPush(ctx, ctx, remoteName(t, "origin"), "master", storage.BoundWindowRead(windowOf(t, 2, 1), nil), false, false)
	if err != nil {
		t.Fatalf("SyncCompactAndPush(bravo) error = %v", err)
	}
	// The fixture's remote is a file remote, whose GC the bound reports as its
	// error; the re-root is published and followed all the same.
	if b := pushed.Bound; !b.Fired() || b.Publication != storage.ReRootPublished {
		t.Fatalf("the retried push's bound = %+v; want it fired and published", b)
	}
	follows := bravo.FollowedReRoots()
	if len(follows) != 2 || follows[0].Entry != storage.SyncEntryPush || follows[1].Entry != storage.SyncEntryBound {
		t.Fatalf("FollowedReRoots() = %+v; want the retry's follow, then the bound's", follows)
	}
	if c := bravo.Collections(); len(c) != 1 || c[0].Entry != storage.SyncEntryPush || !c[0].Ran {
		t.Fatalf("Collections() = %+v; want the push's one collection, after both follows", c)
	}
}

// TestSyncPushFollowsAReRootedRemote drives a push the re-rooted remote
// refuses. With no write on the remote since bravo's fork, the push follows
// and lands, and alpha fast-forwards to bravo's edit. With alpha's concurrent
// edit there, the push follows and is then refused as an ordinary divergence
// — never as histories with no common ancestor — and the pull after it merges
// both edits.
func TestSyncPushFollowsAReRootedRemote(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("lands", func(t *testing.T) {
		t.Parallel()
		r := newReRootedRemote(t, ctx, alphaOnlyReRoots)
		bravo := openSyncOrFatal(t, ctx, r.bravo)
		defer closeOrFail(t, bravo)
		pushed, err := bravo.SyncPush(ctx, remoteName(t, "origin"), "master", false, false)
		if err != nil {
			t.Fatalf("SyncPush(bravo) error = %v", err)
		}
		r.assertFollowed(t, bravo, storage.SyncEntryPush)
		if head := headCommit(t, ctx, bravo); pushed.Head != head {
			t.Fatalf("pushed head %s, want bravo's re-rooted head %s", pushed.Head, head)
		}
		alpha := openSyncOrFatal(t, ctx, r.alpha)
		defer closeOrFail(t, alpha)
		back, err := alpha.SyncPull(ctx, remoteName(t, "origin"), "master")
		if err != nil {
			t.Fatalf("SyncPull(alpha) error = %v", err)
		}
		if back.State != storage.SyncPullFastForwarded || headCommit(t, ctx, alpha) != pushed.Head {
			t.Fatalf("alpha's pull = %q at %s, want a fast-forward to %s", back.State, headCommit(t, ctx, alpha), pushed.Head)
		}
		if got := getIssueOrFatal(t, ctx, alpha, r.ticket).Title; got != bravoTitle {
			t.Fatalf("alpha's ticket title = %q, want bravo's %q", got, bravoTitle)
		}
	})

	t.Run("refused as divergence", func(t *testing.T) {
		t.Parallel()
		r := newReRootedRemote(t, ctx, alphaEditsConcurrently)
		bravo := openSyncOrFatal(t, ctx, r.bravo)
		defer closeOrFail(t, bravo)
		_, err := bravo.SyncPush(ctx, remoteName(t, "origin"), "master", false, false)
		if err == nil {
			t.Fatalf("SyncPush(bravo) landed over alpha's concurrent edit")
		}
		if refusal := (pushRefusedError{}); !errors.As(err, &refusal) || refusal.refusal != refusedBehind {
			t.Fatalf("the push was not refused as behind after following: %v", err)
		}
		r.assertFollowed(t, bravo, storage.SyncEntryPush)
		pulled, err := bravo.SyncPull(ctx, remoteName(t, "origin"), "master")
		if err != nil {
			t.Fatalf("SyncPull(bravo) error = %v", err)
		}
		if pulled.State != storage.SyncPullLinearized {
			t.Fatalf("pull state = %q, want %q", pulled.State, storage.SyncPullLinearized)
		}
		r.assertMerged(t, ctx, bravo)
	})
}

// TestSyncPushFromCloneFollowsAReRootedRemote drives the on-change mirror's
// push, from a clone of bravo: it follows on the clone and lands. The clone
// is thrown away after the push, so nothing collects on it — its checkpoints
// still stand and it records no collection — while the follow still moves
// its fork point across the cut, as every follow does.
func TestSyncPushFromCloneFollowsAReRootedRemote(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newReRootedRemote(t, ctx, alphaOnlyReRoots)
	clone := filepath.Join(t.TempDir(), "dolt")
	if err := dbsnapshot.CloneTree(ctx, r.bravo, clone); err != nil {
		t.Fatalf("CloneTree(bravo) error = %v", err)
	}
	r.bravo = clone
	st := openSyncOrFatal(t, ctx, clone)
	defer closeOrFail(t, st)
	pushed, err := st.SyncPushFromClone(ctx, ctx, remoteName(t, "origin"), "master", unfiredBound(t), false, false)
	if err != nil {
		t.Fatalf("SyncPushFromClone error = %v", err)
	}
	if pushed.Superseded != nil || pushed.Head != headCommit(t, ctx, st) {
		t.Fatalf("push = %+v, want bravo's re-rooted head %s landed", pushed, headCommit(t, ctx, st))
	}
	r.assertFollowed(t, st, storage.SyncEntryPush)
	if c := st.Collections(); len(c) != 0 {
		t.Fatalf("the clone collected %+v; want no collection on a clone", c)
	}
	if len(branchesUnder(t, ctx, st, migrationCheckpointPrefix+"-")) == 0 {
		t.Fatalf("the clone's %s checkpoints are gone; want them left for the clone's removal, not collected", migrationCheckpointPrefix)
	}
	// The follow moves the fork point before the retry, onto the head the
	// remote then carried: alpha's re-root, above the cut.
	if forkPoint := branchesUnder(t, ctx, st, forkPointPrefix)["origin/master"]; forkPoint != r.alphaReRoot.Head {
		t.Fatalf("the clone's fork point is %q; want it moved across the cut onto the remote's re-rooted head %s", forkPoint, r.alphaReRoot.Head)
	}
}

// TestARefusedPushIsRetriedWithNothingCollected drives a push the re-rooted
// remote refuses through retryPushAfterFollow alone. The retry lands while
// the history below the cut still stands, so a live store's collection below
// the cut, which its verb runs afterwards, never delays the retry.
func TestARefusedPushIsRetriedWithNothingCollected(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newReRootedRemote(t, ctx, alphaOnlyReRoots)
	bravo := openSyncOrFatal(t, ctx, r.bravo)
	defer closeOrFail(t, bravo)
	origin := remoteName(t, "origin")

	pushed, pushErr := bravo.pushMutation(ctx, origin, "master", false, false)
	pushed, pushErr, followErr := bravo.retryPushAfterFollow(ctx, origin, "master", false, pushed, pushErr)
	if pushErr != nil || followErr != nil {
		t.Fatalf("retryPushAfterFollow error = %v, follow error = %v", pushErr, followErr)
	}
	r.assertFollowed(t, bravo, storage.SyncEntryPush)
	if pushed.Head != headCommit(t, ctx, bravo) {
		t.Fatalf("pushed %+v; want the retry landed at bravo's head %s", pushed, headCommit(t, ctx, bravo))
	}
	if len(branchesUnder(t, ctx, bravo, migrationCheckpointPrefix+"-")) == 0 || len(bravo.Collections()) != 0 {
		t.Fatalf("bravo's %s checkpoints are gone or it collected %+v once the retry landed; want nothing collected before its verb collects", migrationCheckpointPrefix, bravo.Collections())
	}
}

// TestTakeFollowsAReRootedRemoteBeforeItCanDiscardASide asks to take the
// remote's side of what the tracking ref shows as unrelated histories. The
// take follows the re-root first, finds the histories shared, and refuses as
// it refuses any mergeable divergence: no approval is asked for and bravo's
// edit stays.
func TestTakeFollowsAReRootedRemoteBeforeItCanDiscardASide(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newReRootedRemote(t, ctx, alphaEditsConcurrently)
	bravo := openSyncOrFatal(t, ctx, r.bravo)
	defer closeOrFail(t, bravo)
	if err := bravo.SyncFetch(ctx, remoteName(t, "origin")); err != nil {
		t.Fatalf("SyncFetch(bravo) error = %v", err)
	}
	_, err := bravo.SyncResolveUnrelated(ctx, remoteName(t, "origin"), "master", storage.TakeRemote, "")
	var approval OwnerApprovalRequiredError
	if err == nil || errors.As(err, &approval) || !strings.Contains(err.Error(), "has a base to merge") {
		t.Fatalf("take over a re-rooted remote error = %v, want the shared-history refusal", err)
	}
	r.assertFollowed(t, bravo, storage.SyncEntryReconcile)
	if got := getIssueOrFatal(t, ctx, bravo, r.ticket).Title; got != bravoTitle {
		t.Fatalf("ticket title = %q after the refused take, want bravo's %q", got, bravoTitle)
	}
}

// TestSyncFollowsARemoteReRootedAboveItsOwnCut covers two checkouts that
// re-rooted at different cuts. bravo has already re-rooted its own history at
// a lower cut; alpha re-roots higher. A re-root keeps each commit's root value
// and metadata, so bravo's rewrite of alpha's cut still rebuilds to alpha's
// root, and bravo follows.
func TestSyncFollowsARemoteReRootedAboveItsOwnCut(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	remoteURL := "file://" + filepath.Join(t.TempDir(), "remote")
	alpha, bravo := migratedDoltDir(t), migratedDoltDir(t)
	epic := seedReconcileRemote(t, ctx, alpha, remoteURL)
	st, err := Open(ctx, testEnv(), testStderr(), alpha, "ws")
	if err != nil {
		t.Fatalf("Open(alpha) error = %v", err)
	}
	var ticket model.ID
	for i := range 5 {
		issue, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle(fmt.Sprintf("t%d", i)), Lane: storage.DefaultLane, Topic: "topic", IssueType: "task", ParentID: epic})
		if err != nil {
			t.Fatalf("CreateIssue(%d) error = %v", i, err)
		}
		ticket = issue.ID
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	sync := openSyncOrFatal(t, ctx, alpha)
	if _, err := sync.SyncPush(ctx, remoteName(t, "origin"), "master", false, false); err != nil {
		t.Fatalf("SyncPush(alpha) error = %v", err)
	}
	if err := sync.Close(); err != nil {
		t.Fatal(err)
	}
	adoptRemote(t, ctx, bravo, remoteURL)

	var lowCut, highCut hash.Hash
	withChunkStore(t, bravo, func(ddb *doltdb.DoltDB) {
		lowCut = firstParentBelowHead(t, ctx, ddb, 4)
		highCut = firstParentBelowHead(t, ctx, ddb, 1)
	})
	if _, err := ReRoot(ctx, testStderr(), suiteenv.Deadlines(), bravo, "master", lowCut.String()); err != nil {
		t.Fatalf("ReRoot(bravo, low cut) error = %v", err)
	}
	updateLocal(t, ctx, bravo, ticket, storage.UpdateIssueInput{Title: strptr(bravoTitle)})
	updateAndPush(t, ctx, alpha, ticket, storage.UpdateIssueInput{Description: strptr(alphaDescription)})
	alphaReRoot, err := ReRoot(ctx, testStderr(), suiteenv.Deadlines(), alpha, "master", highCut.String())
	if err != nil {
		t.Fatalf("ReRoot(alpha, high cut) error = %v", err)
	}
	sync = openSyncOrFatal(t, ctx, alpha)
	if _, err := sync.SyncPush(ctx, remoteName(t, "origin"), "master", false, true); err != nil {
		t.Fatalf("force push of alpha's re-rooted history error = %v", err)
	}
	if err := sync.Close(); err != nil {
		t.Fatal(err)
	}

	st = openSyncOrFatal(t, ctx, bravo)
	defer closeOrFail(t, st)
	pulled, err := st.SyncPull(ctx, remoteName(t, "origin"), "master")
	if err != nil {
		t.Fatalf("SyncPull(bravo) error = %v", err)
	}
	if pulled.State != storage.SyncPullLinearized {
		t.Fatalf("pull state = %q, want %q", pulled.State, storage.SyncPullLinearized)
	}
	followed := st.FollowedReRoots()
	if len(followed) != 1 || followed[0].Root != alphaReRoot.Root || followed[0].Cut == highCut.String() {
		t.Fatalf("FollowedReRoots() = %+v; want one follow to alpha's root %s at bravo's rewrite of %s, not the commit itself", followed, alphaReRoot.Root, highCut)
	}
	r := reRootedRemote{ticket: ticket, alphaReRoot: alphaReRoot}
	r.assertMerged(t, ctx, st)
}

// TestSyncDoesNotFollowARemoteRootMatchedByMetadataAlone gives an unrelated
// checkout a commit carrying exactly the metadata of the remote's root over
// different tables. The commit resembles the root and does not rebuild to it,
// so nothing is followed and the remote stays unrelated histories.
func TestSyncDoesNotFollowARemoteRootMatchedByMetadataAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newReRootedRemote(t, ctx, alphaOnlyReRoots)
	stranger := unrelatedDoltDir(t)
	forkUnrelatedClone(t, ctx, stranger, r.remoteURL)

	var rootMeta *datas.CommitMeta
	withChunkStore(t, r.alpha, func(ddb *doltdb.DoltDB) {
		var err error
		rootMeta, err = readCommit(t, ctx, ddb, hash.Parse(r.alphaReRoot.Root)).GetCommitMeta(ctx)
		if err != nil {
			t.Fatal(err)
		}
	})
	withChunkStore(t, stranger, func(ddb *doltdb.DoltDB) {
		branch := ref.NewBranchRef("master")
		head, err := ddb.ResolveCommitRef(ctx, branch)
		if err != nil {
			t.Fatal(err)
		}
		value, _, err := commitContent(ctx, head)
		if err != nil {
			t.Fatal(err)
		}
		forged, err := ddb.CommitDanglingWithParentCommits(ctx, value, []*doltdb.Commit{head}, rootMeta)
		if err != nil {
			t.Fatal(err)
		}
		if err := ddb.SetHeadToCommit(ctx, branch, forged); err != nil {
			t.Fatal(err)
		}
	})

	st := openSyncOrFatal(t, ctx, stranger)
	defer closeOrFail(t, st)
	if err := st.SyncFetch(ctx, remoteName(t, "origin")); err != nil {
		t.Fatalf("SyncFetch error = %v", err)
	}
	reconciled, err := st.SyncReconcile(ctx, remoteName(t, "origin"), "master")
	if err != nil {
		t.Fatalf("SyncReconcile error = %v", err)
	}
	if reconciled.State != storage.SyncReconcileUnrelated || len(st.FollowedReRoots()) != 0 {
		t.Fatalf("reconcile = %q with follows %+v; want unrelated histories and no follow", reconciled.State, st.FollowedReRoots())
	}
}

// probeThenGap has a store on bravo probe the re-rooted remote as unrelated
// and give its engine up, as its follow does before the hold waits for LOCK;
// gap then runs, as another process would in that wait, and the store's hold
// opens after it. It returns the store, open, and what the hold returned.
func probeThenGap(t *testing.T, ctx context.Context, r reRootedRemote, gap func()) (*Store, storage.FollowedReRoot) {
	t.Helper()
	origin := remoteName(t, "origin")
	first := openSyncOrFatal(t, ctx, r.bravo)
	t.Cleanup(func() { closeOrFail(t, first) })
	if err := first.SyncFetch(ctx, origin); err != nil {
		t.Fatalf("SyncFetch error = %v", err)
	}
	unrelated, err := first.unrelatedToRemote(ctx, origin, "master")
	if err != nil || !unrelated {
		t.Fatalf("the probe = unrelated %t, err %v; want the re-rooted remote unrelated", unrelated, err)
	}
	if err := first.closeEngine(); err != nil {
		t.Fatalf("closeEngine error = %v", err)
	}
	gap()
	if err := first.reopenEngine(ctx); err != nil {
		t.Fatalf("reopenEngine error = %v", err)
	}
	followed, err := first.followUnderHold(ctx, origin, "master", storage.SyncEntryFetch)
	if err != nil {
		t.Fatalf("the hold error = %v", err)
	}
	return first, followed
}

// assertCutNotFound fails unless st's one hold found no cut, for reason, and
// neither moved the branch nor declined a cut, and the hold's reading is the
// event value of reroot.cuts_not_found.
func assertCutNotFound(t *testing.T, st *Store, followed storage.FollowedReRoot, reason storage.CutNotFoundReason) {
	t.Helper()
	want := []storage.CutNotFound{{Entry: storage.SyncEntryFetch, Reason: reason}}
	if followed.Head != "" || len(st.DeclinedReRoots()) != 0 || !slices.Equal(st.CutsNotFound(), want) {
		t.Fatalf("the hold = %+v, declines %+v, cuts not found %+v; want no follow, no declined cut, and %+v", followed, st.DeclinedReRoots(), st.CutsNotFound(), want)
	}
	wantEvent := map[string]any{"reroot.cut_not_found": "fetch", "reroot.cut_not_found_reason": string(reason)}
	if event := st.CutsNotFound()[0].EventValue(); !maps.Equal(event, wantEvent) {
		t.Fatalf("the cut not found's event value = %v, want %v", event, wantEvent)
	}
}

// TestAFollowReadsTheRelationUnderItsHold interleaves two follows of one
// re-root on bravo, as two processes would: the second follows in the gap
// between the first's probe and its hold, so the first's hold opens on a
// branch already across the cut. The hold reads the histories as sharing
// commits and leaves the branch where the second follow put it.
func TestAFollowReadsTheRelationUnderItsHold(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newReRootedRemote(t, ctx, alphaOnlyReRoots)
	first, followed, acrossTheCut := followInTheGap(t, ctx, r)
	assertCutNotFound(t, first, followed, storage.CutNotFoundSharedHistory)
	if head := headCommit(t, ctx, first); head != acrossTheCut {
		t.Fatalf("bravo's head after the first follow's hold = %s; want %s where the second follow left it", head, acrossTheCut)
	}
}

// followInTheGap is probeThenGap with a second store following the re-root
// on bravo in the gap. It also returns the head the second follow left.
func followInTheGap(t *testing.T, ctx context.Context, r reRootedRemote) (*Store, storage.FollowedReRoot, string) {
	t.Helper()
	var acrossTheCut string
	first, followed := probeThenGap(t, ctx, r, func() {
		second := openSyncOrFatal(t, ctx, r.bravo)
		defer closeOrFail(t, second)
		if err := second.SyncFollowReRoot(ctx, remoteName(t, "origin"), "master", storage.SyncEntryFetch); err != nil {
			t.Fatalf("the second follow error = %v", err)
		}
		r.assertFollowed(t, second, storage.SyncEntryFetch)
		acrossTheCut = headCommit(t, ctx, second)
	})
	return first, followed, acrossTheCut
}

// TestARefusedPushIsRetriedWhenAnotherFollowCrossedInTheGap has bravo's push
// refused over the re-root, and another store follow it between the
// refused push's probe and its hold. The hold moves nothing, but the branch
// is across the cut, so the retry lands.
func TestARefusedPushIsRetriedWhenAnotherFollowCrossedInTheGap(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newReRootedRemote(t, ctx, alphaOnlyReRoots)
	origin := remoteName(t, "origin")
	refused := openSyncOrFatal(t, ctx, r.bravo)
	_, pushErr := refused.pushMutation(ctx, origin, "master", false, false)
	if err := refused.Close(); err != nil {
		t.Fatalf("Close error = %v", err)
	}
	var refusal pushRefusedError
	if !errors.As(pushErr, &refusal) {
		t.Fatalf("bravo's push over the re-root error = %v, want a refusal", pushErr)
	}
	first, _, _ := followInTheGap(t, ctx, r)
	pushed, err := first.retryOverFollow(ctx, origin, "master", false)
	if err != nil || pushed.Head != headCommit(t, ctx, first) {
		t.Fatalf("the retry = %+v, error %v; want bravo's head %s pushed", pushed, err, headCommit(t, ctx, first))
	}
}

// TestAFollowReadsARemoteWithTwoRootsAsNoCut has another writer's fetch move
// the tracking ref, between a follow's probe and its hold, onto a merge of
// the re-rooted history with a second parentless commit. Histories that still
// share no commit have no one cut to follow at a remote with two roots; a
// branch another store followed first shares the remote's history, whatever
// its roots.
func TestAFollowReadsARemoteWithTwoRootsAsNoCut(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		followFirst bool
		want        storage.CutNotFoundReason
	}{
		{"unrelated", false, storage.CutNotFoundNotOneRoot},
		{"followed in the gap", true, storage.CutNotFoundSharedHistory},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			r := newReRootedRemote(t, ctx, alphaOnlyReRoots)
			first, followed := probeThenGap(t, ctx, r, func() {
				if tc.followFirst {
					func() {
						second := openSyncOrFatal(t, ctx, r.bravo)
						defer closeOrFail(t, second)
						if err := second.SyncFollowReRoot(ctx, remoteName(t, "origin"), "master", storage.SyncEntryFetch); err != nil {
							t.Fatalf("the second follow error = %v", err)
						}
					}()
				}
				withChunkStore(t, r.bravo, func(ddb *doltdb.DoltDB) { mergeASecondRoot(t, ctx, ddb, ref.NewRemoteRef("origin", "master")) })
			})
			assertCutNotFound(t, first, followed, tc.want)
		})
	}
}

// mergeASecondRoot moves tracking onto a merge of its head with a parentless
// commit of the same content, so its history has two roots.
func mergeASecondRoot(t *testing.T, ctx context.Context, ddb *doltdb.DoltDB, tracking ref.DoltRef) {
	t.Helper()
	head, err := ddb.ResolveCommitRef(ctx, tracking)
	if err != nil {
		t.Fatal(err)
	}
	value, meta, err := commitContent(ctx, head)
	if err != nil {
		t.Fatal(err)
	}
	secondMeta := *meta
	secondMeta.Description = "a second root"
	scratch := ref.NewBranchRef("second-root")
	secondRoot, err := ddb.CommitWithParentCommits(ctx, value, scratch, nil, &secondMeta)
	if err != nil {
		t.Fatal(err)
	}
	if err := ddb.DeleteBranch(ctx, scratch, nil); err != nil {
		t.Fatal(err)
	}
	merged, err := ddb.CommitDanglingWithParentCommits(ctx, value, []*doltdb.Commit{head, secondRoot}, meta)
	if err != nil {
		t.Fatal(err)
	}
	if err := ddb.SetHeadToCommit(ctx, tracking, merged); err != nil {
		t.Fatal(err)
	}
}

// TestAFollowWhoseTrackingRefIsPrunedUnderItsHoldFollowsNothing has another
// writer prune the tracking ref, as a receive lands a fetch's prune
// (landPrunes), between a follow's probe and its hold. The hold reads the ref
// gone, which is nothing to follow, as the probe reads a ref never fetched.
func TestAFollowWhoseTrackingRefIsPrunedUnderItsHoldFollowsNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newReRootedRemote(t, ctx, alphaOnlyReRoots)
	var before string
	first, followed := probeThenGap(t, ctx, r, func() {
		withChunkStore(t, r.bravo, func(ddb *doltdb.DoltDB) {
			head, err := ddb.ResolveCommitRef(ctx, ref.NewBranchRef("master"))
			if err != nil {
				t.Fatal(err)
			}
			addr, err := head.HashOf()
			if err != nil {
				t.Fatal(err)
			}
			before = addr.String()
			if err := ddb.DeleteBranch(ctx, ref.NewRemoteRef("origin", "master"), nil); err != nil {
				t.Fatal(err)
			}
		})
	})
	assertCutNotFound(t, first, followed, storage.CutNotFoundNoTrackingRef)
	if head := headCommit(t, ctx, first); head != before {
		t.Fatalf("bravo's head after the hold = %s; want %s, unmoved", head, before)
	}
}

// TestSyncDoesNotFollowWhenTwoLocalCommitsRebuildToTheRoot gives bravo a
// second commit carrying the cut's tables and metadata over different
// parents. Both rebuild to the remote's root, and each would re-root bravo
// differently, so no one cut is evidenced and nothing is followed. The
// reconcile then merges against bravo's fork point, as it does for any
// checkout that cannot follow.
func TestSyncDoesNotFollowWhenTwoLocalCommitsRebuildToTheRoot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newReRootedRemote(t, ctx, alphaOnlyReRoots)
	withChunkStore(t, r.bravo, func(ddb *doltdb.DoltDB) {
		branch := ref.NewBranchRef("master")
		head, err := ddb.ResolveCommitRef(ctx, branch)
		if err != nil {
			t.Fatal(err)
		}
		value, meta, err := commitContent(ctx, readCommit(t, ctx, ddb, hash.Parse(r.cut)))
		if err != nil {
			t.Fatal(err)
		}
		twin, err := ddb.CommitDanglingWithParentCommits(ctx, value, []*doltdb.Commit{head}, meta)
		if err != nil {
			t.Fatal(err)
		}
		if err := ddb.SetHeadToCommit(ctx, branch, twin); err != nil {
			t.Fatal(err)
		}
	})

	st := openSyncOrFatal(t, ctx, r.bravo)
	defer closeOrFail(t, st)
	if err := st.SyncFetch(ctx, remoteName(t, "origin")); err != nil {
		t.Fatalf("SyncFetch error = %v", err)
	}
	reconciled, err := st.SyncReconcile(ctx, remoteName(t, "origin"), "master")
	if err != nil {
		t.Fatalf("SyncReconcile error = %v", err)
	}
	notOneRebuild := []storage.CutNotFound{{Entry: storage.SyncEntryReconcile, Reason: storage.CutNotFoundNotOneRebuild}}
	if len(st.FollowedReRoots()) != 0 || len(st.DeclinedReRoots()) != 0 || !slices.Equal(st.CutsNotFound(), notOneRebuild) {
		t.Fatalf("follows = %+v, declines = %+v, cuts not found = %+v; want neither and %+v, since no one cut is evidenced", st.FollowedReRoots(), st.DeclinedReRoots(), st.CutsNotFound(), notOneRebuild)
	}
	if bases := st.ReconcileBases(); reconciled.State != storage.SyncReconcileLinearized || len(bases) != 1 || bases[0].Source != storage.ReconcileBaseForkPoint {
		t.Fatalf("reconcile = %q against %+v; want a merge against the fork point", reconciled.State, bases)
	}
}

// TestADeclinedFollowRecordsItsCutAndReason gives bravo a side line that
// forks below the cut and merges back above it. The cut is recognized — one
// local commit rebuilds to the remote's root — but no re-root of bravo's
// history at it reproduces the remote's, so the branch stays where it was and
// the decline is recorded under the entry that met it, with the cut and the
// side line that went around it.
func TestADeclinedFollowRecordsItsCutAndReason(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newReRootedRemote(t, ctx, alphaOnlyReRoots)
	var sideLine, head hash.Hash
	withChunkStore(t, r.bravo, func(ddb *doltdb.DoltDB) {
		branch := ref.NewBranchRef("master")
		tip, err := ddb.ResolveCommitRef(ctx, branch)
		if err != nil {
			t.Fatal(err)
		}
		value, _, err := commitContent(ctx, tip)
		if err != nil {
			t.Fatal(err)
		}
		belowCut, err := readCommit(t, ctx, ddb, hash.Parse(r.cut)).ParentHashes(ctx)
		if err != nil || len(belowCut) == 0 {
			t.Fatalf("the cut has no parent to fork a side line from: %v", err)
		}
		meta := func(description string, at uint64) *datas.CommitMeta {
			return testCommitMeta(description, int64(at))
		}
		side, err := ddb.CommitDanglingWithParentCommits(ctx, value, []*doltdb.Commit{readCommit(t, ctx, ddb, belowCut[0])}, meta("side line", 1_900_000_000_000))
		if err != nil {
			t.Fatal(err)
		}
		merged, err := ddb.CommitDanglingWithParentCommits(ctx, value, []*doltdb.Commit{tip, side}, meta("merge the side line", 1_900_000_000_001))
		if err != nil {
			t.Fatal(err)
		}
		if sideLine, err = side.HashOf(); err != nil {
			t.Fatal(err)
		}
		if head, err = merged.HashOf(); err != nil {
			t.Fatal(err)
		}
		if err := ddb.SetHeadToCommit(ctx, branch, merged); err != nil {
			t.Fatal(err)
		}
	})

	st := openSyncOrFatal(t, ctx, r.bravo)
	defer closeOrFail(t, st)
	if err := st.SyncFetch(ctx, remoteName(t, "origin")); err != nil {
		t.Fatalf("SyncFetch error = %v", err)
	}
	if err := st.SyncFollowReRoot(ctx, remoteName(t, "origin"), "master", storage.SyncEntryFetch); err != nil {
		t.Fatalf("SyncFollowReRoot error = %v; a declined follow is not a failure", err)
	}
	declined := st.DeclinedReRoots()
	if len(declined) != 1 || declined[0].Entry != storage.SyncEntryFetch || declined[0].Cut != r.cut ||
		!strings.Contains(declined[0].Reason, ErrSideLineAcrossCut.Error()) || !strings.Contains(declined[0].Reason, sideLine.String()) {
		t.Fatalf("DeclinedReRoots() = %+v; want one decline under %q at the cut %s naming the side line %s", declined, storage.SyncEntryFetch, r.cut, sideLine)
	}
	if followed := st.FollowedReRoots(); len(followed) != 0 {
		t.Fatalf("FollowedReRoots() = %+v; want none", followed)
	}
	if got := headCommit(t, ctx, st); got != head.String() {
		t.Fatalf("head after the decline = %s; want it unmoved at %s", got, head)
	}
}

// TestFollowAndBoundRefuseUnderTheCommitLockOnEveryRun pins where the lock
// order is asked for the two operations that take Dolt's LOCK only on the
// runs that rewrite history: on entry. Neither run here would rewrite
// anything (no remote was ever fetched), so only an entry refusal reports the
// misplaced caller.
func TestFollowAndBoundRefuseUnderTheCommitLockOnEveryRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openSyncOrFatal(t, ctx, migratedDoltDir(t))
	defer closeOrFail(t, st)
	err := st.withCommitLock(ctx, func(ctx context.Context) error {
		return st.followRemoteReRoot(ctx, remoteName(t, "origin"), "master", storage.SyncEntryPull)
	})
	if err == nil || !strings.Contains(err.Error(), "commit lock is held") {
		t.Fatalf("follow under the commit lock error = %v, want the lock-order refusal", err)
	}
	var bound storage.HistoryBound
	err = st.withCommitLock(ctx, func(ctx context.Context) error {
		bound = st.boundHistory(ctx, remoteName(t, "origin"), "master", windowOf(t, 2000, 1000))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if bound.Err == nil || !strings.Contains(bound.Err.Error(), "commit lock is held") {
		t.Fatalf("bound under the commit lock error = %v, want the lock-order refusal", bound.Err)
	}
}

// TestWithEngineClosedRefusesUnderTheCommitLock pins the lock order for the
// rewrites a follow and the bound's re-root run: they take Dolt's LOCK, which
// comes before the commit lock, so a caller holding the commit lock is
// refused before the engine is closed.
func TestWithEngineClosedRefusesUnderTheCommitLock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openSyncOrFatal(t, ctx, migratedDoltDir(t))
	defer closeOrFail(t, st)
	engine := st.db
	wrote := false
	err := st.withCommitLock(ctx, func(ctx context.Context) error {
		return st.withEngineClosed(ctx, func(context.Context, *doltdb.DoltDB) error {
			wrote = true
			return nil
		})
	})
	if err == nil || !strings.Contains(err.Error(), "commit lock is held") {
		t.Fatalf("withEngineClosed() under the commit lock error = %v, want the lock-order refusal", err)
	}
	if wrote || st.db != engine {
		t.Fatalf("withEngineClosed() under the commit lock wrote = %t, engine replaced = %t; want neither", wrote, st.db != engine)
	}
}

// TestAHoldCutByItsDeadlineLeavesTheStoreUsable ends the hold's lifetime
// while the engine is closed, as a bound's deadline can mid-re-root: the
// engine reopens anyway, so the session's next query answers.
func TestAHoldCutByItsDeadlineLeavesTheStoreUsable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openSyncOrFatal(t, ctx, migratedDoltDir(t))
	defer closeOrFail(t, st)
	holdCtx, cut := context.WithCancel(ctx)
	err := st.withEngineClosed(holdCtx, func(holdCtx context.Context, _ *doltdb.DoltDB) error {
		cut()
		return holdCtx.Err()
	})
	if !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "reopen the engine") {
		t.Fatalf("withEngineClosed under a cut lifetime = %v; want the cut alone, the engine reopened", err)
	}
	if _, err := activeBranch(ctx, st.db); err != nil {
		t.Fatalf("the store after a cut hold: %v; want it answering", err)
	}
}

// cloneOf copies root's store tree to a fresh clone and reads what the clone
// was taken at, as the receive and the mirror do before the clone's session
// opens.
func cloneOf(t *testing.T, ctx context.Context, root string) (string, TakenClone) {
	t.Helper()
	clone := filepath.Join(t.TempDir(), "dolt")
	if err := dbsnapshot.CloneTree(ctx, root, clone); err != nil {
		t.Fatalf("CloneTree(%s) error = %v", root, err)
	}
	return clone, takenClone(t, ctx, clone)
}

// landClone ends the clone's session and carries its fetch of origin/master
// to the live store at root, with the refs the session pruned, as the receive
// and the mirror do once the clone's session ends. It returns the live
// store, open for its settle; the caller closes it.
func landClone(t *testing.T, ctx context.Context, root string, taken TakenClone, clone *Store) *Store {
	t.Helper()
	pruned := clone.PrunedRefs()
	if err := clone.Close(); err != nil {
		t.Fatalf("Close(clone) error = %v", err)
	}
	if _, err := LandFetchedHead(ctx, testEnv(), testStderr(), root, taken, remoteName(t, "origin"), "master", pruned); err != nil {
		t.Fatalf("LandFetchedHead(%s) error = %v", root, err)
	}
	return openSyncOrFatal(t, ctx, root)
}

// assertAlphaFastForwardsTo checks alpha's pull fast-forwards to head, the
// head bravo pushed, and shows bravo's title, with nothing lit doctor would
// report as diverged.
func (r reRootedRemote) assertAlphaFastForwardsTo(t *testing.T, ctx context.Context, head string) {
	t.Helper()
	alpha := openSyncOrFatal(t, ctx, r.alpha)
	defer closeOrFail(t, alpha)
	pulled, err := alpha.SyncPull(ctx, remoteName(t, "origin"), "master")
	if err != nil {
		t.Fatalf("SyncPull(alpha) error = %v", err)
	}
	if pulled.State != storage.SyncPullFastForwarded || headCommit(t, ctx, alpha) != head {
		t.Fatalf("alpha's pull = %q to %s; want a fast-forward to bravo's pushed head %s", pulled.State, headCommit(t, ctx, alpha), head)
	}
	if issue := getIssueOrFatal(t, ctx, alpha, r.ticket); issue.Title != bravoTitle {
		t.Fatalf("alpha's ticket title after the pull = %q; want bravo's %q", issue.Title, bravoTitle)
	}
	assertNotDiverged(t, ctx, alpha)
}

// closeOrFail closes c, failing the test if the close does: a store that did
// not release its lock or flush its journal would fail the next test on its
// path for a reason that test cannot see. [LAW:no-silent-failure]
func closeOrFail(t testing.TB, c io.Closer) {
	t.Helper()
	if err := c.Close(); err != nil {
		t.Errorf("Close() error = %v", err)
	}
}

// assertNotDiverged checks st's freshness against origin/master reads and is
// not diverged: what lit doctor reads before it reports a divergence
// (divergenceFailure in internal/cli/doctor.go).
func assertNotDiverged(t *testing.T, ctx context.Context, st *Store) {
	t.Helper()
	freshness, err := st.SyncFreshness(ctx, remoteName(t, "origin"), "master")
	if err != nil {
		t.Fatalf("SyncFreshness() error = %v; want a freshness lit doctor can report", err)
	}
	if freshness.State() == storage.SyncDiverged {
		t.Fatalf("freshness = %+v; want it not diverged, which lit doctor would report", freshness)
	}
}

// TestTheReceiveFollowsAReRootedRemoteItLandedFromAClone drives the automatic
// receive's own path at the store: a clone of bravo fetches the remote alpha
// re-rooted, the fetch is landed on bravo, and bravo's settle follows the
// re-root before it reports the divergence alpha's concurrent edit left. The
// reconcile then merges both edits with no second follow, and bravo's
// freshness reads nothing lit doctor would report as diverged.
func TestTheReceiveFollowsAReRootedRemoteItLandedFromAClone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newReRootedRemote(t, ctx, alphaEditsConcurrently)
	clone, taken := cloneOf(t, ctx, r.bravo)
	fetcher := openSyncOrFatal(t, ctx, clone)
	if err := fetcher.SyncFetch(ctx, remoteName(t, "origin")); err != nil {
		t.Fatalf("SyncFetch(clone) error = %v", err)
	}
	if follows := fetcher.FollowedReRoots(); len(follows) != 0 {
		t.Fatalf("the clone's fetch followed %+v; want a fetch that only fetches", follows)
	}
	bravo := landClone(t, ctx, r.bravo, taken, fetcher)
	defer closeOrFail(t, bravo)
	settled, err := bravo.SyncSettleReceived(ctx, remoteName(t, "origin"), "master", "")
	if err != nil {
		t.Fatalf("SyncSettleReceived(bravo) error = %v", err)
	}
	if settled.State != storage.SyncReceiveDiverged {
		t.Fatalf("settle state = %q, want %q", settled.State, storage.SyncReceiveDiverged)
	}
	r.assertFollowed(t, bravo, storage.SyncEntryReceive)
	reconciled, err := bravo.SyncReconcile(ctx, remoteName(t, "origin"), "master")
	if err != nil {
		t.Fatalf("SyncReconcile(bravo) error = %v", err)
	}
	if reconciled.State != storage.SyncReconcileLinearized {
		t.Fatalf("reconcile state = %q, want %q", reconciled.State, storage.SyncReconcileLinearized)
	}
	r.assertFollowed(t, bravo, storage.SyncEntryReceive)
	r.assertMerged(t, ctx, bravo)
	assertNotDiverged(t, ctx, bravo)
}

// TestAFetchThatFollowsLeavesNoDivergenceToReport drives `lit sync fetch`'s
// follow at the store. A fetch of the remote alpha re-rooted, with no write
// there since bravo forked, leaves a freshness lit doctor reports as diverged:
// the re-root rewrote every commit above the cut. The follow moves bravo onto
// the re-root, after which bravo is only ahead, by its own unpushed edit.
func TestAFetchThatFollowsLeavesNoDivergenceToReport(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newReRootedRemote(t, ctx, alphaOnlyReRoots)
	bravo := openSyncOrFatal(t, ctx, r.bravo)
	defer closeOrFail(t, bravo)
	if err := bravo.SyncFetch(ctx, remoteName(t, "origin")); err != nil {
		t.Fatalf("SyncFetch(bravo) error = %v", err)
	}
	unfollowed, err := bravo.SyncFreshness(ctx, remoteName(t, "origin"), "master")
	if err != nil || unfollowed.State() != storage.SyncDiverged {
		t.Fatalf("freshness before the follow = %+v (err %v); want it diverged, so the follow is what clears it", unfollowed, err)
	}

	if err := bravo.SyncFollowReRoot(ctx, remoteName(t, "origin"), "master", storage.SyncEntryFetch); err != nil {
		t.Fatalf("SyncFollowReRoot(fetch) error = %v", err)
	}
	r.assertFollowed(t, bravo, storage.SyncEntryFetch)
	followed, err := bravo.SyncFreshness(ctx, remoteName(t, "origin"), "master")
	if err != nil {
		t.Fatalf("SyncFreshness() after the follow error = %v", err)
	}
	if followed.State() != storage.SyncAhead || followed.Behind != 0 {
		t.Fatalf("freshness after the follow = %+v; want bravo only ahead, by its unpushed edit", followed)
	}
}

// TestTheLiveStoreReceivesTheReRootItsMirrorsCloneFollowed drives the
// on-change mirror's two halves at the store: bravo's clone pushes over
// alpha's re-root, following it, and the clone's fetch is landed on bravo,
// whose settle follows the same re-root onto the very head the clone pushed.
// bravo collects below the cut once, under the receive; it holds its own
// edit and reads nothing lit doctor would report as diverged; and alpha
// fast-forwards to bravo's pushed head.
func TestTheLiveStoreReceivesTheReRootItsMirrorsCloneFollowed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newReRootedRemote(t, ctx, alphaOnlyReRoots)
	clone, taken := cloneOf(t, ctx, r.bravo)
	pusher := openSyncOrFatal(t, ctx, clone)
	pushed, err := pusher.SyncPushFromClone(ctx, ctx, remoteName(t, "origin"), "master", unfiredBound(t), false, false)
	if err != nil {
		t.Fatalf("SyncPushFromClone error = %v", err)
	}
	if pushed.Superseded != nil || pushed.Head != headCommit(t, ctx, pusher) {
		t.Fatalf("push = %+v, want the clone's re-rooted head landed", pushed)
	}
	r.assertFollowed(t, pusher, storage.SyncEntryPush)
	bravo := landClone(t, ctx, r.bravo, taken, pusher)
	defer closeOrFail(t, bravo)
	if _, err := bravo.SyncSettleReceived(ctx, remoteName(t, "origin"), "master", ""); err != nil {
		t.Fatalf("SyncSettleReceived(bravo) error = %v", err)
	}
	r.assertFollowed(t, bravo, storage.SyncEntryReceive)
	if head := headCommit(t, ctx, bravo); head != pushed.Head {
		t.Fatalf("bravo's head after the receive is %s; want the head its clone pushed, %s", head, pushed.Head)
	}
	if c := bravo.Collections(); len(c) != 1 || c[0].Entry != storage.SyncEntryReceive || !c[0].Ran {
		t.Fatalf("Collections() = %+v; want the receive's one collection below the cut", c)
	}
	if issue := getIssueOrFatal(t, ctx, bravo, r.ticket); issue.Title != bravoTitle {
		t.Fatalf("bravo's ticket title = %q; want its own %q", issue.Title, bravoTitle)
	}
	assertNotDiverged(t, ctx, bravo)
	r.assertAlphaFastForwardsTo(t, ctx, pushed.Head)
}
