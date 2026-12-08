// Package workerlock is the lock every detached worker holds shared for its
// whole life, and the join that waits for every such worker to be gone.
package workerlock

import (
	"errors"
	"time"
)

// lock is the worker lock as the join sees it: one attempt at the exclusive
// hold, which is granted only once no worker holds it shared. Contention is
// a healthy answer, so it travels as ok=false, not as an error.
type lock interface {
	TryExclusive() (release func() error, ok bool, err error)
}

// errStillHeld is the join's refusal: its patience ran out while a worker
// still held the lock.
var errStillHeld = errors.New("detached workers still hold the lock")

// join returns once l grants the exclusive hold, releasing it at once, and
// refuses with errStillHeld once deadline fires first. Between attempts it
// waits for retry. The caller owns time: it hands in the ticks, so the join's
// patience is a value it is given, never a clock it reads.
// [LAW:dataflow-not-control-flow]
func join(l lock, retry, deadline <-chan time.Time) error {
	for {
		release, ok, err := l.TryExclusive()
		if err != nil {
			return err
		}
		if ok {
			return release()
		}
		select {
		case <-deadline:
			return errStillHeld
		case <-retry:
		}
	}
}
