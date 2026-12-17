package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/storage/storagetest"
)

func openIssueStore(t testing.TB, ctx context.Context) *Store {
	t.Helper()
	st, err := Open(ctx, testEnv(), testStderr(), migratedDoltDir(t), "test-workspace-id")
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(func() {
		_ = st.Close()
	})
	return st
}

func issueIDs(issues []model.Issue) []model.ID {
	ids := make([]model.ID, 0, len(issues))
	for _, issue := range issues {
		ids = append(ids, issue.ID)
	}
	return ids
}

func containsIssueID(issues []model.Issue, id model.ID) bool {
	for _, issue := range issues {
		if issue.ID == id {
			return true
		}
	}
	return false
}

func TestStoreCreateEpicAndRelations(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Renderer cleanup"), Lane: storage.DefaultLane, Topic: "renderer", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue epic error = %v", err)
	}
	child, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Move pass validation"), Lane: storage.DefaultLane, Topic: "renderer", IssueType: "task", Priority: 0, ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue child error = %v", err)
	}
	// A sub-epic: a leaf may wait on the sub-epic beside it, where an edge
	// between two leaves of one epic is refused.
	related, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Guard shared buffers"), Lane: storage.DefaultLane, Topic: "renderer", IssueType: "epic", Priority: 0, ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue related error = %v", err)
	}
	if _, err := st.AddRelation(ctx, storage.AddRelationInput{SrcID: child.ID, DstID: related.ID, Type: "blocked-by", CreatedBy: "tester"}); err != nil {
		t.Fatalf("AddRelation blocks error = %v", err)
	}
	if _, err := st.AddRelation(ctx, storage.AddRelationInput{SrcID: child.ID, DstID: related.ID, Type: "related-to", CreatedBy: "tester"}); err != nil {
		t.Fatalf("AddRelation related-to error = %v", err)
	}
	if _, _, err := st.AddComment(ctx, storage.AddCommentInput{IssueID: child.ID, Body: storagetest.CommentBody(t, "Need compile boundary first."), CreatedBy: "tester"}); err != nil {
		t.Fatalf("AddComment error = %v", err)
	}
	detail, err := st.GetIssueDetail(ctx, child.ID)
	if err != nil {
		t.Fatalf("GetIssueDetail error = %v", err)
	}
	if detail.Parent == nil || detail.Parent.ID != epic.ID {
		t.Fatalf("parent = %#v, want %s", detail.Parent, epic.ID)
	}
	if len(detail.BlockedBy) != 1 || detail.BlockedBy[0].ID != related.ID {
		t.Fatalf("blocked_by = %#v, want %s", detail.BlockedBy, related.ID)
	}
	if len(detail.Related) != 1 || detail.Related[0].ID != related.ID {
		t.Fatalf("related = %#v, want %s", detail.Related, related.ID)
	}
	if len(detail.Comments) != 1 {
		t.Fatalf("comments len = %d, want 1", len(detail.Comments))
	}
	export, err := st.Export(ctx)
	if err != nil {
		t.Fatalf("Export error = %v", err)
	}
	if export.WorkspaceID != "test-workspace-id" {
		t.Fatalf("workspace_id = %q", export.WorkspaceID)
	}
	if len(export.Issues) != 3 {
		t.Fatalf("issues len = %d, want 3", len(export.Issues))
	}
}

func TestEpicLifecycleCapabilitiesAndProgress(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Container"), Lane: storage.DefaultLane, Topic: "life", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}
	openLeaf, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Open leaf"), Lane: storage.DefaultLane, Topic: "life", IssueType: "task", Priority: 0, ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue(open leaf) error = %v", err)
	}
	closedLeaf, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Closed leaf"), Lane: storage.DefaultLane, Topic: "life", IssueType: "task", Priority: 0, ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue(closed leaf) error = %v", err)
	}
	if _, err := st.Apply(ctx, closedLeaf.ID, storage.Change{Action: model.Start{Assignee: "tester"}, Actor: "tester"}); err != nil {
		t.Fatalf("Apply(start) error = %v", err)
	}
	if _, err := st.Apply(ctx, closedLeaf.ID, storage.Change{Action: model.Done{}, Actor: "tester"}); err != nil {
		t.Fatalf("Apply(done) error = %v", err)
	}
	leaf, err := st.GetIssue(ctx, openLeaf.ID)
	if err != nil {
		t.Fatalf("GetIssue(open leaf) error = %v", err)
	}
	if leaf.Capabilities().Status == nil {
		t.Fatalf("leaf Capabilities().Status = nil, want owned status")
	}
	loadedEpic, err := st.GetIssue(ctx, epic.ID)
	if err != nil {
		t.Fatalf("GetIssue(epic) error = %v", err)
	}
	if loadedEpic.Capabilities().Status != nil {
		t.Fatalf("epic Capabilities().Status = %#v, want nil", loadedEpic.Capabilities().Status)
	}
	progress := loadedEpic.Progress()
	if progress.NotStarted != 1 || progress.Finished != 1 || progress.Total != 2 {
		t.Fatalf("epic Progress() = %#v, want not_started=1 finished=1 total=2", progress)
	}
	issues, err := st.ListIssues(ctx, storage.ListIssuesFilter{})
	if err != nil {
		t.Fatalf("ListIssues() error = %v", err)
	}
	if !containsIssueID(issues, epic.ID) {
		t.Fatalf("ListIssues() ids=%v, want epic %s included", issueIDs(issues), epic.ID)
	}
}

// The one real-invariant rejection in the target-state model: transitioning a
// container whose children are not all done. The assertion is on the typed
// category (ContainerActionError + live unfinished count), not the prose.
// [LAW:behavior-not-structure]
func TestTransitionEpicRejectsWithUnfinishedChildCount(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Container"), Lane: storage.DefaultLane, Topic: "reject", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}
	children := make([]model.Issue, 2)
	for i := range children {
		child, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Child"), Lane: storage.DefaultLane, Topic: "reject", IssueType: "task", Priority: 0, ParentID: epic.ID})
		if err != nil {
			t.Fatalf("CreateIssue(child %d) error = %v", i, err)
		}
		children[i] = child
	}

	for _, action := range []model.StatusAction{model.Close{Outcome: model.Wontfix{}}, model.Done{}, model.Reopen{}} {
		_, err := st.Apply(ctx, epic.ID, storage.Change{Action: action, Actor: "tester"})
		var containerErr model.ContainerActionError
		if !errors.As(err, &containerErr) {
			t.Fatalf("Apply(epic, %s) error = %v, want model.ContainerActionError", action.Name(), err)
		}
		if containerErr.Unfinished() != len(children) {
			t.Fatalf("Apply(epic, %s) unfinished = %d, want %d", action.Name(), containerErr.Unfinished(), len(children))
		}
		if containerErr.ID != epic.ID {
			t.Fatalf("Apply(epic, %s) rejection names %q, want %q", action.Name(), containerErr.ID, epic.ID)
		}
	}
	// The claiming start (which carries an assignee) must also reject containers.
	_, startErr := st.Apply(ctx, epic.ID, storage.Change{Action: model.Start{Assignee: "tester"}, Actor: "tester"})
	var containerStartErr model.ContainerActionError
	if !errors.As(startErr, &containerStartErr) {
		t.Fatalf("Apply(start epic) error = %v, want model.ContainerActionError", startErr)
	}
	if containerStartErr.Unfinished() != len(children) {
		t.Fatalf("Apply(start epic) unfinished = %d, want %d", containerStartErr.Unfinished(), len(children))
	}

	for _, child := range children {
		if _, err := st.Apply(ctx, child.ID, storage.Change{Action: model.Done{}, Actor: "tester"}); err != nil {
			t.Fatalf("Apply(child done) error = %v", err)
		}
	}

	// All children done: the unfinished-children rejection must stop firing.
	_, err = st.Apply(ctx, epic.ID, storage.Change{Action: model.Done{}, Actor: "tester"})
	var containerErr model.ContainerActionError
	if !errors.As(err, &containerErr) {
		t.Fatalf("Apply(epic, close) after children done error = %v, want model.ContainerActionError", err)
	}
	if containerErr.Unfinished() != 0 {
		t.Fatalf("Apply(epic, close) after children done unfinished = %d, want 0 (rejection must reflect live child state)", containerErr.Unfinished())
	}
}

// Epic state is derived from children; ListIssues filters by that derived state
// rather than the dead i.status DB column. This regression test pins the three
// epic shapes against the canonical default and explicit status filters.
func TestListIssuesStatusFilterUsesDerivedEpicState(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)

	openEpic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("All open"), Lane: storage.DefaultLane, Topic: "derived", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(openEpic) error = %v", err)
	}
	if _, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Open child"), Lane: storage.DefaultLane, Topic: "derived", IssueType: "task", Priority: 0, ParentID: openEpic.ID}); err != nil {
		t.Fatalf("CreateIssue(openEpic child) error = %v", err)
	}

	mixedEpic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Mixed children"), Lane: storage.DefaultLane, Topic: "derived", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(mixedEpic) error = %v", err)
	}
	if _, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Mixed open"), Lane: storage.DefaultLane, Topic: "derived", IssueType: "task", Priority: 0, ParentID: mixedEpic.ID}); err != nil {
		t.Fatalf("CreateIssue(mixedEpic open child) error = %v", err)
	}
	mixedClosedChild, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Mixed closed"), Lane: storage.DefaultLane, Topic: "derived", IssueType: "task", Priority: 0, ParentID: mixedEpic.ID})
	if err != nil {
		t.Fatalf("CreateIssue(mixedEpic closed child) error = %v", err)
	}
	if _, err := st.Apply(ctx, mixedClosedChild.ID, storage.Change{Action: model.Start{Assignee: "tester"}, Actor: "tester"}); err != nil {
		t.Fatalf("Apply(mixed closed start) error = %v", err)
	}
	if _, err := st.Apply(ctx, mixedClosedChild.ID, storage.Change{Action: model.Done{}, Actor: "tester"}); err != nil {
		t.Fatalf("Apply(mixed closed done) error = %v", err)
	}

	closedEpic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("All closed"), Lane: storage.DefaultLane, Topic: "derived", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(closedEpic) error = %v", err)
	}
	closedChild, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Closed child"), Lane: storage.DefaultLane, Topic: "derived", IssueType: "task", Priority: 0, ParentID: closedEpic.ID})
	if err != nil {
		t.Fatalf("CreateIssue(closedEpic child) error = %v", err)
	}
	if _, err := st.Apply(ctx, closedChild.ID, storage.Change{Action: model.Start{Assignee: "tester"}, Actor: "tester"}); err != nil {
		t.Fatalf("Apply(closed child start) error = %v", err)
	}
	if _, err := st.Apply(ctx, closedChild.ID, storage.Change{Action: model.Done{}, Actor: "tester"}); err != nil {
		t.Fatalf("Apply(closed child done) error = %v", err)
	}

	cases := []struct {
		name     string
		statuses []storage.StatusCriterion
		want     map[model.ID]bool
	}{
		{name: "not started and active", statuses: storage.CategoryCriteria(model.CategoryNotStarted, model.CategoryActive), want: map[model.ID]bool{openEpic.ID: true, mixedEpic.ID: true, closedEpic.ID: false}},
		{name: "not started only", statuses: storage.CategoryCriteria(model.CategoryNotStarted), want: map[model.ID]bool{openEpic.ID: true, mixedEpic.ID: false, closedEpic.ID: false}},
		{name: "active only", statuses: storage.CategoryCriteria(model.CategoryActive), want: map[model.ID]bool{openEpic.ID: false, mixedEpic.ID: true, closedEpic.ID: false}},
		{name: "finished only", statuses: storage.CategoryCriteria(model.CategoryFinished), want: map[model.ID]bool{openEpic.ID: false, mixedEpic.ID: false, closedEpic.ID: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			issues, err := st.ListIssues(ctx, storage.ListIssuesFilter{Statuses: tc.statuses, IssueTypes: []model.IssueType{model.TypeEpic}})
			if err != nil {
				t.Fatalf("ListIssues(%v) error = %v", tc.statuses, err)
			}
			got := map[model.ID]bool{}
			for _, issue := range issues {
				got[issue.ID] = true
			}
			for id, expect := range tc.want {
				if got[id] != expect {
					t.Fatalf("ListIssues(%v) epic %s present=%v, want %v (got ids=%v)", tc.statuses, id, got[id], expect, issueIDs(issues))
				}
			}
		})
	}
}

func TestFixRankInversionsConvergesWhenDependencyBlocksMultipleIssues(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "rank", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}

	dependentA, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Dependent A"), Lane: storage.DefaultLane, Topic: "rank", IssueType: "task", Priority: 0, Placement: storage.RankBottom, ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue(dependentA) error = %v", err)
	}
	dependentB, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Dependent B"), Lane: storage.DefaultLane, Topic: "rank", IssueType: "task", Priority: 0, Placement: storage.RankBottom, ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue(dependentB) error = %v", err)
	}
	blocker, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Shared blocker"), Lane: storage.DefaultLane, Topic: "rank", IssueType: "task", Priority: 0, Placement: storage.RankBottom, ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue(blocker) error = %v", err)
	}

	storagetest.StoreBlocksWithinEpic(t, ctx, st, "test", dependentA.ID, blocker.ID)
	storagetest.StoreBlocksWithinEpic(t, ctx, st, "test", dependentB.ID, blocker.ID)

	before, err := st.Doctor(ctx)
	if err != nil {
		t.Fatalf("Doctor(before) error = %v", err)
	}
	if before.RankInversions != 2 {
		t.Fatalf("Doctor(before).RankInversions = %d, want 2", before.RankInversions)
	}

	fixed, err := st.FixRankInversions(ctx)
	if err != nil {
		t.Fatalf("FixRankInversions() error = %v", err)
	}
	if fixed != 1 {
		t.Fatalf("FixRankInversions() fixed = %d, want 1 (one dependency issue reranked)", fixed)
	}

	after, err := st.Doctor(ctx)
	if err != nil {
		t.Fatalf("Doctor(after) error = %v", err)
	}
	if after.RankInversions != 0 {
		t.Fatalf("Doctor(after).RankInversions = %d, want 0", after.RankInversions)
	}
}

func TestFixRankInversionsConvergesWhenPassCreatesNewInversion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "rank", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}

	dependent, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Dependent"), Lane: storage.DefaultLane, Topic: "rank", IssueType: "task", Priority: 0, Placement: storage.RankBottom, ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue(dependent) error = %v", err)
	}
	upstream, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Upstream blocker"), Lane: storage.DefaultLane, Topic: "rank", IssueType: "task", Priority: 0, Placement: storage.RankBottom, ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue(upstream) error = %v", err)
	}
	blocker, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Middle blocker"), Lane: storage.DefaultLane, Topic: "rank", IssueType: "task", Priority: 0, Placement: storage.RankBottom, ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue(blocker) error = %v", err)
	}

	storagetest.StoreBlocksWithinEpic(t, ctx, st, "test", dependent.ID, blocker.ID)
	storagetest.StoreBlocksWithinEpic(t, ctx, st, "test", blocker.ID, upstream.ID)

	before, err := st.Doctor(ctx)
	if err != nil {
		t.Fatalf("Doctor(before) error = %v", err)
	}
	if before.RankInversions != 1 {
		t.Fatalf("Doctor(before).RankInversions = %d, want 1", before.RankInversions)
	}

	fixed, err := st.FixRankInversions(ctx)
	if err != nil {
		t.Fatalf("FixRankInversions() error = %v", err)
	}
	if fixed < 1 {
		t.Fatalf("FixRankInversions() fixed = %d, want >= 1", fixed)
	}

	after, err := st.Doctor(ctx)
	if err != nil {
		t.Fatalf("Doctor(after) error = %v", err)
	}
	if after.RankInversions != 0 {
		t.Fatalf("Doctor(after).RankInversions = %d, want 0", after.RankInversions)
	}
}

// dst.status is NULL for epic dependencies (state lives in the AllOf
// lifecycle, not the column), so a `dst.status != 'closed'` filter evaluates
// NULL as not-true and silently excludes every blocks-edge pointing at an open
// epic — Doctor would report 0 inversions and --fix would be a no-op.
func TestFixRankInversionsDetectsEpicDependency(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	home, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "rank", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(home) error = %v", err)
	}

	dependent, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Release"), Lane: storage.DefaultLane, Topic: "rank", IssueType: "task", Priority: 0, Placement: storage.RankBottom, ParentID: home.ID})
	if err != nil {
		t.Fatalf("CreateIssue(dependent) error = %v", err)
	}
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Blocking epic"), Lane: storage.DefaultLane, Topic: "rank", IssueType: "epic", Priority: 1, Placement: storage.RankBottom})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}
	if _, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic child"), Lane: storage.DefaultLane, Topic: "rank", IssueType: "task", Priority: 0, ParentID: epic.ID, Placement: storage.RankBottom}); err != nil {
		t.Fatalf("CreateIssue(epic child) error = %v", err)
	}
	if _, err := st.RankToBottom(ctx, epic.ID); err != nil {
		t.Fatalf("RankToBottom(epic) error = %v", err)
	}
	if _, err := st.AddRelation(ctx, storage.AddRelationInput{SrcID: dependent.ID, DstID: epic.ID, Type: "blocked-by", CreatedBy: "tester"}); err != nil {
		t.Fatalf("AddRelation(dependent blocks epic) error = %v", err)
	}

	before, err := st.Doctor(ctx)
	if err != nil {
		t.Fatalf("Doctor(before) error = %v", err)
	}
	if before.RankInversions != 1 {
		t.Fatalf("Doctor(before).RankInversions = %d, want 1 (epic dependency ranked below dependent)", before.RankInversions)
	}

	fixed, err := st.FixRankInversions(ctx)
	if err != nil {
		t.Fatalf("FixRankInversions() error = %v", err)
	}
	if fixed != 1 {
		t.Fatalf("FixRankInversions() fixed = %d, want 1", fixed)
	}

	after, err := st.Doctor(ctx)
	if err != nil {
		t.Fatalf("Doctor(after) error = %v", err)
	}
	if after.RankInversions != 0 {
		t.Fatalf("Doctor(after).RankInversions = %d, want 0", after.RankInversions)
	}
}

func TestFixRankInversionsIgnoresClosedEpic(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	home, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "rank", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(home) error = %v", err)
	}

	dependent, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Dependent"), Lane: storage.DefaultLane, Topic: "rank", IssueType: "task", Priority: 0, Placement: storage.RankBottom, ParentID: home.ID})
	if err != nil {
		t.Fatalf("CreateIssue(dependent) error = %v", err)
	}
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Closed epic"), Lane: storage.DefaultLane, Topic: "rank", IssueType: "epic", Priority: 1, Placement: storage.RankBottom})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}
	child, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Closed child"), Lane: storage.DefaultLane, Topic: "rank", IssueType: "task", Priority: 0, ParentID: epic.ID, Placement: storage.RankBottom})
	if err != nil {
		t.Fatalf("CreateIssue(epic child) error = %v", err)
	}
	if _, err := st.Apply(ctx, child.ID, storage.Change{Action: model.Start{Assignee: "tester"}, Actor: "tester"}); err != nil {
		t.Fatalf("Apply(child start) error = %v", err)
	}
	if _, err := st.Apply(ctx, child.ID, storage.Change{Action: model.Done{}, Actor: "tester"}); err != nil {
		t.Fatalf("Apply(child done) error = %v", err)
	}
	if _, err := st.RankToBottom(ctx, epic.ID); err != nil {
		t.Fatalf("RankToBottom(epic) error = %v", err)
	}
	if _, err := st.AddRelation(ctx, storage.AddRelationInput{SrcID: dependent.ID, DstID: epic.ID, Type: "blocked-by", CreatedBy: "tester"}); err != nil {
		t.Fatalf("AddRelation(dependent blocks epic) error = %v", err)
	}

	report, err := st.Doctor(ctx)
	if err != nil {
		t.Fatalf("Doctor() error = %v", err)
	}
	if report.RankInversions != 0 {
		t.Fatalf("Doctor().RankInversions = %d, want 0 (closed epic dependency is not a live inversion)", report.RankInversions)
	}
}

func TestFixRankInversionsIgnoresDeletedIssues(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "rank", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}

	dependent, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Dependent"), Lane: storage.DefaultLane, Topic: "rank", IssueType: "task", Priority: 0, Placement: storage.RankBottom, ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue(dependent) error = %v", err)
	}
	blocker, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Blocker"), Lane: storage.DefaultLane, Topic: "rank", IssueType: "task", Priority: 0, Placement: storage.RankBottom, ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue(blocker) error = %v", err)
	}
	storagetest.StoreBlocksWithinEpic(t, ctx, st, "test", dependent.ID, blocker.ID)
	if _, err := st.Apply(ctx, blocker.ID, storage.Change{Action: model.Delete{}, Reason: "removed", Actor: "tester"}); err != nil {
		t.Fatalf("Apply(delete blocker) error = %v", err)
	}

	report, err := st.Doctor(ctx)
	if err != nil {
		t.Fatalf("Doctor() error = %v", err)
	}
	if report.RankInversions != 0 {
		t.Fatalf("Doctor().RankInversions = %d, want 0 for deleted issues", report.RankInversions)
	}
	fixed, err := st.FixRankInversions(ctx)
	if err != nil {
		t.Fatalf("FixRankInversions() error = %v", err)
	}
	if fixed != 0 {
		t.Fatalf("FixRankInversions() fixed = %d, want 0 for deleted issues", fixed)
	}
}

// A child has at most one parent. That cardinality must hold no matter which
// write path created the edge — including AddRelation, reachable via 'lit dep
// add --type parent-child', not only SetParent. Adding a second parent-child
// edge for a child must replace the first, leaving exactly one parent edge, so a
// two-parent child is unrepresentable.
func TestAddRelationEnforcesSingleParentCardinality(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)

	epicA, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic A"), Lane: storage.DefaultLane, Topic: "cardinality", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(epicA) error = %v", err)
	}
	epicB, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic B"), Lane: storage.DefaultLane, Topic: "cardinality", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(epicB) error = %v", err)
	}
	// The child is born under a third epic, so both edges below go through
	// AddRelation and the create's own edge is not the one being replaced.
	birth, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Birth epic"), Lane: storage.DefaultLane, Topic: "cardinality", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(birth) error = %v", err)
	}
	child, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Child"), Lane: storage.DefaultLane, Topic: "cardinality", IssueType: "task", Priority: 0, ParentID: birth.ID})
	if err != nil {
		t.Fatalf("CreateIssue(child) error = %v", err)
	}

	if _, err := st.AddRelation(ctx, storage.AddRelationInput{SrcID: child.ID, DstID: epicA.ID, Type: "parent-child", CreatedBy: "tester"}); err != nil {
		t.Fatalf("AddRelation(child parent-child epicA) error = %v", err)
	}
	// A second parent-child edge through AddRelation.
	if _, err := st.AddRelation(ctx, storage.AddRelationInput{SrcID: child.ID, DstID: epicB.ID, Type: "parent-child", CreatedBy: "tester"}); err != nil {
		t.Fatalf("AddRelation(child parent-child epicB) error = %v", err)
	}

	// Counting the edges, not the scalar parent, is what gives the test teeth:
	// the read layer keeps the last edge, so a two-parent child looks fine via
	// detail.Parent while still corrupting epic membership / rank derivation.
	parentEdges, err := st.ListRelationsForIssue(ctx, child.ID, model.RelParentChild)
	if err != nil {
		t.Fatalf("ListRelationsForIssue error = %v", err)
	}
	if len(parentEdges) != 1 {
		t.Fatalf("parent-child edges = %d, want 1 (single-parent cardinality)", len(parentEdges))
	}
	if parentEdges[0].DstID != epicB.ID {
		t.Fatalf("parent = %s, want %s (second edge replaces the first)", parentEdges[0].DstID, epicB.ID)
	}

	// AddRelation and SetParent are the same single-valued write: the surviving
	// edge is identical whichever method set the parent.
	detail, err := st.GetIssueDetail(ctx, child.ID)
	if err != nil {
		t.Fatalf("GetIssueDetail error = %v", err)
	}
	if detail.Parent == nil || detail.Parent.ID != epicB.ID {
		t.Fatalf("detail.Parent = %#v, want %s", detail.Parent, epicB.ID)
	}
}

// A blocks cycle has no valid rank order, so the only durable fix is to keep
// it from existing. AddRelation rejects the edge that would close the loop.
func TestAddRelationRejectsBlocksCycle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "cycle", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}

	a, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A"), Lane: storage.DefaultLane, Topic: "cycle", IssueType: "task", Priority: 0, ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue(A) error = %v", err)
	}
	// B sits in an epic of its own: between two leaves of one epic a
	// blocked-by edge is refused whether or not it closes a cycle.
	other, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Other epic"), Lane: storage.DefaultLane, Topic: "cycle", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(other epic) error = %v", err)
	}
	b, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("B"), Lane: storage.DefaultLane, Topic: "cycle", IssueType: "task", Priority: 0, ParentID: other.ID})
	if err != nil {
		t.Fatalf("CreateIssue(B) error = %v", err)
	}
	if _, err := st.AddRelation(ctx, storage.AddRelationInput{SrcID: a.ID, DstID: b.ID, Type: "blocked-by", CreatedBy: "tester"}); err != nil {
		t.Fatalf("AddRelation(A blocks B) error = %v", err)
	}
	if _, err := st.AddRelation(ctx, storage.AddRelationInput{SrcID: b.ID, DstID: a.ID, Type: "blocked-by", CreatedBy: "tester"}); err == nil {
		t.Fatal("AddRelation(B blocks A) = nil, want cycle rejection")
	} else if !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("AddRelation(B blocks A) error = %v, want cycle rejection", err)
	}

	report, err := st.Doctor(ctx)
	if err != nil {
		t.Fatalf("Doctor() error = %v", err)
	}
	if len(report.DependencyCycle) != 0 {
		t.Fatalf("Doctor().DependencyCycle = %v, want empty (cycle never persisted)", report.DependencyCycle)
	}
}

// The cycle guard must follow transitive precedence, not just the direct edge:
// A->B->C means adding C->A closes a 3-cycle.
func TestAddRelationRejectsTransitiveBlocksCycle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	// Each issue sits in an epic of its own: between two leaves of one epic a
	// blocked-by edge is refused whether or not it closes a cycle.
	mk := func(title string) model.ID {
		epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle(title + " epic"), Lane: storage.DefaultLane, Topic: "cycle", IssueType: "epic", Priority: 1})
		if err != nil {
			t.Fatalf("CreateIssue(%s epic) error = %v", title, err)
		}
		issue, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle(title), Lane: storage.DefaultLane, Topic: "cycle", IssueType: "task", Priority: 0, ParentID: epic.ID})
		if err != nil {
			t.Fatalf("CreateIssue(%s) error = %v", title, err)
		}
		return issue.ID
	}
	a, b, c := mk("A"), mk("B"), mk("C")
	if _, err := st.AddRelation(ctx, storage.AddRelationInput{SrcID: a, DstID: b, Type: "blocked-by", CreatedBy: "tester"}); err != nil {
		t.Fatalf("AddRelation(A blocks B) error = %v", err)
	}
	if _, err := st.AddRelation(ctx, storage.AddRelationInput{SrcID: b, DstID: c, Type: "blocked-by", CreatedBy: "tester"}); err != nil {
		t.Fatalf("AddRelation(B blocks C) error = %v", err)
	}
	if _, err := st.AddRelation(ctx, storage.AddRelationInput{SrcID: c, DstID: a, Type: "blocked-by", CreatedBy: "tester"}); err == nil {
		t.Fatal("AddRelation(C blocks A) = nil, want transitive cycle rejection")
	} else if !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("AddRelation(C blocks A) error = %v, want transitive cycle rejection", err)
	}
}

func TestAddRelationRejectsSelfBlock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "cycle", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}
	a, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A"), Lane: storage.DefaultLane, Topic: "cycle", IssueType: "task", Priority: 0, ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue(A) error = %v", err)
	}
	if _, err := st.AddRelation(ctx, storage.AddRelationInput{SrcID: a.ID, DstID: a.ID, Type: "blocked-by", CreatedBy: "tester"}); err == nil {
		t.Fatal("AddRelation(A blocks A) = nil, want self-block rejection")
	}
}

// Cycles that slip past AddRelation (e.g. bulk import, which bypasses the
// interactive guard) must be diagnosable. Doctor names the cycle and
// FixRankInversions refuses with a message that names its members, because no
// rank order satisfies a cycle and there is nothing else useful to say.
func TestDoctorAndFixDetectImportedBlocksCycle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "cycle", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}

	a, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A"), Lane: storage.DefaultLane, Topic: "cycle", IssueType: "task", Priority: 0, ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue(A) error = %v", err)
	}
	b, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("B"), Lane: storage.DefaultLane, Topic: "cycle", IssueType: "task", Priority: 0, ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue(B) error = %v", err)
	}
	// Insert the mutually-blocking pair directly, simulating data that entered
	// through a path that does not run the AddRelation cycle guard.
	for _, e := range [][2]model.ID{{a.ID, b.ID}, {b.ID, a.ID}} {
		if _, err := st.db.ExecContext(ctx,
			`INSERT INTO relations(src_id, dst_id, type, created_at, created_by) VALUES (?, ?, 'blocked-by', ?, 'import')`,
			e[0], e[1], time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			t.Fatalf("seed cyclic edge %v error = %v", e, err)
		}
	}

	report, err := st.Doctor(ctx)
	if err != nil {
		t.Fatalf("Doctor() error = %v", err)
	}
	if len(report.DependencyCycle) == 0 {
		t.Fatal("Doctor().DependencyCycle is empty, want the cyclic members")
	}

	_, err = st.FixRankInversions(ctx)
	if err == nil {
		t.Fatal("FixRankInversions() = nil, want actionable cycle error")
	}
	if !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("FixRankInversions() error = %v, want it to name the cycle", err)
	}
}

func TestStoreRejectsInvalidIssueType(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	if _, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Bad"), Lane: storage.DefaultLane, Topic: "bad", IssueType: "weird", Priority: 0}); err == nil {
		t.Fatal("expected invalid issue type error")
	}
}

func TestStoreCreateIssueRequiresTopic(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "bad", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}
	if _, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Bad"), Lane: storage.DefaultLane, IssueType: "task", Priority: 0, ParentID: epic.ID}); err == nil {
		t.Fatal("expected missing topic error")
	} else if !strings.Contains(err.Error(), "topic is required") {
		t.Fatalf("CreateIssue() error = %v, want missing topic validation", err)
	}
}

// The top-level id shape belongs to an epic: only an epic is created without a
// parent, and a leaf's id hangs under its epic's (see
// TestCreateIssueChildIDsKeepParentageAndAreDistinct).
func TestStoreCreateIssueUsesBeadsCompatibleIDFormat(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)

	issue, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Renderer cleanup"), Lane: storage.DefaultLane,
		Description: "Normalize issue IDs with beads.",
		Topic:       "renderer",
		IssueType:   "epic",
		Priority:    1,
	})
	if err != nil {
		t.Fatalf("CreateIssue() error = %v", err)
	}

	re := regexp.MustCompile(`^test-renderer-[0-9a-z]{3,8}$`)
	if !re.MatchString(issue.ID.Raw()) {
		t.Fatalf("issue.ID = %q, want test-renderer-<3-8 base36 chars>", issue.ID)
	}
	if issue.Topic != "renderer" {
		t.Fatalf("issue.Topic = %q, want renderer", issue.Topic)
	}
}

func TestStorePromptRoundTripCreateUpdateAndSearch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "renderer", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}

	created, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Render the cube"), Lane: storage.DefaultLane,
		Description: "Standard scene fixture.",
		Prompt:      "Run the renderer at 1024x768 and assert no NaNs in the depth buffer.",
		Topic:       "renderer",
		IssueType:   "task",
		Priority:    0,
		ParentID:    epic.ID,
	})
	if err != nil {
		t.Fatalf("CreateIssue() error = %v", err)
	}
	if created.Prompt == "" {
		t.Fatalf("created.Prompt is empty; want preserved through CreateIssue")
	}

	got, err := st.GetIssue(ctx, created.ID)
	if err != nil {
		t.Fatalf("GetIssue() error = %v", err)
	}
	if got.Prompt != created.Prompt {
		t.Fatalf("GetIssue prompt = %q, want %q", got.Prompt, created.Prompt)
	}

	newPrompt := "Re-run with --headless and capture screenshot to /tmp/out.png"
	updated, err := st.Apply(ctx, created.ID, storage.Change{Fields: storage.UpdateIssueInput{Prompt: &newPrompt}})
	if err != nil {
		t.Fatalf("Apply() error = %v", err)
	}
	if updated.Issue.Prompt != newPrompt {
		t.Fatalf("Apply prompt = %q, want %q", updated.Issue.Prompt, newPrompt)
	}

	matches, err := st.ListIssues(ctx, storage.ListIssuesFilter{SearchTerms: []string{"headless"}})
	if err != nil {
		t.Fatalf("ListIssues(search) error = %v", err)
	}
	found := false
	for _, m := range matches {
		if m.ID == created.ID {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("search for prompt-only term did not return %q", created.ID)
	}

	cleared := ""
	cleared2, err := st.Apply(ctx, created.ID, storage.Change{Fields: storage.UpdateIssueInput{Prompt: &cleared}})
	if err != nil {
		t.Fatalf("Apply(clear prompt) error = %v", err)
	}
	if cleared2.Issue.Prompt != "" {
		t.Fatalf("Apply(clear) prompt = %q, want empty", cleared2.Issue.Prompt)
	}
}

func TestCreateIssueNormalizesAndClampsConfiguredPrefix(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)

	// An epic, since the prefix opens a top-level id and only an epic holds one.
	issue, err := st.CreateIssue(ctx, storage.CreateIssueInput{
		Title:     storage.MustParseTitle("renderer cleanup"),
		Lane:      storage.DefaultLane,
		Topic:     "renderer",
		IssueType: "epic",
		Priority:  1,
		Prefix:    "Renderer Platform Team",
	})
	if err != nil {
		t.Fatalf("CreateIssue() error = %v", err)
	}
	if !strings.HasPrefix(issue.ID.Raw(), "renderer-pla-") {
		t.Fatalf("issue.ID = %q, want it to start with %q", issue.ID, "renderer-pla-")
	}
}

func TestNewIssueIDCollisionsAdvanceNonce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)

	createdAt := time.Date(2026, 3, 19, 12, 0, 0, 0, time.UTC)
	tx, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("BeginTx() error = %v", err)
	}
	defer tx.Rollback()

	firstID, err := newIssueID(ctx, tx, "test", "parser", "Duplicate title", "Duplicate description", "links", createdAt, "")
	if err != nil {
		t.Fatalf("newIssueID(first) error = %v", err)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO issues(
		id, title, description, status_name, priority, issue_type, topic, assignee, created_at, updated_at, closed_at, archived_at, deleted_at
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, NULL, NULL)`,
		firstID, "Duplicate title", "Duplicate description", "open", 1, "task", "parser", "", createdAt.Format(time.RFC3339Nano), createdAt.Format(time.RFC3339Nano))
	if err != nil {
		t.Fatalf("insert first issue error = %v", err)
	}

	secondID, err := newIssueID(ctx, tx, "test", "parser", "Duplicate title", "Duplicate description", "links", createdAt, "")
	if err != nil {
		t.Fatalf("newIssueID(second) error = %v", err)
	}
	if secondID == firstID {
		t.Fatalf("secondID = %q, want collision fallback to choose a different ID than %q", secondID, firstID)
	}
}

// A child id numbered by a count over local rows would stand in for every row
// that exists anywhere, so two disconnected stores holding the same siblings
// would compute the same next id. Parentage is what a child id must carry,
// asserted here; that it carries no computable position is asserted against
// two real stores by TestTwoDisconnectedStoresMintDistinctChildIDs.
// [LAW:behavior-not-structure]
func TestCreateIssueChildIDsKeepParentageAndAreDistinct(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)

	parent, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Renderer cleanup"), Lane: storage.DefaultLane,
		Topic:     "renderer",
		IssueType: "epic",
		Priority:  1,
	})
	if err != nil {
		t.Fatalf("CreateIssue(parent) error = %v", err)
	}

	newChild := func(title string) model.Issue {
		t.Helper()
		child, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test",
			Title: storage.MustParseTitle(title), Lane: storage.DefaultLane,
			Topic:     "renderer",
			ParentID:  parent.ID,
			IssueType: "task",
			Priority:  0,
		})
		if err != nil {
			t.Fatalf("CreateIssue(%s) error = %v", title, err)
		}
		return child
	}
	childOne := newChild("Fix first race")
	childTwo := newChild("Fix second race")

	// Parentage still rides the id, which is what every reader of an id's shape
	// keys on — the top-level population count excludes ids carrying a dot.
	for _, child := range []model.Issue{childOne, childTwo} {
		suffix, ok := strings.CutPrefix(child.ID.Raw(), parent.ID.Raw()+".")
		if !ok {
			t.Fatalf("child id = %q, want it to hang under %q", child.ID, parent.ID)
		}
		if suffix == "" || strings.Contains(suffix, ".") {
			t.Fatalf("child id = %q, want exactly one segment under the parent", child.ID)
		}
	}
	if childOne.ID == childTwo.ID {
		t.Fatalf("both children minted %q", childOne.ID)
	}

	// Parentage is read back from the relation, not parsed out of the id.
	detail, err := st.GetIssueDetail(ctx, childTwo.ID)
	if err != nil {
		t.Fatalf("GetIssueDetail(childTwo) error = %v", err)
	}
	if detail.Parent == nil || detail.Parent.ID != parent.ID {
		t.Fatalf("detail.Parent = %#v, want %q", detail.Parent, parent.ID)
	}
}

// A count over LIVE rows would free the highest slot when that child is hard
// deleted, so a brand new, unrelated ticket would land on the deleted one's id
// and inherit its ancestry as evidence. A content hash does not hand the freed
// id to the next create; landing there again takes a hash coincidence, which
// is what this asserts does not happen for an ordinary pair.
func TestCreateIssueDoesNotReuseADeletedChildID(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)

	parent, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Sync hardening"), Lane: storage.DefaultLane, Topic: "sync", IssueType: "epic",
	})
	if err != nil {
		t.Fatalf("CreateIssue(parent) error = %v", err)
	}
	first, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Retry the fetch"), Lane: storage.DefaultLane, Topic: "sync", ParentID: parent.ID, IssueType: "task",
	})
	if err != nil {
		t.Fatalf("CreateIssue(first) error = %v", err)
	}

	// Hard delete, the way an import delta removes a row: the id leaves the table
	// entirely rather than being tombstoned.
	export, err := st.Export(ctx)
	if err != nil {
		t.Fatalf("Export() error = %v", err)
	}
	keptIssues := export.Issues[:0]
	for _, issue := range export.Issues {
		if issue.ID != first.ID {
			keptIssues = append(keptIssues, issue)
		}
	}
	export.Issues = keptIssues
	keptRelations := export.Relations[:0]
	for _, rel := range export.Relations {
		if rel.SrcID != first.ID && rel.DstID != first.ID {
			keptRelations = append(keptRelations, rel)
		}
	}
	export.Relations = keptRelations
	keptEvents := export.Events[:0]
	for _, event := range export.Events {
		if event.IssueID != first.ID {
			keptEvents = append(keptEvents, event)
		}
	}
	export.Events = keptEvents
	if _, err := st.ReplaceFromExport(ctx, export); err != nil {
		t.Fatalf("ReplaceFromExport() error = %v", err)
	}
	if _, err := st.GetIssue(ctx, first.ID); err == nil {
		t.Fatalf("%q survived the delete; this test's premise is that its id is free", first.ID)
	}

	second, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Name the lock holder"), Lane: storage.DefaultLane, Topic: "sync", ParentID: parent.ID, IssueType: "task",
	})
	if err != nil {
		t.Fatalf("CreateIssue(second) error = %v", err)
	}
	if second.ID == first.ID {
		t.Fatalf("the new ticket reoccupied %q; a freed id must stay unreachable, or ancestry stops being evidence", first.ID)
	}
}

func TestStoreListIssuesSupportsAdvancedFilters(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "renderer", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}

	issueA, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Renderer contract cleanup"), Lane: storage.DefaultLane,
		Description: "Fix the renderer contract for draw prep.",
		Topic:       "renderer",
		IssueType:   "task",
		Priority:    1,
		Assignee:    "bmf",
		Labels:      []string{"renderer", "contract"},
		ParentID:    epic.ID,
	})
	if err != nil {
		t.Fatalf("CreateIssue issueA error = %v", err)
	}
	issueB, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Fluid defaults"), Lane: storage.DefaultLane,
		Description: "Tune the fluid presets.",
		Topic:       "fluid",
		IssueType:   "feature",
		Priority:    0,
		Assignee:    "e-prawn",
		ParentID:    epic.ID,
	})
	if err != nil {
		t.Fatalf("CreateIssue issueB error = %v", err)
	}
	if _, _, err := st.AddComment(ctx, storage.AddCommentInput{IssueID: issueA.ID, Body: storagetest.CommentBody(t, "Need compiler contract first."), CreatedBy: "bmf"}); err != nil {
		t.Fatalf("AddComment() error = %v", err)
	}

	now := time.Now().UTC()
	before := now.Add(-time.Hour)
	after := now.Add(time.Hour)
	hasComments := true
	issues, err := st.ListIssues(ctx, storage.ListIssuesFilter{
		Statuses:      storage.CategoryCriteria(model.CategoryNotStarted),
		IssueTypes:    []model.IssueType{model.TypeTask},
		Assignees:     []string{"bmf"},
		SearchTerms:   []string{"renderer", "draw prep"},
		IDs:           []model.ID{issueA.ID, issueB.ID},
		LabelsAll:     []string{"renderer"},
		HasComments:   &hasComments,
		UpdatedAfter:  &before,
		UpdatedBefore: &after,
	})
	if err != nil {
		t.Fatalf("ListIssues() error = %v", err)
	}
	if len(issues) != 1 || issues[0].ID != issueA.ID {
		t.Fatalf("issues = %#v", issues)
	}
}

func TestCreateIssuePlacement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "place", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}

	// Default placement (zero value) appends, so a run of creates keeps the
	// order it was authored in without anyone naming a placement.
	first, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("First"), Lane: storage.DefaultLane, Topic: "place", IssueType: "task", ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue(first) error = %v", err)
	}
	second, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Second"), Lane: storage.DefaultLane, Topic: "place", IssueType: "task", ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue(second) error = %v", err)
	}
	// Explicit top placement promotes ahead of everything.
	promoted, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Promoted"), Lane: storage.DefaultLane, Topic: "place", IssueType: "task", Placement: storage.RankTop, ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue(promoted) error = %v", err)
	}

	// The three share one frame, the epic, so the epic's children are the
	// order a placement lands in.
	issues, err := st.ListIssues(ctx, storage.ListIssuesFilter{ParentIDs: []model.ID{epic.ID}})
	if err != nil {
		t.Fatalf("ListIssues(epic) error = %v", err)
	}
	got := issueIDs(issues)
	want := []model.ID{promoted.ID, first.ID, second.ID}
	if model.JoinIDs(got, ",") != model.JoinIDs(want, ",") {
		t.Fatalf("rank order = %#v, want %#v (creation order by default, RankTop promoted to front)", got, want)
	}
}

func TestStoreListByParentDefaultsToRankOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)

	parent, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Parent"), Lane: storage.DefaultLane, Topic: "tree", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(parent) error = %v", err)
	}
	childA, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Child A"), Lane: storage.DefaultLane, Topic: "tree", IssueType: "task", Priority: 0, Placement: storage.RankBottom, ParentID: parent.ID})
	if err != nil {
		t.Fatalf("CreateIssue(childA) error = %v", err)
	}
	childB, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Child B"), Lane: storage.DefaultLane, Topic: "tree", IssueType: "task", Priority: 0, Placement: storage.RankBottom, ParentID: parent.ID})
	if err != nil {
		t.Fatalf("CreateIssue(childB) error = %v", err)
	}
	children, err := st.ListIssues(ctx, storage.ListIssuesFilter{ParentIDs: []model.ID{parent.ID}})
	if err != nil {
		t.Fatalf("ListIssues(parent) error = %v", err)
	}
	if got, want := issueIDs(children), []model.ID{childA.ID, childB.ID}; model.JoinIDs(got, ",") != model.JoinIDs(want, ",") {
		t.Fatalf("ListIssues(parent) ids = %#v, want %#v", got, want)
	}
}

func TestStoreGetIssueDetailDefaultsRelatedIssueGroupsToRankOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)

	// main is an epic, since it has children; its dependencies, blockers and
	// peers are leaves of one other epic, created bottom-to-bottom so that
	// creation order is their rank order.
	main, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Main"), Lane: storage.DefaultLane, Topic: "order", IssueType: "epic", Priority: 1, Placement: storage.RankBottom})
	if err != nil {
		t.Fatalf("CreateIssue(main) error = %v", err)
	}
	pool, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Pool epic"), Lane: storage.DefaultLane, Topic: "order", IssueType: "epic", Priority: 1, Placement: storage.RankBottom})
	if err != nil {
		t.Fatalf("CreateIssue(pool) error = %v", err)
	}
	depA, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Dependency A"), Lane: storage.DefaultLane, Topic: "order", IssueType: "task", Priority: 1, ParentID: pool.ID, Placement: storage.RankBottom})
	if err != nil {
		t.Fatalf("CreateIssue(depA) error = %v", err)
	}
	depB, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Dependency B"), Lane: storage.DefaultLane, Topic: "order", IssueType: "task", Priority: 1, ParentID: pool.ID, Placement: storage.RankBottom})
	if err != nil {
		t.Fatalf("CreateIssue(depB) error = %v", err)
	}
	blockedA, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Blocked A"), Lane: storage.DefaultLane, Topic: "order", IssueType: "task", Priority: 1, ParentID: pool.ID, Placement: storage.RankBottom})
	if err != nil {
		t.Fatalf("CreateIssue(blockedA) error = %v", err)
	}
	blockedB, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Blocked B"), Lane: storage.DefaultLane, Topic: "order", IssueType: "task", Priority: 1, ParentID: pool.ID, Placement: storage.RankBottom})
	if err != nil {
		t.Fatalf("CreateIssue(blockedB) error = %v", err)
	}
	childA, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Child A"), Lane: storage.DefaultLane, Topic: "order", IssueType: "task", Priority: 1, ParentID: main.ID, Placement: storage.RankBottom})
	if err != nil {
		t.Fatalf("CreateIssue(childA) error = %v", err)
	}
	childB, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Child B"), Lane: storage.DefaultLane, Topic: "order", IssueType: "task", Priority: 1, ParentID: main.ID, Placement: storage.RankBottom})
	if err != nil {
		t.Fatalf("CreateIssue(childB) error = %v", err)
	}
	relatedA, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Related A"), Lane: storage.DefaultLane, Topic: "order", IssueType: "task", Priority: 1, ParentID: pool.ID, Placement: storage.RankBottom})
	if err != nil {
		t.Fatalf("CreateIssue(relatedA) error = %v", err)
	}
	relatedB, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Related B"), Lane: storage.DefaultLane, Topic: "order", IssueType: "task", Priority: 1, ParentID: pool.ID, Placement: storage.RankBottom})
	if err != nil {
		t.Fatalf("CreateIssue(relatedB) error = %v", err)
	}

	if _, err := st.AddRelation(ctx, storage.AddRelationInput{SrcID: main.ID, DstID: depB.ID, Type: "blocked-by", CreatedBy: "tester"}); err != nil {
		t.Fatalf("AddRelation(main->depB) error = %v", err)
	}
	if _, err := st.AddRelation(ctx, storage.AddRelationInput{SrcID: main.ID, DstID: depA.ID, Type: "blocked-by", CreatedBy: "tester"}); err != nil {
		t.Fatalf("AddRelation(main->depA) error = %v", err)
	}
	if _, err := st.AddRelation(ctx, storage.AddRelationInput{SrcID: blockedB.ID, DstID: main.ID, Type: "blocked-by", CreatedBy: "tester"}); err != nil {
		t.Fatalf("AddRelation(blockedB->main) error = %v", err)
	}
	if _, err := st.AddRelation(ctx, storage.AddRelationInput{SrcID: blockedA.ID, DstID: main.ID, Type: "blocked-by", CreatedBy: "tester"}); err != nil {
		t.Fatalf("AddRelation(blockedA->main) error = %v", err)
	}
	if _, err := st.AddRelation(ctx, storage.AddRelationInput{SrcID: main.ID, DstID: relatedB.ID, Type: "related-to", CreatedBy: "tester"}); err != nil {
		t.Fatalf("AddRelation(main<->relatedB) error = %v", err)
	}
	if _, err := st.AddRelation(ctx, storage.AddRelationInput{SrcID: main.ID, DstID: relatedA.ID, Type: "related-to", CreatedBy: "tester"}); err != nil {
		t.Fatalf("AddRelation(main<->relatedA) error = %v", err)
	}

	detail, err := st.GetIssueDetail(ctx, main.ID)
	if err != nil {
		t.Fatalf("GetIssueDetail() error = %v", err)
	}
	if got, want := issueIDs(detail.BlockedBy), []model.ID{depA.ID, depB.ID}; model.JoinIDs(got, ",") != model.JoinIDs(want, ",") {
		t.Fatalf("BlockedBy ids = %#v, want %#v", got, want)
	}
	if got, want := issueIDs(detail.Blocks), []model.ID{blockedA.ID, blockedB.ID}; model.JoinIDs(got, ",") != model.JoinIDs(want, ",") {
		t.Fatalf("Blocks ids = %#v, want %#v", got, want)
	}
	if got, want := issueIDs(detail.Children), []model.ID{childA.ID, childB.ID}; model.JoinIDs(got, ",") != model.JoinIDs(want, ",") {
		t.Fatalf("Children ids = %#v, want %#v", got, want)
	}
	if got, want := issueIDs(detail.Related), []model.ID{relatedA.ID, relatedB.ID}; model.JoinIDs(got, ",") != model.JoinIDs(want, ",") {
		t.Fatalf("Related ids = %#v, want %#v", got, want)
	}
}

func TestStoreLabelsAreWritableFirstClassData(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "renderer", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}

	issue, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Renderer cleanup"), Lane: storage.DefaultLane,
		Topic:     "renderer",
		IssueType: "task",
		Priority:  1,
		Labels:    []string{"Renderer", "gpu"},
		ParentID:  epic.ID,
	})
	if err != nil {
		t.Fatalf("CreateIssue() error = %v", err)
	}
	if len(issue.Labels) != 2 || issue.Labels[0] != "gpu" || issue.Labels[1] != "renderer" {
		t.Fatalf("issue.Labels = %#v", issue.Labels)
	}

	added, err := st.Apply(ctx, issue.ID, storage.AddLabel{Name: "contracts", Actor: "tester"})
	if err != nil {
		t.Fatalf("AddLabel() error = %v", err)
	}
	if labels := added.Issue.Labels; len(labels) != 3 {
		t.Fatalf("labels after add = %#v", labels)
	}

	updated, err := st.Apply(ctx, issue.ID, storage.Change{Fields: storage.UpdateIssueInput{Labels: &[]string{"critical", "renderer"}}})
	if err != nil {
		t.Fatalf("Apply() error = %v", err)
	}
	if len(updated.Issue.Labels) != 2 || updated.Issue.Labels[0] != "critical" || updated.Issue.Labels[1] != "renderer" {
		t.Fatalf("updated.Labels = %#v", updated.Issue.Labels)
	}

	removed, err := st.Apply(ctx, issue.ID, storage.RemoveLabel{Name: "critical"})
	if err != nil {
		t.Fatalf("RemoveLabel() error = %v", err)
	}
	if labels := removed.Issue.Labels; len(labels) != 1 || labels[0] != "renderer" {
		t.Fatalf("labels after remove = %#v", labels)
	}

	detail, err := st.GetIssueDetail(ctx, issue.ID)
	if err != nil {
		t.Fatalf("GetIssueDetail() error = %v", err)
	}
	if len(detail.Issue.Labels) != 1 || detail.Issue.Labels[0] != "renderer" {
		t.Fatalf("detail.Issue.Labels = %#v", detail.Issue.Labels)
	}

	export, err := st.Export(ctx)
	if err != nil {
		t.Fatalf("Export() error = %v", err)
	}
	if len(export.Labels) != 1 || export.Labels[0].Name != "renderer" {
		t.Fatalf("export.Labels = %#v", export.Labels)
	}
}

func issueWithStatus(t *testing.T, issue model.Issue, status model.StatusName) model.Issue {
	t.Helper()
	hydrated, err := model.HydrateStatus(issue, model.StatusView{Value: status}, model.DefaultStatuses())
	if err != nil {
		t.Fatalf("HydrateStatus() error = %v", err)
	}
	return hydrated
}

func TestReplaceFromExport(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "renderer", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}

	issue, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Renderer cleanup"), Lane: storage.DefaultLane, Topic: "renderer", IssueType: "task", Priority: 1, ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue() error = %v", err)
	}

	export := model.Export{
		Version:     1,
		WorkspaceID: "foreign-workspace",
		ExportedAt:  time.Now().UTC(),
		Issues: []model.Issue{issueWithStatus(t, model.Issue{
			ID:          "issue-replaced",
			Title:       "Imported issue",
			Description: "from file sync",
			Priority:    0,
			IssueType:   "task",
			Labels:      model.Texts([]string{"imported"}),
			CreatedAt:   time.Now().UTC(),
			UpdatedAt:   time.Now().UTC(),
		}, "open"), {
			ID:        "issue-home",
			Title:     "Home",
			IssueType: "epic",
			CreatedAt: time.Now().UTC(),
			UpdatedAt: time.Now().UTC(),
		}},
		// Every ticket but an epic lives inside one, so the task carries its
		// epic; a restore would otherwise move it under the unfiled epic.
		Relations: []model.Relation{{SrcID: "issue-replaced", DstID: "issue-home", Type: model.RelParentChild, CreatedAt: time.Now().UTC(), CreatedBy: "sync"}},
		Labels: []model.Label{{
			IssueID:   "issue-replaced",
			Name:      "imported",
			CreatedAt: time.Now().UTC(),
			CreatedBy: "sync",
		}},
		Events: []model.IssueEvent{{
			ID:        "evt-1",
			IssueID:   "issue-replaced",
			Action:    "created",
			Reason:    "imported from sync",
			Actor:     "sync",
			CreatedAt: time.Now().UTC(),
			Changes: []model.FieldChange{
				{Field: "status", From: "", To: "open"},
			},
		}},
	}
	replacement, err := st.ReplaceFromExport(ctx, export)
	if err != nil {
		t.Fatalf("ReplaceFromExport() error = %v", err)
	}
	landing := replacement.Landing
	if len(landing.Rehomed) != 0 {
		t.Fatalf("rehomed = %+v, want nothing: the task is inside its epic", landing.Rehomed)
	}

	replaced := getIssueOrFatal(t, ctx, st, "issue-replaced")
	if len(replaced.Labels) != 1 || replaced.Labels[0] != "imported" {
		t.Fatalf("labels = %#v", replaced.Labels)
	}

	if _, err := st.GetIssue(ctx, issue.ID); err == nil {
		t.Fatalf("expected original issue %s to be replaced", issue.ID)
	}
}

func TestIssueLifecycleTracksReasonHistory(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "renderer", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}

	issue, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Renderer cleanup"), Lane: storage.DefaultLane, Topic: "renderer", IssueType: "task", Priority: 1, ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue() error = %v", err)
	}
	closed, err := st.Apply(ctx, issue.ID, storage.Change{Action: model.Close{Outcome: model.Wontfix{}}, Actor: "tester", Reason: "done"})
	if err != nil {
		t.Fatalf("Apply(close) error = %v", err)
	}
	if closed.Issue.StatusName() != "closed" || closed.Issue.ClosedAtValue() == nil {
		t.Fatalf("closed = %#v", closed.Issue)
	}
	reopened, err := st.Apply(ctx, issue.ID, storage.Change{Action: model.Reopen{}, Actor: "tester", Reason: "follow-up work"})
	if err != nil {
		t.Fatalf("Apply(reopen) error = %v", err)
	}
	if reopened.Issue.StatusName() != "open" || reopened.Issue.ClosedAtValue() != nil {
		t.Fatalf("reopened = %#v", reopened.Issue)
	}
	archived, err := st.Apply(ctx, issue.ID, storage.Change{Action: model.Archive{}, Reason: "inactive", Actor: "tester"})
	if err != nil {
		t.Fatalf("Apply(archive) error = %v", err)
	}
	if _, ok := archived.Issue.Retention().(model.Archived); !ok {
		t.Fatalf("archived = %#v", archived.Issue)
	}

	// The archived leaf leaves the default listing; its epic, still live, is
	// all that remains.
	activeIssues, err := st.ListIssues(ctx, storage.ListIssuesFilter{})
	if err != nil {
		t.Fatalf("ListIssues() error = %v", err)
	}
	if len(activeIssues) != 1 || activeIssues[0].ID != epic.ID {
		t.Fatalf("activeIssues = %#v, want only the epic %s", issueIDs(activeIssues), epic.ID)
	}

	allIssues, err := st.ListIssues(ctx, storage.ListIssuesFilter{IncludeArchived: true})
	if err != nil {
		t.Fatalf("ListIssues(include archived) error = %v", err)
	}
	if len(allIssues) != 2 || !containsIssueID(allIssues, issue.ID) {
		t.Fatalf("allIssues = %#v, want the epic and the archived %s", issueIDs(allIssues), issue.ID)
	}

	detail, err := st.GetIssueDetail(ctx, issue.ID)
	if err != nil {
		t.Fatalf("GetIssueDetail() error = %v", err)
	}
	if len(detail.Events) != 4 {
		t.Fatalf("events = %#v", detail.Events)
	}
	if detail.Events[1].Action != "close" || detail.Events[1].Reason != "done" {
		t.Fatalf("events[1] = %#v", detail.Events[1])
	}
	if detail.Events[2].Action != "reopen" || detail.Events[2].Reason != "follow-up work" {
		t.Fatalf("events[2] = %#v", detail.Events[2])
	}
	if detail.Events[3].Action != "archive" || detail.Events[3].Reason != "inactive" {
		t.Fatalf("events[3] = %#v", detail.Events[3])
	}
	// archive event records archived_at flip but NOT a fake status row.
	archiveChanges := detail.Events[3].Changes
	if len(archiveChanges) != 1 || archiveChanges[0].Field != "archived_at" {
		t.Fatalf("archive event changes = %#v; want one archived_at row, no status row", archiveChanges)
	}
}

func TestCloseTransitionAllowsEmptyReason(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "triage", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}

	issue, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("No reason needed"), Lane: storage.DefaultLane, Topic: "triage", IssueType: "task", Priority: 1, ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue() error = %v", err)
	}
	closed, err := st.Apply(ctx, issue.ID, storage.Change{Action: model.Close{Outcome: model.Obsolete{}}, Actor: "tester"})
	if err != nil {
		t.Fatalf("Apply(close, empty reason) error = %v", err)
	}
	if closed.Issue.StatusName() != "closed" {
		t.Fatalf("closed.StatusName() = %q, want closed", closed.Issue.StatusName())
	}
	detail, err := st.GetIssueDetail(ctx, issue.ID)
	if err != nil {
		t.Fatalf("GetIssueDetail() error = %v", err)
	}
	if len(detail.Events) != 2 {
		t.Fatalf("events = %#v", detail.Events)
	}
	if detail.Events[1].Action != "close" || detail.Events[1].Reason != "" {
		t.Fatalf("events[1] = %#v (want action=close reason=\"\")", detail.Events[1])
	}
}

// TestApplyEveryTargetStateRecordsOneEvent exercises the 3x3-minus-diagonal
// of the target-state lifecycle: each of the six non-identity (from -> to)
// pairs must be reachable by a single Apply call that records exactly one
// event carrying the action's name. Closed is reached via Done — the neutral
// success close `lit done` records. [LAW:behavior-not-structure]
// asserts the contract (one transition per change, the variant's verb), not
// the implementation (no compound action chains, no dispatch table).
func TestApplyEveryTargetStateRecordsOneEvent(t *testing.T) {
	t.Parallel()
	cases := []struct {
		from   model.Category
		action model.StatusAction
		to     model.Category
	}{
		{from: model.CategoryNotStarted, action: model.Start{Assignee: "tester"}, to: model.CategoryActive},
		{from: model.CategoryNotStarted, action: model.Done{}, to: model.CategoryFinished},
		{from: model.CategoryActive, action: model.Reopen{}, to: model.CategoryNotStarted},
		{from: model.CategoryActive, action: model.Done{}, to: model.CategoryFinished},
		{from: model.CategoryFinished, action: model.Reopen{}, to: model.CategoryNotStarted},
		{from: model.CategoryFinished, action: model.Start{Assignee: "tester"}, to: model.CategoryActive},
	}
	for _, tc := range cases {
		t.Run(string(tc.from)+"_to_"+string(tc.to), func(t *testing.T) {
			ctx := context.Background()
			st := openIssueStore(t, ctx)
			epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "lifecycle", IssueType: "epic", Priority: 1})
			if err != nil {
				t.Fatalf("CreateIssue(epic) error = %v", err)
			}
			issue, err := st.CreateIssue(ctx, storage.CreateIssueInput{
				Prefix: "test", Title: storage.MustParseTitle("transition"),
				Lane: storage.DefaultLane, Topic: "lifecycle", IssueType: "task", Priority: 0,
				ParentID: epic.ID,
			})
			if err != nil {
				t.Fatalf("CreateIssue() error = %v", err)
			}
			// Drive the issue into the from-state with separate Apply calls so
			// the setup path is independent of the call under test.
			if tc.from != model.CategoryNotStarted {
				if _, err := st.Apply(ctx, issue.ID, storage.Change{Action: model.Start{Assignee: "setup"}, Actor: "setup"}); err != nil {
					t.Fatalf("setup Apply(start) error = %v", err)
				}
			}
			if tc.from == model.CategoryFinished {
				if _, err := st.Apply(ctx, issue.ID, storage.Change{Action: model.Done{}, Actor: "setup"}); err != nil {
					t.Fatalf("setup Apply(done) error = %v", err)
				}
			}
			before, err := st.GetIssueDetail(ctx, issue.ID)
			if err != nil {
				t.Fatalf("GetIssueDetail(before) error = %v", err)
			}
			eventsBefore := len(before.Events)

			updated, err := st.Apply(ctx, issue.ID, storage.Change{Action: tc.action, Actor: "tester"})
			if err != nil {
				t.Fatalf("Apply(%s -> %s) error = %v", tc.from, tc.to, err)
			}
			if updated.Issue.Category() != tc.to {
				t.Fatalf("updated.Category() = %q, want %q", updated.Issue.Category(), tc.to)
			}

			after, err := st.GetIssueDetail(ctx, issue.ID)
			if err != nil {
				t.Fatalf("GetIssueDetail(after) error = %v", err)
			}
			added := after.Events[eventsBefore:]
			if len(added) != 1 {
				t.Fatalf("Apply(%s -> %s) recorded %d events, want exactly 1: %#v",
					tc.from, tc.to, len(added), added)
			}
			if added[0].Action != string(tc.action.Name()) {
				t.Fatalf("Apply(%s -> %s) action = %q, want %q",
					tc.from, tc.to, added[0].Action, tc.action.Name())
			}
		})
	}
}

// TestApplySameTargetStateStillRecordsEvent asserts that a same-state
// ApplyUpdate that changes the assignee records an event. The Actor on
// issue_events is the audit substrate for "list every agent that interacted
// with this ticket" history queries; suppressing the reclaim event would
// erase the agent's claim from history. `lit start` with a new assignee on an
// already-in_progress issue is the canonical agent-reclaim path — it records a
// start event carrying only the assignee change (no from==to status row;
// history reflects actual mutations).
func TestApplySameTargetStateStillRecordsEvent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "lifecycle", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}
	issue, err := st.CreateIssue(ctx, storage.CreateIssueInput{
		Prefix: "test", Title: storage.MustParseTitle("reclaim via update"),
		Lane: storage.DefaultLane, Topic: "lifecycle", IssueType: "task", Priority: 0,
		ParentID: epic.ID,
	})
	if err != nil {
		t.Fatalf("CreateIssue() error = %v", err)
	}
	if _, err := st.Apply(ctx, issue.ID, storage.Change{Action: model.Start{Assignee: "agent-a"}, Actor: "agent-a"}); err != nil {
		t.Fatalf("setup Apply(start) error = %v", err)
	}
	before, err := st.GetIssueDetail(ctx, issue.ID)
	if err != nil {
		t.Fatalf("GetIssueDetail(before) error = %v", err)
	}
	eventsBefore := len(before.Events)

	if _, err := st.Apply(ctx, issue.ID, storage.Change{
		Action: model.Start{Assignee: "agent-b"},
		Actor:  "agent-b",
	}); err != nil {
		t.Fatalf("Apply(in_progress -> in_progress) error = %v", err)
	}

	after, err := st.GetIssueDetail(ctx, issue.ID)
	if err != nil {
		t.Fatalf("GetIssueDetail(after) error = %v", err)
	}
	added := after.Events[eventsBefore:]
	if len(added) != 1 {
		t.Fatalf("same-state Apply recorded %d events, want exactly 1: %#v", len(added), added)
	}
	if added[0].Action != "start" {
		t.Fatalf("same-state Apply action = %q, want %q (claim must be recorded as start)",
			added[0].Action, "start")
	}
	if added[0].Actor != "agent-b" {
		t.Fatalf("same-state Apply actor = %q, want %q (audit substrate must capture caller)",
			added[0].Actor, "agent-b")
	}
	for _, change := range added[0].Changes {
		if change.Field == "status" {
			t.Fatalf("same-state reclaim recorded a status change row %#v; want assignee-only changes", change)
		}
	}
	reclaimed, err := st.GetIssue(ctx, issue.ID)
	if err != nil {
		t.Fatalf("GetIssue(reclaimed) error = %v", err)
	}
	if got, want := reclaimed.AssigneeValue(), "agent-b"; got.Raw() != want {
		t.Fatalf("reclaimed.AssigneeValue() = %q, want %q (start rewrites assignee even same-state)", got, want)
	}
}

// TestApplySameStateSameAssigneeRecordsNothing pins the other half
// of the same-state policy: a transition whose target state AND resulting
// assignee both match the current row is the documented leaf-state Apply
// no-op — no event, no row write. History reflects actual mutations; the
// diagonal of the 3x3 matrix is silent.
func TestApplySameStateSameAssigneeRecordsNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "lifecycle", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}
	issue, err := st.CreateIssue(ctx, storage.CreateIssueInput{
		Prefix: "test", Title: storage.MustParseTitle("diagonal no-op"),
		Lane: storage.DefaultLane, Topic: "lifecycle", IssueType: "task", Priority: 0,
		ParentID: epic.ID,
	})
	if err != nil {
		t.Fatalf("CreateIssue() error = %v", err)
	}
	if _, err := st.Apply(ctx, issue.ID, storage.Change{Action: model.Start{Assignee: "agent-a"}, Actor: "agent-a"}); err != nil {
		t.Fatalf("setup Apply(start) error = %v", err)
	}
	before, err := st.GetIssueDetail(ctx, issue.ID)
	if err != nil {
		t.Fatalf("GetIssueDetail(before) error = %v", err)
	}

	result, err := st.Apply(ctx, issue.ID, storage.Change{Action: model.Start{Assignee: "agent-a"}, Actor: "agent-a"})
	if err != nil {
		t.Fatalf("Apply(same-state same-assignee start) error = %v, want no-op success", err)
	}
	if result.Issue.StatusName() != "plan" {
		t.Fatalf("result.StatusName() = %q, want plan", result.Issue.StatusName())
	}

	after, err := st.GetIssueDetail(ctx, issue.ID)
	if err != nil {
		t.Fatalf("GetIssueDetail(after) error = %v", err)
	}
	if added := after.Events[len(before.Events):]; len(added) != 0 {
		t.Fatalf("pure no-op recorded %d events, want 0: %#v", len(added), added)
	}
	if !after.Issue.UpdatedAt.Equal(before.Issue.UpdatedAt) {
		t.Fatalf("pure no-op bumped UpdatedAt %v -> %v; want untouched row", before.Issue.UpdatedAt, after.Issue.UpdatedAt)
	}
}

func TestIssueStatusClaimAndDoneAreDeterministic(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "claims", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}

	issue, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Claim me"), Lane: storage.DefaultLane, Topic: "claims", IssueType: "task", Priority: 0, ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue() error = %v", err)
	}
	if issue.StatusName() != "open" {
		t.Fatalf("issue.StatusName() = %q, want open", issue.StatusName())
	}

	started, err := st.Apply(ctx, issue.ID, storage.Change{Action: model.Start{Assignee: "agent-a"}, Actor: "agent-a", Reason: "claim"})
	if err != nil {
		t.Fatalf("Apply(start agent-a) error = %v", err)
	}
	if started.Issue.StatusName() != "plan" {
		t.Fatalf("started.StatusName() = %q, want plan", started.Issue.StatusName())
	}

	// Under the target-state lifecycle, `start --by` is sugar for
	// "set to InProgress + wire --by to the assignee column." A second
	// start on an already-in-progress issue is therefore a same-state claim
	// transfer (assignee column rewritten) rather than a verb-strict
	// rejection. Persistence is the contract — reload from the store to
	// assert the assignee column, since the transition plan returns the
	// pre-Apply lifecycle snapshot.
	if _, err := st.Apply(ctx, issue.ID, storage.Change{Action: model.Start{Assignee: "agent-b"}, Actor: "agent-b", Reason: "competing claim"}); err != nil {
		t.Fatalf("Apply(start agent-b competing claim) error = %v, want same-state success", err)
	}
	reclaimed, err := st.GetIssue(ctx, issue.ID)
	if err != nil {
		t.Fatalf("GetIssue() error = %v", err)
	}
	if reclaimed.StatusName() != "plan" {
		t.Fatalf("reclaimed.StatusName() = %q, want plan", reclaimed.StatusName())
	}
	if reclaimed.AssigneeValue() != "agent-b" {
		t.Fatalf("reclaimed.AssigneeValue() = %q, want agent-b", reclaimed.AssigneeValue())
	}

	done, err := st.Apply(ctx, issue.ID, storage.Change{Action: model.Done{}, Actor: "agent-a", Reason: "implemented"})
	if err != nil {
		t.Fatalf("Apply(done) error = %v", err)
	}
	if done.Issue.StatusName() != "closed" || done.Issue.ClosedAtValue() == nil {
		t.Fatalf("done = %#v, want closed with ClosedAt", done.Issue)
	}

	openIssues, err := st.ListIssues(ctx, storage.ListIssuesFilter{Statuses: storage.CategoryCriteria(model.CategoryNotStarted)})
	if err != nil {
		t.Fatalf("ListIssues(open) error = %v", err)
	}
	if len(openIssues) != 0 {
		t.Fatalf("openIssues = %#v, want empty", openIssues)
	}

	// The epic's state derives from its one child, so closing the child
	// closes the epic too.
	closedIssues, err := st.ListIssues(ctx, storage.ListIssuesFilter{Statuses: storage.CategoryCriteria(model.CategoryFinished)})
	if err != nil {
		t.Fatalf("ListIssues(closed) error = %v", err)
	}
	if len(closedIssues) != 2 || !containsIssueID(closedIssues, issue.ID) || !containsIssueID(closedIssues, epic.ID) {
		t.Fatalf("closedIssues = %#v, want %s and its epic %s", issueIDs(closedIssues), issue.ID, epic.ID)
	}
}

// TestCloseTwiceRetiresTheHolderRecordOnce pins that a second Close of a write
// store is a no-op: it returns nil and says nothing, rather than releasing the
// holder record's file lock again through the fd the first Close closed.
func TestCloseTwiceRetiresTheHolderRecordOnce(t *testing.T) {
	t.Parallel()
	notices := &syncWriter{}
	st, err := Open(context.Background(), testEnv(), notices, migratedDoltDir(t), "test-workspace-id")
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("first Close() error = %v", err)
	}
	// Only the second Close is listened to: what Open and the first Close say
	// is not this contract.
	before := notices.String()
	if err := st.Close(); err != nil {
		t.Fatalf("second Close() error = %v", err)
	}
	if wrote := strings.TrimPrefix(notices.String(), before); wrote != "" {
		t.Fatalf("second Close() wrote notices:\n%s", wrote)
	}
}

func TestOpenDoesNotCreateStartupCommitWhenSchemaIsCurrent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	doltRoot := migratedDoltDir(t)

	before := observedHead(t, ctx, doltRoot, "test-workspace-id")

	st, err := Open(ctx, testEnv(), testStderr(), doltRoot, "test-workspace-id")
	if err != nil {
		t.Fatalf("Open() reopen error = %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close() reopen error = %v", err)
	}

	if after := observedHead(t, ctx, doltRoot, "test-workspace-id"); after != before {
		t.Fatalf("startup reopen moved HEAD from %s to %s: it created a commit", before, after)
	}
}

func TestOpenPreservesExistingSchemaVersionMeta(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	doltRoot := migratedDoltDir(t)

	st, err := Open(ctx, testEnv(), testStderr(), doltRoot, "test-workspace-id")
	if err != nil {
		t.Fatalf("Open() initial error = %v", err)
	}
	if err := st.setMeta(ctx, nil, "schema_version", "2"); err != nil {
		t.Fatalf("setMeta(schema_version) error = %v", err)
	}
	if err := st.commitWorkingSet(ctx, "set schema version"); err != nil {
		t.Fatalf("commitWorkingSet() error = %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close() initial error = %v", err)
	}

	st, err = Open(ctx, testEnv(), testStderr(), doltRoot, "test-workspace-id")
	if err != nil {
		t.Fatalf("Open() reopen error = %v", err)
	}
	defer st.Close()

	got, err := st.getMeta(ctx, nil, "schema_version")
	if err != nil {
		t.Fatalf("getMeta(schema_version) error = %v", err)
	}
	if got != (heldMeta{value: "2", found: true}) {
		t.Fatalf("schema_version = %+v, want 2", got)
	}
}

func TestOpenForReadDoesNotCreateStartupCommitWhenSchemaIsCurrent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	doltRoot := migratedDoltDir(t)

	before := observedHead(t, ctx, doltRoot, "test-workspace-id")

	readStore, err := OpenForRead(ctx, testEnv(), testStderr(), doltRoot, "test-workspace-id")
	if err != nil {
		t.Fatalf("OpenForRead() error = %v", err)
	}
	if _, err := readStore.ListIssues(ctx, storage.ListIssuesFilter{}); err != nil {
		t.Fatalf("ListIssues() error = %v", err)
	}
	if err := readStore.Close(); err != nil {
		t.Fatalf("Close() read error = %v", err)
	}

	if after := observedHead(t, ctx, doltRoot, "test-workspace-id"); after != before {
		t.Fatalf("read-open moved HEAD from %s to %s: it created a commit", before, after)
	}
}

func TestOpenForReadDoesNotCreateDatabaseWhenMissing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	doltRoot := filepath.Join(t.TempDir(), "dolt")

	readStore, err := OpenForRead(ctx, testEnv(), testStderr(), doltRoot, "test-workspace-id")
	if err == nil {
		_ = readStore.Close()
		t.Fatal("OpenForRead() error = nil, want missing database failure")
	}
	if _, err := os.Stat(filepath.Join(doltRoot, "links")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("repo path stat error = %v, want not exist", err)
	}
}

// TestOpenForReadRefusesUnreconcilableShape pins the contract that a
// workspace whose shape is structurally beyond any prior canonical state
// (here, an issues table with ONLY an id column — no title, no status, no
// description; far worse than any real historical shape ever had) cannot be
// forward-migrated and produces a SPECIFIC error naming the actual missing
// prerequisite.
//
// Compare to the historical canonical shapes the reconcile handles
// (TestOpenForwardMigratesPreConvergedColumnShape etc.) which forward-migrate
// to v1. The discriminator is: an issues table whose required columns are
// missing (status, priority, updated_at, issue_type, closed_at) trips the
// verifyIssuesReconcilable preflight in runMigration — the structural refusal
// fires BEFORE any reconcile DDL runs, naming the specific missing column(s).
//
// [LAW:no-silent-failure] An unrecoverable shape produces a specific
// error naming the missing prerequisite column, not a vague refusal —
// and refuses before any mutation lands on the workspace.
func TestOpenForReadRefusesUnreconcilableShape(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	doltRoot := filepath.Join(t.TempDir(), "dolt")

	if _, err := EnsureDatabase(ctx, testEnv(), testStderr(), doltRoot, "test-workspace-id"); err != nil {
		t.Fatalf("EnsureDatabase() error = %v", err)
	}
	seed, err := openStoreConnection(ctx, testEnv(), testStderr(), doltRoot, "test-workspace-id", engineWrite)
	if err != nil {
		t.Fatalf("openStoreConnection() error = %v", err)
	}
	// A structurally impossible issues table: no real workspace shape ever
	// had issues without status/priority/updated_at/issue_type/closed_at.
	// verifyIssuesReconcilable in runMigration probes for these required
	// columns and refuses before any reconcile DDL runs.
	if _, err := seed.db.ExecContext(ctx, `CREATE TABLE issues (id VARCHAR(191) PRIMARY KEY)`); err != nil {
		_ = seed.Close()
		t.Fatalf("create unreconcilable schema error = %v", err)
	}
	if err := seed.Close(); err != nil {
		t.Fatalf("seed Close() error = %v", err)
	}

	_, err = OpenForRead(ctx, testEnv(), testStderr(), doltRoot, "test-workspace-id")
	if err == nil {
		t.Fatal("OpenForRead() on an unreconcilable schema returned nil error; expected a specific structural error")
	}
	// The error must name the missing prerequisite column — not a vague
	// "partial" or "restore from snapshot" message. verifyIssuesReconcilable
	// emits "missing reconcile prerequisites (...)" naming each absent
	// required column (status is one of them for this fixture).
	if !strings.Contains(err.Error(), "status") {
		t.Fatalf("error %q does not name the structural anomaly (missing status column)", err)
	}
	if strings.Contains(err.Error(), "restore it from a snapshot or recreate") {
		t.Fatalf("error %q still contains the data-destroying refusal guidance that was removed", err)
	}
}

func TestListByParentReturnsEpicChildrenWithDerivedLifecycle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)

	root, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Root epic"), Lane: storage.DefaultLane, Topic: "life", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(root) error = %v", err)
	}
	sub, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Sub epic"), Lane: storage.DefaultLane, Topic: "life", IssueType: "epic", Priority: 1, ParentID: root.ID})
	if err != nil {
		t.Fatalf("CreateIssue(sub) error = %v", err)
	}
	leaf, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Leaf"), Lane: storage.DefaultLane, Topic: "life", IssueType: "task", Priority: 0, ParentID: sub.ID})
	if err != nil {
		t.Fatalf("CreateIssue(leaf) error = %v", err)
	}
	if _, err := st.Apply(ctx, leaf.ID, storage.Change{Action: model.Done{}, Actor: "tester"}); err != nil {
		t.Fatalf("Apply(close) error = %v", err)
	}

	children, err := st.ListIssues(ctx, storage.ListIssuesFilter{ParentIDs: []model.ID{root.ID}})
	if err != nil {
		t.Fatalf("ListIssues(parent) error = %v", err)
	}
	if len(children) != 1 || children[0].ID != sub.ID {
		t.Fatalf("children = %#v, want sub epic %s", children, sub.ID)
	}
	progress := children[0].Progress()
	if !children[0].IsContainer() || progress.Finished != 1 || progress.Total != 1 {
		t.Fatalf("sub epic container/progress = %v/%#v, want closed 1 total 1", children[0].IsContainer(), progress)
	}
}

func TestGetIssueDetailRelationSidesAreHydrated(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)

	parent, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Parent epic"), Lane: storage.DefaultLane, Topic: "detail", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(parent) error = %v", err)
	}
	subject, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Subject"), Lane: storage.DefaultLane, Topic: "detail", IssueType: "task", Priority: 0, ParentID: parent.ID})
	if err != nil {
		t.Fatalf("CreateIssue(subject) error = %v", err)
	}
	dependency, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Dependency epic"), Lane: storage.DefaultLane, Topic: "detail", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(dependency) error = %v", err)
	}
	dependencyLeaf, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Dependency leaf"), Lane: storage.DefaultLane, Topic: "detail", IssueType: "task", Priority: 0, ParentID: dependency.ID})
	if err != nil {
		t.Fatalf("CreateIssue(dependency leaf) error = %v", err)
	}
	if _, err := st.Apply(ctx, dependencyLeaf.ID, storage.Change{Action: model.Done{}, Actor: "tester"}); err != nil {
		t.Fatalf("Apply(close dependency leaf) error = %v", err)
	}
	related, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Related epic"), Lane: storage.DefaultLane, Topic: "detail", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(related) error = %v", err)
	}
	// Under another epic than subject's: between two leaves of one epic a
	// blocked-by edge is refused.
	blocked, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Blocked by subject"), Lane: storage.DefaultLane, Topic: "detail", IssueType: "task", Priority: 0, ParentID: related.ID})
	if err != nil {
		t.Fatalf("CreateIssue(blocked) error = %v", err)
	}
	if _, err := st.AddRelation(ctx, storage.AddRelationInput{SrcID: subject.ID, DstID: dependency.ID, Type: "blocked-by", CreatedBy: "tester"}); err != nil {
		t.Fatalf("AddRelation(depends on epic) error = %v", err)
	}
	if _, err := st.AddRelation(ctx, storage.AddRelationInput{SrcID: subject.ID, DstID: related.ID, Type: "related-to", CreatedBy: "tester"}); err != nil {
		t.Fatalf("AddRelation(related epic) error = %v", err)
	}
	if _, err := st.AddRelation(ctx, storage.AddRelationInput{SrcID: blocked.ID, DstID: subject.ID, Type: "blocked-by", CreatedBy: "tester"}); err != nil {
		t.Fatalf("AddRelation(blocked) error = %v", err)
	}

	detail, err := st.GetIssueDetail(ctx, subject.ID)
	if err != nil {
		t.Fatalf("GetIssueDetail() error = %v", err)
	}
	if detail.Parent == nil || !detail.Parent.IsContainer() {
		t.Fatalf("parent = %#v, want hydrated container", detail.Parent)
	}
	if len(detail.BlockedBy) != 1 || !detail.BlockedBy[0].IsContainer() || detail.BlockedBy[0].Category() != model.CategoryFinished {
		t.Fatalf("BlockedBy = %#v, want closed hydrated epic", detail.BlockedBy)
	}
	if len(detail.Related) != 1 || !detail.Related[0].IsContainer() {
		t.Fatalf("Related = %#v, want hydrated epic", detail.Related)
	}
	if len(detail.Blocks) != 1 || detail.Blocks[0].Capabilities().Status == nil {
		t.Fatalf("Blocks = %#v, want hydrated leaf", detail.Blocks)
	}
	if len(detail.BlockedBy) > 0 && detail.BlockedBy[0].Labels == nil {
		t.Fatalf("BlockedBy[0].Labels = nil, want hydrated label slice")
	}
	if detail.Parent != nil && detail.Parent.Labels == nil {
		t.Fatalf("Parent.Labels = nil, want hydrated label slice")
	}
}

func TestEpicAsDependencyDerivedState(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	home, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "dep", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(home) error = %v", err)
	}

	leaf, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Leaf"), Lane: storage.DefaultLane, Topic: "dep", IssueType: "task", Priority: 0, ParentID: home.ID})
	if err != nil {
		t.Fatalf("CreateIssue(leaf) error = %v", err)
	}
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic dep"), Lane: storage.DefaultLane, Topic: "dep", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}
	child, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic child"), Lane: storage.DefaultLane, Topic: "dep", IssueType: "task", Priority: 0, ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue(child) error = %v", err)
	}
	if _, err := st.Apply(ctx, child.ID, storage.Change{Action: model.Done{}, Actor: "tester"}); err != nil {
		t.Fatalf("Apply(close) error = %v", err)
	}
	if _, err := st.AddRelation(ctx, storage.AddRelationInput{SrcID: leaf.ID, DstID: epic.ID, Type: "blocked-by", CreatedBy: "tester"}); err != nil {
		t.Fatalf("AddRelation(blocks) error = %v", err)
	}
	detail, err := st.GetIssueDetail(ctx, leaf.ID)
	if err != nil {
		t.Fatalf("GetIssueDetail() error = %v", err)
	}
	if len(detail.BlockedBy) != 1 || detail.BlockedBy[0].Category() != model.CategoryFinished {
		t.Fatalf("BlockedBy = %#v, want epic dependency with closed derived state", detail.BlockedBy)
	}
}

// Container rows persist NULL in the status column; any future code that
// reads i.status on an epic will get NULL and fail loudly instead of silently
// lying.
func TestCreateEpicPersistsNullStatusColumn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Container"), Lane: storage.DefaultLane, Topic: "schema", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}
	leaf, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Leaf"), Lane: storage.DefaultLane, Topic: "schema", IssueType: "task", Priority: 0, ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue(leaf) error = %v", err)
	}
	var epicStatus, leafStatus sql.NullString
	if err := st.db.QueryRowContext(ctx, "SELECT status_name FROM issues WHERE id = ?", epic.ID).Scan(&epicStatus); err != nil {
		t.Fatalf("query epic status error = %v", err)
	}
	if err := st.db.QueryRowContext(ctx, "SELECT status_name FROM issues WHERE id = ?", leaf.ID).Scan(&leafStatus); err != nil {
		t.Fatalf("query leaf status error = %v", err)
	}
	if epicStatus.Valid {
		t.Fatalf("epic.status = %q (Valid=true), want NULL", epicStatus.String)
	}
	if !leafStatus.Valid || leafStatus.String != "open" {
		t.Fatalf("leaf.status = %#v, want Valid open", leafStatus)
	}
}

// Container ↔ non-container IssueType changes would orphan the lifecycle
// expression: an epic carries an AllOf lifecycle that derives state from
// children, and a leaf carries a status primitive carrying status/closed_at.
// Crossing that boundary via UpdateIssue would either drop the leaf's status
// or leave AllOf attached to a row whose schema requires owned status.
// Refused at the trust boundary instead of patched up downstream with an
// invented default.
func TestUpdateIssueRefusesContainerLeafTypeChange(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Container"), Lane: storage.DefaultLane, Topic: "schema", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}
	leaf, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Leaf"), Lane: storage.DefaultLane, Topic: "schema", IssueType: "task", Priority: 0, ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue(leaf) error = %v", err)
	}
	taskType := model.TypeTask
	if _, err := st.Apply(ctx, epic.ID, storage.Change{Fields: storage.UpdateIssueInput{IssueType: &taskType}}); err == nil {
		t.Fatal("Apply(epic -> task) succeeded; container ↔ leaf type changes must be refused")
	}
	epicType := model.TypeEpic
	if _, err := st.Apply(ctx, leaf.ID, storage.Change{Fields: storage.UpdateIssueInput{IssueType: &epicType}}); err == nil {
		t.Fatal("Apply(task -> epic) succeeded; container ↔ leaf type changes must be refused")
	}
	bugType := model.TypeBug
	if _, err := st.Apply(ctx, leaf.ID, storage.Change{Fields: storage.UpdateIssueInput{IssueType: &bugType}}); err != nil {
		t.Fatalf("Apply(task -> bug) error = %v; same-kind type changes must remain legal", err)
	}
}

// ensureStatusConstraint compares Dolt's reported CHECK clause against
// canonicalStatusCheckClause. If Dolt's normalization ever drifts from ours,
// the comparison would silently fail and every Open() would drop+re-add the
// constraint, producing a fresh schema commit each time. This test pins
// migration idempotence at the observable boundary — the Dolt commit log — so
// any future drift is loud.
func TestMigrationIsIdempotentOnSecondOpen(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	doltRoot := migratedDoltDir(t)
	before := observedHead(t, ctx, doltRoot, "test-workspace-id")
	second, err := Open(ctx, testEnv(), testStderr(), doltRoot, "test-workspace-id")
	if err != nil {
		t.Fatalf("Open(second) error = %v", err)
	}
	if err := second.Close(); err != nil {
		t.Fatalf("Close(second) error = %v", err)
	}
	if after := observedHead(t, ctx, doltRoot, "test-workspace-id"); after != before {
		t.Fatalf("second Open() moved HEAD from %s to %s: migration produced a commit", before, after)
	}
}

// The CHECK constraint encodes the invariant at the schema level: any attempt
// to write a non-NULL status on an epic row is rejected at INSERT time,
// mechanically.
func TestSchemaRejectsEpicWithNonNullStatus(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	err := st.ExecRawForTest(ctx,
		`INSERT INTO issues(id, title, description, status, priority, issue_type, topic, assignee, item_rank, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		"test-illegal-epic", "Illegal", "", "open", 1, "epic", "schema", "", "ZZZ", now, now,
	)
	if err == nil {
		t.Fatal("INSERT epic with status='open' succeeded; CHECK constraint should reject it")
	}
}

// The other half of the CHECK invariant: leaf rows must carry a non-NULL
// status. `status IN (...)` against NULL evaluates to NULL, and MySQL/Dolt
// CHECK treats NULL as not-violated — so without an explicit `status IS NOT
// NULL` term in the canonical clause, a leaf row with NULL status would slip
// through. This test pins the schema-level rejection so any future drift in
// Dolt's CHECK-NULL semantics or in the clause itself fails loudly.
func TestSchemaRejectsLeafWithNullStatus(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	err := st.ExecRawForTest(ctx,
		`INSERT INTO issues(id, title, description, status, priority, issue_type, topic, assignee, item_rank, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		"test-illegal-leaf", "Illegal", "", nil, 1, "task", "schema", "", "ZZZ", now, now,
	)
	if err == nil {
		t.Fatal("INSERT task with status=NULL succeeded; CHECK constraint should reject it")
	}
}

func TestSyncRoundTripIncludingEpic(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	source := openIssueStore(t, ctx)
	epic, err := source.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Sync epic"), Lane: storage.DefaultLane, Topic: "sync", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}
	child, err := source.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Sync leaf"), Lane: storage.DefaultLane, Topic: "sync", IssueType: "task", Priority: 0, ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue(child) error = %v", err)
	}
	if _, err := source.Apply(ctx, child.ID, storage.Change{Action: model.Done{}, Actor: "tester"}); err != nil {
		t.Fatalf("Apply(close) error = %v", err)
	}
	before, err := source.GetIssue(ctx, epic.ID)
	if err != nil {
		t.Fatalf("GetIssue(before) error = %v", err)
	}
	export, err := source.Export(ctx)
	if err != nil {
		t.Fatalf("Export() error = %v", err)
	}
	data, err := json.Marshal(export)
	if err != nil {
		t.Fatalf("Marshal(export) error = %v", err)
	}
	var decoded model.Export
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("Unmarshal(export) error = %v", err)
	}
	target := openIssueStore(t, ctx)
	if _, err := target.ReplaceFromExport(ctx, decoded); err != nil {
		t.Fatalf("ReplaceFromExport() error = %v", err)
	}
	after, err := target.GetIssue(ctx, epic.ID)
	if err != nil {
		t.Fatalf("GetIssue(after) error = %v", err)
	}
	if after.Progress() != before.Progress() {
		t.Fatalf("round-trip progress = %#v, want %#v", after.Progress(), before.Progress())
	}
}

// TestFieldWriteDoesNotClobberConcurrentLifecycle pins the field write to the
// columns the field axis owns: a field plan taken against a snapshot whose
// lifecycle competing writers have since moved (open→closed, live→archived)
// must land its field change and leave both lifecycle axes untouched — the
// field UPDATE names no lifecycle column, so it has nothing to restate.
func TestFieldWriteDoesNotClobberConcurrentLifecycle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "life", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}
	issue, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Rename me"), Lane: storage.DefaultLane, Topic: "life", IssueType: "task", Priority: 0, ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue() error = %v", err)
	}
	w, err := planFieldUpdate(issue, storage.UpdateIssueInput{Title: ptr("Renamed")}, "tester")
	if err != nil {
		t.Fatalf("planFieldUpdate(live) error = %v", err)
	}
	if _, err := st.Apply(ctx, issue.ID, storage.Change{Action: model.Done{}, Actor: "tester"}); err != nil {
		t.Fatalf("Apply(competing close) error = %v", err)
	}
	if _, err := st.Apply(ctx, issue.ID, storage.Change{Action: model.Archive{}, Actor: "tester"}); err != nil {
		t.Fatalf("Apply(competing archive) error = %v", err)
	}
	if err := st.withMutation(ctx, "apply update", func(ctx context.Context, tx *sql.Tx) error {
		return st.applyFieldsTx(ctx, tx, w, st.clock.Now())
	}); err != nil {
		t.Fatalf("applyFieldsTx(stale field plan) error = %v", err)
	}
	got, err := st.GetIssue(ctx, issue.ID)
	if err != nil {
		t.Fatalf("GetIssue() error = %v", err)
	}
	if got.Title != "Renamed" {
		t.Fatalf("Title = %q, want %q (the field change must land)", got.Title, "Renamed")
	}
	if got.StatusName() != "closed" || got.ClosedAtValue() == nil {
		t.Fatalf("StatusName = %q closedAt = %v; the stale field write clobbered the concurrent close", got.StatusName(), got.ClosedAtValue())
	}
	if _, ok := got.Retention().(model.Archived); !ok {
		t.Fatalf("Retention = %#v; the stale field write clobbered the concurrent archive", got.Retention())
	}
}

func TestArchiveReturnsHydratedIssue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Archive epic"), Lane: storage.DefaultLane, Topic: "life", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}
	if _, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Child"), Lane: storage.DefaultLane, Topic: "life", IssueType: "task", Priority: 0, ParentID: epic.ID}); err != nil {
		t.Fatalf("CreateIssue(child) error = %v", err)
	}
	archived, err := st.Apply(ctx, epic.ID, storage.Change{Action: model.Archive{}, Actor: "tester"})
	if err != nil {
		t.Fatalf("Apply(archive) error = %v", err)
	}
	progress := archived.Issue.Progress()
	if _, ok := archived.Issue.Retention().(model.Archived); !ok || !archived.Issue.IsContainer() || progress.Total != 1 {
		t.Fatalf("archived issue = retention:%#v container:%v progress:%#v, want hydrated archived epic", archived.Issue.Retention(), archived.Issue.IsContainer(), progress)
	}
}

func TestArchivedEpicProgressIncludesArchivedChildren(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Archived snapshot"), Lane: storage.DefaultLane, Topic: "life", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}
	child, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Archived child"), Lane: storage.DefaultLane, Topic: "life", IssueType: "task", Priority: 0, ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue(child) error = %v", err)
	}
	if _, err := st.Apply(ctx, child.ID, storage.Change{Action: model.Archive{}, Actor: "tester"}); err != nil {
		t.Fatalf("Apply(archive child) error = %v", err)
	}
	activeEpic, err := st.GetIssue(ctx, epic.ID)
	if err != nil {
		t.Fatalf("GetIssue(active epic) error = %v", err)
	}
	if progress := activeEpic.Progress(); progress.Total != 0 {
		t.Fatalf("active epic Progress() = %#v, want archived child excluded", progress)
	}
	archivedEpic, err := st.Apply(ctx, epic.ID, storage.Change{Action: model.Archive{}, Actor: "tester"})
	if err != nil {
		t.Fatalf("Apply(archive epic) error = %v", err)
	}
	if progress := archivedEpic.Issue.Progress(); progress.Total != 1 || progress.NotStarted != 1 {
		t.Fatalf("archived epic Progress() = %#v, want archived child snapshot included", progress)
	}
}

func TestReopenClearsClosedAt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "life", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}
	issue, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Reopen me"), Lane: storage.DefaultLane, Topic: "life", IssueType: "task", Priority: 0, ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue() error = %v", err)
	}
	closed, err := st.Apply(ctx, issue.ID, storage.Change{Action: model.Done{}, Actor: "tester"})
	if err != nil {
		t.Fatalf("Apply(close) error = %v", err)
	}
	if closed.Issue.ClosedAtValue() == nil {
		t.Fatalf("ClosedAtValue() = nil after close")
	}
	reopened, err := st.Apply(ctx, issue.ID, storage.Change{Action: model.Reopen{}, Actor: "tester"})
	if err != nil {
		t.Fatalf("Apply(reopen) error = %v", err)
	}
	if reopened.Issue.StatusValue() != "open" || reopened.Issue.ClosedAtValue() != nil {
		t.Fatalf("reopened status/closed_at = %q/%#v, want open/nil", reopened.Issue.StatusValue(), reopened.Issue.ClosedAtValue())
	}
	loaded, err := st.GetIssue(ctx, issue.ID)
	if err != nil {
		t.Fatalf("GetIssue() error = %v", err)
	}
	if loaded.ClosedAtValue() != nil {
		t.Fatalf("loaded ClosedAtValue() = %#v, want nil", loaded.ClosedAtValue())
	}
}

// TestCloseAsDuplicateRecordsRedirectTarget is the happy path: a duplicate
// close records the resolution and the canonical ticket as the issue's own
// redirect target — no graph edge; related-to means only manual peer links.
func TestCloseAsDuplicateRecordsRedirectTarget(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "dup", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}
	canonical, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Canonical"), Lane: storage.DefaultLane, Topic: "dup", IssueType: "task", Priority: 0, ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue(canonical) error = %v", err)
	}
	dup, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Duplicate"), Lane: storage.DefaultLane, Topic: "dup", IssueType: "task", Priority: 0, ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue(dup) error = %v", err)
	}
	closed, err := st.Apply(ctx, dup.ID, storage.Change{Action: model.Close{Outcome: model.Duplicate{Of: canonical.ID.Raw()}}, Actor: "tester"})
	if err != nil {
		t.Fatalf("Apply(close duplicate) error = %v", err)
	}
	if got := closed.Issue.ResolutionValue(); got == nil || *got != model.ResolutionDuplicate {
		t.Fatalf("ResolutionValue() = %v, want duplicate", got)
	}
	detail, err := st.GetIssueDetail(ctx, dup.ID)
	if err != nil {
		t.Fatalf("GetIssueDetail() error = %v", err)
	}
	// The canonical ticket is the redirect target, read from the issue's own
	// column so it reads as "where this work went", not a peer link.
	if detail.RedirectTarget == nil || detail.RedirectTarget.ID != canonical.ID {
		t.Fatalf("RedirectTarget = %#v, want the canonical ticket %s", detail.RedirectTarget, canonical.ID)
	}
	if len(detail.Related) != 0 {
		t.Fatalf("Related = %#v, want empty (the redirect is not a peer link)", detail.Related)
	}
	// The close writes NO graph edge: the redirect lives on the issue row, and
	// the relations graph carries only user-authored links.
	for _, rel := range detail.Relations {
		if rel.Type == model.RelRelatedTo {
			t.Fatalf("Relations = %#v, want no related-to edge — the redirect is a column, not an edge", detail.Relations)
		}
	}
	if got := closed.Issue.RedirectTargetValue(); got == nil || *got != canonical.ID.Raw() {
		t.Fatalf("RedirectTargetValue() = %v, want %s", got, canonical.ID)
	}
}

// TestCloseAsObsoleteRecordsNoRedirect pins that terminal resolutions record
// the resolution but no redirect — there is nowhere to redirect.
func TestCloseAsObsoleteRecordsNoRedirect(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "term", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}
	issue, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Obsolete"), Lane: storage.DefaultLane, Topic: "term", IssueType: "task", Priority: 0, ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue() error = %v", err)
	}
	closed, err := st.Apply(ctx, issue.ID, storage.Change{Action: model.Close{Outcome: model.Obsolete{}}, Actor: "tester"})
	if err != nil {
		t.Fatalf("Apply(close obsolete) error = %v", err)
	}
	if got := closed.Issue.ResolutionValue(); got == nil || *got != model.ResolutionObsolete {
		t.Fatalf("ResolutionValue() = %v, want obsolete", got)
	}
	detail, err := st.GetIssueDetail(ctx, issue.ID)
	if err != nil {
		t.Fatalf("GetIssueDetail() error = %v", err)
	}
	if len(detail.Related) != 0 {
		t.Fatalf("Related = %#v, want no edges for a terminal resolution", detail.Related)
	}
}

// TestCloseRedirectToMissingTargetRollsBack is the atomicity guarantee: when
// the redirect target fails validation (the canonical ticket does not exist),
// the whole close is rejected — the issue stays open with no resolution, never
// a "duplicate of nothing". [LAW:no-silent-failure]
func TestCloseRedirectToMissingTargetRollsBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "dup", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}
	dup, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Duplicate"), Lane: storage.DefaultLane, Topic: "dup", IssueType: "task", Priority: 0, ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue() error = %v", err)
	}
	_, err = st.Apply(ctx, dup.ID, storage.Change{Action: model.Close{Outcome: model.Superseded{By: "test-does-not-exist"}}, Actor: "tester"})
	if err == nil {
		t.Fatal("Apply(close to missing target) error = nil, want rejection")
	}
	loaded, err := st.GetIssue(ctx, dup.ID)
	if err != nil {
		t.Fatalf("GetIssue() error = %v", err)
	}
	if loaded.StatusValue() != "open" {
		t.Fatalf("status = %q, want open — the failed close must not persist", loaded.StatusValue())
	}
	if loaded.ResolutionValue() != nil || loaded.ClosedAtValue() != nil {
		t.Fatalf("resolution/closed_at = %v/%v, want nil — the failed close must not persist", loaded.ResolutionValue(), loaded.ClosedAtValue())
	}
}

// TestCloseRedirectToSelfRejected pins that an issue cannot redirect to itself —
// a duplicate-of-itself is meaningless and the close is rejected outright.
func TestCloseRedirectToSelfRejected(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "dup", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}
	issue, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Self"), Lane: storage.DefaultLane, Topic: "dup", IssueType: "task", Priority: 0, ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue() error = %v", err)
	}
	_, err = st.Apply(ctx, issue.ID, storage.Change{Action: model.Close{Outcome: model.Duplicate{Of: issue.ID.Raw()}}, Actor: "tester"})
	if err == nil {
		t.Fatal("Apply(close as duplicate of itself) error = nil, want rejection")
	}
	loaded, err := st.GetIssue(ctx, issue.ID)
	if err != nil {
		t.Fatalf("GetIssue() error = %v", err)
	}
	if loaded.StatusValue() != "open" {
		t.Fatalf("status = %q, want open — the rejected close must not persist", loaded.StatusValue())
	}
}

// TestCloseRedirectToArchivedCanonicalAllowed pins the accept half of the
// retention rule: an Archived canonical is completed work aged out of the
// flow, and "duplicate of something already done" is the most common real
// redirect — the close succeeds and records the redirect.
func TestCloseRedirectToArchivedCanonicalAllowed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "dup", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}
	canonical, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Canonical"), Lane: storage.DefaultLane, Topic: "dup", IssueType: "task", Priority: 0, ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue(canonical) error = %v", err)
	}
	if _, err := st.Apply(ctx, canonical.ID, storage.Change{Action: model.Archive{}, Reason: "aged out", Actor: "tester"}); err != nil {
		t.Fatalf("Apply(archive canonical) error = %v", err)
	}
	dup, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Duplicate"), Lane: storage.DefaultLane, Topic: "dup", IssueType: "task", Priority: 0, ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue(dup) error = %v", err)
	}
	closed, err := st.Apply(ctx, dup.ID, storage.Change{Action: model.Close{Outcome: model.Duplicate{Of: canonical.ID.Raw()}}, Actor: "tester"})
	if err != nil {
		t.Fatalf("Apply(close duplicate-of archived canonical) error = %v, want success", err)
	}
	if got := closed.Issue.RedirectTargetValue(); got == nil || *got != canonical.ID.Raw() {
		t.Fatalf("RedirectTargetValue() = %v, want %s", got, canonical.ID)
	}
}

// TestCloseRedirectToDeletedCanonicalRejected pins the reject half of the
// retention rule: a Deleted canonical is trash-bound, so a redirect there is
// a dangling pointer by design. The close is rejected with an error naming
// the retention conflict, and nothing persists — the issue stays open with
// no resolution and no redirect. [LAW:no-silent-failure]
func TestCloseRedirectToDeletedCanonicalRejected(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "dup", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}
	canonical, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Canonical"), Lane: storage.DefaultLane, Topic: "dup", IssueType: "task", Priority: 0, ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue(canonical) error = %v", err)
	}
	if _, err := st.Apply(ctx, canonical.ID, storage.Change{Action: model.Delete{}, Reason: "trash", Actor: "tester"}); err != nil {
		t.Fatalf("Apply(delete canonical) error = %v", err)
	}
	dup, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Duplicate"), Lane: storage.DefaultLane, Topic: "dup", IssueType: "task", Priority: 0, ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue(dup) error = %v", err)
	}
	_, err = st.Apply(ctx, dup.ID, storage.Change{Action: model.Close{Outcome: model.Duplicate{Of: canonical.ID.Raw()}}, Actor: "tester"})
	if err == nil {
		t.Fatal("Apply(close duplicate-of deleted canonical) error = nil, want rejection")
	}
	if !strings.Contains(err.Error(), canonical.ID.Raw()) || !strings.Contains(err.Error(), "deleted") {
		t.Fatalf("error = %v, want the target and its retention state named", err)
	}
	loaded, err := st.GetIssue(ctx, dup.ID)
	if err != nil {
		t.Fatalf("GetIssue() error = %v", err)
	}
	if loaded.StatusValue() != "open" {
		t.Fatalf("status = %q, want open — the rejected close must not persist", loaded.StatusValue())
	}
	if loaded.ResolutionValue() != nil || loaded.RedirectTargetValue() != nil || loaded.ClosedAtValue() != nil {
		t.Fatalf("resolution/redirect/closed_at = %v/%v/%v, want all nil — the rejected close must not persist",
			loaded.ResolutionValue(), loaded.RedirectTargetValue(), loaded.ClosedAtValue())
	}
}

// TestNoWriteLandsBetweenAPlanAndItsWrite is the regression for a write
// planned against a superseded holder: Apply reads, plans and writes under one
// commit-lock hold, so a foreign start attempted amid tester's plan reads
// waits on that hold rather than landing. Each start's assignee change
// therefore names the assignee the ticket had when it landed — alice for
// tester, tester for racer — and racer's event is stamped past
// tester's. The clock is frozen, so only the stamp's own read of history can
// order the two events. The deadline bounds the test, not the outcome: the
// hold cannot be taken while tester has it.
// [LAW:no-ambient-temporal-coupling] [LAW:one-source-of-truth]
func TestNoWriteLandsBetweenAPlanAndItsWrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	frozen := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	st.clock = func() time.Time { return frozen }
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "claim", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}
	ticket, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Taken"), Lane: storage.DefaultLane, Topic: "claim", IssueType: "task", Priority: 0, ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue(ticket) error = %v", err)
	}
	if _, err := st.Apply(ctx, ticket.ID, storage.Change{Action: model.Start{Assignee: "alice"}, Actor: "alice"}); err != nil {
		t.Fatalf("Apply(start alice) error = %v", err)
	}
	racer := storage.Change{Action: model.Start{Assignee: "racer"}, Actor: "racer"}
	// The hook clears itself so racer's own Apply does not re-enter it.
	st.planReadsHookForTest = func() {
		st.planReadsHookForTest = nil
		waitCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		defer cancel()
		if _, err := st.Apply(waitCtx, ticket.ID, racer); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("hook: Apply(start racer) amid tester's plan reads: error = %v, want it to wait out its deadline on tester's hold", err)
		}
	}

	if _, err := st.Apply(ctx, ticket.ID, storage.Change{Action: model.Start{Assignee: "tester"}, Actor: "tester"}); err != nil {
		t.Fatalf("Apply(start tester) error = %v", err)
	}
	if _, err := st.Apply(ctx, ticket.ID, racer); err != nil {
		t.Fatalf("Apply(start racer) error = %v", err)
	}
	events, err := st.ListEvents(ctx, ticket.ID)
	if err != nil {
		t.Fatalf("ListEvents() error = %v", err)
	}
	startBy := map[string]model.IssueEvent{}
	for _, event := range events {
		startBy[event.Actor.Raw()] = event
	}
	for _, want := range []model.FieldChange{{Field: "assignee", From: "alice", To: "tester"}, {Field: "assignee", From: "tester", To: "racer"}} {
		if got := startBy[want.To].Changes; !slices.Contains(got, want) {
			t.Errorf("%s's start changes = %+v, want %+v", want.To, got, want)
		}
	}
	if !startBy["racer"].CreatedAt.After(startBy["tester"].CreatedAt) {
		t.Errorf("racer's start at %v, tester's at %v: want racer's stamped past tester's", startBy["racer"].CreatedAt, startBy["tester"].CreatedAt)
	}
}

// TestNoWriteLandsWhileACreateIsPlanned is the create's half of the same
// regression: CreateIssue reads the history it is stamped past under the hold
// its write commits in, so a start on a sibling attempted amid that read waits
// on the hold rather than landing, and lands after the create, stamped past
// it. The clock is frozen, so only the stamp's own read of history can order
// the two events.
// [LAW:no-ambient-temporal-coupling]
func TestNoWriteLandsWhileACreateIsPlanned(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	frozen := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	st.clock = func() time.Time { return frozen }
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "claim", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}
	sibling, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Sibling"), Lane: storage.DefaultLane, Topic: "claim", IssueType: "task", Priority: 0, ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue(sibling) error = %v", err)
	}
	start := storage.Change{Action: model.Start{Assignee: "racer"}, Actor: "racer"}
	// The hook clears itself so the start's own Apply does not re-enter it.
	st.planReadsHookForTest = func() {
		st.planReadsHookForTest = nil
		waitCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		defer cancel()
		if _, err := st.Apply(waitCtx, sibling.ID, start); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("hook: Apply(start sibling) amid the create's plan read: error = %v, want it to wait out its deadline on the create's hold", err)
		}
	}

	created, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Created"), Lane: storage.DefaultLane, Topic: "claim", IssueType: "task", Priority: 0, ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue(created) error = %v", err)
	}
	if _, err := st.Apply(ctx, sibling.ID, start); err != nil {
		t.Fatalf("Apply(start sibling) error = %v", err)
	}
	createdEvents, err := st.ListEvents(ctx, created.ID)
	if err != nil {
		t.Fatalf("ListEvents(created) error = %v", err)
	}
	siblingEvents, err := st.ListEvents(ctx, sibling.ID)
	if err != nil {
		t.Fatalf("ListEvents(sibling) error = %v", err)
	}
	born, started := createdEvents[0], siblingEvents[len(siblingEvents)-1]
	if born.Action != model.ActionCreated || started.Actor != "racer" {
		t.Fatalf("events = %+v / %+v, want the create's event and the sibling's start", born, started)
	}
	if !started.CreatedAt.After(born.CreatedAt) {
		t.Errorf("sibling's start at %v, the create at %v: want the start stamped past the create", started.CreatedAt, born.CreatedAt)
	}
}

// TestRelationEndpointVanishedRejected locks the reject half of the in-tx
// endpoint guard: requireIssueExistsTx reads endpoint existence on the mutation
// tx, so an endpoint absent when the write runs is rejected with NotFound and no
// edge is written — for both AddRelation and SetParent. Production delete is soft
// (the row survives, and the guard accepts retained rows), so the endpoint is
// removed here with a raw hard delete standing in for any future hard-delete or
// purge path; using a row that genuinely existed proves the check reads current
// DB state at write time, not a stale pre-read. [LAW:no-ambient-temporal-coupling]
func TestRelationEndpointVanishedRejected(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	home, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "rel", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(home) error = %v", err)
	}
	src, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Src"), Lane: storage.DefaultLane, Topic: "rel", IssueType: "task", Priority: 0, ParentID: home.ID})
	if err != nil {
		t.Fatalf("CreateIssue(src) error = %v", err)
	}
	// dst is an epic so that, had its row survived, SetParent would have
	// accepted it: the rejection under test is the vanished row, not its type.
	dst, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Dst"), Lane: storage.DefaultLane, Topic: "rel", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(dst) error = %v", err)
	}
	// The dst row vanishes before either relation write runs.
	if err := st.ExecRawForTest(ctx, `DELETE FROM issues WHERE id = ?`, dst.ID); err != nil {
		t.Fatalf("ExecRawForTest(delete dst) error = %v", err)
	}

	assertNotFound := func(what string, err error) {
		t.Helper()
		if err == nil {
			t.Fatalf("%s: error = nil, want NotFound for the vanished endpoint", what)
		}
		var nf storage.NotFoundError
		if !errors.As(err, &nf) || nf.ID != dst.ID {
			t.Fatalf("%s: error = %v, want NotFoundError naming %s", what, err, dst.ID)
		}
	}

	_, addErr := st.AddRelation(ctx, storage.AddRelationInput{SrcID: src.ID, DstID: dst.ID, Type: "blocked-by", CreatedBy: "tester"})
	assertNotFound("AddRelation", addErr)
	_, parentErr := st.SetParent(ctx, storage.SetParentInput{ChildID: src.ID, ParentID: dst.ID, CreatedBy: "tester"})
	assertNotFound("SetParent", parentErr)

	// Neither rejected call wrote an edge: src still holds exactly the
	// parent-child edge its creation wrote, to home, and no blocked-by edge.
	rels, err := st.listRelations(ctx, src.ID)
	if err != nil {
		t.Fatalf("listRelations(src) error = %v", err)
	}
	if len(rels) != 1 || rels[0].Type != model.RelParentChild || rels[0].DstID != home.ID {
		t.Fatalf("relations = %v, want only the creation's parent-child edge to %s — a rejected endpoint write must persist nothing", rels, home.ID)
	}
}

// TestCloseRedirectingWithoutTargetRejected is the store's integrity floor for
// programmatic callers that bypass the CLI gate: a redirecting outcome minted
// with an empty target is incoherent and rejected rather than persisted as a
// "duplicate of nothing". A target on a terminal outcome needs no runtime
// twin — Obsolete/Wontfix have no field to carry one. [LAW:types-are-the-program]
func TestCloseRedirectingWithoutTargetRejected(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "term", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}
	issue, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Dup"), Lane: storage.DefaultLane, Topic: "term", IssueType: "task", Priority: 0, ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue() error = %v", err)
	}
	_, err = st.Apply(ctx, issue.ID, storage.Change{Action: model.Close{Outcome: model.Duplicate{}}, Actor: "tester"})
	if err == nil {
		t.Fatal("Apply(duplicate close with empty target) error = nil, want rejection")
	}
}

func TestExportRefusesUnhydratedIssue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "life", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}
	hydrated, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Hydrated"), Lane: storage.DefaultLane, Topic: "life", IssueType: "task", Priority: 0, ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue() error = %v", err)
	}
	export, err := st.Export(ctx)
	if err != nil {
		t.Fatalf("Export() error = %v", err)
	}
	if !containsIssueID(export.Issues, hydrated.ID) {
		t.Fatalf("Export() returned %#v, want hydrated issue", export.Issues)
	}
	export.Issues = append(export.Issues, model.Issue{ID: "unhydrated-x", IssueType: "task"})
	if _, err := json.MarshalIndent(export, "", "  "); err == nil {
		t.Fatalf("MarshalIndent of export with unhydrated issue did not error")
	}
}

func TestArchiveSecondCallErrorsAlreadyArchived(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Archive me"), Lane: storage.DefaultLane, Topic: "life", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue() error = %v", err)
	}
	archived, err := st.Apply(ctx, epic.ID, storage.Change{Action: model.Archive{}, Actor: "tester"})
	if err != nil {
		t.Fatalf("Apply(archive) error = %v", err)
	}
	if _, ok := archived.Issue.Retention().(model.Archived); !ok {
		t.Fatalf("archived issue retention = %#v, want Archived", archived.Issue.Retention())
	}
	_, err = st.Apply(ctx, epic.ID, storage.Change{Action: model.Archive{}, Actor: "tester"})
	if err == nil || err.Error() != "issue is already archived" {
		t.Fatalf("re-archive error = %v, want already archived", err)
	}
}

// The three are epics: the top level holds only epics, so they are the items an
// absolute order at the top of the listing can name.
func TestRankSetEstablishesAbsoluteTopOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	a, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A"), Lane: storage.DefaultLane, Topic: "rank", IssueType: "epic", Priority: 1, Placement: storage.RankBottom})
	if err != nil {
		t.Fatalf("CreateIssue(A) error = %v", err)
	}
	b, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("B"), Lane: storage.DefaultLane, Topic: "rank", IssueType: "epic", Priority: 1, Placement: storage.RankBottom})
	if err != nil {
		t.Fatalf("CreateIssue(B) error = %v", err)
	}
	c, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("C"), Lane: storage.DefaultLane, Topic: "rank", IssueType: "epic", Priority: 1, Placement: storage.RankBottom})
	if err != nil {
		t.Fatalf("CreateIssue(C) error = %v", err)
	}

	// Apply absolute order [C, A, B] at the top, regardless of creation order.
	if _, err := st.RankSet(ctx, []model.ID{c.ID, a.ID, b.ID}); err != nil {
		t.Fatalf("RankSet() error = %v", err)
	}
	all, err := st.ListIssues(ctx, storage.ListIssuesFilter{Limit: 0})
	if err != nil {
		t.Fatalf("ListIssues() error = %v", err)
	}
	got := issueIDs(all)
	want := []model.ID{c.ID, a.ID, b.ID}
	if len(got) < 3 || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Fatalf("ListIssues() top 3 ids = %#v, want prefix %#v", got, want)
	}
}

func TestRankSetRejectsDuplicates(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "rank", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}
	a, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A"), Lane: storage.DefaultLane, Topic: "rank", IssueType: "task", Priority: 0, Placement: storage.RankBottom, ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue(A) error = %v", err)
	}
	if _, err := st.RankSet(ctx, []model.ID{a.ID, a.ID}); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("RankSet(duplicates) error = %v, want duplicate-id error", err)
	}
}

func TestRankSetRejectsNoIDs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	if _, err := st.RankSet(ctx, nil); err == nil || !strings.Contains(err.Error(), "at least 1") {
		t.Fatalf("RankSet(no ids) error = %v, want too-few error", err)
	}
}

// TestRemovePerChildBlockAfterRankReorder asserts that per-child block edges
// added when an epic-level block already exists can still be removed after a
// rank reorder. The store-level orientation for blocks is:
// src=dependent (blocked), dst=dependency (blocker).
func TestRemovePerChildBlockAfterRankReorder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)

	// Create blocker epic A and blocked epic B.
	epicA, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Blocker epic A"), Lane: storage.DefaultLane, Topic: "dep", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(epicA) error = %v", err)
	}
	epicB, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Blocked epic B"), Lane: storage.DefaultLane, Topic: "dep", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(epicB) error = %v", err)
	}

	// Create children of B.
	childB1, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Child B.1"), Lane: storage.DefaultLane, Topic: "dep", IssueType: "task", Priority: 0, ParentID: epicB.ID})
	if err != nil {
		t.Fatalf("CreateIssue(childB1) error = %v", err)
	}
	childB2, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Child B.2"), Lane: storage.DefaultLane, Topic: "dep", IssueType: "task", Priority: 0, ParentID: epicB.ID})
	if err != nil {
		t.Fatalf("CreateIssue(childB2) error = %v", err)
	}
	childB3, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Child B.3"), Lane: storage.DefaultLane, Topic: "dep", IssueType: "task", Priority: 0, ParentID: epicB.ID})
	if err != nil {
		t.Fatalf("CreateIssue(childB3) error = %v", err)
	}

	// Add epic-to-epic block: A blocks B.
	// Store convention: src=blocked (B), dst=blocker (A).
	if _, err := st.AddRelation(ctx, storage.AddRelationInput{SrcID: epicB.ID, DstID: epicA.ID, Type: "blocked-by", CreatedBy: "tester"}); err != nil {
		t.Fatalf("AddRelation(epic-level block) error = %v", err)
	}

	// Add per-child blocks: A blocks B.1, B.2, B.3.
	for _, childID := range []model.ID{childB1.ID, childB2.ID, childB3.ID} {
		if _, err := st.AddRelation(ctx, storage.AddRelationInput{SrcID: childID, DstID: epicA.ID, Type: "blocked-by", CreatedBy: "tester"}); err != nil {
			t.Fatalf("AddRelation(per-child block %s) error = %v", childID, err)
		}
	}

	// Rank A above B.
	if _, err := st.RankAbove(ctx, epicA.ID, epicB.ID); err != nil {
		t.Fatalf("RankAbove(A, B) error = %v", err)
	}

	// Remove per-child blocks.
	for _, childID := range []model.ID{childB1.ID, childB2.ID, childB3.ID} {
		if err := st.RemoveRelation(ctx, childID, epicA.ID, "blocked-by"); err != nil {
			t.Errorf("RemoveRelation(per-child block %s) error = %v", childID, err)
		}
	}

	// Remove epic-level block.
	if err := st.RemoveRelation(ctx, epicB.ID, epicA.ID, "blocked-by"); err != nil {
		t.Fatalf("RemoveRelation(epic-level block) error = %v", err)
	}
}

// GetIssueDetail.Siblings is the parent's other children in rank order, never
// the focal issue itself. Parentless issues and only children have no siblings.
func TestStoreGetIssueDetailSiblings(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)

	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic"), Lane: storage.DefaultLane, Topic: "sib", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}
	// Created bottom-to-bottom so creation order equals rank order.
	first, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("First"), Lane: storage.DefaultLane, Topic: "sib", IssueType: "task", Priority: 0, ParentID: epic.ID, Placement: storage.RankBottom})
	if err != nil {
		t.Fatalf("CreateIssue(first) error = %v", err)
	}
	focus, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Focus"), Lane: storage.DefaultLane, Topic: "sib", IssueType: "task", Priority: 0, ParentID: epic.ID, Placement: storage.RankBottom})
	if err != nil {
		t.Fatalf("CreateIssue(focus) error = %v", err)
	}
	third, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Third"), Lane: storage.DefaultLane, Topic: "sib", IssueType: "task", Priority: 0, ParentID: epic.ID, Placement: storage.RankBottom})
	if err != nil {
		t.Fatalf("CreateIssue(third) error = %v", err)
	}

	detail, err := st.GetIssueDetail(ctx, focus.ID)
	if err != nil {
		t.Fatalf("GetIssueDetail(focus) error = %v", err)
	}
	if got, want := issueIDs(detail.Siblings), []model.ID{first.ID, third.ID}; model.JoinIDs(got, ",") != model.JoinIDs(want, ",") {
		t.Fatalf("Siblings ids = %#v, want %#v (rank order, self excluded)", got, want)
	}
	if containsIssueID(detail.Siblings, focus.ID) {
		t.Fatalf("Siblings must exclude the focal issue, got %#v", issueIDs(detail.Siblings))
	}

	// A parentless issue has no siblings.
	epicDetail, err := st.GetIssueDetail(ctx, epic.ID)
	if err != nil {
		t.Fatalf("GetIssueDetail(epic) error = %v", err)
	}
	if len(epicDetail.Siblings) != 0 {
		t.Fatalf("parentless issue Siblings = %#v, want empty", issueIDs(epicDetail.Siblings))
	}

	// An only child has a parent but no siblings.
	soloEpic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Solo epic"), Lane: storage.DefaultLane, Topic: "sib", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(soloEpic) error = %v", err)
	}
	only, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Only"), Lane: storage.DefaultLane, Topic: "sib", IssueType: "task", Priority: 0, ParentID: soloEpic.ID, Placement: storage.RankBottom})
	if err != nil {
		t.Fatalf("CreateIssue(only) error = %v", err)
	}
	onlyDetail, err := st.GetIssueDetail(ctx, only.ID)
	if err != nil {
		t.Fatalf("GetIssueDetail(only) error = %v", err)
	}
	if len(onlyDetail.Siblings) != 0 {
		t.Fatalf("only-child Siblings = %#v, want empty", issueIDs(onlyDetail.Siblings))
	}
}

// Deleting an archived issue moves it to Deleted outright — the archive stamp
// is dropped, not stacked — and restoring it lands on Live, not the prior
// Archived.
func TestDeleteArchivedIssueDropsArchiveStamp(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "retention", IssueType: "epic", Priority: 1})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}

	issue, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Retention edge"), Lane: storage.DefaultLane, Topic: "retention", IssueType: "task", ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue() error = %v", err)
	}
	if _, err := st.Apply(ctx, issue.ID, storage.Change{Action: model.Archive{}, Actor: "tester"}); err != nil {
		t.Fatalf("Apply(archive) error = %v", err)
	}
	deleted, err := st.Apply(ctx, issue.ID, storage.Change{Action: model.Delete{}, Actor: "tester"})
	if err != nil {
		t.Fatalf("Apply(delete) on archived issue error = %v", err)
	}
	if _, ok := deleted.Issue.Retention().(model.Deleted); !ok {
		t.Fatalf("delete on archived issue = %#v, want Deleted", deleted.Issue.Retention())
	}
	restored, err := st.Apply(ctx, issue.ID, storage.Change{Action: model.Restore{}, Actor: "tester"})
	if err != nil {
		t.Fatalf("Apply(restore) error = %v", err)
	}
	if _, ok := restored.Issue.Retention().(model.Live); !ok {
		t.Fatalf("restore after delete-on-archived = %#v, want Live", restored.Issue.Retention())
	}
}

// currentHistory is issueID's history as it stands now, which a plan made
// against a stale snapshot of the row still reads, as Apply's would.
func currentHistory(t *testing.T, ctx context.Context, st *Store, issueID model.ID) []model.IssueEvent {
	t.Helper()
	events, err := st.ListEvents(ctx, issueID)
	if err != nil {
		t.Fatalf("ListEvents(%s) error = %v", issueID, err)
	}
	return events
}
