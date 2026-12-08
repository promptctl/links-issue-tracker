package cli

import (
	"context"
	"sync"
	"testing"
	"time"
)

// cuedDeadline is a push-deadline timer whose deadline expires when the test
// says so (expire), never after any duration: the timer a test whose subject
// is the push deadline hands its mirror, so the deadline expires at the step
// the test chose however fast or slow the steps before it ran. A mirror cycle
// starts its push deadline once; a second start fails the test.
type cuedDeadline struct {
	t testing.TB
	// spentAtStart expires each deadline as it starts, before any step it
	// bounds can run.
	spentAtStart bool
	starts       chan cuedStart
}

// cuedStart is one start of the deadline: the figure the run asked for, and
// its expiry.
type cuedStart struct {
	d      time.Duration
	expire func()
}

// deadlineOnCue is a timer whose deadline expires when the test calls the
// start's expire.
func deadlineOnCue(t testing.TB) *cuedDeadline {
	return &cuedDeadline{t: t, starts: make(chan cuedStart, 1)}
}

// deadlineSpentAtStart is a timer whose deadline has expired by the time it
// is started.
func deadlineSpentAtStart(t testing.TB) *cuedDeadline {
	return &cuedDeadline{t: t, spentAtStart: true, starts: make(chan cuedStart, 1)}
}

func (c *cuedDeadline) Start(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	ctx := newCuedContext(parent)
	if c.spentAtStart {
		ctx.end(context.DeadlineExceeded)
	}
	select {
	case c.starts <- cuedStart{d: d, expire: func() { ctx.end(context.DeadlineExceeded) }}:
	default:
		c.t.Errorf("the push deadline started twice")
		ctx.end(context.DeadlineExceeded)
	}
	return ctx, func() { ctx.end(context.Canceled) }
}

// started is the deadline's one start, which the run must have made by now.
func (c *cuedDeadline) started(t *testing.T) cuedStart {
	t.Helper()
	select {
	case s := <-c.starts:
		return s
	default:
		t.Fatalf("the run reached this step with no push deadline started")
		return cuedStart{}
	}
}

// cuedContext is a context whose end is called, not timed: it ends with
// context.DeadlineExceeded when its deadline is expired, with
// context.Canceled when it is cancelled, and with its parent's error when
// the parent ends first. It names no deadline (Deadline reports none), so
// nothing it bounds can derive a wall-clock timeout from it.
type cuedContext struct {
	parent context.Context
	done   chan struct{}
	once   sync.Once
	mu     sync.Mutex
	err    error
	stop   func() bool
}

func newCuedContext(parent context.Context) *cuedContext {
	c := &cuedContext{parent: parent, done: make(chan struct{})}
	c.stop = context.AfterFunc(parent, func() { c.end(parent.Err()) })
	return c
}

// end ends the context with err, if nothing has ended it yet.
func (c *cuedContext) end(err error) {
	c.once.Do(func() {
		c.stop()
		c.mu.Lock()
		c.err = err
		c.mu.Unlock()
		close(c.done)
	})
}

func (c *cuedContext) Deadline() (time.Time, bool) { return time.Time{}, false }
func (c *cuedContext) Done() <-chan struct{}       { return c.done }
func (c *cuedContext) Value(key any) any           { return c.parent.Value(key) }

func (c *cuedContext) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}
