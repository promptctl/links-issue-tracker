//go:build !windows

package workerlocktest

import (
	"errors"
	"io/fs"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/workerlock"
)

// withoutForks keeps this binary from forking until the test ends. A child
// forked while a test's hold is open shares the hold until the child execs,
// so it would keep the lock held after the test closed its copy.
// syscall.ForkLock is the runtime's lock ordering descriptor creation against
// fork: while its read side is held no fork can start, and a child forked
// before shares no hold opened after. [LAW:no-ambient-temporal-coupling]
func withoutForks(t *testing.T) {
	syscall.ForkLock.RLock()
	t.Cleanup(syscall.ForkLock.RUnlock)
}

// TestJoinWaitsForEverySharedHold pins the real lock the join reads: each
// spawn's shared hold keeps the join refusing, and the refusal names the lock
// and the patience, until the last is closed.
func TestJoinWaitsForEverySharedHold(t *testing.T) {
	t.Parallel()
	withoutForks(t)
	storageDir := t.TempDir()
	var holds []workerlock.Hold
	for range 2 {
		hold, err := workerlock.HoldShared(storageDir)
		if err != nil {
			t.Fatalf("HoldShared() = %v", err)
		}
		holds = append(holds, hold)
	}

	for open, hold := range holds {
		err := Join(storageDir, 0)
		if !errors.Is(err, errStillHeld) || !strings.Contains(err.Error(), workerlock.Path(storageDir)) || !strings.Contains(err.Error(), "after 0s") {
			t.Fatalf("Join() with %d shared holds open = %v; want errStillHeld naming %s and 0s", len(holds)-open, err, workerlock.Path(storageDir))
		}
		if err := hold.Close(); err != nil {
			t.Fatalf("release a shared hold: %v", err)
		}
	}

	if err := Join(storageDir, 0); err != nil {
		t.Fatalf("Join() with every shared hold released = %v; want nil", err)
	}
}

// TestAGrantedAttemptLeavesTheLockFreeWhileACopyOfItsFileIsOpen pins that an
// attempt releases what it was granted for every copy of the join's file. A
// child forked while the join's file is open holds such a copy until it
// execs; a dup is one in this process.
func TestAGrantedAttemptLeavesTheLockFreeWhileACopyOfItsFileIsOpen(t *testing.T) {
	t.Parallel()
	withoutForks(t)
	storageDir := t.TempDir()
	hold, err := workerlock.HoldShared(storageDir)
	if err != nil {
		t.Fatalf("HoldShared() = %v", err)
	}
	if err := hold.Close(); err != nil {
		t.Fatalf("release the shared hold: %v", err)
	}
	file, err := os.Open(workerlock.Path(storageDir))
	if err != nil {
		t.Fatalf("open the lock: %v", err)
	}
	t.Cleanup(func() { _ = file.Close() })
	copyFD, err := syscall.Dup(int(file.Fd()))
	if err != nil {
		t.Fatalf("dup the lock's file: %v", err)
	}
	t.Cleanup(func() { _ = syscall.Close(copyFD) })

	if granted, err := (probe{file}).TryExclusive(); err != nil || !granted {
		t.Fatalf("TryExclusive() with no hold open = granted %v, err %v; want granted", granted, err)
	}
	if err := Join(storageDir, 0); err != nil {
		t.Fatalf("Join() after a granted attempt whose file has another copy open = %v; want nil", err)
	}
}

// TestJoinOfAStoreNoWorkerWasSpawnedForReturnsWithoutMakingALock pins that a
// store with no worker lock answers at once, and is left without one.
func TestJoinOfAStoreNoWorkerWasSpawnedForReturnsWithoutMakingALock(t *testing.T) {
	t.Parallel()
	storageDir := t.TempDir()
	if err := Join(storageDir, 0); err != nil {
		t.Fatalf("Join(store with no lock) = %v; want nil", err)
	}
	if _, err := os.Stat(workerlock.Path(storageDir)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Stat(lock) after joining a store with none = %v; want it still absent", err)
	}
}
