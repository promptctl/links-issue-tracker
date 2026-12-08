//go:build !windows

package workerlock

import (
	"errors"
	"io/fs"
	"os"
	"strings"
	"testing"
	"time"
)

// These tests hold a real flock, and a child forked while one is open shares
// it until the child execs. This package's tests fork nothing, so no hold
// here outlives the test that closes it.

// TestTheExclusiveHoldWaitsForEveryWorkersSharedHold pins the real lock the
// join reads: each spawn's shared hold blocks the exclusive one, and closing
// the last frees it.
func TestTheExclusiveHoldWaitsForEveryWorkersSharedHold(t *testing.T) {
	t.Parallel()
	storageDir := t.TempDir()
	lock := fileLock{path: pathOf(storageDir)}
	var holds []*os.File
	for range 2 {
		hold, err := HoldShared(storageDir)
		if err != nil {
			t.Fatalf("HoldShared() = %v", err)
		}
		holds = append(holds, hold...)
	}

	for _, hold := range holds {
		if _, ok, err := lock.TryExclusive(); err != nil || ok {
			t.Fatalf("TryExclusive() with %d shared holds open = ok %v, err %v; want refused", len(holds), ok, err)
		}
		if err := hold.Close(); err != nil {
			t.Fatalf("release a shared hold: %v", err)
		}
	}

	release, ok, err := lock.TryExclusive()
	if err != nil || !ok {
		t.Fatalf("TryExclusive() with every shared hold released = ok %v, err %v; want granted", ok, err)
	}
	if err := release(); err != nil {
		t.Fatalf("release the exclusive hold: %v", err)
	}
}

// TestJoinOfAStoreNoWorkerWasSpawnedForReturnsWithoutMakingALock pins that a
// store with no worker lock answers at once, and is left without one.
func TestJoinOfAStoreNoWorkerWasSpawnedForReturnsWithoutMakingALock(t *testing.T) {
	t.Parallel()
	storageDir := t.TempDir()
	if err := Join(storageDir, time.Minute); err != nil {
		t.Fatalf("Join(store with no lock) = %v; want nil", err)
	}
	if _, err := os.Stat(pathOf(storageDir)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Stat(lock) after joining a store with none = %v; want it still absent", err)
	}
}

// TestJoinPastItsPatienceNamesTheLockStillHeld pins the refusal a caller
// reports: it names the lock a worker still holds and the patience spent.
func TestJoinPastItsPatienceNamesTheLockStillHeld(t *testing.T) {
	t.Parallel()
	storageDir := t.TempDir()
	holds, err := HoldShared(storageDir)
	if err != nil {
		t.Fatalf("HoldShared() = %v", err)
	}
	t.Cleanup(func() {
		if err := holds[0].Close(); err != nil {
			t.Errorf("release the shared hold: %v", err)
		}
	})

	patience := 100 * time.Millisecond
	err = Join(storageDir, patience)
	if err == nil || !strings.Contains(err.Error(), pathOf(storageDir)) || !strings.Contains(err.Error(), patience.String()) {
		t.Fatalf("Join() with a hold open = %v; want an error naming %s and %s", err, pathOf(storageDir), patience)
	}
}
