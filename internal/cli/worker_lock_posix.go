//go:build !windows

package cli

import "syscall"

// workerHoldFD is where a worker finds its hold (workerlock.HoldShared):
// os/exec numbers ExtraFiles from fd 3, and spawnDetachedWorker passes the
// hold as the only one.
const workerHoldFD = 3

// keepWorkerHoldFromChildren marks the inherited hold close-on-exec, which the
// dup into fd 3 cleared, so no process this worker starts inherits it.
func keepWorkerHoldFromChildren() { syscall.CloseOnExec(workerHoldFD) }
