package conformance

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// A ticket has the labels of every epic above it while it sits under them,
// nearest epic first, each naming its epic, and none of them is stored on it:
// a label filter finds it by them, moving it or taking the label off the epic
// takes them away at once, and an export, the stored record, carries none.
func aTicketHasItsEpicsLabelsWhileUnderThem(t *testing.T, ctx context.Context, st storage.Store, _ *clock) {
	outer := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("outer"), Lane: storage.SharedLane, Topic: "core", IssueType: model.TypeEpic, Labels: []string{"perf"}})
	inner := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("inner"), Lane: storage.SharedLane, Topic: "core", IssueType: model.TypeEpic, ParentID: outer.ID, Labels: []string{"ui"}})
	elsewhere := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("elsewhere"), Lane: storage.SharedLane, Topic: "core", IssueType: model.TypeEpic})
	ticket := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("ticket"), Lane: storage.SharedLane, Topic: "core", ParentID: inner.ID, Labels: []string{"own"}})

	underBoth := []model.InheritedLabel{{Label: "ui", From: inner.ID}, {Label: "perf", From: outer.ID}}
	inherits := func(what string, got model.Issue, want []model.InheritedLabel) {
		t.Helper()
		if !slices.Equal(got.Inherited, want) {
			t.Errorf("%s: %s inherits %v, want %v", what, got.ID, got.Inherited, want)
		}
		if !slices.Equal(model.RawTexts(got.Labels), []string{"own"}) && got.ID == ticket.ID {
			t.Errorf("%s: %s carries %v, want only its own label", what, got.ID, got.Labels)
		}
	}
	inherits("the created issue", ticket, underBoth)
	inherits("a read", mustGet(t, ctx, st, ticket.ID), underBoth)

	holders := func(what string, filter storage.ListIssuesFilter, want ...model.ID) {
		t.Helper()
		var got []model.ID
		for _, issue := range mustList(t, ctx, st, filter) {
			got = append(got, issue.ID)
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s: ListIssues(labels %v) = %v, want %v", what, filter.LabelsAll, got, want)
		}
	}
	holders("an outer epic's label", storage.ListIssuesFilter{LabelsAll: []string{"perf"}}, outer.ID, inner.ID, ticket.ID)
	holders("an inherited and an own label", storage.ListIssuesFilter{LabelsAll: []string{"perf", "own"}}, ticket.ID)
	if got := mustList(t, ctx, st, storage.ListIssuesFilter{LabelsAll: []string{"perf"}, Limit: 1}); len(got) != 1 {
		t.Errorf("ListIssues(labels [perf], limit 1) returned %d issues, want 1", len(got))
	}

	encoded, err := json.Marshal(mustExport(t, ctx, st))
	if err != nil {
		t.Fatalf("marshal the export: %v", err)
	}
	if strings.Contains(string(encoded), "inherited_labels") {
		t.Errorf("the export carries inherited labels, which no row stores:\n%s", encoded)
	}
	for _, label := range mustExport(t, ctx, st).Labels {
		if label.IssueID == ticket.ID && label.Name != "own" {
			t.Errorf("the ticket stores label %q, want only its own", label.Name)
		}
	}

	if _, err := st.Apply(ctx, outer.ID, storage.RemoveLabel{Name: "perf", Actor: "ada"}); err != nil {
		t.Fatalf("remove perf from the outer epic: %v", err)
	}
	inherits("the outer epic's label removed", mustGet(t, ctx, st, ticket.ID), []model.InheritedLabel{{Label: "ui", From: inner.ID}})
	holders("a label no epic carries now", storage.ListIssuesFilter{LabelsAll: []string{"perf"}})

	if _, err := st.SetParent(ctx, storage.SetParentInput{ChildID: ticket.ID, ParentID: elsewhere.ID, CreatedBy: "ada"}); err != nil {
		t.Fatalf("move the ticket to another epic: %v", err)
	}
	inherits("moved out", mustGet(t, ctx, st, ticket.ID), nil)
	holders("a label the ticket's old epic carries", storage.ListIssuesFilter{LabelsAll: []string{"ui"}}, inner.ID)
}

// A label a ticket has only from an epic above it is not the ticket's to
// remove: the refusal names the epic it is carried by.
func anInheritedLabelIsRemovedFromItsEpic(t *testing.T, ctx context.Context, st storage.Store, _ *clock) {
	epic := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("epic"), Lane: storage.SharedLane, Topic: "core", IssueType: model.TypeEpic, Labels: []string{"needs-design"}})
	ticket := mustCreate(t, ctx, st, storage.CreateIssueInput{Title: storage.MustParseTitle("ticket"), Lane: storage.SharedLane, Topic: "core", ParentID: epic.ID})
	_, err := st.Apply(ctx, ticket.ID, storage.RemoveLabel{Name: "needs-design", Actor: "ada"})
	if err == nil || !strings.Contains(err.Error(), "lit label rm "+epic.ID.Raw()+" needs-design") {
		t.Fatalf("remove an inherited label from the ticket: error = %v, want a refusal naming `lit label rm %s needs-design`", err, epic.ID)
	}
	if got := mustGet(t, ctx, st, epic.ID).Labels; !slices.Equal(model.RawTexts(got), []string{"needs-design"}) {
		t.Errorf("the refused removal changed the epic's labels to %v", got)
	}
}
