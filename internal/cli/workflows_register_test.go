package cli

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/config"
	"github.com/promptctl/links-issue-tracker/internal/model"
)

// TestWorkflowsRegisterWorksOutsideAWorkspace runs register where a
// SessionStart hook does: any directory, lit workspace or not. The line it
// writes, sourced as Claude Code sources it, puts the directory on the path,
// and a lit run under that environment loads the directory's definitions.
func TestWorkflowsRegisterWorksOutsideAWorkspace(t *testing.T) {
	t.Parallel()
	notARepo := t.TempDir()
	plugin := t.TempDir()
	if err := os.WriteFile(filepath.Join(plugin, "law-review.md"), []byte("---\nid: law-review\nstates: [review]\n---\nrun the review\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	envFile := filepath.Join(t.TempDir(), "session.sh")
	setRunEnv(t, config.ClaudeEnvFileEnv, envFile)

	output, err := runLit(t, notARepo, "workflows", "register", plugin)
	if err != nil {
		t.Fatalf("Run(workflows register) error = %v", err)
	}
	if output != "" {
		t.Fatalf("workflows register output = %q, want none: a SessionStart hook's stdout lands in the session's context", output)
	}

	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	cmd := exec.Command("bash", "-c", `. "$1" && printf %s "$`+config.WorkflowPathEnv+`"`, "bash", envFile)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
	path, err := cmd.Output()
	if err != nil {
		t.Fatalf("sourcing %s: %v", envFile, err)
	}
	if string(path) != plugin {
		t.Fatalf("%s after sourcing = %q, want %q", config.WorkflowPathEnv, path, plugin)
	}

	setRunEnv(t, config.WorkflowPathEnv, string(path))
	shown, err := runLit(t, tempRepo(t), "workflows", "show", "law-review")
	if err != nil {
		t.Fatalf("Run(workflows show law-review) error = %v", err)
	}
	for _, want := range []string{"source: path", "path: " + filepath.Join(plugin, "law-review.md"), "run the review"} {
		if !strings.Contains(shown, want) {
			t.Fatalf("workflows show output = %q, want %q", shown, want)
		}
	}
}

func TestWorkflowsRegisterRefusesWithoutASessionEnvFile(t *testing.T) {
	t.Parallel()
	_, err := runLit(t, t.TempDir(), "workflows", "register", t.TempDir())
	var validation model.ValidationError
	if !errors.As(err, &validation) || !strings.Contains(err.Error(), config.ClaudeEnvFileEnv) {
		t.Fatalf("Run(workflows register) error = %v, want a validation error naming %s", err, config.ClaudeEnvFileEnv)
	}
}

func TestWorkflowsRegisterRefusesAMissingDirectory(t *testing.T) {
	t.Parallel()
	envFile := filepath.Join(t.TempDir(), "session.sh")
	setRunEnv(t, config.ClaudeEnvFileEnv, envFile)
	_, err := runLit(t, t.TempDir(), "workflows", "register", filepath.Join(t.TempDir(), "gone"))
	var validation model.ValidationError
	if !errors.As(err, &validation) {
		t.Fatalf("Run(workflows register <missing>) error = %v, want a validation error", err)
	}
	if _, statErr := os.Stat(envFile); !os.IsNotExist(statErr) {
		t.Fatalf("env file written on refusal (stat error %v), want it untouched", statErr)
	}
}
