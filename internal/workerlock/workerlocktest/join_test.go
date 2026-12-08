package workerlocktest

import (
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

// answer is one attempt's outcome.
type answer struct {
	granted bool
	err     error
}

var held, free = answer{}, answer{granted: true}

// scriptedLock answers the join's attempts from its script, in order.
type scriptedLock struct {
	script   []answer
	attempts int
}

var errScriptSpent = errors.New("the join made an attempt its script has no answer for")

func (l *scriptedLock) TryExclusive() (bool, error) {
	if l.attempts == len(l.script) {
		return false, errScriptSpent
	}
	a := l.script[l.attempts]
	l.attempts++
	return a.granted, a.err
}

// ticks is a channel already holding n ticks; n = 0 is a channel that never
// ticks. It is made inside the test's bubble, so a join waiting on it is
// durably blocked.
func ticks(n int) chan time.Time {
	ch := make(chan time.Time, n)
	for range n {
		ch <- time.Time{}
	}
	return ch
}

// runJoin runs join over l, inside the test's synctest bubble, with every
// tick it will be given already sent, and returns what it returned. Once
// every goroutine in the bubble is blocked, a join still running is waiting
// for a tick it was never given, and fails the test at once.
func runJoin(t *testing.T, l *scriptedLock, retry, deadline chan time.Time) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- join(l, retry, deadline) }()
	synctest.Wait()
	select {
	case err := <-done:
		return err
	default:
		t.Fatalf("join is waiting for a tick it was never given")
		return nil
	}
}

func TestJoinTriesAgainOnEachRetryUntilGranted(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l := &scriptedLock{script: []answer{held, held, free}}
		retry := ticks(2)

		if err := runJoin(t, l, retry, ticks(0)); err != nil {
			t.Fatalf("join() once the third attempt is granted = %v; want nil", err)
		}
		if l.attempts != 3 || len(retry) != 0 {
			t.Fatalf("join made %d attempts and left %d of 2 retries unread; want 3 attempts, each after a retry but the first", l.attempts, len(retry))
		}
	})
}

func TestJoinMakesOneLastAttemptOnceItsPatienceRunsOut(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		last answer
		want error
	}{
		{name: "refused", last: held, want: errStillHeld},
		{name: "granted", last: free, want: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				l := &scriptedLock{script: []answer{held, tc.last}}
				if err := runJoin(t, l, ticks(0), ticks(1)); !errors.Is(err, tc.want) {
					t.Fatalf("join() with the attempt after its deadline %s = %v; want %v", tc.name, err, tc.want)
				}
				if l.attempts != 2 {
					t.Fatalf("join made %d attempts; want 2, the second after its deadline", l.attempts)
				}
			})
		})
	}
}

func TestJoinReturnsAnAttemptsFailure(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		unreadable := errors.New("lock unreadable")
		l := &scriptedLock{script: []answer{held, {err: unreadable}}}
		if err := runJoin(t, l, ticks(1), ticks(0)); !errors.Is(err, unreadable) {
			t.Fatalf("join() = %v; want the attempt's error %v", err, unreadable)
		}
	})
}
