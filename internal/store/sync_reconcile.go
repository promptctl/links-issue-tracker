package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/dolthub/dolt/go/libraries/doltcore/doltdb"
	"github.com/promptctl/links-issue-tracker/internal/merge"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/version"
)

// reconcileCommitMessage labels the marker commit that settles a reconcile's
// forward replay onto the remote head, so the linear history names what
// produced it. It concludes the provenance replay of the folded side's own
// commits, and its diff is whatever the merge policy itself decided beyond the
// folded side's last state (usually nothing; the agent's prose resolutions
// when there were any).
const reconcileCommitMessage = "reconcile: field-aware merge of remote divergence"

// combineCommitMessage labels the marker commit that settles a combine's forward
// replay onto the remote head. It is distinct from reconcileCommitMessage so linear
// history names the no-base union (both backlogs merged with no common ancestor)
// apart from an ordinary shared-history reconcile.
const combineCommitMessage = "reconcile: combine unrelated histories (union of both backlogs)"

// reconcileLiftCommitMessage labels the commit that lands the schema lift of an
// older-schema remote head — the migration DDL and its bookkeeping — as the
// reconcile machinery's own act, BEFORE any provenance step, so no folded
// commit's replayed diff carries schema changes that were never its own. On a
// remote head already at this binary's schema the lift changes nothing and no
// such commit lands.
const reconcileLiftCommitMessage = "reconcile: lift remote head to current schema"

// unrelatedHandling is how a reconcile treats a divergence with NO common ancestor: it
// is a resolution VALUE flowing through the one reconcile boundary, not a parallel mode
// — the same anchors, lock, and safe-replay serve both, only this value differs.
// [LAW:dataflow-not-control-flow] the caller's intent crosses the seam as data, not as a
// duplicated engine.
type unrelatedHandling int

const (
	// detectOnly classifies the divergence as SyncReconcileUnrelated and commits nothing —
	// the autonomous reconcile's policy, since combining an on-both prose conflict needs the
	// agent and picking a side is never automatic. [LAW:no-silent-failure]
	detectOnly unrelatedHandling = iota
	// unionCombine unions both sides (degrading the three-way merge to a two-way over an
	// empty base), holding on-both prose for the agent exactly as the shared path does, and
	// replays the union forward onto the remote head — the folded local commits under
	// their own provenance, settled by the combine marker. It is the explicit combine
	// choice, never the autonomous default.
	unionCombine
)

// reconcileScratchPrefix names the throwaway branches the reconcile builds its
// replayed spine on. Each reconcile derives a UNIQUE branch under this prefix, so
// cleanup only ever touches a branch this run created — never an unrelated branch
// that happened to share a fixed name. [LAW:locality-or-seam] the scratch ref is
// this run's private seam. A startup sweep drops any leftovers a killed run
// abandoned, so unique names cannot accumulate.
const reconcileScratchPrefix = "links-reconcile-scratch"

// reconcileScratchName derives this reconcile's unique scratch branch from the
// process id and a high-resolution timestamp. The commit lock already serializes
// reconciles within and across processes, so this is belt-and-suspenders against
// ever touching a branch another context owns. [LAW:effects-at-boundaries] the one
// nondeterministic input (the clock) is read here, at the boundary, not threaded
// through the pure merge.
func reconcileScratchName() string {
	return fmt.Sprintf("%s-%d-%d", reconcileScratchPrefix, os.Getpid(), time.Now().UnixNano())
}

// reconcileScratch is the PAIR of throwaway branches a provenance replay runs
// on, and the reason it is a pair is the single most load-bearing fact about
// the replay's cost.
//
// Reading the backlog at a historical commit is a DOLT_RESET --hard, which
// moves whichever branch it runs on. A replay that reads and writes on ONE
// branch therefore cannot interleave: every read must finish before the first
// write, because the first write's branch would be reset out from under the
// spine. That would force projecting every folded commit up front and carrying
// all of them in memory across the read/write boundary, O(chain × backlog).
//
// Two branches dissolve the conflict, and what separates them is not WHETHER
// each is reset but when and how often. History is read on `read`, which is
// reset once per folded commit, continuously, throughout the replay — which is
// why nothing on it can be worth keeping. The replayed spine accumulates on
// `spine`, which is reset exactly once, by commitReplayAndAdvance, to adopt the
// remote head as the replay's starting point; that happens before any
// provenance commit lands, so there is no accumulated history for it to
// destroy, and afterwards the spine only ever advances by commit. Dolt keeps a
// working set per branch, so an uncommitted read on one is invisible to the
// other, and the replay can stream one step at a time. [LAW:decomposition] two
// roles that would saw across each other on one branch have one part each.
type reconcileScratch struct {
	spine string
	read  string
}

// newReconcileScratch derives this run's branch pair from one unique base name,
// so both stay under reconcileScratchPrefix and are therefore covered by the
// same startup sweep and the same cleanup. [LAW:one-source-of-truth] one name
// generator, one prefix, one sweep.
func newReconcileScratch() reconcileScratch {
	base := reconcileScratchName()
	return reconcileScratch{spine: base + "-spine", read: base + "-read"}
}

// reconcileSnapshotLabel is the label prefix every reconcile-recovery snapshot
// carries, disjoint from the migration and downgrade labels so the three
// producers' snapshots roll off under independent retention budgets and never
// collect each other. [LAW:one-source-of-truth]
const reconcileSnapshotLabel = "pre-reconcile"

// IsReconcileSnapshotName reports whether name was stamped by a reconcile (vs.
// migrate(), Downgrade, `lit snapshots new`, or any other producer). It shares
// the exact stamped-shape rule with the migration and downgrade classifiers.
// [LAW:types-are-the-program] the predicate is the exact shape reconcile stamps;
// a match by accident is impossible without a user mimicking the format.
func IsReconcileSnapshotName(name string) bool {
	return isStampedSnapshotName(name, reconcileSnapshotLabel)
}

// formatReconcileSnapshotLabel returns the label a reconcile-recovery snapshot
// carries: the trailing timestamp is cosmetic (dbsnapshot.Take already encodes
// the take-time) but makes the snapshot readable in operator listings.
func formatReconcileSnapshotLabel(t time.Time) string {
	return fmt.Sprintf("%s-%d", reconcileSnapshotLabel, t.UTC().UnixNano())
}

// settleFn turns the three-way merge of a divergence into the settlement the
// replay lands — the marker commit's content — OR a non-empty pending set that
// holds the reconcile for the agent surface. It is the ONLY thing that differs
// between the autonomous reconcile (which can never resolve prose itself) and
// the agent-resolved finalize (which lands the agent's merged text): the lock,
// freshness gate, anchor capture, scratch branch, and atomic reparent are
// identical for both, so they live in one shared core and the policy crosses
// the seam as a value.
// [LAW:dataflow-not-control-flow] the per-path variability is this value, not a
// branch duplicated through the safety-critical replay. [LAW:single-enforcer] the
// scratch-branch safe-replay is written once.
type settleFn func(merge.MergeResult) (settlement, error)

// settlement is what a settle policy decided: the export to land, or the prose
// still pending, and how many resolved prose fields the export records as
// changed.
type settlement struct {
	export  model.Export
	pending []merge.ProsePending
	// proseRecorded counts the change rows the agent's merged text added to
	// history: one per resolved field whose text differs from its provisional
	// value. Zero for every settlement the agent took no part in.
	proseRecorded int
}

// autonomousSettle is the reconcile's own policy: commit the merge only when every
// field — prose included — converged without the agent; otherwise hold the live
// prose conflicts. [LAW:no-silent-failure] prose is never auto-committed by picking
// a side.
func autonomousSettle(merged merge.MergeResult) (settlement, error) {
	if export, ok := merged.Settled(); ok {
		return settlement{export: export}, nil
	}
	return settlement{pending: merged.Pending}, nil
}

// proseResolvedReason is the reason a resolved prose field's change row carries,
// naming the command whose merge wrote it.
const proseResolvedReason = "merged both sides' text in lit sync reconcile resolve"

// resolvedSettle is the finalize policy: land the agent's merged prose on the
// provisional export and commit it. It first honors a divergence that converged on
// its own between the agent reading and finalizing (Settled), then matches the
// agent's resolutions — but only when they are an exact bijection with the LIVE
// pending set. A stale or partial set falls back to holding the CURRENT pending so
// the caller re-surfaces it; the agent never commits against a divergence that
// changed underneath it. [LAW:no-silent-failure]
//
// The merged text lands as actor's edit, through the same field table and the
// same event stamp as any other edit, so the trail shows the step from the
// provisional value to the merged text. [LAW:single-enforcer]
func (s *Store) resolvedSettle(resolutions []merge.ProseResolution, actor string) settleFn {
	return func(merged merge.MergeResult) (settlement, error) {
		if export, ok := merged.Settled(); ok {
			return settlement{export: export}, nil
		}
		export, texts, ok := merge.MatchProseResolutions(merged, resolutions)
		if !ok {
			return settlement{pending: merged.Pending}, nil
		}
		return s.landProse(export, texts, actor)
	}
}

// landProse writes each issue's merged texts onto the provisional export and
// appends the event recording the fields they moved. The export's issue and
// event slices are copied, so the merge result it came from is not mutated.
func (s *Store) landProse(export model.Export, texts map[model.ID]merge.ProseTexts, actor string) (settlement, error) {
	issues := append([]model.Issue(nil), export.Issues...)
	events := append([]model.IssueEvent(nil), export.Events...)
	recorded := 0
	for i, provisional := range issues {
		issueTexts, ok := texts[provisional.ID]
		if !ok {
			continue
		}
		issue, changes, err := storage.ApplyProseFields(provisional, issueTexts)
		if err != nil {
			return settlement{}, fmt.Errorf("land merged text on %s: %w", provisional.ID, err)
		}
		if len(changes) == 0 {
			// The agent's merge is the provisional text: nothing moved, so there
			// is nothing to record, exactly as for an edit that restates a value.
			continue
		}
		// The merged history is in hand, so the edit is stamped past its lane
		// family's events in it, the ones this reconcile just appended included.
		family := model.LaneFamily(issue.ID, export.Relations)
		var seen []model.IssueEvent
		for _, event := range events {
			if family[event.IssueID] {
				seen = append(seen, event)
			}
		}
		issue, event := s.stampEdit(issue, s.stamps.Stamp(s.clock, model.NewestInstant(seen)), proseResolvedReason, actor, changes)
		issues[i] = issue
		events = append(events, event)
		recorded += len(changes)
	}
	export.Issues = issues
	export.Events = events
	return settlement{export: export, proseRecorded: recorded}, nil
}

// statusSettleActor is who a settle event a sync records names: no person
// chose the move, lit sync made it (the event's attribution still names the
// checkout).
const statusSettleActor = "lit sync"

// landStatusSettles appends the event recording each ticket the merge carried
// off the status its winning side stored (model.Settle), stamped past its lane
// family's events in the merged history, so the ticket's history holds every
// status it stood in. The export's event slice is copied.
func (s *Store) landStatusSettles(export model.Export, settles []model.Settle) model.Export {
	events := append([]model.IssueEvent(nil), export.Events...)
	for _, settle := range settles {
		family := model.LaneFamily(settle.After.ID, export.Relations)
		var seen []model.IssueEvent
		for _, event := range events {
			if family[event.IssueID] {
				seen = append(seen, event)
			}
		}
		at := s.stamps.Stamp(s.clock, model.NewestInstant(seen))
		events = append(events, s.newEvent(settle.After.ID, model.ActionSettle, statusSettleReason, statusSettleActor, at, storage.StatusChanges(settle.Before, settle.After)))
	}
	export.Events = events
	return export
}

// statusSettleReason is the reason a sync's settle event records.
const statusSettleReason = "lit sync landed a status written under another config onto the statuses in force"

// SyncReconcile reconciles a DIVERGED local branch into LINEAR history using the
// pure field-aware merge engine. It reads the three-way state (base = the plan's
// base, ours = local head, theirs = remote head) from Dolt, runs the engine, and — when
// every field resolves — adopts the remote head as the new base and replays the
// folded local commits forward onto it under their own provenance (original
// message, timestamp, author), settling with the reconcile's marker commit, so
// the log reads as a single continuous stream and the subsequent push always
// fast-forwards. When a free-text field diverged on both sides it commits
// nothing, leaves the local branch untouched, and returns the prose conflicts
// for the agent surface. When an id names a DIFFERENT ticket on each side it
// likewise commits nothing and returns both rows: that pair has no merge to
// hold, so it is refused rather than settled.
//
// [LAW:effects-at-boundaries] This method owns the effects (read/reset/commit);
// the merge DECISION is the pure engine. The reconciling machine knows only its
// own workspace id, so all three exports carry it — ThreeWay then sees equal
// workspace ids on both sides and its deterministic value tiebreak governs. That
// is exactly right here: the linear-history protocol guarantees the remote head
// is a single shared pointer, so at most one machine is diverged against it at a
// time and each (base,ours,theirs) triple is reconciled by exactly one machine —
// cross-machine tiebreak symmetry is not needed, only on-machine determinism,
// which the engine provides regardless of the ids passed.
// [LAW:no-ambient-temporal-coupling] The three commit anchors are captured ONCE,
// before any branch movement, so the retryable read+replay always starts from
// fixed hashes no matter where a retried attempt left the working branch.
//
// CONSTRAINT (embedded Dolt one-RW-engine-per-path): this runs INLINE/foreground
// on the caller's own engine after its command engine closed — never a background
// worker.
func (s *Store) SyncReconcile(ctx context.Context, remote storage.RemoteName, branch string) (storage.SyncReconcileResult, error) {
	return s.followThenReconcile(ctx, remote, branch, autonomousSettle, detectOnly)
}

// SyncReconcileResolved is the agent-resolved finalize of a prose-pending
// divergence. It re-derives the SAME three-way state SyncReconcile read — the
// prose-pending state is never snapshot-persisted, so the live refs are the one
// source of truth ([LAW:one-source-of-truth]) — and replays the merge with the
// agent's merged prose landed as the agent's edit, recorded in history, through
// the SAME provenance replay onto the remote head (the agent's resolutions land
// as the marker commit's diff).
// Resolutions that no longer match the live divergence do not commit; the
// result comes back SyncReconcileProsePending with the CURRENT conflicts for the
// agent to re-merge. [LAW:no-silent-failure]
//
// It shares SyncReconcile's safe-replay verbatim: the replayed spine is built on a
// unique scratch branch and the data branch advances with one atomic reset, so an
// interrupted finalize can never orphan the clone's local work.
func (s *Store) SyncReconcileResolved(ctx context.Context, remote storage.RemoteName, branch string, resolutions []merge.ProseResolution, actor string) (storage.SyncReconcileResult, error) {
	// unionCombine: `lit sync reconcile resolve` is the ONE finalize command, so it must
	// finalize whichever divergence the refs describe — a shared-history three-way (the
	// base branch handles it) OR an unrelated combine (the !shared branch, with the agent's
	// prose landed). Reusing the same command means renderProsePendingGuidance's printed
	// resolve line is correct for both surfaces. [LAW:single-enforcer] one finalize path.
	return s.followThenReconcile(ctx, remote, branch, s.resolvedSettle(resolutions, actor), unionCombine)
}

// SyncReconcileCombine resolves an unrelated-history divergence by COMBINING both sides:
// the union of every issue, with ids present on both field-merged against an empty base.
// It is the explicit combine choice — autonomous prose policy (an on-both prose conflict is
// HELD for the agent, never picked), landing SyncReconcileCombined when everything settled,
// SyncReconcileProsePending when a shared id's free text diverged, or
// SyncReconcileIDCollision when a shared id names two different tickets. The held prose is
// finalized through the same `lit sync reconcile resolve` path as a three-way divergence.
//
// It shares SyncReconcile's boundary verbatim (lock, captured anchors, schema-ahead refusal,
// scratch-branch safe-replay); the only difference from the three-way path is the empty base
// that degrades the merge to a two-way union. On a divergence WITH a common base it merges
// through that base like an ordinary reconcile — combine is non-destructive, so it need not
// refuse shared history the way the wholesale takes do.
func (s *Store) SyncReconcileCombine(ctx context.Context, remote storage.RemoteName, branch string) (storage.SyncReconcileResult, error) {
	return s.followThenReconcile(ctx, remote, branch, autonomousSettle, unionCombine)
}

// reconcilePlan is everything a reconcile decides from, captured ONCE under the
// commit lock before any branch moves: the freshness span, whether the branch is
// diverged at all, and — only when diverged — the fixed commit anchors and the
// shared-history discriminant. Every reconcile variant (the field-aware three-way
// and the unrelated take-one) reads its decision from this one capture, so the two
// can never disagree on what "the divergence" is. [LAW:one-source-of-truth]
// [LAW:no-ambient-temporal-coupling] the anchors are hashes fixed before any move,
// so a retried attempt always starts from the same triple.
type reconcilePlan struct {
	diverged   bool
	ahead      int64
	behind     int64
	dataBranch string
	localHead  string
	remoteHead string
	base       storage.ReconcileBase
	// remoteSchema is the remote head's schema and hold, read once, in every
	// state, AS OF the head the freshness judged (freshnessHeadSchema), with
	// the reader the push judges a remote head by (remoteHeadAt): the replay's
	// guard refuses on it and the result reports it. remoteHead is the commit
	// it was read AS OF, so the head the replay lands on is the head the guard
	// judged. [LAW:one-source-of-truth] one read of the head per reconcile.
	remoteSchema remoteSchema
	// remoteOperability is what this binary may do with that head
	// (headOperability), read AS OF it: the replay's guard refuses on it and
	// the result reports it.
	remoteOperability storage.Operability
}

// captureReconcilePlan reads the reconcile decision state under the already-held
// commit lock. In every state it reads the remote head's schema, so a
// not-diverged answer reports what it learned about the remote as a replay
// does. When the branch is not diverged it returns early with diverged=false
// and no anchors (nothing to reconcile); when diverged it captures the data branch,
// both heads, and the base in one pass: the heads' merge base, or, when they
// share no history, what the fork point offers, a base the remote head does not
// descend from (reconcileBase). It is the single reader of this state,
// so the three-way reconcile and the take-one resolver share one definition of the
// divergence rather than each re-deriving it. [LAW:single-enforcer]
func (s *Store) captureReconcilePlan(ctx context.Context, remote storage.RemoteName, branch string) (reconcilePlan, error) {
	var plan reconcilePlan
	fresh, err := s.freshnessOverEveryWrite(ctx, remote, branch)
	if err != nil {
		return reconcilePlan{}, err
	}
	plan.ahead, plan.behind = fresh.Ahead, fresh.Behind
	if plan.remoteSchema, err = s.freshnessHeadSchema(ctx, fresh, remote, branch); err != nil {
		return reconcilePlan{}, err
	}
	if plan.remoteOperability, err = s.headOperability(ctx, plan.remoteSchema); err != nil {
		return reconcilePlan{}, err
	}
	if fresh.State() != storage.SyncDiverged {
		// Only a divergence needs a reconcile; every other state is the receive/push
		// side's job. [LAW:dataflow-not-control-flow] the freshness value selects the
		// outcome; a re-run that finds the divergence already resolved lands here.
		return plan, nil
	}
	plan.diverged = true
	plan.remoteHead = plan.remoteSchema.head
	plan.dataBranch, err = activeBranch(ctx, s.db)
	if err != nil {
		return reconcilePlan{}, err
	}
	plan.localHead, err = readDoltHead(ctx, s.db)
	if err != nil {
		return reconcilePlan{}, fmt.Errorf("read local head: %w", err)
	}
	plan.base = fresh.Base
	s.reconcileBases = append(s.reconcileBases, plan.base)
	return plan, nil
}

// reconcileBase is the base of a divergence: the heads' merge base when they
// share history, and otherwise what the fork point offers (forkPointBase).
func (s *Store) reconcileBase(ctx context.Context, remote storage.RemoteName, branch, localHead, remoteHead string) (storage.ReconcileBase, error) {
	merged, err := mergeBase(ctx, s.db, localHead, remoteHead)
	if err != nil {
		return storage.ReconcileBase{}, err
	}
	if commit, shared := merged.shared(); shared {
		return storage.ReconcileBase{Source: storage.ReconcileBaseMergeBase, Commit: commit}, nil
	}
	return s.forkPointBase(ctx, ownerOf(remote), branch, localHead, remoteHead)
}

// followThenReconcile is the public reconcile verbs' path: follow a re-root
// the tracking ref reveals (followRemoteReRoot), then reconcile, so a re-root
// this branch can follow never reaches the reconcile as unrelated histories.
// SyncPull calls reconcile directly, inside the commit lock it took after
// following.
func (s *Store) followThenReconcile(ctx context.Context, remote storage.RemoteName, branch string, settle settleFn, unrelated unrelatedHandling) (storage.SyncReconcileResult, error) {
	if err := s.followRemoteReRoot(ctx, remote, branch, storage.SyncEntryReconcile); err != nil {
		return storage.SyncReconcileResult{}, err
	}
	return s.reconcile(ctx, remote, branch, settle, unrelated)
}

func (s *Store) reconcile(ctx context.Context, remote storage.RemoteName, branch string, settle settleFn, unrelated unrelatedHandling) (storage.SyncReconcileResult, error) {
	trimmedBranch, err := requireSyncArg("branch", branch)
	if err != nil {
		return storage.SyncReconcileResult{}, err
	}

	var result storage.SyncReconcileResult
	err = s.withCommitLock(ctx, func(ctx context.Context) error {
		plan, err := s.captureReconcilePlan(ctx, remote, trimmedBranch)
		if err != nil {
			return err
		}
		result.Ahead, result.Behind = plan.ahead, plan.behind
		result.RemoteOperability = plan.remoteOperability
		if !plan.diverged {
			result.State = storage.SyncReconcileNotDiverged
			return nil
		}
		baseCommit, shared := plan.base.Found()
		result.LocalHead, result.RemoteHead, result.BaseCommit = plan.localHead, plan.remoteHead, baseCommit

		if !shared {
			// Unrelated histories: the local branch and the remote-tracking ref share no
			// commit, so there is no base for a three-way merge. Read the both-sides
			// inventory off the two anchors while still under the commit lock — pure AS OF
			// reads that move no branch — so the surface enumerates what each side holds
			// without a second, unlocked query where the heads could shift. This is a
			// read either handling needs (detect reports it; combine reports what it kept),
			// so it happens once before the fork. [LAW:no-ambient-temporal-coupling]
			inventory, err := s.unrelatedInventory(ctx, plan.localHead, plan.remoteHead)
			if err != nil {
				return err
			}
			result.Unrelated = inventory

			if unrelated == detectOnly {
				// Classify and stop HERE — before the schema guard, the scratch sweep, the
				// snapshot, and every reset — so the base-assuming export path is unreachable
				// and both stores are untouched (no partial write). [LAW:no-silent-failure] an
				// unmergeable divergence is surfaced as its own state, never crashed through an
				// absent merge-base; the union is reached only by the explicit combine choice.
				result.State = storage.SyncReconcileUnrelated
				return nil
			}
			// unionCombine: replay the union of both sides. combine authors replay commits
			// ON the remote head, so it takes the SAME safe-replay envelope as the three-way
			// path (schema-ahead refusal included). The empty base degrades the merge to a
			// two-way union; combineFromAnchors is the only difference from the shared path.
			// [LAW:dataflow-not-control-flow] the handling value selects the export producer,
			// not a duplicated engine.
			return s.replayUnderGuard(ctx, remote, trimmedBranch, plan, func(ctx context.Context, guard *snapshotGuard, scratch reconcileScratch, head fetchedHead) error {
				return s.combineFromAnchors(ctx, &result, settle, guard, plan.dataBranch, scratch, plan.localHead, head)
			})
		}

		return s.replayUnderGuard(ctx, remote, trimmedBranch, plan, func(ctx context.Context, guard *snapshotGuard, scratch reconcileScratch, head fetchedHead) error {
			return s.reconcileFromAnchors(ctx, &result, settle, guard, plan.dataBranch, scratch, plan.localHead, baseCommit, head)
		})
	})
	if err != nil {
		return storage.SyncReconcileResult{}, err
	}
	return result, nil
}

// replayUnderGuard runs a mutating reconcile body — the shared-history three-way OR the
// no-base combine — inside the one safety envelope both need: refuse a remote head this
// binary may not write BEFORE any write (RemoteSchemaAheadError; a newer head it may write
// is replayed onto, since the replay writes a changed row in place), sweep any scratch branch a killed run abandoned
// (the commit lock guarantees every one is an orphan), derive this run's unique scratch name,
// and carry ONE snapshot guard across GC-contention retries so exactly one recovery point of
// the pre-reconcile head is taken however many attempts run.
// [LAW:single-enforcer] the mutation envelope is written once; the body is the only variable.
// [LAW:no-ambient-temporal-coupling] the schema-ahead verdict is on the plan's captured read
// of the remote head, so no concurrent fetch can shift the decision between guard and replay.
// A lift the body refuses at the ceiling leaves as SchemaCeilingLiftError, named for this
// remote and branch (nameLiftRefusal), as the schema-ahead refusal above is.
// The fetched head's schema and hold were read with the plan, once, with the
// reader the push judges a remote head by (remoteHeadAt), so a refusal
// here and one at the push name the head the same way. The hold rides into
// the body as the head's own value (fetchedHead): the first lift of that head
// refuses under it, before any merge or prose hold asks the operator for work
// a refusal would discard. [LAW:one-source-of-truth] one read of the hold per
// reconcile, however many attempts and branches lift the head.
func (s *Store) replayUnderGuard(ctx context.Context, remote storage.RemoteName, branch string, plan reconcilePlan, body func(ctx context.Context, guard *snapshotGuard, scratchBranch reconcileScratch, head fetchedHead) error) error {
	if err := refuseSchemaAhead(remote, branch, plan.remoteOperability); err != nil {
		return err
	}
	head := fetchedHead{hash: plan.remoteHead, hold: plan.remoteSchema.hold}
	// A leftover scratch branch is inert to a reconcile — never the data
	// branch, never pushed — so a sweep that fails is reported and the
	// reconcile goes on. [LAW:no-silent-failure]
	if err := s.deleteBranchesUnder(ctx, reconcileScratchPrefix+"-", ""); err != nil {
		fmt.Fprintf(s.stderr, "lit: reconcile could not sweep stale scratch branches: %v\n", err)
	}
	scratchBranch := newReconcileScratch()
	guard := newSnapshotGuard(s.stderr, s.doltRootDir, formatReconcileSnapshotLabel(time.Now()))
	return nameLiftRefusal(retryTransientGCContention(ctx, s.stderr, s.env.Deadlines(), func(ctx context.Context) error {
		return body(ctx, guard, scratchBranch, head)
	}, s.reconnect), remote, branch)
}

// fetchedHead is the remote head a reconcile adopts, with the schema hold
// recorded at that commit. The hold exists so a head a remote downgrade
// lowered is not re-raised and pushed back over the remote (schema_hold.go),
// so it bounds every lift of this head: the projection the merge reads and
// the spine the push can carry. [LAW:parse-dont-validate] the pair is read
// once (replayUnderGuard) and travels together, so no lift of the head can
// be handed another commit's hold.
type fetchedHead struct {
	hash string
	hold version.SchemaCeiling
}

// read is the head as a lift: its commit under its own hold.
func (h fetchedHead) read() commitRead {
	return commitRead{role: "remote head", commit: h.hash, hold: h.hold}
}

// unheldRole names a commit a reconcile lifts that no hold binds: every commit
// but the fetched head, whose lift only fetchedHead.read builds.
type unheldRole string

const (
	readBase         unheldRole = "base"
	readLocalHead    unheldRole = "local head"
	readFoldedCommit unheldRole = "folded commit"
)

// commitRead is one lift of a reconcile commit: the commit, the role it plays,
// and the hold that bounds the lift. [LAW:parse-dont-validate] the only value
// that carries a hold is fetchedHead.read, so no lift can pair a hold with a
// commit other than the head it rode in with; every failure of the lift names
// the role and commit.
type commitRead struct {
	role   string
	commit string
	hold   version.SchemaCeiling
}

func (r commitRead) String() string { return fmt.Sprintf("the %s %q", r.role, r.commit) }

// unheldRead is a lift of a commit no hold binds.
func unheldRead(role unheldRole, commit string) commitRead {
	return commitRead{role: string(role), commit: commit, hold: version.UnboundedSchemaCeiling()}
}

// reconcileFromAnchors reads the three exports at fixed commit hashes, runs the
// engine, and — when settled — builds the replayed spine (the folded commits'
// provenance steps, then the marker) on a scratch branch, then advances the data
// branch to it with one atomic reset. ALL intermediate branch movement (the
// reset-based reads, the spine's commits) happens on the scratch branch, so the
// data branch never leaves localHead until the spine is fully built; the data
// branch then moves exactly once, atomically, to a finished commit. An
// interruption anywhere before that single reset leaves the data branch (and the
// local work on it) untouched at localHead. [LAW:no-silent-failure] local
// commits are never orphaned by a partial reconcile. It is idempotent: a retry
// re-creates the scratch branch from the same fixed anchors and re-derives the
// same result.
func (s *Store) reconcileFromAnchors(ctx context.Context, result *storage.SyncReconcileResult, settle settleFn, guard *snapshotGuard, dataBranch string, scratch reconcileScratch, localHead, baseCommit string, remoteHead fetchedHead) error {
	return s.runOnScratch(ctx, dataBranch, []string{scratch.spine, scratch.read}, localHead, attemptOnce, func() error {
		// A loop the base held is history: the replay reports the cuts made to
		// the two heads, whose content is what lands.
		base, _, err := s.exportAtCommit(ctx, scratch.read, unheldRead(readBase, baseCommit))
		if err != nil {
			return err
		}
		return s.mergeAndReplay(ctx, result, settle, guard, dataBranch, scratch, localHead, remoteHead, []string{remoteHead.hash, baseCommit}, base, reconcileCommitMessage, storage.SyncReconcileLinearized)
	})
}

// combineFromAnchors is reconcileFromAnchors with NO base: the two unrelated heads are
// unioned by degrading the three-way merge to a two-way over an empty base, so every id on
// only one side is taken from it and every id on BOTH is field-resolved with no base (prose
// held for the agent). It reuses the identical scratch lifecycle and safe-replay — the only
// difference from the shared path is the empty base and the labels — so nothing is dropped
// and no side is picked. [LAW:one-source-of-truth] one merge-and-replay tail, two producers.
func (s *Store) combineFromAnchors(ctx context.Context, result *storage.SyncReconcileResult, settle settleFn, guard *snapshotGuard, dataBranch string, scratch reconcileScratch, localHead string, remoteHead fetchedHead) error {
	return s.runOnScratch(ctx, dataBranch, []string{scratch.spine, scratch.read}, localHead, attemptOnce, func() error {
		// [LAW:types-are-the-program] no merge-base is the empty export, which merge.ThreeWay
		// reads as "both sides changed every field from empty" — exactly the two-way union.
		return s.mergeAndReplay(ctx, result, settle, guard, dataBranch, scratch, localHead, remoteHead, []string{remoteHead.hash}, model.Export{}, combineCommitMessage, storage.SyncReconcileCombined)
	})
}

// foldedCommit is one commit of the folded side's chain — the provenance the
// replay preserves: what the commit said, when it happened, and who authored
// it. It is read off dolt_log at fixed anchors, so a retried attempt sees the
// identical chain. [FRAMING:representation] the chain is the folded side's own
// map of its history; the replay re-lands that map on the new spine instead of
// flattening it into one squash.
type foldedCommit struct {
	hash    string
	message string
	author  string
	date    time.Time
}

// foldedChainQuery spells, as a dolt_log query and its bound arguments, the
// commits reachable from head that no commit of remoteSide reaches. For a
// divergence remoteSide is what the remote is known to hold: its head, and
// the base. One spelling serves every divergence shape: on a shared base the
// base is an ancestor of the remote head and adds nothing, so it is exactly
// the ahead commits; under a fork-point base the remote head reaches none of
// local's history and the base cuts the chain at the fork; on unrelated
// histories, with no base, it is the entire local chain. So no caller
// re-derives "the folded side" from the divergence's shape.
// [LAW:one-source-of-truth] [LAW:dataflow-not-control-flow]
func foldedChainQuery(columns, head string, remoteSide ...string) (string, []any) {
	args := []any{head}
	for _, commit := range remoteSide {
		args = append(args, "^"+commit)
	}
	return fmt.Sprintf(`SELECT %s FROM dolt_log(%s)`, columns, strings.TrimSuffix(strings.Repeat("?, ", len(args)), ", ")), args
}

// readFoldedChain lists the folded side's commits oldest-first — replay order —
// with the message, author, and timestamp each replayed commit preserves.
// remoteSide is foldedChainQuery's. The revisions are bound, not interpolated.
func readFoldedChain(ctx context.Context, db *sql.DB, localHead string, remoteSide ...string) ([]foldedCommit, error) {
	query, args := foldedChainQuery("commit_hash, committer, email, date, message", localHead, remoteSide...)
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("read folded chain of %s excluding %v: %w", localHead, remoteSide, err)
	}
	defer rows.Close()
	var chain []foldedCommit
	for rows.Next() {
		var c foldedCommit
		var committer, email string
		if err := rows.Scan(&c.hash, &committer, &email, &c.date, &c.message); err != nil {
			return nil, fmt.Errorf("scan folded chain commit: %w", err)
		}
		c.author = fmt.Sprintf("%s <%s>", committer, email)
		chain = append(chain, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate folded chain: %w", err)
	}
	if len(chain) > 0 && chain[0].hash != localHead {
		// The newest folded commit IS the local head by construction; anything else
		// means the chain read answered for different anchors than the plan captured,
		// and replaying it would attribute the wrong provenance. [LAW:no-silent-failure]
		return nil, fmt.Errorf("folded chain starts at %q, want local head %q", chain[0].hash, localHead)
	}
	// dolt_log lists newest-first; reverse into replay (oldest-first) order.
	for i, j := 0, len(chain)-1; i < j; i, j = i+1, j-1 {
		chain[i], chain[j] = chain[j], chain[i]
	}
	return chain, nil
}

// replayStep is one forward commit of the provenance replay: the projected
// backlog content to land, under the folded commit's own stamp. Steps whose
// projection equals the spine's prior state land nothing — a migration or
// bookkeeping commit that touched no issue writes no rows and Dolt's
// empty-diff skip drops the commit.
//
// Two authorities meet here and must not be confused. The Go-side diff
// (diffExports) decides which ROWS to write; Dolt decides whether a COMMIT
// exists. The diff never suppresses a commit and never reports how many
// landed — commitReplayAndAdvance reads that count back off the spine Dolt
// actually built — so "did this folded commit change anything" still has
// exactly one answer, and it is Dolt's. [LAW:one-source-of-truth]
type replayStep struct {
	export model.Export
	stamp  commitStamp
}

// foldStepper produces the provenance replay's steps ON DEMAND: step i is the
// backlog AS OF the i-th folded commit merged against theirs over base — the
// folded side's history as it lands on the spine, so each replayed commit's
// diff is that commit's own change in union terms. The merge's Provisional
// export makes every step total (an on-both prose divergence carries the
// deterministic tiebreak value mid-chain; the settled truth still lands in the
// terminal marker).
//
// Because steps are produced one at a time rather than returned as a slice, the
// replay holds ONE projected export at a time instead of the chain's worth, so
// peak memory tracks the backlog and not the product of backlog and chain
// length. That is only expressible because the read lands on the scratch pair's
// read branch (see reconcileScratch), leaving the spine the writer is building
// untouched.
//
// [LAW:effects-at-boundaries] the read is the only effect; the projection is
// merge.ThreeWay, unchanged and pure. [LAW:one-source-of-truth] the merge policy
// stays in the merge package — nothing here re-derives what a commit changed.
type foldStepper struct {
	store      *Store
	readBranch string
	chain      []foldedCommit
	base       model.Export
	theirs     model.Export
}

// len reports how many provenance steps the replay will attempt. Dolt decides
// how many actually LAND — an empty diff commits nothing — and the caller reads
// that count back off the spine.
func (f foldStepper) len() int { return len(f.chain) }

// foldCollisionError carries a fold step's refusal as DATA rather than prose, so
// the collisions found mid-chain reach the reconcile boundary and land in the same
// SyncReconcileIDCollision result — same block, same guidance, same owner
// notification — as one classified at the head. [LAW:no-silent-failure]
type foldCollisionError struct {
	commit     string
	collisions []merge.Collision
}

func (e foldCollisionError) Error() string {
	return fmt.Sprintf("replay folded commit %s: an id names a different ticket on each side", e.commit)
}

// step projects the i-th folded commit. Every step reads its own commit,
// including the newest: it costs one export read to keep the loop uniform, and
// the alternative — special-casing the last step to reuse the caller's
// already-merged export — buys nothing once the steps are streamed and would
// reintroduce a branch whose two arms must be proven equal by argument rather
// than by construction. [LAW:dataflow-not-control-flow] the same operations run
// on every iteration; only the commit differs.
func (f foldStepper) step(ctx context.Context, i int) (replayStep, error) {
	c := f.chain[i]
	// A loop a folded commit held is history the head has moved past or still
	// holds; the head's cut is the one reported.
	at, _, err := f.store.exportAtCommit(ctx, f.readBranch, unheldRead(readFoldedCommit, c.hash))
	if err != nil {
		return replayStep{}, err
	}
	// mergeAndReplay's refusal classified ours@localHead; a row a folded commit
	// still held and localHead no longer does reaches Classify only here, so the
	// step refuses rather than landing a fused row in committed history.
	projected, err := merge.ThreeWay(f.store.records, f.base, at, f.theirs)
	if err != nil {
		return replayStep{}, fmt.Errorf("replay folded commit %s: %w", c.hash, err)
	}
	if len(projected.Collisions) > 0 {
		return replayStep{}, foldCollisionError{commit: c.hash, collisions: projected.Collisions}
	}
	export, ok := projected.Provisional()
	if !ok {
		return replayStep{}, fmt.Errorf("replay folded commit %s: %w", c.hash, model.RecordConflictError{Conflicts: projected.Conflicts})
	}
	return replayStep{
		export: export,
		stamp:  commitStamp{Message: c.message, Date: c.date, Author: c.author},
	}, nil
}

// replayDeltaOnScratch lands one step as one commit on the reconcile spine
// branch — a SINGLE attemptMutation, deliberately without
// withStampedMutation's self-rotating transient retry. A transient failure
// bubbles raw to replayUnderGuard's outer retryTransientGCContention, the
// replay's one rotation, whose next attempt re-enters runOnScratch and
// re-creates BOTH scratch branches as its FIRST op — the whole spine is rebuilt
// from the fixed anchors on the fresh connection, which also re-seeds the
// spine writer from a fresh read, so no delta can ever be applied against a
// predecessor a dead connection believed in. An inner retry would rotate a
// second time inside the outer one's attempt, past the one rotation its budget
// is sized for. [LAW:no-ambient-temporal-coupling] scratch-session recovery
// has exactly one owner: the outer scratch-rebuilding retry.
// [LAW:single-enforcer] the commit lock still wraps it (re-entrant under the
// reconcile's held lock), and the write body is the same applyExportDelta the
// ordinary import pipeline bottoms out in.
//
// meta is the meta rows the commit sets beside the delta, in the same
// transaction.
func (s *Store) replayDeltaOnScratch(ctx context.Context, delta exportDelta, stamp commitStamp, meta []metaRow) error {
	return s.withCommitLock(ctx, func(ctx context.Context) error {
		return s.attemptMutation(ctx, stamp, func(ctx context.Context, tx *sql.Tx) error {
			if err := applyExportDelta(ctx, tx, delta); err != nil {
				return err
			}
			return s.setMetaRows(ctx, tx, meta)
		})
	})
}

// spineWriter lands successive projected exports on the replay's spine branch,
// each written as the DIFFERENCE from the one it landed before — so a folded
// commit that touched one issue costs one issue's worth of SQL instead of a
// wholesale rewrite of every table.
//
// A delta is only correct relative to what the tables actually hold, and that
// makes "the previous export" the dangerous kind of precondition: pass the
// wrong one and the tables silently disagree with the history, with no error
// and nothing to point at. So it is not a parameter. The writer OWNS the
// landed state — seeded in newSpineWriter from a real read of the spine, then
// advanced only by a landing that succeeded. A caller cannot supply a stale or
// invented predecessor because a caller never supplies one at all.
// [LAW:types-are-the-program] the unrepresentable state is the whole point.
type spineWriter struct {
	store  *Store
	branch string
	// landed is what the spine branch holds right now: read at construction,
	// replaced only after replayDeltaOnScratch reports success, so a failed
	// landing leaves it describing the state that is still really there.
	landed model.Export
	// writerEntry is what the marker commit sets for this checkout's writer
	// record entry: decided at construction from the entry the spine holds,
	// which no replay step changes.
	writerEntry writerWrite
	// rows counts, by table, what every landing so far removed, wrote in
	// place and added, advanced with landed.
	rows map[string]storage.RowWrites
}

// newSpineWriter switches to the spine branch and seeds the writer by EXPORTING
// what is actually there, rather than assuming it equals the remote-head export
// the caller already read. The two should be identical — the spine was just
// reset and lifted to that head — but "should be" is the assumption that turns
// a delta into corruption, and one export read is a trivial price for deleting
// it. [FRAMING:representation] seed from the territory, not from the map. The
// writer record entry is read off the spine the same way.
func (s *Store) newSpineWriter(ctx context.Context, branch string) (*spineWriter, error) {
	if err := s.checkout(ctx, branch); err != nil {
		return nil, fmt.Errorf("switch to reconcile spine branch %q: %w", branch, err)
	}
	landed, err := s.Export(ctx)
	if err != nil {
		return nil, fmt.Errorf("read reconcile spine base state: %w", err)
	}
	stamp := s.writerStamp()
	held, err := s.getMeta(ctx, nil, stamp.key())
	if err != nil {
		return nil, fmt.Errorf("read this checkout's writer record entry on the spine: %w", err)
	}
	entry, err := stamp.over(held)
	if err != nil {
		return nil, err
	}
	return &spineWriter{store: s, branch: branch, landed: landed, writerEntry: entry, rows: map[string]storage.RowWrites{}}, nil
}

// land commits next onto the spine under stamp, with every ticket inside an
// epic and every rank key held by one issue, and says what it had to change.
// It switches to the spine branch first because the caller is expected to have
// just read history on the read branch; the switch is unconditional so that no
// landing depends on which branch a previous operation happened to leave the
// session on.
// [LAW:no-ambient-temporal-coupling]
//
// Every sync write lands through here — each folded commit's projection and
// every settling export, merged or taken — so this is where a backlog the data
// added up to is brought under the store's rules: a purge on one side can drop
// the epic a ticket on the other side was filed under, and two sides that each
// ranked a different pair can merge two rows onto one key. [LAW:single-enforcer]
//
// meta is the meta rows the landing's commit sets beside the backlog: none
// for a replay step, whose commit carries its folded commit's backlog change
// and nothing else.
func (w *spineWriter) land(ctx context.Context, next model.Export, stamp commitStamp, meta []metaRow) (storage.Landing, error) {
	if err := w.store.checkout(ctx, w.branch); err != nil {
		return storage.Landing{}, fmt.Errorf("switch to reconcile spine branch %q: %w", w.branch, err)
	}
	landed, landing, err := landExport(next)
	if err != nil {
		return storage.Landing{}, err
	}
	delta, err := diffExports(w.store.records, w.landed, landed)
	if err != nil {
		return storage.Landing{}, err
	}
	if err := w.store.replayDeltaOnScratch(ctx, delta, stamp, meta); err != nil {
		return storage.Landing{}, err
	}
	w.landed = landed
	for table, n := range delta.rowWrites() {
		sum := w.rows[table]
		w.rows[table] = storage.RowWrites{Removed: sum.Removed + n.Removed, Changed: sum.Changed + n.Changed, Added: sum.Added + n.Added}
	}
	return landing, nil
}

// settle lands the settling export as the reconcile's marker commit, which
// commits even when it changes nothing and carries this checkout's writer
// record entry: the head it settles on is this checkout's to push, and the
// steps before it carried backlog changes only. It reports whether it set the
// entry, which it leaves alone when the remote's head already holds it
// current.
func (w *spineWriter) settle(ctx context.Context, next model.Export, message string) (storage.Landing, storage.WriterRecordOutcome, error) {
	landing, err := w.land(ctx, next, commitStamp{Message: message, AllowEmpty: true}, w.writerEntry.rows)
	if err != nil {
		return storage.Landing{}, storage.WriterRecordNotReached, err
	}
	return landing, w.writerEntry.outcome, nil
}

// holdForCollisions is the ONE conversion from "an id names two tickets" to a
// reconcile outcome, whether the classification happened at the head or inside the
// fold replay. Pending is cleared because a collision is not a divergence an agent
// can finish. [LAW:single-enforcer]
func holdForCollisions(result *storage.SyncReconcileResult, collisions []merge.Collision) {
	result.State = storage.SyncReconcileIDCollision
	result.Collisions = collisions
	result.Pending = nil
}

// mergeAndReplay is the merge-settle-replay tail shared by the shared-history three-way and
// the no-base combine: on the scratch branch it reads ours@localHead and theirs@remoteHead,
// merges them against base (a real base's export, or the empty export for a combine),
// and either refuses an id that names two tickets, holds the prose divergence for the
// agent, or replays the folded chain — the local commits no commit of remoteSide reaches
// (foldedChainQuery) — forward onto remoteHead, each folded commit under its own
// provenance, settled by the marker commit carrying message — landing settledState. The
// caller has already read base (or left it empty), so the ONLY difference between the two
// producers is that value, remoteSide and the two labels — the safety-critical replay is
// written once.
// [LAW:single-enforcer] [LAW:dataflow-not-control-flow] base/remoteSide/message/state are
// values, not a branch duplicated through the replay.
func (s *Store) mergeAndReplay(ctx context.Context, result *storage.SyncReconcileResult, settle settleFn, guard *snapshotGuard, dataBranch string, scratch reconcileScratch, localHead string, remoteHead fetchedHead, remoteSide []string, base model.Export, message string, settledState storage.SyncReconcileState) error {
	ours, oursCut, err := s.exportAtCommit(ctx, scratch.read, unheldRead(readLocalHead, localHead))
	if err != nil {
		return err
	}
	// The spine's lift of the same commit cuts and reports what this read cut.
	// Bound by the head's hold, this read is where a held remote refuses, before
	// the merge and any prose the operator would settle for nothing.
	theirs, _, err := s.exportAtCommit(ctx, scratch.read, remoteHead.read())
	if err != nil {
		return err
	}

	merged, err := merge.ThreeWay(s.records, base, ours, theirs)
	if err != nil {
		return err
	}
	if len(merged.Collisions) > 0 {
		// An id names a different ticket on each side. This is checked ahead of the
		// prose hold because it is not the same KIND of thing: held prose is one
		// ticket awaiting an author's merged text, and a resolution the agent
		// supplies finishes it. Two tickets under one id have no merged text to
		// supply — whatever an agent wrote would be a third ticket neither machine
		// filed — so no settle policy, autonomous or resolved, may proceed past
		// this. The data branch is still at localHead, so the clone keeps working
		// on its own truth while the operator re-files one of the two.
		// [LAW:no-silent-failure] [LAW:parse-dont-validate] the engine refuses the
		// merge rather than returning a well-formed row that means nothing.
		holdForCollisions(result, merged.Collisions)
		return nil
	}
	if len(merged.Conflicts) > 0 {
		// A record both sides hold with different content, under a
		// declaration whose tie settles none: no settle policy may keep one
		// side's row, so nothing is written and the data branch stays at
		// localHead. [LAW:no-silent-failure]
		return model.RecordConflictError{Conflicts: merged.Conflicts}
	}
	settled, err := settle(merged)
	if err != nil {
		return err
	}
	settled.export = s.landStatusSettles(settled.export, merged.StatusSettles)
	if len(settled.pending) > 0 {
		// Prose still diverges on both sides: commit nothing. The data branch is still
		// at localHead (only the scratch branch moved), so the clone keeps working on
		// local truth, still diverged; the unresolved divergence IS the durable
		// pending state, re-derivable from the refs rather than a snapshot that can
		// drift. [LAW:one-source-of-truth] [LAW:no-silent-failure] never auto-committed
		// by picking a side. The resolved finalize reaches here only when the agent's
		// resolutions no longer match the live divergence, so this same path
		// re-surfaces the CURRENT state.
		//
		// A fold-only collision waits behind this hold: the stepper is not built until
		// prose settles, and finding those eagerly costs a full folded-chain export on
		// every attempt. Deferred, never dropped. [LAW:carrying-cost]
		result.State = storage.SyncReconcileProsePending
		result.Pending = settled.pending
		return nil
	}

	chain, err := readFoldedChain(ctx, s.db, localHead, remoteSide...)
	if err != nil {
		return err
	}
	stepper := foldStepper{store: s, readBranch: scratch.read, chain: chain, base: base, theirs: theirs}
	landing, err := s.commitReplayAndAdvance(ctx, guard, dataBranch, scratch, remoteHead, message, settled.export, stepper, oursCut)
	var foldCollision foldCollisionError
	if errors.As(err, &foldCollision) {
		holdForCollisions(result, foldCollision.collisions)
		return nil
	}
	if err != nil {
		return err
	}
	result.State = settledState
	result.Pending = nil
	landing.landing.Settled = model.SettleRecords(merged.StatusSettles)
	landing.report(result)
	result.ProseRecorded = settled.proseRecorded
	return nil
}

// commitReplayAndAdvance is the snapshot-guarded safe-replay every mutating reconcile
// shares: on the spine branch it adopts remoteHead as the base, LIFTS it to this
// binary's schema, replays the folded side's provenance steps as individual forward
// commits, settles with the marker commit carrying export under message, snapshots the
// pre-mutation data branch, then advances the data branch to that finished commit with
// one atomic reset. The caller has already decided export and supplied a stepper — a
// field-aware three-way merge or a wholesale take-one — so this owns only the replay,
// identically for both. It returns how many provenance steps actually landed (Dolt
// drops the empty-diff ones), read back off the spine it built. [LAW:single-enforcer]
// the safety-critical replay is written once.
//
// The loop reads one step and lands it before reading the next, which is what keeps
// the replay bounded: the stepper reads history on the scratch pair's read branch
// while the writer accumulates the spine on the other, so no projected export outlives
// the commit it produced. Both halves address their branch by name on every operation,
// so the interleaving never depends on call order to keep a destructive reset off the
// spine.
//
// The marker commit is unconditional (allow-empty): the operation that produced this
// history must be named IN the history even when the folded side's last state already
// equals the settled result — and its diff, when there is one, is exactly what the
// merge policy decided beyond the folded side's own content (the discard of a take,
// the agent's prose resolutions), plus this checkout's writer record entry when the
// remote head held it not current (writer_record.go), which undo reads as no write.
// The steps before it carry the folded side's provenance; the marker carries the
// reconcile's.
//
// localCut is the parent edges the lift of the local head cut, when the local
// head's content is what the replay settles on; the remote head's lift happens
// here, on the spine, and the landing reports both.
//
// The lift is required when remoteHead is older-schema: the replay writes this
// binary's columns, which the remote commit's table may not yet have; lifting first
// (reusing the migration chain) lands the schema DDL with the first landing commit,
// still only on the scratch branch — the data branch never holds a half-migrated
// intermediate because it is untouched until the single atomic reset.
// [LAW:no-ambient-temporal-coupling] no observer sees a half-built state; it lives
// only on the scratch branch.
func (s *Store) commitReplayAndAdvance(ctx context.Context, guard *snapshotGuard, dataBranch string, scratch reconcileScratch, remoteHead fetchedHead, message string, export model.Export, stepper foldStepper, localCut []storage.Unlooped) (replayLanding, error) {
	if err := s.checkout(ctx, scratch.spine); err != nil {
		return replayLanding{}, fmt.Errorf("switch to reconcile spine branch %q: %w", scratch.spine, err)
	}
	// The spine's lift is the one whose result a push carries, so it runs
	// under the hold that rode in with the head (fetchedHead): a head a remote
	// downgrade lowered is adopted no higher than its hold, whatever this lit's
	// registry carries, and a refusal names that head as the holder.
	remoteCut, err := s.resetAndLift(ctx, remoteHead.read())
	if err != nil {
		return replayLanding{}, fmt.Errorf("adopt on spine branch %q: %w", scratch.spine, err)
	}
	// The lift's own changes (schema DDL, migration bookkeeping, the cut of a
	// parent loop the remote head held) land as the machinery's own named
	// commit — or no commit at all on a current-schema, loop-free head — so the
	// first provenance step's diff is purely its folded commit's change, never
	// lift work that was not its own. Committed via the
	// single-attempt commitWorkingSetOnce for the same reason every commit
	// below goes through replayDeltaOnScratch: a self-rotating retry would
	// resume on the data branch (see replayDeltaOnScratch).
	if err := s.commitWorkingSetOnce(ctx, s.db, commitStamp{Message: reconcileLiftCommitMessage}); err != nil {
		return replayLanding{}, fmt.Errorf("commit schema lift of %v: %w", remoteHead.read(), err)
	}
	liftedBase, err := readDoltHead(ctx, s.db)
	if err != nil {
		return replayLanding{}, fmt.Errorf("read lifted base: %w", err)
	}
	// The writer is constructed AFTER the lift commit, so the state it seeds
	// itself with is the spine's real starting content — the remote head at this
	// binary's schema — and every step below is written as the difference from
	// what the step before it actually landed.
	writer, err := s.newSpineWriter(ctx, scratch.spine)
	if err != nil {
		return replayLanding{}, err
	}
	// Read one step, land one step: the projected export for commit i is
	// produced, written, and released before commit i+1 is read, so the replay's
	// peak memory is a fixed handful of exports whatever the chain's length.
	for i := 0; i < stepper.len(); i++ {
		step, err := stepper.step(ctx, i)
		if err != nil {
			return replayLanding{}, err
		}
		// A step's landing is not reported: the settling export below is what
		// the backlog holds once the replay is done, and its landing is the one
		// that stands.
		if _, err := writer.land(ctx, step.export, step.stamp, nil); err != nil {
			return replayLanding{}, fmt.Errorf("replay folded commit %q: %w", step.stamp.Message, err)
		}
	}
	landing, writerRecord, err := writer.settle(ctx, export, message)
	if err != nil {
		return replayLanding{}, err
	}
	// A loop either head held was cut by its lift before any landing saw it, so
	// the settling landing's own cuts are only the loops the merge closed; the
	// heads' cuts join them, so the report names every edge this sync took
	// away. [LAW:nothing-unseen]
	landing.Unlooped = unionUnlooped(localCut, remoteCut, landing.Unlooped)
	replayedCommit, err := readDoltHead(ctx, s.db)
	if err != nil {
		return replayLanding{}, fmt.Errorf("read replayed commit: %w", err)
	}
	// What landed is what Dolt kept, not what was attempted: count the spine
	// segment above the lifted base and subtract the marker, so the reported
	// number is folded-side provenance only. [FRAMING:representation]
	landed, err := countCommitsInRange(ctx, s.db, liftedBase, replayedCommit)
	if err != nil {
		return replayLanding{}, err
	}
	replayed := landed - 1

	// Snapshot-first: capture the pre-mutation filesystem state so this automatic
	// data-branch advance is reversible via `lit snapshots restore`. The data branch
	// is still at its pre-reconcile head at this point (only the scratch branch
	// moved), so the snapshot preserves exactly the clone's pre-reconcile local truth.
	// [LAW:no-silent-failure] a failed snapshot aborts BEFORE the data branch moves,
	// rather than performing an irreversible automatic mutation with no recovery point.
	// The guard is owned by the caller and shared across GC-contention retries, so
	// ensure() takes exactly one snapshot no matter how many attempts run.
	if _, err := guard.ensure(ctx); err != nil {
		return replayLanding{}, fmt.Errorf("snapshot before reconcile: %w", err)
	}

	// Advance the data branch to the finished commit with one atomic reset. This is
	// the only mutation of the data branch; before it, the data branch is at its
	// pre-reconcile head, after it, at the complete replayed spine — never an
	// in-between, and the commit it lands is the one counted above. [LAW:one-source-of-truth]
	// one authoritative ordering; no per-machine merge-commit DAG — linear history that
	// fast-forward pushes.
	if err := s.landScratch(ctx, dataBranch, replayedCommit, attemptOnce); err != nil {
		return replayLanding{}, fmt.Errorf("advance %q to replayed commit: %w", dataBranch, err)
	}
	// The data branch now durably holds the result; roll the recovery snapshots off to
	// the retention budget. [LAW:single-enforcer] pruneAutomaticSnapshots is the one
	// retention rule for every automatic kind.
	//
	// The prune runs AFTER the durable advance, so a prune failure must NOT be promoted
	// to fail the reconcile — the replay already committed, and returning an error here
	// would report a successful reconcile as failed (and a retry would find it already
	// resolved). A leftover un-pruned snapshot is inert, exactly like the leftover
	// scratch branch leaveScratch tolerates, so pruneAfterLanding records it for the
	// command to report. [LAW:no-silent-failure] loud, but not a false failure over a
	// durable success.
	s.pruneAfterLanding(ctx)
	return replayLanding{replayed: replayed, rows: writer.rows, landing: landing, writerRecord: writerRecord}, nil
}

// pruneAfterLanding rolls the recovery snapshots off once a reconcile's outcome
// has durably landed and records the prune for SnapshotPrunes, which the sync
// session's close prints and puts on the event: an invocation can reconcile
// more than once, and a reconcile can fail after its landing, and neither
// loses a prune. Every reconcile landing prunes through it. [LAW:single-enforcer]
func (s *Store) pruneAfterLanding(ctx context.Context) {
	_, err := s.pruneAutomaticSnapshots(ctx)
	s.snapshotPrunes = append(s.snapshotPrunes, storage.SnapshotPrune{Err: err})
}

// SnapshotPrunes is every prune a reconcile ran after its outcome landed since
// the store opened, oldest first.
func (s *Store) SnapshotPrunes() []storage.SnapshotPrune {
	return slices.Clone(s.snapshotPrunes)
}

// unionUnlooped joins the cuts of several lifts and landings, each edge named
// once, at its first sighting: both heads of a sync hold a loop they inherited
// from their base, and their lifts cut it identically.
func unionUnlooped(sets ...[]storage.Unlooped) []storage.Unlooped {
	var out []storage.Unlooped
	for _, set := range sets {
		for _, cut := range set {
			if !slices.ContainsFunc(out, func(seen storage.Unlooped) bool {
				return seen.IssueID == cut.IssueID && seen.Parent == cut.Parent
			}) {
				out = append(out, cut)
			}
		}
	}
	return out
}

// replayLanding is what a replay landed: how many of the folded side's commits
// landed ahead of the marker, what landing the settling export changed, and
// what the marker did with this checkout's writer record entry.
type replayLanding struct {
	replayed     int
	rows         map[string]storage.RowWrites
	landing      storage.Landing
	writerRecord storage.WriterRecordOutcome
}

// report records what the replay landed on the reconcile's result.
// [LAW:single-enforcer] every replaying reconcile reports through here.
func (l replayLanding) report(result *storage.SyncReconcileResult) {
	result.Replayed = l.replayed
	result.ReplayedRows = l.rows
	result.Landing = l.landing
	result.WriterRecord = l.writerRecord
}

// countCommitsInRange counts the commits reachable from head but not from
// exclusiveBase — the spine segment a replay built, marker included. It reuses
// the folded-chain spelling, so "the segment between two anchors" has one
// definition. [LAW:one-source-of-truth]
func countCommitsInRange(ctx context.Context, db *sql.DB, exclusiveBase, head string) (int, error) {
	var count int
	query, args := foldedChainQuery("COUNT(*)", head, exclusiveBase)
	if err := db.QueryRowContext(ctx, query, args...).Scan(&count); err != nil {
		return 0, fmt.Errorf("count replayed commits %s..%s: %w", exclusiveBase, head, err)
	}
	return count, nil
}

// resetAndLift hard-resets the (scratch) branch to a commit and then lifts the
// working set to this binary's registry schema. The reset adopts that commit's
// schema — which may be OLDER than the binary's when the commit was written by a
// prior lit version (the multi-machine schema-skew the reconcile must be total
// over) — so the lift replays the missing migrations' DDL, filling new columns
// with their NULL/default, before any read or write against the working set. On
// a commit already at registry max (the common case — the local head is always
// current) the lift is a no-op. It is safe because the caller runs it only on
// the throwaway scratch branch, never the data branch.
// [LAW:types-are-the-program] the reconcile's input domain includes "an anchor
// at an older schema version"; resetAndLift is what makes that state legal to
// read and write instead of a raw backend error. [LAW:one-source-of-truth] the
// lift reuses the migration chain, not a second schema-adaptation path.
//
// The lift also cuts every parent loop the commit holds, and names each cut
// (cutParentLoops): a commit an older lit or a hand edit wrote can hold one,
// and every read of a commit hydrates, which a loop refuses — so without the
// cut, one looped commit anywhere in the history a sync reads would refuse that
// sync on every attempt, and a repair at the head could not reach it.
//
// at.hold is the schema hold that bounds the lift beside the released-schema
// ceiling: the fetched head's own for every lift of that head (fetchedHead),
// the unbounded ceiling for any other commit. The local head and the base
// are lifted only to be read and discarded, so their holds bind nothing:
// bound by its own hold, a checkout whose head is held, or whose base was
// held before the remote was lifted, could never settle.
// [LAW:dataflow-not-control-flow] the ceiling is a value the caller holds,
// not a mode the lift reads off the working set.
func (s *Store) resetAndLift(ctx context.Context, at commitRead) ([]storage.Unlooped, error) {
	// An earlier lift on this branch leaves the tables its migrations created
	// untracked in the working set (the lift commits nothing). The exact reset
	// drops them: kept, the next lift re-runs a CREATE TABLE against a table
	// the previous lift left behind, or reads its rows as if they belonged to
	// this commit.
	if err := resetExactlyToRef(ctx, s.db, at.commit); err != nil {
		return nil, fmt.Errorf("reset scratch to %v: %w", at, err)
	}
	if err := s.liftWorkingSetToRegistry(ctx, at.hold); err != nil {
		return nil, fmt.Errorf("lift %v to current schema: %w", at, err)
	}
	unlooped, err := cutParentLoops(ctx, s.db)
	if err != nil {
		return nil, fmt.Errorf("cut parent loops in %v: %w", at, err)
	}
	return unlooped, nil
}

// cutParentLoops deletes from the working set the parent edges storage.Unloop
// names for the hierarchy stored there, and returns them. It reads the edges
// straight from the relations table, the one read a loop does not refuse.
// [LAW:one-source-of-truth] the restore's landing and this cut choose an edge
// by one rule, so a loop is cut the same way whichever of them meets it.
func cutParentLoops(ctx context.Context, db *sql.DB) ([]storage.Unlooped, error) {
	parentOf, err := loadParentEdges(ctx, db)
	if err != nil {
		return nil, err
	}
	unlooped := storage.Unloop(parentOf)
	for _, cut := range unlooped {
		if err := relationWrites.removeRow(ctx, db, relationKey{srcID: cut.IssueID, dstID: cut.Parent, kind: model.RelParentChild}); err != nil {
			return nil, err
		}
	}
	return unlooped, nil
}

// exportAtCommit switches to the reconcile's READ branch, resets it to a
// commit, lifts it to the current schema, and exports it, with the parent edges
// the lift cut. Reading at a revision this way reuses the one canonical export
// path. Every failure names the read (at). [LAW:single-enforcer]
//
// Taking the branch as a parameter and switching to it here — rather than
// inheriting whatever branch the session happens to be on — is what makes the
// destructive reset safe to interleave with spine writes: the reset can only
// ever land on the branch named for being reset, never on the data branch and
// never on the spine the replay is accumulating.
// [LAW:no-ambient-temporal-coupling] the branch a reset lands on is an argument,
// not a consequence of call order.
//
// at.hold bounds the lift (resetAndLift), so a held remote refuses at its
// first read.
func (s *Store) exportAtCommit(ctx context.Context, readBranch string, at commitRead) (model.Export, []storage.Unlooped, error) {
	if err := s.checkout(ctx, readBranch); err != nil {
		return model.Export{}, nil, fmt.Errorf("switch to reconcile read branch %q to read %v: %w", readBranch, at, err)
	}
	unlooped, err := s.resetAndLift(ctx, at)
	if err != nil {
		return model.Export{}, nil, err
	}
	export, err := s.Export(ctx)
	if err != nil {
		return model.Export{}, nil, fmt.Errorf("export %v: %w", at, err)
	}
	return export, unlooped, nil
}

// activeBranch reads the session's current branch — the live data branch the
// reconcile must restore and advance.
func activeBranch(ctx context.Context, db *sql.DB) (string, error) {
	var branch string
	if err := db.QueryRowContext(ctx, `SELECT active_branch()`).Scan(&branch); err != nil {
		return "", fmt.Errorf("read active branch: %w", err)
	}
	return branch, nil
}

// commitHashOfRef returns the head commit hash of a ref (e.g. a remote-tracking
// ref). dolt_log(ref) lists commits reachable from ref newest-first, so LIMIT 1
// is its head. The ref is bound, not interpolated. [LAW:single-enforcer]
func commitHashOfRef(ctx context.Context, db *sql.DB, ref string) (string, error) {
	var head string
	if err := db.QueryRowContext(ctx, `SELECT commit_hash FROM dolt_log(?) LIMIT 1`, ref).Scan(&head); err != nil {
		return "", fmt.Errorf("read head of %q: %w", ref, err)
	}
	return head, nil
}

// mergeBaseResult is the outcome of a merge-base query: either the two refs share
// history — commit is their most-recent common ancestor — or they do not, and
// there is no base for a three-way merge. DOLT_MERGE_BASE raises
// doltdb.ErrNoCommonAncestor for the no-ancestor case; this type lifts that
// absence into an explicit discriminator so "no common ancestor" can never be
// mistaken for a commit hash and driven into the base-assuming export path, which
// resets to it and fails obscurely. [LAW:types-are-the-program] the absent base is
// unrepresentable as a commit; a caller reaches the hash only through shared(),
// which reports its absence.
type mergeBaseResult struct {
	commit  string
	hasBase bool
}

// shared reports the common-ancestor commit and whether one exists. When ok is
// false the two refs have unrelated histories and commit is meaningless.
func (r mergeBaseResult) shared() (commit string, ok bool) {
	return r.commit, r.hasBase
}

// mergeBase returns the merge-base of two refs — the most recent commit reachable
// from both, i.e. the three-way merge's base — or the unrelated-histories state
// when they share none. The refs are bound, not interpolated. DOLT_MERGE_BASE
// raises doltdb.ErrNoCommonAncestor for unrelated histories, and the driver's
// error unwraps to it; that is a domain state, carried as hasBase=false. Every
// other failure of the call is an error [LAW:no-silent-failure].
func mergeBase(ctx context.Context, db *sql.DB, ref1, ref2 string) (mergeBaseResult, error) {
	var base string
	err := db.QueryRowContext(ctx, `SELECT DOLT_MERGE_BASE(?, ?)`, ref1, ref2).Scan(&base)
	if errors.Is(err, doltdb.ErrNoCommonAncestor) {
		return mergeBaseResult{}, nil
	}
	if err != nil {
		return mergeBaseResult{}, fmt.Errorf("merge-base of %q and %q: %w", ref1, ref2, err)
	}
	return mergeBaseResult{commit: base, hasBase: true}, nil
}
