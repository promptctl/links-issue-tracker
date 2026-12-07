package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/environ"
	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/store/migrations"
	"github.com/promptctl/links-issue-tracker/internal/suiteenv"
	"github.com/promptctl/links-issue-tracker/internal/version"
)

// probe is a synthetic migration set built on the shipped one: an expand at
// the shipped maximum + 1 that makes a table with a nullable column, a
// contract on it at + 2, and, when later, a forward migration at + 3 that
// makes a second table.
type probe struct {
	expand, contract, later int64
}

func probeVersions() probe {
	top := migrations.Shipped().Registry().MaxVersion()
	return probe{expand: top + 1, contract: top + 2, later: top + 3}
}

// probeContractUp backfills the expand's column and checks it is set: a
// contract that changes no column.
const probeContractUp = `-- +goose StatementBegin
UPDATE contract_probe SET v = '' WHERE v IS NULL;
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE contract_probe ADD CONSTRAINT contract_probe_v_set CHECK (v IS NOT NULL);
-- +goose StatementEnd`

// probeSet is the shipped files plus the probe expand (whose Up runs
// expandExtra after making its table), the contract whose Up is contractUp
// when it is not "", and the later forward migration when later.
func probeSet(t *testing.T, expandExtra, contractUp string, later bool) migrations.Set {
	t.Helper()
	p := probeVersions()
	fsys := fstest.MapFS{}
	for _, m := range migrations.Shipped().Registry().Files() {
		data, err := migrations.FS.ReadFile(m.Name)
		if err != nil {
			t.Fatal(err)
		}
		fsys[m.Name] = &fstest.MapFile{Data: data}
	}
	fsys[fmt.Sprintf("%05d_expand_probe.sql", p.expand)] = &fstest.MapFile{Data: []byte(`-- +goose Up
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
		fsys[fmt.Sprintf("%05d_contract_probe.sql", p.contract)] = &fstest.MapFile{Data: []byte(fmt.Sprintf(`-- lit:contract expand=%d
-- +goose Up
%s
-- +goose Down
-- +goose StatementBegin
ALTER TABLE contract_probe DROP CHECK contract_probe_v_set;
-- +goose StatementEnd
`, p.expand, contractUp))}
	}
	if later {
		fsys[fmt.Sprintf("%05d_later_probe.sql", p.later)] = &fstest.MapFile{Data: []byte(`-- +goose Up
-- +goose StatementBegin
CREATE TABLE later_probe (id INT PRIMARY KEY);
-- +goose StatementEnd
-- +goose Down
-- +goose StatementBegin
DROP TABLE later_probe;
-- +goose StatementEnd
`)}
	}
	set, err := migrations.NewSet(fsys)
	if err != nil {
		t.Fatalf("NewSet(probe) = %v", err)
	}
	return set
}

// history is releases as a History, built through the stamp's parser as a
// build's is.
func history(t *testing.T, releases ...version.Release) version.History {
	t.Helper()
	h, err := version.ParseReleaseHistory(version.FormatReleaseHistory(releases))
	if err != nil {
		t.Fatalf("history %v = %v", releases, err)
	}
	return h
}

// daysAgo is the UTC day n days before today.
func daysAgo(n int) time.Time { return dayOf(time.Now()).AddDate(0, 0, -n) }

// waited is a history whose expand five releases carry, the first two weeks
// old, after a release that predates it.
func waited(t *testing.T) version.History {
	p := probeVersions()
	return history(t,
		version.Release{Version: "0.29.0", Date: daysAgo(30), Schema: p.expand - 1},
		version.Release{Version: "0.30.0", Date: daysAgo(14), Schema: p.expand},
		version.Release{Version: "0.31.0", Date: daysAgo(13), Schema: p.expand},
		version.Release{Version: "0.32.0", Date: daysAgo(12), Schema: p.expand},
		version.Release{Version: "0.33.0", Date: daysAgo(11), Schema: p.expand},
		version.Release{Version: "0.34.0", Date: daysAgo(10), Schema: p.expand},
	)
}

// probeEnv is a release lit's Env migrating and contracting by set, its
// ceiling at set's forward top, knowing releases.
func probeEnv(set migrations.Set, releases version.History) environ.Env {
	return envWith(func(p *suiteenv.FactParts) {
		p.ReleasedSchema = ceilingAt(set.Registry().MaxVersion())
		p.RaisePolicy = version.RaisePolicy{Release: true}
		p.Releases = releases
	}).WithMigrations(set)
}

// contractRemote is a store whose origin holds the template's history: the
// store seeded it, and holds its tracking ref.
func contractRemote(t *testing.T, ctx context.Context) string {
	t.Helper()
	root := migratedDoltDir(t)
	seedReconcileRemote(t, ctx, root, "file://"+filepath.Join(t.TempDir(), "remote"))
	return root
}

// openAs opens root as workspace under env, which migrates it and records
// the writer, and closes it.
func openAs(t *testing.T, ctx context.Context, env environ.Env, root, workspace string) {
	t.Helper()
	st, err := Open(ctx, env, testStderr(), root, workspace)
	if err != nil {
		t.Fatalf("Open(%s) = %v", workspace, err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
}

// syncAs opens root's sync store as workspace under env, closed with the test.
func syncAs(t *testing.T, ctx context.Context, env environ.Env, root, workspace string) *Store {
	t.Helper()
	st, err := OpenSync(ctx, env, testStderr(), root, workspace)
	if err != nil {
		t.Fatalf("OpenSync(%s) = %v", workspace, err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// syncPush is `lit sync push` from st to origin/master.
func syncPush(t *testing.T, ctx context.Context, st *Store) storage.SyncPushResult {
	t.Helper()
	return syncPushTo(t, ctx, st, "origin")
}

// syncPushTo is `lit sync push --remote <remote>` from st to its master.
func syncPushTo(t *testing.T, ctx context.Context, st *Store, remote string) storage.SyncPushResult {
	t.Helper()
	result, err := st.SyncCompactAndPush(ctx, ctx, remoteName(t, remote), "master", unfiredBound(t), false, false)
	if err != nil {
		t.Fatalf("SyncCompactAndPush(%s) = %v", remote, err)
	}
	return result
}

// remoteAt is remote/master's schema and contract level, freshly fetched.
func remoteAt(t *testing.T, ctx context.Context, st *Store, remote string) (int64, int64) {
	t.Helper()
	if err := st.SyncFetch(ctx, remoteName(t, remote)); err != nil {
		t.Fatal(err)
	}
	hash, synced, err := st.trackingHeadHash(ctx, remoteName(t, remote), "master")
	if err != nil || !synced {
		t.Fatalf("%s/master's tracking head = %q, %v (synced %v)", remote, hash, err, synced)
	}
	schema, err := st.remoteHeadSchema(ctx, hash)
	if err != nil {
		t.Fatal(err)
	}
	level, err := st.contractLevelAt(ctx, hash)
	if err != nil {
		t.Fatal(err)
	}
	return schema, level
}

// holds reports whether step holds a hold of kind.
func holds(step storage.ContractStep, kind storage.ContractHoldKind) bool {
	for _, hold := range step.Holds {
		if hold.Kind == kind {
			return true
		}
	}
	return false
}

// raisedRemote is a store whose push raised origin to the probe contract: the
// template's writer, whose lit predates the expand, held it until forgotten.
func raisedRemote(t *testing.T, ctx context.Context, env environ.Env) (string, *Store) {
	t.Helper()
	root := contractRemote(t, ctx)
	return root, raiseOn(t, ctx, env, root)
}

// raiseOn raises root's origin to the contract under env as ws-a: the first
// push holds on the template's writer, whose lit predates the expand, and
// once it is forgotten the next raises the remote. It returns ws-a's sync
// store, closed with the test.
func raiseOn(t *testing.T, ctx context.Context, env environ.Env, root string) *Store {
	t.Helper()
	openAs(t, ctx, env, root, "ws-a")
	st := syncAs(t, ctx, env, root, "ws-a")
	if first := syncPush(t, ctx, st); first.Contract.Outcome != storage.ContractHeld || !holds(first.Contract, storage.ContractWriterBehind) {
		t.Fatalf("the first push's contract = %+v, want held on the template's writer, whose lit predates the expand", first.Contract)
	}
	if _, err := st.SyncForgetWriter(ctx, remoteName(t, "origin"), "master", templateWorkspace); err != nil {
		t.Fatalf("SyncForgetWriter(%s) = %v", templateWorkspace, err)
	}
	if raised := syncPush(t, ctx, st); raised.Contract.Outcome != storage.ContractRaised || raised.Contract.LockedOutThrough != "0.29.0" {
		t.Fatalf("the push after the forget = %+v, want raised, locking out lit 0.29.0", raised.Contract)
	}
	return st
}

// Once the minimum wait has passed and every writer carries the expand, a
// release lit's push raises the remote to the contract by itself; until a
// writer whose lit predates the expand is gone, it holds, naming the writer.
func TestAContractReachesTheRemoteByItselfOnceItsGatePasses(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p := probeVersions()
	set := probeSet(t, "", probeContractUp, false)
	_, st := raisedRemote(t, ctx, probeEnv(set, waited(t)))
	if schema, level := remoteAt(t, ctx, st, "origin"); schema != p.expand || level != p.contract {
		t.Fatalf("origin is at schema %d, contract level %d; want %d, %d", schema, level, p.expand, p.contract)
	}
	if level, err := st.contractLevel(ctx); err != nil || level != p.contract {
		t.Fatalf("this store holds contract level %d (%v), want %d", level, err, p.contract)
	}
	if minWriter, err := st.readMinWriterSchemaRow(ctx); err != nil || minWriter != fmt.Sprint(p.expand) {
		t.Fatalf("the minimum writer schema = %q (%v), want the expand %d", minWriter, err, p.expand)
	}
}

// stackedSet is the probe set with a second expand above the probe contract,
// making a second table with a nullable column, and a second contract on it:
// expands at the shipped maximum + 1 and + 3, contracts at + 2 and + 4.
func stackedSet(t *testing.T) migrations.Set {
	t.Helper()
	p := probeVersions()
	set := replacing(t, probeSet(t, "", probeContractUp, false), fmt.Sprintf("%05d_expand_probe_two.sql", p.contract+1), `-- +goose Up
-- +goose StatementBegin
CREATE TABLE contract_probe_two (id INT PRIMARY KEY, v VARCHAR(8) NULL);
-- +goose StatementEnd
-- +goose Down
-- +goose StatementBegin
DROP TABLE contract_probe_two;
-- +goose StatementEnd
`)
	return replacing(t, set, fmt.Sprintf("%05d_contract_probe_two.sql", p.contract+2), fmt.Sprintf(`-- lit:contract expand=%d
-- +goose Up
-- +goose StatementBegin
UPDATE contract_probe_two SET v = '' WHERE v IS NULL;
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE contract_probe_two ADD CONSTRAINT contract_probe_two_v_set CHECK (v IS NOT NULL);
-- +goose StatementEnd
-- +goose Down
-- +goose StatementBegin
ALTER TABLE contract_probe_two DROP CHECK contract_probe_two_v_set;
-- +goose StatementEnd
`, p.contract+1))
}

// stackedWaited is a history whose five releases carry both of stackedSet's
// expands, the first two weeks old.
func stackedWaited(t *testing.T) version.History {
	p := probeVersions()
	var releases []version.Release
	for i, r := range waited(t).Releases() {
		r.Schema = max(r.Schema, p.contract+1)
		if i == 0 {
			r.Schema = p.expand - 1
		}
		releases = append(releases, r)
	}
	return history(t, releases...)
}

// The raise a push makes, from the remote's contract level and the
// backlog's: a remote at the backlog's level takes the next contract, applied
// on the way; a remote below the backlog, or one with no head, is raised to
// the backlog's own level through every contract between, applying none; and
// a backlog below its remote, at the top, or at a level this lit does not
// carry raises nothing.
func TestARaiseSpansEveryContractFromTheRemoteToItsTarget(t *testing.T) {
	t.Parallel()
	p := probeVersions()
	set := stackedSet(t)
	lower, upper := p.contract, p.contract+2
	for _, tc := range []struct {
		name            string
		from, local     int64
		raises          bool
		to              int64
		judged, applied []int64
	}{
		{"both at none", 0, 0, true, lower, []int64{lower}, []int64{lower}},
		{"both at the lower contract", lower, lower, true, upper, []int64{upper}, []int64{upper}},
		{"the remote at none, the backlog at the lower", 0, lower, true, lower, []int64{lower}, nil},
		{"the remote at none, the backlog at the upper", 0, upper, true, upper, []int64{lower, upper}, nil},
		{"the remote at the lower, the backlog at the upper", lower, upper, true, upper, []int64{upper}, nil},
		{"both at the top", upper, upper, false, 0, nil, nil},
		{"the backlog below the remote", upper, lower, false, 0, nil, nil},
		{"the backlog at a contract this lit does not carry", 0, upper + 5, false, 0, nil, nil},
	} {
		span, raises := raiseSpan(set, tc.from, tc.local)
		versions := func(cs []migrations.Contract) []int64 {
			var out []int64
			for _, c := range cs {
				out = append(out, c.Version)
			}
			return out
		}
		if raises != tc.raises || span.to.Version != tc.to || fmt.Sprint(versions(span.judged)) != fmt.Sprint(tc.judged) || fmt.Sprint(versions(span.applied)) != fmt.Sprint(tc.applied) {
			t.Errorf("%s: raiseSpan(%d, %d) = to %d, judged %v, applied %v, raises %v; want to %d, judged %v, applied %v, raises %v",
				tc.name, tc.from, tc.local, span.to.Version, versions(span.judged), versions(span.applied), raises, tc.to, tc.judged, tc.applied, tc.raises)
		}
	}
}

// A raise through several contracts holds a writer behind any expand they
// rely on, the highest included even when a lower contract declares it.
func TestARaiseHoldsAWriterBehindAnyExpandItCarries(t *testing.T) {
	t.Parallel()
	high := migrations.Contract{Version: 20, Expand: 18}
	low := migrations.Contract{Version: 21, Expand: 15}
	span := contractSpan{to: low, judged: []migrations.Contract{high, low}}
	record := writerRecord{entries: []writerEntry{{writer: "b", litVersion: "0.40.0", schemaMax: 16}}}
	if holds := judgeWriters(span.binding(), record); len(holds) != 1 || holds[0].Kind != storage.ContractWriterBehind {
		t.Fatalf("the writer record's verdict on a raise through v20 (expand 18) and v21 (expand 15) for a writer at schema 16 = %+v, want it held", holds)
	}
}

// A backlog that holds contracts reaches a remote with nothing on it: the
// gate judges every contract against the record the backlog carries and
// raises the remote through them as its push creates it, applying nothing,
// and the undo steps back from the lowest.
func TestAContractedBacklogRaisesARemoteItsPushCreates(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p := probeVersions()
	upper := p.contract + 2
	st := raiseOn(t, ctx, probeEnv(stackedSet(t), stackedWaited(t)), contractRemote(t, ctx))
	if second := syncPush(t, ctx, st); second.Contract.Outcome != storage.ContractRaised || second.Contract.Schema != upper {
		t.Fatalf("the push after the first raise = %+v, want raised to contract v%d", second.Contract, upper)
	}
	if err := st.SyncAddRemote(ctx, remoteName(t, "fresh"), "file://"+filepath.Join(t.TempDir(), "fresh")); err != nil {
		t.Fatal(err)
	}
	created := syncPushTo(t, ctx, st, "fresh")
	if created.Contract.Outcome != storage.ContractRaised || created.Contract.Schema != upper || created.Contract.Lowest != p.contract {
		t.Fatalf("the push creating fresh = %+v, want raised to contract v%d from v%d", created.Contract, upper, p.contract)
	}
	if schema, level := remoteAt(t, ctx, st, "fresh"); schema != p.contract+1 || level != upper {
		t.Fatalf("fresh is at schema %d, contract level %d; want %d, %d", schema, level, p.contract+1, upper)
	}
}

// A write a failed commit left in the working set rides the push that raises
// the remote: the raise lands by a hard reset onto what it pushed, so the
// write is versioned under the head the raise is cut from, and the remote
// takes it with the raise.
func TestAStrandedWriteRidesARaise(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	env := probeEnv(probeSet(t, "", probeContractUp, false), waited(t))
	root := contractRemote(t, ctx)
	openAs(t, ctx, env, root, "ws-a")
	st := syncAs(t, ctx, env, root, "ws-a")
	if first := syncPush(t, ctx, st); first.Contract.Outcome != storage.ContractHeld {
		t.Fatalf("the first push's contract = %+v, want held on the template's writer", first.Contract)
	}
	origin := remoteName(t, "origin")
	if _, err := st.SyncForgetWriter(ctx, origin, "master", templateWorkspace); err != nil {
		t.Fatalf("SyncForgetWriter(%s) = %v", templateWorkspace, err)
	}
	const stranded = "stranded_before_the_raise"
	if err := st.ExecRawForTest(ctx, `INSERT INTO meta (meta_key, meta_value) VALUES (?, 'x')`, stranded); err != nil {
		t.Fatalf("strand a write: %v", err)
	}
	if raised := syncPush(t, ctx, st); raised.Contract.Outcome != storage.ContractRaised {
		t.Fatalf("the push over the stranded write = %+v, want raised", raised.Contract)
	}
	assertStrandedWritesVersioned(t, ctx, st)
	if err := st.SyncFetch(ctx, origin); err != nil {
		t.Fatal(err)
	}
	hash, _, err := st.trackingHeadHash(ctx, origin, "master")
	if err != nil {
		t.Fatal(err)
	}
	at, err := atCommit(hash)
	if err != nil {
		t.Fatal(err)
	}
	var onRemote int
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+at.table("meta")+` WHERE meta_key = ?`, stranded).Scan(&onRemote); err != nil {
		t.Fatal(err)
	}
	if onRemote != 1 {
		t.Fatalf("origin/master holds %d rows of the stranded write, want 1", onRemote)
	}
}

// A raise from `lit sync push --set-upstream` gives the data branch its
// upstream, though the push sent the scratch branch: no plain push follows a
// raise to set it.
func TestARaiseSetsTheDataBranchsUpstream(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	env := probeEnv(probeSet(t, "", probeContractUp, false), waited(t))
	root := migratedDoltDir(t)
	seedReconcileRemote(t, ctx, root, "file://"+filepath.Join(t.TempDir(), "remote"))
	st := preRaise(t, ctx, env, root)
	raised, err := st.SyncCompactAndPush(ctx, ctx, remoteName(t, "origin"), "master", unfiredBound(t), true, false)
	if err != nil || raised.Contract.Outcome != storage.ContractRaised {
		t.Fatalf("the raise with --set-upstream = %+v, %v; want raised", raised.Contract, err)
	}
	var remote, branch string
	if err := st.db.QueryRowContext(ctx, `SELECT remote, branch FROM dolt_branches WHERE name = 'master'`).Scan(&remote, &branch); err != nil {
		t.Fatal(err)
	}
	if remote != "origin" || branch != "master" {
		t.Fatalf("master's upstream = %q/%q, want origin/master", remote, branch)
	}
}

// A raise whose upstream step fails on online-GC contention, after the remote
// took it, is finished by the retry: the data branch gets its upstream as
// well as its landing, so the retry does no less than the attempt.
func TestARetriedRaiseStillSetsTheUpstream(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	env := probeEnv(probeSet(t, "", probeContractUp, false), waited(t))
	root := migratedDoltDir(t)
	seedReconcileRemote(t, ctx, root, "file://"+filepath.Join(t.TempDir(), "remote"))
	st := preRaise(t, ctx, env, root)
	fired := false
	st.upstreamHookForTest = func() error {
		if fired {
			return nil
		}
		fired = true
		return errors.New("this connection was established when this server performed an online garbage collection. please reconnect.")
	}
	raised, err := st.SyncCompactAndPush(ctx, ctx, remoteName(t, "origin"), "master", unfiredBound(t), true, false)
	st.upstreamHookForTest = nil
	if !fired || err != nil || raised.Contract.Outcome != storage.ContractRaised {
		t.Fatalf("the raise whose upstream step failed once = %+v, %v (failed: %v); want raised", raised.Contract, err, fired)
	}
	var remote, branch string
	if err := st.db.QueryRowContext(ctx, `SELECT remote, branch FROM dolt_branches WHERE name = 'master'`).Scan(&remote, &branch); err != nil {
		t.Fatal(err)
	}
	if remote != "origin" || branch != "master" {
		t.Fatalf("master's upstream = %q/%q, want origin/master", remote, branch)
	}
	if head := headCommit(t, ctx, st); head != raised.Head {
		t.Fatalf("master is at %s, want %s, the raise the remote took", head, raised.Head)
	}
}

// The push that creates a remote with a raise loses the race to a store that
// created the branch first: its lease on the branch's absence is stale, it
// raises nothing, and its push is refused.
func TestARaiseOnARemoteCreatedFirstLosesTheRace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, st := raisedRemote(t, ctx, probeEnv(probeSet(t, "", probeContractUp, false), waited(t)))
	freshURL := "file://" + filepath.Join(t.TempDir(), "fresh")
	if err := st.SyncAddRemote(ctx, remoteName(t, "fresh"), freshURL); err != nil {
		t.Fatal(err)
	}
	fired := false
	st.commitWorkingSetHookForTest = func() error {
		if !fired {
			fired = true
			seedReconcileRemote(t, ctx, migratedDoltDir(t), freshURL)
		}
		return nil
	}
	lost, err := st.SyncCompactAndPush(ctx, ctx, remoteName(t, "fresh"), "master", unfiredBound(t), false, false)
	st.commitWorkingSetHookForTest = nil
	if !fired || err == nil || lost.Contract.Outcome != storage.ContractRaceLost {
		t.Fatalf("the push creating fresh after another created it = %+v, %v; want the race lost and the push refused", lost.Contract, err)
	}
	if _, level := remoteAt(t, ctx, st, "fresh"); level != 0 {
		t.Fatalf("fresh's contract level = %d, want 0: a lost race raises nothing", level)
	}
}

// A backlog that holds a contract raises a second remote still below it, by
// the gate: the push that found the template's writer behind the expand
// created the remote below the contract and holds it there, and once that
// writer is forgotten it catches the remote up to the backlog's own level.
func TestAContractedBacklogRaisesASecondRemoteBehindIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p := probeVersions()
	env := probeEnv(probeSet(t, "", probeContractUp, false), waited(t))
	root := contractRemote(t, ctx)
	openAs(t, ctx, env, root, "ws-a")
	st := syncAs(t, ctx, env, root, "ws-a")
	if err := st.SyncAddRemote(ctx, remoteName(t, "backup"), "file://"+filepath.Join(t.TempDir(), "backup")); err != nil {
		t.Fatal(err)
	}
	if first := syncPushTo(t, ctx, st, "backup"); first.Contract.Outcome != storage.ContractHeld || !holds(first.Contract, storage.ContractWriterBehind) {
		t.Fatalf("the push creating backup = %+v, want held on the template's writer", first.Contract)
	}
	if _, level := remoteAt(t, ctx, st, "backup"); level != 0 {
		t.Fatalf("backup holds contract level %d, want none", level)
	}
	if _, err := st.SyncForgetWriter(ctx, remoteName(t, "origin"), "master", templateWorkspace); err != nil {
		t.Fatalf("SyncForgetWriter(%s) = %v", templateWorkspace, err)
	}
	if raised := syncPush(t, ctx, st); raised.Contract.Outcome != storage.ContractRaised {
		t.Fatalf("the push to origin = %+v, want raised", raised.Contract)
	}
	behind := syncPushTo(t, ctx, st, "backup")
	if behind.Contract.Outcome != storage.ContractRaised || behind.Contract.Schema != p.contract || behind.Contract.Lowest != p.contract {
		t.Fatalf("the push to backup = %+v, want raised to contract v%d", behind.Contract, p.contract)
	}
	if schema, level := remoteAt(t, ctx, st, "backup"); schema != p.expand || level != p.contract {
		t.Fatalf("backup is at schema %d, contract level %d; want %d, %d", schema, level, p.expand, p.contract)
	}
}

// The gate's verdicts, one reason at a time.
func TestTheContractGateHoldsForEachReason(t *testing.T) {
	t.Parallel()
	p := probeVersions()
	c := migrations.Contract{Version: p.contract, Expand: p.expand}
	now := time.Now()
	following := writerRecord{entries: []writerEntry{{writer: "a", litVersion: "0.34.0", schemaMax: p.expand}}}
	for _, tc := range []struct {
		name     string
		releases version.History
		record   writerRecord
		want     []storage.ContractHoldKind
	}{
		{"every condition holds", waited(t), following, nil},
		{"four releases carry the expand", history(t, waited(t).Releases()[2:]...), following, []storage.ContractHoldKind{storage.ContractReleasesShort}},
		{"no release", version.History{}, following, []storage.ContractHoldKind{storage.ContractReleasesShort}},
		{"the first carrying release is six days old", history(t,
			version.Release{Version: "0.30.0", Date: daysAgo(6), Schema: p.expand},
			version.Release{Version: "0.31.0", Date: daysAgo(5), Schema: p.expand},
			version.Release{Version: "0.32.0", Date: daysAgo(4), Schema: p.expand},
			version.Release{Version: "0.33.0", Date: daysAgo(3), Schema: p.expand},
			version.Release{Version: "0.34.0", Date: daysAgo(2), Schema: p.expand}), following, []storage.ContractHoldKind{storage.ContractTooSoon}},
		{"a writer below the expand", waited(t), writerRecord{entries: []writerEntry{{writer: "b", litVersion: "0.29.0", schemaMax: p.expand - 1}}}, []storage.ContractHoldKind{storage.ContractWriterBehind}},
		{"a row the record cannot judge", waited(t), writerRecord{malformed: []malformedWriterRow{{writer: "c", err: errors.New("not json")}}}, []storage.ContractHoldKind{storage.ContractMalformed}},
	} {
		got := append(judgeReleases(c, tc.releases, now), judgeWriters(c, tc.record)...)
		var kinds []storage.ContractHoldKind
		for _, hold := range got {
			kinds = append(kinds, hold.Kind)
		}
		if fmt.Sprint(kinds) != fmt.Sprint(tc.want) {
			t.Errorf("%s: holds %v, want %v", tc.name, got, tc.want)
		}
	}
}

// The undo of a contract numbered above the forward schema steps it back
// alone: `lit downgrade --schema <N-1>` names a target above the store's
// forward schema, which the undo leaves where it is, so it is no forward move.
func TestTheUndoStepsBackAContractNumberedAboveTheForwardSchema(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p := probeVersions()
	upper := p.contract + 1
	set := replacing(t, probeSet(t, "", probeContractUp, false), fmt.Sprintf("%05d_contract_probe_meta.sql", upper), fmt.Sprintf(`-- lit:contract expand=%d
-- +goose Up
-- +goose StatementBegin
ALTER TABLE meta ADD CONSTRAINT contract_probe_meta_key_set CHECK (meta_key IS NOT NULL);
-- +goose StatementEnd
-- +goose Down
-- +goose StatementBegin
ALTER TABLE meta DROP CHECK contract_probe_meta_key_set;
-- +goose StatementEnd
`, p.expand-1))
	st := raiseOn(t, ctx, probeEnv(set, waited(t)), contractRemote(t, ctx))
	if second := syncPush(t, ctx, st); second.Contract.Outcome != storage.ContractRaised || second.Contract.Schema != upper {
		t.Fatalf("the push after the first raise = %+v, want raised to contract v%d", second.Contract, upper)
	}
	done, err := st.DowngradeAndHold(ctx, remoteName(t, "origin"), "master", upper-1)
	if err != nil {
		t.Fatalf("DowngradeAndHold(%d) on a store at forward schema %d = %v", upper-1, p.expand, err)
	}
	if done.ContractsReverted != 1 || done.ContractHold != upper-1 || done.Reversed != 0 {
		t.Fatalf("the undo = %+v, want contract v%d stepped back and held, no forward migration reversed", done, upper)
	}
	if level, err := st.contractLevel(ctx); err != nil || level != p.contract {
		t.Fatalf("after the undo the store holds contract level %d (%v), want %d", level, err, p.contract)
	}
}

// A downgrade it refuses steps no contract back: a release's downgrade below
// the baseline, which would revert the contract its target cannot carry, is
// refused with the store still holding it.
func TestARefusedDowngradeStepsNoContractBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p := probeVersions()
	_, st := raisedRemote(t, ctx, probeEnv(probeSet(t, "", probeContractUp, false), waited(t)))
	done, err := st.Downgrade(ctx, baselineVersion-1)
	var below *DowngradeBelowBaselineError
	if !errors.As(err, &below) || done.ContractsReverted != 0 || done.Snapshot != nil {
		t.Fatalf("Downgrade(%d) = %+v, %v; want refused below the baseline before any snapshot or step-back", baselineVersion-1, done, err)
	}
	if level, err := st.contractLevel(ctx); err != nil || level != p.contract {
		t.Fatalf("after the refusal the store holds contract level %d (%v), want %d", level, err, p.contract)
	}
}

// A contract pending on a remote makes no later migration wait: an open
// applies the forward migration above it, and the push carries it to the
// remote while the contract holds.
func TestAForwardMigrationAboveAPendingContractAppliesAndSyncs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p := probeVersions()
	env := probeEnv(probeSet(t, "", probeContractUp, true), version.History{})
	root := contractRemote(t, ctx)
	openAs(t, ctx, env, root, "ws-a")
	st := syncAs(t, ctx, env, root, "ws-a")
	if applied, err := st.recordedMigrationVersion(ctx); err != nil || applied != p.later {
		t.Fatalf("the open stands at %d (%v), want the forward migration above the contract, %d", applied, err, p.later)
	}
	result := syncPush(t, ctx, st)
	if result.Contract.Outcome != storage.ContractHeld || !holds(result.Contract, storage.ContractReleasesShort) {
		t.Fatalf("the push's contract = %+v, want held on the release history", result.Contract)
	}
	if schema, level := remoteAt(t, ctx, st, "origin"); schema != p.later || level != 0 {
		t.Fatalf("origin is at schema %d, contract level %d; want %d, 0", schema, level, p.later)
	}
}

// A lit below a contracted store's minimum writer schema reads it and refuses to
// write, naming `lit upgrade` and the command that steps the remote back.
func TestALitBelowTheMinimumWriterSchemaIsRefusedWithBothRemedies(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p := probeVersions()
	root, st := raisedRemote(t, ctx, probeEnv(probeSet(t, "", probeContractUp, false), waited(t)))
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	_, err := Open(ctx, testEnv(), testStderr(), root, "ws-b")
	var refused *UnsupportedSchemaVersionError
	if !errors.As(err, &refused) {
		t.Fatalf("a shipped lit's write open of a contracted store = %v, want refused", err)
	}
	for _, want := range []string{"lit upgrade", fmt.Sprintf("lit downgrade --schema %d", p.contract-1)} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not name %q:\n%s", want, err)
		}
	}
}

// The contract a refused lit names is the lowest one above its schema: the
// contracts at or below it declare expands it carries, and stepping back
// below the lowest one above it steps back every contract that can lock it
// out.
func TestTheLockingContractIsTheLowestAboveTheLitsSchema(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p := probeVersions()
	_, st := raisedRemote(t, ctx, probeEnv(probeSet(t, "", probeContractUp, false), waited(t)))
	if _, err := st.db.ExecContext(ctx, `INSERT INTO `+contractVersionTable+` (version_id, is_applied) VALUES (?, 1)`, p.contract+5); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ above, want int64 }{{p.contract - 1, p.contract}, {p.contract, p.contract + 5}, {p.contract + 5, 0}} {
		if got, err := st.lowestContractAbove(ctx, liveRevision, c.above); err != nil || got != c.want {
			t.Errorf("lowestContractAbove(%d) = %d, %v; want %d", c.above, got, err, c.want)
		}
	}
}

// A revert settles the minimum writer schema at the level the store stands
// at, even with nothing to revert, so a re-run repairs one a failed step left.
func TestARevertWithNothingToRevertRepairsTheMinimumWriterSchema(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p := probeVersions()
	_, st := raisedRemote(t, ctx, probeEnv(probeSet(t, "", probeContractUp, false), waited(t)))
	if err := st.setMetaRows(ctx, nil, []metaRow{{key: minWriterSchemaKey, value: "99"}}); err != nil {
		t.Fatal(err)
	}
	if reverted, err := st.revertContractsAbove(ctx, p.contract); err != nil || reverted != 0 {
		t.Fatalf("revertContractsAbove(%d) = %d, %v; want nothing reverted", p.contract, reverted, err)
	}
	if minWriter, err := st.readMinWriterSchemaRow(ctx); err != nil || minWriter != fmt.Sprint(p.expand) {
		t.Fatalf("the minimum writer schema = %q (%v), want the expand %d", minWriter, err, p.expand)
	}
}

// A re-run of the undo that steps no contract back still versions the write
// minimum writer schema its revert repaired, so the push sends the repaired one.
func TestARerunOfTheUndoCommitsTheMinimumWriterSchemaItRepairs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p := probeVersions()
	_, st := raisedRemote(t, ctx, probeEnv(probeSet(t, "", probeContractUp, false), waited(t)))
	origin := remoteName(t, "origin")
	if _, err := st.DowngradeAndHold(ctx, origin, "master", p.contract-1); err != nil {
		t.Fatalf("the undo = %v", err)
	}
	if err := st.setMetaRows(ctx, nil, []metaRow{{key: minWriterSchemaKey, value: "99"}}); err != nil {
		t.Fatal(err)
	}
	if err := st.commitWorkingSet(ctx, "a minimum writer schema a failed step left"); err != nil {
		t.Fatal(err)
	}
	if again, err := st.DowngradeAndHold(ctx, origin, "master", p.contract-1); err != nil || again.ContractsReverted != 0 {
		t.Fatalf("the re-run = %+v, %v; want nothing stepped back", again, err)
	}
	assertWorkingSetClean(t, ctx, st)
	if minWriter, err := st.readMinWriterSchemaRow(ctx); err != nil || minWriter != "" {
		t.Fatalf("after the re-run the minimum writer schema = %q (%v), want none, below every contract", minWriter, err)
	}
}

// Over stacked contracts, a refused lit names the lowest contract above its
// own schema: stepping back below it steps back every contract that can lock
// it out.
func TestARefusalOverStackedContractsNamesTheLowestAboveTheLit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p := probeVersions()
	root, st := raisedRemote(t, ctx, probeEnv(probeSet(t, "", probeContractUp, false), waited(t)))
	if _, err := st.db.ExecContext(ctx, `INSERT INTO `+contractVersionTable+` (version_id, is_applied) VALUES (?, 1)`, p.contract+5); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	_, err := Open(ctx, testEnv(), testStderr(), root, "ws-b")
	if want := fmt.Sprintf("lit downgrade --schema %d\n", p.contract-1); err == nil || !strings.Contains(err.Error()+"\n", want) {
		t.Fatalf("a shipped lit's refusal over contracts %d and %d = %v, want it to name %q", p.contract, p.contract+5, err, want)
	}
}

// The undo steps the contract back alone: the remote's forward schema stays,
// the contract hold keeps the gate from raising it again until `lit upgrade
// --remote` lifts it, and a lit below the minimum writer schema writes again.
func TestTheUndoStepsTheContractBackAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p := probeVersions()
	env := probeEnv(probeSet(t, "", probeContractUp, false), waited(t))
	_, st := raisedRemote(t, ctx, env)
	done, err := st.DowngradeAndHold(ctx, remoteName(t, "origin"), "master", p.contract-1)
	if err != nil {
		t.Fatalf("DowngradeAndHold(%d) = %v", p.contract-1, err)
	}
	if done.ContractsReverted != 1 || done.ContractHold != p.contract-1 || done.Reversed != 0 || done.Snapshot == nil {
		t.Fatalf("the undo = %+v, want one contract stepped back and held after a recovery snapshot, no forward migration reversed", done)
	}
	if applied, err := st.recordedMigrationVersion(ctx); err != nil || applied != p.expand {
		t.Fatalf("after the undo the store stands at %d (%v), want %d", applied, err, p.expand)
	}
	if minWriter, err := st.readMinWriterSchemaRow(ctx); err != nil || minWriter != "" {
		t.Fatalf("after the undo the minimum writer schema = %q (%v), want none", minWriter, err)
	}
	pushed := syncPush(t, ctx, st)
	if schema, level := remoteAt(t, ctx, st, "origin"); schema != p.expand || level != 0 {
		t.Fatalf("after the undo's push origin is at schema %d, contract level %d; want %d, 0", schema, level, p.expand)
	}
	if again := syncPush(t, ctx, st); again.Contract.Outcome != storage.ContractHeld || !holds(again.Contract, storage.ContractUndone) {
		t.Fatalf("the push after the undo = %+v (undo's push %+v), want held as undone", again.Contract, pushed.Contract)
	}
	lifted, err := st.LiftSchemaHold(ctx)
	if err != nil || lifted.ContractHoldLifted != p.contract-1 {
		t.Fatalf("LiftSchemaHold = %+v, %v; want the contract hold lifted", lifted, err)
	}
	if raised := syncPush(t, ctx, st); raised.Contract.Outcome != storage.ContractRaised {
		t.Fatalf("the push after the lift = %+v, want raised", raised.Contract)
	}
}

// A downgrade to a schema below the expand reverts the contract first, so no
// contract's constraints outlive the schema they sit on.
func TestADowngradeBelowTheExpandRevertsTheContractFirst(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p := probeVersions()
	_, st := raisedRemote(t, ctx, probeEnv(probeSet(t, "", probeContractUp, false), waited(t)))
	done, err := st.Downgrade(ctx, p.expand-1)
	if err != nil || done.ContractsReverted != 1 || done.Reversed != 1 {
		t.Fatalf("Downgrade(%d) = %+v, %v; want the contract and the expand reverted", p.expand-1, done, err)
	}
	if level, err := st.contractLevel(ctx); err != nil || level != 0 {
		t.Fatalf("after the downgrade the store holds contract level %d (%v), want 0", level, err)
	}
}

// The remote downgrade steps contracts back while the remote holds any above
// the target: a re-run after a push that failed steps back nothing more and
// writes nothing, and a re-run once the undo landed is the forward step-back.
func TestARerunOfTheUndoStepsTheForwardChainBackOnceTheUndoLanded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p := probeVersions()
	_, st := raisedRemote(t, ctx, probeEnv(probeSet(t, "", probeContractUp, true), waited(t)))
	origin := remoteName(t, "origin")
	if done, err := st.DowngradeAndHold(ctx, origin, "master", p.contract-1); err != nil || done.ContractsReverted != 1 || done.Reversed != 0 {
		t.Fatalf("the undo = %+v, %v; want the contract stepped back and no forward migration", done, err)
	}
	head, err := st.headCommitWithinLock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	again, err := st.DowngradeAndHold(ctx, origin, "master", p.contract-1)
	if err != nil || again.ContractsReverted != 0 || again.ContractHold != p.contract-1 || again.Reversed != 0 {
		t.Fatalf("the re-run before the push = %+v, %v; want the contract undo again, stepping back nothing", again, err)
	}
	if rerun, err := st.headCommitWithinLock(ctx); err != nil || rerun != head {
		t.Fatalf("the re-run before the push moved the head from %s to %s (%v)", head, rerun, err)
	}
	syncPush(t, ctx, st)
	forward, err := st.DowngradeAndHold(ctx, origin, "master", p.contract-1)
	if err != nil || forward.ContractHold != 0 || forward.Reversed != 1 || forward.Hold != p.contract-1 {
		t.Fatalf("the re-run after the undo landed = %+v, %v; want the later migration reversed and the schema held at %d", forward, err, p.contract-1)
	}
}

// A push sends the remote's own contract level: a contract stepped back with
// no contract hold is never sent, and the remote keeps the contract.
func TestAnUnheldContractStepBackIsNeverSent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p := probeVersions()
	_, st := raisedRemote(t, ctx, probeEnv(probeSet(t, "", probeContractUp, false), waited(t)))
	if reverted, err := st.revertContractsAbove(ctx, 0); err != nil || reverted != 1 {
		t.Fatalf("revertContractsAbove(0) = %d, %v; want the contract stepped back", reverted, err)
	}
	if err := st.commitWorkingSet(ctx, "step the contract back, unheld"); err != nil {
		t.Fatal(err)
	}
	_, err := st.SyncCompactAndPush(ctx, ctx, remoteName(t, "origin"), "master", unfiredBound(t), false, false)
	var refused *ContractSendRefusedError
	if !errors.As(err, &refused) || refused.RemoteLevel != p.contract || refused.CommitLevel != 0 {
		t.Fatalf("the push of the unheld step-back = %v, want refused from contract level %d to 0", err, p.contract)
	}
	if _, level := remoteAt(t, ctx, st, "origin"); level != p.contract {
		t.Fatalf("origin's contract level = %d, want %d kept", level, p.contract)
	}
}

// A release's downgrade keeps every contract whose expand the release
// carries, so the release, which judges no contract, never pushes a
// step-back; one below the expand steps the contract back first.
func TestAReleaseDowngradeKeepsTheContractsItsSchemaCarries(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p := probeVersions()
	_, st := raisedRemote(t, ctx, probeEnv(probeSet(t, "", probeContractUp, true), waited(t)))
	done, err := st.Downgrade(ctx, p.expand)
	if err != nil || done.ContractsReverted != 0 || done.Reversed != 1 {
		t.Fatalf("Downgrade(%d) = %+v, %v; want the later migration reversed and the contract kept", p.expand, done, err)
	}
	if level, err := st.contractLevel(ctx); err != nil || level != p.contract {
		t.Fatalf("after the downgrade the store holds contract level %d (%v), want %d", level, err, p.contract)
	}
}

// A revert refuses a store holding a contract this lit does not carry,
// before it writes the minimum writer schema from a set that does not know that contract.
func TestARevertRefusesAContractThisLitDoesNotCarry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p := probeVersions()
	_, st := raisedRemote(t, ctx, probeEnv(probeSet(t, "", probeContractUp, false), waited(t)))
	if _, err := st.db.ExecContext(ctx, `INSERT INTO `+contractVersionTable+` (version_id, is_applied) VALUES (?, 1)`, p.contract+5); err != nil {
		t.Fatal(err)
	}
	before, err := st.readMinWriterSchemaRow(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.revertContractsAbove(ctx, 0); err == nil || !strings.Contains(err.Error(), "does not carry") {
		t.Fatalf("revertContractsAbove over contract v%d = %v, want refused", p.contract+5, err)
	}
	if after, err := st.readMinWriterSchemaRow(ctx); err != nil || after != before {
		t.Fatalf("the refused revert moved the minimum writer schema from %q to %q (%v)", before, after, err)
	}
}

// The send verdict on a head's contract level, against the remote head's.
func TestRefuseContractSend(t *testing.T) {
	t.Parallel()
	at := func(level int64) remoteSchema {
		r := knownRemoteSchema(9)
		r.contract = level
		return r
	}
	none := metaSchemaVersion{}
	heldAt := func(v int64) metaSchemaVersion { return metaSchemaVersion{version: v, present: true} }
	cases := []struct {
		name    string
		remote  remoteSchema
		commit  int64
		hold    metaSchemaVersion
		raise   contractRaise
		refused bool
	}{
		{"at the remote's level", at(7), 7, none, noContractRaise, false},
		{"above it, unadmitted", at(7), 8, none, noContractRaise, true},
		{"above it, the gate's contract", at(7), 8, none, contractRaise{to: 8}, false},
		{"above the gate's contract", at(7), 9, none, contractRaise{to: 8}, true},
		{"below it, unheld", at(7), 5, none, noContractRaise, true},
		{"below it, held at its level", at(7), 5, heldAt(5), noContractRaise, false},
		{"below it, held above its level", at(7), 5, heldAt(6), noContractRaise, false},
		{"below it, held under its level", at(7), 5, heldAt(4), noContractRaise, true},
		{"below it, a hold the remote has since passed", at(7), 5, heldAt(7), noContractRaise, true},
		{"a contract to a remote this store holds no head of", unknownRemoteSchema(), 8, none, noContractRaise, true},
		{"the gate's contract to a remote this store holds no head of", unknownRemoteSchema(), 8, none, contractRaise{to: 8}, false},
		{"no contract to a remote this store holds no head of", unknownRemoteSchema(), 0, none, noContractRaise, false},
	}
	for _, c := range cases {
		err := refuseContractSend(remoteName(t, "origin"), "master", c.remote, c.commit, c.hold, c.raise)
		var refused *ContractSendRefusedError
		if got := errors.As(err, &refused); got != c.refused || (!got && err != nil) {
			t.Errorf("%s: refuseContractSend = %v, want refused %v", c.name, err, c.refused)
		}
	}
}

// A raise whose landing fails after the remote took it is reported as a raise:
// once retried, with the store landed on it; and for a landing that fails
// for good, beside the error.
func TestARaiseWhoseLandingFailsIsStillReported(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p := probeVersions()
	env := probeEnv(probeSet(t, "", probeContractUp, false), waited(t))
	for _, tc := range []struct {
		name string
		land func() error
	}{
		{"once, retried", failOnFire(1, gcContention())},
		{"for good", func() error { return errors.New("injected: the landing cannot run") }},
	} {
		root := contractRemote(t, ctx)
		openAs(t, ctx, env, root, "ws-a")
		st := syncAs(t, ctx, env, root, "ws-a")
		syncPush(t, ctx, st)
		if _, err := st.SyncForgetWriter(ctx, remoteName(t, "origin"), "master", templateWorkspace); err != nil {
			t.Fatal(err)
		}
		st.landHookForTest = tc.land
		result, err := st.SyncCompactAndPush(ctx, ctx, remoteName(t, "origin"), "master", unfiredBound(t), false, false)
		st.landHookForTest = nil
		if result.Contract.Outcome != storage.ContractRaised {
			t.Errorf("%s: the push = %+v, %v; want the raise reported", tc.name, result.Contract, err)
		}
		if _, level := remoteAt(t, ctx, st, "origin"); level != p.contract {
			t.Errorf("%s: origin holds contract level %d, want %d", tc.name, level, p.contract)
		}
		if local, err := st.contractLevel(ctx); tc.name == "once, retried" && (err != nil || local != p.contract) {
			t.Errorf("%s: this store holds contract level %d (%v) after the retried landing, want %d", tc.name, local, err, p.contract)
		}
	}
}

// A forget whose landing fails after the remote took it is reported: once
// retried, with the store landed on it rather than refused as behind the
// remote it moved; and for a landing that fails for good, beside the error.
func TestAForgetWhoseLandingFailsIsStillReported(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	env := probeEnv(probeSet(t, "", probeContractUp, false), waited(t))
	origin := remoteName(t, "origin")
	for _, tc := range []struct {
		name   string
		land   func() error
		landed bool
	}{
		{"once, retried", failOnFire(1, gcContention()), true},
		{"for good", func() error { return errors.New("injected: the landing cannot run") }, false},
	} {
		root := contractRemote(t, ctx)
		openAs(t, ctx, env, root, "ws-a")
		st := syncAs(t, ctx, env, root, "ws-a")
		syncPush(t, ctx, st)
		st.landHookForTest = tc.land
		forgot, err := st.SyncForgetWriter(ctx, origin, "master", templateWorkspace)
		st.landHookForTest = nil
		if forgot.Head == "" || (err == nil) != tc.landed {
			t.Errorf("%s: SyncForgetWriter = %+v, %v; want the forget reported, an error only when the landing failed for good", tc.name, forgot, err)
			continue
		}
		if err := st.SyncFetch(ctx, origin); err != nil {
			t.Fatal(err)
		}
		remoteHead, _, err := st.trackingHeadHash(ctx, origin, "master")
		if err != nil {
			t.Fatal(err)
		}
		record, err := st.writerRecordAt(ctx, remoteHead, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range record.entries {
			if entry.writer == templateWorkspace {
				t.Errorf("%s: origin's writer record still holds %s", tc.name, templateWorkspace)
			}
		}
		if local, err := st.headCommitWithinLock(ctx); tc.landed && (err != nil || local != forgot.Head) {
			t.Errorf("%s: this store's head = %s (%v) after the retried landing, want the forget %s", tc.name, local, err, forgot.Head)
		}
	}
}

// A forget whose push ran and whose answer was lost is reported as one the
// remote may have taken, beside the push's failure, never as one it refused.
func TestAForgetWhoseAnswerIsLostIsReportedAsPossiblyTaken(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	env := probeEnv(probeSet(t, "", probeContractUp, false), waited(t))
	remoteDir := filepath.Join(t.TempDir(), "remote")
	root := migratedDoltDir(t)
	seedReconcileRemote(t, ctx, root, "file://"+remoteDir)
	openAs(t, ctx, env, root, "ws-a")
	st := syncAs(t, ctx, env, root, "ws-a")
	syncPush(t, ctx, st)
	fired := false
	st.commitWorkingSetHookForTest = func() error {
		if fired {
			return nil
		}
		fired = true
		return os.Rename(remoteDir, remoteDir+".gone")
	}
	forgot, err := st.SyncForgetWriter(ctx, remoteName(t, "origin"), "master", templateWorkspace)
	st.commitWorkingSetHookForTest = nil
	if !fired || err == nil || forgot.Head != "" || !strings.Contains(err.Error(), "may have taken the forget") {
		t.Fatalf("the forget whose push failed = %+v, %v; want it reported as possibly taken beside the failure", forgot, err)
	}
}

// A retry refused on its lease met a remote that moved after the follow's
// fetch, so it is judged on the remote as it stands now: a peer's push that
// diverged from this checkout's commits is reported as divergence, never as
// a bare refusal read off the fetch before it. The peer pushes in the window
// between that fetch and the retry.
func TestARetryRefusedOnItsLeaseIsJudgedOnTheRemoteAsItStandsNow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	env := testEnv()
	origin := remoteName(t, "origin")
	remoteURL := "file://" + filepath.Join(t.TempDir(), "remote")
	root := migratedDoltDir(t)
	seedReconcileRemote(t, ctx, root, remoteURL)
	openAs(t, ctx, env, root, "ws-a")
	st := syncAs(t, ctx, env, root, "ws-a")
	peer := peerOf(t, ctx, env, remoteURL, "ws-p")
	if _, err := peer.pushMutation(ctx, origin, "master", false, false); err != nil {
		t.Fatalf("the peer's push = %v", err)
	}
	_, err := st.retryOverFollow(ctx, origin, "master", false)
	var refusal pushRefusedError
	if !errors.As(err, &refusal) || refusal.refusal != refusedLeaseStale || !errors.Is(err, storage.ErrPushDiverged) {
		t.Fatalf("the retry over the peer's push = %v, want its stale lease judged as divergence", err)
	}
}

// A plain push lands only on the remote head its verdicts judged: the
// tracking ref's head as of the last fetch, R. Here the remote moved since,
// back to a head this checkout holds, which takes any fast-forward of it. A
// head that does not hold R is refused as behind, whatever it carries: a
// contract applied outside the gate, or a contract step-back with no hold.
// A head that holds R is refused on its lease, and the remote keeps its head;
// the fetch and retry after the refusal judge the head the remote moved to,
// and a head that fast-forwards it lands there.
func TestAPlainPushLandsOnlyOnTheRemoteHeadItJudged(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p := probeVersions()
	origin := remoteName(t, "origin")
	// setUp is a checkout ws-a of a fresh remote, built by open, and a peer
	// that pushes on the remote's head and leaves ws-a's last fetch behind.
	setUp := func(t *testing.T, env environ.Env, open func(root string) *Store) (st, peer *Store, before string) {
		remoteURL := "file://" + filepath.Join(t.TempDir(), "remote")
		root := migratedDoltDir(t)
		seedReconcileRemote(t, ctx, root, remoteURL)
		st = open(root)
		before, _, err := st.trackingHeadHash(ctx, origin, "master")
		if err != nil {
			t.Fatal(err)
		}
		peer = peerOf(t, ctx, env, remoteURL, "ws-p")
		if _, err := peer.pushMutation(ctx, origin, "master", false, false); err != nil {
			t.Fatalf("the peer's push = %v", err)
		}
		if err := st.SyncFetch(ctx, origin); err != nil {
			t.Fatal(err)
		}
		return st, peer, before
	}
	moveBack := func(t *testing.T, peer *Store, head string) {
		if _, err := peer.db.ExecContext(ctx, `CALL DOLT_BRANCH('back', ?)`, head); err != nil {
			t.Fatal(err)
		}
		if _, err := peer.db.ExecContext(ctx, `CALL DOLT_PUSH('--force', 'origin', 'back:master')`); err != nil {
			t.Fatalf("moving origin back to %s = %v", head, err)
		}
	}
	refused := func(t *testing.T, err error, want pushRefusal) {
		var refusal pushRefusedError
		if !errors.As(err, &refusal) || refusal.refusal != want {
			t.Fatalf("the plain push = %v, want refused: %s", err, want)
		}
	}

	t.Run("a contract applied outside the gate", func(t *testing.T) {
		t.Parallel()
		env := probeEnv(probeSet(t, "", probeContractUp, false), waited(t))
		st, peer, seeded := setUp(t, env, func(root string) *Store {
			openAs(t, ctx, env, root, "ws-a")
			return syncAs(t, ctx, env, root, "ws-a")
		})
		moveBack(t, peer, seeded)
		if err := applyContracts(ctx, st, p.contract); err != nil {
			t.Fatal(err)
		}
		_, err := st.pushMutation(ctx, origin, "master", false, false)
		refused(t, err, refusedBehind)
		if _, level := remoteAt(t, ctx, st, "origin"); level != 0 {
			t.Fatalf("origin's contract level = %d, want 0: nothing raised it through the gate", level)
		}
	})

	t.Run("a contract step-back with no hold", func(t *testing.T) {
		t.Parallel()
		env := probeEnv(probeSet(t, "", probeContractUp, false), waited(t))
		st, peer, raised := setUp(t, env, func(root string) *Store { return raiseOn(t, ctx, env, root) })
		moveBack(t, peer, raised)
		if reverted, err := st.revertContractsAbove(ctx, 0); err != nil || reverted != 1 {
			t.Fatalf("revertContractsAbove(0) = %d, %v, want the contract stepped back", reverted, err)
		}
		if err := st.commitWorkingSet(ctx, "step the contract back, unheld"); err != nil {
			t.Fatal(err)
		}
		_, err := st.pushMutation(ctx, origin, "master", false, false)
		refused(t, err, refusedBehind)
		if _, level := remoteAt(t, ctx, st, "origin"); level != p.contract {
			t.Fatalf("origin's contract level = %d, want %d kept: nothing held the step-back", level, p.contract)
		}
	})

	t.Run("a head that holds the remote head it judged", func(t *testing.T) {
		t.Parallel()
		env := probeEnv(probeSet(t, "", probeContractUp, false), waited(t))
		st, peer, seeded := setUp(t, env, func(root string) *Store {
			openAs(t, ctx, env, root, "ws-a")
			return syncAs(t, ctx, env, root, "ws-a")
		})
		if err := st.SyncResetToRemoteHead(ctx, origin, "master"); err != nil {
			t.Fatal(err)
		}
		moveBack(t, peer, seeded)
		_, err := st.pushMutation(ctx, origin, "master", false, false)
		refused(t, err, refusedLeaseStale)
		// The peer reads origin, so this checkout's tracking ref stays stale.
		if err := peer.SyncFetch(ctx, origin); err != nil {
			t.Fatal(err)
		}
		if head, _, err := peer.trackingHeadHash(ctx, origin, "master"); err != nil || head != seeded {
			t.Fatalf("origin's head = %s (%v), want %s kept: the push judged another head", head, err, seeded)
		}
		head := headCommit(t, ctx, st)
		pushed, err := st.SyncPushFromClone(ctx, ctx, origin, "master", unfiredBound(t), false, false)
		if err != nil || pushed.Head != head || pushed.Superseded != nil {
			t.Fatalf("the mirror's push over the tracking ref the remote moved past = %+v, %v; want it landed at %s", pushed, err, head)
		}
		if err := st.SyncFetch(ctx, origin); err != nil {
			t.Fatal(err)
		}
		if remoteHead, _, err := st.trackingHeadHash(ctx, origin, "master"); err != nil || remoteHead != head {
			t.Fatalf("origin's head = %s (%v), want the pushed %s", remoteHead, err, head)
		}
	})
}

// A checkout behind a forward schema raise is refused as behind, never as
// lowering the remote: its head does not hold the raised head, so the
// fast-forward refusal, which a fetch and follow take, comes before any
// verdict on what it sends.
func TestAPushBehindASchemaRaiseIsRefusedAsBehind(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	origin := remoteName(t, "origin")
	remoteURL := "file://" + filepath.Join(t.TempDir(), "remote")
	root := migratedDoltDir(t)
	seedReconcileRemote(t, ctx, root, remoteURL)
	openAs(t, ctx, testEnv(), root, "ws-a")
	st := syncAs(t, ctx, testEnv(), root, "ws-a")
	peer := peerOf(t, ctx, probeEnv(probeSet(t, "", probeContractUp, false), waited(t)), remoteURL, "ws-p")
	if _, err := peer.pushMutation(ctx, origin, "master", false, false); err != nil {
		t.Fatalf("the peer's raise = %v", err)
	}
	if err := st.SyncFetch(ctx, origin); err != nil {
		t.Fatal(err)
	}
	_, err := st.pushMutation(ctx, origin, "master", false, false)
	var refusal pushRefusedError
	if !errors.As(err, &refusal) || refusal.refusal != refusedBehind {
		t.Fatalf("the push behind the raise = %v, want it refused as behind", err)
	}
}

// A contract that does not apply is held on every push, naming why, and
// neither the remote nor this store takes it; the push sends as usual. It is
// judged by what it did, so a column added after a comment holding an
// apostrophe, which a reader of its text would take for an open quote, is
// caught, and so is a constraint the store's data refuses.
func TestAContractThatDoesNotApplyIsHeldAndNeverSent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p := probeVersions()
	for _, tc := range []struct {
		name, expandExtra, contractUp, want string
	}{
		{"adds a column", "", `-- +goose StatementBegin
ALTER TABLE contract_probe ADD CONSTRAINT contract_probe_v_set CHECK (
  v IS NOT NULL -- a probe row can't lack v
);
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE contract_probe ADD COLUMN w INT;
-- +goose StatementEnd`, "adds contract_probe.w"},
		{"refuses the data", `-- +goose StatementBegin
INSERT INTO contract_probe VALUES (1, NULL);
-- +goose StatementEnd`, `-- +goose StatementBegin
ALTER TABLE contract_probe ADD CONSTRAINT contract_probe_v_set CHECK (v IS NOT NULL);
-- +goose StatementEnd`, "does not apply"},
	} {
		env := probeEnv(probeSet(t, tc.expandExtra, tc.contractUp, false), waited(t))
		root := contractRemote(t, ctx)
		openAs(t, ctx, env, root, "ws-a")
		st := syncAs(t, ctx, env, root, "ws-a")
		syncPush(t, ctx, st)
		if _, err := st.SyncForgetWriter(ctx, remoteName(t, "origin"), "master", templateWorkspace); err != nil {
			t.Fatal(err)
		}
		result := syncPush(t, ctx, st)
		if result.Contract.Outcome != storage.ContractHeld || !holds(result.Contract, storage.ContractApplyFailed) || !strings.Contains(result.Contract.Holds[0].Reason, tc.want) {
			t.Errorf("%s: the push = %+v, want held as not applying, naming %q", tc.name, result.Contract, tc.want)
		}
		if level, err := st.contractLevel(ctx); err != nil || level != 0 {
			t.Errorf("%s: this store holds contract level %d (%v), want 0", tc.name, level, err)
		}
		if schema, level := remoteAt(t, ctx, st, "origin"); schema != p.expand || level != 0 {
			t.Errorf("%s: origin is at schema %d, contract level %d; want %d, 0", tc.name, schema, level, p.expand)
		}
	}
}

// A forced push runs no gate and says so; a lit that is no release holds the
// contract before it reads the remote.
func TestAForcedPushSkipsTheGateAndANonReleaseHoldsIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	set := probeSet(t, "", probeContractUp, false)
	env := probeEnv(set, waited(t))
	root := contractRemote(t, ctx)
	openAs(t, ctx, env, root, "ws-a")
	st := syncAs(t, ctx, env, root, "ws-a")
	plan, err := st.planContract(ctx, remoteName(t, "origin"), "master", true)
	if err != nil || plan.reported().Outcome != storage.ContractSkipped {
		t.Fatalf("a forced push's plan = %+v, %v; want skipped", plan, err)
	}
	devEnv := envWith(func(p *suiteenv.FactParts) {
		p.ReleasedSchema = ceilingAt(set.Registry().MaxVersion())
		p.RaisePolicy = version.RaisePolicy{Release: false}
		p.Releases = waited(t)
	}).WithMigrations(set)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	dev := syncAs(t, ctx, devEnv, root, "ws-a")
	plan, err = dev.planContract(ctx, remoteName(t, "origin"), "master", false)
	if err != nil || plan.kind != planHeld || !holds(plan.reported(), storage.ContractNotRelease) {
		t.Fatalf("a non-release lit's plan = %+v, %v; want held as no release, before any fetch", plan, err)
	}
}

// peerOf is a second checkout of the remote at remoteURL, as workspace under
// env: a store of its own that took the remote's head, migrated and recorded
// its writer, closed with the test.
func peerOf(t *testing.T, ctx context.Context, env environ.Env, remoteURL, workspace string) *Store {
	t.Helper()
	origin := remoteName(t, "origin")
	root := migratedDoltDir(t)
	adopt := syncAs(t, ctx, env, root, workspace)
	if err := adopt.SyncAddRemote(ctx, origin, remoteURL); err != nil {
		t.Fatal(err)
	}
	if err := adopt.SyncFetch(ctx, origin); err != nil {
		t.Fatal(err)
	}
	if err := adopt.SyncResetToRemoteHead(ctx, origin, "master"); err != nil {
		t.Fatal(err)
	}
	if err := adopt.Close(); err != nil {
		t.Fatal(err)
	}
	openAs(t, ctx, env, root, workspace)
	return syncAs(t, ctx, env, root, workspace)
}

// A downgrade plans against the remote head as it stands under its commit
// lock, the lock a fetch moves the tracking ref under. Here a peer's raise
// reaches this checkout's tracking ref after the undo was asked for and
// before it reads the remote, so the undo holds the contract off rather than
// holding the forward schema at the remote's old level. The fetch runs where
// the downgrade first commits under the lock.
func TestADowngradePlansAgainstTheRemoteHeadAsItStandsUnderItsLock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p := probeVersions()
	env := probeEnv(probeSet(t, "", probeContractUp, false), waited(t))
	remoteURL := "file://" + filepath.Join(t.TempDir(), "remote")
	root := migratedDoltDir(t)
	seedReconcileRemote(t, ctx, root, remoteURL)
	peer := peerOf(t, ctx, env, remoteURL, "ws-p")
	raiseOn(t, ctx, env, root)
	fired := false
	peer.commitWorkingSetHookForTest = func() error {
		if fired {
			return nil
		}
		fired = true
		_, err := peer.db.ExecContext(ctx, `CALL DOLT_FETCH('origin')`)
		return err
	}
	_, err := peer.DowngradeAndHold(ctx, remoteName(t, "origin"), "master", p.contract-1)
	peer.commitWorkingSetHookForTest = nil
	if !fired || err != nil {
		t.Fatalf("the undo = %v (fetch under its lock ran: %t)", err, fired)
	}
	hold, err := peer.contractHoldAt(ctx, headCommit(t, ctx, peer))
	if err != nil || !hold.present || hold.version != p.contract-1 {
		t.Fatalf("the undo's head holds contract hold %+v (%v), want the remote's contract held off at v%d", hold, err, p.contract-1)
	}
}

// A checkout whose last fetch predates another's raise plans the contract,
// and its fresh fetch finds the remote already took it: it reports the
// contract taken, its push is refused only as behind, never as a step-back,
// and once it pulls it holds the contract and pushes.
func TestAGateThatFindsTheRemoteAlreadyRaisedReportsItTaken(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p := probeVersions()
	env := probeEnv(probeSet(t, "", probeContractUp, false), waited(t))
	remoteURL := "file://" + filepath.Join(t.TempDir(), "remote")
	root := migratedDoltDir(t)
	seedReconcileRemote(t, ctx, root, remoteURL)
	peer := peerOf(t, ctx, env, remoteURL, "ws-p")
	raiseOn(t, ctx, env, root)
	origin := remoteName(t, "origin")
	taken, err := peer.SyncCompactAndPush(ctx, ctx, origin, "master", unfiredBound(t), false, false)
	var refused *ContractSendRefusedError
	if taken.Contract.Outcome != storage.ContractTaken || taken.Contract.Schema != p.contract || errors.As(err, &refused) {
		t.Fatalf("the late checkout's push = %+v, %v; want contract v%d taken and the push refused only as behind", taken.Contract, err, p.contract)
	}
	if _, err := peer.SyncPull(ctx, origin, "master"); err != nil {
		t.Fatalf("the late checkout's pull = %v", err)
	}
	if _, err := peer.SyncCompactAndPush(ctx, ctx, origin, "master", unfiredBound(t), false, false); err != nil {
		t.Fatalf("the late checkout's push after its pull = %v", err)
	}
	if level, err := peer.contractLevel(ctx); err != nil || level != p.contract {
		t.Fatalf("the late checkout holds contract level %d (%v), want %d", level, err, p.contract)
	}
}

// A push that lands on the remote after the gate judged its head beats the
// gate's lease: the gate loses the race, the remote keeps the head the other
// push sent, no contract reaches it, and the push after the gate is refused
// as behind, as any push a peer beat is.
func TestAGateWhoseHeadMovedLosesTheRaceAndRaisesNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	set := probeSet(t, "", probeContractUp, false)
	env := probeEnv(set, waited(t))
	devEnv := envWith(func(p *suiteenv.FactParts) {
		p.ReleasedSchema = ceilingAt(set.Registry().MaxVersion())
		p.RaisePolicy = version.RaisePolicy{Release: false}
		p.Releases = waited(t)
	}).WithMigrations(set)
	remoteURL := "file://" + filepath.Join(t.TempDir(), "remote")
	root := migratedDoltDir(t)
	seedReconcileRemote(t, ctx, root, remoteURL)
	openAs(t, ctx, env, root, "ws-a")
	st := syncAs(t, ctx, env, root, "ws-a")
	origin := remoteName(t, "origin")
	syncPush(t, ctx, st)
	if _, err := st.SyncForgetWriter(ctx, origin, "master", templateWorkspace); err != nil {
		t.Fatalf("SyncForgetWriter(%s) = %v", templateWorkspace, err)
	}
	peer := peerOf(t, ctx, devEnv, remoteURL, "ws-p")
	fired := false
	st.commitWorkingSetHookForTest = func() error {
		if fired {
			return nil
		}
		fired = true
		_, err := peer.SyncCompactAndPush(ctx, ctx, origin, "master", unfiredBound(t), false, false)
		return err
	}
	lost, err := st.SyncCompactAndPush(ctx, ctx, origin, "master", unfiredBound(t), false, false)
	st.commitWorkingSetHookForTest = nil
	if !fired || err == nil || lost.Contract.Outcome != storage.ContractRaceLost {
		t.Fatalf("the gate's push after another landed = %+v, %v; want the race lost and the push refused as behind", lost.Contract, err)
	}
	if _, level := remoteAt(t, ctx, st, "origin"); level != 0 {
		t.Fatalf("origin's contract level = %d, want 0: a lost race raises nothing", level)
	}
}

// preRaise is root's origin and ws-a's sync store one push short of the
// raise under env: the template's writer, whose lit predates the expand, is
// forgotten, so the next push meets an open gate.
func preRaise(t *testing.T, ctx context.Context, env environ.Env, root string) *Store {
	t.Helper()
	openAs(t, ctx, env, root, "ws-a")
	st := syncAs(t, ctx, env, root, "ws-a")
	syncPush(t, ctx, st)
	if _, err := st.SyncForgetWriter(ctx, remoteName(t, "origin"), "master", templateWorkspace); err != nil {
		t.Fatalf("SyncForgetWriter(%s) = %v", templateWorkspace, err)
	}
	return st
}

// The gate never contracts a head its owner holds back, nor one below the
// contract's expand: the remote downgrade's own push holds the contract.
func TestTheGateHoldsAHeldSchemaAndOneBelowTheExpand(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p := probeVersions()
	env := probeEnv(probeSet(t, "", probeContractUp, true), waited(t))
	origin := remoteName(t, "origin")
	for _, tc := range []struct {
		name   string
		target int64
		kind   storage.ContractHoldKind
	}{
		{"held at the expand", p.expand, storage.ContractSchemaHeld},
		{"held below the expand", p.expand - 1, storage.ContractRemoteNotReady},
	} {
		st := preRaise(t, ctx, env, contractRemote(t, ctx))
		if _, err := st.DowngradeAndHold(ctx, origin, "master", tc.target); err != nil {
			t.Fatalf("%s: DowngradeAndHold(%d) = %v", tc.name, tc.target, err)
		}
		pushed := syncPush(t, ctx, st)
		if pushed.Contract.Outcome != storage.ContractHeld || !holds(pushed.Contract, tc.kind) {
			t.Errorf("%s: the held head's push = %+v, want held as %s", tc.name, pushed.Contract, tc.kind)
		}
		if _, level := remoteAt(t, ctx, st, "origin"); level != 0 {
			t.Errorf("%s: origin's contract level = %d, want 0", tc.name, level)
		}
	}
}

// A raise whose push ran and whose answer was lost is announced as one that
// may have raised the remote, beside the push's failure.
func TestARaiseWhoseAnswerIsLostIsAnnouncedAsPossiblyTaken(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p := probeVersions()
	env := probeEnv(probeSet(t, "", probeContractUp, false), waited(t))
	remoteDir := filepath.Join(t.TempDir(), "remote")
	root := migratedDoltDir(t)
	seedReconcileRemote(t, ctx, root, "file://"+remoteDir)
	st := preRaise(t, ctx, env, root)
	fired := false
	st.commitWorkingSetHookForTest = func() error {
		if fired {
			return nil
		}
		fired = true
		return os.Rename(remoteDir, remoteDir+".gone")
	}
	lost, err := st.SyncCompactAndPush(ctx, ctx, remoteName(t, "origin"), "master", unfiredBound(t), false, false)
	st.commitWorkingSetHookForTest = nil
	if !fired || err == nil || lost.Contract.Outcome != storage.ContractRaiseUnsettled || lost.Contract.Schema != p.contract {
		t.Fatalf("the raise whose push failed = %+v, %v; want contract v%d possibly raised beside the failure", lost.Contract, err, p.contract)
	}
}

// A raise the remote took, whose answer came back as online-GC contention, is
// still announced as possibly raised: the gate is not run again, since a
// fresh judgment over the stale tracking ref would report the remote taken
// or the race lost, and drop the lockout and its undo.
func TestARaiseWhoseAnswerIsLostToContentionIsAnnouncedAsPossiblyTaken(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p := probeVersions()
	env := probeEnv(probeSet(t, "", probeContractUp, false), waited(t))
	base := t.TempDir()
	remoteDir := filepath.Join(base, "remote")
	root := migratedDoltDir(t)
	seedReconcileRemote(t, ctx, root, "file://"+remoteDir)
	st := preRaise(t, ctx, env, root)
	// A copy of the remote keeps the head before the raise, where the failed
	// write of the tracking ref leaves origin's.
	staleDir := filepath.Join(base, "stale")
	if err := os.CopyFS(staleDir, os.DirFS(remoteDir)); err != nil {
		t.Fatal(err)
	}
	stale := remoteName(t, "stale")
	if err := st.SyncAddRemote(ctx, stale, "file://"+staleDir); err != nil {
		t.Fatal(err)
	}
	fired := loseTheNextPushAnswer(t, ctx, st, stale)
	lost, err := st.SyncCompactAndPush(ctx, ctx, remoteName(t, "origin"), "master", unfiredBound(t), false, false)
	if !*fired || err == nil || lost.Contract.Outcome != storage.ContractRaiseUnsettled || lost.Contract.Schema != p.contract {
		t.Fatalf("the raise whose answer was lost = %+v, %v; want contract v%d possibly raised beside the failure", lost.Contract, err, p.contract)
	}
	if _, level := remoteAt(t, ctx, st, "origin"); level != p.contract {
		t.Fatalf("origin's contract level = %d, want %d: the remote took the push whose answer was lost", level, p.contract)
	}
}

// A contract hold that is no schema version refuses every push, so the lift
// clears it whatever it holds and says what it cleared.
func TestTheLiftClearsAMalformedContractHold(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, st := raisedRemote(t, ctx, probeEnv(probeSet(t, "", probeContractUp, false), waited(t)))
	if err := st.setMetaRows(ctx, nil, []metaRow{{key: contractHoldKey, value: "x"}}); err != nil {
		t.Fatal(err)
	}
	if err := st.commitWorkingSet(ctx, "a contract hold that is no schema version"); err != nil {
		t.Fatal(err)
	}
	lifted, err := st.LiftSchemaHold(ctx)
	if err != nil || len(lifted.Malformed) != 1 || !strings.Contains(lifted.Malformed[0], contractHoldKey) {
		t.Fatalf("LiftSchemaHold over a malformed contract hold = %+v, %v; want it cleared and named", lifted, err)
	}
	if held, err := st.readContractHold(ctx); err != nil || held.present {
		t.Fatalf("after the lift the contract hold reads %+v (%v), want none", held, err)
	}
}

// forget-writer refuses this checkout's own row and a row the remote holds
// none of.
func TestForgetWriterRefusesItsOwnRowAndAnAbsentOne(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	env := probeEnv(probeSet(t, "", probeContractUp, false), waited(t))
	root := contractRemote(t, ctx)
	openAs(t, ctx, env, root, "ws-a")
	st := syncAs(t, ctx, env, root, "ws-a")
	syncPush(t, ctx, st)
	for _, writer := range []string{"ws-a", "never-wrote"} {
		if _, err := st.SyncForgetWriter(ctx, remoteName(t, "origin"), "master", writer); err == nil {
			t.Errorf("SyncForgetWriter(%s) succeeded, want refused", writer)
		}
	}
}

// Only the store writes the minimum writer schema: a forward migration whose SQL writes
// it fails its step, naming it, rather than have the next contract step
// overwrite the value it meant unseen.
func TestAMigrationThatWritesTheMinimumWriterSchemaFailsItsStep(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	env := probeEnv(probeSet(t, `-- +goose StatementBegin
INSERT INTO meta (meta_key, meta_value) VALUES ('min_writer_schema', '3');
-- +goose StatementEnd`, "", false), version.History{})
	st, err := Open(ctx, env, testStderr(), migratedDoltDir(t), "ws-a")
	if err == nil {
		_ = st.Close()
		t.Fatal("an open through a migration that writes min_writer_schema succeeded")
	}
	if !strings.Contains(err.Error(), "only the store writes it") {
		t.Fatalf("the open's error = %v, want it to name the minimum writer schema", err)
	}
}

// contractsCommute applies every contract set carries to a store at the top
// of its forward chain, undoes it and applies it again (undoAndRedo), and
// applies it to one that stops at each contract's own number before the
// forward chain above it is applied over it: what CI runs on the shipped set,
// so a contract that changes a column, one whose undo fails or leaves it
// behind, or one a later forward migration conflicts with, fails before it
// ships.
func contractsCommute(t *testing.T, set migrations.Set) error {
	t.Helper()
	ctx := context.Background()
	top := set.Registry().MaxVersion()
	full := envWith(func(p *suiteenv.FactParts) { p.ReleasedSchema = ceilingAt(top) }).WithMigrations(set)
	for _, c := range set.Contracts() {
		atTop := migratedDoltDir(t)
		st, err := Open(ctx, full, testStderr(), atTop, "ws-a")
		if err != nil {
			return err
		}
		err = applyContracts(ctx, st, c.Version)
		if err == nil {
			err = undoAndRedo(ctx, st, c)
		}
		_ = st.Close()
		if err != nil {
			return fmt.Errorf("contract v%d over the forward chain's top: %w", c.Version, err)
		}
		// The store a release cut at c would leave: the forward chain below c
		// and the contracts through it, before any later forward migration.
		own := setThrough(t, set, c.Version)
		atItsOwn := migratedDoltDir(t)
		ownEnv := envWith(func(p *suiteenv.FactParts) { p.ReleasedSchema = ceilingAt(own.Registry().MaxVersion()) }).WithMigrations(own)
		st, err = Open(ctx, ownEnv, testStderr(), atItsOwn, "ws-a")
		if err != nil {
			return err
		}
		err = applyContracts(ctx, st, c.Version)
		_ = st.Close()
		if err != nil {
			return fmt.Errorf("contract v%d at its own number: %w", c.Version, err)
		}
		st, err = Open(ctx, full, testStderr(), atItsOwn, "ws-a")
		if err != nil {
			return fmt.Errorf("the forward chain above contract v%d over it: %w", c.Version, err)
		}
		_ = st.Close()
	}
	return nil
}

// undoAndRedo runs c's Down on st, which holds c at its top, as the undo a
// raise prints runs it, then applies c again: the Down must leave every
// column as it found it and the store one contract lower, and it must remove
// what the Up made, or the Up fails the second time.
func undoAndRedo(ctx context.Context, st *Store, c migrations.Contract) error {
	return st.withCommitLock(ctx, func(ctx context.Context) error {
		before, err := st.columnShape(ctx)
		if err != nil {
			return err
		}
		if reverted, err := st.revertContractsAbove(ctx, c.Version-1); err != nil || reverted != 1 {
			return fmt.Errorf("its undo reverted %d contract(s): %v", reverted, err)
		}
		after, err := st.columnShape(ctx)
		if err != nil {
			return err
		}
		if changed := columnChanges(before, after); len(changed) > 0 {
			return fmt.Errorf("its undo changes columns (%s)", strings.Join(changed, "; "))
		}
		if err := st.applyContract(ctx, c); err != nil {
			return fmt.Errorf("it does not apply again after its undo: %w", err)
		}
		return st.commitWorkingSet(ctx, fmt.Sprintf("contract: undo and redo v%d", c.Version))
	})
}

// replacing is set with the file name holding data.
func replacing(t *testing.T, set migrations.Set, name string, data string) migrations.Set {
	t.Helper()
	fsys := fstest.MapFS{name: &fstest.MapFile{Data: []byte(data)}}
	for _, m := range set.Registry().Files() {
		if m.Name == name {
			continue
		}
		file, err := set.ReadFile(m.Name)
		if err != nil {
			t.Fatal(err)
		}
		fsys[m.Name] = &fstest.MapFile{Data: file}
	}
	replaced, err := migrations.NewSet(fsys)
	if err != nil {
		t.Fatalf("NewSet(replacing %s) = %v", name, err)
	}
	return replaced
}

// setThrough is set's files below through, and through itself.
func setThrough(t *testing.T, set migrations.Set, through int64) migrations.Set {
	t.Helper()
	fsys := fstest.MapFS{}
	for _, m := range set.Registry().Files() {
		if m.Version > through {
			continue
		}
		data, err := set.ReadFile(m.Name)
		if err != nil {
			t.Fatal(err)
		}
		fsys[m.Name] = &fstest.MapFile{Data: data}
	}
	sub, err := migrations.NewSet(fsys)
	if err != nil {
		t.Fatalf("NewSet(through %d) = %v", through, err)
	}
	return sub
}

// applyContracts applies every contract of st's set through through, and
// commits them.
func applyContracts(ctx context.Context, st *Store, through int64) error {
	return st.withCommitLock(ctx, func(ctx context.Context) error {
		for {
			level, err := st.contractLevel(ctx)
			if err != nil {
				return err
			}
			c, pending := st.env.Migrations().PendingAbove(level)
			if !pending || c.Version > through {
				return st.commitWorkingSet(ctx, fmt.Sprintf("contract: through %d", through))
			}
			if err := st.applyContract(ctx, c); err != nil {
				return err
			}
		}
	})
}

// Every shipped contract changes no column, undoes cleanly and commutes with
// the forward chain; the check catches a contract that does not.
func TestEveryShippedContractChangesNoColumnAndCommutes(t *testing.T) {
	t.Parallel()
	if err := contractsCommute(t, migrations.Shipped()); err != nil {
		t.Fatal(err)
	}
	if err := contractsCommute(t, probeSet(t, "", probeContractUp, true)); err != nil {
		t.Fatalf("a contract that changes no column fails the check: %v", err)
	}
	bad := probeSet(t, "", `-- +goose StatementBegin
ALTER TABLE contract_probe ADD `+"`w`"+` INT;
-- +goose StatementEnd`, true)
	if err := contractsCommute(t, bad); err == nil || !strings.Contains(err.Error(), "adds contract_probe.w") {
		t.Fatalf("the check on a contract that adds a column = %v, want it caught", err)
	}
	p := probeVersions()
	name := fmt.Sprintf("%05d_contract_probe.sql", p.contract)
	undoesNothing := replacing(t, probeSet(t, "", probeContractUp, true), name, fmt.Sprintf(`-- lit:contract expand=%d
-- +goose Up
%s
-- +goose Down
-- +goose StatementBegin
SELECT 1;
-- +goose StatementEnd
`, p.expand, probeContractUp))
	if err := contractsCommute(t, undoesNothing); err == nil || !strings.Contains(err.Error(), "does not apply again after its undo") {
		t.Fatalf("the check on a contract whose undo leaves it behind = %v, want it caught", err)
	}
}
