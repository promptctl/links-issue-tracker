package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/config"
)

// customStatusCheckout is a fresh git checkout whose committed project config
// puts the custom set in force from `lit init`, with two tasks, First and
// Second, filed under one epic after it, in a HOME and XDG homes of its own.
func customStatusCheckout(t *testing.T) (dir, first, second string) {
	t.Helper()
	setRunEnv(t, "CLAUDE_CODE_SESSION_ID", "")
	setRunEnv(t, "HOME", t.TempDir())
	setRunEnv(t, "XDG_CONFIG_HOME", t.TempDir())
	dir = t.TempDir()
	runGit(t, dir, "init")
	runGit(t, dir, "config", "user.email", "m@m.co")
	runGit(t, dir, "config", "user.name", "main")
	commitProjectConfig(t, dir, customStatusesConfig)
	runCLIInDir(t, dir, "init", "--skip-hooks")
	epic := newEpicInDir(t, dir, "custom epic")
	first = extractTicketID(t, runCLIInDir(t, dir, "new", "--title", "First", "--topic", "demo", "--type", "task", "--parent", epic))
	second = extractTicketID(t, runCLIInDir(t, dir, "new", "--title", "Second", "--topic", "demo", "--type", "task", "--parent", epic))
	return dir, first, second
}

// commitProjectConfig writes toml as the checkout's project config and commits
// it, without applying it.
func commitProjectConfig(t *testing.T, dir, toml string) {
	t.Helper()
	path := filepath.Join(dir, filepath.FromSlash(config.ProjectPath))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(toml), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", "--", config.ProjectPath)
	runGit(t, dir, "commit", "--quiet", "--allow-empty", "-m", "project config", "--", config.ProjectPath)
}

// Every surface that reports where a ticket stands reports its one status and
// no phase: lit show, lit ls, lit backlog, lit history, the statusline file,
// and lit workflows, whose spine is the statuses in force.
func TestEverySurfaceReportsOneStatusAndNoPhase(t *testing.T) {
	t.Parallel()
	dir, first, second := statuslineCheckout(t)
	runCLIInDir(t, dir, "start", first, "--by", "agent")
	runCLIInDir(t, dir, "move", first, "--to", "review")

	show := runCLIInDir(t, dir, "show", first)
	if !strings.Contains(show, "\nstatus: review\n") || strings.Contains(show, "phase") {
		t.Errorf("lit show = %q; want the line status: review and no phase", show)
	}
	if got := runCLIInDir(t, dir, "show", second, "--field", "status"); got != "open\n" {
		t.Errorf("show --field status of the unstarted ticket = %q, want open", got)
	}

	ls := runCLIInDir(t, dir, "ls", "--columns", "id,state")
	rows := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(ls), "\n") {
		if id, state, ok := strings.Cut(line, " | "); ok {
			rows[id] = state
		}
	}
	// The epic shows the category its children fold to.
	epic, _, _ := strings.Cut(first, ".")
	if rows[first] != "review" || rows[second] != "open" || rows[epic] != "active" {
		t.Errorf("lit ls = %q; want %s in review, %s open and the epic %s active", ls, first, second, epic)
	}
	if strings.Contains(ls, "phase") || strings.Contains(ls, "in_progress") {
		t.Errorf("lit ls = %q; want no phase and no in_progress", ls)
	}

	backlog := runCLIInDir(t, dir, "backlog")
	if !strings.Contains(backlog, "review: ") || strings.Contains(backlog, "phase") || strings.Contains(backlog, "in_progress") {
		t.Errorf("lit backlog = %q; want a review: line for the active ticket and no phase", backlog)
	}

	history := runCLIInDir(t, dir, "history", first)
	if !strings.Contains(history, "status: plan → review") || strings.Contains(history, "phase") {
		t.Errorf("lit history = %q; want the move status: plan → review and no phase", history)
	}

	raw, err := os.ReadFile(filepath.Join(dir, ".lit", "statusline.json"))
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		WorkingOn map[string]json.RawMessage `json:"working_on"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	if got := string(file.WorkingOn["status"]); got != `"review"` {
		t.Errorf("statusline working_on.status = %s, want \"review\"\n%s", got, raw)
	}
	if got := string(file.WorkingOn["phase"]); got != "null" {
		t.Errorf("statusline working_on.phase = %s, want null\n%s", got, raw)
	}

	overview := runCLIInDir(t, dir, "workflows")
	_, states, _ := strings.Cut(overview, "\nStates\n")
	var spine []string
	for _, line := range strings.Split(states, "\n") {
		if strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "    ") {
			spine = append(spine, strings.TrimSpace(line))
		}
		if line == "" {
			break
		}
	}
	if got, want := strings.Join(spine, ","), "open,plan,impl,review,merge,closed"; got != want {
		t.Errorf("lit workflows states = %s, want %s\n%s", got, want, overview)
	}
}

// Under a custom set lit next serves a ticket in the set's first not-started
// status, and once this checkout has started it and moved it on, hands it back
// in the active status it reached.
func TestNextServesAndResumesUnderACustomSet(t *testing.T) {
	t.Parallel()
	isolateEvents(t)
	dir, first, _ := customStatusCheckout(t)

	if got := runCLIInDir(t, dir, "show", first, "--field", "status"); got != "todo\n" {
		t.Fatalf("a ticket filed under the custom set is in %q, want todo", got)
	}
	if served := runCLIInDir(t, dir, "next"); !strings.Contains(served, first) || !strings.Contains(served, "lit start "+first) {
		t.Fatalf("lit next = %q; want it to serve %s with its start", served, first)
	}
	runCLIInDir(t, dir, "start", first, "--by", "agent")
	if got := runCLIInDir(t, dir, "show", first, "--field", "status"); got != "doing\n" {
		t.Fatalf("status after lit start = %q, want doing", got)
	}
	runCLIInDir(t, dir, "move", first, "--to", "qa")
	resumed := runCLIInDir(t, dir, "next")
	if got, want := openingLine(resumed), first+" is already in progress in a lane you hold — continue where you left off"; got != want {
		t.Fatalf("lit next after moving to qa opens with %q, want %q", got, want)
	}
	if got := runCLIInDir(t, dir, "show", first, "--field", "status"); got != "qa\n" {
		t.Fatalf("status after lit next handed the ticket back = %q, want qa", got)
	}
}

// lit backlog and lit next narrow --status to what a workable ticket can stand
// in: a finished status of the set in force, and the finished category, are
// refused at exit 3, naming the values they take; a status of an unfinished
// category narrows by name.
func TestWorkableStatusRefusesAFinishedStatusOfACustomSet(t *testing.T) {
	t.Parallel()
	dir, first, _ := customStatusCheckout(t)

	for _, args := range [][]string{
		{"backlog", "--status", "shipped"},
		{"backlog", "--status", "finished"},
		{"next", "--status", "shipped"},
	} {
		out, err := runCLIInDirAllowError(t, dir, args...)
		if got := ExitCode(err); got != ExitValidation {
			t.Errorf("lit %v exit = %d (%v), want %d", args, got, err, ExitValidation)
		}
		want := args[2] + ` matches only finished tickets, and this lists unfinished work: name not_started, active, or a status in one`
		if err == nil || !strings.Contains(out+err.Error(), want) {
			t.Errorf("lit %v = %q, %v; want %q", args, out, err, want)
		}
	}
	if out := runCLIInDir(t, dir, "backlog", "--status", "not_started"); !strings.Contains(out, first) {
		t.Errorf("lit backlog --status not_started = %q; want it to list %s", out, first)
	}
	if out := runCLIInDir(t, dir, "backlog", "--status", "todo"); !strings.Contains(out, first) {
		t.Errorf("lit backlog --status todo = %q; want it to list %s", out, first)
	}
}

// lit config apply of a [statuses] that renames a status carries every ticket
// in the old name onto the new one and prints one line for each under the
// "is in force" line, and lit show then reports the new name; an apply that
// carries nothing prints no such line. Both record how many it carried.
func TestConfigApplyReportsTheTicketsARenameCarried(t *testing.T) {
	t.Parallel()
	isolateEvents(t)
	dir, first, second := statuslineCheckout(t)
	runCLIInDir(t, dir, "start", first, "--by", "agent")
	runCLIInDir(t, dir, "move", first, "--to", "review")

	commitProjectConfig(t, dir, "[sync]\nreceive = false\n")
	if out := runCLIInDir(t, dir, "config", "apply"); strings.Contains(out, " moved ") {
		t.Errorf("an apply that changes no status = %q; want no moved line", out)
	}
	if got := lastEvent(t).Facts["config.settled"]; got != float64(0) {
		t.Errorf("config.settled = %v after an apply that carried nothing, want 0", got)
	}

	commitProjectConfig(t, dir, "[sync]\nreceive = false\n\n[statuses]\nnot_started = [\"open\"]\nactive = [\"plan\", \"impl\", \"qa\", \"merge\"]\nfinished = [\"closed\"]\n\n[statuses.renamed_from]\nqa = [\"review\"]\n")
	out := runCLIInDir(t, dir, "config", "apply")
	inForce, carried, _ := strings.Cut(out, "\n")
	if !strings.Contains(inForce, ".lit/config.toml is in force (") {
		t.Fatalf("config apply = %q; want it to open with the is-in-force line", out)
	}
	if want := "  " + first + " moved review -> qa\n"; carried != want {
		t.Errorf("config apply carried lines = %q, want exactly %q", carried, want)
	}
	if got := lastEvent(t).Facts["config.settled"]; got != float64(1) {
		t.Errorf("config.settled = %v after the rename, want 1", got)
	}
	if show := runCLIInDir(t, dir, "show", first); !strings.Contains(show, "\nstatus: qa\n") {
		t.Errorf("lit show after the rename = %q; want status: qa", show)
	}
	if got := runCLIInDir(t, dir, "show", second, "--field", "status"); got != "open\n" {
		t.Errorf("the open ticket's status after the rename = %q, want open", got)
	}
}
