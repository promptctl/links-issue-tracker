package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/promptctl/links-issue-tracker/internal/dbsnapshot"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/store/migrations"
	"github.com/promptctl/links-issue-tracker/internal/version"
)

// migrationDownForTest, if non-nil, replaces provider.Down(ctx) inside
// applyDownMigrations. Tests use this to drive the loop without needing a
// multi-migration registry or a real failing Down. Parallels
// migrationUpByOneForTest on the forward path.
var migrationDownForTest func(ctx context.Context, provider *goose.Provider) (*goose.MigrationResult, error)

// downgradeSnapshotLabel is the label prefix every downgrade-recovery snapshot
// carries. Distinct from migrationSnapshotLabel so retention budgets for the
// forward (Open) and reverse (user-invoked) paths can evolve independently.
//
// [LAW:single-enforcer] migrate() owns forward convergence at Open and stamps
// snapshots with migrationSnapshotLabel; Downgrade() owns user-invoked reverse
// and stamps with downgradeSnapshotLabel. The IsMigrationSnapshotName and
// IsDowngradeSnapshotName predicates are disjoint, so each owner's prune
// budget governs exactly its own snapshots.
const downgradeSnapshotLabel = "lit-downgrade"

// IsDowngradeSnapshotName reports whether name was stamped by Downgrade
// (vs. migrate(), `lit snapshots new`, or any other producer).
//
// Mirrors IsMigrationSnapshotName: dbsnapshot's <unix-ns>-<label> scheme with
// the label component equal to "<downgradeSnapshotLabel>-<unix-ns>".
//
// [LAW:one-source-of-truth] Every classifier — tests, CLI listings, downgrade
// pruning — routes through this predicate so renaming the label moves them
// together. The user-snapshot classifier (cli/snapshots.go) excludes both
// migration and downgrade kinds, so each producer's snapshots only roll off
// under their own retention budget.
// [LAW:types-are-the-program] The predicate is the exact shape Downgrade
// stamps; "matches by accident" is impossible without a user deliberately
// mimicking the format.
func IsDowngradeSnapshotName(name string) bool {
	return isStampedSnapshotName(name, downgradeSnapshotLabel)
}

// downgradeMigrationFailedError carries the underlying goose error from a Down
// step. It exists so DowngradeRollbackError.Unwrap can reach the original cause
// while preserving the formatted message that names the failing version.
type downgradeMigrationFailedError struct {
	Version int64
	Cause   error
}

func (e *downgradeMigrationFailedError) Error() string {
	return fmt.Sprintf("down-migrate v%d: %v", e.Version, e.Cause)
}

func (e *downgradeMigrationFailedError) Unwrap() error { return e.Cause }

// DowngradeTargetAheadError reports that the requested target sits strictly
// above the workspace's current applied version — a request to move the schema
// FORWARD, which is `lit upgrade`'s job, not downgrade's. (target == current is
// a no-op handled in Downgrade itself, not this error type.)
//
// [LAW:types-are-the-program] Distinct refusal causes are distinct types, not
// a kind field on a generic DowngradeError. This is the mirror of
// UpgradeTargetBehindError (cli): each direction refuses the other's job and
// names the sibling command, so version traversal has exactly two entry points
// and neither impersonates the other [LAW:one-type-per-behavior].
type DowngradeTargetAheadError struct {
	Current int64
	Target  int64
}

func (e *DowngradeTargetAheadError) Error() string {
	return fmt.Sprintf(
		"cannot downgrade to v%d: workspace is already at v%d — that is a forward move; use `lit upgrade` instead",
		e.Target, e.Current,
	)
}

// RefusesCommand: the same --to is refused on every run. [LAW:single-enforcer]
func (*DowngradeTargetAheadError) RefusesCommand() {}

var _ model.Refusal = (*DowngradeTargetAheadError)(nil)

// DowngradeBelowBaselineError reports that the requested target sits below the
// embedded baseline. Running Down past baseline drops every table; Downgrade
// refuses before invoking goose so the destructive baseline Down is unreachable
// from this entry point. Recovery is the same `lit snapshots restore` command
// the runtime rollback path advertises.
type DowngradeBelowBaselineError struct {
	Target int64
}

func (e *DowngradeBelowBaselineError) Error() string {
	return fmt.Sprintf(
		"cannot downgrade to v%d: baseline is v%d — going below it would destroy the workspace; "+
			"restore a pre-upgrade snapshot via `lit snapshots restore <name>` instead",
		e.Target, baselineVersion,
	)
}

// RefusesCommand: the same --to is refused on every run. [LAW:single-enforcer]
func (*DowngradeBelowBaselineError) RefusesCommand() {}

var _ model.Refusal = (*DowngradeBelowBaselineError)(nil)

// DowngradeSpanUnsupportedError reports that this binary's schema support does
// not reach the workspace's applied version, so it does not carry the
// down-migrations a reverse from Current to Target would run: the workspace was
// migrated by a newer lit, and only a lit whose support reaches Current can
// reverse it. Downgrade refuses before the snapshot, because goose would fail
// the first Down step on a version missing from this registry.
//
// [LAW:single-enforcer] Support.Covers is the one predicate that decides
// whether this binary can reverse a span; `lit upgrade` reads the same
// predicate (UpgradeTargetBehindError) to choose between naming `lit downgrade`
// and naming a newer target, so the two never disagree about what can run.
type DowngradeSpanUnsupportedError struct {
	Current int64
	Target  int64
	Support version.SchemaSupport
}

func (e *DowngradeSpanUnsupportedError) Error() string {
	return fmt.Sprintf(
		"cannot downgrade to v%d: this workspace is at schema v%d and this lit's schema support (v%d–v%d) does not cover v%d–v%d, so it does not carry the down-migrations that reverse it — upgrade to a release whose schema support reaches v%d (`lit upgrade`), then run this downgrade again from it",
		e.Target, e.Current, e.Support.Min, e.Support.Max, e.Target, e.Current, e.Current,
	)
}

// SchemaAheadOfBinary: every --to is refused while the workspace is past this
// binary's support, because the top of the span is what Covers fails on; only
// a lit whose support reaches the workspace's can run the reverse.
func (*DowngradeSpanUnsupportedError) SchemaAheadOfBinary() {}

var _ model.SchemaAhead = (*DowngradeSpanUnsupportedError)(nil)

// DowngradeRollbackError wraps a downgrade failure that occurred after the
// recovery snapshot was taken, with the operator-facing recovery instruction:
// `lit snapshots restore <name>`.
//
// [LAW:single-enforcer] The recovery-instruction format lives here so every
// downgrade caller sees the same words.
type DowngradeRollbackError struct {
	Snapshot dbsnapshot.Snapshot
	Cause    error
}

func (e *DowngradeRollbackError) Error() string {
	return fmt.Sprintf(
		"downgrade: %v\n\nthe workspace state before this downgrade is preserved at:\n  %s\n\nto restore, run:\n  lit snapshots restore %s",
		e.Cause, e.Snapshot.Path, e.Snapshot.Name,
	)
}

func (e *DowngradeRollbackError) Unwrap() error { return e.Cause }

// DowngradeIncompleteError reports that goose ran out of reversible
// migrations before reaching target — recorded version remains above target
// even though Down returned ErrNoNextVersion. A silent success in this case
// would lie to the operator that the downgrade reached the target.
//
// [LAW:no-silent-failure] ErrNoNextVersion with current > target is a
// registry-vs-target mismatch, not "we're done"; it must surface so the
// operator can investigate which versions are missing inversions.
type DowngradeIncompleteError struct {
	Current int64
	Target  int64
}

func (e *DowngradeIncompleteError) Error() string {
	return fmt.Sprintf(
		"downgrade incomplete: goose has no more reversible migrations but recorded version v%d still above target v%d",
		e.Current, e.Target,
	)
}

// Downgrade reverses migrations to bring the workspace to targetSchemaVersion,
// taking a recovery snapshot first and committing one Dolt commit per reversed
// migration. Its one caller is the `lit downgrade` command; no Open-path code
// reaches it.
//
// The entire pipeline runs under the store's writer-exclusion commit lock —
// classify, snapshot, and the Down loop are serialized against every other
// writer just like migrate()'s mutations are. Acquisition is reentrant: the
// per-step commitWorkingSet calls inside applyDownMigrations short-circuit
// because the lock is already held.
//
// It returns what it did as a storage.Downgraded — the applied version it read
// under the lock, the down-migrations it applied, and the snapshot it took —
// beside every error raised after that read, so a refusal or a failure
// part-way reports how far it got. [LAW:one-source-of-truth]
//
// Refusals (no snapshot taken):
//   - target == current applied: no-op, reverses nothing.
//   - target > current applied: DowngradeTargetAheadError.
//   - target < baselineVersion: DowngradeBelowBaselineError.
//   - this binary's schema support does not cover target through current
//     applied: DowngradeSpanUnsupportedError.
//   - workspace not in phaseManaged: a plain error (no goose log to reverse).
//
// On a down-migration failure after the snapshot is taken, the returned error
// is a DowngradeRollbackError carrying the snapshot name and the literal
// recovery command. A prune failure after the reverse committed is not an
// error: it is reported as Downgraded.PruneErr.
//
// [LAW:single-enforcer] This is the sole reverse-migration boundary; migrate()
// owns only forward convergence. They share primitives (newGooseProvider, the
// snapshotGuard type, withCommitLock) but never share control flow.
// [LAW:dataflow-not-control-flow] The same sequence — classify → refuse-or-
// snapshot → loop-Down-and-commit → prune — runs every invocation. Variability
// lives in targetSchemaVersion and the recorded version, not in which stages
// execute.
// [LAW:one-source-of-truth] goose_db_version remains the applied-state
// authority for both directions; this loop reads it via recordedMigrationVersion
// and lets goose mutate it the same way Up does.
func (s *Store) Downgrade(ctx context.Context, targetSchemaVersion int64) (*storage.Downgraded, error) {
	return s.downgrade(ctx, targetSchemaVersion, holdNone, noRemoteContracts)
}

// remoteContractsRead is the contract level of the remote head a downgrade
// is pushed to, read under the downgrade's commit lock: a fetch moves the
// tracking ref under that lock, so the plan judges the head the push that
// follows reads. [LAW:no-ambient-temporal-coupling]
type remoteContractsRead func(ctx context.Context) (int64, error)

// noRemoteContracts is a downgrade pushed nowhere, whose remote holds no
// contract.
func noRemoteContracts(context.Context) (int64, error) { return 0, nil }

// DowngradeAndHold is Downgrade with the store held at the target, for the
// remote/branch it is pushed to. While that remote's fetched head holds
// contracts above the target, or the store does, it steps back only those and
// holds them off (meta.contract_hold = target). Otherwise the schema hold row
// meta.schema_hold = target lands in the commit of the last reversed
// migration, so no head exists that is lowered and not held. A store already
// at the target is held in a commit of its own, and one already held there
// commits nothing. Its one caller is `lit downgrade --schema`, which pushes
// the held head (design-docs/schema-reversibility.md, "Lowering a remote, and
// making it stay lowered"). [LAW:one-type-per-behavior] one reverse; the hold
// policy is the value that differs.
func (s *Store) DowngradeAndHold(ctx context.Context, remote storage.RemoteName, branch string, targetSchemaVersion int64) (*storage.Downgraded, error) {
	return s.downgrade(ctx, targetSchemaVersion, holdAtTarget, func(ctx context.Context) (int64, error) {
		remoteHead, err := s.trackingHeadSchema(ctx, remote, branch)
		return remoteHead.contract, err
	})
}

// downgrade is the one reverse, under the commit lock, for either hold policy.
func (s *Store) downgrade(ctx context.Context, targetSchemaVersion int64, hold holdPolicy, remoteContracts remoteContractsRead) (*storage.Downgraded, error) {
	var done *storage.Downgraded
	err := s.withCommitLock(ctx, func(ctx context.Context) error {
		var err error
		done, err = s.downgradeLocked(ctx, targetSchemaVersion, hold, remoteContracts)
		return err
	})
	return done, err
}

// downgradeLocked is the body of Downgrade executed under the commit lock.
// Split out so the lock acquisition stays a thin wrapper and the pipeline
// itself reads as the residue of its constraints.
func (s *Store) downgradeLocked(ctx context.Context, targetSchemaVersion int64, hold holdPolicy, readRemoteContracts remoteContractsRead) (*storage.Downgraded, error) {
	// Writes a failed commit left in the working set are versioned before the
	// reverse reads anything: the sync open runs no standing-writes gate, so a
	// hold row a crash left uncommitted would otherwise read as "already
	// held", commit nothing, and leave HEAD unheld for the push, and a dead
	// step the commit undoes moves the version the plan starts from.
	// [LAW:single-enforcer] commitStrandedWrites is the one place a stranded
	// write lands; the migrating open's gate has already run it for `--to`.
	if err := s.commitStrandedWrites(ctx, strandedWritesCommitMessage); err != nil {
		return nil, err
	}
	state, err := s.classifyMigrationState(ctx)
	if err != nil {
		return nil, err
	}
	if state.phase != phaseManaged {
		return nil, fmt.Errorf(
			"downgrade: workspace is not goose-managed (no goose_db_version table); run Open first to adopt or initialize",
		)
	}
	// [LAW:dataflow-not-control-flow] the report fills in as the pipeline
	// advances; every return from here carries it, at whatever step it stopped.
	done := &storage.Downgraded{From: state.appliedVersion}
	level, err := s.contractLevel(ctx)
	if err != nil {
		return done, err
	}
	remoteContracts, err := readRemoteContracts(ctx)
	if err != nil {
		return done, err
	}
	// Everything the downgrade refuses is refused before it writes, and
	// every reversal, a contract's among them, runs after the recovery
	// snapshot. A downgrade that reverses nothing only holds, and takes none.
	plan := planDowngrade(s.env.Migrations(), done.From, level, targetSchemaVersion, hold, remoteContracts)
	if err := plan.refusal(state.support); err != nil {
		return done, err
	}
	if !plan.reverses() {
		return done, s.reverseTo(ctx, plan, hold, done)
	}
	guard := newSnapshotGuard(s.stderr, s.doltRootDir, formatDowngradeSnapshotLabel(time.Now()))
	snap, err := guard.ensure(ctx)
	if err != nil {
		return done, fmt.Errorf("downgrade: %w", err)
	}
	done.Snapshot = recoverySnapshot(snap)
	if err := s.reverseTo(ctx, plan, hold, done); err != nil {
		return done, &DowngradeRollbackError{Snapshot: snap.Snapshot, Cause: err}
	}
	// [LAW:single-enforcer] pruneAutomaticSnapshots is the one retention
	// rule for every automatic kind, downgrade snapshots among them.
	//
	// The reverse has committed, so a prune failure is reported on done rather
	// than returned: the workspace is at the target, and the caller still has
	// to install the binary that reads it. The workspace never reads a
	// snapshot, so one left over changes nothing it does.
	if _, err := s.pruneAutomaticSnapshots(ctx); err != nil {
		done.PruneErr = fmt.Errorf("prune downgrade snapshots: %w", err)
	}
	return done, nil
}

// downgradePlan is what a downgrade to target does, decided from the store
// before anything is written: the contract level it keeps
// (contractLevelKept), whether stepping contracts back and holding them off
// is the whole downgrade, and the forward schema it lands at.
type downgradePlan struct {
	target int64
	// from is the forward schema applied; level the contract level held.
	from, level int64
	// keep is the contract level the downgrade leaves.
	keep int64
	// contractsOnly is the remote undo (holdAtTarget) while the store or the
	// remote's head holds contracts above target: a contract is what locks
	// writers out, so it steps back only those and holds them off, and the
	// forward chain and its hold stay where they are, so every lit that wrote
	// before the undo still writes.
	contractsOnly bool
}

// planDowngrade is the plan of a downgrade to target of a store at forward
// schema from and contract level level, under hold, pushed to a remote whose
// head holds contract level remoteContracts (0 for none, and for the local
// form, which judges no remote).
func planDowngrade(set migrations.Set, from, level, target int64, hold holdPolicy, remoteContracts int64) downgradePlan {
	keep := contractLevelKept(set, target, hold)
	return downgradePlan{target: target, from: from, level: level, keep: keep,
		contractsOnly: hold == holdAtTarget && (level > keep || remoteContracts > target)}
}

// forwardTo is the forward schema the plan lands at: the store's own under
// contractsOnly, else the target.
func (p downgradePlan) forwardTo() int64 {
	if p.contractsOnly {
		return p.from
	}
	return p.target
}

// refusal is why this binary does not run the plan, nil when it does: a
// forward target ahead of the store, below the baseline, or in a span whose
// down-migrations this binary does not carry. Below-baseline is refused
// before the span: no lit reverses past the baseline, so that target is
// wrong whichever binary runs it, and what can still fail Covers is the top
// of the span, a workspace a newer lit migrated.
func (p downgradePlan) refusal(support version.SchemaSupport) error {
	to := p.forwardTo()
	switch {
	case to > p.from:
		return &DowngradeTargetAheadError{Current: p.from, Target: to}
	case to < baselineVersion:
		return &DowngradeBelowBaselineError{Target: to}
	case to < p.from && !support.Covers(to, p.from):
		return &DowngradeSpanUnsupportedError{Current: p.from, Target: to, Support: support}
	}
	return nil
}

// reverses reports whether the plan reverts anything: a contract above the
// level it keeps, or a forward migration.
func (p downgradePlan) reverses() bool {
	return p.level > p.keep || p.forwardTo() < p.from
}

// reverseTo runs the plan: contracts step back first, ahead of any forward
// Down, since a contract's constraints rely on its expand, so none outlives
// the forward schema it sits on; then, unless that was the whole downgrade,
// the forward chain steps down to its target, holding it there under
// holdAtTarget. A store already at its forward target is held in a commit of
// its own, and one already held there commits nothing.
func (s *Store) reverseTo(ctx context.Context, plan downgradePlan, hold holdPolicy, done *storage.Downgraded) error {
	if err := s.stepContractsBack(ctx, plan, done); err != nil || plan.contractsOnly {
		return err
	}
	to := plan.forwardTo()
	if to == plan.from {
		var written bool
		var err error
		done.Hold, written, err = s.holdWorkingSet(ctx, to, hold)
		if err != nil || !written {
			return err
		}
		return s.commitWorkingSet(ctx, schemaHoldCommitMessage(to))
	}
	var err error
	done.Reversed, done.Hold, err = s.applyDownMigrations(ctx, to, hold)
	return err
}

// applyDownMigrations steps the workspace from its recorded version down to
// target, one migration at a time, with one Dolt commit per reversed step, and
// returns how many steps goose applied and the hold the step that landed at
// target left the store with (holdWorkingSet) — on failure, the steps before
// it, counting a step whose Dolt commit then failed: its Down already moved
// the working set's recorded version, so the count matches what
// recordedMigrationVersion reads.
// Symmetric with applyPendingMigrations: a single goose provider drives the
// loop and commitWorkingSet records each step. The commit lock is already
// held by Downgrade, so commitWorkingSet's withCommitLock short-circuits.
//
// [LAW:no-silent-failure] ErrNoNextVersion with current > target is a
// registry-vs-target mismatch, not a successful exit; it raises
// DowngradeIncompleteError so the operator sees that the target was never
// reached.
//
// The hold moves with the head: it is written into the working set of every
// step, at the schema that step lands at, before the step's commit, so no
// commit is lowered and not held, and no commit carries a hold above its own
// head, whether or not a later step fails. The last step lands at target.
func (s *Store) applyDownMigrations(ctx context.Context, target int64, hold holdPolicy) (int, int64, error) {
	provider, err := s.newGooseProvider()
	if err != nil {
		return 0, 0, fmt.Errorf("construct downgrade provider: %w", err)
	}
	reversed, held := 0, int64(0)
	current, err := s.recordedMigrationVersion(ctx)
	if err != nil {
		return reversed, held, err
	}
	for current > target {
		minWriter, err := s.readMinWriterSchemaRow(ctx)
		if err != nil {
			return reversed, held, err
		}
		downOne := provider.Down
		if hook := migrationDownForTest; hook != nil {
			downOne = func(ctx context.Context) (*goose.MigrationResult, error) {
				return hook(ctx, provider)
			}
		}
		result, err := downOne(ctx)
		if err != nil {
			if errors.Is(err, goose.ErrNoNextVersion) {
				return reversed, held, &DowngradeIncompleteError{Current: current, Target: target}
			}
			return reversed, held, &downgradeMigrationFailedError{Version: current, Cause: err}
		}
		reversed++
		if result == nil {
			return reversed, held, fmt.Errorf("down-migrate v%d: goose returned nil result", current)
		}
		if result.Source == nil {
			return reversed, held, fmt.Errorf("down-migrate v%d: goose result has nil Source", current)
		}
		if err := s.refuseMinWriterSchemaWrite(ctx, result.Source.Version, minWriter); err != nil {
			return reversed, held, err
		}
		landed, err := s.recordedMigrationVersion(ctx)
		if err != nil {
			return reversed, held, err
		}
		// A write that fails leaves the hold the step before committed, so
		// the report keeps it. [LAW:one-source-of-truth]
		landedHold, _, err := s.holdWorkingSet(ctx, landed, hold)
		if err != nil {
			return reversed, held, fmt.Errorf("hold the schema at %d: %w", landed, err)
		}
		held = landedHold
		if err := s.commitWorkingSet(ctx, downgradeCommitMessage(result)); err != nil {
			return reversed, held, fmt.Errorf("commit downgrade revert of v%d: %w", result.Source.Version, err)
		}
		// The version this step landed at is the one the next step starts
		// from: one read per step. [LAW:one-source-of-truth]
		current = landed
	}
	return reversed, held, nil
}

// downgradeCommitMessage is the one-line Dolt commit message for a reversed
// migration: `downgrade: revert v<N> <file>`, symmetric with
// migrationCommitMessage's `migrate: v<N> <file>` shape.
func downgradeCommitMessage(result *goose.MigrationResult) string {
	return fmt.Sprintf("downgrade: revert v%d %s", result.Source.Version, filepath.Base(result.Source.Path))
}

// schemaHoldCommitMessage is the Dolt commit message of a hold written with
// no reversal to ride in: `downgrade: hold schema at <v>`.
func schemaHoldCommitMessage(v int64) string {
	return fmt.Sprintf("downgrade: hold schema at %d", v)
}

// formatDowngradeSnapshotLabel returns the label used for downgrade-recovery
// snapshots, mirroring formatMigrationSnapshotLabel's shape. The trailing
// timestamp is cosmetic — dbsnapshot.Take encodes take-time in the directory
// name — but makes the label legible in operator listings.
func formatDowngradeSnapshotLabel(t time.Time) string {
	return fmt.Sprintf("%s-%d", downgradeSnapshotLabel, t.UTC().UnixNano())
}

// contractLevelKept is the contract level a downgrade to target leaves. The
// remote undo (holdAtTarget) is `lit downgrade --schema <N-1>`, which steps
// contract N back by its number, so it keeps every contract numbered at or
// below target. A release's downgrade (holdNone, `--to`) keeps every
// contract whose minimum writer schema the target carries: the release
// writes the store as the remote holds it, and a released lit, which judges
// no contract on its pushes, never sends a step-back nobody asked for.
func contractLevelKept(set migrations.Set, target int64, hold holdPolicy) int64 {
	if hold == holdAtTarget {
		return target
	}
	return set.LevelCarried(target)
}

// stepContractsBack reverts every contract the store holds above the level
// the plan keeps, in a commit of its own. Under contractsOnly it then writes
// the contract hold at the target, which keeps those contracts off the store
// and every head pushed from it until `lit upgrade --remote` lifts it, and
// lowers no forward migration; a re-run after a failed push finds the store
// stepped back and the remote not, and holds again. Once the remote holds
// none above the target, the same command is the forward step-back. The
// commit always runs: it versions a minimum writer schema the revert repaired as well
// as a revert, and a step that changed nothing commits nothing.
// [LAW:dataflow-not-control-flow]
func (s *Store) stepContractsBack(ctx context.Context, plan downgradePlan, done *storage.Downgraded) error {
	reverted, err := s.revertContractsAbove(ctx, plan.keep)
	done.ContractsReverted = reverted
	if err != nil {
		return err
	}
	message := fmt.Sprintf("downgrade: step contracts back to %d", plan.target)
	if plan.contractsOnly {
		done.ContractHold = plan.target
		if err := s.setMetaRows(ctx, nil, []metaRow{{key: contractHoldKey, value: strconv.FormatInt(plan.target, 10)}}); err != nil {
			return err
		}
		message += " and hold them there"
	}
	return s.commitWorkingSet(ctx, message)
}
