package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/model/recordstest"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// Every test here iterates the declared record collections and fills each
// from its recordstest example, so a collection declared later is covered by
// all of them with no test of its own. Rows are compared as the cells they
// are stored as, by key, and a failure names the collection.

// storedByKey is c's rows across exports, by key, as stored.
func storedByKey(t *testing.T, c model.Collection, exports ...model.Export) map[model.RowKey]model.Stored {
	t.Helper()
	out := map[model.RowKey]model.Stored{}
	for _, e := range exports {
		rows, err := c.Rows(e)
		if err != nil {
			t.Fatalf("collection %q: %v", c.Name(), err)
		}
		for _, row := range rows {
			out[row.Key] = row.Stored
		}
	}
	return out
}

// assertHolds fails, naming the collection, unless got holds exactly want's
// rows of c.
func assertHolds(t *testing.T, where string, c model.Collection, got model.Export, want map[model.RowKey]model.Stored) {
	t.Helper()
	held := storedByKey(t, c, got)
	if !maps.EqualFunc(held, want, func(a, b model.Stored) bool { return reflect.DeepEqual(a, b) }) {
		t.Errorf("collection %q: %s holds %d row(s) %v, want %d %v", c.Name(), where, len(held), slices.Sorted(maps.Keys(held)), len(want), slices.Sorted(maps.Keys(want)))
	}
}

func exportOrFatal(t *testing.T, ctx context.Context, st *Store) model.Export {
	t.Helper()
	export, err := st.Export(ctx)
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	return export
}

// replaceAt rewrites the store at root to what fill makes of its export, as
// one committed whole-store write, and returns what it wrote.
func replaceAt(t *testing.T, ctx context.Context, root string, fill func(model.Export) model.Export) model.Export {
	t.Helper()
	st := openOrFatal(t, ctx, root)
	defer func() { _ = st.Close() }()
	written := fill(exportOrFatal(t, ctx, st))
	if _, err := st.ReplaceFromExport(ctx, written); err != nil {
		t.Fatalf("ReplaceFromExport(%s): %v", root, err)
	}
	return written
}

// storeWideOnly sets every store-wide collection in e by set, and every owned
// one to no rows.
func storeWideOnly(t *testing.T, e model.Export, set func(recordstest.Example, model.Export) model.Export) model.Export {
	t.Helper()
	for _, c := range model.Declared().All() {
		e = recordstest.For(t, c).Rows(e, "none", "", 0)
	}
	for _, c := range model.Declared().StoreWide() {
		e = set(recordstest.For(t, c), e)
	}
	return e
}

// olderExport is e as an export at version would carry it: its JSON with the
// key of every collection that version predates left out, decoded.
func olderExport(t *testing.T, e model.Export, version int) model.Export {
	t.Helper()
	data, err := json.Marshal(e)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	doc["version"] = version
	for _, c := range model.Declared().All() {
		if c.Since() > version {
			delete(doc, c.Name())
		}
	}
	if data, err = json.Marshal(doc); err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var older model.Export
	if err := json.Unmarshal(data, &older); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	return older
}

func fileEpic(t *testing.T, ctx context.Context, st *Store) model.ID {
	t.Helper()
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "rec", Title: storage.MustParseTitle("owner"), Lane: storage.DefaultLane, Topic: "topic", IssueType: model.TypeEpic})
	if err != nil {
		t.Fatalf("CreateIssue: %v", err)
	}
	return epic.ID
}

// A backup restored, its JSON decoded as a restore reads it, holds every
// collection's rows as they were saved.
func TestRestoreCarriesEveryRecordCollection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	owner := fileEpic(t, ctx, st)
	saved := recordstest.Filled(t, exportOrFatal(t, ctx, st), "saved", owner, 2)
	data, err := json.Marshal(saved)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var decoded model.Export
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if _, err := st.ReplaceFromExport(ctx, decoded); err != nil {
		t.Fatalf("ReplaceFromExport: %v", err)
	}
	got := exportOrFatal(t, ctx, st)
	for _, c := range model.Declared().All() {
		assertHolds(t, "the restored store", c, got, storedByKey(t, c, saved))
	}
}

// A restore from an export older than a collection's first version lands
// what the declared rules decide for it: none of an owned collection's rows,
// as the tickets they belong to are replaced, and a store-wide one's rows as
// its restore rule says, reporting each it left as the store held it.
func TestRestoreLeavesWhatAnOlderExportDoesNotCarry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	owner := fileEpic(t, ctx, st)
	held := recordstest.Filled(t, exportOrFatal(t, ctx, st), "held", owner, 2)
	if _, err := st.ReplaceFromExport(ctx, held); err != nil {
		t.Fatalf("ReplaceFromExport(held): %v", err)
	}
	version := 0
	for _, c := range st.records.StoreWide() {
		version = max(version, c.Since()-1)
	}
	incoming := olderExport(t, recordstest.Filled(t, held, "incoming", owner, 1), version)

	replacement, err := st.ReplaceFromExport(ctx, incoming)
	if err != nil {
		t.Fatalf("ReplaceFromExport(version %d): %v", version, err)
	}
	got := exportOrFatal(t, ctx, st)
	landed, keptByRule, err := model.Declared().Restore(incoming, held)
	if err != nil {
		t.Fatalf("Restore(): %v", err)
	}
	for _, c := range st.records.All() {
		assertHolds(t, "a store restored from an older export", c, got, storedByKey(t, c, landed))
	}
	var wantKept []string
	for _, c := range keptByRule {
		wantKept = append(wantKept, c.Name())
	}
	if !slices.Contains(wantKept, model.ConfigApplies().Name()) {
		t.Fatalf("the declared rules kept %v from a version %d export, want the config applies among them", wantKept, version)
	}
	var kept []string
	for _, c := range replacement.Kept {
		kept = append(kept, c.Name())
	}
	if !slices.Equal(kept, wantKept) {
		t.Errorf("Replacement.Kept = %v, want %v", kept, wantKept)
	}
}

// The reconcile replay lands each step as a delta from the rows it last
// landed. Every collection's rows are added, removed and restated under a
// held key in one step, and the store must hold exactly the next state's.
func TestExportDeltaReplaysEveryRecordCollection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	owner := fileEpic(t, ctx, st)
	prev := recordstest.Filled(t, exportOrFatal(t, ctx, st), "prev", owner, 2)
	if err := st.rebuildFromExport(ctx, prev, commitStamp{Message: "prev"}); err != nil {
		t.Fatalf("rebuildFromExport: %v", err)
	}
	next := prev
	for _, c := range model.Declared().All() {
		example := recordstest.For(t, c)
		// The first row restated, the second gone, a new one added.
		var stored []model.Stored
		for _, row := range slices.Concat(rowsOrFatal(t, c, example.Variant(prev, "prev", owner)), rowsOrFatal(t, c, example.Rows(prev, "next", owner, 1))) {
			stored = append(stored, row.Stored)
		}
		var err error
		if next, err = c.Put(next, stored); err != nil {
			t.Fatalf("collection %q: %v", c.Name(), err)
		}
	}
	if err := applyDeltaForTest(ctx, st, prev, next); err != nil {
		t.Fatalf("apply delta: %v", err)
	}
	got := exportOrFatal(t, ctx, st)
	for _, c := range model.Declared().All() {
		assertHolds(t, "the store the delta landed", c, got, storedByKey(t, c, next))
	}
}

func rowsOrFatal(t *testing.T, c model.Collection, e model.Export) []model.Row {
	t.Helper()
	rows, err := c.Rows(e)
	if err != nil {
		t.Fatalf("collection %q: %v", c.Name(), err)
	}
	return rows
}

// Two clones that each wrote rows of every collection since their fork point
// reconcile to both sides' rows: the declared merge keeps an owned
// collection's rows of the tickets it keeps and the union of a store-wide
// one's.
func TestReconcileMergesEveryRecordCollection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rootA, rootB := migratedDoltDir(t), unrelatedDoltDir(t)
	remoteURL := "file://" + filepath.Join(t.TempDir(), "remote")
	owner := seedReconcileRemote(t, ctx, rootA, remoteURL)
	adoptRemote(t, ctx, rootB, remoteURL)

	theirs := replaceAt(t, ctx, rootA, func(e model.Export) model.Export { return recordstest.Filled(t, e, "a", owner, 2) })
	pushOrFatal(t, ctx, rootA)
	ours := replaceAt(t, ctx, rootB, func(e model.Export) model.Export { return recordstest.Filled(t, e, "b", owner, 2) })

	syncB := openSyncOrFatal(t, ctx, rootB)
	defer func() { _ = syncB.Close() }()
	if err := syncB.SyncFetch(ctx, remoteName(t, "origin")); err != nil {
		t.Fatalf("SyncFetch(B): %v", err)
	}
	res, err := syncB.SyncReconcile(ctx, remoteName(t, "origin"), "master")
	if err != nil {
		t.Fatalf("SyncReconcile(B): %v", err)
	}
	if res.State != storage.SyncReconcileLinearized {
		t.Fatalf("reconcile state = %q, want %q", res.State, storage.SyncReconcileLinearized)
	}
	got := exportOrFatal(t, ctx, syncB)
	for _, c := range model.Declared().All() {
		assertHolds(t, "the reconciled store", c, got, storedByKey(t, c, theirs, ours))
	}
}

// Under a rule that calls one key held with different content a conflict, a
// reconcile refuses rather than keeping either side's row.
func TestReconcileRefusesAConflictingStoreWideRecord(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rootA, rootB := migratedDoltDir(t), unrelatedDoltDir(t)
	remoteURL := "file://" + filepath.Join(t.TempDir(), "remote")
	seedReconcileRemote(t, ctx, rootA, remoteURL)
	adoptRemote(t, ctx, rootB, remoteURL)

	replaceAt(t, ctx, rootA, func(e model.Export) model.Export {
		return storeWideOnly(t, e, func(x recordstest.Example, e model.Export) model.Export { return x.Rows(e, "x", "", 1) })
	})
	pushOrFatal(t, ctx, rootA)
	replaceAt(t, ctx, rootB, func(e model.Export) model.Export {
		return storeWideOnly(t, e, func(x recordstest.Example, e model.Export) model.Export { return x.Variant(e, "x", "") })
	})

	syncB := openSyncOrFatal(t, ctx, rootB)
	defer func() { _ = syncB.Close() }()
	if err := syncB.SyncFetch(ctx, remoteName(t, "origin")); err != nil {
		t.Fatalf("SyncFetch(B): %v", err)
	}
	_, err := syncB.SyncReconcile(ctx, remoteName(t, "origin"), "master")
	assertConflictsOnConfigApplies(t, err)
}

// assertConflictsOnConfigApplies holds err to the refusal the declared rules
// give two sides that each hold every store-wide collection's first key with
// different content: the config applies conflict, and the purges, whose tie
// keeps the earliest record, do not.
func assertConflictsOnConfigApplies(t *testing.T, err error) {
	t.Helper()
	var conflict model.RecordConflictError
	if !errors.As(err, &conflict) {
		t.Fatalf("error = %v, want a model.RecordConflictError", err)
	}
	var names []string
	for _, c := range conflict.Conflicts {
		names = append(names, c.Collection)
	}
	if !slices.Equal(names, []string{model.ConfigApplies().Name()}) {
		t.Fatalf("conflicts in %v, want only %s", names, model.ConfigApplies().Name())
	}
}

// An unrelated-history take keeps the chosen side's rows of an owned
// collection and every row of a store-wide one, the discarded side's
// included: a take that adopts the remote carries the local rows it lacks.
func TestUnrelatedTakeFollowsEveryDeclaration(t *testing.T) {
	t.Parallel()
	for _, choice := range []storage.UnrelatedResolution{storage.TakeRemote, storage.TakeLocal} {
		t.Run(string(choice), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			rootA, rootB := migratedDoltDir(t), unrelatedDoltDir(t)
			remoteURL := "file://" + filepath.Join(t.TempDir(), "remote")
			remoteOwner := seedReconcileRemote(t, ctx, rootA, remoteURL)
			localOwner, _ := forkUnrelatedClone(t, ctx, rootB, remoteURL)

			remote := replaceAt(t, ctx, rootA, func(e model.Export) model.Export { return recordstest.Filled(t, e, "remote", remoteOwner, 2) })
			pushOrFatal(t, ctx, rootA)
			local := replaceAt(t, ctx, rootB, func(e model.Export) model.Export { return recordstest.Filled(t, e, "local", localOwner, 2) })

			syncB := openSyncOrFatal(t, ctx, rootB)
			defer func() { _ = syncB.Close() }()
			if err := syncB.SyncFetch(ctx, remoteName(t, "origin")); err != nil {
				t.Fatalf("SyncFetch(B): %v", err)
			}
			token := ownerApprovedTakeToken(t, ctx, syncB, "origin", "master", choice)
			if _, err := syncB.SyncResolveUnrelated(ctx, remoteName(t, "origin"), "master", choice, token); err != nil {
				t.Fatalf("SyncResolveUnrelated(%s): %v", choice, err)
			}
			chosen := map[storage.UnrelatedResolution]model.Export{storage.TakeRemote: remote, storage.TakeLocal: local}[choice]
			got := exportOrFatal(t, ctx, syncB)
			for _, c := range model.Declared().Owned() {
				assertHolds(t, "the taken store", c, got, storedByKey(t, c, chosen))
			}
			for _, c := range model.Declared().StoreWide() {
				assertHolds(t, "the taken store", c, got, storedByKey(t, c, remote, local))
			}
		})
	}
}

// Under a rule that calls one key held with different content a conflict, a
// take refuses rather than keeping either side's row.
func TestUnrelatedTakeRefusesAConflictingStoreWideRecord(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rootA, rootB := migratedDoltDir(t), unrelatedDoltDir(t)
	remoteURL := "file://" + filepath.Join(t.TempDir(), "remote")
	seedReconcileRemote(t, ctx, rootA, remoteURL)
	forkUnrelatedClone(t, ctx, rootB, remoteURL)

	replaceAt(t, ctx, rootA, func(e model.Export) model.Export {
		return storeWideOnly(t, e, func(x recordstest.Example, e model.Export) model.Export { return x.Rows(e, "x", "", 1) })
	})
	pushOrFatal(t, ctx, rootA)
	replaceAt(t, ctx, rootB, func(e model.Export) model.Export {
		return storeWideOnly(t, e, func(x recordstest.Example, e model.Export) model.Export { return x.Variant(e, "x", "") })
	})

	syncB := openSyncOrFatal(t, ctx, rootB)
	defer func() { _ = syncB.Close() }()
	if err := syncB.SyncFetch(ctx, remoteName(t, "origin")); err != nil {
		t.Fatalf("SyncFetch(B): %v", err)
	}
	token := ownerApprovedTakeToken(t, ctx, syncB, "origin", "master", storage.TakeRemote)
	_, err := syncB.SyncResolveUnrelated(ctx, remoteName(t, "origin"), "master", storage.TakeRemote, token)
	assertConflictsOnConfigApplies(t, err)
}

func pushOrFatal(t *testing.T, ctx context.Context, root string) {
	t.Helper()
	sync := openSyncOrFatal(t, ctx, root)
	defer func() { _ = sync.Close() }()
	if _, err := sync.SyncPush(ctx, remoteName(t, "origin"), "master", false, false); err != nil {
		t.Fatalf("SyncPush(%s): %v", root, err)
	}
}

// A lifeboat rebuild of a store's dump holds every collection's rows as the
// store held them, and its conservation check counts every record table: a
// rebuild missing one table's rows is a count finding that names it.
func TestLifeboatCarriesAndCountsEveryRecordCollection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	src := filepath.Join(t.TempDir(), "src")
	var saved model.Export
	withStore(t, ctx, src, func(st *Store) {
		owner := fileEpic(t, ctx, st)
		saved = recordstest.Filled(t, exportOrFatal(t, ctx, st), "saved", owner, 2)
		if _, err := st.ReplaceFromExport(ctx, saved); err != nil {
			t.Fatalf("ReplaceFromExport: %v", err)
		}
	})
	dump, err := DumpRaw(ctx, testEnv(), testStderr(), src, "ws")
	if err != nil {
		t.Fatalf("DumpRaw: %v", err)
	}
	mapping, ok := DeterministicMap(dump)
	if !ok {
		t.Fatal("DeterministicMap declined the dump")
	}
	rebuilt, err := Apply(dump, mapping)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	for _, c := range model.Declared().All() {
		assertHolds(t, "the lifeboat rebuild", c, rebuilt, storedByKey(t, c, saved))
	}
	if findings := countFindings(dump, mapping, rebuilt); len(findings) != 0 {
		t.Fatalf("count findings on a whole rebuild = %+v, want none", findings)
	}

	for _, c := range model.Declared().All() {
		shape := c.Shape()
		for nested := -1; nested < len(shape.Nested); nested++ {
			table := shape.Main
			if nested >= 0 {
				table = shape.Nested[nested]
			}
			short := dropTable(t, c, rebuilt, nested)
			findings := countFindings(dump, mapping, short)
			if !slices.ContainsFunc(findings, func(f VerifyFinding) bool {
				return f.Law == LawCount && strings.Contains(f.Detail, fmt.Sprintf("%q", table.Collection))
			}) {
				t.Errorf("table %s: count findings on a rebuild without its rows = %+v, want one naming %q", table.Table, findings, table.Collection)
			}
		}
	}
}

// dropTable is e without the rows of one of c's tables: its main table when
// nested is negative, which takes the nested rows with it, else that nested
// table alone.
func dropTable(t *testing.T, c model.Collection, e model.Export, nested int) model.Export {
	t.Helper()
	var stored []model.Stored
	if nested >= 0 {
		shape := c.Shape()
		var mains []model.Cells
		runs := make([][]model.Cells, len(shape.Nested))
		for _, row := range rowsOrFatal(t, c, e) {
			mains = append(mains, row.Cells)
			for n := range shape.Nested {
				if n != nested {
					runs[n] = append(runs[n], row.Nested(n)...)
				}
			}
		}
		stored, _ = shape.Group(mains, runs)
	}
	out, err := c.Put(e, stored)
	if err != nil {
		t.Fatalf("collection %q: %v", c.Name(), err)
	}
	return out
}
