package main

import (
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// lateTimer is a timer whose kill fires a moment too late, as a wall clock's
// can: its stop calls f, once the command has ended and been waited on, so
// the kill reaches nothing. [LAW:no-ambient-temporal-coupling]
func lateTimer(_ time.Duration, f func()) func() bool {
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
// nonzero one a probe declares: the kill came too late to end it.
func TestACommandThatExitsAsItsKillFiresExited(t *testing.T) {
	end, err := runUnderLimit(exec.Command("sh", "-c", "exit 6"), time.Second, lateTimer)
	if err != nil {
		t.Fatalf("runUnderLimit error = %v, want an exit", err)
	}
	if end != (exited{code: 6}) {
		t.Errorf("ending = %#v, want exited 6", end)
	}
}

// A command ended by a SIGKILL its kill did not send is an error, even when
// its kill fires: that kill came after the command was waited on, so it ended
// nothing, and a kill is perfbench's verdict only when perfbench's kill is
// what ended the command.
func TestACommandKilledByAnotherAsItsKillFiresIsAnError(t *testing.T) {
	end, err := runUnderLimit(exec.Command("sh", "-c", "kill -KILL $$"), time.Second, lateTimer)
	if err == nil {
		t.Fatalf("runUnderLimit returned %#v, want an error: its kill reached nothing", end)
	}
	if !strings.Contains(err.Error(), "signal: killed") {
		t.Errorf("error %q does not name the signal that ended the command", err)
	}
}

// A command that dies of its own signal as its kill reaches it, before it is
// waited on, is an error naming that signal: the kill reached a process that
// was already dying, so it ended nothing.
func TestACommandThatCrashesAsItsKillReachesItIsAnError(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	cmd := exec.Command("sh", "-c", "kill -SEGV $$")
	cmd.Stdout = w
	// Once the timer closes the test's write end, the command holds the only
	// one, so the read ends when the command dies, before it is waited on.
	onceDead := func(_ time.Duration, f func()) func() bool {
		w.Close()
		if _, err := io.Copy(io.Discard, r); err != nil {
			t.Errorf("waiting for the command to die: %v", err)
		}
		f()
		return func() bool { return false }
	}
	end, err := runUnderLimit(cmd, time.Second, onceDead)
	if err == nil {
		t.Fatalf("runUnderLimit returned %#v, want an error: a crash is not a kill", end)
	}
	if !strings.Contains(err.Error(), "segmentation fault") {
		t.Errorf("error %q does not name the signal that ended the command", err)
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
