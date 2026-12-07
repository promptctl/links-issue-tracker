package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/engine"
	"github.com/promptctl/links-issue-tracker/internal/environ"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/store"
	"github.com/promptctl/links-issue-tracker/internal/telemetry"
	"github.com/promptctl/links-issue-tracker/internal/workspace"
)

const debugSyncBranchEnvVar = "LINKS_DEBUG_DOLT_SYNC_BRANCH"

// firstPushSkipMessage is emitted when lit sync is invoked against a remote
// that advertises no refs at all. This is only a legitimate state during the
// very first push to a brand-new empty repo; in every other situation it
// indicates a real problem (wrong URL, auth failure that ls-remote didn't
// surface as an error, etc.) and must not be silently ignored.
const firstPushSkipMessage = "Skipping lit sync: remote has no refs yet. " +
	"This is normal ONLY for the very first push to a brand-new empty repo. " +
	"If you have pushed to this remote before, this message means something is wrong — " +
	"check the remote URL, credentials, or run `git ls-remote <url>`."

// syncSession is an open sync engine together with the sync capability every
// `lit sync` subcommand needs, resolved once before any handler runs.
//
// The capability is carried as a field rather than re-derived because
// [storage.Sync.Of] is a parser: what it returns is a type that could not have
// existed before the engine was asked, so nothing downstream re-asks and no
// handler can hold an engine it cannot sync with. [LAW:parse-dont-validate]
//
// The engine travels beside it so that `lit sync reconcile` can ask for
// reconcile — a separate capability, because an engine whose arrivals cannot
// conflict offers sync and stops (design.md §sync) — without re-asking for the
// one already in hand.
type syncSession struct {
	engine storage.Store
	syncer storage.Syncer
}

// openSyncSession opens a sync session on the workspace's store. The returned
// close is the caller's to defer; it releases the workspace lock, so a caller
// that drops it strands the lock.
func openSyncSession(ctx context.Context, env environ.Env, stderr io.Writer, ws workspace.Info) (syncSession, func() error, error) {
	return openSyncSessionAt(ctx, env, stderr, ws.DatabasePath, ws.WorkspaceID)
}

// openSyncSessionAt opens the sync engine on an explicit dolt root rather
// than the workspace's own: the on-change mirror pushes from a clone of the
// workspace's store, which is the same database at another path, under the
// same workspace identity. [LAW:one-type-per-behavior] one opener, the path
// is data.
func openSyncSessionAt(ctx context.Context, env environ.Env, stderr io.Writer, databasePath, workspaceID string) (syncSession, func() error, error) {
	st, syncer, err := openSyncEngineAt(ctx, env, stderr, engine.Sync, databasePath, workspaceID)
	if err != nil {
		return syncSession{}, nil, err
	}
	return syncSession{engine: st, syncer: syncer}, func() error {
		reportEventValues(ctx, "reroot.follows", syncer.FollowedReRoots())
		reportEventValues(ctx, "collection.records", syncer.Collections())
		reportCompactionPasses(ctx, syncer)
		reportEventValues(ctx, "reroot.declines", syncer.DeclinedReRoots())
		reportEventValues(ctx, "reroot.cuts_not_found", syncer.CutsNotFound())
		reportEventValues(ctx, "fork_point.records", syncer.ForkPointRecords())
		reportEventValues(ctx, "fetch.pruned", syncer.PrunedRefs())
		reportEventValues(ctx, "remote.removals", syncer.RemoteRemovals())
		reportEventValues(ctx, "reconcile.bases", syncer.ReconcileBases())
		reportSnapshotPrunes(ctx, stderr, syncer)
		reportStrandedWrites(ctx, st)
		reportScratchDeletes(ctx, st)
		reportEventValues(ctx, "settled_last.writes", syncer.SettledLastWrites())
		reportEventValues(ctx, "history_bound.records", syncer.HistoryBounds())
		reportStampCorrections(ctx, st)
		return st.Close()
	}, nil
}

// openSyncEngineAt is the one place a sync engine is opened and its
// capability resolved. [LAW:single-enforcer] A sync session wraps it with the
// close that reports what the engine did; the backstop wraps it with a close
// that reports its passes. The mode is the hold the caller needs, and is data.
func openSyncEngineAt(ctx context.Context, env environ.Env, stderr io.Writer, mode engine.Mode, databasePath, workspaceID string) (storage.Store, storage.Syncer, error) {
	st, err := engine.Open(ctx, env, stderr, mode, databasePath, workspaceID)
	if err != nil {
		return nil, nil, err
	}
	syncer, err := storage.Sync.Of(st)
	if err != nil {
		// An engine that cannot sync cannot serve any subcommand of this
		// family, so it is refused here rather than at each verb — and the
		// store is closed because no engine is returned to close it.
		// [LAW:no-silent-failure]
		return nil, nil, errors.Join(err, st.Close())
	}
	return st, syncer, nil
}

// reportStampCorrections appends st's account of the clock readings history
// held back to the event, one occurrence per store the invocation wrote
// through: a sync can open more than one, and a reconcile's resolved prose is
// where a slow clock is most likely corrected. [LAW:nothing-unseen]
func reportStampCorrections(ctx context.Context, st storage.StampReporter) {
	telemetry.Append(ctx, "store.stamp_corrections", st.StampCorrections().EventValue())
}

// reportSnapshotPrunes prints every recovery-snapshot prune a reconcile landing
// could not finish and puts every prune on the event, one occurrence per
// landing. The store records them and prints nothing, as downgrade's store
// does. [LAW:single-enforcer] the one place a reconcile's prune is reported.
// [LAW:nothing-unseen]
func reportSnapshotPrunes(ctx context.Context, stderr io.Writer, syncer storage.Syncer) {
	prunes := syncer.SnapshotPrunes()
	for _, prune := range prunes {
		if prune.Err != nil {
			fmt.Fprintf(stderr, "lit: could not prune old recovery snapshots (what the reconcile landed is kept): %v\n", prune.Err)
		}
	}
	reportEventValues(ctx, "reconcile.snapshot_prunes", prunes)
}

// reportCompactionPasses puts syncer's compaction passes on the event when it
// looked for one owed: [] is a look that owed nothing, and no key is no look.
// [LAW:single-enforcer] the one place the key is written, for a sync session
// and the backstop alike. [LAW:nothing-unseen]
func reportCompactionPasses(ctx context.Context, syncer storage.Syncer) {
	if passes, looked := syncer.CompactionPasses(); looked {
		reportEventValues(ctx, "compaction.passes", passes)
	}
}

// reportStrandedWrites puts st's stranded-writes commits on the event when it
// looked for any: [] is a look that found none, and no key is no look, unlike
// a sync session's other lists, since a sync session that never reaches a
// freshness check never looks. [LAW:single-enforcer] the one place the key is
// written, for a sync session and any other command alike. [LAW:nothing-unseen]
func reportStrandedWrites(ctx context.Context, st storage.StrandedWritesReporter) {
	if commits, looked := st.StrandedWritesCommits(); looked {
		reportEventValues(ctx, "stranded_writes.commits", commits)
	}
}

// reportScratchDeletes puts st's deletes of scratch branches on the event when
// anything looked for one, as reportStrandedWrites does: [] is a look that
// found none, and no key is no look. A batch's sweep at its start is what
// finds the branch an import killed partway left, so a killed import shows on
// the next import's event as an orphan. [LAW:single-enforcer] the one place
// the key is written. [LAW:nothing-unseen]
func reportScratchDeletes(ctx context.Context, st storage.ScratchDeleteReporter) {
	if deletes, looked := st.ScratchDeletes(); looked {
		reportEventValues(ctx, "scratch.deletes", deletes)
	}
}

// reportEventValues appends one value per item to the event's occurrences
// under key: what a sync session's engine did, each item once, in the order it
// happened. A session that did none of it leaves the list empty but present,
// so "none happened" reads apart from "nothing looked". Every sync session
// closes through openSyncSessionAt, so no entry point has to remember to.
// [LAW:nothing-unseen] [LAW:single-enforcer]
func reportEventValues[T interface{ EventValue() map[string]any }](ctx context.Context, key string, items []T) {
	values := make([]any, len(items))
	for i, item := range items {
		values[i] = item.EventValue()
	}
	telemetry.Append(ctx, key, values...)
}

// syncScope is what a sync leaf's work runs against: the workspace plus the
// open sync session. It is the ACQUIRED half of a sync command — which is why a
// sync leaf's declaration cannot see it, and why asking one for help opens no
// sync store. [LAW:effects-at-boundaries]
type syncScope struct {
	ws      workspace.Info
	session syncSession
}

// The sync family's leaf shapes, over syncScope rather than the bare workspace.
type (
	syncLeaf   = leaf[syncScope]
	syncLeafFn = func() syncLeaf
)

// withSyncStore adapts a sync leaf to the workspace family shape, owning the
// sync store's open/close lifecycle so no handler manages it.
// [LAW:no-ambient-temporal-coupling] The declaration passes straight through —
// only the WORK is wrapped, so the store opens after the parse that a help
// request never gets past (links-cli-1lxr).
func withSyncStore(declare syncLeafFn) wsLeafFn {
	return func() wsLeaf {
		l := declare()
		return adaptLeaf[syncScope, workspace.Info](l, func(ctx context.Context, inv Invocation, ws workspace.Info, positional []string) error {
			return runWithSyncSession(ctx, inv, ws, func(ctx context.Context, session syncSession) error {
				return l.work(ctx, inv, syncScope{ws: ws, session: session}, positional)
			})
		})
	}
}

// runWithSyncSession opens the workspace's sync session, runs work in it,
// and closes it, measuring the store: the acquisition of every command that
// works in the sync open — the `lit sync` family, and the remote downgrade
// and the lift, whose open must not migrate. [LAW:single-enforcer] one
// acquisition, so no command opens a sync session without its close reporting
// what the engine did.
func runWithSyncSession(ctx context.Context, inv Invocation, ws workspace.Info, work func(ctx context.Context, session syncSession) error) error {
	session, closeStore, err := openSyncSession(ctx, inv.Env, inv.Stderr, ws)
	if err != nil {
		recordUnopened(ctx, inv, err)
		// The open boundary stamps holder contention so Run's trace can
		// tell a starved OPEN from a handler-traced mid-command contention.
		return markEngineOpenContention(err, ws)
	}
	return runThenMeasure(ctx, ws.DatabasePath, closeStore, func() error {
		reportOpenMigration(ctx, inv.Stderr, storage.OpenMigration(session.engine))
		before := readConfig(ctx, inv.Env, session.engine)
		err := work(ctx, session)
		recordSyncConfig(ctx, inv.Stderr, inv.Env, before, readConfig(ctx, inv.Env, session.engine))
		return err
	})
}

var syncFamily = commandFamily[wsSubcommand]{
	usage: "usage: lit sync <status|remote|fetch|pull|push|compact|reconcile|forget-writer> ...",
	subcommands: []subcommandRow[wsSubcommand]{
		{name: "status", payload: wsSubcommand{declare: withSyncStore(syncStatusLeaf)}},
		{name: "remote", nestedUsage: syncRemoteFamily.usage, payload: wsSubcommand{nested: &syncRemoteFamily}},
		{name: "fetch", payload: wsSubcommand{declare: withSyncStore(syncFetchLeaf)}},
		{name: "pull", payload: wsSubcommand{declare: withSyncStore(syncPullLeaf)}},
		{name: "push", payload: wsSubcommand{declare: withSyncStore(syncPushLeaf)}},
		{name: "compact", payload: wsSubcommand{declare: withSyncStore(syncCompactLeaf)}},
		// The bare `lit sync reconcile` is the reconcile action itself; a
		// subcommand name routes into the family instead.
		{name: "reconcile", nestedUsage: reconcileFamily.usage, payload: wsSubcommand{
			nested: &reconcileFamily,
			bare:   withSyncStore(syncReconcileShowLeaf),
		}},
		{name: "forget-writer", payload: wsSubcommand{declare: withSyncStore(syncForgetWriterLeaf)}},
	},
}

// syncForgetWriterLeaf drops a gone checkout's row from the remote's writer
// record (store.SyncForgetWriter): a checkout that never writes again never
// rewrites its own row, so a row the gate cannot judge, or one naming a lit
// behind a contract, would hold that contract until it aged out. The remote
// is resolved and fetched first (requireLivePushTarget), and the delete lands
// on its head by a leased push.
func syncForgetWriterLeaf() syncLeaf {
	fs := newCobraFlagSet("sync forget-writer")
	remote := fs.String("remote", "", "Remote name (defaults to upstream remote, then single configured remote)")
	const usage = "usage: lit sync forget-writer <workspace id> [--remote <name>]"
	return syncLeaf{fs: fs, positionals: 1, usage: usage, work: func(ctx context.Context, inv Invocation, scope syncScope, positional []string) error {
		if len(positional) != 1 {
			return UsageError{Message: usage}
		}
		writer := strings.TrimSpace(positional[0])
		command := []string{"sync", "forget-writer", writer}
		target, err := requireLivePushTarget(ctx, inv, scope.ws, scope.session, strings.TrimSpace(*remote), command)
		if err != nil {
			return err
		}
		// A forget the remote took is reported whatever failed after it.
		// [LAW:no-silent-failure]
		forgot, err := scope.session.syncer.SyncForgetWriter(ctx, target.remote, target.branch, writer)
		if forgot.Head == "" {
			return err
		}
		telemetry.Set(ctx, "writer_record.forgot", writer)
		_, printErr := fmt.Fprintf(inv.Stdout, "forgot writer %s on %s/%s\n", writer, target.remote, target.branch)
		return errors.Join(err, printErr)
	}}
}

var syncRemoteFamily = commandFamily[wsSubcommand]{
	usage: "usage: lit sync remote ls",
	subcommands: []subcommandRow[wsSubcommand]{
		{name: "ls", payload: wsSubcommand{declare: withSyncStore(syncRemoteLsLeaf)}},
	},
}

func syncRemoteLsLeaf() syncLeaf {
	fs := newCobraFlagSet("sync remote ls")
	return syncLeaf{fs: fs, positionals: 0, work: func(ctx context.Context, inv Invocation, scope syncScope, positional []string) error {
		ws, session := scope.ws, scope.session
		syncState, err := readSyncRemoteState(ctx, session, ws)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(
			inv.Stdout,
			"git=%d dolt=%d added=%d updated=%d removed=%d refused=%d\n",
			len(syncState.gitRemotes),
			len(syncState.doltRemotes),
			len(syncState.plan.add),
			len(syncState.plan.update),
			len(syncState.plan.remove),
			len(syncState.plan.refused),
		)
		if err != nil {
			return err
		}
		// A refused remote is named with its remedy, since nothing syncs with
		// it until its name or URL is put right. [LAW:no-silent-failure]
		for _, refusal := range syncState.plan.refused {
			if _, err := fmt.Fprintf(inv.Stdout, "refused: %s\n", refusal); err != nil {
				return err
			}
		}
		return nil
	}}
}

func syncFetchLeaf() syncLeaf {
	fs := newCobraFlagSet("sync fetch")
	remote := fs.String("remote", "", "Remote name (defaults to upstream remote, then single configured remote)")
	verbose := fs.Bool("verbose", false, "Include detailed remote output")
	return syncLeaf{fs: fs, positionals: 0, work: func(ctx context.Context, inv Invocation, scope syncScope, positional []string) error {
		ws, session := scope.ws, scope.session
		if err := syncDoltRemotesFromGit(ctx, session, ws); err != nil {
			// A could-not-attempt failure (git-remote reconciliation itself failed,
			// before any fetch was even tried) is still a decision this command
			// reached — trace it, matching the coverage recordMirrorTraceError/
			// recordReceiveError give this same failure class on the mirror/receive
			// paths. [LAW:no-silent-failure]
			recordSyncCommandTrace(inv.Stderr, inv.Env, ws, "lit sync fetch", "error", err, nil)
			return err
		}
		// [LAW:one-source-of-truth] the remote every sync verb selects.
		syncable, ok, err := workspaceSyncRemote(ctx, ws, *remote)
		if err != nil {
			recordSyncCommandTrace(inv.Stderr, inv.Env, ws, "lit sync fetch", "error", err, nil)
			return err
		}
		if !ok {
			// Said in every mode: the staleness banner sends people here, and a
			// fetch that silently fetched nothing would leave them stale with no
			// sign why. [LAW:no-silent-failure]
			recordSyncCommandTrace(inv.Stderr, inv.Env, ws, "lit sync fetch", string(syncTargetNoRemote), nil, nil)
			_, err := fmt.Fprintln(inv.Stdout, "skipped sync fetch: no eligible git remote; name one with --remote")
			return err
		}
		remoteName := syncable.Name()
		empty, err := remoteEmpty(ctx, inv.Stderr, inv.Env, ws, syncable)
		if err != nil {
			recordSyncCommandTrace(inv.Stderr, inv.Env, ws, "lit sync fetch", "error", err, map[string]string{"remote": remoteName.String()})
			return err
		}
		if empty {
			recordSyncCommandTrace(inv.Stderr, inv.Env, ws, "lit sync fetch", string(syncTargetRemoteEmpty), nil, map[string]string{"remote": remoteName.String()})
			_, err := fmt.Fprintln(inv.Stdout, firstPushSkipMessage)
			return err
		}
		err = fetchAndFollow(ctx, inv.Stderr, inv.Env, session, ws, remoteName)
		recordSyncCommandTrace(inv.Stderr, inv.Env, ws, "lit sync fetch", "fetched", err, map[string]string{"remote": remoteName.String()})
		if err != nil {
			return err
		}
		if !*verbose {
			_, err := fmt.Fprintln(inv.Stdout, "fetched")
			return err
		}
		_, err = fmt.Fprintf(inv.Stdout, "fetched %s\n", remoteName)
		return err
	}}
}

// fetchAndFollow is `lit sync fetch`'s work, traced by its caller as one
// decision: fetch remote, then follow a re-root on the remote and branch the
// freshness reads report on (freshnessSyncTarget), so none of them reports
// that re-root as a divergence. The follow is for those reads alone, so it
// targets what they read whichever remote was fetched, and contacts no
// network: a workspace with no sync remote, one Dolt cannot hold, or none
// whose default branch is known here, has no freshness a re-root could
// misreport, and follows nothing.
func fetchAndFollow(ctx context.Context, stderr io.Writer, env environ.Env, session syncSession, ws workspace.Info, remote storage.RemoteName) error {
	if err := session.syncer.SyncFetch(ctx, remote); err != nil {
		return err
	}
	markFetchSuccess(stderr, ws, remote)
	syncRemote, branch, ok, err := freshnessSyncTarget(ctx, env, ws)
	// Only a branch nothing here names, or a remote lit cannot sync with,
	// skips the follow; a record that would name the branch but cannot be
	// read is not that error, and fails the fetch.
	notKnown, refused := syncBranchNotKnownError{}, storage.RefusedRemoteError{}
	if errors.As(err, &notKnown) || errors.As(err, &refused) || (err == nil && !ok) {
		return nil
	}
	if err != nil {
		return err
	}
	return session.syncer.SyncFollowReRoot(ctx, syncRemote, branch, storage.SyncEntryFetch)
}

func syncPullLeaf() syncLeaf {
	fs := newCobraFlagSet("sync pull")
	remote := fs.String("remote", "", "Remote name (defaults to upstream remote, then single configured remote)")
	verbose := fs.Bool("verbose", false, "Include detailed remote output")
	return syncLeaf{fs: fs, positionals: 0, work: func(ctx context.Context, inv Invocation, scope syncScope, positional []string) error {
		ws, session := scope.ws, scope.session
		progressf(inv.Stderr, "sync pull", "starting: reconciling remotes and resolving the sync source")
		target, err := resolveSyncTarget(ctx, inv.Stderr, inv.Env, session, ws, *remote)
		if err != nil {
			// A could-not-attempt failure — traced like every other decision this
			// command reaches, matching the coverage recordMirrorTraceError/
			// recordReceiveError give this same failure class on the mirror/receive
			// paths. [LAW:no-silent-failure]
			recordSyncCommandTrace(inv.Stderr, inv.Env, ws, "lit sync pull", "error", err, target.traceMetadata())
			return err
		}
		if target.skip != syncTargetReady {
			// traceMetadata is nil before a remote was selected, so the no-remote and
			// empty-remote skips trace exactly what resolution established.
			recordSyncCommandTrace(inv.Stderr, inv.Env, ws, "lit sync pull", string(target.skip), nil, target.traceMetadata())
			// A pull with nothing to pull from says which skip, under the
			// state's key; there was no settle, so no base. [LAW:nothing-unseen]
			telemetry.Set(ctx, "pull.state", string(target.skip))
			// [LAW:dataflow-not-control-flow] exception: explicit no-remote policy requires suppressing sync side effects when remote resolution yields empty input.
			return printSyncPullOutcome(inv.Stdout, syncPullOutcome{skip: target.skip, remote: target.remote}, *verbose)
		}
		remoteName, resolvedBranch := target.remote, target.branch
		progressf(inv.Stderr, "sync pull", "pulling lit data from %s/%s (transfer and apply may take a moment)", remoteName, resolvedBranch)
		result, err := session.syncer.SyncPull(ctx, remoteName, resolvedBranch)
		pullTraceMetadata := map[string]string{"remote": remoteName.String(), "sync_branch": resolvedBranch}
		if err != nil {
			recordSyncCommandTrace(inv.Stderr, inv.Env, ws, "lit sync pull", "error", err, pullTraceMetadata)
			// An explicit pull is not best-effort: a fetch or reconcile failure is
			// surfaced as a command error, not swallowed the way the background
			// receive tolerates a transient hiccup. [LAW:no-silent-failure] A remote
			// schema ahead of this binary surfaces as the one sync-failure contract
			// (exit ExitValidation as the schema-ahead refusal it wraps, naming
			// `lit upgrade`), not the raw store refusal, and pages the owner.
			return surfaceSyncFailure(ctx, inv.Stderr, inv.Env, ws, heldOwnerConfig(ctx, inv.Env, session.engine), err)
		}
		// SyncPull succeeding means its internal SyncReceive fetched the remote
		// successfully (the fetch is the first step of every outcome branch below),
		// so this is a real "we talked to the remote" moment regardless of state.
		markFetchSuccess(inv.Stderr, ws, remoteName)
		pullTraceMetadata["state"] = string(result.State)
		pullTraceMetadata["base"] = string(result.Base)
		// The pull's decision and the base it settled from land on the event,
		// so a landing across a fork point reads apart from a fast-forward
		// along shared history. [LAW:nothing-unseen]
		telemetry.Set(ctx, "pull.state", string(result.State))
		telemetry.Set(ctx, "pull.base", string(result.Base))
		// The remote head's schema when it is ahead of this binary, 0 otherwise,
		// and why this binary may or may not write it: what the settle learned
		// about the remote, beside how it settled.
		telemetry.Set(ctx, "pull.remote_schema_ahead", result.RemoteOperability.SchemaAhead())
		for key, value := range result.RemoteOperability.EventRecord("pull.remote_") {
			telemetry.Set(ctx, key, value)
		}
		remoteHeadTrace(pullTraceMetadata, result.RemoteOperability)
		// A held free-text conflict is a non-transient divergence the agent must
		// resolve: it routes through the one sync-failure contract and is RETURNED, so
		// the command exits ExitConflict — the same exit `lit sync reconcile` gives for
		// the identical state, rather than a stdout line under a success exit. Every
		// other pull outcome is rendered by the outcome printer. [LAW:single-enforcer]
		if failure, held := syncFailureFromPull(remoteName, resolvedBranch, result, time.Now()); held {
			recordSyncHeldTrace(inv.Stderr, inv.Env, ws, "lit sync pull", failure, pullTraceMetadata)
			// A held pull is a detection moment: the owner hears out-of-band, the day
			// it happens, not through later archaeology (links-sync-pgct.4).
			notifyOwnerForFailure(ctx, inv.Stderr, inv.Env, ws, heldOwnerConfig(ctx, inv.Env, session.engine), failure.Failure)
			return failure
		}
		replayMetadata(pullTraceMetadata, result.Replayed, result.ReplayedRows)
		settleMetadata(pullTraceMetadata, result.Landing, result.WriterRecord)
		recordSyncCommandTrace(inv.Stderr, inv.Env, ws, "lit sync pull", string(result.State), nil, pullTraceMetadata)
		// A pull that completed without a held state converged (or found nothing to
		// converge): the divergence episode, if one was notified, is over, and the
		// remote-schema episode too when the settle read the head within support.
		endSettleEndedEpisodes(inv.Stderr, ws, result.RemoteOperability)
		return printSyncPullOutcome(inv.Stdout, syncPullOutcome{remote: remoteName, branch: resolvedBranch, state: result.State, landing: result.Landing}, *verbose)
	}}
}

// syncFailureFromPull builds the sync-failure contract for a pull outcome the
// agent must resolve, or held=false for an outcome the outcome printer renders. Three
// pull outcomes are agent-actionable this way: a held free-text conflict, a
// no-common-ancestor divergence, and an id naming two different tickets — none
// transient, all routed through the one contract so the exit code and the block
// match `lit sync reconcile`. A hard pull error is already surfaced as a returned
// error upstream. It is a mostly-pure mapping — the clock is supplied as an
// argument, so the contract SHAPE is unit-testable without a live store — but it
// also reads this binary's build identity via resolveBuildStatusNote (link-time
// version vars plus the embedded migration registry), so it is not safe to
// memoize or assume side-effect-free.
// [LAW:dataflow-not-control-flow]
func syncFailureFromPull(remote storage.RemoteName, branch string, result storage.SyncPullResult, now time.Time) (SyncFailureError, bool) {
	base := SyncFailure{
		Remote:    remote.String(),
		Branch:    branch,
		Ahead:     result.Ahead,
		Behind:    result.Behind,
		Age:       ageFromOldestDivergedUnix(result.OldestDivergedUnix, now),
		BuildNote: resolveBuildStatusNote(now),
	}
	switch result.State {
	case storage.SyncPullProsePending:
		base.Class = syncFailureProseHeld
		base.Fields = result.Pending
		return SyncFailureError{Failure: base}, true
	case storage.SyncPullUnrelated:
		base.Class = syncFailureUnrelatedHistories
		base.Inventory = result.Unrelated
		return SyncFailureError{Failure: base}, true
	case storage.SyncPullIDCollision:
		base.Class = syncFailureIDCollision
		base.Collisions = result.Collisions
		return SyncFailureError{Failure: base}, true
	default:
		return SyncFailureError{}, false
	}
}

// runSyncCompact reclaims local storage without contacting any remote. It is
// the explicit, schedulable form of the maintenance the backstop performs on a
// threshold, and the only way to reach the deep pass on demand.
//
// It deliberately requires no remote: a solo workspace that never pushes is
// exactly the one with nothing else to collect its store, and gating
// maintenance on a remote would leave that workspace no path at all.
func syncCompactLeaf() syncLeaf {
	fs := newCobraFlagSet("sync compact")
	full := fs.Bool("full", false, "Rewrite the old generation too — reclaims what earlier passes archived, at a cost proportional to the whole store")
	return syncLeaf{fs: fs, positionals: 0, work: func(ctx context.Context, inv Invocation, scope syncScope, positional []string) error {
		ws, session := scope.ws, scope.session
		// [LAW:dataflow-not-control-flow] The flag selects a depth value; there is
		// one compaction call, not one per depth.
		mode := storage.GCNewGen
		if *full {
			mode = storage.GCFull
		}

		outcome, err := session.syncer.SyncCompact(ctx, mode)
		if err != nil {
			// The depth rides along here too: a scheduled deep pass that keeps
			// failing is indistinguishable in the trail from a failing shallow one
			// unless the record says which was asked for, and the exit code that
			// would have said so is not durable. [LAW:no-silent-failure]
			//
			// It comes off the OUTCOME rather than from the local mode, even though
			// this command knows the depth it asked for. The engine reports the
			// depth it attempted, and it also reports a pass that ran and then hit a
			// failure — which this call site cannot see and would record as a bare
			// error. Handing the recorder the local mode would leave two places
			// spelling one fact. [LAW:one-source-of-truth]
			recordCompactFailure(inv.Stderr, inv.Env, ws, syncCompactTraceCommand, outcome, err)
			return err
		}
		// Recorded before the write, so a stdout that has gone away cannot erase the
		// record of a pass that really ran. Every sibling here traces success as
		// well as failure, and the backstop traces its own, so a compact that stayed
		// silent on success would split "when did compaction last succeed" across
		// two half-populated trails — the manual one holding only failures, the
		// automatic one only successes. [LAW:one-source-of-truth]
		//
		// The depth and the reclaim ride along because a shallow pass and a deep one
		// answer different questions later, and the trail cannot recover either once
		// the outcome is gone. This records through the same seam the automatic pass
		// uses, so the two cannot describe one event differently — only the command
		// name distinguishes them. [LAW:one-source-of-truth]
		recordCompactionSuccess(inv.Stderr, inv.Env, ws, syncCompactTraceCommand, outcome)
		// The engine reports what it reclaimed in its own vocabulary; this renders
		// that account rather than re-deriving it from a storage layout the command
		// layer has no business reading. [LAW:decomposition]
		//
		// The write's own failure is the command's failure, as in every sibling
		// handler: a store that was compacted but could not say so is not a
		// successful run. [LAW:no-silent-failure]
		_, err = fmt.Fprintf(inv.Stdout, "compacted (%s): %s\n", outcome.Depth, outcome.Detail)
		return err
	}}
}

func syncPushLeaf() syncLeaf {
	fs := newCobraFlagSet("sync push")
	remote := fs.String("remote", "", "Remote name (defaults to upstream remote, then single configured remote)")
	setUpstream := fs.Bool("set-upstream", false, "Pass -u to dolt push")
	force := fs.Bool("force", false, "Replace the remote head this checkout last fetched (a lease on it; refused if the remote moved or the branch was never fetched here)")
	verbose := fs.Bool("verbose", false, "Include detailed remote output")
	return syncLeaf{fs: fs, positionals: 0, work: func(ctx context.Context, inv Invocation, scope syncScope, positional []string) error {
		return pushLiveStore(ctx, inv, scope.ws, scope.session, strings.TrimSpace(*remote), livePushOptions{command: syncPushCommand, setUpstream: *setUpstream, force: *force, verbose: *verbose})
	}}
}

// syncPushCommand is `lit sync push`'s own argv after `lit`, as its traces
// and the on-change mirror's name it.
var syncPushCommand = []string{"sync", "push"}

// livePushOptions is what the command running a live-store push adds to it:
// the command's argv after `lit`, which every trace the push records names,
// and `lit sync push`'s flags.
type livePushOptions struct {
	// command is the invoking command's argv after `lit`, before the remote:
	// `sync push`, `downgrade --schema 7`, `upgrade`. The push appends the
	// resolved remote and its flags. [LAW:nothing-unseen] a trace names the
	// command the user ran, not the push it ran through.
	command     []string
	setUpstream bool
	force       bool
	verbose     bool
}

// requireLivePushTarget resolves the remote a command is about to change the
// live store for, fetches it, and refuses the command while the store is
// untouched when the push would not land: a remote with nothing on it, which
// the push would skip, or one holding commits this backlog lacks, which would
// refuse the push as diverged and leave a held or lifted backlog to merge
// across a schema gap. A name no git remote carries is resolution's own
// error. The push resolves the target and fetches again (performSyncPush),
// under its own completion marker; this runs them first, a second resolution
// and fetch on a command an operator runs by hand, so a hold or a lift is
// committed only for a push that has somewhere to land.
// [LAW:no-ambient-temporal-coupling] the store changes after the target is
// known, not before. [LAW:single-enforcer] resolveSyncTarget is the one
// resolution and SyncFreshness the one divergence read; this asks them, it
// decides nothing itself.
//
// It returns the target it resolved, which the caller names from then on:
// remote is "" when the command named none, and resolution picks the sync
// remote.
func requireLivePushTarget(ctx context.Context, inv Invocation, ws workspace.Info, session syncSession, remote string, command []string) (syncTarget, error) {
	target, err := resolveSyncTarget(ctx, inv.Stderr, inv.Env, session, ws, remote)
	if err != nil {
		return syncTarget{}, err
	}
	if target.skip != syncTargetReady {
		// The remote the command named, else the one resolution picked, else
		// the sync remote it found none for.
		named := cmp.Or(remote, target.remote.String(), "the sync remote")
		return syncTarget{}, model.ValidationError{Message: fmt.Sprintf("%s: %s has no backlog to push to (%s); this backlog is changed only for a push that lands", formatCommand(command), named, target.skip)}
	}
	if err := session.syncer.SyncFetch(ctx, target.remote); err != nil {
		return syncTarget{}, err
	}
	fresh, err := session.syncer.SyncFreshness(ctx, target.remote, target.branch)
	if err != nil {
		return syncTarget{}, err
	}
	if fresh.Behind > 0 {
		return syncTarget{}, model.ValidationError{Message: fmt.Sprintf("%s: %s/%s holds %d commit(s) this backlog lacks, so the push would be refused as diverged; run `lit sync pull --remote %s` first, then this command", formatCommand(command), target.remote, target.branch, fresh.Behind, target.remote)}
	}
	return target, nil
}

// pushLiveStore is the push of the live store's HEAD to remote, as `lit sync
// push` runs it, for every command that pushes from the live store: `lit sync
// push` itself, `lit downgrade --remote` with its held head, and `lit upgrade
// --remote` with its lifted one. [LAW:single-enforcer] one live push, so each
// gets the one sync-failure contract, trace, and advertisement proof.
func pushLiveStore(ctx context.Context, inv Invocation, ws workspace.Info, session syncSession, remote string, options livePushOptions) error {
	// This push answers for every mutation committed before this engine
	// session opened: clear the mirror-pending marker so their commands (and
	// later ones observing it) stop counting on a further mirror. Sound only
	// because session IS the live path's one read-write engine — every
	// command that could have observed the marker committed and closed before
	// this session opened, so its commit is inside this push's HEAD. Cleared
	// at entry, not on success: if the attempt then skips or fails, that
	// ending is loudly recorded, and the next mutation re-claims and re-spawns
	// rather than a stale "covered" promise papering over a push that never
	// landed.
	// [LAW:no-ambient-temporal-coupling]
	clearMirrorPending(inv.Stderr, ws)
	// [LAW:decomposition] The explicit `lit sync push` (and the pre-push hook it
	// backs) compacts atomically with the push; the on-change mirror pushes
	// without compaction. The choice is the push step passed as a value, so
	// performSyncPush has no compaction branch and a skipped push never compacts.
	outcome, err := performSyncPush(ctx, ctx, inv.Stderr, inv.Env, session, ws, remote, options.command, options.setUpstream, options.force, session.syncer.SyncCompactAndPush)
	if err != nil {
		// A could-not-attempt failure (performSyncPush returned before reaching
		// its own trace-recording push attempt) — traced here, matching the
		// coverage recordMirrorTraceError already gives this exact failure class on
		// the on-change mirror path that shares performSyncPush.
		// [LAW:no-silent-failure]
		recordSyncCommandTrace(inv.Stderr, inv.Env, ws, formatCommand(options.command), "error", err, nil)
		return err
	}
	// [LAW:no-silent-failure] The push error surfaces as the command's exit
	// status only after its trace has been recorded inside performSyncPush —
	// the skipped/ok outcome is never printed over a failed push.
	recordPushedAdvertisement(inv.Stderr, ws, outcome.proven)
	if outcome.pushErr != nil {
		// A raise the remote took prints before the failure after it: the
		// contracting push announces itself whatever failed after it.
		// [LAW:no-silent-failure]
		printErr := printContractLines(inv.Stdout, outcome, options.verbose)
		// A push's schema refusals (ceiling, raise, lowering) and a push
		// refused over a peer's commits surface as the one sync-failure
		// contract rather than the raw non-fast-forward/refusal string; the
		// last exits 5 naming the pull that merges the peer's commits. A
		// remote head this binary may not write is no push refusal: a push at
		// the remote's own schema lands, and the reconcile that pull runs is
		// what refuses it. [LAW:single-enforcer]
		// A contract line that failed to print joins the push's failure and
		// never replaces it: the exit code is the push's.
		return errors.Join(asSyncFailure(outcome.pushErr), printErr)
	}
	return printSyncPushOutcome(inv.Stdout, outcome, options.verbose)
}

// syncPushOutcome is the result of one push attempt, independent of CLI
// presentation. [LAW:decomposition] Reconciling remotes, resolving
// remote+branch, pushing, and recording the trace are one part; flag parsing
// and outcome rendering are another. The `lit sync push` command and the
// on-change cadence owner both consume this one orchestration so their push
// behavior cannot drift. [LAW:single-enforcer]
type syncPushOutcome struct {
	// skip is the typed no-op discriminator: syncTargetReady means the push ran
	// (or failed running — see pushErr); a non-empty skip names why it did not.
	// [LAW:types-are-the-program] "skipped" and its reason are one fact; the
	// skip carries both. [LAW:one-source-of-truth]
	skip    syncTargetSkip
	remote  storage.RemoteName
	branch  string
	message string // the engine's verbatim push output; empty on a skip
	// maintenance is what the engine reclaimed locally while servicing this
	// push, rendered as its own line so message stays the engine's verbatim
	// push output. [LAW:one-source-of-truth]
	maintenance string
	head        string // the commit the push sent as HEAD; empty on a skip or a failure
	// reRoot is how far the push's history bound got its re-root toward the
	// remote (SyncPushResult.Bound.Publication); ReRootNotPushed when the
	// bound wrote none.
	reRoot storage.ReRootPublication
	// proven is the advertisement this push proved it left the remote showing
	// (provePushedAdvertisement); zero when it proved none.
	proven remoteAdvertisement
	// receiveMerges is whether this workspace's config runs the automatic
	// receive that merges the peer's commits a refused push was refused over;
	// false when the attempt did not reach the push.
	receiveMerges bool
	// contract is what the push did about the contract its lit carries
	// pending (SyncPushResult.Contract), set even when the push then failed.
	contract storage.ContractStep
	// remoteNamed is whether the command named its remote, so the undo of a
	// contract it raised names that remote too.
	remoteNamed bool
	traceErr    error
	pushErr     error // the push failure; the trace is already recorded when set
}

// syncPushStep is the push the orchestrator runs once it has resolved the
// remote and branch — store.Store.SyncPushFromClone (the mirror's push from
// its clone) or store.Store.SyncCompactAndPush (compact + push, atomic). Each
// keeps the history bound of a push it landed, inside window, under the run's
// history bound taken from boundLifetime. [LAW:dataflow-not-control-flow]
// The variant is a value the caller supplies, so performSyncPush carries no
// compaction branch and never compacts a push it skips.
type syncPushStep func(ctx, boundLifetime context.Context, remote storage.RemoteName, branch string, window storage.BoundWindow, setUpstream, force bool) (storage.SyncPushResult, error)

// syncPushTraceMetadata is everything the durable record says about one push
// attempt beyond its decision: where it went, what the engine said, what local
// maintenance rode along, and what went wrong.
//
// It is a function rather than a block inside performSyncPush because that is
// what makes the question "does the trace carry this?" answerable. Inline, the
// only way to ask would be to stand up a workspace, a ref-carrying remote and a
// live engine session and drive a real push. [LAW:decomposition] a job with no
// name has no test.
func syncPushTraceMetadata(remoteName storage.RemoteName, syncBranch string, result storage.SyncPushResult, pushErr error) map[string]string {
	metadata := map[string]string{
		"remote":      remoteName.String(),
		"sync_branch": syncBranch,
	}
	if message := strings.TrimSpace(result.Message); message != "" {
		metadata["message"] = message
	}
	// The prune's report reaches the durable trace as well as stdout, because
	// this command backs the pre-push hook, and in a hook stdout is routinely
	// swallowed or never watched. A refusal that exists to be loud reaching only
	// a stream nobody reads is the failure it was written to prevent.
	// [LAW:no-silent-failure]
	if maintenance := strings.TrimSpace(result.Maintenance); maintenance != "" {
		metadata["maintenance"] = maintenance
	}
	if head := strings.TrimSpace(result.Head); head != "" {
		metadata["head"] = head
	}
	// A superseded push is a landed goal with a rejected attempt inside it;
	// the rejection is kept in the record, under its own key, so the trail
	// shows the race and not a push that quietly succeeded.
	// [LAW:no-silent-failure]
	if result.Superseded != nil {
		metadata["superseded"] = result.Superseded.Error()
	}
	// Why a landed push carries no advertisement proof, and whether the
	// remote may carry the bound's re-root in the pushed head's place.
	// [LAW:nothing-unseen]
	if bound := result.Bound; bound.Publication != storage.ReRootNotPushed {
		metadata["after_push"] = fmt.Sprintf("the history bound wrote re-root %s of %s after the push: %s", bound.ReRooted.Head, bound.Head, bound.Publication)
	}
	// What the push did about a pending contract, failed push included: a
	// raise the remote took is in the record whatever came after it.
	// [LAW:nothing-unseen]
	if step := result.Contract; step.Outcome != storage.ContractNone {
		metadata["contract"] = string(step.Outcome)
		metadata["contract_schema"] = strconv.FormatInt(step.Schema, 10)
		if step.LockedOutThrough != "" {
			metadata["contract_locked_out_through"] = step.LockedOutThrough
		}
		var kinds []string
		for _, hold := range step.Holds {
			kinds = append(kinds, string(hold.Kind))
		}
		if len(kinds) > 0 {
			metadata["contract_holds"] = strings.Join(kinds, ",")
		}
	}
	if pushErr != nil {
		metadata["error"] = pushErr.Error()
	}
	return metadata
}

// performSyncPush reconciles Dolt remotes from git, resolves the remote and
// branch, runs the supplied push step, and records an automation trace for the
// attempt. The returned error is a "could not attempt" failure (reconcile or
// remote resolution); a push that ran and failed is carried in outcome.pushErr
// with its trace already recorded, leaving the caller to decide whether that
// fails it (the command) or is best-effort (the cadence owner).
//
// Precondition: the caller has already taken custody of every commit in
// session's HEAD — it cleared the mirror-pending marker at a point strictly
// ordered before any commit that session cannot see. Two callers, two ways of
// meeting it: the foreground `lit sync push` holds the live path's one
// read-write engine and clears inside that session (every command that could
// have observed the marker committed before the session opened, so it is
// inside the HEAD read); the mirror clears while holding the live store's
// journal and commit locks around the clone it pushes from (no commit can
// land between the clone and the clear). Clearing HERE, after either caller
// has released those holds, would erase a claim whose commit this session
// cannot see, which is why the clear is the caller's and not this function's.
// [LAW:no-ambient-temporal-coupling]
// performSyncPush runs under two lifetimes, and the signature names both: ctx
// bounds the push work (the mirror caps it with its push deadline), while
// completionCtx bounds the completion effects — the outcome marker and the
// owner-notify hook — which must not inherit an operation budget that has, by
// definition, already expired whenever a cut push needs them most.
// A foreground caller passes the same context twice: its one lifetime is both.
// command is the invoking command's argv after `lit`, before the remote
// (livePushOptions.command); every trace the attempt records names it.
// env's deadlines are the run's: the push deadline a cut names, the history
// bound's and the proof's.
func performSyncPush(ctx, completionCtx context.Context, stderr io.Writer, env environ.Env, session syncSession, ws workspace.Info, remote string, command []string, setUpstream, force bool, push syncPushStep) (outcome syncPushOutcome, retErr error) {
	// Every completion — could-not-attempt, skip, pushed, push-failed — leaves
	// the push-outcome marker behind, so "are pushes working?" is answerable by
	// any later command without an engine. One deferred write over the named
	// results covers every return path by construction, and the same record
	// feeds the owner's out-of-band channel: a failed attempt notifies, a landed
	// push ends the episode. [LAW:single-enforcer]
	// A panic mid-attempt (an embedded-engine panic during the push) must not
	// unwind through this defer with zero-valued results — that would fabricate
	// a "pushed" record, clear a live failure episode, and (the marker having
	// been consumed above) leave the evaporated attempt covered by nothing.
	// Record the panic as the attempt's ending, then let it continue.
	// [LAW:no-silent-failure]
	//
	// One read of the config in force of the store this push holds, before
	// the attempt, serves the bound's window, the receive question a refusal
	// is classified by, and the page the completion sends: a push lands no
	// apply, so the read stays the config in force for the whole attempt, and
	// a completion after a panic never asks the engine that panicked.
	// [LAW:one-source-of-truth] [LAW:no-ambient-temporal-coupling]
	read := readConfig(ctx, env, session.engine)
	owner := ownerOn(read)
	defer func() {
		if r := recover(); r != nil {
			completePushAttempt(completionCtx, stderr, env, ws, owner, outcome, fmt.Errorf("sync push panicked: %v", r))
			panic(r)
		}
		completePushAttempt(completionCtx, stderr, env, ws, owner, outcome, retErr)
	}()
	// Each step the push deadline bounds takes its verdict where it returns,
	// so the attempt's record — this function's own, through the defer — is
	// the one that names a cut. [LAW:single-enforcer]
	target, err := resolveSyncTarget(ctx, stderr, env, session, ws, remote)
	if err != nil {
		return syncPushOutcome{}, cutByPushDeadline(ctx, completionCtx, env.Deadlines(), err)
	}
	if target.skip != syncTargetReady {
		// traceMetadata is nil before a remote was selected, so the no-remote and
		// empty-remote skips trace exactly what resolution established.
		recordSyncCommandTrace(stderr, env, ws, formatCommand(command), string(target.skip), nil, target.traceMetadata())
		// [LAW:dataflow-not-control-flow] exception: explicit no-remote policy requires suppressing sync side effects when remote resolution yields empty input.
		return syncPushOutcome{skip: target.skip, remote: target.remote}, nil
	}
	remoteName, syncBranch := target.remote, target.branch
	// A config that cannot be read fails only the bound: the push still lands,
	// its maintenance says the bound was not kept and why, and the event's
	// history_bound.window_error carries the refusal, null when the window
	// was read. [LAW:no-silent-failure]
	cfg, cfgErr := read.run()
	telemetry.Set(completionCtx, "history_bound.window_error", telemetry.ErrorText(cfgErr))
	window := storage.BoundWindowRead(cfg.Sync.HistoryWindow, cfgErr)
	// [LAW:dataflow-not-control-flow] Sync push runs one deterministic embedded mutation path from resolved remote+branch state.
	// The step keeps the bound of a push it landed, whichever step it is:
	// `lit sync push` and the pre-push hook from the live store, the
	// on-change mirror from its clone. A clone's bound publishes the re-root
	// as any peer would, and the mirror's live store then follows it
	// (receivePushedReRoot), so no network leg ever holds the live store.
	// The bound's deadline is taken from the completion lifetime, as the
	// proof's below is: the push's deadline is spent, and the bound's
	// network legs need their own.
	result, pushErr := push(ctx, completionCtx, remoteName, syncBranch, window, setUpstream, force)
	pushErr = cutByPushDeadline(ctx, completionCtx, env.Deadlines(), pushErr)
	traceMetadata := syncPushTraceMetadata(remoteName, syncBranch, result, pushErr)
	// A push that landed on its own moved the remote to its own write, and the
	// next receive would fetch to learn nothing unless the push records that.
	// Proving it costs one ls-remote. A failed or superseded push proves
	// nothing, nor does one whose history bound took its re-root to the
	// remote (any publication but ReRootNotPushed): the mirror may hold a
	// re-root the store's branch never followed, or a peer's push the bound's
	// fetch brought in. The trace says which way the proof went.
	// [LAW:nothing-unseen]
	// The proof runs under its own deadline off the completion lifetime: the
	// push has done its work, so the push's deadline is not the proof's.
	var proven remoteAdvertisement
	if pushErr == nil && result.Superseded == nil && result.Bound.Publication == storage.ReRootNotPushed {
		proofCtx, cancelProof := context.WithTimeout(completionCtx, env.Deadlines().PushProof())
		var unproven string
		proven, unproven = provePushedAdvertisement(proofCtx, env, session.syncer, ws, remoteName)
		cancelProof()
		traceMetadata["advertisement"] = advertisementProofTrace(unproven)
	}
	traceStatus := "ok"
	traceReason := "managed automation requested sync push"
	if pushErr != nil {
		traceStatus = "error"
		traceReason = pushErr.Error()
	}
	syncCommandArgs := append(append([]string{}, command...), "--remote", remoteName.String())
	if setUpstream {
		syncCommandArgs = append(syncCommandArgs, "--set-upstream")
	}
	if force {
		syncCommandArgs = append(syncCommandArgs, "--force")
	}
	// [LAW:one-source-of-truth] Hook-triggered sync traces reuse the shared automation trace writer instead of shell-local trace formats.
	// The pre-push hook reads the trace ref through the ref-file the writer
	// itself maintains, so only the write error is kept. [LAW:no-silent-failure]
	_, traceRecordErr := maybeRecordAutomatedCommandTrace(
		env,
		ws,
		formatCommand(syncCommandArgs),
		"mirror Dolt data to the configured git remote",
		traceStatus,
		traceReason,
		traceMetadata,
	)
	// The durable, unconditional counterpart: recorded whether or not
	// LNKS_AUTOMATION_TRIGGER is set, so an interactive `lit sync push` (and the
	// on-change mirror, which shares this function) both leave a trace behind.
	// Its own reason, not traceReason: "managed automation requested sync push"
	// is only true of the automation-gated record above (which fires only when
	// a trigger actually did request the push) — reusing it here would print
	// that false claim on every interactive `lit sync push` a human runs
	// directly. [LAW:no-silent-failure] a trace record that misattributes its
	// own cause is a lie the next reader has no way to catch. Its decision is
	// classifyPushOutcome's, the one the push-outcome marker records, so the
	// two never spell one attempt two ways. [LAW:one-source-of-truth]
	outcome = syncPushOutcome{
		remote:      remoteName,
		branch:      syncBranch,
		message:     result.Message,
		maintenance: result.Maintenance,
		head:        result.Head,
		reRoot:      result.Bound.Publication,
		proven:      proven,
		// The workspace's config, not this process's kill switch: the marker
		// this classifies is read by every later command, and their receives
		// are what merge the refusal. An unreadable config schedules no
		// receive (syncOnPolicy), and every command that reads it says so.
		receiveMerges: cfgErr == nil && cfg.Sync.Receive,
		contract:      result.Contract,
		remoteNamed:   strings.TrimSpace(remote) != "",
		traceErr:      traceRecordErr,
		pushErr:       pushErr,
	}
	decided, _ := classifyPushOutcome(outcome, nil)
	recordSyncTraceLogged(stderr, env, ws, syncTraceRecord{
		Command:   formatCommand(syncCommandArgs),
		Decision:  decided.Decision,
		Status:    traceStatus,
		Reason:    decided.Reason,
		BuildNote: resolveBuildStatusNote(time.Now()),
		Metadata:  traceMetadata,
	})
	return outcome, nil
}

// advertisementProofTrace is how a push's trace reads the proof: proven, or
// unproven with the reason provePushedAdvertisement gave.
func advertisementProofTrace(unproven string) string {
	if unproven == "" {
		return "proven"
	}
	return "unproven: " + unproven
}

func syncStatusLeaf() syncLeaf {
	fs := newCobraFlagSet("sync status")
	return syncLeaf{fs: fs, positionals: 0, work: func(ctx context.Context, inv Invocation, scope syncScope, positional []string) error {
		ws, session := scope.ws, scope.session
		syncState, err := readSyncRemoteState(ctx, session, ws)
		if err != nil {
			return err
		}
		report, err := session.syncer.SyncStatus(ctx)
		if err != nil {
			return err
		}
		head := strings.TrimSpace(report.HeadCommit)
		if strings.TrimSpace(report.HeadMessage) != "" {
			head = strings.TrimSpace(report.HeadCommit + " " + report.HeadMessage)
		}
		_, err = fmt.Fprintf(
			inv.Stdout,
			"version=%v branch=%v head=%v git=%d dolt=%d added=%d updated=%d removed=%d refused=%d\n",
			report.EngineVersion,
			report.Branch,
			head,
			len(syncState.gitRemotes),
			len(syncState.doltRemotes),
			len(syncState.plan.add),
			len(syncState.plan.update),
			len(syncState.plan.remove),
			len(syncState.plan.refused),
		)
		return err
	}}
}

// resolveSyncRemote picks the remote a sync verb targets: the requested one,
// else the upstream's, else the only one, else none (ok false). A chosen
// remote lit cannot sync with — a name Dolt cannot hold, or a URL that names
// no one repository — is refused, never skipped for another, which would sync
// somewhere unmeant. The remote it returns carries its parsed name and its
// URL, so nothing it reaches checks either again or looks the remote up.
// [LAW:parse-dont-validate]
func resolveSyncRemote(requestedRemote string, upstream func() (string, error), gitRemotes []workspace.GitRemote) (remote workspace.SyncableRemote, ok bool, err error) {
	chosen, found, err := chooseSyncRemote(requestedRemote, upstream, gitRemotes)
	if err != nil || !found {
		return workspace.SyncableRemote{}, false, err
	}
	remote, err = chosen.SyncableRemote()
	if err != nil {
		return workspace.SyncableRemote{}, false, err
	}
	return remote, true, nil
}

// chooseSyncRemote is resolveSyncRemote's precedence, found false for none.
// upstream is asked only when its answer can decide: a request outranks it, no
// remote leaves it nothing to name, and with one remote the upstream it could
// name is that remote. [LAW:single-enforcer] this is the one place the
// precedence lives, so no caller decides for it whether the upstream is needed.
func chooseSyncRemote(requestedRemote string, upstream func() (string, error), gitRemotes []workspace.GitRemote) (workspace.GitRemote, bool, error) {
	if requested := strings.TrimSpace(requestedRemote); requested != "" {
		remote, found := findGitRemote(requested, gitRemotes)
		if !found {
			// [LAW:no-silent-failure] Explicit remote that doesn't exist is a configuration error, not a skip condition.
			return workspace.GitRemote{}, false, fmt.Errorf("requested remote %q is not a git remote with a fetch URL", requested)
		}
		return remote, true, nil
	}
	switch len(gitRemotes) {
	case 0:
		return workspace.GitRemote{}, false, nil
	case 1:
		return gitRemotes[0], true, nil
	}
	upstreamRemote, err := upstream()
	if err != nil {
		return workspace.GitRemote{}, false, err
	}
	remote, found := findGitRemote(upstreamRemote, gitRemotes)
	return remote, found, nil
}

func findGitRemote(name string, gitRemotes []workspace.GitRemote) (workspace.GitRemote, bool) {
	normalizedName := strings.TrimSpace(name)
	if normalizedName == "" {
		return workspace.GitRemote{}, false
	}
	for _, remote := range gitRemotes {
		if strings.TrimSpace(remote.Name()) == normalizedName {
			return remote, true
		}
	}
	return workspace.GitRemote{}, false
}

// syncTargetSkip names the two "nothing to sync against" outcomes of
// resolveSyncTarget. Its non-empty values are the canonical reason strings the
// verbs trace and print, so a skip's identity and its spelling cannot drift
// apart. [LAW:one-source-of-truth]
type syncTargetSkip string

const (
	syncTargetReady       syncTargetSkip = ""
	syncTargetNoRemote    syncTargetSkip = "no_sync_remote"
	syncTargetRemoteEmpty syncTargetSkip = "remote_empty"
)

// syncTarget is what every sync verb starts from: either a remote+branch ready
// to sync against (skip == syncTargetReady), or a typed skip naming why there
// is nothing to sync. remote is set on every outcome that got past remote
// selection — including errors and the remote_empty skip — so callers can
// attach it to their traces. [LAW:types-are-the-program] the skip is the
// discriminator; a caller that forgets to check it holds an empty branch, not
// a plausible-looking wrong one.
type syncTarget struct {
	remote storage.RemoteName
	branch string
	skip   syncTargetSkip
}

// traceMetadata renders the resolved remote as trace metadata — nil before one
// was selected — so traces carry exactly what resolution had established.
func (t syncTarget) traceMetadata() map[string]string {
	if t.remote == (storage.RemoteName{}) {
		return nil
	}
	return map[string]string{"remote": t.remote.String()}
}

// resolveSyncTarget is the one prologue push, pull, receive, and reconcile all
// run: reconcile Dolt remotes from git, select the sync remote, detect an
// empty remote, and resolve the sync branch. It is a single implementation so
// the four verbs cannot disagree about what they sync against, and so a new
// skip or error state added here reaches all of them at once.
// [LAW:single-enforcer]
//
// A failed refs check is not "remote empty": it surfaces as an error naming
// the real ls-remote cause (a cancelled ctx yields context.Canceled here)
// rather than being read as a remote with nothing on it.
// [LAW:no-silent-failure] That ls-remote is also the wedge point a SIGTERM
// must be able to abandon: ctx flows to the subprocess so a network-hung fetch
// cancels here rather than outliving the interrupt until the grace-timer
// hard-exit. [LAW:no-ambient-temporal-coupling]
func resolveSyncTarget(ctx context.Context, stderr io.Writer, env environ.Env, session syncSession, ws workspace.Info, requestedRemote string) (syncTarget, error) {
	if err := syncDoltRemotesFromGit(ctx, session, ws); err != nil {
		return syncTarget{}, err
	}
	syncable, ok, err := workspaceSyncRemote(ctx, ws, requestedRemote)
	if err != nil {
		return syncTarget{}, err
	}
	if !ok {
		return syncTarget{skip: syncTargetNoRemote}, nil
	}
	remoteName := syncable.Name()
	empty, err := remoteEmpty(ctx, stderr, env, ws, syncable)
	if err != nil {
		return syncTarget{remote: remoteName}, err
	}
	if empty {
		return syncTarget{remote: remoteName, skip: syncTargetRemoteEmpty}, nil
	}
	branch, err := resolveSyncBranch(ctx, stderr, env, ws, syncable)
	if err != nil {
		return syncTarget{remote: remoteName}, err
	}
	return syncTarget{remote: remoteName, branch: branch}, nil
}

// remoteEmpty asks whether remote advertises no refs at all. That answer
// confirms its fetch record: a fetch would have brought nothing.
func remoteEmpty(ctx context.Context, stderr io.Writer, env environ.Env, ws workspace.Info, remote workspace.SyncableRemote) (bool, error) {
	hasRefs, err := ws.Repository().RemoteHasRefs(ctx, env, remote)
	if err != nil {
		return false, fmt.Errorf("check remote refs %q: %w", remote.Name(), err)
	}
	if !hasRefs {
		markFetchSuccess(stderr, ws, remote.Name())
	}
	return !hasRefs, nil
}

// syncPullOutcome is the result of one pull attempt, independent of CLI
// presentation — pull's counterpart to syncPushOutcome, so neither sync verb
// re-reads its own output through an untyped map. [LAW:types-are-the-program]
// the target skip and the pull state are the discriminators the printer
// switches on; there is no spelled-out status string to re-parse. The one
// agent-actionable outcome — a held free-text conflict — never becomes an
// outcome: the caller intercepts it into the sync-failure contract
// (syncFailureFromPull) first, so the printer renders only non-blocking states.
type syncPullOutcome struct {
	// skip is the typed no-op discriminator shared with push: syncTargetReady
	// means the pull ran and state carries its result.
	skip   syncTargetSkip
	remote storage.RemoteName
	branch string
	state  storage.SyncPullState
	// landing is what the pull's reconcile changed on the way in; empty for
	// every pull that merged nothing.
	landing storage.Landing
}

// printSyncPullOutcome renders a pull outcome. The variance lives entirely in
// the typed discriminators, not in error-string parsing: a branch the remote
// has never seen is the typed never_synced state (not a raw "not found on
// remote" backend string). [LAW:dataflow-not-control-flow] one printer, the
// state selects the line.
func printSyncPullOutcome(w io.Writer, o syncPullOutcome, verbose bool) error {
	switch o.skip {
	case syncTargetNoRemote:
		if !verbose {
			return nil
		}
		_, err := fmt.Fprintln(w, "skipped sync pull: no eligible git remote")
		return err
	case syncTargetRemoteEmpty:
		// [LAW:dataflow-not-control-flow] exception: first-push skip message must always reach the caller so agents/humans see why sync did nothing.
		_, err := fmt.Fprintln(w, firstPushSkipMessage)
		return err
	}
	switch o.state {
	case storage.SyncPullNeverSynced:
		nextCommand := fmt.Sprintf("lit sync push --remote %s --set-upstream", o.remote)
		retryCommand := fmt.Sprintf("lit sync pull --remote %s", o.remote)
		if !verbose {
			_, err := fmt.Fprintf(w, "sync pull skipped; run `%s`, then retry `%s`\n", nextCommand, retryCommand)
			return err
		}
		_, err := fmt.Fprintf(w, "skipped pull %s/%s: remote branch missing; run `%s`, then retry `%s`\n", o.remote, o.branch, nextCommand, retryCommand)
		return err
	case storage.SyncPullUpToDate, storage.SyncPullFastForwarded, storage.SyncPullLinearized, storage.SyncPullAhead:
		line := "pulled\n"
		if verbose {
			line = fmt.Sprintf("pulled %s/%s (%s)\n", o.remote, o.branch, o.state)
		}
		if _, err := io.WriteString(w, line); err != nil {
			return err
		}
		// Printed whatever the verbosity: a moved ticket or a shared rank key is
		// never routine.
		return writeLanding(w, "the merged backlog", o.landing)
	default:
		// A SyncPullState this printer does not enumerate must not masquerade as
		// "pulled" — that would hide a new state behind a bland success, the same
		// gap SyncPull's loud store-side default guards against. Surfaced always
		// (never suppressed by non-verbose). The states are enumerated, not lumped
		// into a default, so adding one here is a deliberate act.
		// [LAW:no-silent-failure]
		_, err := fmt.Fprintf(w, "sync pull produced an unrecognized state %q on %s/%s; this is a bug — please report it\n", string(o.state), o.remote, o.branch)
		return err
	}
}

func printSyncPushOutcome(w io.Writer, o syncPushOutcome, verbose bool) error {
	// The engine's local-maintenance report is independent of which push line is
	// chosen below, and every branch below returns — so it is emitted once, here,
	// ahead of the cascade, rather than repeated into each arm where a future arm
	// would forget it. It prints in both modes deliberately: the message this
	// carries is a prune declining because its key derivation disagrees with the
	// disk, and a warning reachable only behind --verbose is still silent where
	// it counts. The engine leaves it empty when it found nothing worth saying,
	// so an ordinary push gains no line. [LAW:no-silent-failure]
	if maintenance := strings.TrimSpace(o.maintenance); maintenance != "" {
		if _, err := fmt.Fprintln(w, maintenance); err != nil {
			return err
		}
	}
	if err := printContractLines(w, o, verbose); err != nil {
		return err
	}
	switch o.skip {
	case syncTargetNoRemote:
		if !verbose {
			return nil
		}
		_, err := fmt.Fprintln(w, "no upstream remote and no single configured remote; skipping sync push")
		return err
	case syncTargetRemoteEmpty:
		// [LAW:dataflow-not-control-flow] exception: first-push skip message must always reach the caller so agents/humans see why sync did nothing.
		_, err := fmt.Fprintln(w, firstPushSkipMessage)
		return err
	}
	if !verbose {
		_, err := fmt.Fprintln(w, "pushed")
		return err
	}
	if raw := strings.TrimSpace(o.message); raw != "" {
		_, err := fmt.Fprintln(w, raw)
		return err
	}
	_, err := fmt.Fprintf(w, "pushed %s/%s\n", o.remote, o.branch)
	return err
}

// printContractLines writes contractLines for o's push.
func printContractLines(w io.Writer, o syncPushOutcome, verbose bool) error {
	for _, line := range contractLines(o.contract, o.remote, o.branch, o.remoteNamed, verbose) {
		if _, err := fmt.Fprintln(w, line); err != nil {
			return err
		}
	}
	return nil
}

// contractLines is what a push prints about the contract its lit carries
// pending. A raise prints in every mode, since the contracting push
// announces itself, and so does one whose answer was lost: the schema it
// raised the remote to, which lit versions can no longer write to it, and
// the command that undoes it (raiseConsequences). A hold a person must act on prints on every push: a writer row the
// gate cannot judge, with the command that drops a gone checkout's, and a
// contract that does not apply. Every other hold, a lost race, a remote
// another push raised, and a gate a forced push skipped print under
// --verbose. Every hold kind is named here, and one that
// is not prints in every mode. [LAW:effects-at-boundaries] a pure rendering.
func contractLines(step storage.ContractStep, remote storage.RemoteName, branch string, remoteNamed, verbose bool) []string {
	var lines []string
	switch step.Outcome {
	case storage.ContractRaised:
		lines = append(lines, fmt.Sprintf("raised %s/%s to schema %d", remote, branch, step.Schema))
		lines = append(lines, raiseConsequences(step, remote, remoteNamed)...)
	case storage.ContractRaiseUnsettled:
		lines = append(lines, fmt.Sprintf("may have raised %s/%s to schema %d: the push carrying it reached the remote and its answer was lost; `lit sync fetch --remote %s` shows whether it took it", remote, branch, step.Schema, remote))
		lines = append(lines, raiseConsequences(step, remote, remoteNamed)...)
	case storage.ContractHeld:
		for _, hold := range step.Holds {
			held := fmt.Sprintf("contract v%d is held: %s", step.Schema, hold.Reason)
			switch hold.Kind {
			case storage.ContractMalformed:
				lines = append(lines, fmt.Sprintf("%s; `lit sync forget-writer %s` drops a row whose checkout is gone", held, hold.Writer))
			case storage.ContractApplyFailed:
				lines = append(lines, held)
			case storage.ContractReleasesShort, storage.ContractTooSoon, storage.ContractNotRelease, storage.ContractWriterBehind,
				storage.ContractRemoteNotReady, storage.ContractSchemaHeld, storage.ContractUndone:
				if verbose {
					lines = append(lines, held)
				}
			default:
				lines = append(lines, held)
			}
		}
	case storage.ContractRaceLost:
		if verbose {
			lines = append(lines, fmt.Sprintf("contract v%d: another push moved %s/%s first; the next push gates it again", step.Schema, remote, branch))
		}
	case storage.ContractTaken:
		if verbose {
			lines = append(lines, fmt.Sprintf("contract v%d: another push already raised %s/%s to it", step.Schema, remote, branch))
		}
	case storage.ContractSkipped:
		if verbose {
			lines = append(lines, fmt.Sprintf("contract v%d: a forced push runs no gate; the next push gates it", step.Schema))
		}
	}
	return lines
}

// raiseConsequences is what a raise, taken or possibly taken, means for
// writers: the newest release it locks out, and the command that undoes it,
// stepping back every contract the raise carried, which names the remote
// when the push named one, since the bare command steps back the sync remote.
func raiseConsequences(step storage.ContractStep, remote storage.RemoteName, remoteNamed bool) []string {
	var lines []string
	if step.LockedOutThrough != "" {
		lines = append(lines, fmt.Sprintf("lit %s and older can no longer write to it", step.LockedOutThrough))
	}
	undo := fmt.Sprintf("undo: lit downgrade --schema %d", step.Lowest-1)
	if remoteNamed {
		undo += " --remote " + remote.String()
	}
	return append(lines, undo)
}

// remoteSyncPlan is the one decision of how Dolt's remotes follow git's:
// every git remote Dolt can hold is added or re-pointed, every Dolt remote git
// does not name that way is removed (one an older lit cloned under a name the
// parse refuses included), and a git remote Dolt cannot hold is refused,
// never added, so one such name stops no sync with the others.
// syncDoltRemotesFromGit executes it and the reports count it.
// [LAW:one-source-of-truth]
type remoteSyncPlan struct {
	add     []plannedRemote
	update  []plannedRemote
	remove  []string
	refused []storage.RefusedRemoteError
}

// plannedRemote is a git remote the plan adds or re-points: the name as
// parsed and the URL Dolt is to hold for it.
type plannedRemote struct {
	name storage.RemoteName
	url  string
}

type remoteSyncState struct {
	gitRemotes  []workspace.GitRemote
	doltRemotes []storage.SyncRemote
	plan        remoteSyncPlan
}

func readSyncRemoteState(ctx context.Context, session syncSession, ws workspace.Info) (remoteSyncState, error) {
	gitRemotes, err := ws.Remotes.List(ctx)
	if err != nil {
		return remoteSyncState{}, err
	}
	doltRemotes, err := session.syncer.SyncListRemotes(ctx)
	if err != nil {
		return remoteSyncState{}, err
	}
	plan, err := planRemoteSync(gitRemotes, doltRemotes)
	if err != nil {
		return remoteSyncState{}, err
	}
	return remoteSyncState{
		gitRemotes:  gitRemotes,
		doltRemotes: doltRemotes,
		plan:        plan,
	}, nil
}

func syncDoltRemotesFromGit(ctx context.Context, session syncSession, ws workspace.Info) error {
	state, err := readSyncRemoteState(ctx, session, ws)
	if err != nil {
		return err
	}
	// Removals run first. A removal takes its refs with it only while their
	// owner names no other Dolt remote (store.SyncRemoveRemote), so a remote
	// this pass adds must not exist yet when the removal asks: git renaming
	// team/origin to team must leave team none of team/origin's refs. A pass
	// that fails partway leaves the rest to the next reconcile, which plans
	// again from what Dolt then holds. [LAW:no-ambient-temporal-coupling]
	for _, name := range state.plan.remove {
		if err := session.syncer.SyncRemoveRemote(ctx, name); err != nil {
			return err
		}
	}
	for _, remote := range state.plan.update {
		if err := session.syncer.SyncSetRemoteURL(ctx, remote.name, remote.url); err != nil {
			return err
		}
	}
	for _, remote := range state.plan.add {
		if err := session.syncer.SyncAddRemote(ctx, remote.name, remote.url); err != nil {
			return err
		}
	}
	return nil
}

func planRemoteSync(gitRemotes []workspace.GitRemote, doltRemotes []storage.SyncRemote) (remoteSyncPlan, error) {
	doltByName := mapRemotesByName(doltRemotes)
	plan := remoteSyncPlan{refused: []storage.RefusedRemoteError{}}
	// wanted is every name git asks Dolt to hold.
	wanted := map[string]bool{}
	for _, remote := range gitRemotes {
		syncable, err := remote.SyncableRemote()
		if refusal := (storage.RefusedRemoteError{}); errors.As(err, &refusal) {
			plan.refused = append(plan.refused, refusal)
			continue
		}
		if err != nil {
			return remoteSyncPlan{}, err
		}
		name := syncable.Name()
		desired := plannedRemote{name: name, url: store.GitBackedRemoteURL(syncable.URL())}
		wanted[name.String()] = true
		currentURL, exists := doltByName[name.String()]
		if !exists {
			plan.add = append(plan.add, desired)
			continue
		}
		if strings.TrimSpace(currentURL) != desired.url {
			plan.update = append(plan.update, desired)
		}
	}
	for name := range doltByName {
		if !wanted[name] {
			plan.remove = append(plan.remove, name)
		}
	}
	byName := func(a, b plannedRemote) int { return strings.Compare(a.name.String(), b.name.String()) }
	slices.SortFunc(plan.add, byName)
	slices.SortFunc(plan.update, byName)
	sort.Strings(plan.remove)
	slices.SortFunc(plan.refused, func(a, b storage.RefusedRemoteError) int { return strings.Compare(a.Name, b.Name) })
	return plan, nil
}

func mapRemotesByName(remotes []storage.SyncRemote) map[string]string {
	out := make(map[string]string, len(remotes))
	for _, remote := range remotes {
		name := strings.TrimSpace(remote.Name)
		url := strings.TrimSpace(remote.URL)
		if name == "" || url == "" {
			continue
		}
		out[name] = url
	}
	return out
}
