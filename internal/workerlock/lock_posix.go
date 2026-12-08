//go:build !windows

package workerlock

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/promptctl/primitives/filelock"
)

// name is the lock under the storage dir that every detached worker holds
// shared for its whole life.
const name = ".links-detached-workers.lock"

const joinPoll = 20 * time.Millisecond

func pathOf(storageDir string) string { return filepath.Join(storageDir, name) }

// HoldShared takes the shared hold a spawner hands to a detached worker as an
// inherited fd. An flock belongs to the open file description, so the kernel
// releases the hold only once every copy of it is closed. The worker's copy
// is its fd 3, which outlives exec and closes when the worker exits (cli's
// keepWorkerHoldFromChildren keeps it from the worker's own children). The
// spawner's copy is close-on-exec, so a child anything else in the spawner
// forks shares it until that child execs.
func HoldShared(storageDir string) ([]*os.File, error) {
	file, err := os.OpenFile(pathOf(storageDir), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open the detached-worker lock: %w", err)
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_SH); err != nil {
		return nil, errors.Join(fmt.Errorf("hold the detached-worker lock: %w", err), file.Close())
	}
	return []*os.File{file}, nil
}

// Join waits up to patience until no detached worker spawned for the store at
// storageDir is alive. The exclusive hold is granted only once every shared
// hold a spawn handed out is released, and a worker's is released only when
// the worker exits, so the answer is read from the kernel, never from a worker
// that looks finished. A store no worker was ever spawned for has no lock and
// nothing to wait for.
func Join(storageDir string, patience time.Duration) error {
	retry := time.NewTicker(joinPoll)
	defer retry.Stop()
	lockPath := pathOf(storageDir)
	err := join(fileLock{path: lockPath}, retry.C, time.After(patience))
	if errors.Is(err, errStillHeld) {
		return fmt.Errorf("detached workers still hold %s after %s", lockPath, patience)
	}
	if err != nil {
		return fmt.Errorf("join detached workers: %w", err)
	}
	return nil
}

type fileLock struct{ path string }

// TryExclusive makes one non-blocking attempt at the exclusive hold. A store
// no worker was ever spawned for has no lock file, so nothing holds it: that
// answers free without creating the file.
func (l fileLock) TryExclusive() (func() error, bool, error) {
	if _, err := os.Stat(l.path); errors.Is(err, fs.ErrNotExist) {
		return func() error { return nil }, true, nil
	} else if err != nil {
		return nil, false, fmt.Errorf("find the detached-worker lock: %w", err)
	}
	// [LAW:dataflow-not-control-flow] the join's deadline bounds the wait, so
	// the context is the honest never-cancels value; one attempt never sleeps.
	return filelock.Acquire(context.Background(), l.path, true, 1, 0)
}
