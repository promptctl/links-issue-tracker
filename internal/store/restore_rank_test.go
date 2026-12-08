package store

import (
	"context"
	"slices"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// Rank reads count only live rows, so while an issue is deleted any write that
// mints a key can mint its key. These pin what a restore does then, for each
// kind of write that can take the key: the restored issue sorts directly before
// the live issue holding it, and no two live issues share a key. The create
// that takes the key is a conformance case, since both engines owe it.

func TestARestoreWhoseKeyAMoveTookSortsJustBeforeTheMover(t *testing.T) {
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	ids := seedKeys(t, ctx, st, []string{"V", "X", "Y", "Z"})
	gone, mover := ids[2], ids[3]
	// The same move into the same live neighbours mints the same key, so the
	// second move lands on the key the first gave the issue now deleted.
	mustRankBelow(t, ctx, st, gone, ids[0])
	mustRetain(t, ctx, st, gone, model.Delete{})
	mustRankBelow(t, ctx, st, mover, ids[0])
	requireSharedKey(t, ctx, st, gone, mover)

	mustRetain(t, ctx, st, gone, model.Restore{})

	assertSortsJustBefore(t, ctx, st, gone, mover)
	assertNoDuplicateRanks(t, ctx, st)
}

func TestARestoreWhoseKeyARespaceTookSortsJustBeforeTheRespacedIssue(t *testing.T) {
	ctx := context.Background()
	// "V0" is "V" extended by a zero, so nothing fits between them, and a move
	// there respaces the keys around it.
	keys := []string{"V", "V0", "W", "X", "Y"}
	move := func(st *Store, ids []model.ID) { mustRankAbove(t, ctx, st, ids[4], ids[1]) }

	// A respace counts no deleted row, so it rewrites the same keys whether or
	// not a deleted issue holds one: learn them on a store without it.
	dry := openIssueStore(t, ctx)
	dryIDs := seedKeys(t, ctx, dry, keys)
	before := storedKeys(t, ctx, dry)
	move(dry, dryIDs)
	after := storedKeys(t, ctx, dry)
	respaced := slices.IndexFunc(dryIDs[:4], func(id model.ID) bool { return after[id] != before[id] })
	if respaced < 0 {
		t.Fatalf("the move respaced nothing: keys %v became %v", before, after)
	}
	taken := after[dryIDs[respaced]]

	st := openIssueStore(t, ctx)
	ids := seedKeys(t, ctx, st, keys)
	gone := seedDeletedEpic(t, ctx, st, taken)
	move(st, ids)
	requireSharedKey(t, ctx, st, gone, ids[respaced])

	mustRetain(t, ctx, st, gone, model.Restore{})

	assertSortsJustBefore(t, ctx, st, gone, ids[respaced])
	assertNoDuplicateRanks(t, ctx, st)
}

// The live issue holding the key can have no room below it: the placement then
// respaces and reads the holder's key again, since the respace rewrote it.
func TestARestoreWithNoRoomBeforeTheHolderRespacesAndStillSortsJustBeforeIt(t *testing.T) {
	base := context.Background()
	st := openIssueStore(t, base)
	ids := seedKeys(t, base, st, []string{"V", "V0"})
	holder := ids[1]
	gone := seedDeletedEpic(t, base, st, "V0")
	watch := &rankWatch{}

	mustRetain(t, watch.on(base), st, gone, model.Restore{})

	if len(watch.respaces) == 0 {
		t.Error("the restore made no respace; there is no room between V and V0, so it had to")
	}
	if want := []RankRestore{{Issue: gone, Holders: []model.ID{holder}}}; !slices.EqualFunc(watch.restores, want, sameRestore) {
		t.Errorf("observer heard %v, want %v", watch.restores, want)
	}
	assertSortsJustBefore(t, base, st, gone, holder)
	assertNoDuplicateRanks(t, base, st)
}

// Keys are one order every frame shares, so the holder can be an issue the
// restored one is never ranked against: here a child of another epic.
func TestARestoreWhoseKeyAnIssueInAnotherFrameTookSortsJustBeforeIt(t *testing.T) {
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	ids := seedKeys(t, ctx, st, []string{"V", "Z"})
	child := model.ID("test-child")
	seedInsert(t, ctx, st, seedIssuesHead, []string{seedTaskRow(child, "X")})
	seedInsert(t, ctx, st, seedRelationsHead, []string{seedEdge(child, ids[0], model.RelParentChild)})
	gone := seedDeletedEpic(t, ctx, st, "X")

	mustRetain(t, ctx, st, gone, model.Restore{})

	assertSortsJustBefore(t, ctx, st, gone, child)
	assertNoDuplicateRanks(t, ctx, st)
}

func TestARestoreWhoseKeyNobodyTookKeepsIt(t *testing.T) {
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	ids := seedKeys(t, ctx, st, []string{"V", "W", "X"})
	gone := ids[1]
	key := storedKey(t, ctx, st, gone)
	mustRetain(t, ctx, st, gone, model.Delete{})
	mustRankBelow(t, ctx, st, ids[2], ids[0])
	watch := &rankWatch{}

	mustRetain(t, watch.on(ctx), st, gone, model.Restore{})

	if want := []RankRestore{{Issue: gone, Holders: []model.ID{}}}; !slices.EqualFunc(watch.restores, want, sameRestore) {
		t.Errorf("observer heard %v, want %v", watch.restores, want)
	}
	if got := storedKey(t, ctx, st, gone); got != key {
		t.Errorf("restored key = %q, want %q: no live issue held it", got, key)
	}
	assertNoDuplicateRanks(t, ctx, st)
}

func sameRestore(a, b RankRestore) bool {
	return a.Issue == b.Issue && slices.Equal(a.Holders, b.Holders)
}

func mustRankBelow(t *testing.T, ctx context.Context, st *Store, id, target model.ID) {
	t.Helper()
	if _, err := st.RankBelow(ctx, id, target); err != nil {
		t.Fatalf("RankBelow(%s, %s): %v", id, target, err)
	}
}

func mustRankAbove(t *testing.T, ctx context.Context, st *Store, id, target model.ID) {
	t.Helper()
	if _, err := st.RankAbove(ctx, id, target); err != nil {
		t.Fatalf("RankAbove(%s, %s): %v", id, target, err)
	}
}

func mustRetain(t *testing.T, ctx context.Context, st *Store, id model.ID, action model.RetentionAction) {
	t.Helper()
	if _, err := st.Apply(ctx, id, storage.Change{Action: action, Actor: "tester"}); err != nil {
		t.Fatalf("%s %s: %v", action.Name(), id, err)
	}
}

// seedDeletedEpic adds a top-level epic in the trash holding key.
func seedDeletedEpic(t *testing.T, ctx context.Context, st *Store, key string) model.ID {
	t.Helper()
	id := model.ID("test-gone")
	seedInsert(t, ctx, st, seedIssuesHead, []string{seedEpicRow(id, key)})
	if _, err := st.db.ExecContext(ctx, `UPDATE issues SET deleted_at = ? WHERE id = ?`, seedStamp, id.Raw()); err != nil {
		t.Fatalf("seed a deleted epic: %v", err)
	}
	seedCommit(t, ctx, st)
	return id
}

// requireSharedKey stops a test whose setup did not reach the state under test:
// a deleted issue and a live one holding the same key.
func requireSharedKey(t *testing.T, ctx context.Context, st *Store, gone, holder model.ID) {
	t.Helper()
	if g, h := storedKey(t, ctx, st, gone), storedKey(t, ctx, st, holder); g != h {
		t.Fatalf("setup: deleted %s holds %q and live %s holds %q; the case needs them on one key", gone, g, holder, h)
	}
}

// assertSortsJustBefore pins first to the place directly before second in the
// live order, on a key of its own.
func assertSortsJustBefore(t *testing.T, ctx context.Context, st *Store, first, second model.ID) {
	t.Helper()
	keys := storedKeys(t, ctx, st)
	order := orderByRank(keys)
	at := slices.Index(order, first)
	if at < 0 || at+1 >= len(order) || order[at+1] != second {
		t.Errorf("live order %v (keys %v): want %s directly before %s", order, keys, first, second)
	}
	if keys[first] == keys[second] {
		t.Errorf("%s and %s both hold %q", first, second, keys[first])
	}
}
