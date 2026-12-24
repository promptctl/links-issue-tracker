package workflows

import (
	"fmt"
	"github.com/promptctl/links-issue-tracker/internal/config"
	"path/filepath"
	"strings"
)

// RegistrationLine is the shell line that, sourced, adds dir to the end of
// LIT_WORKFLOW_PATH, leaving every directory already listed where it is.
// Claude Code sources each line a SessionStart hook writes to CLAUDE_ENV_FILE
// before every Bash command of that session, so the line expands then, against
// whatever earlier lines put in the variable. Appending keeps the order fixed
// when a hook registers again on resume: Load keeps a repeated entry at its
// first position.
func RegistrationLine(dir string) (string, error) {
	if problem := WorkflowRootProblem(dir); problem != "" {
		return "", fmt.Errorf("cannot register %s as a workflow directory: %s", dir, problem)
	}
	separator := string(filepath.ListSeparator)
	return fmt.Sprintf(`export %[1]s="${%[1]s:+$%[1]s%[2]s}"%[3]s`, config.WorkflowPathEnv, separator, shellQuote(dir)), nil
}

// shellQuote single-quotes s for a POSIX shell, so no character in a
// directory name is read as syntax.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
