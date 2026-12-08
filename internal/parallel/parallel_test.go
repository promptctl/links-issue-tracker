package parallel

import (
	"bytes"
	"errors"
	"runtime"
	"slices"
	"testing"
	"testing/synctest"
)

// gated is a call per input that holds until the test releases that input,
// and the record of which inputs are under way: running carries one token per
// call between its start and its return.
type gated struct {
	release []chan struct{}
	running chan int
}

func newGated(n int) gated {
	g := gated{release: make([]chan struct{}, n), running: make(chan int, n)}
	for i := range g.release {
		g.release[i] = make(chan struct{})
	}
	return g
}

func (g gated) call(i int) int {
	g.running <- i
	<-g.release[i]
	<-g.running
	return i * 10
}

func inputs(n int) []int {
	in := make([]int, n)
	for i := range in {
		in[i] = i
	}
	return in
}

// TestMapRunsUpToItsWorkersAtOnceAndKeepsInputOrder holds every call until the
// test releases it. Three workers over five inputs have three calls under way
// at once, and the outputs come back in input order though the calls return in
// the reverse of it.
func TestMapRunsUpToItsWorkersAtOnceAndKeepsInputOrder(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const workers = 3
		g := newGated(5)
		done := make(chan []int, 1)
		go func() { done <- Map(Workers{beyondOne: workers - 1}, inputs(5), g.call) }()
		synctest.Wait()
		if len(g.running) != workers {
			t.Fatalf("%d calls under way before any returned, want %d", len(g.running), workers)
		}
		for i := len(g.release) - 1; i >= 0; i-- {
			close(g.release[i])
			synctest.Wait()
			if len(g.running) > workers {
				t.Fatalf("%d calls under way, want at most %d", len(g.running), workers)
			}
		}
		if got, want := <-done, []int{0, 10, 20, 30, 40}; !slices.Equal(got, want) {
			t.Fatalf("Map = %v, want %v, output i for input i", got, want)
		}
	})
}

// TestCoresRunsACallPerCore gives Map one input more than the scheduler has
// cores: every core has a call under way, and the last input waits for one.
func TestCoresRunsACallPerCore(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		cores := runtime.GOMAXPROCS(0)
		g := newGated(cores + 1)
		done := make(chan []int, 1)
		go func() { done <- Map(Cores(), inputs(cores+1), g.call) }()
		synctest.Wait()
		if len(g.running) != cores {
			t.Fatalf("%d calls under way, want one per core (%d)", len(g.running), cores)
		}
		for _, r := range g.release {
			close(r)
		}
		if got := <-done; len(got) != cores+1 {
			t.Fatalf("Map returned %d outputs, want %d", len(got), cores+1)
		}
	})
}

// TestZeroWorkersRunsOneCallAtATime: the zero Workers is a bound of one, never
// of none.
func TestZeroWorkersRunsOneCallAtATime(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		g := newGated(3)
		done := make(chan []int, 1)
		go func() { done <- Map(Workers{}, inputs(3), g.call) }()
		for i := range g.release {
			synctest.Wait()
			if len(g.running) != 1 {
				t.Fatalf("%d calls under way, want 1", len(g.running))
			}
			close(g.release[i])
		}
		if got, want := <-done, []int{0, 10, 20}; !slices.Equal(got, want) {
			t.Fatalf("Map = %v, want %v", got, want)
		}
	})
}

var errExplode = errors.New("explode")

func explode(int) int { panic(errExplode) }

// TestMapRaisesACallsPanicOnItsCaller: with two workers, input 0's call
// panics once input 1's is under way, and input 1's is held. Map waits for
// input 1's call to return, starts none of inputs 2-4, and then panics on its
// caller's goroutine with the value the call panicked with and the stack it
// panicked on.
func TestMapRaisesACallsPanicOnItsCaller(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		g := newGated(5)
		started := make(chan int, 5)
		oneUnderWay := make(chan struct{})
		f := func(i int) int {
			started <- i
			switch i {
			case 0:
				<-oneUnderWay
				return explode(i)
			case 1:
				close(oneUnderWay)
			}
			return g.call(i)
		}
		raised := make(chan any, 1)
		go func() {
			defer func() { raised <- recover() }()
			Map(Workers{beyondOne: 1}, inputs(5), f)
		}()
		synctest.Wait()
		if len(raised) != 0 {
			t.Fatal("Map raised the panic while input 1's call was still under way")
		}
		close(g.release[1])
		recovered := <-raised
		ps, ok := recovered.(Panics)
		if !ok || len(ps) != 1 {
			t.Fatalf("Map's caller recovered %T (%v), want Panics of one call", recovered, recovered)
		}
		p := ps[0]
		if p.Value != errExplode {
			t.Errorf("Panic.Value = %v, want the value the call panicked with", p.Value)
		}
		if !bytes.Contains(p.Stack, []byte("parallel.explode(")) {
			t.Errorf("Panic.Stack is not the stack the call panicked on:\n%s", p.Stack)
		}
		close(started)
		var got []int
		for i := range started {
			got = append(got, i)
		}
		if slices.Sort(got); !slices.Equal(got, []int{0, 1}) {
			t.Errorf("calls started for inputs %v, want only 0 and 1: none starts after a panic", got)
		}
	})
}

// TestMapRaisesEveryCallsPanic: two calls under way at once both panic, and
// the Panics Map raises holds both, never only the first.
func TestMapRaisesEveryCallsPanic(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		underWay := []chan struct{}{make(chan struct{}), make(chan struct{})}
		f := func(i int) int {
			close(underWay[i])
			<-underWay[1-i]
			return explode(i)
		}
		raised := make(chan any, 1)
		go func() {
			defer func() { raised <- recover() }()
			Map(Workers{beyondOne: 1}, inputs(2), f)
		}()
		recovered := <-raised
		ps, ok := recovered.(Panics)
		if !ok || len(ps) != 2 {
			t.Fatalf("Map's caller recovered %T (%v), want Panics of both calls", recovered, recovered)
		}
		for _, p := range ps {
			if p.Value != errExplode {
				t.Errorf("Panic.Value = %v, want %v", p.Value, errExplode)
			}
		}
	})
}

// TestMapRaisesACallThatEndedItsGoroutine: a call that ends its goroutine
// (runtime.Goexit) returns no output, so Map raises it as ErrExited rather
// than return the zero value in its place.
func TestMapRaisesACallThatEndedItsGoroutine(t *testing.T) {
	t.Parallel()
	f := func(i int) int {
		if i == 1 {
			runtime.Goexit()
		}
		return i
	}
	raised := make(chan any, 1)
	go func() {
		defer func() { raised <- recover() }()
		Map(Workers{}, inputs(3), f)
	}()
	recovered := <-raised
	ps, ok := recovered.(Panics)
	if !ok || len(ps) != 1 || ps[0].Value != ErrExited {
		t.Fatalf("Map's caller recovered %T (%v), want Panics of one ErrExited", recovered, recovered)
	}
}
