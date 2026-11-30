package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"time"
)

// timer arms a kill: it calls f once d has passed, and stop cancels a call
// that has not started, reporting whether it did, as time.Timer's Stop does.
// Every real kill is counted on wallTimer; a test hands a probe one on which d
// passes at the moment the test chooses, rather than whenever a loaded machine
// gets there. [LAW:no-ambient-temporal-coupling]
type timer func(d time.Duration, f func()) (stop func() bool)

// wallTimer is the timer every real kill is counted on.
func wallTimer(d time.Duration, f func()) func() bool { return time.AfterFunc(d, f).Stop }

// killGrace is how long a killed command's output pipes are waited on before
// they are closed. Without it a descendant that inherited stderr would hold
// the wait open past the kill, and the kill would bound nothing.
const killGrace = 5 * time.Second

// ending is how a command run under its kill limit ended: on its own with an
// exit code, or on the kill. Two cases, so a kill cannot be read as an exit,
// nor an exit as a failure of the run. [LAW:types-are-the-program]
type ending interface{ isEnding() }

// exited is a command that ended on its own, whatever its code.
type exited struct{ code int }

// killedAt is a command still running at its kill limit, ended by the kill.
type killedAt struct{ limit time.Duration }

func (exited) isEnding()   {}
func (killedAt) isEnding() {}

// runUnderLimit runs cmd to its end, killing it if it is still running once
// limit has passed on arm. It is the one place perfbench kills a command, so
// a probe and a generation step are killed, and judged killed, by one rule.
// [LAW:single-enforcer]
//
// The kill is armed once the command has started, so there is always a
// process for it to land on, and is sent here rather than through a context,
// so the verdict rests on two facts this function owns: the kill fired, and
// the process ended on a signal. A command that exits as its kill fires
// exited. Every other end is an error rather than an ending: the command
// could not start, waiting on it failed, the kill did not land, or a signal
// the kill did not send ended it. [LAW:no-silent-failure]
func runUnderLimit(cmd *exec.Cmd, limit time.Duration, arm timer) (ending, error) {
	cmd.WaitDelay = killGrace
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("could not start: %w", err)
	}
	landed := make(chan error, 1)
	stop := arm(limit, func() { landed <- cmd.Process.Kill() })
	err := cmd.Wait()
	fired := !stop()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return nil, fmt.Errorf("waiting on it: %w", err)
	}
	// A kill that fired has its result once Kill returns. Kill fails only on
	// a process that has already exited, which Wait reports; any other
	// failure is a kill that never landed.
	if fired {
		if err := <-landed; err != nil && !errors.Is(err, os.ErrProcessDone) {
			return nil, fmt.Errorf("not killed at its limit %s: %w", limit, err)
		}
	}
	state := cmd.ProcessState
	switch {
	case state.Exited():
		return exited{code: state.ExitCode()}, nil
	case fired:
		return killedAt{limit: limit}, nil
	default:
		return nil, fmt.Errorf("ended on a signal its kill did not send (%s)", state)
	}
}
