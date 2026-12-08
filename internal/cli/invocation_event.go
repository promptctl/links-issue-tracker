package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/dolthub/dolt/go/libraries/utils/gitcmd"
	"github.com/dolthub/dolt/go/store/blobstore"
	"github.com/dolthub/dolt/go/store/nbs"
	"github.com/promptctl/links-issue-tracker/internal/config"
	"github.com/promptctl/links-issue-tracker/internal/environ"
	"github.com/promptctl/links-issue-tracker/internal/interrupt"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/store"
	"github.com/promptctl/links-issue-tracker/internal/telemetry"
	"github.com/promptctl/links-issue-tracker/internal/version"
)

// eventsFileName is the per-user file every invocation's event is appended
// to, one JSON line each, under config.StateDir. One file for every checkout
// and every repository: an invocation outside any workspace — `lit version`,
// an unknown command — leaves its event too, and the cwd on each event says
// where it ran.
const eventsFileName = "events.jsonl"

// eventsMaxBytes caps the events file. Rotation keeps one previous
// generation, so the two together hold at most about twice this.
const eventsMaxBytes = 8 * 1024 * 1024

// eventsSink is where recordInvocation writes: the local file.
const eventsSink = "file"

// goPanicExitCode is the exit status the Go runtime gives a process that dies
// of a panic, which is how an invocation that panics ends.
const goPanicExitCode = 2

// beginInvocation opens the event for an invocation starting at now in dir,
// named "lit" until the dispatch reaches a command and names it. An env that
// carries the TRACEPARENT of the process that spawned this one puts the event
// in that trace; one whose TRACEPARENT cannot be read starts a trace of its
// own and says why on the event. [LAW:nothing-unseen]
func beginInvocation(now time.Time, dir WorkingDir, env environ.Env) *telemetry.Recorder {
	// A cwd that cannot be read is recorded as empty: every command that needs
	// the cwd fails on it loudly, and that failure is on this same event.
	cwd, _ := dir.Path()
	var parent telemetry.Parent
	var parentErr error
	if value, ok := env.Lookup(telemetry.TraceparentEnvVar); ok {
		parent, parentErr = telemetry.ParseTraceparent(value)
	}
	recorder := telemetry.BeginUnder(telemetry.Event{
		Event:     "lit",
		Service:   "lit",
		Version:   version.Version,
		Commit:    version.Commit,
		PID:       os.Getpid(),
		Cwd:       cwd,
		StartedAt: now,
	}, parent)
	if parentErr != nil {
		telemetry.Set(telemetry.With(context.Background(), recorder), "trace.parent_error", telemetry.ErrorText(parentErr))
	}
	return recorder
}

// envInTrace is env with this invocation's own trace position as its
// TRACEPARENT, over any it inherited. Every process the invocation starts
// through env, the detached mirror and receive workers and the lit that a hook
// runs under them alike, then joins this invocation's trace under this
// invocation's span. [LAW:single-enforcer]
func envInTrace(env environ.Env, recorder *telemetry.Recorder) environ.Env {
	return env.With(telemetry.TraceparentEnvVar + "=" + recorder.Traceparent())
}

// invocationContext is the context an invocation's dispatch runs under: its
// open event, and the observers that put Dolt's own facts on that event,
// which reach lit only as text through the SQL driver, while the context
// reaches the work Dolt does under it. One puts on the event every git run
// its context ended, Dolt's git included. A second puts there every gc a
// git-remote store's close ran that failed. A third puts there every
// recoverable journal problem a store opened under it reported, such as an
// index a read open passed over to read the whole journal, in place of the
// logrus line on stderr Dolt writes by default. A fourth puts there the store's
// lock waits and LOCK holds: every acquisition that found its lock held, and
// every write engine's hold of Dolt's LOCK with what it told the writers
// behind it. A fifth puts there what a write that stood did to rank keys: each
// respace, and the longest key written, and what reads paid to learn tree order:
// the queries of parent edges they ran and the edges those returned, the
// deepest chain an ancestry built from them held, and every child it placed
// past a second parent or a loop. And what a rank set decided. Each key
// starts empty so an invocation that met none says so, not nothing.
// [LAW:nothing-unseen] [LAW:single-enforcer]
func invocationContext(ctx context.Context, recorder *telemetry.Recorder) context.Context {
	event := telemetry.With(ctx, recorder)
	telemetry.Append(event, "git.cancels")
	telemetry.Append(event, "git.gc_failures")
	telemetry.Append(event, "dolt.journal_warnings")
	telemetry.Append(event, "lock.waits")
	telemetry.Append(event, "lock.holds")
	telemetry.Append(event, "lock.records")
	telemetry.Append(event, "rank.respaces")
	telemetry.Max(event, "rank.longest_key", 0)
	telemetry.Count(event, "rank.ancestry_levels", 0)
	telemetry.Count(event, "rank.ancestry_links", 0)
	telemetry.Max(event, "rank.ancestry_deepest", 0)
	telemetry.Append(event, "rank.ancestry_conflicts")
	telemetry.Append(event, "rank.ancestry_loops")
	ctx = store.WithLockObserver(event, store.LockObserver{
		Waited:   func(wait store.LockWait) { telemetry.Append(event, "lock.waits", lockWaitValue(wait)) },
		Held:     func(hold store.LockHold) { telemetry.Append(event, "lock.holds", lockHoldValue(hold)) },
		Recorded: func(record store.LockRecord) { telemetry.Append(event, "lock.records", lockRecordValue(record)) },
	})
	met := newAncestryMet(event)
	ctx = store.WithRankObserver(ctx, store.RankObserver{
		Wrote:    func(longestKey int) { telemetry.Max(event, "rank.longest_key", longestKey) },
		Respaced: func(respace store.Respace) { telemetry.Append(event, "rank.respaces", rankRespaceValue(respace)) },
		ReadParentEdges: func(links int) {
			telemetry.Add(event, "rank.ancestry_levels", 1)
			telemetry.Add(event, "rank.ancestry_links", links)
		},
		Ancestry: met.record,
		RankSet: func(account store.RankSetAccount) {
			telemetry.Set(event, "rank_set.frame", string(account.Frame))
			telemetry.Set(event, "rank_set.named", account.Named)
			telemetry.Set(event, "rank_set.rewritten", account.Rewritten)
			telemetry.Set(event, "rank_set.touched", account.Touched)
			telemetry.Set(event, "rank_set.minted", account.Minted)
		},
		Restored: func(restore store.RankRestore) { telemetry.Append(event, "rank.restores", rankRestoreValue(restore)) },
	})
	ctx = nbs.WithJournalWarningObserver(ctx, func(warning nbs.JournalWarning) {
		telemetry.Append(event, "dolt.journal_warnings", journalWarningValue(warning))
	})
	ctx = blobstore.WithGCFailureObserver(ctx, func(failure blobstore.GCFailure) {
		telemetry.Append(event, "git.gc_failures", gcFailureValue(failure))
	})
	return gitcmd.WithObserver(ctx, func(cancelled *gitcmd.Cancelled) {
		telemetry.Append(event, "git.cancels", gitCancelValue(cancelled))
	})
}

// ancestryMet puts on event what each ancestry build met. A command can build
// tree order several times over the same damage, so each damaged ticket goes
// on the event once.
type ancestryMet struct {
	event     context.Context
	mu        sync.Mutex
	conflicts map[model.ID]struct{}
	loops     map[model.ID]struct{}
}

func newAncestryMet(event context.Context) *ancestryMet {
	return &ancestryMet{event: event, conflicts: map[model.ID]struct{}{}, loops: map[model.ID]struct{}{}}
}

func (m *ancestryMet) record(shape storage.AncestryShape) {
	telemetry.Max(m.event, "rank.ancestry_deepest", shape.Deepest)
	m.mu.Lock()
	defer m.mu.Unlock()
	var conflicts, loops []any
	for _, conflict := range shape.Conflicts {
		if firstMeeting(m.conflicts, conflict.ChildID) {
			conflicts = append(conflicts, map[string]any{
				"rank.ancestry_conflict.child":   conflict.ChildID.Raw(),
				"rank.ancestry_conflict.parents": slices.Clone(conflict.Parents),
			})
		}
	}
	for _, child := range shape.Loops {
		if firstMeeting(m.loops, child) {
			loops = append(loops, map[string]any{"rank.ancestry_loop.child": child.Raw()})
		}
	}
	// One append a key per build: each append copies what the key holds.
	if len(conflicts) > 0 {
		telemetry.Append(m.event, "rank.ancestry_conflicts", conflicts...)
	}
	if len(loops) > 0 {
		telemetry.Append(m.event, "rank.ancestry_loops", loops...)
	}
}

// firstMeeting marks child seen and says whether it was not already.
func firstMeeting(seen map[model.ID]struct{}, child model.ID) bool {
	if _, ok := seen[child]; ok {
		return false
	}
	seen[child] = struct{}{}
	return true
}

// rankRespaceValue is one rank.respaces occurrence.
func rankRespaceValue(r store.Respace) map[string]any {
	return map[string]any{
		"rank.respace.rows":        r.Rows,
		"rank.respace.rewritten":   r.Rewritten,
		"rank.respace.longest_key": r.LongestKey,
		"rank.respace.ceiling":     r.Ceiling,
	}
}

// rankRestoreValue is one rank.restores occurrence.
func rankRestoreValue(r store.RankRestore) map[string]any {
	holders := make([]string, len(r.Holders))
	for i, id := range r.Holders {
		holders[i] = id.Raw()
	}
	return map[string]any{
		"rank.restore.issue":   r.Issue.Raw(),
		"rank.restore.holders": holders,
	}
}

// lockWaitValue is one lock.waits occurrence.
func lockWaitValue(w store.LockWait) map[string]any {
	return map[string]any{
		"lock.wait.store":              w.Store,
		"lock.wait.lock":               w.Lock,
		"lock.wait.waited_ms":          w.Waited.Milliseconds(),
		"lock.wait.progress_seen":      w.ProgressSeen,
		"lock.wait.stand_still_ms":     w.StandStill.Milliseconds(),
		"lock.wait.stand_still_stated": w.Stated,
		"lock.wait.list_error":         telemetry.ErrorText(w.ListErr),
		"lock.wait.outcome":            string(w.Outcome),
	}
}

// lockRecordValue is one lock.records occurrence.
func lockRecordValue(r store.LockRecord) map[string]any {
	return map[string]any{
		"lock.record.store":         r.Store,
		"lock.record.lock":          r.Lock,
		"lock.record.sweep_retired": r.SweepRetired,
		"lock.record.sweep_error":   telemetry.ErrorText(r.SweepErr),
		"lock.record.publish_error": telemetry.ErrorText(r.PublishErr),
	}
}

// lockHoldValue is one lock.holds occurrence.
func lockHoldValue(h store.LockHold) map[string]any {
	return map[string]any{
		"lock.hold.store":              h.Store,
		"lock.hold.lock":               h.Lock,
		"lock.hold.routine":            h.Routine,
		"lock.hold.held_ms":            h.Held.Milliseconds(),
		"lock.hold.executing_ms":       h.Executing.Milliseconds(),
		"lock.hold.longest_idle_ms":    h.LongestIdle.Milliseconds(),
		"lock.hold.heartbeats":         h.Heartbeats,
		"lock.hold.heartbeat_failures": h.HeartbeatFailures,
	}
}

// journalWarningValue is one dolt.journal_warnings occurrence: the store whose
// journal reported it, since one invocation can open several, and what it
// reported.
func journalWarningValue(w nbs.JournalWarning) map[string]any {
	return map[string]any{
		"dolt.journal_warning.store": w.Store,
		"dolt.journal_warning.error": telemetry.ErrorText(w.Err),
	}
}

// gitCancelValue is one git.cancels occurrence. survivors is null when no
// count was taken.
func gitCancelValue(c *gitcmd.Cancelled) map[string]any {
	return map[string]any{
		"git.cancel.cause":      telemetry.ErrorText(c.Cause),
		"git.cancel.processes":  c.Kill.Processes,
		"git.cancel.survivors":  c.Kill.Survivors,
		"git.cancel.kill_error": telemetry.ErrorText(c.Kill.Err),
		"git.cancel.output_cut": c.OutputCut,
	}
}

// gcFailureValue is one git.gc_failures occurrence: the git-remote mirror a
// store close ran gc in, and how that gc failed.
func gcFailureValue(f blobstore.GCFailure) map[string]any {
	return map[string]any{
		"git.gc_failure.mirror":    f.Mirror,
		"git.gc_failure.exit_code": f.ExitCode,
		"git.gc_failure.output":    f.Output,
		"git.gc_failure.error":     telemetry.ErrorText(f.Err),
	}
}

// invocationEnd is how an invocation ended: Run's returned error, or the
// panic it died of. A failed command's exit code is the one WriteCommandError
// returns for the same error, read off the classification that names its reason.
// [LAW:one-source-of-truth]
func invocationEnd(at time.Time, err error, panicked any) telemetry.End {
	end := telemetry.End{At: at, Outcome: telemetry.OutcomeOK, ExitCode: ExitOK}
	switch {
	case panicked != nil:
		end.Outcome = telemetry.OutcomePanic
		end.ExitCode = goPanicExitCode
		end.Error = fmt.Sprint(panicked)
	case err != nil:
		reason := commandErrorReason(err)
		end.Outcome = telemetry.OutcomeError
		end.ExitCode = reason.exit
		end.Reason = reason.String()
		end.Error = err.Error()
		end.Facts, end.Counts = model.ErrorRecord(err)
	}
	return end
}

// interruptedEnd is an invocation the interrupt guard hard-exited with code:
// it was still running when the grace after signal ran out.
func interruptedEnd(at time.Time, signal string, code int) telemetry.End {
	return telemetry.End{
		At:       at,
		Outcome:  telemetry.OutcomeInterrupted,
		ExitCode: code,
		Error:    fmt.Sprintf("still running when the grace after %s ran out; hard-exited with %d", signal, code),
	}
}

// endedAfterHardExit is a clean end that arrived after the hard exit claimed
// the process's exit: it keeps what the command ended with — its error,
// facts and counts — and is recorded as the interruption the process exits
// with. Its reason goes, since a reason is published with its own code.
// [LAW:nothing-unseen]
func endedAfterHardExit(end telemetry.End, hard interrupt.Decision) telemetry.End {
	lost := interruptedEnd(end.At, hard.Signal, hard.Code)
	end.Outcome, end.ExitCode, end.Reason = lost.Outcome, lost.ExitCode, lost.Reason
	if end.Error == "" {
		end.Error = lost.Error
	} else {
		end.Error = lost.Error + "; it then ended: " + end.Error
	}
	return end
}

// invocationRecord writes one invocation's event, once. An invocation can end
// two ways at once — its stack unwinding just as the interrupt guard's hard
// exit fires — and its event is one record: the first end to arrive is
// written, and a later one returns only once that write has landed, so the
// hard exit cannot cut it short. [LAW:one-source-of-truth]
//
// gitSpawnsBefore is the env's git count when the invocation began, so the
// event's git.lit_spawns is this invocation's even when one Env serves
// several in-process runs one after another.
//
// The clean end claims the process's exit code from the interrupt guard
// before it writes, so the event's exit_code is the code the process exits
// with: a clean end that lost the claim to the hard exit is written as the
// interruption it lost to, with what it ended with.
type invocationRecord struct {
	ctx             context.Context
	once            sync.Once
	recorder        *telemetry.Recorder
	stderr          io.Writer
	env             environ.Env
	gitSpawnsBefore int64
}

func (r *invocationRecord) close(end telemetry.End) {
	r.once.Do(func() {
		decided := interrupt.Claim(r.ctx, end.ExitCode)
		if decided.Hard {
			end = endedAfterHardExit(end, decided)
		}
		end.ExitCode = decided.Code
		r.write(end)
	})
}

// closeInterrupted is the hard exit's end: the hard exit already holds the
// claim, so it is written as it is.
func (r *invocationRecord) closeInterrupted(end telemetry.End) {
	r.once.Do(func() { r.write(end) })
}

func (r *invocationRecord) write(end telemetry.End) {
	// Every git lit itself started for the invocation, zero included, on
	// every way it can end. Dolt's own git inside a fetch or push is not
	// started through the Env and is not in it. [LAW:nothing-unseen]
	counts := map[string]int{"git.lit_spawns": int(r.env.GitSpawns() - r.gitSpawnsBefore)}
	maps.Copy(counts, end.Counts)
	end.Counts = counts
	recordInvocation(r.stderr, r.env, r.recorder.Finish(end))
}

// recordInvocation is the export edge: the one place an invocation's event
// leaves the process. A failure to write it is reported on stderr and never
// becomes the command's failure — the command's own work is already decided.
// [LAW:single-enforcer] [LAW:no-silent-failure]
func recordInvocation(stderr io.Writer, env environ.Env, ev telemetry.Event) {
	if err := writeEvent(stderr, env, ev); err != nil {
		fmt.Fprintf(stderr, "lit: invocation event not recorded: %v\n", err)
	}
}

func writeEvent(stderr io.Writer, env environ.Env, ev telemetry.Event) error {
	dir, err := config.StateDir(env)
	if err != nil {
		return err
	}
	// Owner-only: an event's error can quote what was typed on the command
	// line, and its cwd says where its owner works.
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create state directory: %w", err)
	}
	path := filepath.Join(dir, eventsFileName)
	rotated, rotateErr := rotateLog(path, eventsMaxBytes)
	ev.Sink = eventsSink
	ev.SinkRotation, ev.SinkRotationError = rotationFacts(rotated, rotateErr)
	if rotateErr != nil {
		fmt.Fprintf(stderr, "lit: %s rotation failed (%v); the file keeps growing past its cap\n", path, rotateErr)
	}
	line, err := telemetry.Line(ev)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("open events file: %w", err)
	}
	// One write per event: an O_APPEND write lands whole at the end of the
	// file, so invocations finishing at once in other checkouts never
	// interleave their lines.
	_, writeErr := file.Write(line)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return fmt.Errorf("write events file: %w", err)
	}
	return nil
}

// rotationFacts is what rotateLog's result puts on the event.
func rotationFacts(rotated bool, err error) (telemetry.Rotation, string) {
	switch {
	case err != nil:
		return telemetry.RotationFailed, err.Error()
	case rotated:
		return telemetry.RotationRotated, ""
	}
	return telemetry.RotationNone, ""
}
