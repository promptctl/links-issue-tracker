package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// takeLocalCommitMessage labels the marker commit that settles a take-local
// resolution's forward replay onto the remote head, so the linear history names
// what produced it — distinct from the field-aware merge's
// reconcileCommitMessage. Its diff is the take's own act: the discard of the
// remote-only issues the owner approved dropping.
const takeLocalCommitMessage = "reconcile: take local backlog over unrelated remote history"

// takeRemoteCarryMessage labels the marker commit a take-remote lands on the
// remote head when local holds store-wide records the remote lacks, naming
// the collections it carried: "reconcile: carry local purge records over the
// adopted remote history".
func takeRemoteCarryMessage(records model.Registry, carried map[string]int) string {
	var plurals []string
	for _, c := range records.StoreWide() {
		if carried[c.Name()] > 0 {
			plurals = append(plurals, c.Plural())
		}
	}
	return "reconcile: carry local " + strings.Join(plurals, " and ") + " over the adopted remote history"
}

// takeApprovalToken derives the owner-approval token that authorizes destroying
// one side of THIS exact unrelated-history fork: a digest of both heads and the
// chosen side, the prose-resolve Fingerprint device lifted from field scope to
// whole-backlog scope. The owner approves a specific destruction — these ids, at
// these heads, this side — so any commit on either side (or approving one side
// and running the other) changes the token and voids the approval.
// [LAW:types-are-the-program] "the owner saw THIS fork and chose" becomes a
// checkable value rather than an assumption. Deliberately unexported: the only
// way to obtain a token is to run the take and read its refusal, so the
// destruction inventory has been surfaced before any approval can exist.
func takeApprovalToken(localHead, remoteHead string, choice storage.UnrelatedResolution) string {
	sum := sha256.Sum256([]byte("take:" + string(choice) + "\x00" + localHead + "\x00" + remoteHead))
	return hex.EncodeToString(sum[:6])
}

// OwnerApprovalRequiredError is the take gate's refusal: the divergence is real
// and takeable, but the supplied approval does not match this exact fork+side,
// so nothing was mutated. It carries everything the surface needs to put the
// decision in front of the OWNER — the current token, both heads, the
// both-sides inventory of what the take would keep and destroy — because the
// party who can lose work is the party who must authorize the loss.
// [LAW:parse-dont-validate] the error is the checkpoint's output: downstream
// rendering needs no second store read to describe the refusal.
type OwnerApprovalRequiredError struct {
	Choice storage.UnrelatedResolution
	// ApprovalToken is the token that WOULD authorize this take right now.
	ApprovalToken string
	// Stale is true when a token was supplied but no longer matches — the
	// backlog moved since it was issued, or it was issued for the other side.
	Stale                 bool
	LocalHead, RemoteHead string
	Ahead, Behind         int64
	Inventory             *storage.UnrelatedInventory
}

func (e OwnerApprovalRequiredError) Error() string {
	if e.Stale {
		return fmt.Sprintf("sync reconcile take %s: the supplied owner approval no longer matches this divergence (the backlog moved, or it was issued for the other side)", e.Choice)
	}
	return fmt.Sprintf("sync reconcile take %s is destructive and requires explicit owner approval", e.Choice)
}

// SyncResolveUnrelated settles an unrelated-history divergence by taking one side
// wholesale. It reads the SAME decision state the field-aware reconcile reads —
// captureReconcilePlan under the commit lock — and requires an unrelated divergence:
// a divergence WITH a common base is mergeable and must go through SyncReconcile,
// which preserves both sides' non-conflicting work rather than discarding a side, so
// this refuses it loudly rather than reset a mergeable backlog. [LAW:no-silent-failure]
//
// The chosen side's unique issues survive and the OTHER side's unique issues are
// discarded BY DESIGN, as is every issue a purge record on either side names; the
// both-sides inventory is read off the two anchors and carried on the result so the
// surface can report exactly what was dropped, never silently.
// [FRAMING:representation] the result names the discard.
//
// It is snapshot-guarded and GC-retry-wrapped like the three-way reconcile — the take
// is destructive, so a pre-mutation recovery point matters even more here. take-local,
// which authors replay commits on the remote head, also shares the three-way path's
// schema-ahead refusal (replayUnderGuard), and so does a take-remote that carries
// local purge records onto the remote head; a take-remote with none to carry adopts the
// remote head wholesale, authors no commit, and is exempt. CONSTRAINT (embedded Dolt
// one-RW-engine-per-path): runs INLINE/foreground on the caller's own engine, never a
// background worker.
//
// ownerApproval is the owner-confirmation step: the take runs only when it matches
// this exact fork+side's takeApprovalToken. Anything else — absent, stale, or issued
// for the other side — returns OwnerApprovalRequiredError carrying the current token
// and inventory, with nothing taken. Approval or not, a re-root this branch can follow
// is followed first, as every sync verb follows one unasked: it discards no row of
// either side, and it is not an unrelated history, so the take that meets it finds
// shared history and refuses. The check runs under the same commit lock as
// the mutation, so there is no gap between the state the owner approved and the state
// destroyed. [LAW:no-ambient-temporal-coupling]
// [LAW:single-enforcer] the gate lives on the destructive operation itself, not on
// any of its surfaces.
func (s *Store) SyncResolveUnrelated(ctx context.Context, remote storage.RemoteName, branch string, choice storage.UnrelatedResolution, ownerApproval string) (storage.SyncReconcileResult, error) {
	trimmedBranch, err := requireSyncArg("branch", branch)
	if err != nil {
		return storage.SyncReconcileResult{}, err
	}
	if !choice.Valid() {
		// [LAW:no-silent-failure] an unknown side must never reach the dispatch and
		// silently do nothing; reject it at the boundary with the legal values.
		return storage.SyncReconcileResult{}, fmt.Errorf("resolve unrelated histories: unknown side %q (want %q or %q)", choice, storage.TakeLocal, storage.TakeRemote)
	}
	// A re-root this branch can follow is not an unrelated history, so it is
	// followed before the take can discard either side of it.
	if err := s.followRemoteReRoot(ctx, remote, trimmedBranch, storage.SyncEntryReconcile); err != nil {
		return storage.SyncReconcileResult{}, err
	}

	var result storage.SyncReconcileResult
	err = s.withCommitLock(ctx, func(ctx context.Context) error {
		plan, err := s.captureReconcilePlan(ctx, remote, trimmedBranch)
		if err != nil {
			return err
		}
		result.Ahead, result.Behind = plan.ahead, plan.behind
		result.RemoteSchemaAhead = plan.schemaAhead
		if !plan.diverged {
			// Nothing to resolve — a re-run after the divergence already cleared lands
			// here. [LAW:dataflow-not-control-flow] the freshness value selects the outcome.
			result.State = storage.SyncReconcileNotDiverged
			return nil
		}
		_, shared := plan.base.Found()
		result.LocalHead, result.RemoteHead = plan.localHead, plan.remoteHead
		if shared {
			// A divergence WITH a base is mergeable; taking one side wholesale here would
			// silently drop the other side's non-conflicting work that the field-aware
			// reconcile would have kept. Refuse and route to the merge. [LAW:no-silent-failure]
			return fmt.Errorf("sync reconcile take applies only to unrelated histories, but the local backlog has a base to merge %s/%s against (%s); run `lit sync reconcile` to field-merge it", remote, trimmedBranch, plan.base.Source)
		}

		// Read the both-sides inventory off the two anchors while under the lock — pure
		// AS OF reads that move no branch — so the result can report exactly which
		// side's unique issues are discarded. [LAW:no-ambient-temporal-coupling]
		inventory, err := s.unrelatedInventory(ctx, plan.localHead, plan.remoteHead)
		if err != nil {
			return err
		}
		result.Unrelated = inventory

		// The owner-confirmation gate, after the inventory read so the refusal can
		// name exactly what the take would destroy, and before any mutation.
		expected := takeApprovalToken(plan.localHead, plan.remoteHead, choice)
		if ownerApproval != expected {
			return OwnerApprovalRequiredError{
				Choice:        choice,
				ApprovalToken: expected,
				Stale:         ownerApproval != "",
				LocalHead:     plan.localHead,
				RemoteHead:    plan.remoteHead,
				Ahead:         plan.ahead,
				Behind:        plan.behind,
				Inventory:     inventory,
			}
		}

		return s.applyUnrelatedTake(ctx, &result, plan, remote, trimmedBranch, choice)
	})
	if err != nil {
		return storage.SyncReconcileResult{}, err
	}
	return result, nil
}

// applyUnrelatedTake dispatches the wholesale take on the resolution value, sharing
// one snapshot guard across the GC-contention retry so exactly one recovery point is
// taken however many attempts run. Each side owns its own mutation: take-remote resets
// the data branch to the remote head; take-local replays the local export as a forward
// commit on the remote head. [LAW:dataflow-not-control-flow] the choice is a value
// selecting the domain operation, not a mode threaded through duplicated plumbing.
func (s *Store) applyUnrelatedTake(ctx context.Context, result *storage.SyncReconcileResult, plan reconcilePlan, remote storage.RemoteName, branch string, choice storage.UnrelatedResolution) error {
	switch choice {
	case storage.TakeRemote:
		carried, err := s.recordsMissingAt(ctx, plan.remoteHead)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(slices.Collect(maps.Values(carried)), func(n int) bool { return n > 0 }) {
			// A take discards one side's work, but a store-wide record — a purge —
			// is not a side's work to discard. When local holds records the remote
			// lacks, the take writes them onto the remote head, so it is a replay
			// like take-local's and runs in the same envelope: schema lift,
			// schema-ahead refusal, snapshot, one atomic advance. With none to
			// carry it writes nothing and stays the reset below, which adopts a
			// head at any schema. The branch is the domain's own: a take that
			// writes, or one that does not.
			// [LAW:single-enforcer] the same replayUnderGuard every replay runs in.
			return s.replayUnderGuard(ctx, remote, branch, plan, func(ctx context.Context, guard *snapshotGuard, scratch reconcileScratch, head fetchedHead) error {
				if err := s.takeRemoteCarrying(ctx, result, guard, plan.dataBranch, scratch, plan.localHead, head, takeRemoteCarryMessage(s.records, carried)); err != nil {
					return err
				}
				result.Carried = carried
				return nil
			})
		}
		// With nothing to carry, take-remote adopts the remote head wholesale
		// (resetHardToRef) — no scratch, no replay commit — so it takes only its own
		// snapshot guard, NOT the full scratch envelope, and is exempt from the
		// schema-ahead refusal, as the receive's behind landing is: adopting an
		// ahead head writes no commit below its schema, and the open decides
		// what this binary may do with the store it then finds. A stale binary
		// holding a purge the remote lacks is refused instead, since carrying it
		// writes below the newer schema; upgrading lit is the way on.
		guard := newSnapshotGuard(s.stderr, s.doltRootDir, formatReconcileSnapshotLabel(time.Now()))
		trackingRef := fmt.Sprintf("remotes/%s/%s", remote, branch)
		return retryTransientGCContention(ctx, s.stderr, s.env.Deadlines(), func(ctx context.Context) error {
			return s.takeRemoteHead(ctx, result, guard, trackingRef)
		}, s.reconnect)
	case storage.TakeLocal:
		// take-local authors replay commits ON the remote head (commitReplayAndAdvance),
		// so it shares the three-way path's full safe-replay envelope — schema-ahead refusal
		// included: a replay below an ahead remote's schema would drop the newer fields and
		// regress the shared remote on push.
		// [LAW:single-enforcer] the same replayUnderGuard that wraps the three-way reconcile.
		return s.replayUnderGuard(ctx, remote, branch, plan, func(ctx context.Context, guard *snapshotGuard, scratch reconcileScratch, head fetchedHead) error {
			return s.takeLocalOntoRemoteHead(ctx, result, guard, plan.dataBranch, scratch, plan.localHead, head)
		})
	default:
		// SyncResolveUnrelated already rejected an invalid value at its boundary, so this
		// is unreachable. The union (combine) resolution is NOT a wholesale take — it merges
		// rather than picks a side — so it lives on the reconcile boundary (SyncReconcileCombine)
		// and never reaches this dispatch; any unhandled value here still fails loudly rather
		// than silently no-op. [LAW:no-silent-failure]
		return fmt.Errorf("resolve unrelated histories: unhandled side %q", choice)
	}
}

// takeRemoteHead adopts the remote head wholesale: it snapshots the pre-reset local
// truth (so this destructive adopt is reversible via `lit snapshots restore`, exactly
// as the three-way reconcile snapshots before it advances the data branch), resets the
// data branch to the remote head, then rolls the recovery snapshots off to budget.
// Local content then equals the remote and sync is clean; the local-only issues are
// discarded by design. It is idempotent under retry: the snapshot is cached and the
// reset targets a fixed ref. [LAW:no-silent-failure]
func (s *Store) takeRemoteHead(ctx context.Context, result *storage.SyncReconcileResult, guard *snapshotGuard, trackingRef string) error {
	if _, err := guard.ensure(ctx); err != nil {
		return fmt.Errorf("snapshot before take-remote: %w", err)
	}
	if err := resetHardToRef(ctx, s.db, trackingRef); err != nil {
		return err
	}
	// Prune runs AFTER the durable reset, so a prune failure must not fail a completed
	// take (a retry would find nothing to do). A leftover snapshot is inert.
	// [LAW:no-silent-failure] reported, not promoted.
	s.pruneAfterLanding(ctx)
	result.State = storage.SyncReconcileTookRemote
	return nil
}

// takeRemoteCarrying is take-remote when local holds store-wide records the
// remote lacks: it replays nothing of local's onto the remote head except
// those records, so the marker commit's diff is the remote's backlog less
// every ticket local purged, carrying local's records. Local is then ahead by
// that commit (and a schema lift, when the remote head is older), which the
// next push carries. [LAW:single-enforcer] the terminal is the registry's
// Take, as take-local's is.
func (s *Store) takeRemoteCarrying(ctx context.Context, result *storage.SyncReconcileResult, guard *snapshotGuard, dataBranch string, scratch reconcileScratch, localHead string, remoteHead fetchedHead, message string) error {
	return s.runOnScratch(ctx, dataBranch, []string{scratch.spine, scratch.read}, localHead, attemptOnce, func() error {
		// Only local's store-wide records land, so a loop its hierarchy held
		// is not part of what lands; the remote head's cut is reported by the
		// spine's lift.
		local, _, err := s.exportAtCommit(ctx, scratch.read, unheldRead(readLocalHead, localHead))
		if err != nil {
			return err
		}
		theirs, _, err := s.exportAtCommit(ctx, scratch.read, remoteHead.read())
		if err != nil {
			return err
		}
		terminal, err := s.take(theirs, local)
		if err != nil {
			return err
		}
		stepper := foldStepper{store: s, readBranch: scratch.read, base: model.Export{}, theirs: theirs}
		landing, err := s.commitReplayAndAdvance(ctx, guard, dataBranch, scratch, remoteHead, message, terminal, stepper, nil)
		if err != nil {
			return err
		}
		result.State = storage.SyncReconcileTookRemote
		result.Landing = landing.landing
		return nil
	})
}

// recordsMissingAt counts, per store-wide collection, local's records that
// commit does not hold, read AS OF the commit so no branch moves: what
// adopting it would lose unless carried. A key it holds with different
// content that the collection's tie does not settle refuses the take.
func (s *Store) recordsMissingAt(ctx context.Context, commit string) (map[string]int, error) {
	held, err := putRecords(ctx, s.db, s.records.StoreWide(), model.Export{})
	if err != nil {
		return nil, err
	}
	there, err := putRecordsAt(ctx, s.db, s.records.StoreWide(), commit, model.Export{})
	if err != nil {
		return nil, fmt.Errorf("read the remote head's records: %w", err)
	}
	carried, conflicts := s.records.Missing(held, there)
	if len(conflicts) > 0 {
		return nil, storage.RecordConflictError{Conflicts: conflicts}
	}
	return carried, nil
}

// take is chosen with the store-wide records discarded holds carried onto it,
// cut by every purge the two hold: a take adopts one side's backlog and keeps
// what the other recorded store-wide.
func (s *Store) take(chosen, discarded model.Export) (model.Export, error) {
	terminal, conflicts := s.records.Take(chosen, discarded)
	if len(conflicts) > 0 {
		return model.Export{}, storage.RecordConflictError{Conflicts: conflicts}
	}
	return terminal, nil
}

// takeLocalOntoRemoteHead replays the local backlog forward onto the remote head, so
// local becomes a fast-forwardable descendant carrying its own content — the mirror
// of take-remote, built to converge the remote onto local on the next push (the local
// branch pointer is all this store can move directly; it reaches the remote only
// through a fast-forward). The local chain's commits land individually under their
// own provenance, projected as unions with the remote content exactly as a combine
// projects them — so mid-chain history stays a whole backlog — and the take's marker
// commit settles on local's own content, cut by both sides' purge records: ITS diff is
// the discard of the remote-only issues, attributing the owner-approved destruction to
// the take itself rather than smearing it into local's first commit. It reuses the exact safe-replay the
// three-way reconcile uses: scratch branch, snapshot-first, one atomic data-branch
// advance. [LAW:single-enforcer] one safe-replay, one step builder, one scratch
// lifecycle, shared with the field-aware path.
func (s *Store) takeLocalOntoRemoteHead(ctx context.Context, result *storage.SyncReconcileResult, guard *snapshotGuard, dataBranch string, scratch reconcileScratch, localHead string, remoteHead fetchedHead) error {
	return s.runOnScratch(ctx, dataBranch, []string{scratch.spine, scratch.read}, localHead, attemptOnce, func() error {
		local, localCut, err := s.exportAtCommit(ctx, scratch.read, unheldRead(readLocalHead, localHead))
		if err != nil {
			return err
		}
		// The spine's lift of the same commit cuts and reports what this read cut.
		theirs, _, err := s.exportAtCommit(ctx, scratch.read, remoteHead.read())
		if err != nil {
			return err
		}
		chain, err := readFoldedChain(ctx, s.db, localHead, remoteHead.hash)
		if err != nil {
			return err
		}
		// The no-base union projection combine uses; only the terminal export
		// differs — the take settles on local's content, not the union. The
		// remote's store-wide records are not remote work the take may
		// discard, so the terminal carries them and holds nothing its purges
		// name.
		// [LAW:dataflow-not-control-flow]
		stepper := foldStepper{store: s, readBranch: scratch.read, chain: chain, base: model.Export{}, theirs: theirs}
		terminal, err := s.take(local, theirs)
		if err != nil {
			return err
		}
		landing, err := s.commitReplayAndAdvance(ctx, guard, dataBranch, scratch, remoteHead, takeLocalCommitMessage, terminal, stepper, localCut)
		if err != nil {
			return err
		}
		result.State = storage.SyncReconcileTookLocal
		result.Replayed = landing.replayed
		result.Landing = landing.landing
		return nil
	})
}
