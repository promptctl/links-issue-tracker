package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/dbsnapshot"
	"github.com/promptctl/links-issue-tracker/internal/fsperm"
	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/store/migrations"
)

// headVersion is the registry's max migration version — the version a freshly
// opened or fully-migrated workspace lands at. Derived from the registry so it
// tracks new migrations automatically rather than hardcoding a literal.
// [LAW:one-source-of-truth] One definition of "HEAD" for the test suite.
func headVersion(t *testing.T) int64 {
	t.Helper()
	v, err := migrations.MaxVersion()
	if err != nil {
		t.Fatalf("MaxVersion() error = %v", err)
	}
	return v
}

// TestFreshOpenAppliesRegistryToHead pins the fresh-workspace acceptance: Open
// applies every registry migration in order, goose records HEAD, and each apply
// lands as its own Dolt commit whose message names the migration.
func TestFreshOpenAppliesRegistryToHead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	doltRoot := filepath.Join(t.TempDir(), "dolt")

	st, err := Open(ctx, testEnv(), testStderr(), doltRoot, "test-workspace-id")
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	defer st.Close()

	appliedVersion, err := st.recordedMigrationVersion(ctx)
	if err != nil {
		t.Fatalf("recordedMigrationVersion() error = %v", err)
	}
	if appliedVersion != headVersion(t) {
		t.Fatalf("recorded version = %d, want %d", appliedVersion, headVersion(t))
	}

	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	log := observedCommitMessages(t, ctx, doltRoot, "test-workspace-id")
	if !slices.ContainsFunc(log, func(m string) bool { return strings.Contains(m, "migrate: v1 00001_baseline.sql") }) {
		t.Fatalf("commit log missing per-migration commit message:\n%s", strings.Join(log, "\n"))
	}
}

// TestPreGooseAdoptionStampsWithoutRerunningBaseline pins the adoption path: a
// workspace already at the canonical shape but lacking goose history is adopted
// (stamped at baseline, not re-created) and then forward-migrated to HEAD, with
// the baseline tables and their data surviving untouched.
func TestPreGooseAdoptionStampsWithoutRerunningBaseline(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	doltRoot := migratedDoltDir(t)

	first, err := Open(ctx, testEnv(), testStderr(), doltRoot, "test-workspace-id")
	if err != nil {
		t.Fatalf("Open(first) error = %v", err)
	}
	// Seed a row so we can prove adoption preserves data (does not re-run baseline).
	if err := first.ExecRawForTest(ctx,
		`INSERT INTO issues(id, title, description, status_name, priority, issue_type, topic, assignee, item_rank, created_at, updated_at)
		 VALUES ('keep-me','Keep','', 'open', 0, 'task', 'misc', '', 'M', '2026-01-01', '2026-01-01')`,
	); err != nil {
		t.Fatalf("seed row error = %v", err)
	}
	if err := first.commitWorkingSet(ctx, "seed row"); err != nil {
		t.Fatalf("commit seed error = %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("Close(first) error = %v", err)
	}

	withGooseHistoryDropped(t, ctx, doltRoot)

	second, err := Open(ctx, testEnv(), testStderr(), doltRoot, "test-workspace-id")
	if err != nil {
		t.Fatalf("Open(second) adoption error = %v", err)
	}
	defer second.Close()

	appliedVersion, err := second.recordedMigrationVersion(ctx)
	if err != nil {
		t.Fatalf("recordedMigrationVersion() error = %v", err)
	}
	if appliedVersion != headVersion(t) {
		t.Fatalf("post-adoption version = %d, want %d", appliedVersion, headVersion(t))
	}
	var seeded string
	if err := second.db.QueryRowContext(ctx, `SELECT title FROM issues WHERE id = 'keep-me'`).Scan(&seeded); err != nil {
		t.Fatalf("seeded row missing after adoption (baseline was wrongly re-run?): %v", err)
	}
	if seeded != "Keep" {
		t.Fatalf("seeded row title = %q, want %q", seeded, "Keep")
	}
}

// TestAdoptionDeletesLegacySchemaVersionKey pins the one-source-of-truth
// cleanup: after adoption, the legacy meta.schema_version key is removed so
// goose_db_version is the sole applied-state authority.
func TestAdoptionDeletesLegacySchemaVersionKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	doltRoot := migratedDoltDir(t)

	first, err := Open(ctx, testEnv(), testStderr(), doltRoot, "test-workspace-id")
	if err != nil {
		t.Fatalf("Open(first) error = %v", err)
	}
	if err := first.ExecRawForTest(ctx, `INSERT INTO meta(meta_key, meta_value) VALUES ('schema_version', '1')`); err != nil {
		t.Fatalf("seed legacy schema_version error = %v", err)
	}
	if err := first.commitWorkingSet(ctx, "seed legacy schema_version"); err != nil {
		t.Fatalf("commit legacy key error = %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("Close(first) error = %v", err)
	}

	withGooseHistoryDropped(t, ctx, doltRoot)

	second, err := Open(ctx, testEnv(), testStderr(), doltRoot, "test-workspace-id")
	if err != nil {
		t.Fatalf("Open(second) adoption error = %v", err)
	}
	defer second.Close()

	var present int
	err = second.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM meta WHERE meta_key = 'schema_version'`).Scan(&present)
	if err != nil {
		t.Fatalf("query legacy key error = %v", err)
	}
	if present != 0 {
		t.Fatal("adoption did not delete legacy meta.schema_version key")
	}
}

// withStore opens the workspace, runs body on the live Store, and closes
// unconditionally — so the recovery test bodies that use it read as
// straight-line SQL with no teardown ladder. [LAW:dataflow-not-control-flow]
// cleanup is one defer that always fires, not an `if err != nil { _ = Close() }`
// site at every call. The deferred Close() asserts its own error so
// driver/shutdown failures don't get swallowed silently.
func withStore(t *testing.T, ctx context.Context, doltRoot string, body func(*Store)) {
	t.Helper()
	st, err := Open(ctx, testEnv(), testStderr(), doltRoot, "test-workspace-id")
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	defer func() {
		if err := st.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	}()
	body(st)
}

// mustExec runs a raw SQL exec, failing the test on error. It exists so that
// test bodies read as a sequence of SQL statements, not a tower of `if err`.
func mustExec(t *testing.T, ctx context.Context, st *Store, q string, args ...any) {
	t.Helper()
	if err := st.ExecRawForTest(ctx, q, args...); err != nil {
		t.Fatalf("exec %q: %v", q, err)
	}
}

// mustCommit commits the working set, failing the test on error.
func mustCommit(t *testing.T, ctx context.Context, st *Store, msg string) {
	t.Helper()
	if err := st.commitWorkingSet(ctx, msg); err != nil {
		t.Fatalf("commit %q: %v", msg, err)
	}
}

// stampGooseVersionAhead records an applied goose version one past the registry
// max, simulating a workspace written by a newer binary. It commits the working
// set so a subsequent Open observes the stamp from the committed working set.
func stampGooseVersionAhead(t *testing.T, ctx context.Context, doltRoot string) int64 {
	t.Helper()
	registryMax, err := migrations.MaxVersion()
	if err != nil {
		t.Fatalf("migrations.MaxVersion() error = %v", err)
	}
	ahead := registryMax + 1
	withStore(t, ctx, doltRoot, func(st *Store) {
		mustExec(t, ctx, st, `INSERT INTO goose_db_version (version_id, is_applied) VALUES (?, 1)`, ahead)
		mustCommit(t, ctx, st, "stamp ahead version for test")
	})
	return ahead
}

// TestOpenToleratesAheadOfRegistryWhenBaselineIntact pins the contract: a
// workspace whose goose_db_version is ahead of this binary's registry but whose
// live application tables are intact MUST open and operate, NOT refuse. goose
// treats unknown-ahead rows as nothing-to-apply, so no bookkeeping
// reconciliation is needed — the ahead row is left intact, and
// re-opening is stable. (In the field an ahead row records migrations a newer
// binary really applied; the fixture synthesizes that row directly via
// stampGooseVersionAhead — the contract under test is "tolerate it and leave it
// alone", not whether the recorded migrations were executed here.)
//
// [LAW:behavior-not-structure] The contract is "Open succeeds and the workspace
// is operable", not "the log was surgically trimmed to registryMax". A trim is
// an implementation detail, and a harmful one: it destroys true migration
// history and leaves the live schema ahead of a reset log.
func TestOpenToleratesAheadOfRegistryWhenBaselineIntact(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	doltRoot := migratedDoltDir(t)

	ahead := stampGooseVersionAhead(t, ctx, doltRoot)

	withStore(t, ctx, doltRoot, func(st *Store) {
		// The ahead row is preserved — not trimmed back to the registry max.
		recorded, err := st.recordedMigrationVersion(ctx)
		if err != nil {
			t.Fatalf("recordedMigrationVersion() error = %v", err)
		}
		if recorded != ahead {
			t.Errorf("recorded version = %d, want %d (ahead log preserved, not trimmed)", recorded, ahead)
		}
		// Operable: the live application schema answers queries.
		assertIssuesQueryable(t, ctx, st)
	})

	// Re-open is stable: tolerating the ahead log is idempotent, no brick.
	withStore(t, ctx, doltRoot, func(st *Store) {
		assertIssuesQueryable(t, ctx, st)
	})
}

// TestOpenToleratesGooseLogWithOnlyAheadRow pins that operability is decided by
// the live schema, not by the goose log's internal consistency: a log carrying
// ONLY an ahead row (its baseline row missing) still opens and operates, because
// the binary reads the schema — which is intact — rather than trusting the log.
// The read-only design makes this corruption shape a non-event.
//
// [LAW:behavior-not-structure] Asserts the workspace opens and is queryable,
// not any particular post-recovery row count in goose_db_version.
func TestOpenToleratesGooseLogWithOnlyAheadRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	doltRoot := migratedDoltDir(t)

	ahead := stampGooseVersionAhead(t, ctx, doltRoot)
	registryMax := ahead - 1

	// Strip every row at or below the registry max, leaving only the ahead row.
	withStore(t, ctx, doltRoot, func(st *Store) {
		mustExec(t, ctx, st, `DELETE FROM goose_db_version WHERE version_id <= ?`, registryMax)
		mustCommit(t, ctx, st, "test: leave only the ahead goose row")
	})

	withStore(t, ctx, doltRoot, func(st *Store) {
		assertIssuesQueryable(t, ctx, st)
	})
}

// assertIssuesQueryable proves the live application schema is operable by
// running a read against the canonical issues table. A missing/broken table
// would error here, distinguishing "opened and usable" from merely "Open
// returned nil".
func assertIssuesQueryable(t *testing.T, ctx context.Context, st *Store) {
	t.Helper()
	var n int
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM issues`).Scan(&n); err != nil {
		t.Fatalf("issues table not queryable after Open: %v", err)
	}
}

// TestOpenRefusesAheadOfRegistryWhenBaselineCorrupt pins the refusal branch:
// when goose is ahead AND a column this binary reads is gone (here a baseline
// column was dropped), Open MUST refuse with the MissingShape field populated
// so the operator can see what the binary cannot operate against.
func TestOpenRefusesAheadOfRegistryWhenBaselineCorrupt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	doltRoot := migratedDoltDir(t)

	withStore(t, ctx, doltRoot, func(st *Store) {
		mustExec(t, ctx, st, `ALTER TABLE issues DROP COLUMN title`)
		mustCommit(t, ctx, st, "test: corrupt baseline shape")
	})

	ahead := stampGooseVersionAhead(t, ctx, doltRoot)
	registryMax := ahead - 1

	_, err := Open(ctx, testEnv(), testStderr(), doltRoot, "test-workspace-id")
	if err == nil {
		t.Fatal("Open() of corrupt-baseline ahead-of-registry workspace returned nil; want refusal")
	}
	var unsupported *UnsupportedSchemaVersionError
	if !errors.As(err, &unsupported) {
		t.Fatalf("Open() error = %v (%T); want *UnsupportedSchemaVersionError", err, err)
	}
	if unsupported.Schema != ahead {
		t.Errorf("Schema = %d, want %d", unsupported.Schema, ahead)
	}
	if unsupported.MaxSupported != registryMax {
		t.Errorf("MaxSupported = %d, want %d", unsupported.MaxSupported, registryMax)
	}
	if len(unsupported.MissingShape) == 0 {
		t.Error("MissingShape empty; want at least one entry naming the dropped column")
	}
	found := false
	for _, m := range unsupported.MissingShape {
		if strings.Contains(m, "issues.title") {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("MissingShape = %v, want an entry naming issues.title", unsupported.MissingShape)
	}
}

// TestOpenRefusesAheadOfRegistryMissingALaterColumn pins that readability is
// judged against the shape this binary reads, not the baseline: a newer
// migration that drops or renames a column a later migration of this binary
// added leaves the store unreadable here, named in the refusal.
func TestOpenRefusesAheadOfRegistryMissingALaterColumn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	doltRoot := migratedDoltDir(t)

	registryMax, err := migrations.MaxVersion()
	if err != nil {
		t.Fatalf("migrations.MaxVersion() error = %v", err)
	}
	// One commit, as a newer lit's migration leaves it: an open at this
	// binary's own schema would restore the column a migration of its added.
	withStore(t, ctx, doltRoot, func(st *Store) {
		mustExec(t, ctx, st, `ALTER TABLE issues RENAME COLUMN work_plan TO plan_text`)
		mustExec(t, ctx, st, `INSERT INTO goose_db_version (version_id, is_applied) VALUES (?, 1)`, registryMax+1)
		mustCommit(t, ctx, st, "test: a newer lit renames a column this binary reads")
	})

	_, err = Open(ctx, testEnv(), testStderr(), doltRoot, "test-workspace-id")
	var unsupported *UnsupportedSchemaVersionError
	if !errors.As(err, &unsupported) {
		t.Fatalf("Open() error = %v (%T); want *UnsupportedSchemaVersionError", err, err)
	}
	if !slices.Equal(unsupported.MissingShape, []string{"issues.work_plan"}) {
		t.Errorf("MissingShape = %v, want [issues.work_plan]", unsupported.MissingShape)
	}
}

// TestUnsupportedSchemaVersionMessageShape pins the operator-facing remediation
// string so it cannot silently regress: it must name both versions and use the
// forward-only "please upgrade lit" phrasing, never "delete" or "manual SQL".
// Every refusal states the schema version a binary must support and routes to
// bare `lit upgrade`, never to a build identity: a named build can be one no
// release feed resolves, and then the printed instruction fails when followed.
// When MissingShape is populated, the message additionally surfaces the
// schema gaps so the operator can diagnose the genuine-incompatibility branch.
func TestUnsupportedSchemaVersionMessageShape(t *testing.T) {
	t.Parallel()
	forbidden := []string{"delete", "DELETE", "manual SQL", "drop", "DROP", "--to", "lit downgrade"}
	assertForbiddenAbsent := func(t *testing.T, msg string) {
		t.Helper()
		for _, f := range forbidden {
			if strings.Contains(msg, f) {
				t.Errorf("remediation message contains forbidden phrase %q: %q", f, msg)
			}
		}
	}
	const upgradeHead = "please upgrade lit (your workspace is at schema version 7; this binary supports up to 3"

	// No snapshot this binary opens: the supported path and the unavailable
	// rollback, naming the schema a snapshot would have to hold, pinned
	// by exact equality so the remedy cannot silently change shape.
	bare := (&UnsupportedSchemaVersionError{Operability: storage.Operability{Schema: 7, MaxSupported: 3}}).Error()
	const wantBare = upgradeHead + ")" +
		"\n\nto operate this workspace, install a lit that supports schema version 7:\n  lit upgrade" +
		"\n\n(this is the supported path — `lit upgrade` runs even from this too-old binary, installs the latest release, and refuses a release that cannot operate this workspace.)" +
		"\n\nno migration snapshot holds this workspace's data in a shape this binary writes; lossy rollback is not possible from this workspace."
	if bare != wantBare {
		t.Fatalf("bare Error() = %q, want %q", bare, wantBare)
	}
	assertForbiddenAbsent(t, bare)

	// MissingShape: gap names surface inside the parenthetical alongside
	// the upgrade phrase.
	withGaps := (&UnsupportedSchemaVersionError{
		Operability: storage.Operability{Schema: 7, MaxSupported: 3, MissingShape: []string{"issues.title", "comments"}},
	}).Error()
	if !strings.HasPrefix(withGaps, upgradeHead) {
		t.Errorf("MissingShape message lost the forward-only remediation phrasing: %q", withGaps)
	}
	if !strings.Contains(withGaps, "issues.title") || !strings.Contains(withGaps, "comments") {
		t.Errorf("MissingShape message did not name the schema gaps: %q", withGaps)
	}
	assertForbiddenAbsent(t, withGaps)

	// Snapshot present: the lossy-rollback line surfaces the verbatim snapshot
	// name, and the supported upgrade path still leads.
	withSnap := (&UnsupportedSchemaVersionError{
		Operability:  storage.Operability{Schema: 7, MaxSupported: 3},
		SnapshotName: "1700000000-pre-migrate-1700000000",
	}).Error()
	for _, want := range []string{
		upgradeHead,
		"install a lit that supports schema version 7:\n  lit upgrade\n",
		"lit snapshots restore 1700000000-pre-migrate-1700000000",
		"LOSSY",
	} {
		if !strings.Contains(withSnap, want) {
			t.Errorf("snapshot message missing %q: %q", want, withSnap)
		}
	}
	if strings.Index(withSnap, "lit upgrade\n") > strings.Index(withSnap, "lit snapshots restore") {
		t.Errorf("snapshot message placed the lossy rollback ahead of the supported upgrade path: %q", withSnap)
	}
	if strings.Contains(withSnap, "lossy rollback is not possible") {
		t.Errorf("snapshot message also declared the snapshot unavailable: %q", withSnap)
	}
	assertForbiddenAbsent(t, withSnap)

	// Snapshots unreadable: the failure is named, never reported as "no
	// snapshot exists", and the supported upgrade path still leads.
	lookupFailed := (&UnsupportedSchemaVersionError{
		Operability:       storage.Operability{Schema: 7, MaxSupported: 3},
		SnapshotLookupErr: errors.New("list snapshots: permission denied"),
	}).Error()
	const lookupLine = "\n\nsome snapshots could not be read while looking for one to roll this workspace back to: list snapshots: permission denied"
	if !strings.HasSuffix(lookupFailed, lookupLine) {
		t.Errorf("lookup-failure message did not end by naming the failure: %q", lookupFailed)
	}
	if !strings.HasPrefix(lookupFailed, upgradeHead) {
		t.Errorf("lookup-failure message lost the supported upgrade path: %q", lookupFailed)
	}
	if strings.Contains(lookupFailed, "lossy rollback is not possible") {
		t.Errorf("lookup-failure message claimed no snapshot exists: %q", lookupFailed)
	}
	assertForbiddenAbsent(t, lookupFailed)

	// An offer found past an unreadable snapshot: the offer, then the read
	// failure, since the unreadable one may have been a closer rollback.
	offeredPastUnread := (&UnsupportedSchemaVersionError{
		Operability:       storage.Operability{Schema: 7, MaxSupported: 3},
		SnapshotName:      "1700000000-pre-migrate-1700000000",
		SnapshotLookupErr: errors.New("list snapshots: permission denied"),
	}).Error()
	if !strings.Contains(offeredPastUnread, "lit snapshots restore 1700000000-pre-migrate-1700000000") || !strings.HasSuffix(offeredPastUnread, lookupLine) {
		t.Errorf("offer past an unreadable snapshot did not show both the offer and the read failure: %q", offeredPastUnread)
	}
}

// TestRefusalSurfacesRecoveryDataFromWorkspace pins the runtime wiring of the
// remediation hints: when a refusal fires, schemaAheadRefusal finds the
// migration-recovery snapshot holding the workspace's data and surfaces it
// verbatim. Without this end-to-end probe the unit test for Error() rendering
// passes while the lookup layer that populates the fields could regress
// silently.
func TestRefusalSurfacesRecoveryDataFromWorkspace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	doltRoot := filepath.Join(t.TempDir(), "dolt")

	// Fresh open: runs the baseline migration -> takes a recovery snapshot of
	// the empty workspace. A downgrade and the open after it leave a recovery
	// snapshot holding data.
	withStore(t, ctx, doltRoot, func(st *Store) {
		if _, err := st.Downgrade(ctx, 3); err != nil {
			t.Fatalf("Downgrade(3) error = %v", err)
		}
	})
	withStore(t, ctx, doltRoot, func(st *Store) {
		// Corrupt the baseline so the next Open's reconcile path classifies
		// the workspace as genuinely incompatible.
		mustExec(t, ctx, st, `ALTER TABLE issues DROP COLUMN title`)
		mustCommit(t, ctx, st, "test: corrupt baseline shape")
	})

	stampGooseVersionAhead(t, ctx, doltRoot)

	_, err := Open(ctx, testEnv(), testStderr(), doltRoot, "test-workspace-id")
	if err == nil {
		t.Fatal("Open() returned nil; want UnsupportedSchemaVersionError")
	}
	var refusal *UnsupportedSchemaVersionError
	if !errors.As(err, &refusal) {
		t.Fatalf("Open() error = %v (%T); want *UnsupportedSchemaVersionError", err, err)
	}
	if refusal.SnapshotName == "" {
		t.Errorf("SnapshotName empty; want the migration-recovery snapshot the open after the downgrade took")
	}
	if !IsMigrationSnapshotName(refusal.SnapshotName) {
		t.Errorf("SnapshotName %q does not match the migration-stamped shape", refusal.SnapshotName)
	}
	if msg := refusal.Error(); !strings.Contains(msg, "lit snapshots restore "+refusal.SnapshotName) {
		t.Errorf("Error() did not surface the snapshot name verbatim: %q", msg)
	}
}

// TestRefusalReportsUnreadableSnapshots pins that a refusal whose snapshot
// lookup fails says so instead of reading as "no snapshot exists".
func TestRefusalReportsUnreadableSnapshots(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	doltRoot := migratedDoltDir(t)
	withStore(t, ctx, doltRoot, func(st *Store) {
		mustExec(t, ctx, st, `ALTER TABLE issues DROP COLUMN title`)
		mustCommit(t, ctx, st, "test: corrupt baseline shape")
	})
	stampGooseVersionAhead(t, ctx, doltRoot)
	// An unreadable snapshots directory makes the listing fail. A file where the
	// directory belongs does not on Windows, whose listing of a regular file
	// can come back empty and without an error (links-windows-qr8l.k1v).
	snapshotsDir := dbsnapshot.DirFor(doltRoot)
	if err := os.MkdirAll(snapshotsDir, 0o755); err != nil {
		t.Fatalf("create snapshots dir: %v", err)
	}
	fsperm.Deny(t, snapshotsDir, fsperm.Read)

	_, err := Open(ctx, testEnv(), testStderr(), doltRoot, "test-workspace-id")
	var refusal *UnsupportedSchemaVersionError
	if !errors.As(err, &refusal) {
		t.Fatalf("Open() error = %v (%T); want *UnsupportedSchemaVersionError", err, err)
	}
	if refusal.SnapshotLookupErr == nil {
		t.Fatalf("SnapshotLookupErr = nil; want the listing failure (SnapshotName = %q)", refusal.SnapshotName)
	}
	if msg := refusal.Error(); !strings.Contains(msg, "some snapshots could not be read") || strings.Contains(msg, "lossy rollback is not possible") {
		t.Errorf("Error() did not report the failed lookup as one: %q", msg)
	}
}

// lastProducerStampedSchemaVersion is the newest schema that any lit which
// wrote meta.producer_binary_version supports. Every writer, from v0.1.0.1
// through v0.18.0, stops at v9. This is a fact about past releases, so it is
// not read from the migration registry.
const lastProducerStampedSchemaVersion = 9

// TestFirstSchemaPastTheStampedOnesDropsProducerBinaryVersion pins when the
// orphaned meta.producer_binary_version row stops being true. lit v0.1.0.1
// through v0.14.0.1 read it, and when a workspace is too new for them they
// print `lit upgrade --to <row>`. Every lit that wrote the row supports v9, so
// on a workspace at v9 that target can open it and the row stays. Past v9 the
// target is a lit that refuses the workspace too, so the first migration past
// v9 must delete the row, leaving those readers their plain "please upgrade
// lit".
func TestFirstSchemaPastTheStampedOnesDropsProducerBinaryVersion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	doltRoot := migratedDoltDir(t)
	const stamped = "0.18.0"

	withStore(t, ctx, doltRoot, func(st *Store) {
		if _, err := st.Downgrade(ctx, lastProducerStampedSchemaVersion); err != nil {
			t.Fatalf("Downgrade(%d) error = %v", lastProducerStampedSchemaVersion, err)
		}
		mustExec(t, ctx, st, `INSERT INTO meta(meta_key, meta_value) VALUES ('producer_binary_version', ?)`, stamped)
		mustCommit(t, ctx, st, "seed a workspace a v0.18.0 lit migrated")
	})

	head := headVersion(t)
	want := heldMeta{value: stamped, found: true}
	if head > lastProducerStampedSchemaVersion {
		want = heldMeta{}
	}
	withStore(t, ctx, doltRoot, func(st *Store) {
		got, err := st.getMeta(ctx, nil, "producer_binary_version")
		if err != nil {
			t.Fatalf("getMeta error = %v", err)
		}
		if got != want {
			t.Errorf("at schema v%d, meta.producer_binary_version = %+v, want %+v: the row stays through v%d, and the first migration past v%d deletes it",
				head, got, want, lastProducerStampedSchemaVersion, lastProducerStampedSchemaVersion)
		}
	})
}

// TestOpenAllowsWorkspaceExactlyAtMax pins the boundary on the allow side: a
// workspace stamped exactly at the registry max opens cleanly as a no-op (the
// guard refuses strictly-greater only).
func TestOpenAllowsWorkspaceExactlyAtMax(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	doltRoot := migratedDoltDir(t)

	first, err := Open(ctx, testEnv(), testStderr(), doltRoot, "test-workspace-id")
	if err != nil {
		t.Fatalf("Open(first) error = %v", err)
	}
	registryMax, err := migrations.MaxVersion()
	if err != nil {
		t.Fatalf("migrations.MaxVersion() error = %v", err)
	}
	atMax, err := first.recordedMigrationVersion(ctx)
	if err != nil {
		t.Fatalf("recordedMigrationVersion() error = %v", err)
	}
	if atMax != registryMax {
		t.Fatalf("migrated workspace stamped at %d, want registry max %d", atMax, registryMax)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("Close(first) error = %v", err)
	}

	second, err := Open(ctx, testEnv(), testStderr(), doltRoot, "test-workspace-id")
	if err != nil {
		t.Fatalf("Open() of workspace at exactly the max version = %v; want clean open", err)
	}
	defer second.Close()
}

// TestOpenRepairsVersionSlotReuseContentMismatch pins the go-template-js
// failure shape: goose_db_version reports the workspace FULLY migrated
// (applied == registry max, nothing pending — the "reported as fully
// migrated" case verifyAppliedVersionsMatchRegistry
// exists to catch), but the issues table is missing the lane and resolution
// columns the CURRENT registry's version 2 and 3 migrations add, as if those
// version numbers were reused for different historical content after a
// baseline rewrite. goose_db_version is deliberately left untouched — the
// drift is entirely in the live schema, not in the recorded version — so
// repair must never attempt to re-run migrations goose considers already
// applied (that would collide with v4's redirect_target, which this setup
// leaves intact). Open must self-heal both gaps in one call — not just the
// earliest one verifyAppliedVersionsMatchRegistry reports — and must not
// surface an error: detecting the drift is not where lit stops, applying it is.
func TestOpenRepairsVersionSlotReuseContentMismatch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	doltRoot := migratedDoltDir(t)

	withStore(t, ctx, doltRoot, func(st *Store) {
		// Strip only the v2/v3 registered content — both CHECK constraints
		// that reference resolution (v4's redirect_target_check included,
		// since it must be dropped before resolution can be) plus the lane
		// and resolution columns themselves — so the live schema looks like
		// versions 2 and 3 never actually added their columns here.
		// redirect_target and goose_db_version are left exactly as the fresh
		// Open produced them (applied through registry max): the bookkeeping
		// was never wrong about "how far"; only the live schema disagrees
		// about "what actually landed" for v2/v3.
		mustExec(t, ctx, st, `ALTER TABLE issues DROP CONSTRAINT issues_redirect_target_check`)
		mustExec(t, ctx, st, `ALTER TABLE issues DROP CONSTRAINT issues_resolution_check`)
		mustExec(t, ctx, st, `ALTER TABLE issues DROP COLUMN lane`)
		mustExec(t, ctx, st, `ALTER TABLE issues DROP COLUMN resolution`)
		mustCommit(t, ctx, st, "test: simulate version-slot reuse (goose fully applied, v2/v3 content missing)")
	})

	repaired, err := Open(ctx, testEnv(), testStderr(), doltRoot, "test-workspace-id")
	if err != nil {
		t.Fatalf("Open() of version-slot-reuse workspace error = %v; want a transparent repair, not a refusal", err)
	}

	cols, err := repaired.tableColumns(ctx, liveRevision, "issues")
	if err != nil {
		t.Fatalf("tableColumns(issues) error = %v", err)
	}
	if !cols["lane"] {
		t.Error("issues.lane still missing after Open; repair did not restore the earliest mismatched version")
	}
	if !cols["resolution"] {
		t.Error("issues.resolution still missing after Open; repair did not restore the SECOND mismatched version in the same pass")
	}

	applied, err := repaired.recordedMigrationVersion(ctx)
	if err != nil {
		t.Fatalf("recordedMigrationVersion() error = %v", err)
	}
	if applied != headVersion(t) {
		t.Errorf("recordedMigrationVersion() = %d after repair, want registry max %d — repair must not touch goose_db_version bookkeeping, only the schema it already claims", applied, headVersion(t))
	}
	// Close before the second Open below: embedded Dolt permits only one
	// read-write engine per path (links-sync-pgct.11), and this test opens
	// the same doltRoot again next — repaired must release first, exactly as
	// a real command sequence would.
	if err := repaired.Close(); err != nil {
		t.Fatalf("repaired.Close() error = %v", err)
	}

	// A second Open must be a clean no-op: the drift is gone, so
	// verifyAppliedVersionsMatchRegistry finds nothing to repair.
	reopened, err := Open(ctx, testEnv(), testStderr(), doltRoot, "test-workspace-id")
	if err != nil {
		t.Fatalf("second Open() after repair error = %v; want clean open", err)
	}
	reopened.Close()
}

// TestRepairVersionContentDriftWithRollbackResetsOnFailure pins the safety
// net a version-content drift repair needs that ensureQuarantineTable's
// bookkeeping-table self-heal does not: repair mutates a user-owned table
// (issues), so a failure partway through must reset the working set to the
// pre-repair checkpoint and surface loudly, not leave a half-applied schema
// change live with no way back. The failure is forced by renaming the
// target table out from under the repair AFTER the missing-column probe
// would already see it as target-eligible — a genuine ALTER error distinct
// from the "column already exists" case the probe itself excludes.
func TestRepairVersionContentDriftWithRollbackResetsOnFailure(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	doltRoot := migratedDoltDir(t)

	withStore(t, ctx, doltRoot, func(st *Store) {
		mustExec(t, ctx, st, `ALTER TABLE issues DROP CONSTRAINT issues_redirect_target_check`)
		mustExec(t, ctx, st, `ALTER TABLE issues DROP CONSTRAINT issues_resolution_check`)
		mustExec(t, ctx, st, `ALTER TABLE issues DROP COLUMN lane`)
		mustExec(t, ctx, st, `ALTER TABLE issues DROP COLUMN resolution`)
		mustExec(t, ctx, st, `RENAME TABLE issues TO issues_renamed`)
		mustCommit(t, ctx, st, "test: force a genuine repair failure (target table renamed out from under it)")

		applied, err := st.recordedMigrationVersion(ctx)
		if err != nil {
			t.Fatalf("recordedMigrationVersion() error = %v", err)
		}
		mismatch := &VersionContentMismatchError{Version: 2, Name: "00002_add_lane.sql", Missing: []string{"issues.lane"}}

		_, fail := st.repairVersionContentDriftWithRollback(ctx, applied, mismatch)
		if fail == nil {
			t.Fatal("repairVersionContentDriftWithRollback() failure = nil; want a loud failure, not a silent no-op")
		}
		if fail.Step != stepDriftRepair {
			t.Errorf("failure step = %s; want %s", fail.Step, stepDriftRepair)
		}
		if !strings.Contains(fail.Error(), "v2") || !strings.Contains(fail.Error(), "00002_add_lane.sql") {
			t.Errorf("error = %q; want it to name the triggering version and migration file", fail.Error())
		}
		if !strings.Contains(fail.Error(), "checkpoint") {
			t.Errorf("error = %q; want it to name the checkpoint reset outcome", fail.Error())
		}

		cps, err := st.ListCheckpoints(ctx, migrationDriftRepairCheckpointPrefix)
		if err != nil {
			t.Fatalf("ListCheckpoints() error = %v", err)
		}
		if len(cps) == 0 {
			t.Error("no drift-repair checkpoint recorded; want one created before the failed repair attempt")
		}
	})
}

// TestVersionContentDriftResetSurvivesCallerCancel pins that a drift repair the
// caller cancels mid-way is still reset to its checkpoint: the repair applies a
// schema change, cancels the context it runs on and fails with that
// cancellation, and the reset discards the change and reports a completed
// reset rather than a reset that stopped on the cancellation.
func TestVersionContentDriftResetSurvivesCallerCancel(t *testing.T) {
	// serial: no t.Parallel — installs the package-level
	// versionContentDriftRepairForTest hook.
	bg := context.Background()
	withStore(t, bg, migratedDoltDir(t), func(st *Store) {
		applied, err := st.recordedMigrationVersion(bg)
		if err != nil {
			t.Fatalf("recordedMigrationVersion() error = %v", err)
		}
		ctx, cancel := context.WithCancel(bg)
		defer cancel()
		versionContentDriftRepairForTest = func(ctx context.Context) ([]string, error) {
			if _, err := st.db.ExecContext(ctx, `ALTER TABLE issues ADD COLUMN drift_repair_probe INT`); err != nil {
				return nil, err
			}
			cancel()
			return nil, fmt.Errorf("simulated repair statement: %w", ctx.Err())
		}
		t.Cleanup(func() { versionContentDriftRepairForTest = nil })

		mismatch := &VersionContentMismatchError{Version: 2, Name: "00002_add_lane.sql", Missing: []string{"issues.lane"}}
		_, fail := st.repairVersionContentDriftWithRollback(ctx, applied, mismatch)
		versionContentDriftRepairForTest = nil
		var held *CheckpointResetError
		if fail == nil || fail.Step != stepDriftRepair || !errors.Is(fail, context.Canceled) || !errors.As(fail, &held) {
			t.Fatalf("repairVersionContentDriftWithRollback() failure = %v; want step drift_repair reporting the cancelled repair with a completed reset", fail)
		}
		cols, err := st.tableColumns(bg, liveRevision, "issues")
		if err != nil {
			t.Fatalf("tableColumns(issues) error = %v", err)
		}
		if cols["drift_repair_probe"] {
			t.Error("issues still has the column the cancelled repair added; the reset did not run")
		}
	})
}

// TestOpenToleratesHealthyManagedWorkspace pins the non-regression side of
// the version-content check: a workspace whose goose log and live schema
// agree (the common case) must open cleanly with no false positive, whether
// or not there are pending migrations.
func TestOpenToleratesHealthyManagedWorkspace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	doltRoot := migratedDoltDir(t)

	withStore(t, ctx, doltRoot, func(st *Store) {
		assertIssuesQueryable(t, ctx, st)
	})
	// Re-open: fully migrated, nothing pending.
	withStore(t, ctx, doltRoot, func(st *Store) {
		assertIssuesQueryable(t, ctx, st)
	})
}
