package workerlock

import (
	"errors"
	"testing"
	"time"
)

// fakeLock grants the exclusive hold once no shared hold is open. Each attempt
// reports itself on attempted after reading holds, so the test changes holds
// only while the join is between attempts.
type fakeLock struct {
	holds      int
	err        error
	releaseErr error
	released   int
	attempted  chan struct{}
}

func newFakeLock(holds int) *fakeLock {
	return &fakeLock{holds: holds, attempted: make(chan struct{})}
}

func (l *fakeLock) TryExclusive() (func() error, bool, error) {
	held, err := l.holds > 0, l.err
	l.attempted <- struct{}{}
	if err != nil {
		return nil, false, err
	}
	if held {
		return nil, false, nil
	}
	return func() error { l.released++; return l.releaseErr }, true, nil
}

// startJoin runs join over l and channels the test drives.
func startJoin(l *fakeLock) (retry, deadline chan time.Time, done chan error) {
	retry, deadline, done = make(chan time.Time), make(chan time.Time), make(chan error, 1)
	go func() { done <- join(l, retry, deadline) }()
	return retry, deadline, done
}

// fire sends on ch, which the join must be waiting on: a join that returned,
// or that tried again unprompted, fails the test at this step.
func fire(t *testing.T, ch chan time.Time, l *fakeLock, done chan error, what string) {
	t.Helper()
	select {
	case ch <- time.Time{}:
	case err := <-done:
		t.Fatalf("join returned %v before %s, with %d holds open", err, what, l.holds)
	case <-l.attempted:
		t.Fatalf("join tried again before %s", what)
	}
}

func TestJoinReturnsOnceTheLastHoldIsReleased(t *testing.T) {
	t.Parallel()
	l := newFakeLock(2)
	retry, _, done := startJoin(l)

	<-l.attempted // both holds open
	l.holds = 1
	fire(t, retry, l, done, "the second retry")
	<-l.attempted // one hold still open
	l.holds = 0
	fire(t, retry, l, done, "the third retry")
	<-l.attempted

	if err := <-done; err != nil {
		t.Fatalf("join() with every hold released = %v; want nil", err)
	}
	if l.released != 1 {
		t.Fatalf("join released the exclusive hold %d times; want 1", l.released)
	}
}

func TestJoinRefusesOnceItsPatienceRunsOut(t *testing.T) {
	t.Parallel()
	l := newFakeLock(1)
	retry, deadline, done := startJoin(l)

	<-l.attempted
	fire(t, retry, l, done, "a retry inside its patience")
	<-l.attempted
	fire(t, deadline, l, done, "its deadline")

	select {
	case err := <-done:
		if !errors.Is(err, errStillHeld) {
			t.Fatalf("join() past its deadline with a hold open = %v; want errStillHeld", err)
		}
	case <-l.attempted:
		t.Fatalf("join tried again after its deadline")
	}
}

func TestJoinReturnsTheLocksFailures(t *testing.T) {
	t.Parallel()
	t.Run("an attempt that fails", func(t *testing.T) {
		t.Parallel()
		l := newFakeLock(1)
		l.err = errors.New("lock unreadable")
		_, _, done := startJoin(l)
		<-l.attempted
		if err := <-done; !errors.Is(err, l.err) {
			t.Fatalf("join() = %v; want the attempt's error %v", err, l.err)
		}
	})
	t.Run("a release that fails", func(t *testing.T) {
		t.Parallel()
		l := newFakeLock(0)
		l.releaseErr = errors.New("unlock failed")
		_, _, done := startJoin(l)
		<-l.attempted
		if err := <-done; !errors.Is(err, l.releaseErr) {
			t.Fatalf("join() = %v; want the release's error %v", err, l.releaseErr)
		}
	})
}
