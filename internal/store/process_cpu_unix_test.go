//go:build unix

package store

import (
	"syscall"
	"time"
)

// processCPU is the CPU time this process has spent so far, user and system
// together.
func processCPU() (time.Duration, error) {
	var usage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err != nil {
		return 0, err
	}
	return time.Duration(usage.Utime.Nano() + usage.Stime.Nano()), nil
}
