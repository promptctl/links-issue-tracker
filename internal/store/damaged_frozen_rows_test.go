package store

import (
	"context"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// A row out of the flow that a sync or a restore landed damaged is one the
// reads of live work have no use for, so it fails none of them: a live epic's
// state counts no archived or deleted child, so the epic's listing, the live
// set and doctor all answer over an archived child and a deleted child whose
// timestamps do not parse, and over a top-level archived row the same.
func TestADamagedRowOutOfTheFlowFailsNoReadOfLiveWork(t *testing.T) {
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	epic := mustCreate(t, st, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	mustCreate(t, st, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Live"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	shelved := mustCreate(t, st, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Shelved"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	gone := mustCreate(t, st, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Gone"), Lane: storage.DefaultLane, Topic: "core", ParentID: epic.ID})
	other := mustCreate(t, st, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Other"), Lane: storage.DefaultLane, Topic: "core", IssueType: model.TypeEpic})
	for _, damage := range []struct {
		id     model.ID
		action model.Action
		column string
	}{{shelved.ID, model.Archive{}, "archived_at"}, {gone.ID, model.Delete{}, "deleted_at"}, {other.ID, model.Archive{}, "archived_at"}} {
		if _, err := st.Apply(ctx, damage.id, storage.Change{Action: damage.action, Actor: "test"}); err != nil {
			t.Fatalf("Apply(%s, %T) error = %v", damage.id, damage.action, err)
		}
		if _, err := st.db.ExecContext(ctx, `UPDATE issues SET `+damage.column+` = 'garbage' WHERE id = ?`, damage.id); err != nil {
			t.Fatalf("damage %s error = %v", damage.id, err)
		}
	}

	if _, err := st.ListIssues(ctx, storage.ListIssuesFilter{}); err != nil {
		t.Errorf("ListIssues() error = %v, want the live work listed", err)
	}
	if _, err := st.liveIssueIDs(ctx); err != nil {
		t.Errorf("liveIssueIDs() error = %v, want the live set", err)
	}
	if _, err := st.Doctor(ctx); err != nil {
		t.Errorf("Doctor() error = %v, want a report", err)
	}
}
