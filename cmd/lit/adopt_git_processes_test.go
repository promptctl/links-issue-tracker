//go:build !windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/cli"
	"github.com/promptctl/links-issue-tracker/internal/workspace"
)

// Adopting a git remote, a store's first pull of it, starts the same git
// processes, subcommand for subcommand, whether the remote holds a few table
// files or many: only the processes that carry a blob's bytes grow with the
// remote's object count. The adopt clones, reading every table file whole,
// which is where a git blobstore that asks git for each object's size in its
// own process (`cat-file -s`) shows it; the same per-object asking on the
// parts of chunked objects is what slowed a pull of a large remote, whose
// 50 MiB parts are beyond a test. The Dolt fork's Patch 21 (FORKS.md) takes
// sizes from the one tree listing instead.
//
// The count comes from a git shim ahead of the adopting command's PATH, which
// logs each invocation's arguments before running the real git. The shim is a
// /bin/sh script, so the test is POSIX-only.
func TestAdoptingAGitRemoteStartsGitProcessesThatDoNotGrowWithItsObjectCount(t *testing.T) {
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not available")
	}
	t.Parallel()
	few := adoptGitProcessesBesidesBlobBytes(t, realGit, 1)
	many := adoptGitProcessesBesidesBlobBytes(t, realGit, 4)
	if !reflect.DeepEqual(few, many) {
		t.Fatalf("git processes an adopt started, besides the ones carrying blob bytes, by subcommand:\n  remote 1 push deep: %v\n  remote 4 pushes deep: %v", few, many)
	}
	t.Logf("git processes an adopt started, besides the ones carrying blob bytes, by subcommand: %v", many)
}

// adoptGitProcessesBesidesBlobBytes builds a git remote a producer has pushed
// to |pushes| times, each push adding table files, has a consumer adopt it,
// and returns the git processes the consumer's adopt started, by subcommand,
// leaving out `cat-file blob` and `hash-object -w`, the two that carry a
// blob's bytes.
func adoptGitProcessesBesidesBlobBytes(t *testing.T, realGit string, pushes int) map[string]int {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable() = %v", err)
	}
	base := t.TempDir()
	xdgConfigHome := filepath.Join(base, "xdg-config")
	if err := os.Mkdir(xdgConfigHome, 0o755); err != nil {
		t.Fatalf("mkdir xdg config home: %v", err)
	}
	quiet := isolatedEnv(xdgConfigHome, "1")
	mustLit := func(dir string, env map[string]string, args ...string) string {
		t.Helper()
		out, err := runLit(t, dir, self, env, args...)
		if err != nil {
			t.Fatalf("lit %s in %s: %v\n%s", strings.Join(args, " "), filepath.Base(dir), err, out)
		}
		return out
	}

	runGit(t, base, "init", "--bare", "remote.git")
	remote := filepath.Join(base, "remote.git")
	producer := filepath.Join(base, "alpha")
	runGit(t, base, "clone", remote, "alpha")
	runGit(t, producer, "config", "user.email", "a@a.co")
	runGit(t, producer, "config", "user.name", "alpha")
	if err := os.WriteFile(filepath.Join(producer, "readme.md"), []byte("seed\n"), 0o644); err != nil {
		t.Fatalf("write seed file: %v", err)
	}
	runGit(t, producer, "add", "-A")
	runGit(t, producer, "commit", "-m", "seed")
	runGit(t, producer, "push", "origin", "HEAD")
	mustLit(producer, quiet, "init", "--skip-hooks")
	epic := newEpicViaLit(t, producer, self, quiet, "shared-epic")
	last := ""
	for i := range pushes {
		last = fmt.Sprintf("pushed-ticket-%d", i)
		mustLit(producer, quiet, "new", "--title", last, "--topic", "demo", "--type", "task", "--parent", epic)
		mustLit(producer, quiet, "sync", "push", "--set-upstream")
	}

	shimDir := filepath.Join(base, "shim")
	if err := os.Mkdir(shimDir, 0o755); err != nil {
		t.Fatalf("mkdir shim dir: %v", err)
	}
	spawns := filepath.Join(base, "spawns.log")
	shim := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %q\nexec %q \"$@\"\n", spawns, realGit)
	if err := os.WriteFile(filepath.Join(shimDir, "git"), []byte(shim), 0o755); err != nil {
		t.Fatalf("write git shim: %v", err)
	}
	adopting := isolatedEnv(xdgConfigHome, "1")
	adopting["PATH"] = shimDir + string(os.PathListSeparator) + os.Getenv("PATH")
	consumer := filepath.Join(base, "bravo")
	runGit(t, base, "clone", remote, "bravo")
	runGit(t, consumer, "config", "user.email", "b@b.co")
	runGit(t, consumer, "config", "user.name", "bravo")
	mustLit(consumer, adopting, "init", "--skip-hooks")
	// A worker the adopt detached runs git through the same shim; the log is
	// complete only once every one of them has ended.
	loc, err := workspace.Locate(testEnv(), consumer)
	if err != nil {
		t.Fatalf("locate the consumer's store: %v", err)
	}
	if err := cli.JoinDetachedWorkers(loc.StorageDir, workerJoinPatience); err != nil {
		t.Fatalf("the adopt's detached workers did not end: %v", err)
	}
	data, err := os.ReadFile(spawns)
	if err != nil {
		t.Fatalf("read the git spawn log: %v", err)
	}

	if backlog := mustLit(consumer, quiet, "backlog"); !strings.Contains(backlog, last) {
		t.Fatalf("the consumer's backlog after the adopt lacks %q, so it adopted no remote history:\n%s", last, backlog)
	}
	return gitProcessesBesidesBlobBytes(t, string(data))
}

// gitProcessesBesidesBlobBytes counts a spawn log's git invocations by
// subcommand: the first argument after git's global options, joined with the
// one after it when that is a flag or the subcommand is `cat-file`, since
// object ids and paths differ between runs and the shape of the call does
// not. `cat-file blob` and `hash-object -w` carry a blob's bytes, one process
// per blob, and are left out.
func gitProcessesBesidesBlobBytes(t *testing.T, log string) map[string]int {
	t.Helper()
	counts := map[string]int{}
	for _, line := range strings.Split(strings.TrimSpace(log), "\n") {
		args := strings.Fields(line)
		for len(args) > 0 && strings.HasPrefix(args[0], "-") {
			if globalOptionTakesNextArg[args[0]] {
				args = args[1:]
			}
			args = args[1:]
		}
		if len(args) == 0 || strings.ContainsRune(args[0], filepath.Separator) {
			t.Fatalf("logged git invocation %q: no subcommand after its global options", line)
		}
		sub := args[0]
		if len(args) > 1 && (strings.HasPrefix(args[1], "-") || sub == "cat-file") {
			sub += " " + args[1]
		}
		if sub == "cat-file blob" || sub == "hash-object -w" {
			continue
		}
		counts[sub]++
	}
	return counts
}

// globalOptionTakesNextArg names git's global options that take their value as
// the next argument (git(1)); the others are single arguments.
var globalOptionTakesNextArg = map[string]bool{
	"-c": true, "-C": true, "--config-env": true,
	"--git-dir": true, "--work-tree": true, "--namespace": true,
}
