//go:build !windows

package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/dolthub/dolt/go/libraries/utils/gitcmd"

	"github.com/promptctl/links-issue-tracker/internal/shellquote"
)

// TestEachCommandAsksGitEachQuestionOnce pins, for the commands an agent runs
// most, the exact git each one starts: one subprocess per question the command
// asks, however many worktrees the repository has and however many parts of the
// command want the same answer. The repository has a linked worktree and a
// remote its branch tracks, so the per-worktree and per-remote questions are all
// live — save the upstream, which no command asks with a single remote, the one
// remote being the only answer it could give. Only the git the command's own process starts is counted — a detached
// receive or mirror worker is its own invocation, with its own event.
//
// Each command's event carries the same count, as git.lit_spawns, so a
// regression is read off the events file rather than reconstructed.
func TestEachCommandAsksGitEachQuestionOnce(t *testing.T) {
	t.Parallel()
	self, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable() = %v", err)
	}
	base := t.TempDir()
	root := filepath.Join(base, "primary")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	xdgConfigHome := filepath.Join(base, "xdg-config")
	stateHome := filepath.Join(base, "xdg-state")
	for _, dir := range []string{xdgConfigHome, stateHome} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	runGit(t, root, "init")
	runGit(t, root, "config", "user.email", "spawns@test.co")
	runGit(t, root, "config", "user.name", "spawns")
	runGit(t, root, "commit", "--allow-empty", "-m", "seed")
	branch := gitCurrentBranch(t, root)
	runGit(t, base, "init", "--bare", "remote.git")
	runGit(t, root, "remote", "add", "origin", filepath.Join(base, "remote.git"))
	runGit(t, root, "push", "-u", "origin", branch)
	runGit(t, root, "worktree", "add", "-b", "linked", filepath.Join(base, "linked"))

	quiet := isolatedEnv(xdgConfigHome, "1")
	if out, err := runLit(t, root, self, quiet, "init", "--skip-hooks"); err != nil {
		t.Fatalf("lit init: %v\noutput:\n%s", err, out)
	}
	epic := newEpicViaLit(t, root, self, quiet, "spawns-epic")
	// `lit next` reports an empty backlog as a failure; a ready task is the
	// ordinary state it routes from.
	if out, err := runLit(t, root, self, quiet, "new", "--type", "task", "--title", "spawns-ready", "--topic", "demo", "--parent", epic); err != nil {
		t.Fatalf("lit new task: %v\noutput:\n%s", err, out)
	}

	spawns, shimmedPath := newGitSpawnLog(t, base)
	measured := isolatedEnv(xdgConfigHome, "0")
	measured["PATH"] = shimmedPath
	measured["XDG_STATE_HOME"] = stateHome

	geometry := []string{"rev-parse", "--show-toplevel", "--git-common-dir", "--git-dir"}
	// The remote-HEAD question is the repository's, not the checkout's: it
	// names the git dir explicitly, as git itself reports it (symlinks
	// resolved, so /tmp's macOS spelling does not leak into the want).
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	gitDir := filepath.Join(resolvedRoot, ".git")
	remoteHead := []string{"--git-dir", gitDir, "--work-tree", gitDir, "symbolic-ref", "--quiet", "refs/remotes/origin/HEAD"}
	// The remote list is the repository's too, asked the same way.
	remoteList := []string{"--git-dir", gitDir, "--work-tree", gitDir, "remote", "-v"}
	worktreeList := []string{"worktree", "list", "--porcelain", "-z"}
	freshness := [][]string{geometry, remoteList, remoteHead, worktreeList}
	// `lit backlog` also asks what HEAD holds at .lit/config.toml, in one
	// batch read, to say how the file stands against the config in force; with
	// no file committed it asks no diff.
	committedConfig := []string{"--git-dir", gitDir, "--work-tree", resolvedRoot, "cat-file", "--batch"}
	// Order matters only for the receive: the first command that wants one
	// asks whether there is a remote to receive from, and the debounce keeps
	// the commands after it from scheduling another.
	for _, tc := range []struct {
		args []string
		want [][]string
	}{
		{[]string{"quickstart"}, [][]string{geometry}},
		{[]string{"workspace"}, [][]string{geometry}},
		{[]string{"ls"}, [][]string{geometry, remoteList}},
		{[]string{"backlog"}, [][]string{geometry, remoteList, remoteHead, committedConfig, worktreeList}},
		{[]string{"next"}, freshness},
		{[]string{"new", "--type", "epic", "--title", "spawns-write", "--topic", "demo"}, [][]string{geometry, remoteList}},
	} {
		spawns.reset(t)
		pid, out := startLit(t, root, self, measured, tc.args...)
		if got := spawns.startedBy(t, pid); !slices.EqualFunc(got, tc.want, slices.Equal) {
			t.Errorf("lit %s started git:\n  %q\nwant:\n  %q\noutput:\n%s", tc.args[0], got, tc.want, out)
		}
		if got := eventGitSpawns(t, stateHome, pid); got != len(tc.want) {
			t.Errorf("lit %s event git.lit_spawns = %d, want %d", tc.args[0], got, len(tc.want))
		}
	}
}

// startLit runs lit to completion and returns its pid, which is the parent
// pid of every git it started itself.
func startLit(t *testing.T, dir, self string, extraEnv map[string]string, args ...string) (int, string) {
	t.Helper()
	joinDetachedWorkers(t, dir)
	cmd := exec.Command(self, args...)
	cmd.Dir = dir
	cmd.Env = litEnv(extraEnv)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		t.Fatalf("lit %s: %v\noutput:\n%s", strings.Join(args, " "), err, out.String())
	}
	return cmd.Process.Pid, out.String()
}

// eventGitSpawns is git.lit_spawns from the event the lit at pid wrote.
func eventGitSpawns(t *testing.T, stateHome string, pid int) int {
	t.Helper()
	file, err := os.Open(filepath.Join(stateHome, "links-issue-tracker", "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 1<<20), 1<<20)
	for scanner.Scan() {
		var ev struct {
			PID    int            `json:"pid"`
			Counts map[string]int `json:"counts"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &ev); err != nil {
			t.Fatalf("decode event: %v", err)
		}
		if ev.PID != pid {
			continue
		}
		count, ok := ev.Counts["git.lit_spawns"]
		if !ok {
			t.Fatalf("the event of pid %d has no git.lit_spawns count: %v", pid, ev.Counts)
		}
		return count
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	t.Fatalf("no event from pid %d", pid)
	return 0
}

// gitSpawnLog records every git a lit run starts through PATH. A /bin/sh git
// ahead of the run's PATH appends one record per start and then runs the real
// git. The shim is a /bin/sh script, so the tests that read it are POSIX-only.
type gitSpawnLog struct{ path string }

// gitSpawn is one logged git: the pid that started it and the arguments its
// starter gave after the `-c core.longpaths=true` that gitcmd, the one
// constructor of every git lit and Dolt start, puts first.
type gitSpawn struct {
	parent int
	args   []string
}

// newGitSpawnLog writes the shim under base and returns the log and the PATH
// that puts the shim ahead of the real git.
func newGitSpawnLog(t *testing.T, base string) (gitSpawnLog, string) {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("find git: %v", err)
	}
	dir := filepath.Join(base, "git-shim")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatalf("mkdir git shim dir: %v", err)
	}
	log := gitSpawnLog{path: filepath.Join(base, "git-spawns.log")}
	// A record is NUL-terminated fields: the parent pid, the argument count,
	// then each argument exactly as git received it. [LAW:parse-dont-validate]
	shim := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\0' \"$PPID\" \"$#\" \"$@\" >> %s\nexec %s \"$@\"\n", shellquote.Quote(log.path), shellquote.Quote(realGit))
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(shim), 0o755); err != nil {
		t.Fatalf("write git shim: %v", err)
	}
	log.reset(t)
	return log, dir + string(os.PathListSeparator) + os.Getenv("PATH")
}

// reset empties the log, so what it holds next is one run's.
func (l gitSpawnLog) reset(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(l.path, nil, 0o644); err != nil {
		t.Fatalf("empty the git spawn log: %v", err)
	}
}

// spawns is every git the log holds, in the order they started.
func (l gitSpawnLog) spawns(t *testing.T) []gitSpawn {
	t.Helper()
	data, err := os.ReadFile(l.path)
	if err != nil {
		t.Fatalf("read the git spawn log: %v", err)
	}
	rest := string(data)
	field := func() string {
		value, after, ok := strings.Cut(rest, "\x00")
		if !ok {
			t.Fatalf("the git spawn log ends inside a record: %q", rest)
		}
		rest = after
		return value
	}
	var spawns []gitSpawn
	for rest != "" {
		parent, perr := strconv.Atoi(field())
		n, nerr := strconv.Atoi(field())
		if perr != nil || nerr != nil {
			t.Fatalf("the git spawn log holds a record with no parent pid or argument count: %v %v", perr, nerr)
		}
		argv := make([]string, n)
		for i := range argv {
			argv[i] = field()
		}
		if len(argv) < 2 || argv[0] != "-c" || argv[1] != gitcmd.LongPaths {
			t.Fatalf("logged git %q did not come through gitcmd, which puts -c %s first", argv, gitcmd.LongPaths)
		}
		spawns = append(spawns, gitSpawn{parent: parent, args: argv[2:]})
	}
	return spawns
}

// startedBy is the arguments, in order, of every git the lit at pid started
// itself.
func (l gitSpawnLog) startedBy(t *testing.T, pid int) [][]string {
	t.Helper()
	var started [][]string
	for _, spawn := range l.spawns(t) {
		if spawn.parent == pid {
			started = append(started, spawn.args)
		}
	}
	return started
}
