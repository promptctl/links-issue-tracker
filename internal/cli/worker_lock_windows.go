//go:build windows

package cli

// keepWorkerHoldFromChildren has nothing to keep: a Windows worker holds no
// lock (workerlock.HoldShared).
func keepWorkerHoldFromChildren() {}
