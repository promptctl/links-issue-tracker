package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"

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
// The content is the blob git stores, its clean form after eol conversion and
// filters. One git answers it: a batch read of HEAD's commit and of rel in it.
func (w WorkTree) Committed(ctx context.Context, env environ.Env, rel string) ([]byte, bool, error) {
	out, err := gitStdoutIn(ctx, env.Without(localRepoEnv...), w.root, strings.NewReader("HEAD^{commit}\nHEAD:"+rel+"\n"),
		"--git-dir", w.gitDir, "--work-tree", w.root, "cat-file", "--batch")
	if err != nil {
		return nil, false, fmt.Errorf("read %s at HEAD in %s: %w", rel, w.root, err)
	}
	objects, err := parseCatFileBatch([]byte(out), 2)
	if err != nil {
		return nil, false, fmt.Errorf("read %s at HEAD in %s: %w", rel, w.root, err)
	}
	head, file := objects[0], objects[1]
	switch {
	case !head.found || !file.found:
		return nil, false, nil
	case file.kind != "blob":
		return nil, false, fmt.Errorf("HEAD in %s holds a %s at %s, not a file", w.root, file.kind, rel)
	}
	return file.content, true, nil
}

// catFileObject is one answer of `git cat-file --batch`: an object it found,
// with its type and content, or one it did not.
type catFileObject struct {
	found   bool
	kind    string
	content []byte
}

// parseCatFileBatch is the n answers `git cat-file --batch` wrote to out, one
// per line of its input: "<oid> <type> <size>", a newline, size bytes and a
// newline for an object it found, "<input> missing" for one it did not. Each
// object's size says where its content ends, so content holding newlines or
// any byte reads whole. [LAW:parse-dont-validate]
func parseCatFileBatch(out []byte, n int) ([]catFileObject, error) {
	objects := make([]catFileObject, 0, n)
	for range n {
		header, rest, ok := bytes.Cut(out, []byte("\n"))
		if !ok {
			return nil, fmt.Errorf("git cat-file wrote %d of %d answers", len(objects), n)
		}
		fields := strings.Fields(string(header))
		if len(fields) >= 2 && fields[len(fields)-1] == "missing" {
			objects, out = append(objects, catFileObject{}), rest
			continue
		}
		if len(fields) != 3 {
			return nil, fmt.Errorf("git cat-file wrote %q, which is no answer", header)
		}
		size, err := strconv.Atoi(fields[2])
		if err != nil || size < 0 || len(rest) < size+1 || rest[size] != '\n' {
			return nil, fmt.Errorf("git cat-file's answer %q is not followed by its content", header)
		}
		objects, out = append(objects, catFileObject{found: true, kind: fields[1], content: rest[:size]}), rest[size+1:]
	}
	return objects, nil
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
