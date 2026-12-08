package deadline

import (
	"context"
	"time"
)

// Timer starts a deadline: a context that ends d after Start returns it, or
// when parent ends first, and whose Err once it ends is
// context.DeadlineExceeded unless parent ended it or its cancel was called. A
// run is handed the timer the mirror's push deadline starts on
// (cli.Invocation.PushDeadline), so where that deadline's time comes from is
// decided where the run is composed, not read from the ambient clock by the
// code it bounds. [LAW:no-ambient-temporal-coupling]
// [LAW:effects-at-boundaries]
type Timer interface {
	Start(parent context.Context, d time.Duration) (context.Context, context.CancelFunc)
}

// WallClock is the timer of every process lit runs as: a deadline is d of
// real time, as context.WithTimeout counts it.
type WallClock struct{}

// Start is context.WithTimeout.
func (WallClock) Start(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, d)
}
