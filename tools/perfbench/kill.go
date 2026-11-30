package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

// timer arms a kill: it calls f once d has passed, and stop cancels a call
// that has not happened yet. Every real kill is counted on wallTimer; a test
// hands a probe one on which d passes at the moment the test chooses, rather
// than whenever a loaded machine gets there. [LAW:no-ambient-temporal-coupling]
type timer func(d time.Duration, f func()) (stop func())

// wallTimer is the timer every real kill is counted on.
func wallTimer(d time.Duration, f func()) func() {
	t := time.AfterFunc(d, f)
	return func() { t.Stop() }
}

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
// so the verdict rests on two facts this function holds: its kill reached the
// process before the wait collected it, and the process ended on SIGKILL. A
// kill that comes after the wait reaches nothing, and a process that ended on
// another signal was ended by that signal, so neither is a kill. A command
// that exits as its kill fires exited. Every other end is an error rather
// than an ending: the command could not start, waiting on it failed, the kill
// could not be sent, or a signal the kill did not send ended it.
// [LAW:no-silent-failure]
func runUnderLimit(cmd *exec.Cmd, limit time.Duration, arm timer) (ending, error) {
	cmd.WaitDelay = killGrace
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("could not start: %w", err)
	}
	// The kill and the end of the wait race for once: a kill that claims it
	// first is sent, and one that comes after is not. Do returns only once the
	// call that claimed it has, so sent and kill are settled past the second
	// Do whatever the timer does.
	var once sync.Once
	var sent bool
	var kill error
	stop := arm(limit, func() { once.Do(func() { sent, kill = true, cmd.Process.Kill() }) })
	waited := cmd.Wait()
	stop()
	once.Do(func() {})
	var exit *exec.ExitError
	if waited != nil && !errors.As(waited, &exit) {
		return nil, fmt.Errorf("waiting on it: %w", waited)
	}
	// Kill returns nil when it reached the process, and os.ErrProcessDone
	// when the wait had collected it first.
	if kill != nil && !errors.Is(kill, os.ErrProcessDone) {
		return nil, fmt.Errorf("not killed at its limit %s: %w", limit, kill)
	}
	state := cmd.ProcessState
	switch {
	case state.Exited():
		return exited{code: state.ExitCode()}, nil
	case sent && kill == nil && state.Sys().(syscall.WaitStatus).Signal() == syscall.SIGKILL:
		return killedAt{limit: limit}, nil
	default:
		return nil, fmt.Errorf("ended on a signal its kill did not send (%s)", state)
	}
}
