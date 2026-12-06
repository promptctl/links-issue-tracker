package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/environ"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/store/migrations"
	"github.com/promptctl/links-issue-tracker/internal/suiteenv"
	"github.com/promptctl/links-issue-tracker/internal/version"
)

// probeVersions are the synthetic pair's versions: an expand one past this
// tree's registry, and its contract after it.
func probeVersions(t *testing.T) (expand, contract int64) {
	t.Helper()
	max := registryMax(t)
	return max + 1, max + 2
}

// probeContractUp is the probe contract's Up: it backfills the expand's
// column and checks it is set, changing no column.
const probeContractUp = `-- +goose StatementBegin
UPDATE contract_probe SET v = '' WHERE v IS NULL;
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE contract_probe ADD CONSTRAINT contract_probe_v_set CHECK (v IS NOT NULL);
-- +goose StatementEnd`

// probeSet is the shipped registry plus a synthetic expand that adds a table
// with a nullable column, and, when withContract, the contract that backfills
// it and checks it is set (probeContractUp).
func probeSet(t *testing.T, withContract bool) migrations.Set {
	t.Helper()
	if !withContract {
		return probeSetOf(t, "", "")
	}
	return probeSetOf(t, "", probeContractUp)
}

// probeSetOf is the shipped registry plus the probe expand, whose Up runs
// expandExtra after making its table, and, when contractUp is not "", a
// contract on it whose Up is contractUp.
func probeSetOf(t *testing.T, expandExtra, contractUp string) migrations.Set {
	t.Helper()
	fsys := fstest.MapFS{}
	entries, err := migrations.FS.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		data, err := migrations.FS.ReadFile(entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		fsys[entry.Name()] = &fstest.MapFile{Data: data}
	}
	expand, contract := probeVersions(t)
	fsys[fmt.Sprintf("%05d_expand_probe.sql", expand)] = &fstest.MapFile{Data: []byte(`-- +goose Up
-- +goose StatementBegin
CREATE TABLE contract_probe (id INT PRIMARY KEY, v VARCHAR(8) NULL);
-- +goose StatementEnd
` + expandExtra + `
-- +goose Down
-- +goose StatementBegin
DROP TABLE contract_probe;
-- +goose StatementEnd
`)}
	if contractUp != "" {
		fsys[fmt.Sprintf("%05d_contract_probe.sql", contract)] = &fstest.MapFile{Data: []byte(fmt.Sprintf(`-- lit:contract expand=%d
-- +goose Up
%s
-- +goose Down
-- +goose StatementBegin
ALTER TABLE contract_probe DROP CHECK contract_probe_v_set;
-- +goose StatementEnd
`, expand, contractUp))}
	}
	set, err := migrations.NewSet(fsys)
	if err != nil {
		t.Fatalf("NewSet(probe) = %v", err)
	}
	return set
}

// historyOf is releases as a History, built through the stamp's parser as a
// build's is.
func historyOf(t *testing.T, releases []version.Release) version.History {
	t.Helper()
	history, err := version.ParseReleaseHistory(version.FormatReleaseHistory(releases))
	if err != nil {
		t.Fatalf("history %v = %v", releases, err)
	}
	return history
}

// waitedHistory is a release history whose expand shipped two weeks ago and
// is carried by five releases, after one that predates it.
func waitedHistory(t *testing.T) []version.Release {
	t.Helper()
	expand, contract := probeVersions(t)
	day := dayOf(time.Now())
	return []version.Release{
		{Version: "0.29.0", Date: day.Add(-30 * 24 * time.Hour), Schema: expand - 1},
		{Version: "0.30.0", Date: day.Add(-14 * 24 * time.Hour), Schema: expand},
		{Version: "0.31.0", Date: day.Add(-12 * 24 * time.Hour), Schema: expand},
		{Version: "0.32.0", Date: day.Add(-10 * 24 * time.Hour), Schema: expand},
		{Version: "0.33.0", Date: day.Add(-8 * 24 * time.Hour), Schema: contract},
		{Version: "0.34.0", Date: day.Add(-2 * 24 * time.Hour), Schema: contract},
	}
}

// probeEnv runs a release lit carrying set, whose released-schema ceiling
// reaches the contract, with releases as its release history.
func probeEnv(t *testing.T, set migrations.Set, releases []version.Release) environ.Env {
	t.Helper()
	_, contract := probeVersions(t)
	return envWith(func(p *suiteenv.FactParts) {
		p.ReleasedSchema = ceilingAt(contract)
		p.Releases = historyOf(t, releases)
	}).WithSchemaRegistry(set)
}

// pushProbe pushes root's master to origin as workspace, under env, as `lit
// sync push` does.
func pushProbe(t *testing.T, ctx context.Context, env environ.Env, root, workspace string) storage.SyncPushResult {
	t.Helper()
	st, err := OpenSync(ctx, env, testStderr(), root, workspace)
	if err != nil {
		t.Fatalf("OpenSync(%s) = %v", workspace, err)
	}
	defer func() { _ = st.Close() }()
	// The production push: the contract step runs in it, beside compaction.
	result, err := st.SyncCompactAndPush(ctx, ctx, remoteName(t, "origin"), "master", unfiredBound(t), false, false)
	if err != nil {
		t.Fatalf("SyncCompactAndPush(%s) = %v", workspace, err)
	}
	return result
}

// remoteSchemaOf is the schema of origin/master's head as root fetches it.
func remoteSchemaOf(t *testing.T, ctx context.Context, env environ.Env, root string) (int64, remoteSchema) {
	t.Helper()
	st, err := OpenSync(ctx, env, testStderr(), root, "ws-a")
	if err != nil {
		t.Fatalf("OpenSync = %v", err)
	}
	defer func() { _ = st.Close() }()
	if err := st.SyncFetch(ctx, remoteName(t, "origin")); err != nil {
		t.Fatalf("SyncFetch = %v", err)
	}
	head, err := st.trackingHeadSchema(ctx, remoteName(t, "origin"), "master")
	if err != nil {
		t.Fatalf("trackingHeadSchema = %v", err)
	}
	return head.version, head
}

// openProbe opens root for write under env as workspace and reports the
// schema it stands at.
func openProbe(t *testing.T, ctx context.Context, env environ.Env, root, workspace string) int64 {
	t.Helper()
	st, err := Open(ctx, env, testStderr(), root, workspace)
	if err != nil {
		t.Fatalf("Open(%s) = %v", workspace, err)
	}
	defer func() { _ = st.Close() }()
	applied, err := st.recordedMigrationVersion(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return applied
}

// An open stops below a pending contract, and stands there as current: a
// reopen writes nothing.
func TestAnOpenStopsBelowAPendingContract(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	expand, _ := probeVersions(t)
	env := probeEnv(t, probeSet(t, true), waitedHistory(t))
	root := migratedDoltDir(t)
	if got := openProbe(t, ctx, env, root, "ws-a"); got != expand {
		t.Fatalf("an open under a pending contract stands at %d, want %d", got, expand)
	}
	st, err := Open(ctx, env, testStderr(), root, "ws-a")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if snap := st.Migrated().Snapshot; snap != nil {
		t.Errorf("a reopen at the version below the contract took snapshot %+v, want none: it is current", snap)
	}
}

// A contract reaches the remote only through its gate, by the push of a lit
// carrying it: a push holds it while the remote is below the version under
// it, then while a writer in the record could not sync onto it, naming that
// writer; once that writer is forgotten, the next push raises the remote and
// reports what it raised, who it locked out, and the command that undoes it.
func TestAContractReachesTheRemoteThroughItsGate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	expand, contract := probeVersions(t)
	env := probeEnv(t, probeSet(t, true), waitedHistory(t))
	root := migratedDoltDir(t)
	seedReconcileRemote(t, ctx, root, "file://"+filepath.Join(t.TempDir(), "remote"))
	openProbe(t, ctx, env, root, "ws-a")

	first := pushProbe(t, ctx, env, root, "ws-a")
	if first.Contract.Outcome != storage.ContractHeld || !holdsKind(first.Contract, storage.ContractRemoteNotReady) {
		t.Fatalf("the push from a remote below the expand = %+v, want held as the remote not ready", first.Contract)
	}
	if got, _ := remoteSchemaOf(t, ctx, env, root); got != expand {
		t.Fatalf("after the first push the remote is at %d, want the expand %d", got, expand)
	}

	behind := pushProbe(t, ctx, env, root, "ws-a")
	if behind.Contract.Outcome != storage.ContractHeld || !behind.Contract.RecordRead || len(behind.Contract.Holds) != 1 || behind.Contract.Holds[0].Kind != storage.ContractWriterBehind || behind.Contract.Holds[0].Writer != templateWorkspace {
		t.Fatalf("the push with %s in the record at schema %d = %+v, want held on that writer alone", templateWorkspace, expand-1, behind.Contract)
	}
	if got, _ := remoteSchemaOf(t, ctx, env, root); got != expand {
		t.Fatalf("a held contract moved the remote to %d, want it at %d", got, expand)
	}

	st, err := OpenSync(ctx, env, testStderr(), root, "ws-a")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SyncForgetWriter(ctx, templateWorkspace); err != nil {
		t.Fatalf("SyncForgetWriter(%s) = %v", templateWorkspace, err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	raised := pushProbe(t, ctx, env, root, "ws-a")
	want := storage.ContractStep{Outcome: storage.ContractRaised, Schema: contract, Expand: expand, LockedOutThrough: "0.29.0"}
	if raised.Contract.Outcome != want.Outcome || raised.Contract.Schema != want.Schema || raised.Contract.Expand != want.Expand || raised.Contract.LockedOutThrough != want.LockedOutThrough {
		t.Fatalf("the push once every writer can follow = %+v, want %+v", raised.Contract, want)
	}
	got, head := remoteSchemaOf(t, ctx, env, root)
	if got != contract || head.contract != contract {
		t.Fatalf("after the raise the remote is at %d recording contract %d, want both %d", got, head.contract, contract)
	}
	if local := openProbe(t, ctx, env, root, "ws-a"); local != contract {
		t.Errorf("after the raise this store stands at %d, want %d", local, contract)
	}
}

// holdsKind reports whether step holds for kind.
func holdsKind(step storage.ContractStep, kind storage.ContractHoldKind) bool {
	for _, hold := range step.Holds {
		if hold.Kind == kind {
			return true
		}
	}
	return false
}

// The gate holds a contract for each reason on its own: too few releases
// carrying the expand, its first release under a week old, a writer whose lit
// could not sync onto it, and a row it cannot judge. With none, it passes.
func TestTheContractGateHoldsForEachReason(t *testing.T) {
	t.Parallel()
	expand, contract := probeVersions(t)
	c := migrations.Contract{Version: contract, Expand: expand}
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	release := func(v string, daysAgo int, schema int64) version.Release {
		return version.Release{Version: v, Date: dayOf(now).Add(-time.Duration(daysAgo) * 24 * time.Hour), Schema: schema}
	}
	waited := []version.Release{release("0.30.0", 14, expand), release("0.31.0", 12, expand), release("0.32.0", 10, expand), release("0.33.0", 9, expand), release("0.34.0", 8, expand)}
	following := writerRecord{entries: []writerEntry{{writer: "a", litVersion: "0.34.0", schemaMax: contract - 1, followsContracts: true}}}
	for _, tc := range []struct {
		name     string
		releases []version.Release
		record   writerRecord
		want     []storage.ContractHoldKind
	}{
		{"every condition holds", waited, following, nil},
		{"four releases carry the expand", waited[1:], following, []storage.ContractHoldKind{storage.ContractReleasesShort}},
		{"no release carries the expand", []version.Release{release("0.29.0", 30, expand-1)}, following, []storage.ContractHoldKind{storage.ContractReleasesShort}},
		{"the expand shipped six days ago", []version.Release{release("0.30.0", 6, expand), release("0.31.0", 5, expand), release("0.32.0", 4, expand), release("0.33.0", 3, expand), release("0.34.0", 2, expand)}, following, []storage.ContractHoldKind{storage.ContractTooSoon}},
		{"a writer carries only the expand's parent", waited, writerRecord{entries: []writerEntry{{writer: "b", litVersion: "0.29.0", schemaMax: contract - 2, followsContracts: true}}}, []storage.ContractHoldKind{storage.ContractWriterBehind}},
		{"a writer at the version below whose lit predates contracts", waited, writerRecord{entries: []writerEntry{{writer: "e", litVersion: "0.29.0", schemaMax: contract - 1}}}, []storage.ContractHoldKind{storage.ContractWriterBehind}},
		{"a row the gate cannot judge", waited, writerRecord{malformed: []malformedWriterRow{{writer: "c", err: errors.New("not json")}}}, []storage.ContractHoldKind{storage.ContractMalformed}},
		{"an entry dated ahead of the reader", waited, writerRecord{ahead: []writerEntry{{writer: "d", litVersion: "0.34.0", schemaMax: contract, seen: dayOf(now).Add(72 * time.Hour)}}}, []storage.ContractHoldKind{storage.ContractWriterAhead}},
	} {
		holds := append(judgeReleases(c, historyOf(t, tc.releases), now), judgeWriters(c, tc.record)...)
		var got []storage.ContractHoldKind
		for _, hold := range holds {
			got = append(got, hold.Kind)
		}
		if fmt.Sprint(got) != fmt.Sprint(tc.want) {
			t.Errorf("%s: holds %v, want %v", tc.name, holds, tc.want)
		}
	}
}

// A push from a store whose release history has not run out the wait holds
// the contract without asking the remote anything.
func TestAPushDuringTheWaitHoldsWithoutAFetch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	history := waitedHistory(t)[:3]
	env := probeEnv(t, probeSet(t, true), history)
	root := migratedDoltDir(t)
	seedReconcileRemote(t, ctx, root, "file://"+filepath.Join(t.TempDir(), "remote"))
	openProbe(t, ctx, env, root, "ws-a")
	result := pushProbe(t, ctx, env, root, "ws-a")
	if result.Contract.Outcome != storage.ContractHeld || !holdsKind(result.Contract, storage.ContractReleasesShort) || holdsKind(result.Contract, storage.ContractRemoteNotReady) || result.Contract.RecordRead {
		t.Fatalf("a push during the wait = %+v, want held on releases alone, before any read of the remote", result.Contract)
	}
}

// A push that did not pass the gate never sends a contract: a head at the
// contract onto a remote below it is refused at the contract's bound.
func TestAnUngatedPushNeverSendsAContract(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	expand, contract := probeVersions(t)
	env := probeEnv(t, probeSet(t, true), waitedHistory(t))
	root := migratedDoltDir(t)
	seedReconcileRemote(t, ctx, root, "file://"+filepath.Join(t.TempDir(), "remote"))
	openProbe(t, ctx, env, root, "ws-a")
	pushProbe(t, ctx, env, root, "ws-a")

	st, err := OpenSync(ctx, env, testStderr(), root, "ws-a")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	provider, err := st.newGooseProvider()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.upByOne(ctx, provider, RaiseContract, st.env.ReleasedSchema(), nil); err != nil {
		t.Fatalf("apply the contract by hand = %v", err)
	}
	if err := st.commitWorkingSet(ctx, "contract applied without its gate"); err != nil {
		t.Fatal(err)
	}
	var refused *SchemaCeilingPushError
	err = st.runSyncMutation(ctx, func(ctx context.Context) error {
		_, err := st.pushWithinLock(ctx, remoteName(t, "origin"), "master", false, false)
		return err
	})
	if !errors.As(err, &refused) || refused.Ceiling.Bound != version.BoundContract || refused.Ceiling.Max != expand || refused.CommitSchema != contract {
		t.Fatalf("an ungated push of the contract = %v, want refused at the contract's bound %d", err, expand)
	}
}

// After a contract, a lit that carries everything below it, but not the
// contract, still writes and syncs: a pull reconciles its writes onto the
// contracted head. A lit older than that reads but refuses to write, naming
// `lit upgrade` and the downgrade that steps the remote back.
func TestAfterAContractTheWritersBelowItSyncAndOlderOnesAreToldBoth(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	expand, contract := probeVersions(t)
	full := probeEnv(t, probeSet(t, true), waitedHistory(t))
	expandOnly := probeEnv(t, probeSet(t, false), waitedHistory(t))
	remoteURL := "file://" + filepath.Join(t.TempDir(), "remote")
	producer, follower := migratedDoltDir(t), migratedDoltDir(t)
	epic := seedReconcileRemote(t, ctx, producer, remoteURL)
	adoptRemote(t, ctx, follower, remoteURL)
	openProbe(t, ctx, full, producer, "ws-a")
	pushProbe(t, ctx, full, producer, "ws-a")
	st, err := OpenSync(ctx, full, testStderr(), producer, "ws-a")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SyncForgetWriter(ctx, templateWorkspace); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
	if raised := pushProbe(t, ctx, full, producer, "ws-a"); raised.Contract.Outcome != storage.ContractRaised {
		t.Fatalf("the contracting push = %+v, want raised", raised.Contract)
	}

	// The follower, on a lit that carries the expand alone, pulls the
	// contracted head, writes, and its pull reconciles over the producer's
	// next write onto that head.
	pullProbe(t, ctx, expandOnly, follower, "ws-b")
	if got := openProbe(t, ctx, expandOnly, follower, "ws-b"); got != contract {
		t.Fatalf("the follower took the contracted head at %d, want %d", got, contract)
	}
	writeProbe(t, ctx, expandOnly, follower, "ws-b", epic, "by the follower")
	writeProbe(t, ctx, full, producer, "ws-a", epic, "by the producer")
	pushProbe(t, ctx, full, producer, "ws-a")
	if res := pullProbe(t, ctx, expandOnly, follower, "ws-b"); res.State != storage.SyncPullLinearized {
		t.Fatalf("the follower's pull onto the contracted head = %s, want its writes replayed over the producer's", res.State)
	}

	// A lit that carries only the expand's parent reads, and refuses to write
	// with both remedies.
	_, err = Open(ctx, testEnv(), testStderr(), follower, "ws-c")
	var refused *UnsupportedSchemaVersionError
	if !errors.As(err, &refused) || refused.ContractSchema != contract || refused.MinWriterSchema != expand {
		t.Fatalf("a lit at %d opening the contracted store = %v, want refused on contract %d's floor %d", expand-1, err, contract, expand)
	}
	for _, remedy := range []string{"lit upgrade", fmt.Sprintf("lit downgrade --schema %d", contract-1)} {
		if !strings.Contains(refused.Error(), remedy) {
			t.Errorf("the refusal does not name %q:\n%s", remedy, refused.Error())
		}
	}
}

// pullProbe pulls origin/master into root as workspace, under env.
func pullProbe(t *testing.T, ctx context.Context, env environ.Env, root, workspace string) storage.SyncPullResult {
	t.Helper()
	st, err := OpenSync(ctx, env, testStderr(), root, workspace)
	if err != nil {
		t.Fatalf("OpenSync(%s) = %v", workspace, err)
	}
	defer func() { _ = st.Close() }()
	result, err := st.SyncPull(ctx, remoteName(t, "origin"), "master")
	if err != nil {
		t.Fatalf("SyncPull(%s) = %v", workspace, err)
	}
	return result
}

// writeProbe files a ticket titled title under epic in root as workspace.
func writeProbe(t *testing.T, ctx context.Context, env environ.Env, root, workspace string, epic model.ID, title string) {
	t.Helper()
	st, err := Open(ctx, env, testStderr(), root, workspace)
	if err != nil {
		t.Fatalf("Open(%s) = %v", workspace, err)
	}
	defer func() { _ = st.Close() }()
	if _, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle(title), Lane: storage.SharedLane, Topic: "topic", IssueType: "task", ParentID: epic}); err != nil {
		t.Fatalf("CreateIssue(%s) = %v", title, err)
	}
}

// A contract whose gate passed, raced by another push before its lease, is
// discarded: the data branch never moved onto it, no scratch branch is left,
// the remote stays below it, and the push reports the remote it lost to.
func TestAContractThatLosesItsLeaseIsDiscarded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	expand, _ := probeVersions(t)
	full := probeEnv(t, probeSet(t, true), waitedHistory(t))
	expandOnly := probeEnv(t, probeSet(t, false), waitedHistory(t))
	remoteURL := "file://" + filepath.Join(t.TempDir(), "remote")
	a, b := migratedDoltDir(t), migratedDoltDir(t)
	epic := seedReconcileRemote(t, ctx, a, remoteURL)
	adoptRemote(t, ctx, b, remoteURL)
	openProbe(t, ctx, full, a, "ws-a")
	pushProbe(t, ctx, full, a, "ws-a")
	pullProbe(t, ctx, expandOnly, b, "ws-b")
	writeProbe(t, ctx, expandOnly, b, "ws-b", epic, "by b")

	st, err := OpenSync(ctx, full, testStderr(), a, "ws-a")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SyncForgetWriter(ctx, templateWorkspace); err != nil {
		t.Fatal(err)
	}
	st.contractLeaseHookForTest = func() error {
		st.contractLeaseHookForTest = nil
		pushProbe(t, ctx, expandOnly, b, "ws-b")
		return nil
	}
	_, err = st.SyncCompactAndPush(ctx, ctx, remoteName(t, "origin"), "master", unfiredBound(t), false, false)
	var diverged storage.PushDivergedError
	if !errors.As(err, &diverged) {
		t.Fatalf("the push whose contract lost its lease = %v, want refused as diverged from the push that won", err)
	}
	if applied, err := st.recordedMigrationVersion(ctx); err != nil || applied != expand {
		t.Fatalf("after the lost lease this store stands at %d (%v), want %d", applied, err, expand)
	}
	if left, err := st.branchesUnderPrefix(ctx, contractScratchPrefix); err != nil || len(left) != 0 {
		t.Errorf("after the lost lease the contract's scratch branches are %v (%v), want none", left, err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if got, _ := remoteSchemaOf(t, ctx, full, a); got != expand {
		t.Errorf("after the lost lease the remote is at %d, want %d", got, expand)
	}
}

// The on-change mirror never contracts: it pushes its clone's head as any
// push does, and a clone below the contract sends nothing above it.
func TestTheMirrorNeverContracts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	expand, _ := probeVersions(t)
	full := probeEnv(t, probeSet(t, true), waitedHistory(t))
	root := migratedDoltDir(t)
	seedReconcileRemote(t, ctx, root, "file://"+filepath.Join(t.TempDir(), "remote"))
	openProbe(t, ctx, full, root, "ws-a")
	pushProbe(t, ctx, full, root, "ws-a")
	st, err := OpenSync(ctx, full, testStderr(), root, "ws-a")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SyncForgetWriter(ctx, templateWorkspace); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SyncPushFromClone(ctx, ctx, remoteName(t, "origin"), "master", unfiredBound(t), false, false); err != nil {
		t.Fatalf("SyncPushFromClone = %v", err)
	}
	_ = st.Close()
	if got, _ := remoteSchemaOf(t, ctx, full, root); got != expand {
		t.Fatalf("after the mirror's push the remote is at %d, want %d: the mirror runs no gate", got, expand)
	}
}

// forget-writer clears a gone checkout's row and refuses this checkout's own
// and a row the record does not hold.
func TestForgetWriterClearsOnlyAGoneCheckoutsRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := migratedDoltDir(t)
	seedReconcileRemote(t, ctx, root, "file://"+filepath.Join(t.TempDir(), "remote"))
	openProbe(t, ctx, testEnv(), root, "ws-a")
	st, err := OpenSync(ctx, testEnv(), testStderr(), root, "ws-a")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	for _, writer := range []string{"ws-a", "never-wrote"} {
		var refused model.ValidationError
		if err := st.SyncForgetWriter(ctx, writer); !errors.As(err, &refused) {
			t.Errorf("SyncForgetWriter(%s) = %v, want refused", writer, err)
		}
	}
	if err := st.SyncForgetWriter(ctx, templateWorkspace); err != nil {
		t.Fatalf("SyncForgetWriter(%s) = %v", templateWorkspace, err)
	}
	if _, ok := writerEntryAt(t, ctx, st, headCommit(t, ctx, st), templateWorkspace, time.Now()); ok {
		t.Errorf("after forget-writer the record still holds %s", templateWorkspace)
	}
	if got := commitMessages(t, ctx, st)[0]; got != "writer record: forget "+templateWorkspace {
		t.Errorf("forget-writer's commit is %q, want its own", got)
	}
}

// A down step out of a contract takes its rows with it: the store below the
// contract records no write floor and no contract.
func TestADownStepOutOfAContractClearsItsRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	expand, contract := probeVersions(t)
	full := probeEnv(t, probeSet(t, true), waitedHistory(t))
	root := migratedDoltDir(t)
	seedReconcileRemote(t, ctx, root, "file://"+filepath.Join(t.TempDir(), "remote"))
	openProbe(t, ctx, full, root, "ws-a")
	pushProbe(t, ctx, full, root, "ws-a")
	st, err := OpenSync(ctx, full, testStderr(), root, "ws-a")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SyncForgetWriter(ctx, templateWorkspace); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
	pushProbe(t, ctx, full, root, "ws-a")

	w, err := Open(ctx, full, testStderr(), root, "ws-a")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = w.Close() }()
	for key, want := range map[string]string{minWriterSchemaKey: fmt.Sprint(expand), contractSchemaKey: fmt.Sprint(contract)} {
		if held, err := w.getMeta(ctx, nil, key); err != nil || held != (heldMeta{value: want, found: true}) {
			t.Fatalf("at the contract meta %s = %+v (%v), want %s", key, held, err, want)
		}
	}
	if _, err := w.Downgrade(ctx, expand); err != nil {
		t.Fatalf("Downgrade(%d) = %v", expand, err)
	}
	for _, key := range []string{minWriterSchemaKey, contractSchemaKey} {
		if held, err := w.getMeta(ctx, nil, key); err != nil || held.found {
			t.Errorf("below the contract meta %s = %+v (%v), want no row", key, held, err)
		}
	}
}

// A store that has not taken the remote's head never contracts it: a push
// whose fetch finds the remote moved past this store's own writes holds the
// contract, and the remote stays uncontracted, never replaced by this store's
// history.
func TestADivergedPushHoldsTheContract(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	expand, _ := probeVersions(t)
	full := probeEnv(t, probeSet(t, true), waitedHistory(t))
	expandOnly := probeEnv(t, probeSet(t, false), waitedHistory(t))
	remoteURL := "file://" + filepath.Join(t.TempDir(), "remote")
	a, b := migratedDoltDir(t), migratedDoltDir(t)
	epic := seedReconcileRemote(t, ctx, a, remoteURL)
	adoptRemote(t, ctx, b, remoteURL)
	openProbe(t, ctx, full, a, "ws-a")
	pushProbe(t, ctx, full, a, "ws-a")
	st, err := OpenSync(ctx, full, testStderr(), a, "ws-a")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SyncForgetWriter(ctx, templateWorkspace); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
	pullProbe(t, ctx, expandOnly, b, "ws-b")
	writeProbe(t, ctx, expandOnly, b, "ws-b", epic, "by b")
	pushProbe(t, ctx, expandOnly, b, "ws-b")
	writeProbe(t, ctx, full, a, "ws-a", epic, "by a")

	sync, err := OpenSync(ctx, full, testStderr(), a, "ws-a")
	if err != nil {
		t.Fatal(err)
	}
	result, err := sync.SyncCompactAndPush(ctx, ctx, remoteName(t, "origin"), "master", unfiredBound(t), false, false)
	_ = sync.Close()
	if err == nil || result.Contract.Outcome == storage.ContractRaised {
		t.Fatalf("a push diverged from the remote = %+v, %v; want the contract held and the push refused", result.Contract, err)
	}
	got, _ := remoteSchemaOf(t, ctx, full, a)
	if got != expand {
		t.Fatalf("after the diverged push the remote is at %d, want %d", got, expand)
	}
}

// A store below the version under a contract has no contract due: its push
// gates nothing and reports nothing about one.
func TestAPushFromBelowTheExpandGatesNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	full := probeEnv(t, probeSet(t, true), waitedHistory(t))
	root := migratedDoltDir(t)
	seedReconcileRemote(t, ctx, root, "file://"+filepath.Join(t.TempDir(), "remote"))
	if result := pushProbe(t, ctx, full, root, "ws-a"); result.Contract.Outcome != storage.ContractNone {
		t.Fatalf("a push from a store below the expand = %+v, want no contract gated", result.Contract)
	}
}

// A forced push replaces the remote's head and runs no gate: it reports the
// contract it skipped, which stays pending, never "no contract".
func TestAForcedPushReportsTheContractItSkipped(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	expand, contract := probeVersions(t)
	full := probeEnv(t, probeSet(t, true), waitedHistory(t))
	root := migratedDoltDir(t)
	seedReconcileRemote(t, ctx, root, "file://"+filepath.Join(t.TempDir(), "remote"))
	openProbe(t, ctx, full, root, "ws-a")
	st, err := OpenSync(ctx, full, testStderr(), root, "ws-a")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if err := st.SyncFetch(ctx, remoteName(t, "origin")); err != nil {
		t.Fatal(err)
	}
	result, err := st.SyncCompactAndPush(ctx, ctx, remoteName(t, "origin"), "master", unfiredBound(t), false, true)
	if err != nil {
		t.Fatalf("SyncCompactAndPush(force) = %v", err)
	}
	if result.Contract.Outcome != storage.ContractSkipped || result.Contract.Schema != contract || result.Contract.Expand != expand {
		t.Fatalf("a forced push with contract v%d due = %+v, want it reported skipped", contract, result.Contract)
	}
}

// A lit that may not raise a remote to the contract holds it before reading
// the remote, each reason on its own: a released-schema ceiling below the
// contract, and a build that is no release.
func TestALitThatMayNotRaiseHoldsTheContractBeforeTheFetch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	expand, _ := probeVersions(t)
	set := probeSet(t, true)
	env := envWith(func(p *suiteenv.FactParts) {
		p.ReleasedSchema = ceilingAt(expand)
		p.RaisePolicy = version.RaisePolicy{Release: false}
		p.Releases = historyOf(t, waitedHistory(t))
	}).WithSchemaRegistry(set)
	root := migratedDoltDir(t)
	if got := openProbe(t, ctx, env, root, "ws-a"); got != expand {
		t.Fatalf("the open stands at %d, want %d", got, expand)
	}
	st, err := OpenSync(ctx, env, testStderr(), root, "ws-a")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	plan, err := st.planContract(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if step := plan.reported(); plan.kind != planHeld || step.RecordRead || !holdsKind(step, storage.ContractCeilingBelow) || !holdsKind(step, storage.ContractNotRelease) {
		t.Fatalf("the plan of a lit that may not raise = %+v, want held on its ceiling and on being no release, with no fetch", plan)
	}
}

// The second stage re-reads its premise under the lock: a store that has not
// applied every version below the contract holds it, naming the version, and
// applies nothing.
func TestTheContractStepHoldsAStoreNotAtTheVersionBelowIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	expand, contract := probeVersions(t)
	full := probeEnv(t, probeSet(t, true), waitedHistory(t))
	root := migratedDoltDir(t)
	seedReconcileRemote(t, ctx, root, "file://"+filepath.Join(t.TempDir(), "remote"))
	st, err := OpenSync(ctx, full, testStderr(), root, "ws-a")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	var step storage.ContractStep
	err = st.runSyncMutation(ctx, func(ctx context.Context) error {
		var err error
		step, _, err = st.contractWithinLock(ctx, remoteName(t, "origin"), "master", false, migrations.Contract{Version: contract, Expand: expand})
		return err
	})
	if err != nil || step.Outcome != storage.ContractHeld || !holdsKind(step, storage.ContractRemoteNotReady) || !strings.Contains(step.Holds[0].Reason, fmt.Sprintf("has not applied v%d", expand)) {
		t.Fatalf("the contract step on a store at v%d = %+v, %v; want held, naming the version below the contract it has not applied", expand-1, step, err)
	}
	if applied, err := st.recordedMigrationVersion(ctx); err != nil || applied != expand-1 {
		t.Fatalf("after the held step the store stands at %d (%v), want %d", applied, err, expand-1)
	}
}

// A workspace whose contract row cannot be read is refused with the floor's
// remedy and a word that the schema to step back below is unknown.
func TestARefusalNamesAnUnreadableContract(t *testing.T) {
	t.Parallel()
	refused := &UnsupportedSchemaVersionError{WorkspaceVersion: 13, MaxSupported: 11, MinWriterSchema: 12, ContractSchemaErr: errors.New(`meta contract_schema = "x" is not a schema version`)}
	for _, want := range []string{"lit upgrade", "cannot be read", `"x"`} {
		if !strings.Contains(refused.Error(), want) {
			t.Errorf("the refusal does not name %q:\n%s", want, refused.Error())
		}
	}
}

// A raise whose landing fails once, after the remote took it, is still
// reported as a raise: the retry lands the raised head and never judges the
// remote it already raised.
func TestARaiseWhoseLandingFailsOnceIsStillReported(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, contract := probeVersions(t)
	full := probeEnv(t, probeSet(t, true), waitedHistory(t))
	root := migratedDoltDir(t)
	seedReconcileRemote(t, ctx, root, "file://"+filepath.Join(t.TempDir(), "remote"))
	openProbe(t, ctx, full, root, "ws-a")
	pushProbe(t, ctx, full, root, "ws-a")
	st, err := OpenSync(ctx, full, testStderr(), root, "ws-a")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SyncForgetWriter(ctx, templateWorkspace); err != nil {
		t.Fatal(err)
	}
	st.landHookForTest = failOnFire(1, gcContention())
	result, err := st.SyncCompactAndPush(ctx, ctx, remoteName(t, "origin"), "master", unfiredBound(t), false, false)
	st.landHookForTest = nil
	if err != nil || result.Contract.Outcome != storage.ContractRaised {
		_ = st.Close()
		t.Fatalf("a raise whose landing failed once = %+v, %v; want it reported raised", result.Contract, err)
	}
	applied, err := st.recordedMigrationVersion(ctx)
	_ = st.Close()
	if err != nil || applied != contract {
		t.Fatalf("after the retried landing this store stands at %d (%v), want %d", applied, err, contract)
	}
	if got, _ := remoteSchemaOf(t, ctx, full, root); got != contract {
		t.Fatalf("the remote is at %d, want %d", got, contract)
	}
}

// A contract judged by what it does, not by how it is spelled: one that adds a
// column after a constraint whose comment holds an apostrophe, which a reader
// of its text would take for an open quote, is held on every push as changing
// columns, and neither the remote nor this store takes it.
func TestAContractThatChangesAColumnIsHeldAndNeverSent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	expand, contract := probeVersions(t)
	full := probeEnv(t, probeSetOf(t, "", `-- +goose StatementBegin
ALTER TABLE contract_probe ADD CONSTRAINT contract_probe_v_set CHECK (
  v IS NOT NULL -- a probe row can't lack v
);
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE contract_probe ADD COLUMN w INT;
-- +goose StatementEnd`), waitedHistory(t))
	root := migratedDoltDir(t)
	seedReconcileRemote(t, ctx, root, "file://"+filepath.Join(t.TempDir(), "remote"))
	openProbe(t, ctx, full, root, "ws-a")
	pushProbe(t, ctx, full, root, "ws-a")
	st, err := OpenSync(ctx, full, testStderr(), root, "ws-a")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SyncForgetWriter(ctx, templateWorkspace); err != nil {
		_ = st.Close()
		t.Fatal(err)
	}
	result, err := st.SyncCompactAndPush(ctx, ctx, remoteName(t, "origin"), "master", unfiredBound(t), false, false)
	if err != nil || result.Contract.Outcome != storage.ContractHeld || !holdsKind(result.Contract, storage.ContractChangesColumns) ||
		!strings.Contains(result.Contract.Holds[0].Reason, "adds contract_probe.w") {
		_ = st.Close()
		t.Fatalf("the push of a contract that adds a column = %+v, %v; want held, naming the column it adds", result.Contract, err)
	}
	applied, err := st.recordedMigrationVersion(ctx)
	_ = st.Close()
	if err != nil || applied != expand {
		t.Fatalf("after the held contract this store stands at %d (%v), want %d", applied, err, expand)
	}
	if got, _ := remoteSchemaOf(t, ctx, full, root); got != contract-1 {
		t.Fatalf("the remote is at %d, want %d", got, contract-1)
	}
}

// Only the store writes the rows a contract owns: a migration whose SQL
// writes the minimum writer schema fails its step, naming the rows, rather
// than have the store's settle silently overwrite the floor it meant.
func TestAMigrationThatWritesTheWriteFloorFailsItsStep(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	writes := probeEnv(t, probeSetOf(t, `-- +goose StatementBegin
INSERT INTO meta (meta_key, meta_value) VALUES ('min_writer_schema', '3');
-- +goose StatementEnd`, ""), waitedHistory(t))
	st, err := Open(ctx, writes, testStderr(), migratedDoltDir(t), "ws-a")
	if err == nil {
		_ = st.Close()
		t.Fatal("an open migrating a store through a migration that writes min_writer_schema succeeded")
	}
	if !strings.Contains(err.Error(), "only the store writes min_writer_schema") {
		t.Fatalf("the open's error = %v, want it to name the store-owned rows", err)
	}
}
