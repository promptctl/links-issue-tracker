package store

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/config/configtest"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// TestSyncReconcileCarriesTicketsOntoTheMergedStatusesAndReportsThem: A
// applies a config that renames review to qa and pushes; B, not having heard,
// moves a ticket into review. The reconcile carries B's ticket onto the merged
// config's statuses, writes the move as a settle event, and reports it on the
// landing, as lit config apply reports the tickets its apply carried.
func TestSyncReconcileCarriesTicketsOntoTheMergedStatusesAndReportsThem(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rootA := migratedDoltDir(t)
	rootB := unrelatedDoltDir(t)
	remoteURL := "file://" + filepath.Join(t.TempDir(), "remote")

	epic := seedReconcileRemote(t, ctx, rootA, remoteURL)
	adoptRemote(t, ctx, rootB, remoteURL)

	stA := openOrFatal(t, ctx, rootA)
	configtest.Apply(t, stA, "[statuses]\nnot_started = [\"open\"]\nactive = [\"plan\", \"impl\", \"qa\", \"merge\"]\nfinished = [\"closed\"]\n\n[statuses.renamed_from]\nqa = [\"review\"]\n")
	if err := stA.Close(); err != nil {
		t.Fatalf("Close(A): %v", err)
	}
	syncA := openSyncOrFatal(t, ctx, rootA)
	if _, err := syncA.SyncPush(ctx, remoteName(t, "origin"), "master", false, false); err != nil {
		t.Fatalf("SyncPush(A): %v", err)
	}
	if err := syncA.Close(); err != nil {
		t.Fatalf("Close(A sync): %v", err)
	}

	stB := openOrFatal(t, ctx, rootB)
	ticket := createOrFatal(t, ctx, stB, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("in review"), Lane: storage.DefaultLane, Topic: "topic", ParentID: epic})
	for _, action := range []model.StatusAction{model.Start{Assignee: "ada"}, model.Move{To: "review"}} {
		if _, err := stB.Apply(ctx, ticket.ID, storage.Change{Action: action, Actor: "ada"}); err != nil {
			t.Fatalf("Apply(%T): %v", action, err)
		}
	}
	if err := stB.Close(); err != nil {
		t.Fatalf("Close(B): %v", err)
	}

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
	if want := []model.StatusSettle{{IssueID: ticket.ID, From: "review", To: "qa"}}; !reflect.DeepEqual(res.Settled, want) {
		t.Errorf("Settled = %+v, want %+v", res.Settled, want)
	}
	read, err := syncB.GetIssue(ctx, ticket.ID)
	if err != nil {
		t.Fatalf("GetIssue: %v", err)
	}
	if read.StatusName() != "qa" {
		t.Errorf("%s after the reconcile is in %q, want qa", ticket.ID, read.StatusName())
	}
}
