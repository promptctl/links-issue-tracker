// Package parallel is a parallel map: the same function applied to every
// input of a list, several inputs at once, output i for input i.
package parallel

import (
	"errors"
	"fmt"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
)

// Workers is how many calls a Map runs at once. Its zero value is one, so no
// Workers can hold a bound that runs none. [LAW:types-are-the-program]
type Workers struct{ beyondOne int }

// Cores is a worker for each core the Go scheduler runs goroutines on
// (GOMAXPROCS).
func Cores() Workers { return Workers{beyondOne: runtime.GOMAXPROCS(0) - 1} }

// Count is how many calls run at once.
func (w Workers) Count() int { return w.beyondOne + 1 }

// ErrExited is the Value of a Panic for a call that ended its goroutine
// (runtime.Goexit) instead of returning.
var ErrExited = errors.New("the call ended its goroutine (runtime.Goexit) without returning")

// Panic is one call that did not return: the value it panicked with (or
// ErrExited), and the stack it ended on, which a raise on another goroutine
// would otherwise lose.
type Panic struct {
	Value any
	Stack []byte
}

// Panics is every call of one Map that did not return, in the order they
// ended. Map raises it on its caller's goroutine.
type Panics []Panic

func (ps Panics) Error() string {
	parts := make([]string, len(ps))
	for i, p := range ps {
		parts[i] = fmt.Sprintf("%v\n\n%s", p.Value, p.Stack)
	}
	return fmt.Sprintf("%d call(s) did not return:\n\n%s", len(ps), strings.Join(parts, "\n"))
}

// Map is f of each input, output i for input i, computed by up to w calls at
// once. [LAW:one-source-of-truth] An output's place is its input's index,
// never the moment its call returned. f is infallible: a failure it can have
// belongs in the R it returns.
//
// A call that does not return (it panics, or ends its goroutine) stops every
// call not yet started; once the calls running have ended, Map panics with
// the Panics of every call that did not return on its caller's goroutine,
// where whatever recovers there (an invocation's event) sees them all. No
// output is ever left unwritten without that panic. [LAW:nothing-unseen]
func Map[T, R any](w Workers, in []T, f func(T) R) []R {
	out := make([]R, len(in))
	var next atomic.Int64
	var ended endings
	var wg sync.WaitGroup
	for range min(w.Count(), len(in)) {
		wg.Go(func() {
			for i := int(next.Add(1) - 1); i < len(in) && !ended.any(); i = int(next.Add(1) - 1) {
				out[i] = call(f, in[i], &ended)
			}
		})
	}
	wg.Wait()
	if len(ended.panics) > 0 {
		panic(ended.panics)
	}
	return out
}

// endings is the calls of one Map that did not return.
type endings struct {
	mu     sync.Mutex
	panics Panics
}

func (e *endings) add(p Panic) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.panics = append(e.panics, p)
}

// any is whether a call has ended without returning.
func (e *endings) any() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.panics) > 0
}

// call is f(x). A call that ends without returning is added to ended, with
// what it panicked with, or ErrExited for runtime.Goexit, which recover
// cannot see.
func call[T, R any](f func(T) R, x T, ended *endings) R {
	returned := false
	defer func() {
		if returned {
			return
		}
		ended.add(Panic{Value: endedWith(recover()), Stack: debug.Stack()})
	}()
	r := f(x)
	returned = true
	return r
}

// endedWith is what a call that did not return ended with: what recover returned,
// which is nil only for runtime.Goexit.
func endedWith(recovered any) any {
	if recovered == nil {
		return ErrExited
	}
	return recovered
}
