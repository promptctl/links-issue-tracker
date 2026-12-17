package conformance

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// tasksInEpicsOfTheirOwn creates n tasks, each under an epic of its own: a
// blocked_by between two leaves of one epic is refused, since rank orders
// them, so a chain across tasks needs one epic apiece.
func tasksInEpicsOfTheirOwn(t *testing.T, ctx context.Context, st storage.Store, n int) []model.ID {
	t.Helper()
	ids := make([]model.ID, n)
	for i := range n {
		epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle(fmt.Sprintf("epic %d", i)), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
		ids[i] = mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle(fmt.Sprintf("task %d", i)), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID}).ID
	}
	return ids
}

// blockersOf lists the issues id is blocked by, sorted.
func blockersOf(t *testing.T, ctx context.Context, st storage.Store, id model.ID) []model.ID {
	t.Helper()
	rels, err := st.ListRelationsForIssue(ctx, id, model.RelBlockedBy)
	if err != nil {
		t.Fatalf("ListRelationsForIssue(%s) error = %v", id, err)
	}
	var blockers []model.ID
	for _, rel := range rels {
		if rel.SrcID == id {
			blockers = append(blockers, rel.DstID)
		}
	}
	slices.Sort(blockers)
	return blockers
}

// blockedByGraph is every blocked-by edge out of ids, one "a<-b" per edge, so
// a test can say a file left exactly the edges it states and no others.
func blockedByGraph(t *testing.T, ctx context.Context, st storage.Store, ids []model.ID) []string {
	t.Helper()
	var edges []string
	for _, id := range ids {
		for _, blocker := range blockersOf(t, ctx, st, id) {
			edges = append(edges, id.Raw()+"<-"+blocker.Raw())
		}
	}
	return edges
}

// blockedBy is a blocked_by set of refs: real ids, or local_ids as untyped
// constants.
func blockedBy(refs ...model.ID) *[]string {
	out := model.RawIDs(refs)
	return &out
}

// aBulkFileWiresADependencyChainAcrossExistingIssues is the batch case the
// update document's blocked_by exists for: a chain across five existing
// tickets is one file, and it leaves those edges and no others. A document
// stating the set its issue already holds is reported as held.
func aBulkFileWiresADependencyChainAcrossExistingIssues(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	ids := tasksInEpicsOfTheirOwn(t, ctx, st, 5)
	specs := []storage.BulkIssueSpec{{ID: ids[0].Raw(), BlockedBy: blockedBy()}}
	var want []string
	for i := 1; i < 5; i++ {
		specs = append(specs, storage.BulkIssueSpec{ID: ids[i].Raw(), BlockedBy: blockedBy(ids[i-1])})
		want = append(want, ids[i].Raw()+"<-"+ids[i-1].Raw())
	}

	result, err := st.BulkApply(ctx, prefix, "ada", specs)
	if err != nil {
		t.Fatalf("BulkApply error = %v", err)
	}
	assertStrings(t, "blocked-by edges", blockedByGraph(t, ctx, st, ids), want)
	assertStrings(t, "blocked_by set", result.BlockedBySet, ids[1:])
	assertStrings(t, "blocked_by held", result.BlockedByHeld, ids[:1])
	if result.EdgesAdded != 4 || result.EdgesRemoved != 0 {
		t.Errorf("edges added, removed = %d, %d, want 4, 0", result.EdgesAdded, result.EdgesRemoved)
	}
}

// aBulkFileClosingADependencyCycleChangesNothing: a cycle through two
// separate documents is refused, and all five tickets keep exactly the edges
// they held, whether the file's own documents close the cycle — which the gate
// refuses before any write — or an edge already stored closes it, which only
// the write can see. The documents ahead of the one refused, an edge removed
// and an edge added, are not left written. [LAW:no-silent-failure]
func aBulkFileClosingADependencyCycleChangesNothing(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	for _, c := range []struct {
		name  string
		specs func(ids []model.ID) []storage.BulkIssueSpec
	}{
		{"by the file's own documents", func(ids []model.ID) []storage.BulkIssueSpec {
			return []storage.BulkIssueSpec{
				{ID: ids[4].Raw(), BlockedBy: blockedBy()},
				{ID: ids[0].Raw(), BlockedBy: blockedBy(ids[3])},
				{ID: ids[3].Raw(), BlockedBy: blockedBy(ids[0])},
			}
		}},
		{"through an edge already stored", func(ids []model.ID) []storage.BulkIssueSpec {
			// ids[2] <- ids[1] <- ids[0] is stored, so ids[0] <- ids[2]
			// closes the cycle through ids[1]'s document, which restates the
			// edge it holds.
			return []storage.BulkIssueSpec{
				{ID: ids[4].Raw(), BlockedBy: blockedBy()},
				{ID: ids[3].Raw(), BlockedBy: blockedBy(ids[4])},
				{ID: ids[1].Raw(), BlockedBy: blockedBy(ids[0])},
				{ID: ids[0].Raw(), BlockedBy: blockedBy(ids[2])},
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			ids := tasksInEpicsOfTheirOwn(t, ctx, st, 5)
			mustBlock(t, ctx, st, ids[1], ids[0])
			mustBlock(t, ctx, st, ids[2], ids[1])
			mustBlock(t, ctx, st, ids[4], ids[3])
			before := blockedByGraph(t, ctx, st, ids)

			_, err := st.BulkApply(ctx, prefix, "ada", c.specs(ids))
			if err == nil || !strings.Contains(err.Error(), "cycle") {
				t.Fatalf("BulkApply error = %v, want the cycle refused", err)
			}
			assertStrings(t, "blocked-by edges after the refusal", blockedByGraph(t, ctx, st, ids), before)
		})
	}
}

// aBulkFileReplacesABlockedBySetWhole: an update document's blocked_by is the
// issue's whole set, as labels is, so an edge it leaves out is dropped and
// `blocked_by: []` empties the set. The file is judged on the graph it ends
// with, so trading a blocker for the issue it blocked applies in either
// document order, though the trade's other half alone would close a cycle. A
// file that has landed writes nothing when it is imported again.
func aBulkFileReplacesABlockedBySetWhole(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	for _, reversed := range []bool{false, true} {
		t.Run(fmt.Sprintf("reversed=%t", reversed), func(t *testing.T) {
			ids := tasksInEpicsOfTheirOwn(t, ctx, st, 4)
			a, b, c, d := ids[0], ids[1], ids[2], ids[3]
			mustBlock(t, ctx, st, a, c)
			mustBlock(t, ctx, st, d, b)
			specs := []storage.BulkIssueSpec{
				{ID: a.Raw(), BlockedBy: blockedBy(b)},
				{ID: c.Raw(), BlockedBy: blockedBy(a)},
				{ID: d.Raw(), BlockedBy: blockedBy()},
			}
			if reversed {
				slices.Reverse(specs)
			}

			result, err := st.BulkApply(ctx, prefix, "ada", specs)
			if err != nil {
				t.Fatalf("BulkApply error = %v", err)
			}
			assertStrings(t, "blocked-by edges", blockedByGraph(t, ctx, st, ids), []string{a.Raw() + "<-" + b.Raw(), c.Raw() + "<-" + a.Raw()})
			if result.EdgesAdded != 2 || result.EdgesRemoved != 2 {
				t.Errorf("edges added, removed = %d, %d, want 2, 2", result.EdgesAdded, result.EdgesRemoved)
			}

			again, err := st.BulkApply(ctx, prefix, "ada", specs)
			if err != nil {
				t.Fatalf("BulkApply again error = %v", err)
			}
			if len(again.BlockedBySet) != 0 || len(again.BlockedByHeld) != 3 || again.EdgesAdded+again.EdgesRemoved != 0 {
				t.Errorf("the landed file imported again set %v, held %v, added %d, removed %d edges, want every set held and no edge written", again.BlockedBySet, again.BlockedByHeld, again.EdgesAdded, again.EdgesRemoved)
			}
		})
	}
}

// aBulkFileStatingBlockedByOnAMissingIssueIsRefused: a set stated on an id
// that names no issue is refused as not found, never read as an empty set the
// issue already holds.
func aBulkFileStatingBlockedByOnAMissingIssueIsRefused(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	result, err := st.BulkApply(ctx, prefix, "ada", []storage.BulkIssueSpec{{ID: "conf-core-none", BlockedBy: blockedBy()}})
	if notFound := (storage.NotFoundError{}); !errors.As(err, &notFound) {
		t.Fatalf("BulkApply error = %v, want the missing issue refused as not found", err)
	}
	if len(result.BlockedByHeld) != 0 {
		t.Errorf("blocked_by held = %v after the refusal, want none", result.BlockedByHeld)
	}
}

// aBulkFileRefusalNamesTheTargetAsTheFileStatesIt: an edge the write refuses
// is named by the reference the file wrote, so an edge onto a create names
// its local_id, not an id the refused file never kept. Here the gate cannot judge
// the edge, since the update document states no parent, and the write refuses
// it: the create and x are leaves of one epic.
func aBulkFileRefusalNamesTheTargetAsTheFileStatesIt(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	x := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("x"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	title := "c"

	result, err := st.BulkApply(ctx, prefix, "ada", []storage.BulkIssueSpec{
		{LocalID: "c", Title: &title, IssueType: ptr("task"), Topic: ptr("core"), Parent: ptr(epic.ID.Raw())},
		{ID: x.ID.Raw(), BlockedBy: blockedBy("c")},
	})
	want := fmt.Sprintf("bulk: blocked_by of %q -> %q: %s", x.ID, "c", storage.SameEpicBlocksRejectionMessage)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("BulkApply error = %v, want it to contain %q", err, want)
	}
	assertStrings(t, "x's blockers after the refusal", blockersOf(t, ctx, st, x.ID), nil)
	if len(result.Created) != 0 {
		t.Errorf("created after the refusal = %v, want none: the refused file wrote nothing", result.Created)
	}
}

// aBulkFileJudgesAnUpdatesBlockedByOnTheHierarchyItEndsWith: two leaves of one
// epic may not block each other, so an update document's blocked_by between
// them applies when another document moves one of them out, and is refused,
// with nothing written, when another moves one of them in — in either
// document order, because the hierarchy is written before any blocked-by
// edge.
func aBulkFileJudgesAnUpdatesBlockedByOnTheHierarchyItEndsWith(t *testing.T, ctx context.Context, st storage.Store, clk *clock) {
	for _, reversed := range []bool{false, true} {
		t.Run(fmt.Sprintf("reversed=%t", reversed), func(t *testing.T) {
			home := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("home"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
			away := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("away"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
			x := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("x"), Lane: storage.DefaultLane, Topic: "core", ParentID: home.ID})
			y := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("y"), Lane: storage.DefaultLane, Topic: "core", ParentID: home.ID})
			specs := []storage.BulkIssueSpec{
				{ID: x.ID.Raw(), BlockedBy: blockedBy(y.ID)},
				{ID: y.ID.Raw(), Parent: ptr(away.ID.Raw())},
			}
			if reversed {
				slices.Reverse(specs)
			}

			if _, err := st.BulkApply(ctx, prefix, "ada", specs); err != nil {
				t.Fatalf("BulkApply error = %v", err)
			}
			assertStrings(t, "x's blockers", blockersOf(t, ctx, st, x.ID), []model.ID{y.ID})
			assertStrings(t, "y's parents", parentsOf(t, ctx, st, y.ID), []model.ID{away.ID})

			z := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("z"), Lane: storage.DefaultLane, Topic: "core", ParentID: away.ID})
			into := []storage.BulkIssueSpec{
				{ID: x.ID.Raw(), BlockedBy: blockedBy(y.ID, z.ID)},
				{ID: z.ID.Raw(), Parent: ptr(home.ID.Raw())},
			}
			if reversed {
				slices.Reverse(into)
			}
			_, err := st.BulkApply(ctx, prefix, "ada", into)
			if err == nil || !strings.Contains(err.Error(), storage.SameEpicBlocksRejectionMessage) {
				t.Fatalf("BulkApply moving z in beside x = %v, want the blocked_by inside one epic refused", err)
			}
			assertStrings(t, "x's blockers after the refusal", blockersOf(t, ctx, st, x.ID), []model.ID{y.ID})
			assertStrings(t, "z's parents after the refusal", parentsOf(t, ctx, st, z.ID), []model.ID{away.ID})
		})
	}
}
