// Package parallel is a parallel map: the same function applied to every
// input of a list, several inputs at once, output i for input i.
package parallel

import (
	"fmt"
	"runtime"
	"runtime/debug"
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

// Panic is a panic one of Map's calls raised, raised again on Map's caller:
// the value it panicked with, and the stack it panicked on, which the raise
// on the caller's goroutine would otherwise lose.
type Panic struct {
	Value any
	Stack []byte
}

func (p Panic) Error() string { return fmt.Sprintf("%v\n\n%s", p.Value, p.Stack) }

// Map is f of each input, output i for input i, computed by up to w calls at
// once. [LAW:one-source-of-truth] An output's place is its input's index,
// never the moment its call returned. f is infallible: a failure it can have
// belongs in the R it returns.
//
// A call that panics stops every call not yet started; once the calls running
// have returned, Map panics with that Panic on its caller's goroutine, where
// whatever recovers there (an invocation's event) sees it. [LAW:nothing-unseen]
func Map[T, R any](w Workers, in []T, f func(T) R) []R {
	out := make([]R, len(in))
	var next atomic.Int64
	var panicked atomic.Pointer[Panic]
	var wg sync.WaitGroup
	for range min(w.Count(), len(in)) {
		wg.Go(func() {
			for i := int(next.Add(1) - 1); i < len(in) && panicked.Load() == nil; i = int(next.Add(1) - 1) {
				out[i] = call(f, in[i], &panicked)
			}
		})
	}
	wg.Wait()
	if p := panicked.Load(); p != nil {
		panic(*p)
	}
	return out
}

// call is f(x), with a panic f raises recorded as the first, unless another
// call's came before it.
func call[T, R any](f func(T) R, x T, panicked *atomic.Pointer[Panic]) R {
	defer func() {
		if v := recover(); v != nil {
			panicked.CompareAndSwap(nil, &Panic{Value: v, Stack: debug.Stack()})
		}
	}()
	return f(x)
}
