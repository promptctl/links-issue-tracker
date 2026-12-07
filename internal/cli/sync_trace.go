package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"strconv"
	"strings"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/environ"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/store"
	"github.com/promptctl/links-issue-tracker/internal/telemetry"
	"github.com/promptctl/links-issue-tracker/internal/trace"
	"github.com/promptctl/links-issue-tracker/internal/workspace"
)

// syncTraceKind is this trace kind's directory name under
// <storageDir>/traces/, alongside the "automation" and "workflows" kinds.
// [LAW:one-source-of-truth]
const syncTraceKind = "sync"

// syncTraceRecord is one durable record of a sync- or init-relevant decision:
// what command reached it, what it decided, and the result. Unlike
// automationTraceRecord (recorded only when LNKS_AUTOMATION_TRIGGER is set),
// a syncTraceRecord is written for every occasion this package calls
// recordSyncTrace on, whether the occasion was run directly or fired under
// automation — Trigger just says which, read fresh from the same environment
// automationContext reads, so the two trace kinds can never disagree about
// what triggered a given occasion. [LAW:one-source-of-truth]
type syncTraceRecord struct {
	ID          string            `json:"id"`
	RecordedAt  string            `json:"recorded_at"`
	WorkspaceID string            `json:"workspace_id"`
	Command     string            `json:"command"`
	Decision    string            `json:"decision"`
	Status      string            `json:"status"`
	Reason      string            `json:"reason,omitempty"`
	Trigger     string            `json:"trigger,omitempty"`
	BuildNote   string            `json:"build_note,omitempty"`
	Metadata    map[string]string `json:"metadata,omitempty"`
}

// syncTraceDir mirrors automationTraceDir/workflows' firing-trace directory
// helper — the on-disk home a caller (a test, `lit doctor`) can list without
// re-deriving trace.Dir's join. [LAW:one-source-of-truth]
func syncTraceDir(ws workspace.Info) string {
	return trace.Dir(ws.StorageDir, syncTraceKind)
}

// recordSyncTrace writes one syncTraceRecord UNCONDITIONALLY — the durable
// counterpart to maybeRecordAutomatedCommandTrace's LNKS_AUTOMATION_TRIGGER-gated
// write. It is called at every sync/init decision this package makes, whether
// the occasion was triggered by automation or run directly, so an interactive
// `lit init` or `lit sync fetch/pull/push/reconcile` leaves the same durable
// trail an automated one does. A write failure is returned, never swallowed
// here — each call site decides how to surface it (my callers print a
// best-effort stderr line, matching how a maybeRecordAutomatedCommandTrace
// write failure is already handled at every existing call site).
// [LAW:no-silent-failure] [LAW:one-source-of-truth] every sync/init decision
// trace uses one shared record shape and the one collision-retry writer
// (trace.Write) every trace kind in this codebase shares.
func recordSyncTrace(env environ.Env, ws workspace.Info, record syncTraceRecord) (string, error) {
	record.Command = strings.TrimSpace(record.Command)
	record.Decision = strings.TrimSpace(record.Decision)
	record.Status = strings.TrimSpace(record.Status)
	record.Reason = strings.TrimSpace(record.Reason)
	record.Trigger = readAutomationContextFromEnv(env).Trigger
	record.BuildNote = strings.TrimSpace(record.BuildNote)
	record.Metadata = compactTraceMetadata(record.Metadata)
	_, path, err := trace.Write(ws.StorageDir, syncTraceKind, trace.Slug(record.Command), func(id string, recordedAt time.Time) ([]byte, error) {
		record.ID = id
		record.RecordedAt = recordedAt.Format(time.RFC3339Nano)
		record.WorkspaceID = ws.WorkspaceID
		payload, err := json.MarshalIndent(record, "", "  ")
		if err != nil {
			return nil, err
		}
		return append(payload, '\n'), nil
	})
	return path, err
}

// recordSyncTraceLogged writes a fully-formed syncTraceRecord and prints a
// best-effort stderr line on a write failure, never returning the error — the
// shared tail every call site that has already computed its own
// decision/status/reason (rather than deriving them from a single err, which
// recordSyncCommandTrace covers) still needs. [LAW:no-silent-failure]
// [LAW:one-source-of-truth] one place decides how a trace-write failure is
// surfaced, for every caller that builds its own record.
func recordSyncTraceLogged(stderr io.Writer, env environ.Env, ws workspace.Info, record syncTraceRecord) {
	if _, traceErr := recordSyncTrace(env, ws, record); traceErr != nil {
		fmt.Fprintf(stderr, "lit: %s trace not recorded: %v\n", record.Command, traceErr)
	}
}

// recordSyncCommandTrace is the shape most explicit sync commands need: one
// named decision on success, or the uniform "error" decision (with err's text
// as the reason) on failure — so a caller never has to invent its own error
// label. A trace-write failure is reported to stderr and never returned: the
// command's own success or failure is already decided by err, independent of
// whether recording it durably also succeeded. [LAW:no-silent-failure]
func recordSyncCommandTrace(stderr io.Writer, env environ.Env, ws workspace.Info, command, decision string, err error, metadata map[string]string) {
	status := "ok"
	reason := ""
	if err != nil {
		status = "error"
		decision = "error"
		reason = err.Error()
		metadata = withRecordConflicts(metadata, err)
	}
	recordSyncTraceLogged(stderr, env, ws, syncTraceRecord{
		Command:   command,
		Decision:  decision,
		Status:    status,
		Reason:    reason,
		BuildNote: resolveBuildStatusNote(time.Now()),
		Metadata:  metadata,
	})
}

// withRecordConflicts is metadata with, when err is a sync's refusal to settle
// records the two sides hold with different content, each such record named
// by collection and key under record_conflicts, so the trace alone finds them.
func withRecordConflicts(metadata map[string]string, err error) map[string]string {
	var refusal model.RecordConflictError
	if !errors.As(err, &refusal) {
		return metadata
	}
	named := make([]string, len(refusal.Conflicts))
	for i, conflict := range refusal.Conflicts {
		named[i] = conflict.String()
	}
	out := map[string]string{"record_conflicts": strings.Join(named, "; ")}
	maps.Copy(out, metadata)
	return out
}

// engineOpenContentionError marks a failure as a store acquisition starved by
// a co-resident holder. The store's ErrWorkspaceBusy sentinel alone cannot
// carry that fact — the mutation family's mid-command commit-lock contention
// wraps the same sentinel and is traced by its own handlers — so the
// acquisition boundaries stamp their failures with this type and the dispatch
// boundary reads the stamp. The stamp also carries WHERE the contention
// happened: only the boundary knows which store it failed against, and an
// ambient cwd re-derivation downstream files `ls --at <foreign>` contention
// under the wrong workspace or nowhere. [LAW:parse-dont-validate] the check's
// proof — and its filing location — travel in the type, so neither can be
// re-derived (wrongly) downstream.
type engineOpenContentionError struct {
	err error
	ws  workspace.Info
}

func (e engineOpenContentionError) Error() string { return e.err.Error() }
func (e engineOpenContentionError) Unwrap() error { return e.err }

// markEngineOpenContention stamps an acquisition-boundary failure when it is
// the holder-contention class, binding it to the workspace whose store was
// contended; every other error passes through untouched.
func markEngineOpenContention(err error, ws workspace.Info) error {
	if err == nil || !errors.Is(err, store.ErrWorkspaceBusy) {
		return err
	}
	return engineOpenContentionError{err: err, ws: ws}
}

// infoForLocation builds the trace-filing identity of a store addressed by
// location alone — no checkout, no cwd: its path geometry plus the
// workspace id its config records. A location whose config cannot be read
// still files under the right storage dir, with the id left empty — the
// filing location is the fact that matters.
func infoForLocation(loc workspace.Location) workspace.Info {
	info := workspace.Info{Location: loc}
	if cfg, err := workspace.ReadConfig(loc.ConfigPath); err == nil {
		info.WorkspaceID = cfg.WorkspaceID
	}
	return info
}

// recordEngineOpenContentionTrace leaves a durable sync-trace record when a
// command's store acquisition failed against a co-resident holder; without
// it the starved command is uncorrelatable against the sync traces the mirror
// DOES write. It fires only on the acquisition-boundary stamp above, never on
// the bare busy sentinel — the mutation family's mid-command
// commit-lock contention already leaves its handler's own trace, and a second
// record here would give one event two stories. [LAW:single-enforcer] whether
// an error earns this record is decided here, once, at the dispatch boundary.
// The trace files under the workspace the stamp carries — the contended
// store's own, which is where the holder's traces live. It names the command
// by the invocation event's name for it, so the trace and the event of one
// invocation say the same command [LAW:one-source-of-truth]; that name is the
// command's path, never its argv, whose free-text payloads (titles, bodies,
// pasted secrets) never reached the store and must not be durably persisted
// here as a side effect of the store being busy.
func recordEngineOpenContentionTrace(ctx context.Context, stderr io.Writer, env environ.Env, err error) {
	var open engineOpenContentionError
	if !errors.As(err, &open) {
		return
	}
	recordSyncTraceLogged(stderr, env, open.ws, syncTraceRecord{
		Command:   telemetry.EventName(ctx),
		Decision:  commandErrorReason(err).String(),
		Status:    "error",
		Reason:    err.Error(),
		BuildNote: resolveBuildStatusNote(time.Now()),
	})
}

// recordSyncHeldTrace records a held, agent-actionable outcome (a prose
// conflict or an unrelated-histories divergence) — not a failure of the
// operation itself, which ran to completion and definitively determined this
// state, so status is "ok" like every other completed decision; a status of
// "error" is reserved for the operation not running to completion at all.
// The reason is the failure's own domain-level whatLine(), never the full
// multi-paragraph agent-instructions block Error() renders — a trace record
// is a durable one-line-per-decision log, not a copy of the block already
// printed to the operator. [LAW:one-source-of-truth] BuildNote is read off
// the failure the caller already resolved, so it is not recomputed here.
func recordSyncHeldTrace(stderr io.Writer, env environ.Env, ws workspace.Info, command string, failure SyncFailureError, metadata map[string]string) {
	recordSyncTraceLogged(stderr, env, ws, syncTraceRecord{
		Command:   command,
		Decision:  string(failure.Failure.Class),
		Status:    "ok",
		Reason:    failure.Failure.whatLine(),
		BuildNote: failure.Failure.BuildNote,
		Metadata:  metadata,
	})
}

// remoteHeadTrace records what a settle learned about the remote head on a
// sync trace: its schema when it is ahead of this binary, 0 otherwise,
// whether this binary may not write it, and why it could not be judged, so a
// reconcile that replayed onto a newer head reads apart from one refused on
// it. A head not judged has no read_only answer, as its event's verdict keys
// are null: the key is empty, which a trace omits (compactTraceMetadata), and
// the read's error stands in its place.
// [LAW:one-source-of-truth] every sync trace names the head under these keys.
func remoteHeadTrace(metadata map[string]string, head storage.HeadOperability) {
	metadata["remote_schema_ahead"] = strconv.FormatInt(head.SchemaAhead(), 10)
	metadata["remote_read_only"], metadata["remote_read_error"] = strconv.FormatBool(!head.Operability.Writable()), ""
	if head.ReadErr != nil {
		metadata["remote_read_only"], metadata["remote_read_error"] = "", head.ReadErr.Error()
	}
}
