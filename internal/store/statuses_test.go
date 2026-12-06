package store

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/config/configtest"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// A ticket holding a status the set in force does not define is what no
// write was there to settle, so doctor names it, and names only it: a ticket
// in a status the set defines is not reported.
func TestDoctorNamesATicketInAStatusTheSetDoesNotDefine(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("epic"), Lane: storage.SharedLane, Topic: "core", IssueType: "epic"})
	if err != nil {
		t.Fatalf("CreateIssue epic error = %v", err)
	}
	kept, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("kept"), Lane: storage.SharedLane, Topic: "core", ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue kept error = %v", err)
	}
	ghost, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("ghost"), Lane: storage.SharedLane, Topic: "core", ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue ghost error = %v", err)
	}

	clean, err := st.Doctor(ctx)
	if err != nil {
		t.Fatalf("Doctor() error = %v", err)
	}
	if clean.UndefinedStatuses != 0 {
		t.Fatalf("Doctor().UndefinedStatuses = %d with every ticket in a defined status, want 0", clean.UndefinedStatuses)
	}

	if _, err := st.db.ExecContext(ctx, `UPDATE issues SET status_name = 'ghost' WHERE id = ?`, ghost.ID); err != nil {
		t.Fatalf("seed an undefined status: %v", err)
	}
	if err := st.commitWorkingSet(ctx, "seed an undefined status"); err != nil {
		t.Fatalf("commit the undefined status: %v", err)
	}

	report, err := st.Doctor(ctx)
	if err != nil {
		t.Fatalf("Doctor() error = %v", err)
	}
	if report.UndefinedStatuses != 1 {
		t.Errorf("Doctor().UndefinedStatuses = %d, want 1", report.UndefinedStatuses)
	}
	var found []string
	for _, warning := range report.Warnings {
		if strings.Contains(warning, "do not define") {
			found = append(found, warning)
		}
	}
	if len(found) != 1 {
		t.Fatalf("Doctor() warnings naming undefined statuses = %q, want one", found)
	}
	if !strings.Contains(found[0], ghost.ID.Raw()+" (ghost)") || strings.Contains(found[0], kept.ID.Raw()) || !strings.Contains(found[0], "run 'lit config apply' to restore it whole") {
		t.Errorf("warning = %q, want it to name %s (ghost), not %s, and the apply that restores it", found[0], ghost.ID, kept.ID)
	}
	if len(report.Errors) != 0 {
		t.Errorf("Doctor().Errors = %q, want none: an undefined status is a warning", report.Errors)
	}
}

// Every leaf holds a status in the store: one an apply carried off a removed
// status stores the first status of its category, and the schema refuses a
// leaf with none, as it refuses an epic with one.
func TestEveryLeafStoresAStatus(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("epic"), Lane: storage.SharedLane, Topic: "core", IssueType: "epic"})
	if err != nil {
		t.Fatalf("CreateIssue epic error = %v", err)
	}
	ticket, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("ticket"), Lane: storage.SharedLane, Topic: "core", ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue ticket error = %v", err)
	}
	if _, err := st.Apply(ctx, ticket.ID, storage.Change{Action: model.Start{Assignee: "ada"}, Actor: "ada"}); err != nil {
		t.Fatalf("Apply start error = %v", err)
	}
	configtest.Apply(t, st, "[statuses]\nnot_started = [\"open\"]\nactive = [\"impl\"]\nfinished = [\"closed\"]\n")

	var stored sql.NullString
	if err := st.db.QueryRowContext(ctx, `SELECT status_name FROM issues WHERE id = ?`, ticket.ID).Scan(&stored); err != nil {
		t.Fatalf("read status_name: %v", err)
	}
	if !stored.Valid || stored.String != "impl" {
		t.Errorf("status_name of a ticket whose status the apply removed = %v, want impl, the first active status", stored)
	}
	if _, err := st.db.ExecContext(ctx, `UPDATE issues SET status_name = NULL WHERE id = ?`, ticket.ID); err == nil {
		t.Error("the store let a leaf hold no status")
	}
	if _, err := st.db.ExecContext(ctx, `UPDATE issues SET status_name = 'open' WHERE id = ?`, epic.ID); err == nil {
		t.Error("the store let an epic hold a status")
	}
}

// A ticket in a status the set in force does not define has no category, so
// neither an apply nor an edit loses what its row holds: an apply leaves it
// where it stands with its close, an edit writes its close back, and the
// config that defines its status restores it whole, a finished ticket with
// the close it was closed with.
func TestAnUndefinedStatusKeepsItsCloseUntilAConfigDefinesIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("epic"), Lane: storage.SharedLane, Topic: "core", IssueType: "epic"})
	if err != nil {
		t.Fatalf("CreateIssue epic error = %v", err)
	}
	ticket, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("shipped elsewhere"), Lane: storage.SharedLane, Topic: "core", ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue ticket error = %v", err)
	}
	shut, err := st.Apply(ctx, ticket.ID, storage.Change{Action: model.Close{Outcome: model.Wontfix{}}, Actor: "ada"})
	if err != nil {
		t.Fatalf("Apply close error = %v", err)
	}
	if _, err := st.db.ExecContext(ctx, `UPDATE issues SET status_name = 'shipped' WHERE id = ?`, ticket.ID); err != nil {
		t.Fatalf("seed an undefined status: %v", err)
	}
	if err := st.commitWorkingSet(ctx, "seed an undefined status"); err != nil {
		t.Fatalf("commit the undefined status: %v", err)
	}
	keepsItsClose := func(when string, wantCategory model.Category) {
		t.Helper()
		read, err := st.GetIssue(ctx, ticket.ID)
		if err != nil {
			t.Fatalf("%s: GetIssue error = %v", when, err)
		}
		if read.StatusName() != "shipped" || read.Category() != wantCategory {
			t.Errorf("%s: ticket is in %q (%s), want shipped (%s)", when, read.StatusName(), read.Category(), wantCategory)
		}
		if got, want := read.ClosedAtValue(), shut.Issue.ClosedAtValue(); got == nil || !got.Equal(*want) {
			t.Errorf("%s: closed_at = %v, want %v, the close it was closed with", when, got, want)
		}
		if got := read.ResolutionValue(); got == nil || *got != model.ResolutionWontfix {
			t.Errorf("%s: resolution = %v, want wontfix", when, got)
		}
	}

	configtest.Apply(t, st, "[statuses]\nnot_started = [\"open\"]\nactive = [\"impl\"]\nfinished = [\"closed\"]\n")
	keepsItsClose("after an apply that does not define it", model.CategoryNotStarted)
	if _, err := st.Apply(ctx, ticket.ID, storage.Change{Fields: storage.UpdateIssueInput{Title: strptr("shipped elsewhere, retitled")}}); err != nil {
		t.Fatalf("Apply retitle error = %v", err)
	}
	keepsItsClose("after an edit", model.CategoryNotStarted)
	events, err := st.ListEvents(ctx, ticket.ID)
	if err != nil {
		t.Fatalf("ListEvents error = %v", err)
	}
	for _, event := range events {
		if event.Action == model.ActionSettle {
			t.Errorf("a ticket in an undefined status recorded a settle %+v; a carry leaves it where it stands", event.Changes)
		}
	}

	configtest.Apply(t, st, "[statuses]\nnot_started = [\"open\"]\nactive = [\"impl\"]\nfinished = [\"closed\", \"shipped\"]\n")
	keepsItsClose("after the apply that defines it", model.CategoryFinished)
}

// A status name crosses into lit at the store row as it does at every read,
// since a sync lands rows another clone wrote: a name no status could have is
// refused at the read, naming the ticket, never shown or carried.
func TestAStoredStatusNameNoStatusCouldHaveIsRefused(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("epic"), Lane: storage.SharedLane, Topic: "core", IssueType: "epic"})
	if err != nil {
		t.Fatalf("CreateIssue epic error = %v", err)
	}
	ticket, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("ticket"), Lane: storage.SharedLane, Topic: "core", ParentID: epic.ID})
	if err != nil {
		t.Fatalf("CreateIssue ticket error = %v", err)
	}
	if _, err := st.db.ExecContext(ctx, "UPDATE issues SET status_name = 'Shipped\x1b[31m' WHERE id = ?", ticket.ID); err != nil {
		t.Fatalf("seed a malformed status: %v", err)
	}
	if err := st.commitWorkingSet(ctx, "seed a malformed status"); err != nil {
		t.Fatalf("commit the malformed status: %v", err)
	}
	if _, err := st.GetIssue(ctx, ticket.ID); err == nil || !strings.Contains(err.Error(), ticket.ID.Raw()) || !strings.Contains(err.Error(), "must be lowercase") {
		t.Fatalf("GetIssue of a malformed status error = %v, want a refusal naming %s", err, ticket.ID)
	}
}
