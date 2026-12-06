//go:build !windows

package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/shellquote"
	"github.com/promptctl/links-issue-tracker/internal/workspace/workspacetest"
)

// TestReceiveFetchLeavesTheLiveStoreFree pins that the automatic receive's
// fetch runs on a clone, so a write that lands on the live store while the
// fetch is on the network goes straight through rather than waiting out
// the holder wait (deadline.Deadlines.HolderWait) and failing with the
// receive worker named.
//
// The network round trip is held open and observable with a git shim on the
// PATH of the command whose receive is due, which the receive worker it spawns
// inherits: Dolt's blobstore fetch is the one git call that passes `--refmap=`,
// and the shim marks its start, waits for the test to release it, and marks
// its passing before running the real git, so the fetch is in flight for
// exactly as long as the overlap needs and the test sees that it was. [LAW:no-ambient-temporal-coupling] The shim is a /bin/sh
// script, which Windows cannot run, so the test is POSIX-only. The write runs
// with the ordinary PATH while the fetch waits at the gate. The consumer then
// has a local commit the remote lacks while the remote has one it lacks, so the
// receive also exercises the settle's divergence arm: after it, the consumer
// holds both tickets.
func TestReceiveFetchLeavesTheLiveStoreFree(t *testing.T) {
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not available")
	}
	t.Parallel()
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

	remote, producer := seededRemote(t, base)
	mustLit := func(dir string, env map[string]string, args ...string) string {
		t.Helper()
		out, err := runLit(t, dir, self, env, args...)
		if err != nil {
			t.Fatalf("lit %s in %s: %v\n%s", strings.Join(args, " "), filepath.Base(dir), err, out)
		}
		return out
	}
	mustLit(producer, quiet, "init", "--skip-hooks")
	// The epic travels with the first push, so the consumer's init adopts it
	// and the consumer's own leaf below can name it.
	epic := newEpicViaLit(t, producer, self, quiet, "shared-epic")
	mustLit(producer, quiet, "new", "--title", "first-ticket", "--topic", "demo", "--type", "task", "--parent", epic)
	mustLit(producer, quiet, "sync", "push", "--set-upstream")

	consumer := gitClone(t, base, remote, "bravo")
	mustLit(consumer, quiet, "init", "--skip-hooks")

	mustLit(producer, quiet, "new", "--title", "peer-ticket", "--topic", "demo", "--type", "task", "--parent", epic)
	mustLit(producer, quiet, "sync", "push")

	shimDir := filepath.Join(base, "shim")
	if err := os.Mkdir(shimDir, 0o755); err != nil {
		t.Fatalf("mkdir shim dir: %v", err)
	}
	started, passed := filepath.Join(base, "fetch-started"), filepath.Join(base, "fetch-passed")
	// The gate is a lock file this test holds exclusively until it releases
	// the fetch. Every fetch waits for a shared lock on it (passFetchGate),
	// which the kernel grants once the test closes the file or its process
	// ends, so a fetch that reaches the gate at any time, even after the
	// release or a failed test, passes. [LAW:no-ambient-temporal-coupling]
	gate := filepath.Join(base, "fetch-gate")
	held, err := os.OpenFile(gate, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatalf("make the fetch gate: %v", err)
	}
	releaseFetch := sync.OnceValue(held.Close)
	defer releaseFetch()
	if err := syscall.Flock(int(held.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatalf("hold the fetch gate: %v", err)
	}
	shim := fmt.Sprintf("#!/bin/sh\nfor a in \"$@\"; do\n  if [ \"$a\" = \"--refmap=\" ]; then\n    : > %s\n    %s=%s %s || exit\n    : > %s\n  fi\ndone\nexec %s \"$@\"\n",
		shellquote.Quote(started), fetchGateEnvVar, shellquote.Quote(gate), shellquote.Quote(self), shellquote.Quote(passed), shellquote.Quote(realGit))
	if err := os.WriteFile(filepath.Join(shimDir, "git"), []byte(shim), 0o755); err != nil {
		t.Fatalf("write git shim: %v", err)
	}

	receiving := isolatedEnv(xdgConfigHome, "0")
	receiving["PATH"] = shimDir + string(os.PathListSeparator) + os.Getenv("PATH")
	mustLit(consumer, receiving, "backlog")
	ws := workspacetest.Resolved(t, testEnv(), consumer)
	pid := receiveWorkerPID(t, ws)
	endLine := fmt.Sprintf("receive end pid=%d ", pid)

	deadline := time.Now().Add(30 * time.Second)
	for {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if strings.Contains(receiveLog(t, ws.StorageDir), endLine) {
			t.Fatalf("the receive worker ended before its fetch started:\n%s", receiveLog(t, ws.StorageDir))
		}
		if time.Now().After(deadline) {
			t.Fatalf("the receive's fetch never started:\n%s", receiveLog(t, ws.StorageDir))
		}
		time.Sleep(20 * time.Millisecond)
	}

	writeStart := time.Now()
	out, err := runLit(t, consumer, self, quiet, "new", "--title", "local-ticket", "--topic", "demo", "--type", "task", "--parent", epic)
	writeTook := time.Since(writeStart)
	if err != nil {
		t.Fatalf("a write during the receive's fetch failed after %s; the fetch must not hold the live store:\n%s", writeTook, out)
	}
	if _, err := os.Stat(passed); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a fetch passed its gate before the write finished (stat: %v), so the write did not overlap the fetch:\n%s", err, receiveLog(t, ws.StorageDir))
	}
	if err := releaseFetch(); err != nil {
		t.Fatalf("release the fetch gate: %v", err)
	}
	if err := workersJoined(t, ws.StorageDir); err != nil {
		t.Fatalf("the receive worker did not finish once its fetch was released: %v", err)
	}
	if !strings.Contains(receiveLog(t, ws.StorageDir), endLine) {
		t.Fatalf("the receive worker ended without its end line:\n%s", receiveLog(t, ws.StorageDir))
	}
	backlog := mustLit(consumer, quiet, "backlog")
	for _, title := range []string{"first-ticket", "peer-ticket", "local-ticket"} {
		if !strings.Contains(backlog, title) {
			t.Fatalf("consumer backlog after the receive lacks %q:\n%s\nreceive log:\n%s", title, backlog, receiveLog(t, ws.StorageDir))
		}
	}
	if entries, err := os.ReadDir(filepath.Join(consumer, ".git", "links", "receive-clone")); err == nil && len(entries) != 0 {
		t.Fatalf("the receive left %d clone(s) behind under receive-clone", len(entries))
	}
}

// fetchGateEnvVar, set on a child of this test binary, names the fetch gate
// the child waits at before it exits, instead of running lit or the suite.
const fetchGateEnvVar = "LIT_TEST_FETCH_GATE"

// passFetchGate returns once it holds a shared lock on the gate file, which is
// once no test holds the gate's exclusive lock.
func passFetchGate(gate string) error {
	f, err := os.Open(gate)
	if err != nil {
		return err
	}
	defer f.Close()
	return syscall.Flock(int(f.Fd()), syscall.LOCK_SH)
}
