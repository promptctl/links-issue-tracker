package store

import (
	"context"
	"crypto/rand"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/promptctl/links-issue-tracker/internal/dbsnapshot"
)

// TestRemoteOperationsLeaveTheMirrorHoldingOnlyItsAnchor pins what a
// mirror holds between operations: exactly one ref per remote ref, the anchor
// recording the remote snapshot, at the remote's current head. Every operation runs in its
// own session and the session is closed before the mirror is read, because a
// closed session is the state every later process inherits.
//
// Both halves of the assertion carry weight. "Only that ref" is the leak: each
// blobstore instance names its refs with its own UUID, so an instance that is
// never closed leaves one behind per operation and each one pins a whole
// superseded snapshot against git gc. "That ref, at the remote's head" is what
// the cure must not lose: a mirror with no refs at all negotiates its next
// fetch with nothing and downloads the whole snapshot again.
func TestRemoteOperationsLeaveTheMirrorHoldingOnlyItsAnchor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	remote := seedBareGitRemote(t, t.TempDir())
	doltRoot := migratedDoltDir(t)

	st, err := Open(ctx, testEnv(), testStderr(), doltRoot, "ws")
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	commitPayload(t, ctx, st, "c1")
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	operations := []struct {
		name string
		run  func(*Store) error
	}{
		{"push", func(s *Store) error {
			if err := s.SyncAddRemote(ctx, remoteName(t, "origin"), GitBackedRemoteURL(remote)); err != nil {
				return err
			}
			_, err := s.SyncCompactAndPush(ctx, ctx, remoteName(t, "origin"), "master", unfiredBound(t), true, false)
			return err
		}},
		{"fetch", func(s *Store) error { return s.SyncFetch(ctx, remoteName(t, "origin")) }},
		{"pull", func(s *Store) error { _, err := s.SyncPull(ctx, remoteName(t, "origin"), "master"); return err }},
		{"receive", func(s *Store) error { _, err := s.SyncReceive(ctx, remoteName(t, "origin"), "master"); return err }},
		{"fetch again", func(s *Store) error { return s.SyncFetch(ctx, remoteName(t, "origin")) }},
	}
	var mirror string
	for _, op := range operations {
		session, err := OpenSync(ctx, testEnv(), testStderr(), doltRoot, "ws")
		if err != nil {
			t.Fatalf("%s: OpenSync() error = %v", op.name, err)
		}
		runErr := op.run(session)
		mirror = soleMirrorGitDir(t, session)
		if err := session.Close(); err != nil {
			t.Fatalf("%s: Close() error = %v", op.name, err)
		}
		if runErr != nil {
			t.Fatalf("%s: error = %v", op.name, runErr)
		}

		want := []string{anchorRef("origin/dolt/data") + " " + gitRevParse(t, remote, "refs/dolt/data")}
		if got := mirrorRefValues(t, mirror); strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Fatalf("after %s: mirror refs =\n  %s\nwant exactly\n  %s", op.name, strings.Join(got, "\n  "), strings.Join(want, "\n  "))
		}
	}
}

// soleMirrorGitDir is the bare repo of the one mirror a single-remote store
// keeps, failing the test if there is not exactly one.
func soleMirrorGitDir(t *testing.T, s *Store) string {
	t.Helper()
	keys, err := listRemoteCacheKeys(s.remoteCacheBase())
	if err != nil {
		t.Fatalf("listRemoteCacheKeys() error = %v", err)
	}
	if len(keys) != 1 {
		t.Fatalf("cache keys = %v, want exactly one mirror", keys)
	}
	return filepath.Join(s.remoteCacheBase(), keys[0], "repo.git")
}

// mirrorRefValues lists every ref in a mirror as "<name> <object>", sorted.
func mirrorRefValues(t *testing.T, gitDir string) []string {
	t.Helper()
	out, err := mirrorGit(context.Background(), testEnv(), gitDir, nil, "for-each-ref", "--format=%(refname) %(objectname)").Output()
	if err != nil {
		t.Fatalf("for-each-ref in %s: %v", gitDir, err)
	}
	refs := strings.Split(strings.TrimSpace(string(out)), "\n")
	if refs[0] == "" {
		refs = nil
	}
	sort.Strings(refs)
	return refs
}

func gitRevParse(t *testing.T, gitDir, rev string) string {
	t.Helper()
	out, err := mirrorGit(context.Background(), testEnv(), gitDir, nil, "rev-parse", rev).Output()
	if err != nil {
		t.Fatalf("rev-parse %s in %s: %v", rev, gitDir, err)
	}
	return strings.TrimSpace(string(out))
}

// pushedMirror sets up a store pushed once to a fresh bare remote and returns
// its root, the remote, and the mirror the push left, with the push's session
// closed so the mirror is in its between-operations state.
func pushedMirror(t *testing.T) (doltRoot, remote, mirror string) {
	t.Helper()
	ctx := context.Background()
	remote = seedBareGitRemote(t, t.TempDir())
	doltRoot = migratedDoltDir(t)
	st, err := Open(ctx, testEnv(), testStderr(), doltRoot, "ws")
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	commitPayload(t, ctx, st, "c1")
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	session, err := OpenSync(ctx, testEnv(), testStderr(), doltRoot, "ws")
	if err != nil {
		t.Fatalf("OpenSync() error = %v", err)
	}
	if err := session.SyncAddRemote(ctx, remoteName(t, "origin"), GitBackedRemoteURL(remote)); err != nil {
		t.Fatalf("SyncAddRemote() error = %v", err)
	}
	if _, err := session.SyncCompactAndPush(ctx, ctx, remoteName(t, "origin"), "master", unfiredBound(t), true, false); err != nil {
		t.Fatalf("SyncCompactAndPush() error = %v", err)
	}
	mirror = soleMirrorGitDir(t, session)
	if err := session.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	return doltRoot, remote, mirror
}

// gitAt runs git against one repository with a fixed identity and returns its
// trimmed output.
func gitAt(t *testing.T, gitDir string, env []string, stdin string, args ...string) string {
	t.Helper()
	gitEnv := testEnv().With("GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t").With(env...)
	out, err := mirrorGit(context.Background(), gitEnv, gitDir, strings.NewReader(stdin), args...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s: %v\n%s", args, gitDir, err, out)
	}
	return strings.TrimSpace(string(out))
}

// orphanSnapshot writes a commit holding size random bytes into the mirror,
// dated in the past so it sorts as the oldest state, and returns the commit and
// its blob. Only a ref the test points at it keeps it alive.
func orphanSnapshot(t *testing.T, mirror string, size int) (commit, blob string) {
	t.Helper()
	payload := make([]byte, size)
	if _, err := rand.Read(payload); err != nil {
		t.Fatalf("rand.Read() error = %v", err)
	}
	blob = gitAt(t, mirror, nil, string(payload), "hash-object", "-w", "--stdin")
	tree := gitAt(t, mirror, nil, "100644 blob "+blob+"\ttable\n", "mktree")
	commit = gitAt(t, mirror, []string{"GIT_COMMITTER_DATE=2020-01-01T00:00:00Z", "GIT_AUTHOR_DATE=2020-01-01T00:00:00Z"}, "", "commit-tree", tree, "-m", "a superseded snapshot")
	return commit, blob
}

// TestSweepCollectsOrphanedInstanceRefsAndKeepsTheNewestTrackingRefAsTheAnchor
// drives the sweep over a mirror no store was ever torn down on: instance refs
// in both of Dolt's namespaces and no anchor. The newest tracking ref's
// snapshot becomes the anchor, so the mirror keeps something to
// negotiate with — not the newer-dated local ref, which names a commit the
// remote never received. Every orphan goes, and so do the objects only an
// orphan reached, which is what the reclaimed figure counts. A ref shaped
// almost like an instance ref is not one, so it is not the sweep's to delete.
func TestSweepCollectsOrphanedInstanceRefsAndKeepsTheNewestTrackingRefAsTheAnchor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	doltRoot, remote, mirror := pushedMirror(t)
	lastKnown := anchorRef("origin/dolt/data")
	head := gitRevParse(t, remote, "refs/dolt/data")
	gitAt(t, mirror, nil, "", "update-ref", "-d", lastKnown)

	const snapshotSize = 1 << 20
	oldCommit, oldBlob := orphanSnapshot(t, mirror, snapshotSize)
	// Dated after every tracking ref, as a writer's local commit made after
	// its last fetch is, so a publish that considered local refs picks it.
	unpushed := gitAt(t, mirror, []string{"GIT_COMMITTER_DATE=2099-01-01T00:00:00Z"}, "", "commit-tree", oldCommit+"^{tree}", "-m", "a commit the remote never received")
	newestOrphan := "refs/dolt/remotes/origin/dolt/data/" + uuid.NewString()
	oldOrphan := "refs/dolt/remotes/origin/dolt/data/" + uuid.NewString()
	localOrphan := "refs/dolt/blobstore/origin/dolt/data/" + uuid.NewString()
	notAnInstance := "refs/dolt/remotes/origin/dolt/data/{" + uuid.NewString() + "}"
	gitAt(t, mirror, nil, "", "update-ref", newestOrphan, head)
	gitAt(t, mirror, nil, "", "update-ref", oldOrphan, oldCommit)
	gitAt(t, mirror, nil, "", "update-ref", localOrphan, unpushed)
	gitAt(t, mirror, nil, "", "update-ref", notAnInstance, head)

	session, err := OpenSync(ctx, testEnv(), testStderr(), doltRoot, "ws")
	if err != nil {
		t.Fatalf("OpenSync() error = %v", err)
	}
	defer session.Close()
	outcome := session.sweepOrphanedRefs(ctx)

	if outcome.Problem != "" || outcome.Removed != 3 {
		t.Fatalf("sweep outcome = %+v, want 3 refs removed and no problem", outcome)
	}
	if outcome.Reclaimed < snapshotSize {
		t.Fatalf("sweep reclaimed %d bytes, want at least the %d-byte snapshot only orphans reached", outcome.Reclaimed, snapshotSize)
	}
	want := []string{lastKnown + " " + head, notAnInstance + " " + head}
	sort.Strings(want)
	if got := mirrorRefValues(t, mirror); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("mirror refs after sweep =\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
	if err := mirrorGit(context.Background(), testEnv(), mirror, nil, "cat-file", "-e", oldBlob).Run(nil, nil); err == nil {
		t.Fatalf("the snapshot only orphans reached (%s) is still in the mirror", oldBlob)
	}
}

// TestSweepKeepsAnExistingAnchor pins the other arm of the record: a
// mirror that already has an anchor keeps it, even when an orphan names a
// newer-dated state, because a torn-down store recorded it, which is the
// same standing any orphan would have.
func TestSweepKeepsAnExistingAnchor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	doltRoot, remote, mirror := pushedMirror(t)
	head := gitRevParse(t, remote, "refs/dolt/data")
	oldCommit, _ := orphanSnapshot(t, mirror, 1024)
	// Dated after the head, so a sweep that recorded the newest orphan over
	// an existing anchor would pick this one.
	newer := gitAt(t, mirror, []string{"GIT_COMMITTER_DATE=2099-01-01T00:00:00Z"}, "", "commit-tree", oldCommit+"^{tree}", "-m", "a newer-dated orphan")
	gitAt(t, mirror, nil, "", "update-ref", "refs/dolt/remotes/origin/dolt/data/"+uuid.NewString(), newer)

	session, err := OpenSync(ctx, testEnv(), testStderr(), doltRoot, "ws")
	if err != nil {
		t.Fatalf("OpenSync() error = %v", err)
	}
	defer session.Close()
	if outcome := session.sweepOrphanedRefs(ctx); outcome.Problem != "" || outcome.Removed != 1 {
		t.Fatalf("sweep outcome = %+v, want 1 ref removed and no problem", outcome)
	}
	want := []string{anchorRef("origin/dolt/data") + " " + head}
	if got := mirrorRefValues(t, mirror); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("mirror refs after sweep = %v, want %v", got, want)
	}
}

// TestSyncCompactAndPushReportsTheSweep proves the sweep's account reaches the
// push's maintenance report, the line the CLI prints and writes into the sync
// trace's "maintenance" key (TestSyncPushTraceMetadataCarriesTheMaintenanceReport
// pins that half), and that a push over a leaky mirror leaves only the anchor
// behind.
func TestSyncCompactAndPushReportsTheSweep(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	doltRoot, remote, mirror := pushedMirror(t)
	oldCommit, _ := orphanSnapshot(t, mirror, 1<<20)
	gitAt(t, mirror, nil, "", "update-ref", "refs/dolt/remotes/origin/dolt/data/"+uuid.NewString(), oldCommit)

	session, err := OpenSync(ctx, testEnv(), testStderr(), doltRoot, "ws")
	if err != nil {
		t.Fatalf("OpenSync() error = %v", err)
	}
	commitPayload(t, ctx, session, "c2")
	result, err := session.SyncCompactAndPush(ctx, ctx, remoteName(t, "origin"), "master", unfiredBound(t), false, false)
	if closeErr := session.Close(); closeErr != nil {
		t.Fatalf("Close() error = %v", closeErr)
	}
	if err != nil {
		t.Fatalf("SyncCompactAndPush() error = %v", err)
	}
	if !strings.Contains(result.Maintenance, "remote-cache ref sweep: removed 1 orphaned ref, reclaimed ") {
		t.Fatalf("Maintenance = %q, want the sweep's account of the one orphaned ref", result.Maintenance)
	}
	want := []string{anchorRef("origin/dolt/data") + " " + gitRevParse(t, remote, "refs/dolt/data")}
	if got := mirrorRefValues(t, mirror); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("mirror refs after the push = %v, want %v", got, want)
	}
}

// TestSyncCompactSweepsAndReportsItInDetail proves the sweep rides every
// compaction, not only the push's: a workspace that never pushes compacts
// through SyncCompact (`lit sync compact`, and the backstop), and its leaked refs
// must be collected there too. The account lands in Detail, which the CLI prints
// and writes into the compaction trace's "detail" key.
func TestSyncCompactSweepsAndReportsItInDetail(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	doltRoot, remote, mirror := pushedMirror(t)
	oldCommit, _ := orphanSnapshot(t, mirror, 1<<20)
	gitAt(t, mirror, nil, "", "update-ref", "refs/dolt/remotes/origin/dolt/data/"+uuid.NewString(), oldCommit)

	session, err := OpenSync(ctx, testEnv(), testStderr(), doltRoot, "ws")
	if err != nil {
		t.Fatalf("OpenSync() error = %v", err)
	}
	outcome, err := session.SyncCompact(ctx, GCNewGen)
	if closeErr := session.Close(); closeErr != nil {
		t.Fatalf("Close() error = %v", closeErr)
	}
	if err != nil {
		t.Fatalf("SyncCompact() error = %v", err)
	}
	if !strings.Contains(outcome.Detail, "remote-cache ref sweep: removed 1 orphaned ref, reclaimed ") {
		t.Fatalf("Detail = %q, want the sweep's account of the one orphaned ref", outcome.Detail)
	}
	want := []string{anchorRef("origin/dolt/data") + " " + gitRevParse(t, remote, "refs/dolt/data")}
	if got := mirrorRefValues(t, mirror); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("mirror refs after the compaction = %v, want %v", got, want)
	}
}

// TestBackgroundReceiveLandsTheClonesAnchor drives the automatic
// receive's shape over a git-backed remote: a peer moves the remote, a clone of
// the live store fetches it, and LandFetchedHead carries the fetch back. The
// live mirror must end as its own fetch would have left it — only its
// anchor, at the remote's new head, with the objects behind it — or
// every later receive's clone starts from a mirror that never learned what the
// last one fetched.
func TestBackgroundReceiveLandsTheClonesAnchor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	live, remote, mirror := pushedMirror(t)
	base := t.TempDir()
	copyOf := func(name string) string {
		dst := filepath.Join(base, name, "dolt")
		if err := dbsnapshot.CloneTree(ctx, live, dst); err != nil {
			t.Fatalf("CloneTree(%s) error = %v", name, err)
		}
		return dst
	}

	peer := copyOf("peer")
	st, err := Open(ctx, testEnv(), testStderr(), peer, "ws")
	if err != nil {
		t.Fatalf("Open(peer) error = %v", err)
	}
	commitPayload(t, ctx, st, "peer")
	if err := st.Close(); err != nil {
		t.Fatalf("Close(peer) error = %v", err)
	}
	peerSync, err := OpenSync(ctx, testEnv(), testStderr(), peer, "ws")
	if err != nil {
		t.Fatalf("OpenSync(peer) error = %v", err)
	}
	_, pushErr := peerSync.SyncPush(ctx, remoteName(t, "origin"), "master", false, false)
	if err := peerSync.Close(); err != nil {
		t.Fatalf("Close(peer sync) error = %v", err)
	}
	if pushErr != nil {
		t.Fatalf("SyncPush(peer) error = %v", pushErr)
	}
	head := gitRevParse(t, remote, "refs/dolt/data")

	cloneRoot := copyOf("clone")
	clone := takenClone(t, ctx, cloneRoot)
	cloneSync, err := OpenSync(ctx, testEnv(), testStderr(), cloneRoot, "ws")
	if err != nil {
		t.Fatalf("OpenSync(clone) error = %v", err)
	}
	fetchErr := cloneSync.SyncFetch(ctx, remoteName(t, "origin"))
	if err := cloneSync.Close(); err != nil {
		t.Fatalf("Close(clone) error = %v", err)
	}
	if fetchErr != nil {
		t.Fatalf("SyncFetch(clone) error = %v", fetchErr)
	}
	if _, err := LandFetchedHead(ctx, testEnv(), testStderr(), live, clone, remoteName(t, "origin"), "master", nil); err != nil {
		t.Fatalf("LandFetchedHead() error = %v", err)
	}

	want := []string{anchorRef("origin/dolt/data") + " " + head}
	if got := mirrorRefValues(t, mirror); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("live mirror refs after the landing = %v, want %v", got, want)
	}
	if got := gitAt(t, mirror, nil, "", "cat-file", "-t", head); got != "commit" {
		t.Fatalf("live mirror holds %s as %q, want the fetched commit", head, got)
	}
}

// TestSweepMovesAnOlderLitsAnchorToTheAnchor drives the sweep over a mirror
// an older lit left, holding that lit's anchor under refs/dolt/last-known/.
// The remote held the state it names, so with no anchor it becomes the
// anchor; beside an anchor it is only an orphan. Either way it goes, and
// nothing pins its snapshot against git gc.
func TestSweepMovesAnOlderLitsAnchorToTheAnchor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, c := range []struct {
		name       string
		withAnchor bool
	}{{"with no anchor", false}, {"beside an anchor", true}} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			doltRoot, remote, mirror := pushedMirror(t)
			anchor := anchorRef("origin/dolt/data")
			head := gitRevParse(t, remote, "refs/dolt/data")
			older, _ := orphanSnapshot(t, mirror, 1024)
			legacy, want := older, older
			if c.withAnchor {
				want = head
			} else {
				gitAt(t, mirror, nil, "", "update-ref", "-d", anchor)
			}
			gitAt(t, mirror, nil, "", "update-ref", "refs/dolt/last-known/origin/dolt/data", legacy)

			session, err := OpenSync(ctx, testEnv(), testStderr(), doltRoot, "ws")
			if err != nil {
				t.Fatalf("OpenSync() error = %v", err)
			}
			defer session.Close()
			if outcome := session.sweepOrphanedRefs(ctx); outcome.Problem != "" || outcome.Removed != 1 {
				t.Fatalf("sweep outcome = %+v, want 1 ref removed and no problem", outcome)
			}
			if got, want := mirrorRefValues(t, mirror), []string{anchor + " " + want}; !slices.Equal(got, want) {
				t.Fatalf("mirror refs after sweep = %v, want %v", got, want)
			}
		})
	}
}
