//go:build !windows

package main

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/workerlock/workerlocktest"
	"github.com/promptctl/links-issue-tracker/internal/workspace"
)

// workerJoinPatience bounds the join. A worker still running at cleanup can
// have a whole designed life ahead of it — waiting out its parent, then a
// mirror, then a deadline-bounded push or receive — each slow on a loaded CI
// machine under -race. Generous headroom costs nothing when healthy, because
// the wait ends the instant the last worker is gone.
const workerJoinPatience = 2 * time.Minute

// joinDetachedWorkers makes t's TempDir sweep wait for every detached worker a
// lit run in dir spawns. runLit calls it for every lit run, so no test that
// runs lit can forget it. A detached worker outlives the command that spawned
// it and writes under <root>/.git/links while t.TempDir's cleanup removes that
// directory; an entry created between RemoveAll's readdir and its rmdir fails
// the sweep with "directory not empty".
//
// The store is located the way lit locates it, upward from dir; a dir in no
// git repository has no store, so no lit run there spawns a worker.
func joinDetachedWorkers(t *testing.T, dir string) {
	t.Helper()
	loc, err := workspace.Locate(testEnv(), dir)
	if errors.Is(err, workspace.ErrNotGitRepo) {
		return
	}
	if err != nil {
		t.Fatalf("locate the store for %s: %v", dir, err)
	}
	t.Cleanup(func() {
		if err := workersJoined(t, loc.StorageDir); err != nil {
			// Loud, because the sweep that runs next is now known to race a
			// live worker: the RemoveAll error it produces would name the
			// symptom, and this names the cause. [LAW:no-silent-failure]
			t.Errorf("%v\nthe TempDir sweep will race them", err)
		}
	})
}

// workersJoined waits for every detached worker of the store at storageDir to
// end. A worker that outlives workerJoinPatience is reported with the receive
// and mirror logs, where what it was doing is written.
func workersJoined(t *testing.T, storageDir string) error {
	t.Helper()
	if err := workerlocktest.Join(storageDir, workerJoinPatience); err != nil {
		return fmt.Errorf("%w\nreceive log:\n%s\n%s", err, receiveLog(t, storageDir), dumpMirrorLog(storageDir))
	}
	return nil
}
