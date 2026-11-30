package main

import (
	"os/exec"
	"strings"
	"testing"
	"time"
)

// endTimer is a timer whose kill fires as the run ends, whenever that is: its
// stop calls f and reports that f fired. Under it a run counts as killed
// exactly when it ends on a signal, at a moment the fake chooses rather than
// one a loaded machine reaches. armed is every d armed on it, in order.
// [LAW:no-ambient-temporal-coupling]
type endTimer struct{ armed []time.Duration }

func (e *endTimer) arm(d time.Duration, f func()) func() bool {
	e.armed = append(e.armed, d)
	return func() bool {
		f()
		return false
	}
}

// neverTimer is a timer whose kill never fires.
func neverTimer(time.Duration, func()) func() bool { return func() bool { return true } }

// The wall clock kills: a command still going at its limit ends as a kill at
// that limit, and not before it. A kill armed at the limit cannot land early,
// so the lower bound holds however loaded the machine.
func TestACommandStillRunningAtItsLimitIsKilledThere(t *testing.T) {
	limit := 150 * time.Millisecond
	start := time.Now()
	end, err := runUnderLimit(exec.Command("sleep", "30"), limit, wallTimer)
	took := time.Since(start)
	if err != nil {
		t.Fatalf("runUnderLimit error = %v, want a kill", err)
	}
	if end != (killedAt{limit: limit}) {
		t.Errorf("ending = %#v, want killed at %s", end, limit)
	}
	if took < limit {
		t.Errorf("the command was killed %s in, before its limit %s", took, limit)
	}
}

// A kill that fires the moment it is armed still lands on the command: the
// kill is armed only once the command has started, so whatever the timer,
// there is a process for it to kill.
func TestAKillThatFiresAtOnceLandsOnTheStartedCommand(t *testing.T) {
	atOnce := func(d time.Duration, f func()) func() bool {
		f()
		return func() bool { return false }
	}
	end, err := runUnderLimit(exec.Command("sleep", "30"), time.Second, atOnce)
	if err != nil {
		t.Fatalf("runUnderLimit error = %v, want a kill", err)
	}
	if end != (killedAt{limit: time.Second}) {
		t.Errorf("ending = %#v, want killed at %s", end, time.Second)
	}
}

// A command that exits as its kill fires exited, with its own code, even a
// nonzero one a probe declares: a kill counts only when the process ended on
// its signal.
func TestACommandThatExitsAsItsKillFiresExited(t *testing.T) {
	var asItEnds endTimer
	end, err := runUnderLimit(exec.Command("sh", "-c", "exit 6"), time.Second, asItEnds.arm)
	if err != nil {
		t.Fatalf("runUnderLimit error = %v, want an exit", err)
	}
	if end != (exited{code: 6}) {
		t.Errorf("ending = %#v, want exited 6", end)
	}
}

// A command ended by a signal its kill did not send, a crash, is neither an
// exit nor a kill: it is an error naming the signal.
func TestACommandEndedByASignalItsKillDidNotSendIsAnError(t *testing.T) {
	end, err := runUnderLimit(exec.Command("sh", "-c", "kill -SEGV $$"), time.Second, neverTimer)
	if err == nil {
		t.Fatalf("runUnderLimit returned %#v, want an error: a crash is not an ending", end)
	}
	if !strings.Contains(err.Error(), "segmentation fault") {
		t.Errorf("error %q does not name the signal that ended the command", err)
	}
}

// A command that cannot start is an error, never an ending.
func TestACommandThatCannotStartIsAnError(t *testing.T) {
	end, err := runUnderLimit(exec.Command("/nonexistent/perfbench-absent"), time.Second, wallTimer)
	if err == nil || !strings.Contains(err.Error(), "could not start") {
		t.Fatalf("runUnderLimit = (%#v, %v), want a could-not-start error", end, err)
	}
}
