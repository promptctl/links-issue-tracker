//go:build windows

package workerlock

import "os"

// Hold is the Windows peer of the POSIX hold, and holds nothing: os/exec
// cannot hand a child an extra file on Windows, so a Windows worker inherits
// no hold.
type Hold struct{}

// HoldShared takes no hold on Windows.
// [LAW:no-silent-failure] exception: Windows has no way to hand a worker a
// hold, so the spawn succeeds holding nothing, and no join is built here to
// read one.
func HoldShared(string) (Hold, error) { return Hold{}, nil }

// ExtraFiles is none: there is no hold to hand.
func (Hold) ExtraFiles() []*os.File { return nil }

// Close has nothing to release.
func (Hold) Close() error { return nil }

// KeepFromChildren has nothing to keep: a Windows worker inherits no hold.
func KeepFromChildren() {}
