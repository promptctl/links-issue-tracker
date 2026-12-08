//go:build !windows

package workerlock

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// inheritedFD is where a worker finds its hold: os/exec numbers ExtraFiles
// from fd 3, and ExtraFiles hands the hold as the only one.
const inheritedFD = 3

// Hold is a spawner's copy of the shared hold it hands one detached worker.
// An flock belongs to the open file description, so the kernel releases the
// hold only once every copy of it is closed: the worker's at its exit, the
// spawner's at Close, and that of any child something else in the spawner
// forks while the hold is open, at the child's exec.
type Hold struct{ file *os.File }

// HoldShared takes the shared hold for the store at storageDir.
func HoldShared(storageDir string) (Hold, error) {
	file, err := os.OpenFile(Path(storageDir), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return Hold{}, fmt.Errorf("open the detached-worker lock: %w", err)
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_SH); err != nil {
		return Hold{}, errors.Join(fmt.Errorf("hold the detached-worker lock: %w", err), file.Close())
	}
	return Hold{file: file}, nil
}

// ExtraFiles is the files a worker is started with: the hold alone, so the
// worker finds it at inheritedFD.
func (h Hold) ExtraFiles() []*os.File { return []*os.File{h.file} }

// Close releases the spawner's copy. Once the worker is started, the worker's
// copy is what keeps the lock held.
func (h Hold) Close() error { return h.file.Close() }

// KeepFromChildren is the worker's half: it marks the hold it inherited
// close-on-exec, which the dup into inheritedFD cleared, so no process the
// worker starts inherits it and the hold ends with the worker.
func KeepFromChildren() { syscall.CloseOnExec(inheritedFD) }
