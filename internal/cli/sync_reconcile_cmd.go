package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/environ"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/store"
	"github.com/promptctl/links-issue-tracker/internal/workspace"
)

// Command labels the reconcile handlers use as their syncTraceRecord.Command —
// one constant per handler, reused at every trace call site inside it, so a
// trace and its command name can never drift apart. resolve reuses
// proseResolveCommand (prose_pending.go), the one place that command name is
// already spelled. [LAW:one-source-of-truth]
const (
	reconcileShowCommand    = "lit sync reconcile"
	reconcileCombineCommand = "lit sync reconcile combine"
)

// reconcileFamily routes the explicit reconcile surface. The bare `lit sync
// reconcile` runs the reconcile and surfaces any prose divergence; `resolve`
// finalizes it with the agent's merged text; `abort` leaves the clone diverged.
// [LAW:decomposition] Running/surfacing, finalizing, and deferring are three
// distinct acts, each its own handler.
var reconcileFamily = commandFamily[wsSubcommand]{
	usage: "usage: lit sync reconcile [resolve --resolve FINGERPRINT=TEXT ... | abort | take local|remote | combine]",
	subcommands: []subcommandRow[wsSubcommand]{
		{name: "resolve", payload: wsSubcommand{declare: withSyncStore(syncReconcileResolveLeaf)}},
		{name: "abort", payload: wsSubcommand{declare: withSyncStore(syncReconcileAbortLeaf)}},
		{name: "take", payload: wsSubcommand{declare: withSyncStore(syncReconcileTakeLeaf)}},
		{name: "combine", payload: wsSubcommand{declare: withSyncStore(syncReconcileCombineLeaf)}},
	},
}

// reconcilerFor resolves the reconcile capability for one reconcile subcommand.
//
// [LAW:parse-dont-validate] Reconcile is a capability distinct from sync: an
// engine whose arrivals cannot conflict offers sync and declines this one
// (design.md §sync). Every subcommand below asks through here, so what each one
// holds is the interface itself and nothing inland re-asks.
//
// [LAW:single-enforcer] The decline is traced here too, under the command that
// needed it — four handlers recording the same refusal four ways is how the
// trace vocabulary drifts.
func reconcilerFor(stderr io.Writer, env environ.Env, ws workspace.Info, session syncSession, command string) (storage.Reconciler, error) {
	reconciler, err := storage.Reconcile.Of(session.engine)
	if err != nil {
		recordSyncCommandTrace(stderr, env, ws, command, "error", err, nil)
		return nil, err
	}
	return reconciler, nil
}

// runSyncReconcileShow runs the field-aware reconcile and reports the outcome. A
// settled divergence linearizes transparently; a prose divergence renders the
// full guidance to stdout and returns a MergeConflictError so the command exits
// ExitConflict — the explicit counterpart to the inline auto-reconcile's passive
// nudge. [LAW:no-silent-failure] An unresolved divergence is a conflict, surfaced
// with the guidance that resolves it, never a silent success.
func syncReconcileShowLeaf() syncLeaf {
	fs := newCobraFlagSet("sync reconcile")
	return syncLeaf{fs: fs, positionals: 0, work: func(ctx context.Context, inv Invocation, scope syncScope, positional []string) error {
		ws, session := scope.ws, scope.session
		reconciler, err := reconcilerFor(inv.Stderr, inv.Env, ws, session, reconcileShowCommand)
		if err != nil {
			return err
		}
		remote, branch, ok, err := freshReconcileTarget(ctx, inv.Stderr, inv.Env, session, ws)
		if err != nil {
			recordSyncCommandTrace(inv.Stderr, inv.Env, ws, reconcileShowCommand, "error", err, nil)
			return err
		}
		if !ok {
			recordSyncCommandTrace(inv.Stderr, inv.Env, ws, reconcileShowCommand, "nothing_to_reconcile", nil, nil)
			_, writeErr := fmt.Fprintln(inv.Stdout, "nothing to reconcile: no remote with shared ticket history yet")
			return writeErr
		}
		result, err := reconciler.SyncReconcile(ctx, remote, branch)
		if err != nil {
			recordSyncCommandTrace(inv.Stderr, inv.Env, ws, reconcileShowCommand, "error", err, map[string]string{"remote": remote.String(), "sync_branch": branch})
			return surfaceSyncFailure(ctx, inv.Stderr, inv.Env, ws, heldOwnerConfig(ctx, inv.Stderr, inv.Env, session.engine), err)
		}
		return reportReconcileResult(ctx, inv.Stderr, inv.Env, inv.Stdout, ws, heldOwnerConfig(ctx, inv.Stderr, inv.Env, session.engine), reconcileShowCommand, remote, branch, result, false)
	}}
}

// runSyncReconcileResolve finalizes a prose-pending reconcile with the agent's
// merged text. The resolutions must cover the live divergence exactly; if they no
// longer match (it changed, or is partial), the store returns prose-pending with
// the CURRENT conflicts, which this re-surfaces. [LAW:no-silent-failure]
func syncReconcileResolveLeaf() syncLeaf {
	fs := newCobraFlagSet("sync reconcile resolve")
	resolveValues := fs.StringArray("resolve", "Merged text for one diverged field, as FINGERPRINT=TEXT with the fingerprint from that field's heading (repeat for every pending field)")
	resolveActor := registerActor(fs)
	return syncLeaf{fs: fs, positionals: 0, work: func(ctx context.Context, inv Invocation, scope syncScope, positional []string) error {
		ws, session := scope.ws, scope.session
		if len(*resolveValues) == 0 {
			return UsageError{Message: "sync reconcile resolve needs at least one --resolve FINGERPRINT=TEXT"}
		}
		resolutions, err := parseProseResolutions(*resolveValues)
		if err != nil {
			return err
		}
		// The merged text is this checkout's edit, so the sync engine is attributed
		// the way a write open attributes its store: the checkout's stream, minted
		// on its first mutation if this is it. [LAW:one-type-per-behavior]
		stream, err := workspace.EnsureStream(ws.PrivateGitDir)
		if err != nil {
			return err
		}
		session.engine.AttributeTo(stream.Value())
		reconciler, err := reconcilerFor(inv.Stderr, inv.Env, ws, session, proseResolveCommand)
		if err != nil {
			return err
		}
		remote, branch, ok, err := freshReconcileTarget(ctx, inv.Stderr, inv.Env, session, ws)
		if err != nil {
			recordSyncCommandTrace(inv.Stderr, inv.Env, ws, proseResolveCommand, "error", err, nil)
			return err
		}
		if !ok {
			recordSyncCommandTrace(inv.Stderr, inv.Env, ws, proseResolveCommand, "nothing_to_reconcile", nil, nil)
			_, writeErr := fmt.Fprintln(inv.Stdout, "nothing to reconcile: no remote with shared ticket history yet")
			return writeErr
		}
		result, err := reconciler.SyncReconcileResolved(ctx, remote, branch, resolutions, resolveActor(inv.Env))
		if err != nil {
			recordSyncCommandTrace(inv.Stderr, inv.Env, ws, proseResolveCommand, "error", err, map[string]string{"remote": remote.String(), "sync_branch": branch})
			return surfaceSyncFailure(ctx, inv.Stderr, inv.Env, ws, heldOwnerConfig(ctx, inv.Stderr, inv.Env, session.engine), err)
		}
		return reportReconcileResult(ctx, inv.Stderr, inv.Env, inv.Stdout, ws, heldOwnerConfig(ctx, inv.Stderr, inv.Env, session.engine), proseResolveCommand, remote, branch, result, true)
	}}
}

// runSyncReconcileAbort defers the reconcile: the clone stays diverged and usable.
// There is nothing to roll back — the prose-pending state is never staged or
// persisted, so leaving it is the whole "discard". [LAW:no-silent-failure] This is
// the clean exit-zero escape the agent takes when it chooses to escalate to the
// user instead of merging inline, distinct from the unresolved state's
// ExitConflict.
func syncReconcileAbortLeaf() syncLeaf {
	fs := newCobraFlagSet("sync reconcile abort")
	return syncLeaf{fs: fs, positionals: 0, work: func(ctx context.Context, inv Invocation, scope syncScope, positional []string) error {
		ws := scope.ws
		// abort is a real decision — the agent choosing to defer/escalate rather
		// than merge inline — not merely a usage no-op, so it gets the same durable
		// trace its three siblings (resolve/take/combine) do. [LAW:no-silent-failure]
		recordSyncCommandTrace(inv.Stderr, inv.Env, ws, "lit sync reconcile abort", "aborted", nil, nil)
		_, err := fmt.Fprintln(inv.Stdout, "reconcile deferred: the clone remains diverged and usable; a later command re-surfaces the divergence, or run `lit sync reconcile` when ready")
		return err
	}}
}

// runSyncReconcileTake resolves an unrelated-history divergence by taking one side
// wholesale. The side is a required positional — `local` or `remote` — mapped to the
// store resolution value; anything else is a usage error. The chosen side survives and
// the OTHER side's unique issues are discarded BY DESIGN, which the outcome names
// explicitly rather than dropping silently. [LAW:no-silent-failure]
//
// The take is the epic's "agent-mediated destruction" path, so it runs only with
// the owner's approval: without a matching --owner-approved token the store's
// gate refuses, and this surfaces the refusal block naming what the take would
// destroy and how the owner authorizes it.
func syncReconcileTakeLeaf() syncLeaf {
	fs := newCobraFlagSet("sync reconcile take")
	ownerApproved := fs.String("owner-approved", "", "Owner-issued approval token for this exact divergence and side (printed by the refusal this command gives without it)")
	// The side is a declared positional, so the count travels with the leaf and
	// parseLeaf refuses a second one. [LAW:one-source-of-truth]
	const usage = "sync reconcile take needs exactly one side: 'local' (keep your backlog) or 'remote' (adopt theirs)"
	return syncLeaf{fs: fs, positionals: 1, usage: usage, work: func(ctx context.Context, inv Invocation, scope syncScope, positional []string) error {
		ws, session := scope.ws, scope.session
		if len(positional) != 1 {
			return UsageError{Message: usage}
		}
		choice, err := parseUnrelatedSide(positional[0])
		if err != nil {
			return err
		}
		// The chosen side is part of what command ran — "took local" and "took remote"
		// are different decisions, so the trace command names which. [LAW:one-source-of-truth]
		command := "lit sync reconcile take " + string(choice)
		reconciler, err := reconcilerFor(inv.Stderr, inv.Env, ws, session, command)
		if err != nil {
			return err
		}
		remote, branch, ok, err := freshReconcileTarget(ctx, inv.Stderr, inv.Env, session, ws)
		if err != nil {
			recordSyncCommandTrace(inv.Stderr, inv.Env, ws, command, "error", err, nil)
			return err
		}
		if !ok {
			recordSyncCommandTrace(inv.Stderr, inv.Env, ws, command, "nothing_to_reconcile", nil, nil)
			_, writeErr := fmt.Fprintln(inv.Stdout, "nothing to reconcile: no remote with shared ticket history yet")
			return writeErr
		}
		result, err := reconciler.SyncResolveUnrelated(ctx, remote, branch, choice, strings.TrimSpace(*ownerApproved))
		if err != nil {
			var approval store.OwnerApprovalRequiredError
			if errors.As(err, &approval) {
				// The gate firing is a real decision, durably traced like its sibling
				// outcomes; the refusal also re-surfaces the unrelated-histories state,
				// so the owner hears about the fork an agent just tried to resolve
				// destructively (deduplicated with the detection-time notification).
				// [LAW:no-silent-failure]
				recordSyncTraceLogged(inv.Stderr, inv.Env, ws, syncTraceRecord{
					Command:   command,
					Decision:  "owner_approval_required",
					Status:    "ok",
					Reason:    approval.Error(),
					BuildNote: resolveBuildStatusNote(time.Now()),
					Metadata:  map[string]string{"remote": remote.String(), "sync_branch": branch},
				})

				notifyOwnerForFailure(ctx, inv.Stderr, inv.Env, ws, heldOwnerConfig(ctx, inv.Stderr, inv.Env, session.engine), SyncFailure{
					Class:  syncFailureUnrelatedHistories,
					Remote: remote.String(),
					Branch: branch,
				})
				return ownerApprovalRefusalError{Approval: approval, Remote: remote.String(), Branch: branch}
			}
			recordSyncCommandTrace(inv.Stderr, inv.Env, ws, command, "error", err, map[string]string{"remote": remote.String(), "sync_branch": branch})
			return surfaceSyncFailure(ctx, inv.Stderr, inv.Env, ws, heldOwnerConfig(ctx, inv.Stderr, inv.Env, session.engine), err)
		}
		return reportTakeOutcome(inv.Stderr, inv.Env, inv.Stdout, ws, command, remote, branch, result)
	}}
}

// runSyncReconcileCombine resolves an unrelated-history divergence by COMBINING both
// sides: the union of every issue, with ids present on both field-merged against no base.
// It surfaces an on-both prose conflict for inline resolution exactly as the three-way
// reconcile does (the SAME `lit sync reconcile resolve` finalizes it), so no shared-id
// free-text is ever auto-picked and no unique issue is dropped. [LAW:no-silent-failure]
func syncReconcileCombineLeaf() syncLeaf {
	fs := newCobraFlagSet("sync reconcile combine")
	return syncLeaf{fs: fs, positionals: 0, work: func(ctx context.Context, inv Invocation, scope syncScope, positional []string) error {
		ws, session := scope.ws, scope.session
		reconciler, err := reconcilerFor(inv.Stderr, inv.Env, ws, session, reconcileCombineCommand)
		if err != nil {
			return err
		}
		remote, branch, ok, err := freshReconcileTarget(ctx, inv.Stderr, inv.Env, session, ws)
		if err != nil {
			recordSyncCommandTrace(inv.Stderr, inv.Env, ws, reconcileCombineCommand, "error", err, nil)
			return err
		}
		if !ok {
			recordSyncCommandTrace(inv.Stderr, inv.Env, ws, reconcileCombineCommand, "nothing_to_reconcile", nil, nil)
			_, writeErr := fmt.Fprintln(inv.Stdout, "nothing to reconcile: no remote with shared ticket history yet")
			return writeErr
		}
		result, err := reconciler.SyncReconcileCombine(ctx, remote, branch)
		if err != nil {
			recordSyncCommandTrace(inv.Stderr, inv.Env, ws, reconcileCombineCommand, "error", err, map[string]string{"remote": remote.String(), "sync_branch": branch})
			return surfaceSyncFailure(ctx, inv.Stderr, inv.Env, ws, heldOwnerConfig(ctx, inv.Stderr, inv.Env, session.engine), err)
		}
		return reportReconcileResult(ctx, inv.Stderr, inv.Env, inv.Stdout, ws, heldOwnerConfig(ctx, inv.Stderr, inv.Env, session.engine), reconcileCombineCommand, remote, branch, result, false)
	}}
}

// parseUnrelatedSide maps the take command's positional to the store resolution
// value. The accepted words match the inventory the operator just read (`only on
// local` / `only on remote`), so the choice names the same side the visibility does.
// [LAW:no-silent-failure] an unrecognized side is a usage error, never a silent default.
func parseUnrelatedSide(arg string) (storage.UnrelatedResolution, error) {
	switch strings.ToLower(strings.TrimSpace(arg)) {
	case "local":
		return storage.TakeLocal, nil
	case "remote":
		return storage.TakeRemote, nil
	default:
		return "", UsageError{Message: fmt.Sprintf("sync reconcile take: unknown side %q; want 'local' or 'remote'", arg)}
	}
}

// takeReasonForState maps a take outcome's three legal states to the trace
// reason `reportTakeOutcome` records, or "" for anything else (the caller's
// signal to treat it as the unexpected-state bug). [LAW:one-source-of-truth]
// one mapping for this command, separate from reconcileReasonForState's
// automatic-reconcile phrasing, which does not fit an explicit `take`.
func takeReasonForState(state storage.SyncReconcileState) string {
	switch state {
	case storage.SyncReconcileTookRemote:
		return "took remote: the local backlog now equals the remote; local-only issues discarded by design"
	case storage.SyncReconcileTookLocal:
		return "took local: the local backlog's commits were replayed onto the remote head with their provenance; remote-only issues discarded by design"
	case storage.SyncReconcileNotDiverged:
		return "the clone is not diverged from the remote; nothing to reconcile"
	default:
		return ""
	}
}

// reconcileCommandReasonForState is reconcileReasonForState's counterpart for
// reportReconcileResult, the one output path for the three explicit,
// user-initiated reconcile commands (`lit sync reconcile`, `resolve`,
// `combine`) — never the inline auto-reconcile reconcileReasonForState was
// written for. Reusing that mapping here would attribute an explicit command
// to automation (e.g. a `lit sync reconcile combine` trace reading "automatic
// reconcile completed with state combined"), the same misattribution
// takeReasonForState already exists to avoid for `take`. [LAW:one-source-of-truth]
func reconcileCommandReasonForState(state storage.SyncReconcileState) string {
	switch state {
	case storage.SyncReconcileLinearized:
		return "reconciled: the divergence merged into linear history"
	case storage.SyncReconcileProsePending:
		return "every field resolved but free-text diverged on both sides; held for inline merge"
	case storage.SyncReconcileCombined:
		return "combined: unioned both backlogs, replaying the local commits with their provenance"
	case storage.SyncReconcileNotDiverged:
		return "the clone is not diverged from the remote; nothing to reconcile"
	default:
		return "reconcile completed with state " + string(state)
	}
}

// describeCarried names the store-wide rows a take-remote carried onto the
// remote head, "N <noun>(s)" for each collection it carried any of, in
// declaration order; "" when it carried none.
func describeCarried(carried map[string]int) string {
	var parts []string
	for _, c := range model.Declared().StoreWide() {
		if n := carried[c.Name()]; n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s(s)", n, c.Noun()))
		}
	}
	return strings.Join(parts, " and ")
}

// reportTakeOutcome renders a take-one resolution. Each successful take names the
// discarded side's unique issues from the both-sides inventory, so the operator sees
// exactly what was dropped — the discard is reported, never silent. A not-diverged
// result is the benign no-op (the divergence already cleared); any other state from a
// take is a bug, surfaced rather than rendered as a bland success. [LAW:no-silent-failure]
// It records the durable, unconditional trace for the take decision before
// rendering — the one point every take outcome (success or bug) passes through.
// [LAW:single-enforcer]
func reportTakeOutcome(stderr io.Writer, env environ.Env, stdout io.Writer, ws workspace.Info, command string, remote storage.RemoteName, branch string, result storage.SyncReconcileResult) error {
	// "replayed" makes the provenance-replay count part of the durable trace,
	// not just the stdout line; zero is honest data for outcomes that fold
	// nothing. [LAW:dataflow-not-control-flow] recorded unconditionally.
	metadata := map[string]string{"remote": remote.String(), "sync_branch": branch, "replayed": strconv.Itoa(result.Replayed),
		"purged":              strconv.Itoa(len(purgedIDs(result.Unrelated))),
		"remote_schema_ahead": strconv.FormatInt(result.RemoteSchemaAhead.RemoteSchema, 10)}
	// Every store-wide collection's carried count, zero where the take carried
	// none of it. [LAW:dataflow-not-control-flow]
	for _, c := range model.Declared().StoreWide() {
		metadata["carried_"+c.Name()] = strconv.Itoa(result.Carried[c.Name()])
	}
	settleMetadata(metadata, result.Landing, result.WriterRecord)
	decision := string(result.State)
	status := "ok"
	// [LAW:one-source-of-truth] a dedicated mapping, not reconcileReasonForState:
	// that one's every phrase leads with "automatic reconcile", which is accurate
	// for the inline auto-reconcile it was written for but false here — `lit sync
	// reconcile take <side>` is a command the agent explicitly ran.
	reason := takeReasonForState(result.State)
	if reason == "" {
		decision = "error"
		status = "error"
		reason = fmt.Sprintf("unexpected result state %q", result.State)
	}
	recordSyncTraceLogged(stderr, env, ws, syncTraceRecord{
		Command:   command,
		Decision:  decision,
		Status:    status,
		Reason:    reason,
		BuildNote: resolveBuildStatusNote(time.Now()),
		Metadata:  metadata,
	})

	ref := remote.String() + "/" + branch
	switch result.State {
	case storage.SyncReconcileTookRemote:
		endSettleEndedEpisodes(stderr, ws, result.RemoteSchemaAhead)
		state := "the local backlog now equals " + ref + " and sync is clean (no push needed)"
		if carried := describeCarried(result.Carried); carried != "" {
			state = fmt.Sprintf("the local backlog now equals %s, with %s carried onto it; run `lit sync push` (or let auto-sync) to deliver them", ref, carried)
		}
		if _, err := fmt.Fprintf(stdout,
			"took remote: %s.\nDISCARDED the local-only issue(s), by design: %s\nDROPPED the issue(s) a purge on either side names: %s\n",
			state, describeIDSet(discardedIDs(result.Unrelated, storage.TakeRemote)), describeIDSet(purgedIDs(result.Unrelated))); err != nil {
			return err
		}
		return writeLanding(stdout, "the adopted backlog", result.Landing)
	case storage.SyncReconcileTookLocal:
		endSettleEndedEpisodes(stderr, ws, result.RemoteSchemaAhead)
		if _, err := fmt.Fprintf(stdout,
			"took local: your backlog now sits on top of %s — %s replayed with original messages and timestamps; run `lit sync push` (or let auto-sync) to fast-forward the remote onto it.\nDISCARDED the remote-only issue(s), by design: %s\nDROPPED the issue(s) a purge on either side names: %s\n",
			ref, describeReplayed(result.Replayed), describeIDSet(discardedIDs(result.Unrelated, storage.TakeLocal)), describeIDSet(purgedIDs(result.Unrelated))); err != nil {
			return err
		}
		return writeLanding(stdout, "your backlog", result.Landing)
	case storage.SyncReconcileNotDiverged:
		// Not diverged is a settle: the divergence kinds end, and the remote
		// schema kind ends on the plan's read of the remote head, which a
		// not-diverged answer carries as a replay does.
		endSettleEndedEpisodes(stderr, ws, result.RemoteSchemaAhead)
		_, err := fmt.Fprintln(stdout, "nothing to reconcile: the clone is not diverged from the remote")
		return err
	default:
		return fmt.Errorf("sync reconcile take: unexpected result state %q — this is a bug; please report it", result.State)
	}
}

// describeReplayed phrases the provenance-replay count for the fold outcomes:
// how many of the folded side's commits landed individually ahead of the marker
// commit. Zero is a real outcome (every folded change was already contained in
// the spine), so it renders explicitly rather than vanishing.
func describeReplayed(count int) string {
	if count == 1 {
		return "1 local commit"
	}
	return fmt.Sprintf("%d local commits", count)
}

// discardedIDs is the side the take drops: taking remote discards the local-only
// issues, taking local discards the remote-only issues. A nil inventory (defensively)
// yields no ids, which describeIDSet renders as an explicit "(0)".
func discardedIDs(inv *storage.UnrelatedInventory, choice storage.UnrelatedResolution) []model.ID {
	if inv == nil {
		return nil
	}
	switch choice {
	case storage.TakeRemote:
		return inv.OnlyLocal
	case storage.TakeLocal:
		return inv.OnlyRemote
	default:
		return nil
	}
}

// purgedIDs is the issues a purge record on either side names, which every
// resolution drops. A nil inventory yields none, as in discardedIDs.
func purgedIDs(inv *storage.UnrelatedInventory) []model.ID {
	if inv == nil {
		return nil
	}
	return inv.Purged
}

// reportReconcileResult renders a reconcile outcome. A prose-pending result prints
// the guidance and returns a MergeConflictError so the command exits ExitConflict;
// an unrelated-histories result returns the one sync-failure contract (also exit
// ExitConflict), so `lit sync reconcile`, `lit sync pull`, and the automatic receive
// all surface no-common-ancestor identically; every other state is a one-line
// success.
// resolved=true distinguishes a finalize whose resolutions missed the live
// divergence (re-surfaced) from a first-time surface, so the agent knows to re-merge
// the CURRENT conflicts shown. It records the durable, unconditional trace for the
// reconcile decision — the one point every one of the three callers' outcomes
// passes through — and it feeds the owner channel the same way every surface does:
// a held state notifies out-of-band, a converged one ends the divergence episode.
// [LAW:single-enforcer]
func reportReconcileResult(ctx context.Context, stderr io.Writer, env environ.Env, stdout io.Writer, ws workspace.Info, owner ownerConfig, command string, remote storage.RemoteName, branch string, result storage.SyncReconcileResult, resolved bool) error {
	// "replayed" mirrors reportTakeOutcome: the provenance-replay count is part
	// of the durable trace for every outcome, zero included.
	metadata := map[string]string{"remote": remote.String(), "sync_branch": branch, "replayed": strconv.Itoa(result.Replayed),
		// The remote head's schema when ahead of this binary, 0 otherwise.
		"remote_schema_ahead": strconv.FormatInt(result.RemoteSchemaAhead.RemoteSchema, 10)}
	settleMetadata(metadata, result.Landing, result.WriterRecord)
	metadata["prose_recorded"] = strconv.Itoa(result.ProseRecorded)
	switch result.State {
	case storage.SyncReconcileIDCollision:
		// Routed through the same one sync-failure contract as every other held
		// state, so `lit sync reconcile`, `lit sync pull` and the automatic receive
		// surface a collision identically. Like the unrelated block it carries no
		// Age: its severity is fixed by the class, not aged — two tickets under one
		// id are exactly as blocking on minute one as on day five.
		// [LAW:single-enforcer]
		metadata["collisions"] = strconv.Itoa(len(result.Collisions))
		failure := SyncFailureError{Failure: SyncFailure{
			Class:      syncFailureIDCollision,
			Remote:     remote.String(),
			Branch:     branch,
			Ahead:      result.Ahead,
			Behind:     result.Behind,
			Collisions: result.Collisions,
			BuildNote:  resolveBuildStatusNote(time.Now()),
		}}
		recordSyncHeldTrace(stderr, env, ws, command, failure, metadata)
		notifyOwnerForFailure(ctx, stderr, env, ws, owner, failure.Failure)
		return failure
	case storage.SyncReconcileUnrelated:
		// [LAW:single-enforcer] one contract, every surface — the block is the error's
		// message, printed by the top-level sink, so no separate stdout write here (as
		// with a held prose conflict on `lit sync pull`). Age is unknown at this surface,
		// which the unrelated escalation does not use (its severity is fixed, not aged).
		failure := SyncFailureError{Failure: SyncFailure{
			Class:     syncFailureUnrelatedHistories,
			Remote:    remote.String(),
			Branch:    branch,
			Ahead:     result.Ahead,
			Behind:    result.Behind,
			Inventory: result.Unrelated,
			BuildNote: resolveBuildStatusNote(time.Now()),
		}}
		recordSyncHeldTrace(stderr, env, ws, command, failure, metadata)
		notifyOwnerForFailure(ctx, stderr, env, ws, owner, failure.Failure)
		return failure
	case storage.SyncReconcileProsePending:
		metadata["pending"] = strconv.Itoa(len(result.Pending))
		// Resolved once and reused below for renderProsePendingGuidance — this
		// branch is the one place a reconcile decision needs the build note twice
		// in the same call, so it bypasses recordReconcileDecisionTrace (which
		// would resolve its own) rather than pay version.Get()'s embedded-FS read
		// a second time for the same value. [LAW:carrying-cost]
		buildNote := resolveBuildStatusNote(time.Now())
		recordSyncTraceLogged(stderr, env, ws, syncTraceRecord{
			Command:   command,
			Decision:  string(result.State),
			Status:    "ok",
			Reason:    reconcileCommandReasonForState(result.State),
			BuildNote: buildNote,
			Metadata:  metadata,
		})

		if resolved {
			if _, err := fmt.Fprintln(stdout, "the divergence changed since you read it; your resolutions were not applied. Re-merge the CURRENT conflicts below:"); err != nil {
				return err
			}
		}
		// A held prose state on the explicit reconcile can be the FIRST detection
		// (auto-sync disabled), so it notifies like every other surface, de-duplicated
		// against the automatic receive's earlier detection when there was one.
		notifyOwnerForFailure(ctx, stderr, env, ws, owner, SyncFailure{
			Class:  syncFailureProseHeld,
			Remote: remote.String(),
			Branch: branch,
			Fields: result.Pending,
		})
		if err := renderProsePendingGuidance(stdout, result.Pending, buildNote); err != nil {
			return err
		}
		return MergeConflictError{Message: fmt.Sprintf("reconcile holds %d free-text field(s) for inline merge; run `%s` with your merged text", len(result.Pending), proseResolveCommand)}
	case storage.SyncReconcileLinearized:
		recordReconcileDecisionTrace(stderr, env, ws, command, result.State, metadata)
		endSettleEndedEpisodes(stderr, ws, result.RemoteSchemaAhead)
		if _, err := fmt.Fprintf(stdout, "reconciled: the divergence merged into linear history — %s replayed with original messages and timestamps; the next push fast-forwards\n", describeReplayed(result.Replayed)); err != nil {
			return err
		}
		return writeLanding(stdout, "the merged backlog", result.Landing)
	case storage.SyncReconcileCombined:
		recordReconcileDecisionTrace(stderr, env, ws, command, result.State, metadata)
		endSettleEndedEpisodes(stderr, ws, result.RemoteSchemaAhead)
		// Report what the union KEPT from each side, so "nothing dropped" is evidenced, not
		// asserted: the both-sides partition names the kept-local, kept-remote, and
		// field-merged shared ids. A defensively-absent inventory reads as empty sides, which
		// describeIDSet renders as explicit "(0)". [LAW:no-silent-failure] [FRAMING:representation]
		inv := result.Unrelated
		if inv == nil {
			inv = &storage.UnrelatedInventory{}
		}
		if _, err := fmt.Fprintf(stdout,
			"combined: unioned both backlogs onto %s — %s replayed with original messages and timestamps; run `lit sync push` (or let auto-sync) to fast-forward the remote onto it.\n"+
				"  kept local-only:  %s\n"+
				"  kept remote-only: %s\n"+
				"  field-merged on both: %s\n"+
				"  dropped, purged on a side: %s\n",
			remote.String()+"/"+branch,
			describeReplayed(result.Replayed),
			describeIDSet(inv.OnlyLocal),
			describeIDSet(inv.OnlyRemote),
			describeIDSet(inv.OnBoth),
			describeIDSet(inv.Purged)); err != nil {
			return err
		}
		return writeLanding(stdout, "the combined backlog", result.Landing)
	case storage.SyncReconcileNotDiverged:
		recordReconcileDecisionTrace(stderr, env, ws, command, result.State, metadata)
		// A settle; see reportTakeOutcome's not-diverged arm.
		endSettleEndedEpisodes(stderr, ws, result.RemoteSchemaAhead)
		_, err := fmt.Fprintln(stdout, "nothing to reconcile: the clone is not diverged from the remote")
		return err
	default:
		// An unrecognized state must not trace as a bland "ok" decision — it is the
		// same class of bug printSyncPullOutcome's unrecognized-state arm guards against.
		// [LAW:no-silent-failure]
		recordSyncTraceLogged(stderr, env, ws, syncTraceRecord{
			Command:   command,
			Decision:  "error",
			Status:    "error",
			Reason:    fmt.Sprintf("unrecognized reconcile result state %q", result.State),
			BuildNote: resolveBuildStatusNote(time.Now()),
			Metadata:  metadata,
		})

		_, err := fmt.Fprintf(stdout, "reconcile completed with state %s\n", result.State)
		return err
	}
}

// recordReconcileDecisionTrace records the durable, unconditional trace shared
// by every reconcile outcome that completed and settled on a definite state
// (as opposed to SyncReconcileUnrelated, which is agent-actionable and routes
// through recordSyncHeldTrace with the fuller SyncFailure context instead).
// Every caller of reportReconcileResult (this function's only caller) is an
// explicit, user-initiated command, so its Reason comes from
// reconcileCommandReasonForState, not reconcileReasonForState — the latter's
// "automatic reconcile..." phrasing belongs to the inline auto-reconcile path
// alone. [LAW:one-source-of-truth] [LAW:composability] one call site for the
// four switch branches that only differ in which state they name.
func recordReconcileDecisionTrace(stderr io.Writer, env environ.Env, ws workspace.Info, command string, state storage.SyncReconcileState, metadata map[string]string) {
	recordSyncTraceLogged(stderr, env, ws, syncTraceRecord{
		Command:   command,
		Decision:  string(state),
		Status:    "ok",
		Reason:    reconcileCommandReasonForState(state),
		BuildNote: resolveBuildStatusNote(time.Now()),
		Metadata:  metadata,
	})
}

// freshReconcileTarget fetches the latest remote and resolves the remote+branch
// the reconcile reads, so the divergence it sees is current rather than stale from
// a prior fetch. ok=false means there is nothing to reconcile against (no remote
// or an empty remote). [LAW:single-enforcer] It resolves the target through the
// shared prologue push/pull/receive use, so the four never disagree.
func freshReconcileTarget(ctx context.Context, stderr io.Writer, env environ.Env, session syncSession, ws workspace.Info) (remote storage.RemoteName, branch string, ok bool, err error) {
	target, err := resolveSyncTarget(ctx, stderr, env, session, ws, "")
	if err != nil {
		return storage.RemoteName{}, "", false, err
	}
	if target.skip != syncTargetReady {
		return storage.RemoteName{}, "", false, nil
	}
	if err := session.syncer.SyncFetch(ctx, target.remote); err != nil {
		return storage.RemoteName{}, "", false, fmt.Errorf("fetch %q before reconcile: %w", target.remote, err)
	}
	markFetchSuccess(stderr, ws, target.remote)
	return target.remote, target.branch, true, nil
}
