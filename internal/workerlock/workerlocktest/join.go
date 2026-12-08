// Package workerlocktest is the join a test runs before it removes a store's
// directory: it waits until no detached worker spawned for the store is alive.
package workerlocktest

import (
	"errors"
	"time"
)

// lock is the worker lock as the join sees it: one attempt at the exclusive
// hold, which is granted only once no worker holds it shared. A grant is
// released by the attempt that won it. Contention is a healthy answer, so it
// travels as granted=false, not as an error.
type lock interface {
	TryExclusive() (granted bool, err error)
}

// errStillHeld is the join's refusal: the attempt it made once its patience
// was spent was refused.
var errStillHeld = errors.New("detached workers still hold the lock")

// join returns once l grants the exclusive hold. Between attempts it waits
// for retry; once deadline fires it makes one last attempt and refuses with
// errStillHeld if that is refused too, so a refusal reports the lock as it
// stood after the patience was spent, whichever tick a select picks when both
// are ready. [LAW:no-ambient-temporal-coupling] the caller owns time: retry
// and deadline are ticks it hands in, so join reads no clock.
func join(l lock, retry, deadline <-chan time.Time) error {
	for patient := true; ; {
		granted, err := l.TryExclusive()
		if err != nil || granted {
			return err
		}
		if !patient {
			return errStillHeld
		}
		select {
		case <-deadline:
			patient = false
		case <-retry:
		}
	}
}
