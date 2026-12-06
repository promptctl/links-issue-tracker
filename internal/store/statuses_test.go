package store

import (
	"context"
	"database/sql"
	"reflect"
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
	if !strings.Contains(found[0], ghost.ID.Raw()+" (ghost)") || strings.Contains(found[0], kept.ID.Raw()) || !strings.Contains(found[0], "the next 'lit config apply' carries each onto a status of that category") {
		t.Errorf("warning = %q, want it to name %s (ghost), not %s, and the apply that carries it", found[0], ghost.ID, kept.ID)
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

// A ticket in a status the set in force does not define reads in the category
// its row's close gives it: a closed one is finished, with its close, so it is
// no live work, and an edit keeps it so. The next apply carries it onto a
// status of that category with its close and records the settle; an apply
// that renames its status into another category is refused, naming it, and
// writes nothing.
func TestAnUndefinedStatusReadsInItsRowsCategoryUntilAnApplyCarriesIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("epic"), Lane: storage.SharedLane, Topic: "core", IssueType: "epic"})
	if err != nil {
		t.Fatalf("CreateIssue epic error = %v", err)
	}
	newLeaf := func(title string) model.Issue {
		t.Helper()
		leaf, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle(title), Lane: storage.SharedLane, Topic: "core", ParentID: epic.ID})
		if err != nil {
			t.Fatalf("CreateIssue %s error = %v", title, err)
		}
		return leaf
	}
	ticket, loose := newLeaf("shipped elsewhere"), newLeaf("in qa elsewhere")
	shut, err := st.Apply(ctx, ticket.ID, storage.Change{Action: model.Close{Outcome: model.Wontfix{}}, Actor: "ada"})
	if err != nil {
		t.Fatalf("Apply close error = %v", err)
	}
	for id, status := range map[model.ID]string{ticket.ID: "shipped", loose.ID: "qa"} {
		if _, err := st.db.ExecContext(ctx, `UPDATE issues SET status_name = ? WHERE id = ?`, status, id); err != nil {
			t.Fatalf("seed an undefined status: %v", err)
		}
	}
	if err := st.commitWorkingSet(ctx, "seed undefined statuses"); err != nil {
		t.Fatalf("commit the undefined statuses: %v", err)
	}
	reads := func(when string, id model.ID, wantStatus model.StatusName, wantCategory model.Category, wantClose bool) {
		t.Helper()
		read, err := st.GetIssue(ctx, id)
		if err != nil {
			t.Fatalf("%s: GetIssue error = %v", when, err)
		}
		if read.StatusName() != wantStatus || read.Category() != wantCategory || read.InPlay() == (wantCategory == model.CategoryFinished) {
			t.Errorf("%s: %s is in %q (%s, in play %t), want %q (%s)", when, id, read.StatusName(), read.Category(), read.InPlay(), wantStatus, wantCategory)
		}
		if !wantClose {
			return
		}
		if got, want := read.ClosedAtValue(), shut.Issue.ClosedAtValue(); got == nil || !got.Equal(*want) {
			t.Errorf("%s: closed_at = %v, want %v, the close it was closed with", when, got, want)
		}
		if got := read.ResolutionValue(); got == nil || *got != model.ResolutionWontfix {
			t.Errorf("%s: resolution = %v, want wontfix", when, got)
		}
	}

	reads("as landed", ticket.ID, "shipped", model.CategoryFinished, true)
	reads("as landed", loose.ID, "qa", model.CategoryNotStarted, false)
	if _, err := st.Apply(ctx, ticket.ID, storage.Change{Fields: storage.UpdateIssueInput{Title: strptr("shipped elsewhere, retitled")}}); err != nil {
		t.Fatalf("Apply retitle error = %v", err)
	}
	reads("after an edit", ticket.ID, "shipped", model.CategoryFinished, true)

	over, err := st.ConfigInForce(ctx)
	if err != nil {
		t.Fatalf("ConfigInForce error = %v", err)
	}
	across := configtest.Project(t, "[statuses]\nnot_started = [\"open\"]\nactive = [\"impl\"]\nfinished = [\"closed\"]\n[statuses.renamed_from]\nimpl = [\"qa\"]\n")
	if _, _, err := st.ApplyConfig(ctx, storage.ApplyConfigInput{Content: across, By: "test", Against: over}); err == nil || !strings.Contains(err.Error(), "statuses.renamed_from.impl") || !strings.Contains(err.Error(), loose.ID.Raw()) {
		t.Fatalf("apply renaming not-started qa to active impl error = %v, want a refusal naming statuses.renamed_from.impl and %s", err, loose.ID)
	}
	reads("after the refused apply", ticket.ID, "shipped", model.CategoryFinished, true)
	reads("after the refused apply", loose.ID, "qa", model.CategoryNotStarted, false)

	configtest.Apply(t, st, "[statuses]\nnot_started = [\"open\"]\nactive = [\"impl\"]\nfinished = [\"closed\"]\n")
	reads("after an apply", ticket.ID, "closed", model.CategoryFinished, true)
	reads("after an apply", loose.ID, "open", model.CategoryNotStarted, false)
	events, err := st.ListEvents(ctx, ticket.ID)
	if err != nil {
		t.Fatalf("ListEvents error = %v", err)
	}
	var settles [][]model.FieldChange
	for _, event := range events {
		if event.Action == model.ActionSettle {
			settles = append(settles, event.Changes)
		}
	}
	if want := []model.FieldChange{{Field: "status", From: "shipped", To: "closed"}}; len(settles) != 1 || !reflect.DeepEqual(settles[0], want) {
		t.Errorf("settle events = %+v, want one moving status shipped to closed and leaving the close", settles)
	}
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

// A read the statuses in force change under is taken again under the new
// ones. An apply landing between the read of the set and the read of the rows
// would hand the rows it carried to a set that does not define them, and an
// active ticket would read as not started.
func TestAReadAnApplyLandsUnderIsRetakenUnderTheStatusesItPutsInForce(t *testing.T) {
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
	var notices strings.Builder
	st.stderr = &notices
	// landAmidTheRead lands content once, at the first read of the set after
	// it is armed; the apply's own reads pass through the hook disarmed.
	landAmidTheRead := func(content string) {
		armed := true
		st.statusesReadHookForTest = func() {
			if !armed {
				return
			}
			armed = false
			configtest.Apply(t, st, content)
		}
	}

	landAmidTheRead("[statuses]\nnot_started = [\"open\"]\nactive = [\"impl\"]\nfinished = [\"closed\"]\n")
	got, err := st.GetIssue(ctx, ticket.ID)
	if err != nil {
		t.Fatalf("GetIssue error = %v", err)
	}
	if got.StatusName() != "impl" || got.Category() != model.CategoryActive {
		t.Errorf("GetIssue amid an apply = %q (%s), want impl (active), as the apply carried it", got.StatusName(), got.Category())
	}

	landAmidTheRead("[statuses]\nnot_started = [\"open\"]\nactive = [\"doing\"]\nfinished = [\"closed\"]\n")
	listed, err := st.ListIssues(ctx, storage.ListIssuesFilter{IDs: []model.ID{ticket.ID}})
	if err != nil {
		t.Fatalf("ListIssues error = %v", err)
	}
	if len(listed) != 1 || listed[0].StatusName() != "doing" || listed[0].Category() != model.CategoryActive {
		t.Errorf("ListIssues amid an apply = %+v, want the ticket in doing (active), as the apply carried it", listed)
	}
	if got := strings.Count(notices.String(), "a config apply landed while this read ran"); got != 2 {
		t.Errorf("retake notices = %d in %q, want 2, one per read an apply landed under", got, notices.String())
	}
}
