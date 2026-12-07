package cli

import (
	"slices"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/workflows"
)

// hydratedIssue builds a model.Issue with a real lifecycle under the default
// status set without a store — model.HydrateStatus is the pure boundary the
// model package itself exposes for exactly this. [LAW:effects-at-boundaries]
func hydratedIssue(t *testing.T, id model.ID, labels []string, status model.StatusName) model.Issue {
	t.Helper()
	return hydratedIssueIn(t, model.DefaultStatuses(), id, labels, status)
}

// hydratedIssueIn is hydratedIssue under the status set set.
func hydratedIssueIn(t *testing.T, set model.StatusSet, id model.ID, labels []string, status model.StatusName) model.Issue {
	t.Helper()
	issue, err := model.HydrateStatus(model.Issue{ID: id, IssueType: model.TypeTask, Labels: model.Texts(labels)}, model.StatusView{Value: status}, set)
	if err != nil {
		t.Fatalf("HydrateStatus() error = %v", err)
	}
	return issue
}

func TestShowTicketOccasion(t *testing.T) {
	t.Parallel()
	issue := hydratedIssue(t, "lit-1", []string{"need-design"}, "open")
	got := showTicketOccasion(issue)
	want := workflows.Occasion{Event: workflows.EventShowTicket, IssueID: "lit-1", Labels: []string{"need-design"}}
	if got.Event != want.Event || got.IssueID != want.IssueID || !slices.Equal(got.Labels, want.Labels) {
		t.Fatalf("showTicketOccasion() = %+v, want %+v", got, want)
	}
	if got.Entered != nil || got.Exited != nil {
		t.Fatalf("showTicketOccasion() carries a transition: %+v", got)
	}
}

func TestBacklogOccasionCarriesNoSingleTicket(t *testing.T) {
	t.Parallel()
	got := backlogOccasion()
	if got.Event != workflows.EventShowBacklog {
		t.Fatalf("backlogOccasion().Event = %q, want %q", got.Event, workflows.EventShowBacklog)
	}
	if got.IssueID != "" || got.Labels != nil || got.Entered != nil || got.Exited != nil {
		t.Fatalf("backlogOccasion() = %+v, want only Event set", got)
	}
}

func TestNextPulledOccasion(t *testing.T) {
	t.Parallel()
	issue := hydratedIssue(t, "lit-2", []string{"epic-child"}, "open")
	got := nextPulledOccasion(issue)
	if got.Event != workflows.EventNextPulled || got.IssueID != "lit-2" || !slices.Equal(got.Labels, []string{"epic-child"}) {
		t.Fatalf("nextPulledOccasion() = %+v", got)
	}
}

func TestTicketCreatedOccasion(t *testing.T) {
	t.Parallel()
	issue := hydratedIssue(t, "lit-3", []string{"needs-triage"}, "open")
	got := ticketCreatedOccasion(issue)
	if got.Event != workflows.EventTicketCreated || got.IssueID != "lit-3" || !slices.Equal(got.Labels, []string{"needs-triage"}) {
		t.Fatalf("ticketCreatedOccasion() = %+v", got)
	}
}

func TestTicketUpdatedOccasionCarriesNoTransition(t *testing.T) {
	t.Parallel()
	issue := hydratedIssue(t, "lit-4", []string{"blocked"}, "plan")
	got := ticketUpdatedOccasion(issue)
	if got.Event != workflows.EventTicketUpdated || got.IssueID != "lit-4" || !slices.Equal(got.Labels, []string{"blocked"}) {
		t.Fatalf("ticketUpdatedOccasion() = %+v", got)
	}
	if got.Entered != nil || got.Exited != nil {
		t.Fatalf("ticketUpdatedOccasion() carries a transition: %+v", got)
	}
}

func TestCommentAddedOccasion(t *testing.T) {
	t.Parallel()
	issue := hydratedIssue(t, "lit-5", []string{"discuss"}, "open")
	got := commentAddedOccasion(issue)
	if got.Event != workflows.EventCommentAdded || got.IssueID != "lit-5" || !slices.Equal(got.Labels, []string{"discuss"}) {
		t.Fatalf("commentAddedOccasion() = %+v", got)
	}
}

// TestTransitionOccasionExitsAndEntersOneStatus: every lifecycle transition
// fires its event with the status it moved the ticket out of and the one it
// moved it into; a call that leaves the ticket where it was exits and enters
// nothing.
func TestTransitionOccasionExitsAndEntersOneStatus(t *testing.T) {
	t.Parallel()
	at := func(status model.StatusName) ticketState {
		return ticketState{issue: hydratedIssue(t, "lit-9", []string{"tracked"}, status)}
	}
	custom := customStatusSet(t)
	inCustom := func(status model.StatusName) ticketState {
		return ticketState{issue: hydratedIssueIn(t, custom, "lit-9", []string{"tracked"}, status)}
	}
	cases := []struct {
		name        string
		action      model.Action
		before      ticketState
		after       ticketState
		wantEvent   workflows.Event
		wantExited  []string
		wantEntered []string
	}{
		{"start", model.Start{Assignee: "claude"}, at("open"), at("plan"),
			workflows.EventWorkStarted, []string{"open"}, []string{"plan"}},
		{"reclaim", model.Start{Assignee: "claude"}, at("review"), at("review"),
			workflows.EventWorkStarted, nil, nil},
		{"done", model.Done{}, at("merge"), at("closed"),
			workflows.EventWorkFinished, []string{"merge"}, []string{"closed"}},
		{"close", model.Close{Outcome: model.Wontfix{}}, at("open"), at("closed"),
			workflows.EventTicketClosed, []string{"open"}, []string{"closed"}},
		{"reopen", model.Reopen{}, at("closed"), at("open"),
			workflows.EventTicketReopened, []string{"closed"}, []string{"open"}},
		{"move", model.Move{To: "review"}, at("impl"), at("review"),
			workflows.EventStatusMoved, []string{"impl"}, []string{"review"}},
		{"move unchanged", model.Move{To: "review"}, at("review"), at("review"),
			workflows.EventStatusMoved, nil, nil},
		{"start under a custom set", model.Start{Assignee: "claude"}, inCustom("icebox"), inCustom("doing"),
			workflows.EventWorkStarted, []string{"icebox"}, []string{"doing"}},
		{"move under a custom set", model.Move{To: "qa"}, inCustom("doing"), inCustom("qa"),
			workflows.EventStatusMoved, []string{"doing"}, []string{"qa"}},
		{"done under a custom set", model.Done{}, inCustom("qa"), inCustom("shipped"),
			workflows.EventWorkFinished, []string{"qa"}, []string{"shipped"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, fires := transitionOccasion(tc.action, tc.before, tc.after)
			if !fires {
				t.Fatalf("transitionOccasion(%T) fires = false, want an occasion", tc.action)
			}
			if got.Event != tc.wantEvent {
				t.Fatalf("Event = %q, want %q", got.Event, tc.wantEvent)
			}
			if got.IssueID != "lit-9" {
				t.Fatalf("IssueID = %q, want lit-9", got.IssueID)
			}
			if !slices.Equal(got.Labels, []string{"tracked"}) {
				t.Fatalf("Labels = %v, want [tracked]", got.Labels)
			}
			if !slices.Equal(got.Exited, tc.wantExited) || !slices.Equal(got.Entered, tc.wantEntered) {
				t.Fatalf("Exited/Entered = %v/%v, want %v/%v", got.Exited, got.Entered, tc.wantExited, tc.wantEntered)
			}
		})
	}
}

// Archive, unarchive, delete and restore are no lifecycle transition: they
// fire no occasion, whatever state the ticket is in.
func TestRetentionActionsFireNothing(t *testing.T) {
	t.Parallel()
	inReview := ticketState{issue: hydratedIssue(t, "lit-9", nil, "review")}
	for _, action := range []model.Action{model.Archive{}, model.Unarchive{}, model.Delete{}, model.Restore{}} {
		if got, fires := transitionOccasion(action, inReview, inReview); fires {
			t.Errorf("transitionOccasion(%T) = %+v, want no occasion", action, got)
		}
	}
}

// A ticket's occasion carries every label it has, so a workflow bound to a
// label its epic carries fires for the ticket while it sits under that epic.
func TestAnOccasionCarriesTheLabelsATicketInherits(t *testing.T) {
	t.Parallel()
	issue := hydratedIssue(t, "lit-1", []string{"alpha"}, "open")
	issue.Inherited = []model.InheritedLabel{{Label: "needs-design", From: "epic-1"}, {Label: "alpha", From: "epic-1"}}
	if got, want := showTicketOccasion(issue).Labels, []string{"alpha", "needs-design"}; !slices.Equal(got, want) {
		t.Fatalf("showTicketOccasion().Labels = %v, want the ticket's own then what it inherits, once each: %v", got, want)
	}
}
