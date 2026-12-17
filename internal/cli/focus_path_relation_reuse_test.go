package cli

import (
	"context"
	"reflect"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// countingGraphSource wraps a store and records every subject id handed to
// GetRelationsByIDs (with multiplicity). It lets a test assert a read path's
// query behavior without inspecting code shape: which subjects reach the store,
// and how often. Every other method passes straight through — only relation
// loads are the contract under test.
type countingGraphSource struct {
	storage.Store
	fetched  []model.ID
	graphs   int
	listings int
}

func (c *countingGraphSource) ReadIssueGraph(ctx context.Context) (storage.IssueGraph, error) {
	c.graphs++
	return c.Store.ReadIssueGraph(ctx)
}

func (c *countingGraphSource) ListIssues(ctx context.Context, filter storage.ListIssuesFilter) ([]model.Issue, error) {
	c.listings++
	return c.Store.ListIssues(ctx, filter)
}

func (c *countingGraphSource) GetRelationsByIDs(ctx context.Context, ids []model.ID) (map[model.ID]storage.IssueRelations, error) {
	c.fetched = append(c.fetched, ids...)
	return c.Store.GetRelationsByIDs(ctx, ids)
}

// liveFocusGoals is the focus goals among st's live issues, as a gather
// hands them to the walk.
func liveFocusGoals(t *testing.T, ctx context.Context, st storage.Store) []model.Issue {
	t.Helper()
	live, err := st.ListIssues(ctx, storage.ListIssuesFilter{Statuses: storage.CategoryCriteria(model.CategoryNotStarted, model.CategoryActive)})
	if err != nil {
		t.Fatalf("ListIssues error = %v", err)
	}
	return focusGoals(live)
}

// storeFocusPath is the focus path over st's live goals, read through st.
func storeFocusPath(t *testing.T, ctx context.Context, st storage.Store) (map[model.ID]model.ID, error) {
	t.Helper()
	return fetchFocusPathGoals(ctx, liveFocusGoals(t, ctx, st), st.GetRelationsByIDs)
}

func (c *countingGraphSource) fetchCounts() map[model.ID]int {
	counts := make(map[model.ID]int, len(c.fetched))
	for _, id := range c.fetched {
		counts[id]++
	}
	return counts
}

// The focus-path walk must reuse relations the listing pipeline already fetched
// and must never re-query a subject within a single walk. This is observed
// behaviorally by counting the subject ids handed to GetRelationsByIDs:
//   - no subject is fetched more than once per walk (the per-walk memo dedups
//     subjects that recur across BFS levels — here the focused epic is both a
//     frontier subject and, a level later, a parent-epic subject), and
//   - subjects donated through the seed are never fetched at all (the listing
//     pipeline's relations are reused),
//
// while the derived path map is identical seeded vs unseeded — the seed is a
// transparent performance hint, not a behavior change.
func TestFocusPathWalkReusesFetchedRelations(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)

	// A focused epic with two children, the later depending on the earlier, gives
	// a multi-level walk: frontier [epic] -> children [c1, c2], whose parent-epic
	// fetch re-references the epic one level after it was first loaded.
	epic := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Focused epic"), Lane: storage.DefaultLane, Topic: "goal", IssueType: "epic",
	})
	c1 := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Step 1"), Lane: storage.DefaultLane, Topic: "goal", IssueType: "task", ParentID: epic.ID,
	})
	c2 := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Step 2"), Lane: storage.DefaultLane, Topic: "goal", IssueType: "task", ParentID: epic.ID,
	})
	h.addDependencyWithinEpic(c2.ID, c1.ID)
	h.setLabels(epic.ID, FocusLabel)

	// Unseeded walk: the canonical result, and proof the memo fetches each
	// recurring subject at most once within one walk.
	bare := &countingGraphSource{Store: h.ap.Store}
	wantPath, err := fetchFocusPathGoals(h.ctx, liveFocusGoals(t, h.ctx, h.ap.Store), bare.GetRelationsByIDs)
	if err != nil {
		t.Fatalf("fetchFocusPathGoals(unseeded) error = %v", err)
	}
	for id, n := range bare.fetchCounts() {
		if n > 1 {
			t.Fatalf("subject %s fetched %d times in one walk; the per-walk memo must fetch each subject at most once", id, n)
		}
	}

	// Seeded walk: donate the relations the listing pipeline already holds for the
	// epic and its children. Every walk subject is covered, so none must reach the
	// store.
	seed, err := h.ap.Store.GetRelationsByIDs(h.ctx, []model.ID{epic.ID, c1.ID, c2.ID})
	if err != nil {
		t.Fatalf("GetRelationsByIDs(seed) error = %v", err)
	}
	seeded := &countingGraphSource{Store: h.ap.Store}
	gotPath, err := fetchFocusPathGoals(h.ctx, liveFocusGoals(t, h.ctx, h.ap.Store), seeded.GetRelationsByIDs, seed)
	if err != nil {
		t.Fatalf("fetchFocusPathGoals(seeded) error = %v", err)
	}
	counts := seeded.fetchCounts()
	for id := range seed {
		if counts[id] != 0 {
			t.Fatalf("seeded subject %s re-fetched %d times; donated relations must be reused, not re-queried", id, counts[id])
		}
	}
	if len(seeded.fetched) != 0 {
		t.Fatalf("seeded walk fetched %v; with every subject donated the store must not be hit", seeded.fetched)
	}

	// Transparency: the seed changes which subjects are fetched, never the derived
	// path map.
	if !reflect.DeepEqual(wantPath, gotPath) {
		t.Fatalf("seeded path = %v, unseeded path = %v; the seed must not change the result", gotPath, wantPath)
	}
}

// One gather of the workable queue reads the store's graph once and asks the
// store for nothing else: the readiness pass and the focus walk both read
// their relations, and the walk its goals, from that graph. A walk that listed
// its goals from the store, as it once did, shows here as a listing; the
// blocker, an epic with no children, puts the walk past the focused epic.
func TestWorkableQueueReadsTheStoreOnce(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	goal := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Focused epic"), Lane: storage.DefaultLane, Topic: "goal", IssueType: "epic",
	})
	h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Step"), Lane: storage.DefaultLane, Topic: "goal", IssueType: "task", ParentID: goal.ID,
	})
	gate := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Empty gate"), Lane: storage.DefaultLane, Topic: "gate", IssueType: "epic",
	})
	h.addDependency(goal.ID, gate.ID)
	h.setLabels(goal.ID, FocusLabel)

	// The gate must be on the walk, or the test exercises nothing.
	path, err := storeFocusPath(t, h.ctx, h.ap.Store)
	if err != nil {
		t.Fatalf("fetchFocusPathGoals error = %v", err)
	}
	if path[gate.ID] != goal.ID {
		t.Fatalf("focus path = %v; the walk must reach gate %s from goal %s", path, gate.ID, goal.ID)
	}

	counting := &countingGraphSource{Store: h.ap.Store}
	ap := *h.ap
	ap.Store = counting
	if _, err := gatherWorkableQueue(h.ctx, runEnv(t), &ap); err != nil {
		t.Fatalf("gatherWorkableQueue error = %v", err)
	}
	if counting.graphs != 1 || counting.listings != 0 || len(counting.fetched) != 0 {
		t.Fatalf("one gather read %d graphs, listed %d times and loaded relations for %v; want one graph read and nothing else", counting.graphs, counting.listings, counting.fetched)
	}
}
