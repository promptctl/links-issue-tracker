//go:build !windows

package workerlocktest

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"syscall"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/workerlock"
)

// poll is how often the join tries the exclusive hold again.
const poll = 20 * time.Millisecond

// Join waits up to patience until no detached worker spawned for the store at
// storageDir is alive. The exclusive hold is granted only once every copy of
// every shared hold is closed, and a worker's copy closes when the worker
// exits, so the answer is read from the kernel, never from a worker that
// looks finished. A spawner's copy is shared, until it execs, by any child
// something else in the spawner forks while that copy is open
// (workerlock.Hold), so until then the join also waits on that child. A store
// no worker was ever spawned for has no lock and nothing to wait for.
func Join(storageDir string, patience time.Duration) (err error) {
	path := workerlock.Path(storageDir)
	// Read-write, as an exclusive flock emulated over NFS needs, and never
	// created.
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("join detached workers: %w", err)
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	retry := time.NewTicker(poll)
	defer retry.Stop()
	switch verdict := join(probe{file}, retry.C, time.After(patience)); {
	case errors.Is(verdict, errStillHeld):
		return fmt.Errorf("%w after %s: %s", verdict, patience, path)
	case verdict != nil:
		return fmt.Errorf("join detached workers: %w", verdict)
	}
	return nil
}

// probe makes one non-blocking attempt at the exclusive hold on the open
// lock file.
type probe struct{ file *os.File }

func (p probe) TryExclusive() (bool, error) {
	fd := int(p.file.Fd())
	switch err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); {
	case errors.Is(err, syscall.EWOULDBLOCK):
		return false, nil
	case err != nil:
		return false, &fs.PathError{Op: "flock", Path: p.file.Name(), Err: err}
	}
	// An unlock frees the hold for every copy of the file, a forked child's
	// included; a close would leave it with any child still sharing the file.
	if err := syscall.Flock(fd, syscall.LOCK_UN); err != nil {
		return false, &fs.PathError{Op: "unlock", Path: p.file.Name(), Err: err}
	}
	return true, nil
}
