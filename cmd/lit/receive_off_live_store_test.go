//go:build !windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
// and the shim marks its start and waits for the test to release it before
// running the real git, so the fetch is in flight for exactly as long as the
// overlap needs. [LAW:no-ambient-temporal-coupling] The shim is a /bin/sh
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
	started := filepath.Join(base, "fetch-started")
	release := filepath.Join(base, "fetch-release")
	shim := fmt.Sprintf("#!/bin/sh\nfor a in \"$@\"; do\n  if [ \"$a\" = \"--refmap=\" ]; then\n    touch %s\n    while [ ! -e %s ]; do sleep 0.05; done\n  fi\ndone\nexec %s \"$@\"\n",
		shellQuoted(started), shellQuoted(release), shellQuoted(realGit))
	if err := os.WriteFile(filepath.Join(shimDir, "git"), []byte(shim), 0o755); err != nil {
		t.Fatalf("write git shim: %v", err)
	}
	releaseFetch := func() {
		if err := os.WriteFile(release, nil, 0o644); err != nil {
			t.Errorf("release the gated fetch: %v", err)
		}
	}
	// Deferred, so a test that fails before the release still frees the
	// worker: defers run before the worker-join cleanups, which would
	// otherwise wait out their patience on a gated fetch.
	defer releaseFetch()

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
	if _, err := os.Stat(started); err != nil {
		t.Fatalf("stat fetch marker: %v", err)
	}
	if strings.Contains(receiveLog(t, ws.StorageDir), endLine) {
		t.Fatalf("the receive worker finished before the write did, so the write did not overlap the gated fetch:\n%s", receiveLog(t, ws.StorageDir))
	}
	releaseFetch()

	for deadline := time.Now().Add(60 * time.Second); !strings.Contains(receiveLog(t, ws.StorageDir), endLine); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the receive worker did not finish:\n%s", receiveLog(t, ws.StorageDir))
		}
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
