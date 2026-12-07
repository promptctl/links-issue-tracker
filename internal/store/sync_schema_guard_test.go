package store

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/store/migrations"
)

// futureColumn is the column the future schema added to issues, and
// futureColumnValue the value the seeded issue holds in it: a field this
// binary's model does not name, so a write that keeps it is the model's
// column-named update and a write that resets it re-created the row.
const (
	futureColumn      = "future_note"
	futureColumnValue = "kept by the newer schema"
)

// seedFutureSchemaRemote seeds a remote whose head records a goose schema version
// ABOVE this binary's registry max — the shape a NEWER binary leaves behind after
// advancing the shared remote. It adds futureColumn to issues, sets the seeded
// issue's value in it, stamps a synthetic future goose_db_version row and
// pushes; the first push is to an empty remote, so it creates the branch and
// lands. Returns the seeded issue id and the future version. This binary
// cannot itself produce that version, and it may write the head: it sets no
// minimum writer schema (pushMinWriterSchema adds one).
func seedFutureSchemaRemote(t *testing.T, ctx context.Context, root, remoteURL string) (model.ID, int64) {
	t.Helper()
	registryMax, err := migrations.MaxVersion()
	if err != nil {
		t.Fatalf("MaxVersion: %v", err)
	}
	future := registryMax + 1

	st, err := Open(ctx, testEnv(), testStderr(), root, "ws")
	if err != nil {
		t.Fatalf("Open(seed %s): %v", root, err)
	}
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("seed epic"), Lane: storage.SharedLane, Topic: "topic", IssueType: "epic"})
	if err != nil {
		t.Fatalf("CreateIssue(seed epic): %v", err)
	}
	issue, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("seed"), Lane: storage.SharedLane, Topic: "topic", IssueType: "task", ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue(seed): %v", err)
	}
	if _, err := st.db.ExecContext(ctx,
		`ALTER TABLE issues ADD COLUMN `+futureColumn+` text NOT NULL DEFAULT ''`); err != nil {
		t.Fatalf("add the future schema's column: %v", err)
	}
	if _, err := st.db.ExecContext(ctx,
		`UPDATE issues SET `+futureColumn+` = ? WHERE id = ?`, futureColumnValue, issue.ID); err != nil {
		t.Fatalf("set the future schema's column: %v", err)
	}
	if _, err := st.db.ExecContext(ctx,
		`INSERT INTO goose_db_version (version_id, is_applied) VALUES (?, 1)`, future); err != nil {
		t.Fatalf("insert synthetic future goose row: %v", err)
	}
	if err := st.commitWorkingSet(ctx, "seed: synthetic future schema marker"); err != nil {
		t.Fatalf("commit future marker: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close(seed): %v", err)
	}

	// The newer binary's release carries the schema it pushes.
	sync, err := OpenSync(ctx, envWithCeiling(ceilingAt(future)), testStderr(), root, "ws")
	if err != nil {
		t.Fatalf("OpenSync(seed): %v", err)
	}
	if err := sync.SyncAddRemote(ctx, remoteName(t, "origin"), remoteURL); err != nil {
		t.Fatalf("SyncAddRemote(seed): %v", err)
	}
	if _, err := sync.SyncPush(ctx, remoteName(t, "origin"), "master", true, false); err != nil {
		t.Fatalf("SyncPush(seed): %v", err)
	}
	if err := sync.Close(); err != nil {
		t.Fatalf("Close(seed sync): %v", err)
	}
	return issue.ID, future
}

// TestRemoteHeadSchemaReadsVersion proves the read primitive returns the remote
// head's applied schema version as raw data, AS OF the commit hash — no branch
// move, no lift.
func TestRemoteHeadSchemaReadsVersion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base := t.TempDir()
	rootA := migratedDoltDir(t)
	rootB := unrelatedDoltDir(t)
	remoteURL := "file://" + filepath.Join(base, "remote")

	_, future := seedFutureSchemaRemote(t, ctx, rootA, remoteURL)
	adoptRemote(t, ctx, rootB, remoteURL)

	syncB := openSyncOrFatal(t, ctx, rootB)
	defer syncB.Close()
	if err := syncB.SyncFetch(ctx, remoteName(t, "origin")); err != nil {
		t.Fatalf("SyncFetch: %v", err)
	}
	head, synced, err := syncB.trackingHeadHash(ctx, remoteName(t, "origin"), "master")
	if err != nil || !synced {
		t.Fatalf("trackingHeadHash: synced=%v err=%v", synced, err)
	}
	version, err := syncB.remoteHeadSchema(ctx, head)
	if err != nil {
		t.Fatalf("remoteHeadSchema: %v", err)
	}
	if version != future {
		t.Fatalf("remote head version = %d, want %d", version, future)
	}
}

// TestGuardRemoteSchemaAheadDetects proves the guard returns the typed refusal
// carrying the versions and the minimum writer schema when the remote head is
// one this binary may not write. B adopts the newer head while this binary may
// still write it, then fetches the write rule A pushed.
func TestGuardRemoteSchemaAheadDetects(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base := t.TempDir()
	rootA := migratedDoltDir(t)
	rootB := unrelatedDoltDir(t)
	remoteURL := "file://" + filepath.Join(base, "remote")

	_, future := seedFutureSchemaRemote(t, ctx, rootA, remoteURL)
	registryMax, _ := migrations.MaxVersion()
	adoptRemote(t, ctx, rootB, remoteURL)
	pushMinWriterSchema(t, ctx, rootA, future)

	syncB := openSyncOrFatal(t, ctx, rootB)
	defer syncB.Close()
	if err := syncB.SyncFetch(ctx, remoteName(t, "origin")); err != nil {
		t.Fatalf("SyncFetch: %v", err)
	}
	err := syncB.refuseTrackingHeadAhead(ctx, remoteName(t, "origin"), "master")
	var ahead *RemoteSchemaAheadError
	if !errors.As(err, &ahead) {
		t.Fatalf("s.refuseSchemaAhead(tracking head) = %v, want *RemoteSchemaAheadError", err)
	}
	if ahead.Schema != future || ahead.MaxSupported != registryMax || ahead.MinWriterSchema != future {
		t.Fatalf("refusal = %+v, want Schema=%d Max=%d MinWriterSchema=%d", ahead, future, registryMax, future)
	}
}

// TestGuardRemoteSchemaNotAheadAtOrBelowMax proves the guard is a no-op when the
// remote head is at or below this binary's registry max — so the existing
// same-schema and old-schema sync paths are not falsely blocked. A never-synced
// branch (no tracking ref) is likewise a no-op.
func TestGuardRemoteSchemaNotAheadAtOrBelowMax(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base := t.TempDir()
	rootA := migratedDoltDir(t)
	rootB := unrelatedDoltDir(t)
	remoteURL := "file://" + filepath.Join(base, "remote")

	seedReconcileRemote(t, ctx, rootA, remoteURL) // remote at registry max
	adoptRemote(t, ctx, rootB, remoteURL)

	syncB := openSyncOrFatal(t, ctx, rootB)
	defer syncB.Close()
	if err := syncB.SyncFetch(ctx, remoteName(t, "origin")); err != nil {
		t.Fatalf("SyncFetch: %v", err)
	}
	if err := syncB.refuseTrackingHeadAhead(ctx, remoteName(t, "origin"), "master"); err != nil {
		t.Fatalf("guard at-or-below max = %v, want nil", err)
	}
	// A branch the remote has never seen has no tracking ref, so the guard cannot
	// and must not block it.
	if err := syncB.refuseTrackingHeadAhead(ctx, remoteName(t, "origin"), "no-such-branch"); err != nil {
		t.Fatalf("guard never-synced branch = %v, want nil", err)
	}
}

// refuseTrackingHeadAhead is the schema-ahead verdict on a branch's tracking
// head: the reconcile's refusal (refuseSchemaAhead) on the head's
// operability, so the detection tests judge the one verdict on a fetched head
// without driving a divergence.
func (s *Store) refuseTrackingHeadAhead(ctx context.Context, remote storage.RemoteName, branch string) error {
	remoteHead, err := s.trackingHeadSchema(ctx, remote, branch)
	if err != nil {
		return err
	}
	op, err := s.headOperability(ctx, remoteHead)
	if err != nil {
		return err
	}
	return refuseSchemaAhead(remote, branch, op)
}

// TestAPushAtTheRemotesOwnSchemaLands is the push-path acceptance of the
// decision in design-docs/schema-reversibility.md ("A push at the remote's
// own schema lands"): a checkout that adopted a remote head at a schema above
// this binary's, and wrote under it as the open admits, pushes. A fresh clone
// sees the edit, the remote head's schema after the push is still the ahead
// version, and the column the newer schema added still holds its value on the
// edited row: the write was the model's column-named update and the push
// carried the row as written, so a commit at R is no regression. This
// binary's released ceiling (testEnv: the registry max) is below R, so the
// landing also pins that the ceiling judges a raise only.
func TestAPushAtTheRemotesOwnSchemaLands(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base := t.TempDir()
	rootA := migratedDoltDir(t)
	rootB := unrelatedDoltDir(t)
	rootC := filepath.Join(base, "c")
	remoteURL := "file://" + filepath.Join(base, "remote")

	id, future := seedFutureSchemaRemote(t, ctx, rootA, remoteURL)
	adoptRemote(t, ctx, rootB, remoteURL)
	// B's open admits the write: the store is ahead of the binary with its
	// baseline intact and no minimum writer schema above the binary's.
	updateLocal(t, ctx, rootB, id, storage.UpdateIssueInput{Lane: strptr("from-b")})

	syncB := openSyncOrFatal(t, ctx, rootB)
	if err := syncB.SyncFetch(ctx, remoteName(t, "origin")); err != nil {
		t.Fatalf("SyncFetch: %v", err)
	}
	pushed, err := syncB.SyncPush(ctx, remoteName(t, "origin"), "master", false, false)
	if err != nil {
		t.Fatalf("SyncPush at the remote's own schema = %v, want the push to land", err)
	}
	if head := trackingSchema(t, ctx, syncB); head.head != pushed.Head || head.version != future {
		t.Fatalf("remote head after the push = %+v, want the pushed head %s at schema %d", head, pushed.Head, future)
	}
	// syncB is done with its work; close before opening rootC below and hold
	// nothing open past this point.
	if err := syncB.Close(); err != nil {
		t.Fatalf("syncB.Close(): %v", err)
	}

	// A fresh clone sees B's edit.
	adoptRemote(t, ctx, rootC, remoteURL)
	stC, err := Open(ctx, testEnv(), testStderr(), rootC, "ws")
	if err != nil {
		t.Fatalf("Open(C): %v", err)
	}
	defer stC.Close()
	if got := getIssueOrFatal(t, ctx, stC, id); got.Lane != "from-b" {
		t.Fatalf("B's edit did not reach the remote (lane=%q, want %q)", got.Lane, "from-b")
	}
	// The newer schema's column survived B's write and the push on the row B
	// edited: the write B's open admitted named only this binary's columns.
	var note string
	if err := stC.db.QueryRowContext(ctx, `SELECT `+futureColumn+` FROM issues WHERE id = ?`, id).Scan(&note); err != nil {
		t.Fatalf("read the future schema's column at C: %v", err)
	}
	if note != futureColumnValue {
		t.Fatalf("the future schema's column on the edited row = %q, want %q: B's write or push reset a column this binary does not know", note, futureColumnValue)
	}
}

// A checkout that adopted a remote head at a schema above this binary's, one
// this binary may write, and diverged from it, reconciles onto it and pushes.
// Both sides' edits reach the remote, and the newer schema's column keeps its
// value on the row both sides edited, which the replay wrote: on the
// checkout's store and at the remote head.
func TestAReconcileOntoANewerHeadThisBinaryMayWriteKeepsWhatItAdded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base := t.TempDir()
	rootA := migratedDoltDir(t)
	rootB := unrelatedDoltDir(t)
	remoteURL := "file://" + filepath.Join(base, "remote")

	id, future := seedFutureSchemaRemote(t, ctx, rootA, remoteURL)
	adoptRemote(t, ctx, rootB, remoteURL)

	// A edits LANE and pushes; B edits PRIORITY locally, so B is diverged
	// from a remote head at the future schema.
	updateAndPush(t, ctx, rootA, id, storage.UpdateIssueInput{Lane: strptr("alpha")})
	updateLocal(t, ctx, rootB, id, storage.UpdateIssueInput{Priority: ptr(model.PriorityUrgent)})

	syncB := openSyncOrFatal(t, ctx, rootB)
	defer syncB.Close()
	if err := syncB.SyncFetch(ctx, remoteName(t, "origin")); err != nil {
		t.Fatalf("SyncFetch(B): %v", err)
	}
	res, err := syncB.SyncReconcile(ctx, remoteName(t, "origin"), "master")
	if err != nil {
		t.Fatalf("SyncReconcile onto a newer head this binary may write: %v", err)
	}
	if res.State != storage.SyncReconcileLinearized {
		t.Fatalf("reconcile state = %q, want %q", res.State, storage.SyncReconcileLinearized)
	}
	if _, err := syncB.SyncPush(ctx, remoteName(t, "origin"), "master", false, false); err != nil {
		t.Fatalf("SyncPush(B) after the reconcile: %v", err)
	}
	if head := trackingSchema(t, ctx, syncB); head.version != future {
		t.Fatalf("remote head after B's push = %+v, want it at schema %d", head, future)
	}
	for _, at := range []string{"HEAD", "remotes/origin/master"} {
		var lane, note string
		var priority int
		if err := syncB.db.QueryRowContext(ctx,
			`SELECT lane, priority, `+futureColumn+` FROM issues AS OF '`+at+`' WHERE id = ?`, id).Scan(&lane, &priority, &note); err != nil {
			t.Fatalf("read the edited row at %s: %v", at, err)
		}
		if lane != "alpha" || model.Priority(priority) != model.PriorityUrgent {
			t.Fatalf("the edited row at %s has lane %q priority %d, want A's lane and B's priority", at, lane, priority)
		}
		if note != futureColumnValue {
			t.Fatalf("the future schema's column at %s = %q, want %q: the replay reset a column it does not name", at, note, futureColumnValue)
		}
	}
}

// TestSyncReconcileRefusesWhenRemoteSchemaAhead is the reconcile-path acceptance:
// a diverged clone at max M reconciling against a remote head at schema N>M is
// refused with the typed error BEFORE any write — its local head is untouched (no
// regressed replay commit) and the remote is unchanged.
func TestSyncReconcileRefusesWhenRemoteSchemaAhead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base := t.TempDir()
	rootA := migratedDoltDir(t)
	rootB := unrelatedDoltDir(t)
	remoteURL := "file://" + filepath.Join(base, "remote")

	// Remote starts at the CURRENT schema so both sides can build a real divergence.
	id := seedReconcileRemote(t, ctx, rootA, remoteURL)
	adoptRemote(t, ctx, rootB, remoteURL)
	updateLocal(t, ctx, rootB, id, storage.UpdateIssueInput{Lane: strptr("from-b")}) // B: 1 ahead

	// A advances the remote divergently AND bumps it to a future schema in the same
	// push. The push runs while the remote is still at the current schema, so the
	// guard does not block the bump itself; only clones that fetch it are refused.
	advanceRemoteToFutureSchema(t, ctx, rootA, id, storage.UpdateIssueInput{Lane: strptr("from-a")})

	syncB := openSyncOrFatal(t, ctx, rootB)
	defer syncB.Close()
	if err := syncB.SyncFetch(ctx, remoteName(t, "origin")); err != nil {
		t.Fatalf("SyncFetch(B): %v", err)
	}
	fresh, err := syncB.SyncFreshness(ctx, remoteName(t, "origin"), "master")
	if err != nil {
		t.Fatalf("SyncFreshness: %v", err)
	}
	if fresh.State() != storage.SyncDiverged {
		t.Fatalf("pre-reconcile state = %v, want diverged", fresh.State())
	}
	localHeadBefore := headCommit(t, ctx, syncB)

	res, err := syncB.SyncReconcile(ctx, remoteName(t, "origin"), "master")
	var ahead *RemoteSchemaAheadError
	if !errors.As(err, &ahead) {
		t.Fatalf("SyncReconcile onto ahead remote = %v (state %q), want *RemoteSchemaAheadError", err, res.State)
	}
	// Zero write: the local head did not move (no regressed replay commit landed),
	// and no recovery snapshot was taken.
	if after := headCommit(t, ctx, syncB); after != localHeadBefore {
		t.Fatalf("reconcile moved the local head despite refusing: %q -> %q", localHeadBefore, after)
	}
	assertWorkingSetClean(t, ctx, syncB)
	assertScratchBranchCleanedUp(t, ctx, syncB)
}

// advanceRemoteToFutureSchema applies a field edit at root, stamps a synthetic
// future goose schema version, and pushes — all while the remote is still at the
// current schema, so the push is not self-blocked. The remote head then sits at a
// schema this binary cannot produce.
func advanceRemoteToFutureSchema(t *testing.T, ctx context.Context, root string, id model.ID, in storage.UpdateIssueInput) {
	t.Helper()
	updateLocal(t, ctx, root, id, in) // commits the divergent edit
	registryMax, err := migrations.MaxVersion()
	if err != nil {
		t.Fatalf("MaxVersion: %v", err)
	}
	st, err := Open(ctx, testEnv(), testStderr(), root, "ws")
	if err != nil {
		t.Fatalf("Open(advance %s): %v", root, err)
	}
	if _, err := st.db.ExecContext(ctx,
		`INSERT INTO goose_db_version (version_id, is_applied) VALUES (?, 1)`, registryMax+1); err != nil {
		t.Fatalf("insert synthetic future goose row: %v", err)
	}
	if err := st.commitWorkingSet(ctx, "advance: synthetic future schema marker"); err != nil {
		t.Fatalf("commit future marker: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close(advance): %v", err)
	}
	pushMinWriterSchema(t, ctx, root, registryMax+1)
}

// pushMinWriterSchema pushes, from root, a commit setting the minimum writer
// schema to future, as the newer binary whose release carries it would. It
// runs the stamp on a store already open, since this binary's own open
// refuses a store whose minimum writer schema is above its registry.
func pushMinWriterSchema(t *testing.T, ctx context.Context, root string, future int64) {
	t.Helper()
	sync, err := OpenSync(ctx, envWithCeiling(ceilingAt(future)), testStderr(), root, "ws")
	if err != nil {
		t.Fatalf("OpenSync(%s): %v", root, err)
	}
	if _, err := sync.db.ExecContext(ctx, `INSERT INTO meta (meta_key, meta_value) VALUES (?, ?)`, minWriterSchemaKey, strconv.FormatInt(future, 10)); err != nil {
		t.Fatalf("stamp the minimum writer schema: %v", err)
	}
	if err := sync.commitWorkingSet(ctx, "a write rule this binary predates"); err != nil {
		t.Fatalf("commit the minimum writer schema: %v", err)
	}
	if _, err := sync.SyncPush(ctx, remoteName(t, "origin"), "master", false, false); err != nil {
		t.Fatalf("SyncPush(%s): %v", root, err)
	}
	if err := sync.Close(); err != nil {
		t.Fatalf("Close(%s): %v", root, err)
	}
}

func TestIsDoltCommitHash(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in   string
		want bool
	}{
		{"ou5cgn2ialas6nfhb0eo6avngkjblh0v", true}, // real 32-char base32 hash
		{"00000000000000000000000000000000", true},
		{"ou5cgn2ialas6nfhb0eo6avngkjblh0", false},   // 31 chars
		{"ou5cgn2ialas6nfhb0eo6avngkjblh0vv", false}, // 33 chars
		{"ou5cgn2ialas6nfhb0eo6avngkjblh0w", false},  // 'w' is outside base32
		{"OU5CGN2IALAS6NFHB0EO6AVNGKJBLH0V", false},  // uppercase not produced by Dolt
		{"", false},
	}
	for _, c := range cases {
		if got := isDoltCommitHash(c.in); got != c.want {
			t.Errorf("isDoltCommitHash(%q) = %v, want %v", c.in, got, c.want)
		}
	}
}

// TestRemoteSchemaAheadErrorStatesTheRequirement pins what the refusal tells
// an operator: the remote, both versions, every reason this binary may not
// write the head, `lit upgrade` to a lit supporting the remote's schema, and
// `lit downgrade --schema` below the contract only when a contract's minimum
// writer is what locks this binary out. It never names a build identity to
// install.
func TestRemoteSchemaAheadErrorStatesTheRequirement(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		head      storage.Operability
		want      []string
		stepsBack bool
	}{
		{
			name:      "a contract's minimum writer locks this binary out",
			head:      storage.Operability{Schema: 5, MaxSupported: 4, MinWriterSchema: 5, LockingContract: 5},
			want:      []string{"its minimum writer schema is 5, a write rule this binary predates", "below contract schema 5 with `lit downgrade --schema 4`"},
			stepsBack: true,
		},
		{
			name: "a minimum writer no contract this binary can step back declares",
			head: storage.Operability{Schema: 5, MaxSupported: 4, MinWriterSchema: 5},
			want: []string{"its minimum writer schema is 5, a write rule this binary predates"},
		},
		{
			name: "a minimum writer that cannot be read",
			head: storage.Operability{Schema: 5, MaxSupported: 4, MinWriterSchemaErr: errors.New("not a version"), LockingContract: 5},
			want: []string{"its minimum writer schema cannot be read (not a version)"},
		},
		{
			name: "a shape lacking what this binary reads",
			head: storage.Operability{Schema: 5, MaxSupported: 4, MissingShape: []string{"issues.title", "labels"}},
			want: []string{"its schema lacks tables or columns this binary reads: issues.title, labels"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := refuseSchemaAhead(remoteName(t, "origin"), "master", tc.head)
			var refused *RemoteSchemaAheadError
			if !errors.As(err, &refused) {
				t.Fatalf("refuseSchemaAhead = %v, want *RemoteSchemaAheadError", err)
			}
			msg := refused.Error()
			for _, want := range append([]string{"origin/master", "schema version 5", "up to 4", "lit upgrade", "supports schema version 5"}, tc.want...) {
				if !strings.Contains(msg, want) {
					t.Errorf("refusal missing %q:\n%s", want, msg)
				}
			}
			if got := strings.Contains(msg, "lit downgrade --schema"); got != tc.stepsBack {
				t.Errorf("refusal names a step-back = %v, want %v:\n%s", got, tc.stepsBack, msg)
			}
			if strings.Contains(msg, "--to") {
				t.Errorf("refusal named a build to install by identity:\n%s", msg)
			}
		})
	}
}

// TestAReconcileReplaysOntoAHeadThisBinaryMayWrite pins the other side of the
// refusal: a head this binary may write, whether at its schema or ahead of
// it, and a remote this store holds no head of, are not refused.
func TestAReconcileReplaysOntoAHeadThisBinaryMayWrite(t *testing.T) {
	t.Parallel()
	for name, head := range map[string]storage.Operability{
		"a remote this store holds no head of":          {},
		"a head at this binary's schema":                {Schema: 4, MaxSupported: 4},
		"a newer head declaring no minimum writer":      {Schema: 5, MaxSupported: 4},
		"a newer head whose minimum writer it supports": {Schema: 5, MaxSupported: 4, MinWriterSchema: 4},
	} {
		if err := refuseSchemaAhead(remoteName(t, "origin"), "master", head); err != nil {
			t.Errorf("%s: refuseSchemaAhead = %v, want nil", name, err)
		}
	}
}

// TestABehindLandingAdoptsAnAheadHeadAndReportsIt pins the decision on the
// receive's landing: a clone that is merely behind a remote whose head is at
// a schema above this binary lands that head (the landing authors no commit,
// so there is nothing for the schema-ahead refusal to guard; the open decides
// what this binary may do with the store it finds), and every settle reports
// the remote head's schema against this binary as a value, whatever state it
// ended in: the behind landing, the up-to-date settle after it, and the
// reconcile's not-diverged answer. A surface that ends the remote-schema
// episode reads that value instead of inferring it from the state.
func TestABehindLandingAdoptsAnAheadHeadAndReportsIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base := t.TempDir()
	rootA := migratedDoltDir(t)
	rootB := unrelatedDoltDir(t)
	remoteURL := "file://" + filepath.Join(base, "remote")
	registryMax, err := migrations.MaxVersion()
	if err != nil {
		t.Fatalf("MaxVersion: %v", err)
	}

	// The remote starts at the current schema; B adopts it and writes nothing.
	id := seedReconcileRemote(t, ctx, rootA, remoteURL)
	adoptRemote(t, ctx, rootB, remoteURL)
	// A advances the remote and raises it to a future schema; B is now behind.
	advanceRemoteToFutureSchema(t, ctx, rootA, id, storage.UpdateIssueInput{Lane: strptr("from-a")})

	syncB := openSyncOrFatal(t, ctx, rootB)
	defer syncB.Close()
	origin := remoteName(t, "origin")
	want := storage.Operability{Schema: registryMax + 1, MaxSupported: registryMax, MinWriterSchema: registryMax + 1}

	landed, err := syncB.SyncReceive(ctx, origin, "master")
	if err != nil {
		t.Fatalf("SyncReceive(B behind an ahead remote) error = %v, want the landing", err)
	}
	if landed.State != storage.SyncReceiveFastForwarded || !sameOperability(landed.RemoteOperability, want) {
		t.Fatalf("SyncReceive = %+v, want fast_forwarded reporting %+v", landed, want)
	}
	tracking, err := commitHashOfRef(ctx, syncB.db, "remotes/origin/master")
	if err != nil {
		t.Fatalf("tracking head: %v", err)
	}
	if head := headCommit(t, ctx, syncB); head != tracking {
		t.Fatalf("local head %q after the landing, want the remote head %q", head, tracking)
	}

	// Sitting on the head, the settle still reads and reports it.
	settled, err := syncB.SyncReceive(ctx, origin, "master")
	if err != nil {
		t.Fatalf("SyncReceive(B up to date) error = %v", err)
	}
	if settled.State != storage.SyncReceiveUpToDate || !sameOperability(settled.RemoteOperability, want) {
		t.Fatalf("SyncReceive = %+v, want up_to_date reporting %+v", settled, want)
	}
	// And so does a reconcile that finds nothing to reconcile.
	rec, err := syncB.SyncReconcile(ctx, origin, "master")
	if err != nil {
		t.Fatalf("SyncReconcile(B not diverged) error = %v", err)
	}
	if rec.State != storage.SyncReconcileNotDiverged || !sameOperability(rec.RemoteOperability, want) {
		t.Fatalf("SyncReconcile = %+v, want not_diverged reporting %+v", rec, want)
	}
}

// TestASettleReportsAHeadWithinSupportAsNotAhead is the other half of the
// read: against a remote at this binary's own schema the settle reports the
// zero value, the one that ends a remote-schema episode.
func TestASettleReportsAHeadWithinSupportAsNotAhead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base := t.TempDir()
	rootA := migratedDoltDir(t)
	rootB := unrelatedDoltDir(t)
	remoteURL := "file://" + filepath.Join(base, "remote")
	seedReconcileRemote(t, ctx, rootA, remoteURL)
	adoptRemote(t, ctx, rootB, remoteURL)

	syncB := openSyncOrFatal(t, ctx, rootB)
	defer syncB.Close()
	settled, err := syncB.SyncReceive(ctx, remoteName(t, "origin"), "master")
	if err != nil {
		t.Fatalf("SyncReceive error = %v", err)
	}
	if head := settled.RemoteOperability; head.Ahead() || !head.Writable() {
		t.Fatalf("a remote at this binary's schema reported as ahead or unwritable: %+v", head)
	}
}
