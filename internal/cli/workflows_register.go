package cli

import (
	"context"
	"fmt"
	"github.com/promptctl/links-issue-tracker/internal/config"
	"os"

	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/workflows"
	"github.com/promptctl/links-issue-tracker/internal/workspace"
)

const workflowsRegisterUsage = "usage: lit workflows register <dir> (from a Claude Code SessionStart hook)"

// workflowsRegisterLeaf adds a directory of workflow definitions to the
// session's LIT_WORKFLOW_PATH. A plugin's SessionStart hook runs it with its
// own workflows directory, so the plugin's definitions load in exactly the
// sessions the plugin is enabled in, from the plugin's current install, with
// nothing copied anywhere.
//
// Success prints nothing: Claude Code adds a SessionStart hook's stdout to the
// session's context, and a confirmation there would be noise in every session.
// A failure exits non-zero with its reason. [LAW:no-silent-failure]
func workflowsRegisterLeaf() wsLeaf {
	fs := newCobraFlagSet("workflows register")
	return wsLeaf{fs: fs, positionals: 1, usage: workflowsRegisterUsage, work: func(_ context.Context, inv Invocation, _ workspace.Info, positional []string) error {
		if len(positional) != 1 {
			return UsageError{Message: workflowsRegisterUsage}
		}
		return registerWorkflowDir(inv, positional[0])
	}}
}

func registerWorkflowDir(inv Invocation, dir string) error {
	envFile, _ := inv.Env.Lookup(config.ClaudeEnvFileEnv)
	if envFile == "" {
		return model.ValidationError{Message: fmt.Sprintf("%s is not set: lit workflows register runs from a Claude Code SessionStart hook, which sets it. Outside one, set %s yourself", config.ClaudeEnvFileEnv, config.WorkflowPathEnv)}
	}
	line, err := workflows.RegistrationLine(dir)
	if err != nil {
		return model.ValidationError{Message: err.Error()}
	}
	file, err := os.OpenFile(envFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("open %s %s: %w", config.ClaudeEnvFileEnv, envFile, err)
	}
	if _, err := fmt.Fprintln(file, line); err != nil {
		file.Close()
		return fmt.Errorf("write %s %s: %w", config.ClaudeEnvFileEnv, envFile, err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("write %s %s: %w", config.ClaudeEnvFileEnv, envFile, err)
	}
	return nil
}
