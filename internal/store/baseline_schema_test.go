package store

import (
	"context"
	"sort"
	"strings"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// TestBaselineSchemaParsesEmbeddedMigration pins the baseline parser against
// the actual embedded 00001_baseline.sql: every table and its full column set
// must be recovered, and no table-level constraint clause may leak in as a
// pseudo-column. This is the adoption oracle — if the parse drifts from the
// file, adoption verifies the wrong shape, so the contract is locked here.
func TestBaselineSchemaParsesEmbeddedMigration(t *testing.T) {
	t.Parallel()
	schema, err := baselineSchema()
	if err != nil {
		t.Fatalf("baselineSchema() error = %v", err)
	}

	want := map[string][]string{
		"meta":                {"meta_key", "meta_value"},
		"issues":              {"id", "title", "description", "agent_prompt", "status", "priority", "issue_type", "topic", "assignee", "created_at", "updated_at", "closed_at", "archived_at", "deleted_at", "item_rank"},
		"relations":           {"src_id", "dst_id", "type", "created_at", "created_by"},
		"comments":            {"id", "issue_id", "body", "created_at", "created_by"},
		"labels":              {"issue_id", "label", "created_at", "created_by"},
		"issue_events":        {"id", "issue_id", "action", "reason", "actor", "created_at"},
		"issue_event_changes": {"event_id", "field", "from_value", "to_value"},
	}

	if len(schema) != len(want) {
		t.Fatalf("parsed %d tables, want %d: got keys %v", len(schema), len(want), sortedKeys(schema))
	}
	for table, wantCols := range want {
		gotCols, ok := schema[table]
		if !ok {
			t.Errorf("missing table %q in parsed schema", table)
			continue
		}
		got := append([]string(nil), gotCols...)
		exp := append([]string(nil), wantCols...)
		sort.Strings(got)
		sort.Strings(exp)
		if strings.Join(got, ",") != strings.Join(exp, ",") {
			t.Errorf("table %q columns = %v, want %v", table, got, exp)
		}
	}
}

// TestOpenForwardMigratesPreConvergedColumnShape pins the contract that a
// workspace carrying every baseline table but with a pre-converged column
// shape (here, issues missing the topic column the baseline requires) is
// FORWARD-MIGRATED to v1 — not refused.
//
// [LAW:no-silent-failure] Old workspaces at any prior canonical shape
// reach v1 by forward migration, not by being told to recreate themselves.
// [LAW:dataflow-not-control-flow] The reconcile is idempotent and probe-
// driven; the missing column gets filled regardless of which earlier shape
// the workspace was at.
func TestOpenForwardMigratesPreConvergedColumnShape(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	doltRoot := migratedDoltDir(t)

	first, err := Open(ctx, testEnv(), testStderr(), doltRoot, "test-workspace-id")
	if err != nil {
		t.Fatalf("Open(first) error = %v", err)
	}
	// Seed a real issue so the forward migration must preserve it.
	epic, err := first.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Pre-migration epic"), Lane: storage.DefaultLane, Topic: "fwd", IssueType: "epic"})
	if err != nil {
		_ = first.Close()
		t.Fatalf("seed CreateIssue(epic) error = %v", err)
	}
	if _, err := first.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Pre-migration issue"), Lane: storage.DefaultLane, Topic: "fwd", IssueType: "task", Priority: 0, ParentID: epic.ID}); err != nil {
		_ = first.Close()
		t.Fatalf("seed CreateIssue error = %v", err)
	}
	// Revert post-baseline migrations, then simulate a pre-converged shape by
	// dropping a column the baseline requires, and strip goose history so the
	// next Open hits the adoption path on a genuine pre-goose (baseline-shaped)
	// workspace. The drop runs after the revert because the Down sections read
	// the head schema — 00007's reads issues.topic to find the unfiled epic.
	hijackToPreGooseReshaping(t, first, func() {
		if err := first.ExecRawForTest(ctx, `ALTER TABLE issues DROP COLUMN topic`); err != nil {
			_ = first.Close()
			t.Fatalf("drop topic column error = %v", err)
		}
	})
	if err := first.Close(); err != nil {
		t.Fatalf("Close(first) error = %v", err)
	}

	// Reopen — reconcile must forward-migrate the workspace, NOT refuse it.
	second, err := Open(ctx, testEnv(), testStderr(), doltRoot, "test-workspace-id")
	if err != nil {
		t.Fatalf("Open(second) error = %v — reconcile must forward-migrate pre-converged workspaces, not refuse", err)
	}
	defer second.Close()
	// topic column is back, and the store holds the shape HEAD reads.
	missing, err := second.verifyConvergedShape(ctx, liveRevision)
	if err != nil {
		t.Fatalf("verifyConvergedShape() error = %v", err)
	}
	if len(missing) != 0 {
		t.Fatalf("after forward migration, the converged shape is still missing: %v", missing)
	}
	// Adoption stamps baseline, then Open forward-migrates to HEAD.
	v, err := second.recordedMigrationVersion(ctx)
	if err != nil {
		t.Fatalf("recordedMigrationVersion() error = %v", err)
	}
	if v != headVersion(t) {
		t.Fatalf("goose version = %d, want %d", v, headVersion(t))
	}
	// The seeded row survived the forward migration with its data intact.
	issues, err := second.ListIssues(ctx, storage.ListIssuesFilter{SearchTerms: []string{"Pre-migration issue"}})
	if err != nil {
		t.Fatalf("ListIssues() error = %v", err)
	}
	if len(issues) != 1 {
		t.Fatalf("expected 1 issue to survive forward migration, got %d", len(issues))
	}
	if issues[0].Title != "Pre-migration issue" {
		t.Fatalf("issue title corrupted by migration: got %q", issues[0].Title)
	}
}
