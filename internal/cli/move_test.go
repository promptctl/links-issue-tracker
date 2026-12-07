package cli

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/templates"
)

// customStatusesConfig is the project config that puts the custom set in
// force: not_started [todo, icebox], active [doing, qa], finished [shipped,
// dropped].
const customStatusesConfig = "[statuses]\nnot_started = [\"todo\", \"icebox\"]\nactive = [\"doing\", \"qa\"]\nfinished = [\"shipped\", \"dropped\"]\n"

// customStatusSet is the set customStatusesConfig puts in force, for the tests
// that prove a category rule without a store.
func customStatusSet(t *testing.T) model.StatusSet {
	t.Helper()
	set, err := model.NewStatusSet([]string{"todo", "icebox"}, []string{"doing", "qa"}, []string{"shipped", "dropped"}, nil)
	if err != nil {
		t.Fatalf("NewStatusSet() error = %v", err)
	}
	return set
}

// moveFacts is what the last invocation's event says its move did.
func moveFacts(t *testing.T) map[string]any {
	t.Helper()
	facts := map[string]any{}
	for key, value := range writtenFacts(t, lastEvent(t)) {
		if strings.HasPrefix(key, "move.") {
			facts[key] = value
		}
	}
	return facts
}

// workflowFacts is what the last invocation's event says about the workflow
// occasion it fired.
func workflowFacts(t *testing.T) map[string]any {
	t.Helper()
	facts := map[string]any{}
	for key, value := range writtenFacts(t, lastEvent(t)) {
		if strings.HasPrefix(key, "workflows.") {
			facts[key] = value
		}
	}
	return facts
}

// Workflow definitions bound to a status fire as the work moves through it:
// lit start exits open and enters plan, a move exits one status and enters
// the next, a move to the status the ticket is in exits and enters nothing,
// and lit done exits the status the work reached and enters closed.
// The command's event names the occasion and what fired on it.
func TestMovesFireStatusBoundWorkflows(t *testing.T) {
	t.Parallel()
	isolateEvents(t)
	dir, first, _ := statuslineCheckout(t)
	bound := map[string]string{
		"enter-plan":   "states: [plan]",
		"enter-review": "states: [review]",
		"exit-impl":    "states: [{name: impl, when: exit}]",
		"exit-review":  "states: [{name: review, when: exit}]",
		"exit-open":    "states: [{name: open, when: exit}]",
	}
	for id, activation := range bound {
		writeCLIWorkflow(t, dir, id+".md", "---\n"+activation+"\n---\nFIRED "+id+" on <id>")
	}
	for _, step := range []struct {
		args    []string
		event   string
		exited  []any
		entered []any
		fired   []any
	}{
		{[]string{"start", first, "--by", "agent"}, "work_started", []any{"open"}, []any{"plan"}, []any{"enter-plan", "exit-open", "phase-plan"}},
		{[]string{"move", first, "--to", "impl"}, "status_moved", []any{"plan"}, []any{"impl"}, []any{"phase-impl"}},
		{[]string{"move", first, "--to", "review"}, "status_moved", []any{"impl"}, []any{"review"}, []any{"enter-review", "exit-impl", "phase-review"}},
		{[]string{"move", first, "--to", "review"}, "status_moved", []any{}, []any{}, []any{}},
		{[]string{"done", first}, "work_finished", []any{"review"}, []any{"closed"}, []any{"done", "exit-review"}},
	} {
		out := runCLIInDir(t, dir, step.args...)
		for id := range bound {
			body := "FIRED " + id + " on " + first
			if want := slices.Contains(step.fired, any(id)); strings.Contains(out, body) != want {
				t.Errorf("lit %v printed %q; want %q printed: %v", step.args, out, body, want)
			}
		}
		want := map[string]any{"workflows.event": step.event, "workflows.exited": step.exited, "workflows.entered": step.entered, "workflows.fired": step.fired}
		if got := workflowFacts(t); !reflect.DeepEqual(got, want) {
			t.Errorf("lit %v event facts = %v, want %v", step.args, got, want)
		}
	}
}

// defaultActiveStatuses are the default set's active statuses, in work order.
var defaultActiveStatuses = []string{"plan", "impl", "review", "merge"}

// The workflows lit ships tell the agent, as the work enters each active
// status of the default set, the command that records the next move: entering
// every one but the last prints the `lit move` that moves it on, and entering
// the last prints the `lit done` that ends it.
func TestShippedWorkflowsNameEachStatusMove(t *testing.T) {
	t.Parallel()
	dir, first, _ := statuslineCheckout(t)
	for i, status := range defaultActiveStatuses {
		args := []string{"move", first, "--to", status}
		if i == 0 {
			args = []string{"start", first, "--by", "agent"}
		}
		out := runCLIInDir(t, dir, args...)
		if want := statusMoveAfter(i, first); !strings.Contains(out, want) {
			t.Errorf("lit %v printed %q; want it to name %s", args, out, want)
		}
	}
}

// Every text that teaches an agent to work a ticket names each move after
// lit start with the command that records it.
func TestAgentGuidanceNamesEveryStatusMove(t *testing.T) {
	t.Parallel()
	texts := map[string]string{}
	for _, name := range []string{"quickstart-work.md"} {
		raw, err := templates.EmbeddedDefault(name)
		if err != nil {
			t.Fatalf("EmbeddedDefault(%s) error = %v", name, err)
		}
		texts[name] = string(raw)
	}
	skill, err := os.ReadFile(filepath.Join(mustRepoRoot(t), filepath.FromSlash(nextSkillPath)))
	if err != nil {
		t.Fatalf("ReadFile(%s) error = %v", nextSkillPath, err)
	}
	texts[nextSkillPath] = string(skill)

	for name, text := range texts {
		for i := range defaultActiveStatuses {
			if want := statusMoveAfter(i, "<id>"); !strings.Contains(text, want) {
				t.Errorf("%s does not name %s", name, want)
			}
		}
	}
}

// statusMoveAfter is the command that records the move out of
// defaultActiveStatuses[i] for ticket id, quoted as agent guidance writes it.
func statusMoveAfter(i int, id string) string {
	if i == len(defaultActiveStatuses)-1 {
		return "`lit done " + id + "`"
	}
	return "`lit move " + id + " --to " + defaultActiveStatuses[i+1] + "`"
}

// lit move moves a ticket to another status of its category: the event names
// the status left, the status entered and whether anything changed; lit show
// and `--field status` read the status back, and show prints no phase line; a
// move to the status the ticket is in records nothing; and the statusline file
// keeps naming the ticket being worked on, in the status it reached.
func TestMoveMovesATicketWithinItsCategory(t *testing.T) {
	t.Parallel()
	isolateEvents(t)
	dir, first, _ := statuslineCheckout(t)
	runCLIInDir(t, dir, "start", first, "--by", "agent")

	for _, step := range []struct {
		to      string
		from    string
		changed bool
		notice  string
	}{
		{"impl", "plan", true, "status: plan → impl\n"},
		{"impl", "impl", false, "status: impl (unchanged)\n"},
		{"review", "impl", true, "status: impl → review\n"},
		{"impl", "review", true, "status: review → impl\n"},
	} {
		if out := runCLIInDir(t, dir, "move", first, "--to", step.to); !strings.HasPrefix(out, step.notice) {
			t.Fatalf("lit move --to %s printed %q, want it to open with the line %q", step.to, out, step.notice)
		}
		// A move that records nothing crosses no hold, so the gate reads no lane
		// for it.
		want := map[string]any{"move.from": step.from, "move.to": step.to, "move.changed": step.changed}
		if step.changed {
			want["move.lane_family_issues"], want["move.lane_held"] = float64(2), true
		}
		if got := moveFacts(t); !reflect.DeepEqual(got, want) {
			t.Fatalf("lit move --to %s event facts = %v, want %v", step.to, got, want)
		}
		if got := runCLIInDir(t, dir, "show", first, "--field", "status"); got != step.to+"\n" {
			t.Fatalf("show --field status after --to %s = %q, want %q", step.to, got, step.to+"\n")
		}
	}
	show := runCLIInDir(t, dir, "show", first)
	if !strings.Contains(show, "\nstatus: impl\nassignee: ") {
		t.Errorf("lit show does not print the status impl ahead of the assignee:\n%s", show)
	}
	if strings.Contains(show, "phase") {
		t.Errorf("lit show prints a phase:\n%s", show)
	}
	history := runCLIInDir(t, dir, "history", first)
	if got := strings.Count(history, "status: plan → impl"); got != 1 {
		t.Errorf("history records plan → impl %d times, want once (the repeated move records nothing):\n%s", got, history)
	}
	file := readStatusline(t, dir)
	if got := workingOnID(file); got != first {
		t.Errorf("statusline working_on = %q after moves, want %q", got, first)
	}
	if file.WorkingOn != nil && (file.WorkingOn.Status == nil || *file.WorkingOn.Status != "impl" || file.WorkingOn.Phase != nil) {
		t.Errorf("statusline working_on = %+v after moves, want status impl and no phase", file.WorkingOn)
	}
}

// A move stays inside the ticket's category: a move across one is refused at
// exit 3 naming the verb that crosses it, a name the set lacks is refused at
// exit 3 listing the set, and neither changes the ticket.
func TestMoveRefusesACrossCategoryOrUnknownStatus(t *testing.T) {
	t.Parallel()
	dir, first, second := statuslineCheckout(t)
	runCLIInDir(t, dir, "start", first, "--by", "agent")

	for _, tc := range []struct {
		id, to, wantStatus string
		want               string
	}{
		{first, "closed", "plan", "plan is active and closed is finished; `move` stays inside a category, and `lit done` (or `lit close`) moves a ticket to finished"},
		{first, "open", "plan", "plan is active and open is not started; `move` stays inside a category, and `lit open` moves a ticket to not started"},
		{second, "impl", "open", "open is not started and impl is active; `move` stays inside a category, and `lit start` moves a ticket to active"},
		{first, "shipping", "plan", `"shipping" is not a status of this workspace (statuses: open, plan, impl, review, merge, closed)`},
	} {
		out, err := runCLIInDirAllowError(t, dir, "move", tc.id, "--to", tc.to)
		if got := ExitCode(err); got != ExitValidation {
			t.Errorf("lit move %s --to %s exit = %d (%v), want %d", tc.id, tc.to, got, err, ExitValidation)
		}
		if err == nil || !strings.Contains(out+err.Error(), tc.want) {
			t.Errorf("lit move %s --to %s = %q, %v; want the refusal %q", tc.id, tc.to, out, err, tc.want)
		}
		if got := runCLIInDir(t, dir, "show", tc.id, "--field", "status"); got != tc.wantStatus+"\n" {
			t.Errorf("status after the refused move --to %s = %q, want %q", tc.to, got, tc.wantStatus+"\n")
		}
	}
}

// Under a custom set a move steps between that set's statuses in each
// category — not started, active and finished alike — and refuses a move
// across categories with the custom names.
func TestMoveFollowsTheCustomSetsCategories(t *testing.T) {
	t.Parallel()
	dir, first, _ := statuslineCheckout(t)
	writeCheckoutProject(t, dir, customStatusesConfig)

	status := func() string {
		t.Helper()
		return strings.TrimSpace(runCLIInDir(t, dir, "show", first, "--field", "status"))
	}
	// The custom set defines no open and renames nothing to it, so the apply
	// carries the ticket to the set's first not-started status.
	if got := status(); got != "todo" {
		t.Fatalf("a ticket filed open before the custom set applied is in %q, want todo", got)
	}
	for _, step := range []struct {
		args []string
		want string
	}{
		{[]string{"move", first, "--to", "icebox"}, "icebox"},
		{[]string{"start", first, "--by", "agent"}, "doing"},
		{[]string{"move", first, "--to", "qa"}, "qa"},
		{[]string{"done", first}, "shipped"},
		{[]string{"move", first, "--to", "dropped"}, "dropped"},
	} {
		runCLIInDir(t, dir, step.args...)
		if got := status(); got != step.want {
			t.Fatalf("status after lit %v = %q, want %q", step.args, got, step.want)
		}
	}
	out, err := runCLIInDirAllowError(t, dir, "move", first, "--to", "doing")
	want := "dropped is finished and doing is active; `move` stays inside a category, and `lit start` moves a ticket to active"
	if ExitCode(err) != ExitValidation || err == nil || !strings.Contains(out+err.Error(), want) {
		t.Errorf("lit move --to doing on a dropped ticket = %q, %v; want exit %d and %q", out, err, ExitValidation, want)
	}
}

// A mis-written `lit move` is a usage error whatever the id names, and every
// usage line it prints is the command's one line, naming the required --to.
func TestMoveUsageNamesTheRequiredStatus(t *testing.T) {
	t.Parallel()
	dir, _, _ := statuslineCheckout(t)
	const usage = "usage: lit move <id> --to <status> [--take] [--reason <text>]"
	for _, args := range [][]string{
		{"move"},
		{"move", "no-such-id"},
		{"move", "no-such-id", "--to", "Not A Status"},
	} {
		out, err := runCLIInDirAllowError(t, dir, args...)
		if got := ExitCode(err); got != ExitUsage {
			t.Errorf("lit %v exit = %d (%v), want %d, a usage error", args, got, err, ExitUsage)
		}
		if err == nil || !strings.Contains(out+err.Error(), usage) {
			t.Errorf("lit %v = %q, %v; want the usage line %q", args, out, err, usage)
		}
	}
}

// `lit phase` is retired: it is refused at exit 3, changes nothing, and names
// `lit move` as the command that moves a ticket's status.
func TestPhaseIsRetiredNamingMove(t *testing.T) {
	t.Parallel()
	dir, first, _ := statuslineCheckout(t)
	runCLIInDir(t, dir, "start", first, "--by", "agent")

	out, err := runCLIInDirAllowError(t, dir, "phase", first, "--to", "impl")
	if got := ExitCode(err); got != ExitValidation {
		t.Errorf("lit phase exit = %d (%v), want %d", got, err, ExitValidation)
	}
	if err == nil || !strings.Contains(out+err.Error(), "`lit move <id> --to <status>`") {
		t.Errorf("lit phase = %q, %v; want it to name `lit move <id> --to <status>`", out, err)
	}
	if got := runCLIInDir(t, dir, "show", first, "--field", "status"); got != "plan\n" {
		t.Errorf("status after the retired lit phase = %q, want plan", got)
	}
}
