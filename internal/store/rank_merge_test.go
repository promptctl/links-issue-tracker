package store

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/rank"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

func TestReconcileRefusesAPlacementLostToRespacing(t *testing.T) {
	t.Parallel()
	dense := slices.Delete(keysAround(t, rank.MaxLength, 400), 80, 82)
	var edge []string
	for _, suffix := range []string{"1", "2", "3", "5", "6", "7", "8"} {
		edge = append(edge, strings.Repeat("z", 140)+suffix)
	}
	for _, tc := range []struct {
		name   string
		keys   []string
		anchor int
		whole  bool
	}{
		{"wide bounded window", dense, 80, false},
		{"whole store", edge, 3, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			rootA, rootB := migratedDoltDir(t), unrelatedDoltDir(t)
			url := "file://" + filepath.Join(t.TempDir(), "remote")
			origin := remoteName(t, "origin")
			seed := openOrFatal(t, ctx, rootA)
			ids := seedKeys(t, ctx, seed, tc.keys)
			if err := seed.Close(); err != nil {
				t.Fatal(err)
			}
			first := openSyncOrFatal(t, ctx, rootA)
			if err := first.SyncAddRemote(ctx, origin, url); err != nil {
				t.Fatal(err)
			}
			if _, err := first.SyncPush(ctx, origin, "master", true, false); err != nil {
				t.Fatal(err)
			}
			if err := first.Close(); err != nil {
				t.Fatal(err)
			}
			adoptRemote(t, ctx, rootB, url)

			// [LAW:behavior-not-structure] Witness the actual window, so a change
			// in allocation can't silently turn this into an ordinary placement.
			a := openOrFatal(t, ctx, rootA)
			w := &rankWatch{}
			last := len(ids) - 1
			var err error
			if tc.whole {
				_, err = a.RankBelow(w.on(ctx), ids[last], ids[last-1])
			} else {
				_, err = a.RankAbove(w.on(ctx), ids[last], ids[len(ids)/2])
			}
			if err != nil {
				t.Fatal(err)
			}
			if n := w.worstRespace(); (tc.whole && n != len(ids)) || (!tc.whole && (n <= rank.MaxRespace || n >= len(ids))) {
				t.Fatalf("wrong window: %+v", w.respaces)
			}
			if err := a.Close(); err != nil {
				t.Fatal(err)
			}
			if tc.whole {
				// A prose hold promises that supplying text can finish the merge.
				// A rank conflict must be visible before that promise.
				updateLocal(t, ctx, rootA, ids[1], storage.UpdateIssueInput{Title: strptr("one title")})
				updateLocal(t, ctx, rootB, ids[1], storage.UpdateIssueInput{Title: strptr("another title")})
			}
			pushRootOrFatal(t, ctx, rootA)

			b := openOrFatal(t, ctx, rootB)
			if _, err := b.RankAbove(ctx, ids[0], ids[tc.anchor]); err != nil {
				t.Fatal(err)
			}
			before := listedIDs(t, ctx, b)
			if i := slices.Index(before, ids[tc.anchor]); i < 1 || before[i-1] != ids[0] {
				t.Fatalf("stale placement missed its anchor: %v", before)
			}
			if err := b.Close(); err != nil {
				t.Fatal(err)
			}
			st := openSyncOrFatal(t, ctx, rootB)
			defer func() {
				if err := st.Close(); err != nil {
					t.Error(err)
				}
			}()
			if err := st.SyncFetch(ctx, origin); err != nil {
				t.Fatal(err)
			}
			head := headCommit(t, ctx, st)
			_, err = st.SyncReconcile(ctx, origin, "master")
			var conflict storage.RankConflictError
			if !errors.As(err, &conflict) || conflict.Before == "" || conflict.After == "" {
				t.Fatalf("reconcile: %v, want the conflicting pair", err)
			}
			if headCommit(t, ctx, st) != head || !slices.Equal(listedIDs(t, ctx, st), before) {
				t.Fatal("refusal changed the branch or its listing")
			}
			assertScratchBranchCleanedUp(t, ctx, st)
		})
	}
}

// Each pair names the issue and its key. Both workspaces must see the
// same refusal regardless of which one receives.
func TestCheckRankMerge(t *testing.T) {
	t.Parallel()
	snapshot := func(pairs string) model.Export {
		var e model.Export
		for _, pair := range strings.Fields(pairs) {
			e.Issues = append(e.Issues, model.Issue{ID: model.ID(pair[:1]), Rank: pair[1:]})
		}
		return e
	}
	for _, tc := range []struct {
		name, base, left, right, result string
		conflict                        bool
	}{
		{"stale insert", "a1 b2 c3", "a1 b2 x25 c3", "a5 b6 c7", "a5 b6 x25 c7", true},
		{"insert stays in gap", "a1 b2 c3", "a1 b2 x25 c3", "a1 b21 c32", "a1 b21 x25 c32", false},
		{"lost move across fixed neighbor", "a1 b2 c3", "a1 c3 b4", "a1 b25 c3", "a1 b25 c3", true},
		{"different moves", "a1 b2 c3 d4", "b2 a25 c3 d4", "a1 b2 d28 c3", "b2 a25 d28 c3", false},
		{"same gap", "a1 b2", "a1 x15 b2", "a1 y15 b2", "a1 x15 y15 b2", false},
		{"overlapping windows", "a1 b2 c3 d4", "a1 b21 x25 c31 d4", "a15 b16 c17 d4", "a15 b16 x25 c17 d4", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, left, right, result := snapshot(tc.base), snapshot(tc.left), snapshot(tc.right), snapshot(tc.result)
			for _, err := range []error{checkRankMerge(base, left, right, result), checkRankMerge(base, right, left, result)} {
				var conflict storage.RankConflictError
				if errors.As(err, &conflict) != tc.conflict {
					t.Errorf("merge reported %v, want conflict %t", err, tc.conflict)
				}
			}
		})
	}

	t.Run("placement in a new frame", func(t *testing.T) {
		family := func(rows string, parent model.ID) model.Export {
			e := snapshot("p8 q9 " + rows)
			e.Relations = []model.Relation{
				{Type: model.RelParentChild, SrcID: "x", DstID: parent},
				{Type: model.RelParentChild, SrcID: "b", DstID: "q"},
				{Type: model.RelParentChild, SrcID: "c", DstID: "q"},
			}
			return e
		}
		base, left := family("x1 b2 c3", "p"), family("b2 x25 c3", "q")
		right, result := family("x1 b6 c7", "p"), family("x25 b6 c7", "q")
		for _, err := range []error{checkRankMerge(base, left, right, result), checkRankMerge(base, right, left, result)} {
			var conflict storage.RankConflictError
			if !errors.As(err, &conflict) || conflict.Before != "b" || conflict.After != "x" {
				t.Errorf("want b before x, got %v", err)
			}
		}
	})
	t.Run("different frames", func(t *testing.T) {
		base, left, right, result := snapshot("a1 b2 c3"), snapshot("a1 b2 x25 c3"), snapshot("a5 b6 c7"), snapshot("a5 b6 x25 c7")
		for _, e := range []*model.Export{&left, &result} {
			e.Relations = []model.Relation{{Type: model.RelParentChild, SrcID: "x", DstID: "a"}}
		}
		if err := checkRankMerge(base, left, right, result); err != nil {
			t.Fatal(err)
		}
	})
}
