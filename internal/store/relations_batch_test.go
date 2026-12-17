package store

import (
	"context"
	"testing"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// GetRelationsByIDs must return, for every subject, the same structural edges
// GetIssueDetail resolves — it is the batch form of the same query, so the two
// cannot disagree.
func TestGetRelationsByIDsMatchesIssueDetail(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)

	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic"), Lane: storage.DefaultLane, Topic: "rel", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}
	childA, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Child A"), Lane: storage.DefaultLane, Topic: "rel", IssueType: "task", Priority: 0, ParentID: epic.ID, Placement: storage.RankBottom})
	if err != nil {
		t.Fatalf("CreateIssue(childA) error = %v", err)
	}
	childB, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Child B"), Lane: storage.DefaultLane, Topic: "rel", IssueType: "task", Priority: 0, ParentID: epic.ID, Placement: storage.RankBottom})
	if err != nil {
		t.Fatalf("CreateIssue(childB) error = %v", err)
	}
	// The dependency endpoints live under a second epic, so the subject
	// epic's children stay exactly the two the spot-check below counts.
	other, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Other"), Lane: storage.DefaultLane, Topic: "rel", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(other) error = %v", err)
	}
	upstream, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Upstream"), Lane: storage.DefaultLane, Topic: "rel", IssueType: "task", Priority: 0, ParentID: other.ID})
	if err != nil {
		t.Fatalf("CreateIssue(upstream) error = %v", err)
	}
	downstream, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Downstream"), Lane: storage.DefaultLane, Topic: "rel", IssueType: "task", Priority: 0, ParentID: other.ID})
	if err != nil {
		t.Fatalf("CreateIssue(downstream) error = %v", err)
	}
	peer, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Peer"), Lane: storage.DefaultLane, Topic: "rel", IssueType: "task", Priority: 0, ParentID: other.ID})
	if err != nil {
		t.Fatalf("CreateIssue(peer) error = %v", err)
	}
	// childA depends on upstream; downstream depends on childA; childA related-to peer.
	mustRelate(t, ctx, st, childA.ID, upstream.ID, "blocked-by")
	mustRelate(t, ctx, st, downstream.ID, childA.ID, "blocked-by")
	mustRelate(t, ctx, st, childA.ID, peer.ID, "related-to")

	subjects := []model.ID{epic.ID, childA.ID, childB.ID}
	rels, err := st.GetRelationsByIDs(ctx, append(subjects, "test-nonexistent"))
	if err != nil {
		t.Fatalf("GetRelationsByIDs() error = %v", err)
	}

	if _, ok := rels["test-nonexistent"]; ok {
		t.Errorf("a subject that does not exist must be absent from the result, got a bundle")
	}

	for _, id := range subjects {
		rel, ok := rels[id]
		if !ok {
			t.Fatalf("subject %s missing from batch result", id)
		}
		detail, err := st.GetIssueDetail(ctx, id)
		if err != nil {
			t.Fatalf("GetIssueDetail(%s) error = %v", id, err)
		}
		if rel.Issue.ID != detail.Issue.ID {
			t.Errorf("%s: Issue.ID = %q, want %q", id, rel.Issue.ID, detail.Issue.ID)
		}
		assertSameIDs(t, id.Raw()+" Children", rel.Children, detail.Children)
		assertSameIDs(t, id.Raw()+" BlockedBy", rel.BlockedBy, detail.BlockedBy)
		assertSameIDs(t, id.Raw()+" Blocks", rel.Blocks, detail.Blocks)
		if (rel.Parent == nil) != (detail.Parent == nil) {
			t.Errorf("%s: Parent nil-ness differs (batch %v, detail %v)", id, rel.Parent, detail.Parent)
		}
		if rel.Parent != nil && detail.Parent != nil && rel.Parent.ID != detail.Parent.ID {
			t.Errorf("%s: Parent.ID = %q, want %q", id, rel.Parent.ID, detail.Parent.ID)
		}
	}

	// Spot-check the wiring the consumers actually read.
	if got := rels[epic.ID].Children; len(got) != 2 || got[0].ID != childA.ID || got[1].ID != childB.ID {
		t.Errorf("epic children = %v, want [%s %s] in rank order", ids(got), childA.ID, childB.ID)
	}
	if got := rels[childA.ID].BlockedBy; len(got) != 1 || got[0].ID != upstream.ID {
		t.Errorf("childA BlockedBy = %v, want [%s]", ids(got), upstream.ID)
	}
	if got := rels[childA.ID].Blocks; len(got) != 1 || got[0].ID != downstream.ID {
		t.Errorf("childA Blocks = %v, want [%s]", ids(got), downstream.ID)
	}
}

func mustRelate(t *testing.T, ctx context.Context, st *Store, src, dst model.ID, relType model.RelationType) {
	t.Helper()
	if _, err := st.AddRelation(ctx, storage.AddRelationInput{SrcID: src, DstID: dst, Type: relType, CreatedBy: "tester"}); err != nil {
		t.Fatalf("AddRelation(%s %s->%s) error = %v", relType, src, dst, err)
	}
}

func assertSameIDs(t *testing.T, label string, got, want []model.Issue) {
	t.Helper()
	gotIDs, wantIDs := ids(got), ids(want)
	if len(gotIDs) != len(wantIDs) {
		t.Errorf("%s: ids = %v, want %v", label, gotIDs, wantIDs)
		return
	}
	for i := range gotIDs {
		if gotIDs[i] != wantIDs[i] {
			t.Errorf("%s: ids = %v, want %v", label, gotIDs, wantIDs)
			return
		}
	}
}

func ids(issues []model.Issue) []model.ID {
	out := make([]model.ID, len(issues))
	for i, issue := range issues {
		out[i] = issue.ID
	}
	return out
}

// mergeRelations reunifies the two per-endpoint-column queries: each relation
// once, created_at ascending. The dedupe leg is load-bearing on every real
// backlog — an edge between two subjects arrives from both queries — and a
// duplicate here becomes a duplicated child in every bucketed view downstream.
func TestMergeRelationsDedupesAndOrders(t *testing.T) {
	t.Parallel()
	at := func(sec int) time.Time { return time.Date(2026, 8, 25, 0, 0, sec, 0, time.UTC) }
	edge := func(src, dst model.ID, relType model.RelationType, created time.Time) model.Relation {
		return model.Relation{SrcID: src, DstID: dst, Type: relType, CreatedAt: created}
	}
	shared := edge("epic-1", "epic-1.2", model.RelParentChild, at(1))
	srcOnly := edge("epic-1", "outside-a", model.RelParentChild, at(3))
	dstOnly := edge("outside-b", "epic-1.2", model.RelBlockedBy, at(0))
	// Same timestamp as shared: order must still be deterministic, by key.
	tied := edge("epic-1", "epic-1.2", model.RelBlockedBy, at(1))

	got := mergeRelations(
		[]model.Relation{shared, srcOnly, tied},
		[]model.Relation{dstOnly, shared, tied},
	)

	want := []model.Relation{dstOnly, tied, shared, srcOnly}
	if len(got) != len(want) {
		t.Fatalf("merged %d relations, want %d: %v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("merged[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}
