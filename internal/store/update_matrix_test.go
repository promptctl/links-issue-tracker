package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

func ptr[T any](v T) *T { return &v }

// transitionActionCount counts lifecycle-transition events (as opposed to plain
// field-change events) among the supplied events. This count is how the matrix
// makes "no transition happened" an explicit, machine-checkable assertion
// instead of an implicit gap.
func transitionActionCount(events []model.IssueEvent) int {
	// [LAW:one-source-of-truth] The transition-action vocabulary lives in the
	// model; sourcing it from the exported constants keeps this counter from
	// drifting if an action is renamed, rather than re-spelling the strings here.
	transitions := map[string]bool{
		string(model.ActionStart):  true,
		string(model.ActionDone):   true,
		string(model.ActionClose):  true,
		string(model.ActionReopen): true,
	}
	n := 0
	for _, e := range events {
		if transitions[e.Action] {
			n++
		}
	}
	return n
}

// TestApplyIssueTypeFlagMatrix asserts a documented outcome for every
// model.IssueTypes × meaningful-flag-combination cell of the unified update
// path, so no cell is an implicit gap: without an (epic, field-only) cell, a
// phantom status transition on a container would go unnoticed.
//
// [LAW:single-enforcer] The cells drive Store.Apply — the one execution path
// for `lit update` — rather than reimplementing the transition decision, so
// the assertions cannot drift from the code they guard.
//
// [LAW:types-are-the-program] The accept/reject outcome of a cell is not hand
// enumerated; it is the theorem the type already encodes — a cell is rejected
// iff it asks a container to transition. wantErr is computed from
// (IsContainer × combo-carries-an-action), and the test proves the
// implementation agrees. Field writes succeed on every type; leaf transitions
// succeed for every target; only container transitions are refused.
func TestApplyIssueTypeFlagMatrix(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)

	const (
		initialTitle       = "Initial title"
		initialDescription = "Initial body"
		initialPriority    = model.PriorityNormal
	)

	combos := []struct {
		name string
		in   storage.Change
	}{
		{name: "no_flags", in: storage.Change{}},
		{name: "title_only", in: storage.Change{Fields: storage.UpdateIssueInput{Title: ptr("Renamed")}}},
		{name: "description_only", in: storage.Change{Fields: storage.UpdateIssueInput{Description: ptr("Rewritten body")}}},
		{name: "priority_only", in: storage.Change{Fields: storage.UpdateIssueInput{Priority: ptr(model.PriorityUrgent)}}},
		{name: "labels_only", in: storage.Change{Fields: storage.UpdateIssueInput{Labels: ptr([]string{"alpha"})}}},
		{name: "status_open", in: storage.Change{Action: model.Reopen{}}},
		{name: "status_in_progress", in: storage.Change{Action: model.Start{Assignee: "tester"}}},
		{name: "status_closed", in: storage.Change{Action: model.Done{}}},
		{name: "title_and_status_open", in: storage.Change{Fields: storage.UpdateIssueInput{Title: ptr("Renamed")}, Action: model.Reopen{}}},
	}

	// Every leaf cell is filed inside this epic; an epic cell is top-level.
	home, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Matrix epic"), Lane: storage.DefaultLane, Topic: "update-matrix", IssueType: "epic"})
	if err != nil {
		t.Fatalf("CreateIssue(home epic) error = %v", err)
	}

	for _, issueType := range model.IssueTypes() {
		for _, combo := range combos {
			t.Run(string(issueType)+"/"+combo.name, func(t *testing.T) {
				var parentID model.ID
				if !issueType.IsContainer() {
					parentID = home.ID
				}
				created, err := st.CreateIssue(ctx, storage.CreateIssueInput{
					Prefix:      "test",
					Title:       storage.MustParseTitle(initialTitle),
					Lane:        storage.DefaultLane,
					Description: initialDescription,
					Topic:       "update-matrix",
					IssueType:   issueType,
					Priority:    initialPriority,
					ParentID:    parentID,
				})
				if err != nil {
					t.Fatalf("CreateIssue(%s) error = %v", issueType, err)
				}

				before, err := st.GetIssueDetail(ctx, created.ID)
				if err != nil {
					t.Fatalf("GetIssueDetail(before) error = %v", err)
				}

				in := combo.in
				in.Actor = "tester"

				carriesTransition := in.Action != nil
				// [LAW:types-are-the-program] The single discriminator: a
				// container has no own status, so any transition request is
				// refused; every other cell is accepted.
				wantErr := issueType.IsContainer() && carriesTransition

				updated, err := st.Apply(ctx, created.ID, in)

				after, detailErr := st.GetIssueDetail(ctx, created.ID)
				if detailErr != nil {
					t.Fatalf("GetIssueDetail(after) error = %v", detailErr)
				}
				added := after.Events[len(before.Events):]

				if wantErr {
					if err == nil {
						t.Fatalf("Apply(%s, %s) error = nil, want container transition refusal", issueType, combo.name)
					}
					var containerErr model.ContainerActionError
					if !errors.As(err, &containerErr) {
						t.Fatalf("Apply(%s, %s) error = %q, want model.ContainerActionError container refusal", issueType, combo.name, err)
					}
					// The transition is attempted before any field write, so a
					// rejected container update must leave the issue wholly
					// untouched — no partial field write of ANY field, and no
					// recorded event of any kind (transition or field-change).
					if after.Issue.Title != initialTitle {
						t.Fatalf("Apply(%s, %s) wrote title %q on a rejected update; want unchanged %q", issueType, combo.name, after.Issue.Title, initialTitle)
					}
					if after.Issue.Description != initialDescription {
						t.Fatalf("Apply(%s, %s) wrote description %q on a rejected update; want unchanged %q", issueType, combo.name, after.Issue.Description, initialDescription)
					}
					if after.Issue.Priority != initialPriority {
						t.Fatalf("Apply(%s, %s) wrote priority %d on a rejected update; want unchanged %d", issueType, combo.name, after.Issue.Priority, initialPriority)
					}
					if len(after.Issue.Labels) != 0 {
						t.Fatalf("Apply(%s, %s) wrote labels %v on a rejected update; want none", issueType, combo.name, after.Issue.Labels)
					}
					if len(added) != 0 {
						t.Fatalf("Apply(%s, %s) recorded %d events on a rejected update, want 0: %#v", issueType, combo.name, len(added), added)
					}
					return
				}

				if err != nil {
					t.Fatalf("Apply(%s, %s) error = %v, want success", issueType, combo.name, err)
				}

				if in.Fields.Title != nil && updated.Issue.Title.Raw() != *in.Fields.Title {
					t.Fatalf("Apply(%s, %s) title = %q, want %q", issueType, combo.name, updated.Issue.Title, *in.Fields.Title)
				}
				if in.Fields.Description != nil && updated.Issue.Description != *in.Fields.Description {
					t.Fatalf("Apply(%s, %s) description = %q, want %q", issueType, combo.name, updated.Issue.Description, *in.Fields.Description)
				}
				if in.Fields.Priority != nil && updated.Issue.Priority != *in.Fields.Priority {
					t.Fatalf("Apply(%s, %s) priority = %d, want %d", issueType, combo.name, updated.Issue.Priority, *in.Fields.Priority)
				}
				if in.Fields.Labels != nil && strings.Join(model.RawTexts(updated.Issue.Labels), ",") != strings.Join(*in.Fields.Labels, ",") {
					t.Fatalf("Apply(%s, %s) labels = %v, want %v", issueType, combo.name, updated.Issue.Labels, *in.Fields.Labels)
				}
				// Every action-carrying combo drives the status machine, so the
				// expected post-state is the variant's own Target. The matrix's
				// expected outcomes (wantErr, target state, event count) are all
				// computed on status-axis premises — a retention combo needs its
				// own expectations, so refuse it with the reason rather than
				// panicking on the assertion.
				var target model.Category
				if carriesTransition {
					statusAction, ok := in.Action.(model.StatusAction)
					if !ok {
						t.Fatalf("combo %s carries non-status action %T: this matrix covers the status axis only — retention combos need their own expected-outcome model", combo.name, in.Action)
					}
					var err error
					if target, err = statusAction.Target(model.DefaultStatuses()); err != nil {
						t.Fatalf("combo %s: %T.Target() error = %v", combo.name, in.Action, err)
					}
				}
				if carriesTransition && updated.Issue.Category() != target {
					t.Fatalf("Apply(%s, %s) category = %q, want %q", issueType, combo.name, updated.Issue.Category(), target)
				}

				// A field-only cell records zero transition events on every
				// type — most importantly on a container. A same-state target
				// with an unchanged assignee is the leaf's documented no-op and
				// likewise records nothing; only a transition that mutates the
				// row earns an event.
				wantTransitions := 0
				if carriesTransition && target != created.Category() {
					wantTransitions = 1
				}
				if n := transitionActionCount(added); n != wantTransitions {
					t.Fatalf("Apply(%s, %s) recorded %d transition events, want %d: %#v", issueType, combo.name, n, wantTransitions, added)
				}
			})
		}
	}
}
