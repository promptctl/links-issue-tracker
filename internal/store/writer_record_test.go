package store

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/environ"
	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/suiteenv"
)

// envWithLit is testEnv with its run's lit version at lit: the version a
// write open records in the writer record.
func envWithLit(lit string) environ.Env {
	return envWith(func(p *suiteenv.FactParts) { p.Lit = lit })
}

// writerEntryAt is writer's entry in the record at commit as of now, and
// whether the record holds one for it.
func writerEntryAt(t *testing.T, ctx context.Context, st *Store, commit, writer string, now time.Time) (writerEntry, bool) {
	t.Helper()
	record, err := st.writerRecordAt(ctx, commit, now)
	if err != nil {
		t.Fatalf("writerRecordAt(%s) = %v", commit, err)
	}
	var found []writerEntry
	for _, entry := range record.entries {
		if entry.writer == writer {
			found = append(found, entry)
		}
	}
	if len(found) > 1 {
		t.Fatalf("the record at %s holds %d entries for %s, want one: %+v", commit, len(found), writer, found)
	}
	if len(found) == 0 {
		return writerEntry{}, false
	}
	return found[0], true
}

// today is now's UTC date, the day a write records as seen.
func today(now time.Time) time.Time {
	y, m, d := now.UTC().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// A write open records its checkout as a writer: the lit it runs, the highest
// schema that lit carries, and today. Opening again with the same lit on the
// same day writes nothing; opening with another lit replaces the checkout's
// one entry.
func TestAWriteOpenRecordsItsCheckout(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := migratedDoltDir(t)
	open := func(lit string) (recorded storage.WriterRecordOutcome, head string, entry writerEntry) {
		t.Helper()
		st, err := Open(ctx, envWithLit(lit), testStderr(), root, "ws-a")
		if err != nil {
			t.Fatalf("Open(lit %s) = %v", lit, err)
		}
		defer func() {
			if err := st.Close(); err != nil {
				t.Errorf("Close = %v", err)
			}
		}()
		head = headCommit(t, ctx, st)
		entry, ok := writerEntryAt(t, ctx, st, head, "ws-a", time.Now())
		if !ok {
			t.Fatalf("after Open(lit %s) the record at HEAD holds no entry for ws-a", lit)
		}
		return st.Migrated().WriterRecord, head, entry
	}

	recorded, first, entry := open("0.30.0")
	want := writerEntry{writer: "ws-a", litVersion: "0.30.0", schemaMax: registryMax(t), followsContracts: true, seen: today(time.Now())}
	if recorded != storage.WriterRecordWritten || entry != want {
		t.Fatalf("first open: %v, entry %+v; want written, entry %+v", recorded, entry, want)
	}
	if recorded, again, _ := open("0.30.0"); recorded != storage.WriterRecordCurrent || again != first {
		t.Fatalf("reopen with the same lit: %v, head %s; want current, head %s", recorded, again, first)
	}
	recorded, _, entry = open("0.31.0")
	want.litVersion = "0.31.0"
	if recorded != storage.WriterRecordWritten || entry != want {
		t.Fatalf("open with a newer lit: %v, entry %+v; want written, entry %+v", recorded, entry, want)
	}
}

// A write open versions writes standing in the working set in a commit of
// their own before it records, so the record's commit holds this checkout's
// entry and nothing another process wrote.
func TestAWriteOpenRecordsApartFromStandingWrites(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := migratedDoltDir(t)
	st, err := Open(ctx, envWithLit("0.30.0"), testStderr(), root, "ws-a")
	if err != nil {
		t.Fatalf("Open = %v", err)
	}
	if err := st.setMeta(ctx, nil, "stranded", "left by a failed commit"); err != nil {
		t.Fatalf("setMeta = %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close = %v", err)
	}
	st, err = Open(ctx, envWithLit("0.31.0"), testStderr(), root, "ws-a")
	if err != nil {
		t.Fatalf("reopen = %v", err)
	}
	defer func() { _ = st.Close() }()
	if got := st.Migrated().WriterRecord; got != storage.WriterRecordWritten {
		t.Fatalf("reopen with a newer lit recorded %v, want written", got)
	}
	want := []string{"writer record: ws-a writes with lit 0.31.0", standingWritesCommitMessage}
	if got := commitMessages(t, ctx, st)[:2]; !slices.Equal(got, want) {
		t.Fatalf("the reopen's commits = %q, want %q", got, want)
	}
	var stranded int
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM dolt_diff_meta WHERE to_commit = HASHOF('HEAD') AND to_meta_key = 'stranded'`).Scan(&stranded); err != nil {
		t.Fatalf("read the record commit's diff = %v", err)
	}
	if stranded != 0 {
		t.Fatal("the record's commit carries the standing write, want it in the commit before")
	}
}

// A write sets its checkout's row unless the row already says what the write
// would: the same lit and schema, dated less than a week before today. An
// entry a week old, one naming another lit or schema, one dated after today
// (its writer's clock ran ahead), a row that is not an entry, and no row at
// all are each written over with today's entry, the row that is not an entry
// as replaced.
func TestAWriteRecordsUnlessItsEntryIsCurrent(t *testing.T) {
	t.Parallel()
	stamp := writerStamp{writer: "ws-a", lit: "0.30.0", schemaMax: 12, followsContracts: true, now: time.Date(2026, 12, 5, 23, 59, 0, 0, time.UTC)}
	rows := []metaRow{{key: "writer:ws-a", value: `{"lit_version":"0.30.0","schema_max":12,"follows_contracts":true,"seen":"2026-12-05"}`}}
	written := writerWrite{rows: rows, outcome: storage.WriterRecordWritten}
	current := writerWrite{outcome: storage.WriterRecordCurrent}
	held := func(value string) heldMeta { return heldMeta{value: value, found: true} }
	for _, tc := range []struct {
		name string
		held heldMeta
		want writerWrite
	}{
		{"today's entry", held(`{"lit_version":"0.30.0","schema_max":12,"follows_contracts":true,"seen":"2026-12-05"}`), current},
		{"an entry 6 days old", held(`{"lit_version":"0.30.0","schema_max":12,"follows_contracts":true,"seen":"2026-11-29"}`), current},
		{"an entry 7 days old", held(`{"lit_version":"0.30.0","schema_max":12,"follows_contracts":true,"seen":"2026-11-28"}`), written},
		{"an entry naming another lit", held(`{"lit_version":"0.29.0","schema_max":12,"follows_contracts":true,"seen":"2026-12-05"}`), written},
		{"an entry naming another schema", held(`{"lit_version":"0.30.0","schema_max":11,"follows_contracts":true,"seen":"2026-12-05"}`), written},
		{"an entry dated tomorrow", held(`{"lit_version":"0.30.0","schema_max":12,"follows_contracts":true,"seen":"2026-12-06"}`), written},
		{"today's entry from a lit that predates contracts", held(`{"lit_version":"0.30.0","schema_max":12,"seen":"2026-12-05"}`), written},
		{"a row that is not an entry", held(`not json`), writerWrite{rows: rows, outcome: storage.WriterRecordReplaced}},
		{"no row", heldMeta{}, written},
	} {
		got, err := stamp.over(tc.held)
		if err != nil || !slices.Equal(got.rows, tc.want.rows) || got.outcome != tc.want.outcome {
			t.Errorf("over %s = %+v, %v; want %+v", tc.name, got, err, tc.want)
		}
	}
}

// Two checkouts writing one remote each keep their own entry on the remote's
// head, each naming the lit that checkout last wrote with.
func TestEveryCheckoutKeepsItsOwnEntryOnTheRemote(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base := t.TempDir()
	producer, consumer := migratedDoltDir(t), migratedDoltDir(t)
	remoteURL := "file://" + filepath.Join(base, "remote")
	origin := remoteName(t, "origin")

	seedReconcileRemote(t, ctx, producer, remoteURL)
	adoptRemote(t, ctx, consumer, remoteURL)
	writer, err := Open(ctx, envWithLit("0.31.0"), testStderr(), consumer, "ws-b")
	if err != nil {
		t.Fatalf("Open(consumer) = %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("Close(consumer) = %v", err)
	}
	st := openSyncOrFatal(t, ctx, consumer)
	defer func() { _ = st.Close() }()
	if _, err := st.SyncPush(ctx, origin, "master", false, false); err != nil {
		t.Fatalf("SyncPush(consumer) = %v", err)
	}
	if err := st.SyncFetch(ctx, origin); err != nil {
		t.Fatalf("SyncFetch = %v", err)
	}
	remoteHead, synced, err := st.trackingHeadHash(ctx, origin, "master")
	if err != nil || !synced {
		t.Fatalf("trackingHeadHash = %q, %v, %v", remoteHead, synced, err)
	}
	now := time.Now()
	if entry, ok := writerEntryAt(t, ctx, st, remoteHead, templateWorkspace, now); !ok || entry.litVersion != "suite" {
		t.Errorf("the remote's entry for the producer = %+v (held %v), want lit suite", entry, ok)
	}
	if entry, ok := writerEntryAt(t, ctx, st, remoteHead, "ws-b", now); !ok || entry.litVersion != "0.31.0" {
		t.Errorf("the remote's entry for the consumer = %+v (held %v), want lit 0.31.0", entry, ok)
	}
}

// A checkout whose push has to reconcile, because another checkout pushed
// first, still carries its entry to the remote: the reconcile's replay keeps
// only backlog content, and the head it settles on is this checkout's to push.
func TestAReconciledPushCarriesItsCheckoutsEntry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	producer, consumer := migratedDoltDir(t), migratedDoltDir(t)
	remoteURL := "file://" + filepath.Join(t.TempDir(), "remote")
	origin := remoteName(t, "origin")
	env := envWithLit("0.31.0")

	epic := seedReconcileRemote(t, ctx, producer, remoteURL)
	adoptRemote(t, ctx, consumer, remoteURL)
	for _, side := range []struct{ root, workspace string }{{consumer, "ws-b"}, {producer, templateWorkspace}} {
		st, err := Open(ctx, env, testStderr(), side.root, side.workspace)
		if err != nil {
			t.Fatalf("Open(%s) = %v", side.workspace, err)
		}
		if _, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("by " + side.workspace), Lane: storage.SharedLane, Topic: "topic", IssueType: "task", ParentID: epic}); err != nil {
			t.Fatalf("CreateIssue(%s) = %v", side.workspace, err)
		}
		if err := st.Close(); err != nil {
			t.Fatalf("Close(%s) = %v", side.workspace, err)
		}
	}
	pushAs(t, ctx, env, producer, templateWorkspace, origin)

	st, err := OpenSync(ctx, env, testStderr(), consumer, "ws-b")
	if err != nil {
		t.Fatalf("OpenSync(consumer) = %v", err)
	}
	defer func() { _ = st.Close() }()
	if res, err := st.SyncPull(ctx, origin, "master"); err != nil || res.State != storage.SyncPullLinearized || res.WriterRecord != storage.WriterRecordWritten {
		t.Fatalf("SyncPull = %+v, %v; want the consumer's writes replayed over the producer's, its entry recorded", res, err)
	}
	if _, err := st.SyncPush(ctx, origin, "master", false, false); err != nil {
		t.Fatalf("SyncPush(consumer) = %v", err)
	}
	if err := st.SyncFetch(ctx, origin); err != nil {
		t.Fatalf("SyncFetch = %v", err)
	}
	remoteHead, synced, err := st.trackingHeadHash(ctx, origin, "master")
	if err != nil || !synced {
		t.Fatalf("trackingHeadHash = %q, %v, %v", remoteHead, synced, err)
	}
	now := time.Now()
	for _, writer := range []string{"ws-b", templateWorkspace} {
		if entry, ok := writerEntryAt(t, ctx, st, remoteHead, writer, now); !ok || entry.litVersion != "0.31.0" {
			t.Errorf("the remote's entry for %s = %+v (held %v), want lit 0.31.0", writer, entry, ok)
		}
	}
}

// pushAs pushes root's branch to remote as workspace, running env's lit.
func pushAs(t *testing.T, ctx context.Context, env environ.Env, root, workspace string, remote storage.RemoteName) {
	t.Helper()
	st, err := OpenSync(ctx, env, testStderr(), root, workspace)
	if err != nil {
		t.Fatalf("OpenSync(%s) = %v", workspace, err)
	}
	defer func() { _ = st.Close() }()
	if _, err := st.SyncPush(ctx, remote, "master", false, false); err != nil {
		t.Fatalf("SyncPush(%s) = %v", workspace, err)
	}
}

// An entry stays in the record for 5 weeks after its day, since its writer
// last wrote up to a week after it, and drops out after that: no writer drops
// out before it has gone 4 weeks without writing. A row that is not an entry
// stays in, as malformed: nothing says when its writer last wrote. An entry
// dated more than a day after the reader's day stays in apart, as ahead: its
// writer's clock runs ahead, and the reader judges it once that day comes.
func TestAWriterUnseenForFourWeeksDropsOut(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := Open(ctx, testEnv(), testStderr(), migratedDoltDir(t), "ws")
	if err != nil {
		t.Fatalf("Open = %v", err)
	}
	defer func() { _ = st.Close() }()
	now := time.Date(2026, 12, 5, 23, 59, 0, 0, time.UTC)
	plant := map[string]string{
		"writer:inside":   `{"lit_version":"0.29.0","schema_max":12,"seen":"2026-10-31"}`,
		"writer:outside":  `{"lit_version":"0.29.0","schema_max":12,"seen":"2026-10-30"}`,
		"writer:newer":    `{"lit_version":"0.40.0","schema_max":20,"seen":"2026-12-05","host":"a field a later lit added"}`,
		"writer:skewed":   `{"lit_version":"0.29.0","schema_max":12,"seen":"2026-12-06"}`,
		"writer:ahead":    `{"lit_version":"0.29.0","schema_max":12,"seen":"2026-12-07"}`,
		"writer:garbled":  `not json`,
		"writer:unnamed":  `{"schema_max":12,"seen":"2026-12-01"}`,
		"writer:unparsed": `{"lit_version":"0.29.0","schema_max":12,"seen":"December 1"}`,
	}
	for key, value := range plant {
		if err := st.setMeta(ctx, nil, key, value); err != nil {
			t.Fatalf("setMeta(%s) = %v", key, err)
		}
	}
	if err := st.commitWorkingSet(ctx, "plant writer record rows"); err != nil {
		t.Fatalf("commit = %v", err)
	}
	head := headCommit(t, ctx, st)
	if _, ok := writerEntryAt(t, ctx, st, head, "inside", now); !ok {
		t.Error("an entry 35 days old dropped out, want it in the record")
	}
	if entry, ok := writerEntryAt(t, ctx, st, head, "outside", now); ok {
		t.Errorf("an entry 36 days old is in the record as %+v, want it dropped out", entry)
	}
	if entry, ok := writerEntryAt(t, ctx, st, head, "newer", now); !ok || entry.litVersion != "0.40.0" || entry.schemaMax != 20 {
		t.Errorf("a newer lit's entry = %+v (held %v), want it read as lit 0.40.0 at schema 20", entry, ok)
	}
	record, err := st.writerRecordAt(ctx, head, now)
	if err != nil {
		t.Fatalf("writerRecordAt = %v", err)
	}
	var malformed []string
	for _, row := range record.malformed {
		if row.err == nil {
			t.Errorf("the malformed row for %s says no reason", row.writer)
		}
		malformed = append(malformed, row.writer)
	}
	if want := []string{"garbled", "unnamed", "unparsed"}; !slices.Equal(malformed, want) {
		t.Errorf("the record's malformed rows = %v, want %v: a row that is not an entry stays, however old", malformed, want)
	}
	if len(record.ahead) != 1 || record.ahead[0].writer != "ahead" {
		t.Errorf("the record's entries dated ahead = %+v, want the one dated two days after the reader's", record.ahead)
	}
	if _, ok := writerEntryAt(t, ctx, st, head, "skewed", now); !ok {
		t.Error("an entry dated the day after the reader's is not in the record, want it in")
	}
}

// A row a released lit wrote, before the field existed, says its lit does not
// follow contracts; a row this lit writes says it does.
func TestARowWithoutFollowsContractsReadsAsNotFollowing(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]bool{
		`{"lit_version":"0.29.0","schema_max":11,"seen":"2026-12-01"}`:                          false,
		`{"lit_version":"0.30.0","schema_max":12,"follows_contracts":true,"seen":"2026-12-06"}`: true,
	} {
		entry, err := parseWriterEntry(writerKeyPrefix+"ws-b", raw)
		if err != nil || entry.followsContracts != want {
			t.Errorf("parseWriterEntry(%s) = %+v, %v; want followsContracts %v", raw, entry, err, want)
		}
	}
}
