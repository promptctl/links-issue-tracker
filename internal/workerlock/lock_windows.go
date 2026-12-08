//go:build windows

package workerlock

import "os"

// HoldShared is the Windows peer of the POSIX worker hold. os/exec cannot pass
// an extra file to a child on Windows, so a Windows worker holds nothing, and
// Join is not built here: no Windows caller can ask a question this build
// cannot answer. lit has no Windows build today (see internal/cli's
// detach_windows.go).
func HoldShared(string) ([]*os.File, error) { return nil, nil }
