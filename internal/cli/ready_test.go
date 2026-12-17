package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/annotation"
	"github.com/promptctl/links-issue-tracker/internal/app"
	"github.com/promptctl/links-issue-tracker/internal/config/configtest"
	"github.com/promptctl/links-issue-tracker/internal/engine"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/storage/storagetest"
	"github.com/promptctl/links-issue-tracker/internal/telemetry"
	"github.com/promptctl/links-issue-tracker/internal/workspace"
	"github.com/promptctl/links-issue-tracker/internal/workspace/workspacetest"
)

func newTestCLIApp(t testing.TB) *app.App {
	t.Helper()
	setRunEnv(t, "XDG_CONFIG_HOME", t.TempDir())
	ctx := context.Background()
	ws := withTemplateStore(t, workspacetest.Handed(t, runEnv(t), t.TempDir()))
	st, err := engine.Open(ctx, runEnv(t), testStderr(t), engine.ReadWrite, ws.DatabasePath, ws.WorkspaceID)
	if err != nil {
		t.Fatalf("engine.Open() error = %v", err)
	}
	t.Cleanup(func() {
		_ = st.Close()
	})
	stream, err := workspace.EnsureStream(t.TempDir())
	if err != nil {
		t.Fatalf("workspace.EnsureStream() error = %v", err)
	}
	return app.New(ws, st, stream)
}

type readyTestHarness struct {
	t   *testing.T
	ctx context.Context
	ap  *app.App
}

// newReadyTestHarness carries an event on its ctx, as every invocation's does
// under cli.Run, since the pipeline it reproduces records facts on it.
func newReadyTestHarness(t *testing.T) readyTestHarness {
	t.Helper()
	return readyTestHarness{
		t:   t,
		ctx: telemetry.With(context.Background(), telemetry.Begin(telemetry.Event{})),
		ap:  newTestCLIApp(t),
	}
}

// useProjectConfig runs every later command of h under the project config
// content.
func (h readyTestHarness) useProjectConfig(content string) {
	configtest.Apply(h.t, h.ap.Store, content)
}

// useConfigFromNewerLit puts content in force as a newer lit's apply: a
// config this lit cannot run on, the one way such a config is ever in force.
func (h readyTestHarness) useConfigFromNewerLit(content string) {
	configtest.ApplyFromNewerLit(h.t, h.ap.Store, content)
}

func (h readyTestHarness) writeReadyConfig(requiredFields ...string) {
	h.t.Helper()
	encodedFields, err := json.Marshal(requiredFields)
	if err != nil {
		h.t.Fatalf("json.Marshal(requiredFields) error = %v", err)
	}
	h.useProjectConfig(fmt.Sprintf("[ready]\nrequired_fields = %s\n", encodedFields))
}

func (h readyTestHarness) createIssue(input storage.CreateIssueInput) model.Issue {
	h.t.Helper()
	if input.Prefix == "" {
		prefix, err := h.ap.Workspace.IssuePrefix.Mintable()
		if err != nil {
			h.t.Fatalf("Mintable() error = %v", err)
		}
		input.Prefix = prefix.Value()
	}
	// Fixtures author top-to-bottom in listing order, so append at the bottom
	// to make creation order equal rank order. Stated rather than inherited —
	// this fixture's order is its own premise, not a reading of the product
	// default it happens to agree with.
	input.Placement = storage.RankBottom
	issue, err := h.ap.Store.CreateIssue(h.ctx, input)
	if err != nil {
		h.t.Fatalf("CreateIssue(%q) error = %v", input.Title, err)
	}
	return issue
}

// issueDetail re-reads one issue from the store, for a test that asserts what a
// command left behind rather than what it printed. Reading through the store —
// not through a gathered row a command handed back — is the point: a read-only
// command's whole contract is about the store, and only the store can settle it.
func (h readyTestHarness) issueDetail(issueID model.ID) model.Issue {
	h.t.Helper()
	detail, err := h.ap.Store.GetIssueDetail(h.ctx, issueID)
	if err != nil {
		h.t.Fatalf("GetIssueDetail(%q) error = %v", issueID, err)
	}
	return detail.Issue
}

func (h readyTestHarness) closeIssue(issueID model.ID, reason string) {
	h.t.Helper()
	if _, err := h.ap.Store.Apply(h.ctx, issueID, storage.Change{Action: model.Done{}, Actor: "tester", Reason: reason}); err != nil {
		h.t.Fatalf("Apply(close) error = %v", err)
	}
}

func (h readyTestHarness) applyAction(issueID model.ID, action model.Action, reason string) {
	h.t.Helper()
	if _, err := h.ap.Store.Apply(h.ctx, issueID, storage.Change{Action: action, Actor: "tester", Reason: reason}); err != nil {
		h.t.Fatalf("Apply(%T, %q) error = %v", action, issueID, err)
	}
}

func (h readyTestHarness) backdateUpdatedAt(issueID model.ID, age time.Duration) {
	h.t.Helper()
	backdated := time.Now().UTC().Add(-age).Format(time.RFC3339Nano)
	// Backdating plants a state the contract cannot express, which is what the
	// test-support capability is for. Asking rather than asserting means an
	// engine that does not offer it fails here by name instead of at a nil
	// method call. [LAW:parse-dont-validate]
	raw, err := storage.TestSupport.Of(h.ap.Store)
	if err != nil {
		h.t.Fatalf("backdateUpdatedAt(%q): %v", issueID, err)
	}
	if err := raw.ExecRawForTest(h.ctx, "UPDATE issues SET updated_at = ? WHERE id = ?", backdated, issueID); err != nil {
		h.t.Fatalf("backdateUpdatedAt(%q) error = %v", issueID, err)
	}
}

// addDependency creates a blocked-by relation: dependent is blocked by dependency.
// In the relation table: SrcID=dependent, DstID=dependency.
func (h readyTestHarness) addDependency(dependentID, dependencyID model.ID) {
	h.t.Helper()
	if _, err := h.ap.Store.AddRelation(h.ctx, storage.AddRelationInput{
		SrcID:     dependentID,
		DstID:     dependencyID,
		Type:      "blocked-by",
		CreatedBy: "agent",
	}); err != nil {
		h.t.Fatalf("AddRelation(blocks) error = %v", err)
	}
}

// addDependencyWithinEpic is addDependency for two leaves of one epic, an
// edge only a reparent leaves behind (see storeBlocksWithinEpic).
func (h readyTestHarness) addDependencyWithinEpic(dependentID, dependencyID model.ID) {
	h.t.Helper()
	prefix, err := h.ap.Workspace.IssuePrefix.Mintable()
	if err != nil {
		h.t.Fatalf("Mintable() error = %v", err)
	}
	storagetest.StoreBlocksWithinEpic(h.t, h.ctx, h.ap.Store, prefix.Value(), dependentID, dependencyID)
}

// runWorkableAnnotated reproduces what the workable views compute: the
// shared gather, which is focus-neutral — it returns the scope beside the rows
// for a view to narrow by, and orders nothing by it — plus the limit, returning
// the rows in backlog order — canonical rank/priority, with
// blocked items kept inline at their ranked position. It inspects the same
// prepared rows the text renderer consumes, so annotation/parent-epic assertions
// read real domain values rather than re-parsing text. [LAW:single-enforcer]
func (h readyTestHarness) runWorkableAnnotated(rf workableFilter, limit int) []annotation.AnnotatedIssue {
	h.t.Helper()
	gathered, err := gatherWorkableAnnotated(h.ctx, runEnv(h.t), h.ap, rf)
	if err != nil {
		h.t.Fatalf("gatherWorkableAnnotated(%+v) error = %v", rf, err)
	}
	return applyLimit(gathered.rows, limit)
}

func (h readyTestHarness) runWorkableText(args ...string) string {
	h.t.Helper()
	var stdout bytes.Buffer
	if err := runWorkable(h.t, h.ctx, &stdout, h.ap, args, backlogView); err != nil {
		h.t.Fatalf("runBacklog(%v) error = %v", args, err)
	}
	return stdout.String()
}

func (h readyTestHarness) runWorkableErr(args ...string) error {
	h.t.Helper()
	var stdout bytes.Buffer
	return runWorkable(h.t, h.ctx, &stdout, h.ap, args, backlogView)
}

func findAnnotation(annotations []annotation.Annotation, kind annotation.Kind) (annotation.Annotation, bool) {
	for _, item := range annotations {
		if item.Kind == kind {
			return item, true
		}
	}
	return annotation.Annotation{}, false
}

func TestRunReadyAnnotatesBlockedIssues(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)

	// Each leaf in its own lane, so the dependency edge is the one thing that
	// can hold openB back.
	epic := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "home", IssueType: "epic", Priority: 1})
	openA := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title:     storage.MustParseTitle("Open issue A"),
		Topic:     "alpha",
		IssueType: "task",
		Priority:  0,
		Assignee:  "alice",
		ParentID:  epic.ID,
		Lane:      storage.MustParseLane("a"),
	})
	openB := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title:     storage.MustParseTitle("Open issue B"),
		Topic:     "bravo",
		IssueType: "bug",
		Priority:  1,
		Assignee:  "bob",
		ParentID:  epic.ID,
		Lane:      storage.MustParseLane("b"),
	})
	h.addDependencyWithinEpic(openB.ID, openA.ID)

	closed := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title:     storage.MustParseTitle("Already done"),
		Topic:     "closed",
		IssueType: "task",
		Priority:  0,
		ParentID:  epic.ID,
		Lane:      storage.MustParseLane("closed"),
	})
	h.closeIssue(closed.ID, "not ready work")

	got := h.runWorkableAnnotated(workableFilter{}, 0)

	if len(got) != 2 {
		t.Fatalf("len(got) = %d, want 2; got=%#v", len(got), got)
	}
	byID := map[model.ID]annotation.AnnotatedIssue{got[0].ID: got[0], got[1].ID: got[1]}
	if !ClassifyReadiness(byID[openA.ID].Annotations).IsReady() {
		t.Fatalf("openA should not be blocked, annotations=%#v", byID[openA.ID].Annotations)
	}
	if ClassifyReadiness(byID[openB.ID].Annotations).IsReady() {
		t.Fatalf("openB should be blocked, annotations=%#v", byID[openB.ID].Annotations)
	}
	blocker, ok := findAnnotation(byID[openB.ID].Annotations, annotation.OpenDependency)
	if !ok {
		t.Fatalf("openB missing open_dependency annotation: %#v", byID[openB.ID].Annotations)
	}
	if blocker.Message != openA.ID.Raw() {
		t.Fatalf("open_dependency message = %q, want %q", blocker.Message, openA.ID)
	}
}

// TestRunReadyBlocksOnlyOnDependenciesStillInPlay pins the readiness gate to
// Issue.InPlay(): a dependency blocks while it is still work anyone might do,
// and stops blocking the moment it leaves the flow — by any of the three exits.
//
// The archived and deleted arms are the ones a status-only predicate gets
// wrong: a soft-deleted dependency would keep the edge alive while lit
// close/open/start all refuse the frozen row, so the dependent would be blocked
// forever by a ticket that appears in no listing and that no command can
// discharge. A predicate of State() != StateClosed fails exactly those two arms
// and passes the others.
//
// [LAW:behavior-not-structure] The assertion is the contract an agent depends on
// — "is this ticket ready" through ClassifyReadiness — not the annotator's
// internals, so any implementation honoring one definition of unfinished passes.
func TestRunReadyBlocksOnlyOnDependenciesStillInPlay(t *testing.T) {
	t.Parallel()
	blocking := map[string]bool{"live": true, "closed": false, "archived": false, "deleted": false}
	for _, tc := range []struct {
		name   string
		action model.Action
	}{
		{name: "live"},
		{name: "closed", action: model.Done{}},
		{name: "archived", action: model.Archive{}},
		{name: "deleted", action: model.Delete{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newReadyTestHarness(t)
			epic := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "home", IssueType: "epic", Priority: 1})
			// Distinct lanes: the edge, not lane order, is what gates the dependent.
			blocker := h.createIssue(storage.CreateIssueInput{Prefix: "test",
				Title:     storage.MustParseTitle("The blocker"),
				Topic:     "alpha",
				IssueType: "task",
				ParentID:  epic.ID,
				Lane:      storage.MustParseLane("blocker"),
			})
			dependent := h.createIssue(storage.CreateIssueInput{Prefix: "test",
				Title:     storage.MustParseTitle("The dependent"),
				Topic:     "alpha",
				IssueType: "task",
				ParentID:  epic.ID,
				Lane:      storage.MustParseLane("dependent"),
			})
			h.addDependencyWithinEpic(dependent.ID, blocker.ID)
			// The live arm leaves the blocker where it started, so the four arms
			// differ only in which exit the blocker took.
			if tc.action != nil {
				h.applyAction(blocker.ID, tc.action, "arm setup")
			}

			var row annotation.AnnotatedIssue
			for _, candidate := range h.runWorkableAnnotated(workableFilter{}, 0) {
				if candidate.ID == dependent.ID {
					row = candidate
				}
			}
			if row.ID != dependent.ID {
				t.Fatalf("dependent %s absent from workable rows", dependent.ID)
			}
			_, annotated := findAnnotation(row.Annotations, annotation.OpenDependency)
			if annotated != blocking[tc.name] {
				t.Fatalf("open_dependency present = %v, want %v; annotations=%#v", annotated, blocking[tc.name], row.Annotations)
			}
			if ClassifyReadiness(row.Annotations).IsReady() == blocking[tc.name] {
				t.Fatalf("ready = %v with a %s blocker; annotations=%#v", !blocking[tc.name], tc.name, row.Annotations)
			}
		})
	}
}

func TestRunReadyMarksReservedBlockingLabelsAsBlocked(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		label string
		kind  annotation.Kind
	}{
		{label: "needs-design", kind: annotation.NeedsDesign},
		{label: "external", kind: annotation.External},
	} {
		t.Run(tc.label, func(t *testing.T) {
			t.Parallel()
			h := newReadyTestHarness(t)

			epic := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "home", IssueType: "epic", Priority: 1})
			// Distinct lanes: the label, not lane order, is what holds the flagged leaf.
			plain := h.createIssue(storage.CreateIssueInput{Prefix: "test",
				Title:     storage.MustParseTitle("Ready leaf"),
				Topic:     "alpha",
				IssueType: "task",
				Priority:  0,
				ParentID:  epic.ID,
				Lane:      storage.MustParseLane("plain"),
			})
			flagged := h.createIssue(storage.CreateIssueInput{Prefix: "test",
				Title:     storage.MustParseTitle("Flagged"),
				Topic:     "alpha",
				IssueType: "task",
				Priority:  0,
				Labels:    []string{tc.label},
				ParentID:  epic.ID,
				Lane:      storage.MustParseLane("flagged"),
			})

			got := h.runWorkableAnnotated(workableFilter{}, 0)
			if len(got) != 2 {
				t.Fatalf("len(got) = %d, want 2; got=%#v", len(got), got)
			}

			byID := map[model.ID]annotation.AnnotatedIssue{got[0].ID: got[0], got[1].ID: got[1]}
			if !ClassifyReadiness(byID[plain.ID].Annotations).IsReady() {
				t.Fatalf("plain issue should not be blocked, annotations=%#v", byID[plain.ID].Annotations)
			}
			if ClassifyReadiness(byID[flagged.ID].Annotations).IsReady() {
				t.Fatalf("%s issue should be blocked, annotations=%#v", tc.label, byID[flagged.ID].Annotations)
			}
			ann, ok := findAnnotation(byID[flagged.ID].Annotations, tc.kind)
			if !ok {
				t.Fatalf("missing %s annotation: %#v", tc.kind, byID[flagged.ID].Annotations)
			}
			if ann.Message != tc.label {
				t.Fatalf("%s annotation message = %q, want the label %q", tc.kind, ann.Message, tc.label)
			}
		})
	}
}

func TestRunReadySupportsAssigneeAndLimit(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)

	epic := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "home", IssueType: "epic", Priority: 1})
	h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title:     storage.MustParseTitle("Alice old"),
		Topic:     "alice",
		IssueType: "task",
		Priority:  1,
		Assignee:  "alice",
		ParentID:  epic.ID,
		Lane:      storage.MustParseLane("alice"),
	})
	h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title:     storage.MustParseTitle("Bob task"),
		Topic:     "bob",
		IssueType: "task",
		Priority:  0,
		Assignee:  "bob",
		ParentID:  epic.ID,
		Lane:      storage.MustParseLane("bob"),
	})

	got := h.runWorkableAnnotated(workableFilter{Assignees: []string{"alice"}}, 1)

	if len(got) != 1 {
		t.Fatalf("len(got) = %d, want 1; got=%#v", len(got), got)
	}
	if got[0].AssigneeValue() != "alice" {
		t.Fatalf("got[0].AssigneeValue() = %q, want alice", got[0].AssigneeValue())
	}
}

func TestRunReadyAcceptsOmitemptyRequiredFieldAndAnnotatesMissing(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	h.writeReadyConfig("assignee")

	epic := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "home", IssueType: "epic", Priority: 1})
	issue := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Needs assignee"), Lane: storage.DefaultLane,
		Topic:       "assignee",
		IssueType:   "task",
		Priority:    1,
		Description: "still missing assignee",
		ParentID:    epic.ID,
	})

	got := h.runWorkableAnnotated(workableFilter{}, 0)

	if len(got) != 1 {
		t.Fatalf("len(got) = %d, want 1", len(got))
	}
	if got[0].ID != issue.ID {
		t.Fatalf("got[0].ID = %q, want %q", got[0].ID, issue.ID)
	}
	if ClassifyReadiness(got[0].Annotations).IsReady() {
		t.Fatal("issue with missing required field should be blocked")
	}
	missingField, ok := findAnnotation(got[0].Annotations, annotation.MissingField)
	if !ok {
		t.Fatalf("got[0] missing missing_field annotation: %#v", got[0].Annotations)
	}
	if missingField.Message != "assignee" {
		t.Fatalf("missing_field message = %q, want assignee", missingField.Message)
	}
}

func TestRunReadyErrorsOnInvalidRequiredField(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	h.writeReadyConfig("made_up_field")

	err := h.runWorkableErr()
	if err == nil {
		t.Fatal("runReady expected error for invalid required field")
	}
	if !strings.Contains(err.Error(), "made_up_field") {
		t.Fatalf("error = %q, want mention of made_up_field", err.Error())
	}
	if !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("error = %q, want 'does not exist' context", err.Error())
	}
}

// An issue has the labels of the epics above it, so a policy requiring labels
// is met by inherited ones; and the inherited labels are no field of the
// issue's own a policy could require, since no edit to the issue sets them.
func TestARequiredLabelIsMetByAnInheritedOne(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	h.writeReadyConfig("labels")
	labeled := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Labeled epic"), Lane: storage.DefaultLane, Topic: "home", IssueType: "epic", Labels: []string{"perf"}})
	bare := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Bare epic"), Lane: storage.DefaultLane, Topic: "home", IssueType: "epic"})
	inherits := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Inherits perf"), Lane: storage.DefaultLane, Topic: "home", IssueType: "task", ParentID: labeled.ID})
	unlabeled := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Has no label"), Lane: storage.DefaultLane, Topic: "home", IssueType: "task", ParentID: bare.ID})

	missingLabels := func(row annotation.AnnotatedIssue) bool {
		return slices.ContainsFunc(row.Annotations, func(a annotation.Annotation) bool {
			return a.Kind == annotation.MissingField && a.Message == "labels" && a.Via == ""
		})
	}
	rows := h.runWorkableAnnotated(workableFilter{}, 0)
	if row := rowByID(t, rows, inherits.ID); missingLabels(row) {
		t.Errorf("%s inherits perf but is missing labels: %#v", inherits.ID, row.Annotations)
	}
	if row := rowByID(t, rows, unlabeled.ID); !missingLabels(row) {
		t.Errorf("%s has no label of any kind but is not missing labels: %#v", unlabeled.ID, row.Annotations)
	}

	h.writeReadyConfig("inherited_labels")
	if err := h.runWorkableErr(); err == nil || !strings.Contains(err.Error(), "inherited_labels") {
		t.Fatalf("a policy requiring inherited_labels: error = %v, want it refused by name", err)
	}
}

func TestRunReadyShowsInProgressSection(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)

	epic := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "home", IssueType: "epic", Priority: 1})
	issue := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Claimed work"), Lane: storage.DefaultLane,
		Topic:     "claimed",
		IssueType: "task",
		Priority:  1,
		ParentID:  epic.ID,
	})
	if _, err := h.ap.Store.Apply(h.ctx, issue.ID, storage.Change{Action: model.Start{Assignee: "agent"}, Actor: "agent", Reason: "claim"}); err != nil {
		t.Fatalf("StartIssue error = %v", err)
	}

	got := h.runWorkableAnnotated(workableFilter{}, 0)
	if len(got) != 1 {
		t.Fatalf("len(got) = %d, want 1", len(got))
	}
	if got[0].ID != issue.ID {
		t.Fatalf("got[0].ID = %q, want %q", got[0].ID, issue.ID)
	}
	if got[0].Category() != model.CategoryActive {
		t.Fatalf("got[0].Category() = %q, want active", got[0].Category())
	}
}

func TestRunReadyAnnotatesOrphanedInProgressIssues(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)

	epic := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "home", IssueType: "epic", Priority: 1})
	issue := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Stale work"), Lane: storage.DefaultLane,
		Topic:     "stale",
		IssueType: "task",
		Priority:  1,
		ParentID:  epic.ID,
	})
	if _, err := h.ap.Store.Apply(h.ctx, issue.ID, storage.Change{Action: model.Start{Assignee: "agent"}, Actor: "agent", Reason: "claim"}); err != nil {
		t.Fatalf("StartIssue error = %v", err)
	}
	h.backdateUpdatedAt(issue.ID, 25*time.Hour)

	got := h.runWorkableAnnotated(workableFilter{}, 0)
	if len(got) != 1 {
		t.Fatalf("len(got) = %d, want 1", len(got))
	}
	_, ok := findAnnotation(got[0].Annotations, annotation.Orphaned)
	if !ok {
		t.Fatalf("expected orphaned annotation, got: %#v", got[0].Annotations)
	}
}

func TestRunReadyNoOrphanedAnnotationWhenRecent(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)

	epic := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "home", IssueType: "epic", Priority: 1})
	issue := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Fresh work"), Lane: storage.DefaultLane,
		Topic:     "fresh",
		IssueType: "task",
		Priority:  1,
		ParentID:  epic.ID,
	})
	if _, err := h.ap.Store.Apply(h.ctx, issue.ID, storage.Change{Action: model.Start{Assignee: "agent"}, Actor: "agent", Reason: "claim"}); err != nil {
		t.Fatalf("StartIssue error = %v", err)
	}

	got := h.runWorkableAnnotated(workableFilter{}, 0)
	if len(got) != 1 {
		t.Fatalf("len(got) = %d, want 1", len(got))
	}
	if _, ok := findAnnotation(got[0].Annotations, annotation.Orphaned); ok {
		t.Fatalf("recently started issue should not be orphaned: %#v", got[0].Annotations)
	}
}

func TestRunReadyAnnotatesRankInversion(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)

	// first is created first (better rank), second is created second (worse rank).
	// second depends on first — first is ranked above second, no inversion.
	// But if we make first depend on second (second blocks first), second has
	// worse rank than first — that's a rank inversion. Distinct lanes, so rank
	// alone — not lane order — relates the two.
	epic := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "home", IssueType: "epic", Priority: 1})
	first := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title:     storage.MustParseTitle("First issue (better rank)"),
		Topic:     "first",
		IssueType: "task",
		Priority:  1,
		ParentID:  epic.ID,
		Lane:      storage.MustParseLane("first"),
	})
	second := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title:     storage.MustParseTitle("Second issue (worse rank)"),
		Topic:     "second",
		IssueType: "task",
		Priority:  0,
		ParentID:  epic.ID,
		Lane:      storage.MustParseLane("second"),
	})
	// first depends on second — second (dependency) has worse rank → inversion.
	h.addDependencyWithinEpic(first.ID, second.ID)

	got := h.runWorkableAnnotated(workableFilter{}, 0)

	if len(got) != 2 {
		t.Fatalf("len(got) = %d, want 2", len(got))
	}
	var firstEntry annotation.AnnotatedIssue
	for _, entry := range got {
		if entry.ID == first.ID {
			firstEntry = entry
			break
		}
	}
	if firstEntry.ID == "" {
		t.Fatal("first issue not found in output")
	}
	inv, ok := findAnnotation(firstEntry.Annotations, annotation.RankInversion)
	if !ok {
		t.Fatalf("first issue missing rank_inversion annotation: %#v", firstEntry.Annotations)
	}
	if !strings.Contains(inv.Message, second.ID.Raw()) {
		t.Fatalf("rank_inversion message = %q, want to contain %q", inv.Message, second.ID)
	}
}

func TestRunReadyNoRankInversionWhenDependencyRankedAbove(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)

	// first is created first (better rank), second is created second (worse rank).
	// second depends on first — first (dependency) has better rank → no inversion.
	epic := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "home", IssueType: "epic", Priority: 1})
	first := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title:     storage.MustParseTitle("First issue (better rank)"),
		Topic:     "first",
		IssueType: "task",
		Priority:  1,
		ParentID:  epic.ID,
		Lane:      storage.MustParseLane("first"),
	})
	second := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title:     storage.MustParseTitle("Second issue (worse rank)"),
		Topic:     "second",
		IssueType: "task",
		Priority:  0,
		ParentID:  epic.ID,
		Lane:      storage.MustParseLane("second"),
	})
	// second depends on first — first (dependency) ranked above second → no inversion.
	h.addDependencyWithinEpic(second.ID, first.ID)

	got := h.runWorkableAnnotated(workableFilter{}, 0)

	for _, entry := range got {
		if entry.ID == second.ID {
			if _, ok := findAnnotation(entry.Annotations, annotation.RankInversion); ok {
				t.Fatalf("should NOT have rank_inversion when dependency is ranked above: %#v", entry.Annotations)
			}
			return
		}
	}
	t.Fatal("second issue not found in output")
}

func TestRunReadyTextOutputShowsRankInversions(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)

	epic := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "home", IssueType: "epic", Priority: 1})
	first := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title:     storage.MustParseTitle("First issue"),
		Topic:     "first",
		IssueType: "task",
		Priority:  1,
		ParentID:  epic.ID,
		Lane:      storage.MustParseLane("first"),
	})
	second := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title:     storage.MustParseTitle("Second issue"),
		Topic:     "second",
		IssueType: "task",
		Priority:  0,
		ParentID:  epic.ID,
		Lane:      storage.MustParseLane("second"),
	})
	// first depends on second — second (dependency) has worse rank → inversion.
	h.addDependencyWithinEpic(first.ID, second.ID)

	text := h.runWorkableText()
	if !strings.Contains(text, "rank inversion") {
		t.Fatalf("text output missing rank inversion warning: %q", text)
	}
	if !strings.Contains(text, "lit doctor --fix") {
		t.Fatalf("text output missing fix instructions: %q", text)
	}
}

func TestRunReadyTextOutputShowsNumberedItems(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)

	epic := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "home", IssueType: "epic", Priority: 1})
	a := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("First"), Topic: "aaa", IssueType: "task", Priority: 1, ParentID: epic.ID, Lane: storage.MustParseLane("a"),
	})
	b := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Second"), Topic: "bbb", IssueType: "task", Priority: 0, ParentID: epic.ID, Lane: storage.MustParseLane("b"),
	})

	text := h.runWorkableText()
	aIdx := strings.Index(text, a.ID.Raw())
	bIdx := strings.Index(text, b.ID.Raw())
	if aIdx < 0 || bIdx < 0 {
		t.Fatalf("expected both issue IDs in output, got: %s", text)
	}
	if aIdx > bIdx {
		t.Fatal("higher priority issue should appear before lower priority")
	}
	if !strings.Contains(text, " 1. ") || !strings.Contains(text, " 2. ") {
		t.Fatal("expected numbered items in output")
	}
}

// [LAW:dataflow-not-control-flow]
// Epics are never workable entries in `ready`: the data boundary excludes
// them, so downstream annotation / sort / render code never sees them.
func TestRunReadyExcludesEpics(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)

	epic := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Epic container"), Lane: storage.DefaultLane,
		Topic:     "epic-topic",
		IssueType: "epic",
		Priority:  1,
	})
	leafTask := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Leaf task under epic"), Lane: storage.DefaultLane,
		Topic:     "epic-topic",
		IssueType: "task",
		Priority:  1,
		ParentID:  epic.ID,
	})
	otherEpic := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Other epic container"), Lane: storage.DefaultLane,
		Topic:     "bug-topic",
		IssueType: "epic",
		Priority:  1,
	})
	bugUnderOtherEpic := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Bug under the other epic"), Lane: storage.DefaultLane,
		Topic:     "bug-topic",
		IssueType: "bug",
		Priority:  1,
		ParentID:  otherEpic.ID,
	})

	got := h.runWorkableAnnotated(workableFilter{}, 0)

	gotIDs := make(map[model.ID]bool, len(got))
	for _, entry := range got {
		gotIDs[entry.ID] = true
		if entry.IssueType == "epic" {
			t.Errorf("ready returned epic %q; epics should be filtered out", entry.ID)
		}
	}
	if !gotIDs[leafTask.ID] {
		t.Errorf("ready missing leaf task %q; got=%v", leafTask.ID, gotIDs)
	}
	if !gotIDs[bugUnderOtherEpic.ID] {
		t.Errorf("ready missing bug %q; got=%v", bugUnderOtherEpic.ID, gotIDs)
	}
	for _, id := range []model.ID{epic.ID, otherEpic.ID} {
		if gotIDs[id] {
			t.Errorf("ready included epic %q; want excluded", id)
		}
	}
}

// [LAW:dataflow-not-control-flow]
// Each ready row carries its parent epic inline, so an agent scanning ready
// knows which epic they'd be joining before they claim a leaf. Every leaf lives
// in an epic, so every row carries one — and it is the epic directly over the
// leaf: a leaf under a nested epic names the inner epic, not the outer.
func TestRunReadyCarriesParentEpic(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)

	epic := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Integrate foo subsystem end-to-end"), Lane: storage.DefaultLane,
		Topic:     "epic-topic",
		IssueType: "epic",
		Priority:  1,
	})
	leaf := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Wire up the frobnicator"), Lane: storage.DefaultLane,
		Topic:     "epic-topic",
		IssueType: "task",
		Priority:  1,
		ParentID:  epic.ID,
	})
	otherEpic := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Fix the bugs"), Lane: storage.DefaultLane,
		Topic:     "bug-topic",
		IssueType: "epic",
		Priority:  1,
	})
	bugUnderOtherEpic := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("A bug of its own epic"), Lane: storage.DefaultLane,
		Topic:     "bug-topic",
		IssueType: "bug",
		Priority:  1,
		ParentID:  otherEpic.ID,
	})
	nestedEpic := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Nested epic"), Lane: storage.DefaultLane,
		Topic:     "epic-topic",
		IssueType: "epic",
		Priority:  1,
		ParentID:  epic.ID,
	})
	childOfNested := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Nested subtask"), Lane: storage.DefaultLane,
		Topic:     "epic-topic",
		IssueType: "task",
		Priority:  1,
		ParentID:  nestedEpic.ID,
	})

	got := h.runWorkableAnnotated(workableFilter{}, 0)

	byID := make(map[model.ID]annotation.AnnotatedIssue, len(got))
	for _, entry := range got {
		byID[entry.ID] = entry
	}

	leafRow, ok := byID[leaf.ID]
	if !ok {
		t.Fatalf("leaf %q missing from ready output", leaf.ID)
	}
	if leafRow.ParentEpic == nil {
		t.Fatalf("leaf row missing ParentEpic; want {ID=%q Title=%q}", epic.ID, epic.Title)
	}
	if leafRow.ParentEpic.ID != epic.ID {
		t.Errorf("ParentEpic.ID = %q, want %q", leafRow.ParentEpic.ID, epic.ID)
	}
	if leafRow.ParentEpic.Title != epic.Title {
		t.Errorf("ParentEpic.Title = %q, want %q", leafRow.ParentEpic.Title, epic.Title)
	}

	if bugRow, ok := byID[bugUnderOtherEpic.ID]; !ok {
		t.Errorf("bug %q missing from ready output", bugUnderOtherEpic.ID)
	} else if bugRow.ParentEpic == nil || bugRow.ParentEpic.ID != otherEpic.ID {
		t.Errorf("bug row has ParentEpic=%+v; want %q — each row names its own epic", bugRow.ParentEpic, otherEpic.ID)
	}

	if nestedRow, ok := byID[childOfNested.ID]; !ok {
		t.Errorf("nested child %q missing from ready output", childOfNested.ID)
	} else if nestedRow.ParentEpic == nil || nestedRow.ParentEpic.ID != nestedEpic.ID {
		t.Errorf("nested-child row has ParentEpic=%+v; want %q (the epic directly over it, not %q)", nestedRow.ParentEpic, nestedEpic.ID, epic.ID)
	}

	// The backlog draws the same fact as a hierarchy: each row under the header
	// of the epic directly over it, and that header naming the epic and its
	// title.
	text := h.runWorkableText()
	if !strings.Contains(text, "\n"+epic.ID.Raw()+"  "+fmt.Sprint(epic.Title)+"\n") {
		t.Errorf("text output missing the '%s  %s' header; output:\n%s", epic.ID, epic.Title, text)
	}
	for row, want := range map[model.ID]model.ID{leaf.ID: epic.ID, childOfNested.ID: nestedEpic.ID, bugUnderOtherEpic.ID: otherEpic.ID} {
		if got := headerAbove(t, text, row); got != want {
			t.Errorf("%s sits under %q, want %q — the epic directly over it; output:\n%s", row, got, want, text)
		}
	}
}

// [LAW:dataflow-not-control-flow]
// Leaves sort in tree order, so all leaves under epic A appear before any
// leaves under epic B when A ranks higher than B — even when the leaves were
// created in interleaved order and their own ranks alternate between epics.
func TestRunReadyOrdersLeavesInTreeOrder(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)

	epicA := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Epic A"), Lane: storage.DefaultLane,
		Topic:     "epic-a",
		IssueType: "epic",
		Priority:  1,
	})
	epicB := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Epic B"), Lane: storage.DefaultLane,
		Topic:     "epic-b",
		IssueType: "epic",
		Priority:  1,
	})
	// Distinct lanes put the same-epic siblings in parallel sub-sequences so
	// both are ready at once; this test's contract is tree-order ORDERING,
	// not the lane gate's membership (covered by the lane-gate tests).
	leafA1 := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title:     storage.MustParseTitle("A.1"),
		Topic:     "epic-a",
		IssueType: "task",
		ParentID:  epicA.ID,
		Priority:  1,
		Lane:      storage.MustParseLane("a1"),
	})
	leafB1 := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("B.1"), Lane: storage.DefaultLane,
		Topic:     "epic-b",
		IssueType: "task",
		ParentID:  epicB.ID,
		Priority:  1,
	})
	leafA2 := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title:     storage.MustParseTitle("A.2"),
		Topic:     "epic-a",
		IssueType: "task",
		ParentID:  epicA.ID,
		Priority:  1,
		Lane:      storage.MustParseLane("a2"),
	})

	got := h.runWorkableAnnotated(workableFilter{}, 0)

	gotIDs := make([]model.ID, len(got))
	for i, entry := range got {
		gotIDs[i] = entry.ID
	}
	want := []model.ID{leafA1.ID, leafA2.ID, leafB1.ID}
	if len(gotIDs) != len(want) {
		t.Fatalf("ready returned %d rows, want %d; ids=%v", len(gotIDs), len(want), gotIDs)
	}
	for i := range want {
		if gotIDs[i] != want[i] {
			t.Errorf("ready row %d = %q, want %q; full order=%v", i, gotIDs[i], want[i], gotIDs)
		}
	}
}

func TestRunReadyRefusesAConfigInForceItCannotRunOn(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	h.useConfigFromNewerLit("[ready\nrequired_fields = [\"description\"]")

	err := h.runWorkableErr()
	var cannotRun CannotRunError
	if !errors.As(err, &cannotRun) {
		t.Fatalf("runReady error = %v, want the refusal naming the apply this lit cannot run on", err)
	}
	if !strings.Contains(err.Error(), "parsing config") {
		t.Fatalf("runReady error = %q, want the fault in the apply named", err.Error())
	}
}

// setLabels replaces an issue's full label set — the store-level equivalent of
// `lit label add/rm` for fixture setup.
func (h readyTestHarness) setLabels(issueID model.ID, labels ...string) {
	h.t.Helper()
	if _, err := h.ap.Store.Apply(h.ctx, issueID, storage.Change{Fields: storage.UpdateIssueInput{Labels: &labels}}); err != nil {
		h.t.Fatalf("Apply(labels) error = %v", err)
	}
}

// Focusing a blocked goal surfaces its earliest unfinished same-lane
// prerequisite to start next, and the path auto-advances as each closes.
// Focus never unblocks a gated path member.
func TestFocusPathSurfacesEarliestPrerequisiteAndAdvances(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)

	noise := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Noise epic"), Lane: storage.DefaultLane, Topic: "noise", IssueType: "epic",
	})
	urgent := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Unrelated urgent"), Lane: storage.DefaultLane, Topic: "noise", IssueType: "task", Priority: 1, ParentID: noise.ID,
	})
	epic := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Goal epic"), Lane: storage.DefaultLane, Topic: "goal", IssueType: "epic",
	})
	c1 := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Step 1"), Lane: storage.DefaultLane, Topic: "goal", IssueType: "task", ParentID: epic.ID,
	})
	c2 := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Step 2"), Lane: storage.DefaultLane, Topic: "goal", IssueType: "task", ParentID: epic.ID,
	})
	c3 := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Goal"), Lane: storage.DefaultLane, Topic: "goal", IssueType: "task", ParentID: epic.ID,
	})
	h.setLabels(c3.ID, FocusLabel)

	// Focusing the goal narrows the pool to its prerequisite chain, so the next
	// thing to start is the earliest ready member of that chain. The unrelated
	// urgent item is out of scope rather than outranked — it would otherwise win
	// on priority. `lit next` is the "what should I start" surface.
	if pick := h.runNextRow(); pick.ID != c1.ID {
		t.Fatalf("next = %q, want earliest ready prerequisite %q", pick.ID, c1.ID)
	}

	// Every path member carries the focus_path fact pointing at the goal; the
	// unrelated urgent item does not; and focus never unblocks a gated member.
	got := h.runWorkableAnnotated(workableFilter{}, 0)
	byID := map[model.ID]annotation.AnnotatedIssue{}
	for _, row := range got {
		byID[row.ID] = row
	}
	for _, id := range []model.ID{c1.ID, c2.ID, c3.ID} {
		a, ok := findAnnotation(byID[id].Annotations, annotation.FocusPath)
		if !ok {
			t.Fatalf("%s missing focus_path annotation: %#v", id, byID[id].Annotations)
		}
		if a.Message != c3.ID.Raw() {
			t.Fatalf("focus_path message = %q, want goal %q", a.Message, c3.ID)
		}
	}
	if _, ok := findAnnotation(byID[urgent.ID].Annotations, annotation.FocusPath); ok {
		t.Fatalf("unrelated issue must not carry focus_path: %#v", byID[urgent.ID].Annotations)
	}
	if ClassifyReadiness(byID[c2.ID].Annotations).IsReady() {
		t.Fatalf("focus must not unblock gated path member %s", c2.ID)
	}

	// The path auto-advances as each prerequisite closes: next walks c1 → c2 → c3.
	h.closeIssue(c1.ID, "done")
	if pick := h.runNextRow(); pick.ID != c2.ID {
		t.Fatalf("after closing c1, next = %q, want %q", pick.ID, c2.ID)
	}
	h.closeIssue(c2.ID, "done")
	if pick := h.runNextRow(); pick.ID != c3.ID {
		t.Fatalf("after closing c2, next = %q, want %q", pick.ID, c3.ID)
	}
}

// The path follows explicit dependency edges transitively: focusing a goal
// that depends on A, which depends on B, surfaces B (the only ready member).
func TestFocusPathFollowsExplicitDependenciesTransitively(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)

	// A standing-urgent, unrelated item the focus scope must withhold — it would
	// otherwise win on priority, so the pick proves the pool narrowed.
	noise := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Noise epic"), Lane: storage.DefaultLane, Topic: "noise", IssueType: "epic",
	})
	_ = h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Unrelated urgent"), Lane: storage.DefaultLane, Topic: "noise", IssueType: "task", Priority: 1, ParentID: noise.ID,
	})
	// The chain's members sit in distinct lanes of one epic, so the explicit
	// edges — not lane order — are what sequence them.
	chain := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Chain epic"), Lane: storage.DefaultLane, Topic: "chain", IssueType: "epic",
	})
	b := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("B"), Topic: "chain", IssueType: "task", ParentID: chain.ID, Lane: storage.MustParseLane("b"),
	})
	a := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("A"), Topic: "chain", IssueType: "task", ParentID: chain.ID, Lane: storage.MustParseLane("a"),
	})
	goal := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Goal"), Topic: "chain", IssueType: "task", ParentID: chain.ID, Lane: storage.MustParseLane("goal"),
	})
	h.addDependencyWithinEpic(goal.ID, a.ID)
	h.addDependencyWithinEpic(a.ID, b.ID)
	h.setLabels(goal.ID, FocusLabel)

	// Focus follows explicit dependency edges transitively (goal→a→b), so the
	// only ready path member — b — is what surfaces to start next.
	if pick := h.runNextRow(); pick.ID != b.ID {
		t.Fatalf("next = %q, want transitive prerequisite %q", pick.ID, b.ID)
	}
}

// Removing the focus label restores the whole pool, and urgent priority alone
// never propagates to prerequisites.
func TestFocusRemovalRestoresTheWholePoolAndUrgentDoesNotPropagate(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)

	noise := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Noise epic"), Lane: storage.DefaultLane, Topic: "noise", IssueType: "epic",
	})
	urgent := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Unrelated urgent"), Lane: storage.DefaultLane, Topic: "noise", IssueType: "task", Priority: 1, ParentID: noise.ID,
	})
	// Distinct lanes: the edge, not lane order, is what gates the goal.
	chain := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Chain epic"), Lane: storage.DefaultLane, Topic: "chain", IssueType: "epic",
	})
	prereq := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Prereq"), Topic: "chain", IssueType: "task", ParentID: chain.ID, Lane: storage.MustParseLane("prereq"),
	})
	goal := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Urgent goal"), Topic: "chain", IssueType: "task", Priority: 1, ParentID: chain.ID, Lane: storage.MustParseLane("goal"),
	})
	h.addDependencyWithinEpic(goal.ID, prereq.ID)

	// Urgent goal, no focus: the standing-urgent item is next; the goal's
	// prerequisite does NOT inherit the goal's urgency, so it does not surface.
	if pick := h.runNextRow(); pick.ID != urgent.ID {
		t.Fatalf("no focus: next = %q, want standing-urgent %q", pick.ID, urgent.ID)
	}

	// Focusing the goal narrows the pool to its prerequisite chain, which puts the
	// unrelated urgent item out of scope rather than merely below the prerequisite.
	h.setLabels(goal.ID, FocusLabel)
	if pick := h.runNextRow(); pick.ID != prereq.ID {
		t.Fatalf("focused: next = %q, want in-scope prerequisite %q", pick.ID, prereq.ID)
	}

	// Removing focus puts the urgent item back in the pool, where priority picks it.
	h.setLabels(goal.ID)
	if pick := h.runNextRow(); pick.ID != urgent.ID {
		t.Fatalf("focus removed: next = %q, want standing-urgent %q", pick.ID, urgent.ID)
	}
}

// Focusing an epic surfaces its unfinished children: container expansion is a
// prerequisite edge like any other.
func TestFocusPathExpandsContainerChildren(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)

	// A standing-urgent, unrelated item the focus scope must withhold — it would
	// otherwise win on priority, so the pick proves the pool narrowed.
	noise := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Noise epic"), Lane: storage.DefaultLane, Topic: "noise", IssueType: "epic",
	})
	_ = h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Unrelated urgent"), Lane: storage.DefaultLane, Topic: "noise", IssueType: "task", Priority: 1, ParentID: noise.ID,
	})
	epic := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Focused epic"), Lane: storage.DefaultLane, Topic: "goal", IssueType: "epic",
	})
	c1 := h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Child 1"), Lane: storage.DefaultLane, Topic: "goal", IssueType: "task", ParentID: epic.ID,
	})
	// A second child that focus also expands onto the path but that stays gated
	// behind c1, so it is not the one that surfaces next.
	_ = h.createIssue(storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Child 2"), Lane: storage.DefaultLane, Topic: "goal", IssueType: "task", ParentID: epic.ID,
	})
	h.setLabels(epic.ID, FocusLabel)

	// Focusing an epic expands its children onto the path; the first ready child
	// surfaces as next.
	if pick := h.runNextRow(); pick.ID != c1.ID {
		t.Fatalf("next = %q, want first ready child %q", pick.ID, c1.ID)
	}
}
