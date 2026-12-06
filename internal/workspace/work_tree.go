package workspace

import (
	"context"
	"errors"
	"fmt"
	"os/exec"

	"github.com/promptctl/links-issue-tracker/internal/environ"
)

// WorkTree is one checkout as git sees it: its own git directory, whose HEAD
// and index are this checkout's, and its root. A linked worktree's HEAD is
// not the repository's common dir's (Repository's), which is why a question
// about a checkout's committed files is asked here. Each runs as
// `git --git-dir=<own dir> --work-tree=<root>` in the root, without the
// inherited GIT_* repository variables, as Repository's questions run.
// [LAW:single-enforcer]
type WorkTree struct {
	gitDir string
	root   string
}

// WorkTree is this checkout as git sees it. A workspace handed to a worker,
// or opened at a store path, has no checkout git directory, and asking git
// about its files is refused here rather than run on an empty --git-dir.
// [LAW:parse-dont-validate]
func (i Info) WorkTree() (WorkTree, error) {
	if i.PrivateGitDir == "" || i.RootDir == "" {
		return WorkTree{}, fmt.Errorf("the workspace at %s has no checkout git directory to ask about its files", i.StorageDir)
	}
	return WorkTree{gitDir: i.PrivateGitDir, root: i.RootDir}, nil
}

func (w WorkTree) git(ctx context.Context, env environ.Env, args ...string) (string, error) {
	return gitStdout(ctx, env.Without(localRepoEnv...), w.root, append([]string{"--git-dir", w.gitDir, "--work-tree", w.root}, args...)...)
}

// Committed is the content HEAD holds at rel, a path relative to the root,
// and whether HEAD holds it at all: a checkout with no commit yet holds none.
// The content is git's clean form, after its eol conversion and filters.
func (w WorkTree) Committed(ctx context.Context, env environ.Env, rel string) ([]byte, bool, error) {
	if _, err := w.git(ctx, env, "rev-parse", "--verify", "--quiet", "HEAD^{commit}"); exitCode(err) == 1 {
		return nil, false, nil
	} else if err != nil {
		return nil, false, fmt.Errorf("read HEAD in %s: %w", w.root, err)
	}
	listed, err := w.git(ctx, env, "ls-tree", "-z", "--name-only", "HEAD", "--", rel)
	if err != nil {
		return nil, false, fmt.Errorf("look for %s in HEAD: %w", rel, err)
	}
	if listed == "" {
		return nil, false, nil
	}
	content, err := w.git(ctx, env, "cat-file", "blob", "HEAD:"+rel)
	if err != nil {
		return nil, false, fmt.Errorf("read %s at HEAD: %w", rel, err)
	}
	return []byte(content), true, nil
}

// DiffersFromHead reports whether the working file at rel differs from what
// HEAD holds there, as git's own diff answers it, with its eol conversion and
// clean filters: comparing raw bytes would call a file that core.autocrlf
// converts changed forever. A file HEAD does not hold is not compared here;
// Committed says so.
func (w WorkTree) DiffersFromHead(ctx context.Context, env environ.Env, rel string) (bool, error) {
	_, err := w.git(ctx, env, "diff", "--quiet", "HEAD", "--", rel)
	switch exitCode(err) {
	case 0:
		return false, nil
	case 1:
		return true, nil
	}
	return false, fmt.Errorf("compare %s with HEAD: %w", rel, err)
}

// exitCode is git's exit status: 0 for no error, -1 for an error that is no
// exit (git did not run).
func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	return -1
}
