package cli

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/app"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// driveTransition runs a transition through the real CLI to completion. Every
// lifecycle transition is single-phase: one invocation performs the action.
func driveTransition(t *testing.T, ctx context.Context, ap *app.App, id model.ID, spec transitionSpec, extra ...string) {
	t.Helper()
	args := append([]string{id.Raw()}, extra...)
	if err := runTransition(t, ctx, &bytes.Buffer{}, ap, args, spec); err != nil {
		t.Fatalf("runTransition(%s %s) error = %v", spec.name, id, err)
	}
}

func TestRunTransitionDoneClosesAndPrintsPostGuidance(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ap := newTestCLIApp(t)

	issue, err := ap.Store.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Done guidance test"), Lane: storage.DefaultLane, Topic: "guidance", IssueType: "task", Priority: 0,
		ParentID: seedEpicRaw(t, ctx, ap, "Epic", "lifecycle"),
	})
	if err != nil {
		t.Fatalf("CreateIssue() error = %v", err)
	}
	if _, err := ap.Store.Apply(ctx, issue.ID, storage.Change{Action: model.Start{Assignee: "tester"}, Actor: "tester"}); err != nil {
		t.Fatalf("StartIssue() error = %v", err)
	}

	// `lit done` is single-phase: one invocation closes the ticket and prints
	// the post-close capture-deposit guidance. There is no preview/apply token.
	var stdout bytes.Buffer
	if err := runTransition(t, ctx, &stdout, ap, []string{issue.ID.Raw()}, doneSpec); err != nil {
		t.Fatalf("runTransition(done) error = %v", err)
	}
	if !strings.Contains(stdout.String(), "has been closed") {
		t.Fatalf("expected post-guidance output, got %q", stdout.String())
	}

	detail, err := ap.Store.GetIssueDetail(ctx, issue.ID)
	if err != nil {
		t.Fatalf("GetIssueDetail() error = %v", err)
	}
	if got := detail.Issue.StatusName(); got != "closed" {
		t.Fatalf("issue should be closed after done, got %q", got)
	}
}

// TestRunTransitionTargetStateMatrix drives every (verb, from-status) cell of
// the target-category model through the CLI verb path, under the default set
// and under a custom one. Each verb is sugar for "put the ticket in category
// X": every cell succeeds; a ticket already in the verb's category stays in
// the status it holds and records nothing, even when that status is not the
// category's first; any other ticket lands on the category's first status and
// records exactly one event named after the verb's action. Assertions are
// behavioral — resulting status and event-log content — never output wording.
func TestRunTransitionTargetStateMatrix(t *testing.T) {
	t.Parallel()
	setRunEnv(t, "CLAUDE_CODE_SESSION_ID", "")
	ctx := context.Background()

	const owner = "matrix-owner"
	type from struct {
		status   model.StatusName
		category model.Category
		// setup drives a freshly created ticket to status.
		setup []model.Action
	}
	type verb struct {
		spec   transitionSpec
		target model.Category
		// lands is the status a ticket outside target lands on.
		lands model.StatusName
	}
	start := model.Start{Assignee: owner}
	sets := []struct {
		name   string
		config string
		froms  []from
		verbs  []verb
	}{
		{
			name: "default",
			froms: []from{
				{"open", model.CategoryNotStarted, nil},
				{"plan", model.CategoryActive, []model.Action{start}},
				{"review", model.CategoryActive, []model.Action{start, model.Move{To: "review"}}},
				{"closed", model.CategoryFinished, []model.Action{model.Done{}}},
			},
			verbs: []verb{
				{startSpec, model.CategoryActive, "plan"},
				{doneSpec, model.CategoryFinished, "closed"},
				{closeSpec, model.CategoryFinished, "closed"},
				{openSpec, model.CategoryNotStarted, "open"},
			},
		},
		{
			name:   "custom",
			config: customStatusesConfig,
			froms: []from{
				{"todo", model.CategoryNotStarted, nil},
				{"icebox", model.CategoryNotStarted, []model.Action{model.Move{To: "icebox"}}},
				{"qa", model.CategoryActive, []model.Action{start, model.Move{To: "qa"}}},
				{"dropped", model.CategoryFinished, []model.Action{model.Done{}, model.Move{To: "dropped"}}},
			},
			verbs: []verb{
				{startSpec, model.CategoryActive, "doing"},
				{doneSpec, model.CategoryFinished, "shipped"},
				{closeSpec, model.CategoryFinished, "shipped"},
				{openSpec, model.CategoryNotStarted, "todo"},
			},
		},
	}

	for _, set := range sets {
		for _, verb := range set.verbs {
			for _, from := range set.froms {
				t.Run(set.name+"/"+verb.spec.name+"_from_"+string(from.status), func(t *testing.T) {
					t.Parallel()
					h := newReadyTestHarness(t)
					if set.config != "" {
						h.useProjectConfig(set.config)
					}
					ap := h.ap
					issue, err := ap.Store.CreateIssue(ctx, storage.CreateIssueInput{
						Prefix: "test", Title: storage.MustParseTitle("matrix " + verb.spec.name),
						Lane: storage.DefaultLane, Topic: "lifecycle", IssueType: "task", Priority: 0,
						ParentID: seedEpicRaw(t, ctx, ap, "Epic", "lifecycle"),
					})
					if err != nil {
						t.Fatalf("CreateIssue() error = %v", err)
					}
					// Drive the issue to the from-status. The claim is always held by
					// `owner` so the start diagonal (start on active work by the same
					// owner) is a pure no-op rather than a claim transfer.
					for _, action := range from.setup {
						if _, err := ap.Store.Apply(ctx, issue.ID, storage.Change{Action: action, Actor: owner}); err != nil {
							t.Fatalf("setup %T error = %v", action, err)
						}
					}
					before, err := ap.Store.GetIssueDetail(ctx, issue.ID)
					if err != nil {
						t.Fatalf("GetIssueDetail(before) error = %v", err)
					}
					if got := before.Issue.StatusName(); got != from.status {
						t.Fatalf("setup left the ticket in %q, want %q", got, from.status)
					}

					var extra []string
					if verb.spec.name == "start" || verb.spec.name == "done" {
						extra = []string{"--by", owner}
					}
					// `lit close` requires a resolution at its command boundary; supply
					// a valid one so the cell exercises the transition, not the parse
					// rejection (which has its own dedicated test).
					if verb.spec.name == "close" {
						extra = []string{"--resolution", "wontfix"}
					}
					driveTransition(t, ctx, ap, issue.ID, verb.spec, extra...)

					after, err := ap.Store.GetIssueDetail(ctx, issue.ID)
					if err != nil {
						t.Fatalf("GetIssueDetail(after) error = %v", err)
					}
					want := verb.lands
					if from.category == verb.target {
						want = from.status
					}
					if got := after.Issue.StatusName(); got != want {
						t.Fatalf("status after %s from %s = %q, want %q", verb.spec.name, from.status, got, want)
					}
					added := after.Events[len(before.Events):]
					wantVerb := verb.spec.name
					if verb.spec.name == "open" {
						wantVerb = "reopen"
					}
					if from.category == verb.target {
						if len(added) != 0 {
							t.Fatalf("diagonal cell %s from %s recorded %d events, want 0 (no-ops record nothing): %#v", verb.spec.name, from.status, len(added), added)
						}
						return
					}
					if len(added) != 1 {
						t.Fatalf("cell %s from %s recorded %d events, want exactly 1: %#v", verb.spec.name, from.status, len(added), added)
					}
					if added[0].Action != wantVerb {
						t.Fatalf("cell %s from %s recorded action %q, want %q (done-vs-close distinction lives in event history)", verb.spec.name, from.status, added[0].Action, wantVerb)
					}
				})
			}
		}
	}
}

// TestRunTransitionMatrixContainerCell pins the one rejection that survives
// the target-state model: acting on a container, whose state derives from its
// children. The assertion is the typed shape from links-lifecycle-2wz.3 —
// errors.As + the live unfinished count — never the message prose.
func TestRunTransitionMatrixContainerCell(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ap := newTestCLIApp(t)
	epic, err := ap.Store.CreateIssue(ctx, storage.CreateIssueInput{
		Prefix: "test", Title: storage.MustParseTitle("Matrix epic"),
		Lane: storage.DefaultLane, Topic: "lifecycle", IssueType: "epic", Priority: 0,
	})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}
	if _, err := ap.Store.CreateIssue(ctx, storage.CreateIssueInput{
		Prefix: "test", Title: storage.MustParseTitle("Open child"),
		Lane: storage.DefaultLane, Topic: "lifecycle", IssueType: "task", Priority: 0, ParentID: epic.ID,
	}); err != nil {
		t.Fatalf("CreateIssue(child) error = %v", err)
	}

	for _, spec := range []transitionSpec{startSpec, doneSpec, closeSpec, openSpec} {
		t.Run(spec.name, func(t *testing.T) {
			// `close` requires a resolution at its command boundary; supply a valid
			// one so the cell reaches the deeper container rejection rather than the
			// parse rejection. The other actions take no resolution.
			baseArgs := []string{epic.ID.Raw()}
			if spec.name == "close" {
				baseArgs = append(baseArgs, "--resolution", "wontfix")
			}
			err := runTransition(t, ctx, &bytes.Buffer{}, ap, baseArgs, spec)
			if err == nil {
				t.Fatalf("runTransition(%s epic) = nil, want container rejection", spec.name)
			}
			var containerErr model.ContainerActionError
			if !errors.As(err, &containerErr) {
				t.Fatalf("runTransition(%s epic) error = %q, want model.ContainerActionError", spec.name, err)
			}
			if got := containerErr.Unfinished(); got != 1 {
				t.Fatalf("ContainerActionError.Unfinished() = %d, want 1 (one open child)", got)
			}
		})
	}
}

// TestRunTransitionStartBySecondActorInTheHoldingCheckout: a second actor in
// the checkout that holds a ticket starts it with no --take, the ticket is
// assigned to it, and no transfer is announced, because the hold stays with
// the checkout.
func TestRunTransitionStartBySecondActorInTheHoldingCheckout(t *testing.T) {
	t.Parallel()
	setRunEnv(t, "CLAUDE_CODE_SESSION_ID", "")
	ctx := context.Background()
	ap := newTestCLIApp(t)
	issue, err := ap.Store.CreateIssue(ctx, storage.CreateIssueInput{
		Prefix: "test", Title: storage.MustParseTitle("Shared checkout"),
		Lane: storage.DefaultLane, Topic: "lifecycle", IssueType: "task", Priority: 0,
		ParentID: seedEpicRaw(t, ctx, ap, "Epic", "lifecycle"),
	})
	if err != nil {
		t.Fatalf("CreateIssue() error = %v", err)
	}
	if err := runTransition(t, ctx, &bytes.Buffer{}, ap, []string{issue.ID.Raw(), "--by", "agent-alice"}, startSpec); err != nil {
		t.Fatalf("runTransition(first start) error = %v", err)
	}

	var stdout bytes.Buffer
	if err := runTransition(t, ctx, &stdout, ap, []string{issue.ID.Raw(), "--by", "agent-bob"}, startSpec); err != nil {
		t.Fatalf("runTransition(second actor's start) error = %v, want success without --take", err)
	}
	if out := stdout.String(); strings.Contains(out, "claim transferred") || strings.Contains(out, "--take") {
		t.Fatalf("second actor's start in the holding checkout printed %q, want no transfer and no takeover", out)
	}
	restarted, err := ap.Store.GetIssue(ctx, issue.ID)
	if err != nil {
		t.Fatalf("GetIssue() error = %v", err)
	}
	if got := restarted.AssigneeValue(); got != "agent-bob" {
		t.Fatalf("AssigneeValue() = %q, want agent-bob", got)
	}
}

func TestRunTransitionRefusesEpicAndStartsLeaf(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ap := newTestCLIApp(t)
	epic, err := ap.Store.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Epic container"), Lane: storage.DefaultLane,
		Topic:     "lifecycle",
		IssueType: "epic",
		Priority:  1,
	})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}
	leaf, err := ap.Store.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Leaf work"), Lane: storage.DefaultLane,
		Topic:     "lifecycle",
		IssueType: "task",
		Priority:  0,
		ParentID:  epic.ID,
	})
	if err != nil {
		t.Fatalf("CreateIssue(leaf) error = %v", err)
	}
	var stdout bytes.Buffer
	err = runTransition(t, ctx, &stdout, ap, []string{epic.ID.Raw(), "--by", "tester"}, startSpec)
	if err == nil {
		t.Fatal("runTransition(start epic) returned nil; want refusal")
	}
	stdout.Reset()
	if err := runTransition(t, ctx, &stdout, ap, []string{leaf.ID.Raw(), "--by", "tester"}, startSpec); err != nil {
		t.Fatalf("runTransition(start leaf) error = %v", err)
	}
	started, err := ap.Store.GetIssue(ctx, leaf.ID)
	if err != nil {
		t.Fatalf("GetIssue(leaf) error = %v", err)
	}
	if started.Category() != model.CategoryActive {
		t.Fatalf("started.Category() = %q, want active", started.Category())
	}
}

// `update` does not move status: the transition verbs are the single enforcer
// of the transition guardrails. Every requested status must be rejected with the
// pointer to the verbs, and the issue must be left exactly as it was — no target
// state has a back door through `update`. [LAW:single-enforcer] Closed is
// checked explicitly because it is the sharpest gap: accepted, `--status closed`
// would construct a resolution-less Done, bypassing `close`'s required outcome.
func TestRunUpdateRejectsStatusFlag(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ap := newTestCLIApp(t)

	created, err := ap.Store.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("No status via update"), Lane: storage.DefaultLane,
		Topic:     "status",
		IssueType: "task",
		Priority:  0,
		ParentID:  seedEpicRaw(t, ctx, ap, "Epic", "lifecycle"),
	})
	if err != nil {
		t.Fatalf("CreateIssue() error = %v", err)
	}

	for _, status := range []string{"plan", "closed", "open", "active"} {
		var stdout bytes.Buffer
		err := runUpdate(t, ctx, &stdout, ap, []string{created.ID.Raw(), "--status", status})
		if err == nil {
			t.Fatalf("runUpdate(--status %s) error = nil, want rejection", status)
		}
		if got := ExitCode(err); got != ExitUsage {
			t.Fatalf("runUpdate(--status %s) exit code = %d, want %d", status, got, ExitUsage)
		}
		if !strings.Contains(err.Error(), "lit start") || !strings.Contains(err.Error(), "lit close") {
			t.Fatalf("runUpdate(--status %s) error = %q, want a pointer to the transition verbs", status, err.Error())
		}
		got, err := ap.Store.GetIssue(ctx, created.ID)
		if err != nil {
			t.Fatalf("GetIssue() error = %v", err)
		}
		if got.Category() != model.CategoryNotStarted {
			t.Fatalf("after rejected --status %s, status = %q — update must not touch status", status, got.StatusName())
		}
		detail, err := ap.Store.GetIssueDetail(ctx, created.ID)
		if err != nil {
			t.Fatalf("GetIssueDetail() error = %v", err)
		}
		for _, h := range detail.Events {
			switch h.Action {
			case "start", "done", "close", "reopen":
				t.Fatalf("rejected --status %s recorded transition action %q", status, h.Action)
			}
		}
	}
}

func TestRunUpdateSupportsFieldMutations(t *testing.T) {
	t.Parallel()
	setRunEnv(t, "CLAUDE_CODE_SESSION_ID", "")
	ctx := context.Background()
	ap := newTestCLIApp(t)

	created, err := ap.Store.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Update fields"), Lane: storage.DefaultLane,
		Topic:     "fields",
		IssueType: "task",
		Priority:  0,
		ParentID:  seedEpicRaw(t, ctx, ap, "Epic", "lifecycle"),
	})
	if err != nil {
		t.Fatalf("CreateIssue() error = %v", err)
	}

	var stdout bytes.Buffer
	if err := runUpdate(t, ctx, &stdout, ap, []string{created.ID.Raw(), "--priority", "1", "--assignee", "alice", "--labels", "api,urgent"}); err != nil {
		t.Fatalf("runUpdate(field flags) error = %v", err)
	}

	updated, err := ap.Store.GetIssue(ctx, created.ID)
	if err != nil {
		t.Fatalf("GetIssue() error = %v", err)
	}
	if updated.Priority != 1 {
		t.Fatalf("updated.Priority = %d, want 1", updated.Priority)
	}
	if updated.AssigneeValue() != "alice" {
		t.Fatalf("updated.AssigneeValue() = %q, want alice", updated.AssigneeValue())
	}
	if len(updated.Labels) != 2 || updated.Labels[0] != "api" || updated.Labels[1] != "urgent" {
		t.Fatalf("updated.Labels = %#v, want [api urgent]", updated.Labels)
	}
}

func TestRunNewAndUpdateCarryPromptField(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ap := newTestCLIApp(t)

	var newOut bytes.Buffer
	if err := runNew(t, ctx, &newOut, ap, []string{
		"--title", "Wire prompt field",
		"--topic", "prompts",
		"--type", "task",
		"--parent", seedEpicRaw(t, ctx, ap, "Prompts", "prompts").Raw(),
		"--priority", "1",
		"--prompt", "Render at 1024x768 and verify no NaNs.",
	}); err != nil {
		t.Fatalf("runNew(--prompt) error = %v", err)
	}
	createdID := model.ID(firstIssueID(t, newOut.String()))
	created, err := ap.Store.GetIssue(ctx, createdID)
	if err != nil {
		t.Fatalf("GetIssue(new) error = %v", err)
	}
	if created.Prompt != "Render at 1024x768 and verify no NaNs." {
		t.Fatalf("created.Prompt = %q, want trimmed prompt body", created.Prompt)
	}

	var upOut bytes.Buffer
	if err := runUpdate(t, ctx, &upOut, ap, []string{created.ID.Raw(), "--prompt", "Run --headless instead."}); err != nil {
		t.Fatalf("runUpdate(--prompt) error = %v", err)
	}
	updated, err := ap.Store.GetIssue(ctx, created.ID)
	if err != nil {
		t.Fatalf("GetIssue(update) error = %v", err)
	}
	if updated.Prompt != "Run --headless instead." {
		t.Fatalf("updated.Prompt = %q, want updated value", updated.Prompt)
	}
}

func TestRunUpdateRejectsReasonWithNoChanges(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ap := newTestCLIApp(t)

	created, err := ap.Store.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Validation"), Lane: storage.DefaultLane,
		Topic:     "validation",
		IssueType: "task",
		Priority:  0,
		ParentID:  seedEpicRaw(t, ctx, ap, "Epic", "lifecycle"),
	})
	if err != nil {
		t.Fatalf("CreateIssue() error = %v", err)
	}

	// --reason alone (no field flags and no --status) must still be rejected
	// because there is nothing to record the reason on.
	var stdout bytes.Buffer
	err = runUpdate(t, ctx, &stdout, ap, []string{created.ID.Raw(), "--reason", "no fields here"})
	if err == nil {
		t.Fatal("runUpdate(--reason with no fields) error = nil, want validation error")
	}
}

func TestRunUpdateContainerFieldsWithoutStatusFlag(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ap := newTestCLIApp(t)

	epic, err := ap.Store.CreateIssue(ctx, storage.CreateIssueInput{
		Prefix:    "test",
		Title:     storage.MustParseTitle("Original epic title"),
		Lane:      storage.DefaultLane,
		Topic:     "container-update",
		IssueType: "epic",
		Priority:  1,
	})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}

	var stdout bytes.Buffer
	if err := runUpdate(t, ctx, &stdout, ap, []string{epic.ID.Raw(), "--title", "Renamed epic", "--description", "New body"}); err != nil {
		t.Fatalf("runUpdate(epic --title --description) error = %v", err)
	}

	updated, err := ap.Store.GetIssue(ctx, epic.ID)
	if err != nil {
		t.Fatalf("GetIssue() error = %v", err)
	}
	if updated.Title != "Renamed epic" {
		t.Fatalf("updated.Title = %q, want %q", updated.Title, "Renamed epic")
	}
	if updated.Description != "New body" {
		t.Fatalf("updated.Description = %q, want %q", updated.Description, "New body")
	}
	if updated.StatusValue() != "" {
		t.Fatalf("updated.StatusValue() = %q, want empty (container has no own status)", updated.StatusValue())
	}

	detail, err := ap.Store.GetIssueDetail(ctx, epic.ID)
	if err != nil {
		t.Fatalf("GetIssueDetail() error = %v", err)
	}
	for _, h := range detail.Events {
		switch h.Action {
		case "start", "done", "close", "reopen":
			t.Fatalf("field-only update on container produced transition action %q; events: %#v", h.Action, detail.Events)
		}
	}
}

// Even an empty --status= is rejected: presence of the flag is the trigger, so
// there is no value-shaped edge case that slips through to touch status.
func TestRunUpdateRejectsEmptyStatusValue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ap := newTestCLIApp(t)

	created, err := ap.Store.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test",
		Title: storage.MustParseTitle("Empty status"), Lane: storage.DefaultLane,
		Topic:     "status",
		IssueType: "task",
		Priority:  0,
		ParentID:  seedEpicRaw(t, ctx, ap, "Epic", "lifecycle"),
	})
	if err != nil {
		t.Fatalf("CreateIssue() error = %v", err)
	}

	var stdout bytes.Buffer
	err = runUpdate(t, ctx, &stdout, ap, []string{created.ID.Raw(), "--status="})
	if err == nil {
		t.Fatal("runUpdate(--status=) error = nil, want rejection")
	}
	if got := ExitCode(err); got != ExitUsage {
		t.Fatalf("runUpdate(--status=) exit code = %d, want %d", got, ExitUsage)
	}
	if !strings.Contains(err.Error(), "lit start") {
		t.Fatalf("runUpdate(--status=) error = %q, want a pointer to the transition verbs", err.Error())
	}
}

func TestResolveIdentity(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		explicit string
		env      string
		want     string
	}{
		{name: "env wins over explicit", explicit: "alice", env: "sess-1", want: "claude_sess-1"},
		{name: "env wins over empty explicit", explicit: "", env: "sess-2", want: "claude_sess-2"},
		{name: "no env, explicit passes through", explicit: "alice", env: "", want: "alice"},
		{name: "no env, no explicit, empty result", explicit: "", env: "", want: ""},
		{name: "whitespace env treated as empty", explicit: "alice", env: "   ", want: "alice"},
		{name: "whitespace explicit trimmed", explicit: "  alice  ", env: "", want: "alice"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			setRunEnv(t, "CLAUDE_CODE_SESSION_ID", tc.env)
			got := resolveIdentity(runEnv(t), tc.explicit)
			if got != tc.want {
				t.Fatalf("resolveIdentity(%q) with env=%q = %q, want %q", tc.explicit, tc.env, got, tc.want)
			}
		})
	}
}

func TestRunTransitionStartWithoutAssigneeSucceeds(t *testing.T) {
	t.Parallel()
	setRunEnv(t, "CLAUDE_CODE_SESSION_ID", "")
	ctx := context.Background()
	ap := newTestCLIApp(t)
	issue, err := ap.Store.CreateIssue(ctx, storage.CreateIssueInput{
		Prefix: "test", Title: storage.MustParseTitle("No assignee start"),
		Lane: storage.DefaultLane, Topic: "lifecycle", IssueType: "task", Priority: 0,
		ParentID: seedEpicRaw(t, ctx, ap, "Epic", "lifecycle"),
	})
	if err != nil {
		t.Fatalf("CreateIssue() error = %v", err)
	}
	var stdout bytes.Buffer
	if err := runTransition(t, ctx, &stdout, ap, []string{issue.ID.Raw()}, startSpec); err != nil {
		t.Fatalf("runTransition(start without --by) error = %v", err)
	}
	started, err := ap.Store.GetIssue(ctx, issue.ID)
	if err != nil {
		t.Fatalf("GetIssue() error = %v", err)
	}
	if started.Category() != model.CategoryActive {
		t.Fatalf("started.Category() = %q, want active", started.Category())
	}
	if got := started.AssigneeValue(); got != "" {
		t.Fatalf("started.AssigneeValue() = %q, want empty (no env, no flag)", got)
	}
}

func TestRunTransitionStartStampsAssigneeFromSessionEnv(t *testing.T) {
	t.Parallel()
	setRunEnv(t, "CLAUDE_CODE_SESSION_ID", "sess-abc")
	ctx := context.Background()
	ap := newTestCLIApp(t)
	issue, err := ap.Store.CreateIssue(ctx, storage.CreateIssueInput{
		Prefix: "test", Title: storage.MustParseTitle("Env-stamped start"),
		Lane: storage.DefaultLane, Topic: "lifecycle", IssueType: "task", Priority: 0,
		ParentID: seedEpicRaw(t, ctx, ap, "Epic", "lifecycle"),
	})
	if err != nil {
		t.Fatalf("CreateIssue() error = %v", err)
	}
	var stdout bytes.Buffer
	if err := runTransition(t, ctx, &stdout, ap, []string{issue.ID.Raw()}, startSpec); err != nil {
		t.Fatalf("runTransition(start) error = %v", err)
	}
	started, err := ap.Store.GetIssue(ctx, issue.ID)
	if err != nil {
		t.Fatalf("GetIssue() error = %v", err)
	}
	if got, want := started.AssigneeValue(), "claude_sess-abc"; got.Raw() != want {
		t.Fatalf("started.AssigneeValue() = %q, want %q", got, want)
	}
}

// lastEventActorForAction returns the actor recorded on the most recent event
// with the given action — the durable "who performed this transition" signal.
func lastEventActorForAction(t *testing.T, ap *app.App, ctx context.Context, id model.ID, action string) string {
	t.Helper()
	detail, err := ap.Store.GetIssueDetail(ctx, id)
	if err != nil {
		t.Fatalf("GetIssueDetail() error = %v", err)
	}
	actor := ""
	found := false
	for _, e := range detail.Events {
		if e.Action == action {
			actor = e.Actor.Raw()
			found = true
		}
	}
	if !found {
		t.Fatalf("no event with action %q recorded for %s", action, id)
	}
	return actor
}

// TestRunTransitionActorFromSessionEnv pins that with CLAUDE_CODE_SESSION_ID
// set, the event actor (not just the assignee) resolves to claude_<session>, so
// history shows the agent performed the transition.
func TestRunTransitionActorFromSessionEnv(t *testing.T) {
	t.Parallel()
	setRunEnv(t, "CLAUDE_CODE_SESSION_ID", "sess-actor")
	ctx := context.Background()
	ap := newTestCLIApp(t)
	issue, err := ap.Store.CreateIssue(ctx, storage.CreateIssueInput{
		Prefix: "test", Title: storage.MustParseTitle("Actor from session"),
		Lane: storage.DefaultLane, Topic: "attribution", IssueType: "task", Priority: 0,
		ParentID: seedEpicRaw(t, ctx, ap, "Epic", "lifecycle"),
	})
	if err != nil {
		t.Fatalf("CreateIssue() error = %v", err)
	}
	driveTransition(t, ctx, ap, issue.ID, startSpec)
	driveTransition(t, ctx, ap, issue.ID, doneSpec)
	if got, want := lastEventActorForAction(t, ap, ctx, issue.ID, "start"), "claude_sess-actor"; got != want {
		t.Fatalf("start event actor = %q, want %q", got, want)
	}
	if got, want := lastEventActorForAction(t, ap, ctx, issue.ID, "done"), "claude_sess-actor"; got != want {
		t.Fatalf("done event actor = %q, want %q", got, want)
	}
}

// TestRunTransitionActorFallsBackToByFlag pins the no-agent path: without the
// session env, the actor is the --by value.
func TestRunTransitionActorFallsBackToByFlag(t *testing.T) {
	t.Parallel()
	setRunEnv(t, "CLAUDE_CODE_SESSION_ID", "")
	ctx := context.Background()
	ap := newTestCLIApp(t)
	issue, err := ap.Store.CreateIssue(ctx, storage.CreateIssueInput{
		Prefix: "test", Title: storage.MustParseTitle("Actor from by flag"),
		Lane: storage.DefaultLane, Topic: "attribution", IssueType: "task", Priority: 0,
		ParentID: seedEpicRaw(t, ctx, ap, "Epic", "lifecycle"),
	})
	if err != nil {
		t.Fatalf("CreateIssue() error = %v", err)
	}
	driveTransition(t, ctx, ap, issue.ID, startSpec, "--by=alice")
	if got, want := lastEventActorForAction(t, ap, ctx, issue.ID, "start"), "alice"; got != want {
		t.Fatalf("start event actor = %q, want %q", got, want)
	}
}

// The session env is deliberately set in the clear/verbatim tests below:
// claim-time session resolution leaking into `update` would silently rewrite an
// explicit clear (or third-party assignee) into a self-assignment.
// [LAW:no-silent-failure]
func TestRunUpdateClearAssigneeLeavesOpenIssueUnassigned(t *testing.T) {
	t.Parallel()
	setRunEnv(t, "CLAUDE_CODE_SESSION_ID", "sess-grooming")
	ctx := context.Background()
	ap := newTestCLIApp(t)
	issue, err := ap.Store.CreateIssue(ctx, storage.CreateIssueInput{
		Prefix: "test", Title: storage.MustParseTitle("Stale claim"),
		Lane: storage.DefaultLane, Topic: "lifecycle", IssueType: "task", Priority: 0,
		Assignee: "claude_abandoned-session",
		ParentID: seedEpicRaw(t, ctx, ap, "Epic", "lifecycle"),
	})
	if err != nil {
		t.Fatalf("CreateIssue() error = %v", err)
	}
	var stdout bytes.Buffer
	if err := runUpdate(t, ctx, &stdout, ap, []string{issue.ID.Raw(), "--assignee", ""}); err != nil {
		t.Fatalf("runUpdate(--assignee \"\") error = %v", err)
	}
	updated, err := ap.Store.GetIssue(ctx, issue.ID)
	if err != nil {
		t.Fatalf("GetIssue() error = %v", err)
	}
	if got := updated.AssigneeValue(); got != "" {
		t.Fatalf("updated.AssigneeValue() = %q, want empty: explicit clear must never self-assign", got)
	}
	if got := updated.StatusName(); got != "open" {
		t.Fatalf("updated.StatusName() = %q, want open", got)
	}
}

func TestRunUpdateExplicitAssigneeHonoredVerbatim(t *testing.T) {
	t.Parallel()
	setRunEnv(t, "CLAUDE_CODE_SESSION_ID", "sess-me")
	ctx := context.Background()
	ap := newTestCLIApp(t)
	issue, err := ap.Store.CreateIssue(ctx, storage.CreateIssueInput{
		Prefix: "test", Title: storage.MustParseTitle("Hand off"),
		Lane: storage.DefaultLane, Topic: "lifecycle", IssueType: "task", Priority: 0,
		ParentID: seedEpicRaw(t, ctx, ap, "Epic", "lifecycle"),
	})
	if err != nil {
		t.Fatalf("CreateIssue() error = %v", err)
	}
	var stdout bytes.Buffer
	if err := runUpdate(t, ctx, &stdout, ap, []string{issue.ID.Raw(), "--assignee", "claude_other-session"}); err != nil {
		t.Fatalf("runUpdate(--assignee other) error = %v", err)
	}
	updated, err := ap.Store.GetIssue(ctx, issue.ID)
	if err != nil {
		t.Fatalf("GetIssue() error = %v", err)
	}
	if got, want := updated.AssigneeValue(), "claude_other-session"; got.Raw() != want {
		t.Fatalf("updated.AssigneeValue() = %q, want %q: update must not rewrite an explicit assignee to the caller", got, want)
	}
}
