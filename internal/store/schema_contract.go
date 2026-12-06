package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/pressly/goose/v3"

	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/store/migrations"
	"github.com/promptctl/links-issue-tracker/internal/version"
)

// A contract migration reaches a store apart from the forward chain. Every
// open applies the forward chain; nothing but a gated push (once the minimum
// wait has passed and every writer in the record supports it) or a downgrade
// (the undo a contracting push names) runs a contract, through its own goose
// provider and its own version table, so a contract pending on a remote never
// makes a later forward migration wait. A contract changes no column, so it
// commutes with the forward chain and with the backlog's content.

// contractVersionTable is the contract chain's goose version table: the one
// record of which contracts a store holds. Contracts apply strictly in order,
// so the highest version in it is the store's contract level, and a store at
// level holds every contract at or below it. [LAW:one-source-of-truth]
const contractVersionTable = "lit_contract_version"

// contractHoldKey is the meta row a remote downgrade writes when it steps
// contracts back: no contract above its value lands on the store until `lit
// upgrade --remote` lifts it. It is apart from the forward chain's
// schema_hold, so stepping a contract back holds no forward migration.
const contractHoldKey = "contract_hold"

// contractLevel is the working set's contract level: the highest contract it
// holds, 0 for none or no contract table.
func (s *Store) contractLevel(ctx context.Context) (int64, error) {
	return s.readContractLevel(ctx, contractVersionTable)
}

// contractLevelAt is the contract level commit records, 0 for none or a
// commit made before any contract reached its history.
func (s *Store) contractLevelAt(ctx context.Context, commit string) (int64, error) {
	at, err := atCommit(commit)
	if err != nil {
		return 0, err
	}
	return s.readContractLevel(ctx, at.table(contractVersionTable))
}

func (s *Store) readContractLevel(ctx context.Context, from string) (int64, error) {
	var level sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT MAX(version_id) FROM `+from).Scan(&level)
	switch {
	case isMissingTableError(err):
		return 0, nil
	case err != nil:
		return 0, fmt.Errorf("read the contract level: %w", err)
	}
	return level.Int64, nil
}

// lowestContractAbove is the lowest contract the working set holds above v,
// 0 for none or no contract table.
func (s *Store) lowestContractAbove(ctx context.Context, v int64) (int64, error) {
	var lowest sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT MIN(version_id) FROM `+contractVersionTable+` WHERE version_id > ?`, v).Scan(&lowest)
	switch {
	case isMissingTableError(err):
		return 0, nil
	case err != nil:
		return 0, fmt.Errorf("read the contracts above v%d: %w", v, err)
	}
	return lowest.Int64, nil
}

// readContractHold is the working set's contract hold (contractHoldKey).
func (s *Store) readContractHold(ctx context.Context) (metaSchemaVersion, error) {
	row := s.db.QueryRowContext(ctx, `SELECT meta_value FROM meta WHERE meta_key = ?`, contractHoldKey)
	return metaSchemaVersionRow(contractHoldKey, row)
}

// contractHoldAt is the contract hold commit records (contractHoldKey).
func (s *Store) contractHoldAt(ctx context.Context, commit string) (metaSchemaVersion, error) {
	at, err := atCommit(commit)
	if err != nil {
		return metaSchemaVersion{}, err
	}
	row := s.db.QueryRowContext(ctx, `SELECT meta_value FROM `+at.table("meta")+` WHERE meta_key = ?`, contractHoldKey)
	return metaSchemaVersionRow(contractHoldKey, row)
}

// newContractProvider is goose's provider over the contract chain this store
// contracts by: its contract files alone, versioned in contractVersionTable.
func (s *Store) newContractProvider() (*goose.Provider, error) {
	return goose.NewProvider(goose.DialectMySQL, s.db, s.env.Migrations().ContractFiles(), goose.WithTableName(contractVersionTable))
}

// readWriteFloor is the working set's write floor row as stored: "" for no
// row, and for a store the baseline has not made a meta table in yet.
func (s *Store) readWriteFloor(ctx context.Context) (string, error) {
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT meta_value FROM meta WHERE meta_key = ?`, minWriterSchemaKey).Scan(&raw)
	switch {
	case errors.Is(err, sql.ErrNoRows), isMissingTableError(err):
		return "", nil
	case err != nil:
		return "", fmt.Errorf("read meta %s: %w", minWriterSchemaKey, err)
	}
	return raw, nil
}

// settleWriteFloor writes the write floor of a store at contract level: the
// highest expand any contract at or below it declares, or no row below every
// contract. [LAW:single-enforcer] the one writer of minWriterSchemaKey; a
// forward migration's SQL that changes it fails its step (refuseFloorWrite).
// The row is kept only because released lits read it: what a store holds is
// the contract table.
func (s *Store) settleWriteFloor(ctx context.Context, level int64) error {
	floor, governed := s.env.Migrations().FloorAt(level)
	if !governed {
		return s.clearMetaRows(ctx, nil, minWriterSchemaKey)
	}
	return s.setMetaRows(ctx, nil, []metaRow{{key: minWriterSchemaKey, value: strconv.FormatInt(floor, 10)}})
}

// refuseFloorWrite refuses a forward migration step to version whose SQL
// changed the write floor from before: only a contract's declaration sets
// it, and a floor a forward migration wrote would be overwritten unseen at
// the next contract step. [LAW:no-silent-failure]
func (s *Store) refuseFloorWrite(ctx context.Context, version int64, before string) error {
	after, err := s.readWriteFloor(ctx)
	if err != nil {
		return err
	}
	if after != before {
		return fmt.Errorf("the migration step to v%d changed meta %s from %q to %q; only the store writes it, from a contract's declaration", version, minWriterSchemaKey, before, after)
	}
	return nil
}

// contractApplyError is a contract that did not apply: its Up failed, on data
// its constraints refuse, or it changed a column.
type contractApplyError struct {
	contract int64
	cause    error
}

func (e *contractApplyError) Error() string {
	return fmt.Sprintf("contract v%d does not apply: %v", e.contract, e.cause)
}

func (e *contractApplyError) Unwrap() error { return e.cause }

// applyContract applies contract c, the next the store holds, and settles the
// write floor. A contract changes no column, because a lit that carries its
// expand syncs onto the contracted store by replaying the columns it knows:
// what c changed is read off the store it was applied to, every table's
// columns and their types before and after, never off its SQL, so no
// spelling of a column change passes. [LAW:single-enforcer] the one place a
// contract is applied, and the one judgement of what it did.
func (s *Store) applyContract(ctx context.Context, c migrations.Contract) error {
	before, err := s.columnShape(ctx)
	if err != nil {
		return err
	}
	provider, err := s.newContractProvider()
	if err != nil {
		return err
	}
	result, err := provider.UpByOne(ctx)
	if err != nil {
		return &contractApplyError{contract: c.Version, cause: err}
	}
	if result.Source.Version != c.Version {
		return fmt.Errorf("the contract chain applied v%d where the store's next contract is v%d", result.Source.Version, c.Version)
	}
	after, err := s.columnShape(ctx)
	if err != nil {
		return err
	}
	if changed := columnChanges(before, after); len(changed) > 0 {
		return &contractApplyError{contract: c.Version, cause: fmt.Errorf("it changes columns (%s), and a contract changes none", strings.Join(changed, "; "))}
	}
	return s.settleWriteFloor(ctx, c.Version)
}

// revertContractsAbove reverts every contract the store holds above v,
// newest first, and says how many it reverted. A store holding a contract
// this lit does not carry is refused. The write floor is settled at
// every level the store passes through, the one it starts at included, so a
// step that fails leaves the floor of the level it stopped at, and a re-run
// repairs a floor an earlier failure left. [LAW:one-source-of-truth] the
// contract table is the fact; the floor row follows it at every step.
func (s *Store) revertContractsAbove(ctx context.Context, v int64) (int, error) {
	level, err := s.contractLevel(ctx)
	if err != nil {
		return 0, err
	}
	// The floor and the Downs come from this lit's set, so a store holding a
	// contract it does not carry is refused before anything is written.
	if _, carried := s.env.Migrations().Contract(level); level > 0 && !carried {
		return 0, fmt.Errorf("this store holds contract v%d, which this lit does not carry; a lit that carries it steps it back", level)
	}
	// goose builds no provider over a set with no contracts, which has none
	// to revert.
	if err := s.settleWriteFloor(ctx, level); err != nil || level <= v {
		return 0, err
	}
	provider, err := s.newContractProvider()
	if err != nil {
		return 0, err
	}
	reverted := 0
	for level > v {
		result, err := provider.Down(ctx)
		if err != nil {
			return reverted, fmt.Errorf("revert contract v%d: %w", level, err)
		}
		reverted++
		if level, err = s.contractLevel(ctx); err != nil {
			return reverted, err
		}
		if level >= result.Source.Version {
			return reverted, fmt.Errorf("reverting contract v%d left the store at contract level %d", result.Source.Version, level)
		}
		if err := s.settleWriteFloor(ctx, level); err != nil {
			return reverted, err
		}
	}
	return reverted, nil
}

// columnShape is every column of every table in the store but the version
// tables, "table.column" mapped to its type.
func (s *Store) columnShape(ctx context.Context) (map[string]string, error) {
	shape := map[string]string{}
	err := s.queryRows(ctx, `SELECT table_name, column_name, column_type FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name NOT IN (?, ?)`,
		[]any{gooseVersionTable, contractVersionTable}, func(rows *sql.Rows) error {
			var table, column, kind string
			if err := rows.Scan(&table, &column, &kind); err != nil {
				return err
			}
			shape[strings.ToLower(table)+"."+strings.ToLower(column)] = strings.ToLower(kind)
			return nil
		})
	if err != nil {
		return nil, fmt.Errorf("read the store's columns: %w", err)
	}
	return shape, nil
}

// columnChanges is every column added, removed or retyped from before to
// after, sorted. [LAW:effects-at-boundaries] a pure comparison.
func columnChanges(before, after map[string]string) []string {
	var changed []string
	for column, kind := range after {
		was, ok := before[column]
		switch {
		case !ok:
			changed = append(changed, fmt.Sprintf("adds %s %s", column, kind))
		case was != kind:
			changed = append(changed, fmt.Sprintf("retypes %s from %s to %s", column, was, kind))
		}
	}
	for column := range before {
		if _, ok := after[column]; !ok {
			changed = append(changed, "removes "+column)
		}
	}
	slices.Sort(changed)
	return changed
}

// contractPlanKind is what the gate's first stage decided for a push.
type contractPlanKind int

const (
	// planNone: no contract this lit carries is pending for the remote.
	planNone contractPlanKind = iota
	// planSkipped: a forced push, which runs no gate.
	planSkipped
	// planHeld: held before the remote is read, by the plan's holds.
	planHeld
	// planDue: the second stage fetches the remote and decides.
	planDue
)

// contractPlan is what the gate's first stage decided for a push: its kind,
// the pending contract, and, held, the holds. [LAW:types-are-the-program] a
// due plan carries no step: the second stage decides the step it reports.
type contractPlan struct {
	kind     contractPlanKind
	contract migrations.Contract
	holds    []storage.ContractHold
}

// reported is the step a push reports for a plan the first stage decided;
// none for a due plan, whose step the second stage decides.
func (p contractPlan) reported() storage.ContractStep {
	switch p.kind {
	case planSkipped:
		return storage.ContractStep{Outcome: storage.ContractSkipped, Schema: p.contract.Version}
	case planHeld:
		return storage.ContractStep{Outcome: storage.ContractHeld, Schema: p.contract.Version, Holds: p.holds}
	case planNone, planDue:
		return storage.ContractStep{}
	}
	panic(fmt.Sprintf("contract plan kind %d has no reported step", p.kind))
}

// planContract is the gate's first stage, from what this store already knows
// of remote/branch: the contract pending above the contract level of the
// branch's tracking head, and every hold that needs no fetch: the minimum
// wait (judgeReleases) and whether this lit is a release, the only kind that
// raises a remote.
func (s *Store) planContract(ctx context.Context, remote storage.RemoteName, branch string, force bool) (contractPlan, error) {
	set := s.env.Migrations()
	if len(set.Contracts()) == 0 {
		return contractPlan{}, nil
	}
	// A branch never fetched here holds no contract, as the send verdict
	// judges it: its contract is pending, and the second stage holds it.
	remoteHead, err := s.trackingHeadSchema(ctx, remote, branch)
	if err != nil {
		return contractPlan{}, err
	}
	c, pending := set.PendingAbove(remoteHead.contract)
	if !pending {
		return contractPlan{}, nil
	}
	if force {
		return contractPlan{kind: planSkipped, contract: c}, nil
	}
	holds := judgeReleases(c, s.env.Facts().Releases(), s.clock.Now())
	if !s.env.RaisePolicy().Release {
		holds = append(holds, storage.ContractHold{Kind: storage.ContractNotRelease,
			Reason: fmt.Sprintf("this lit is no release, and only a release raises a remote to contract v%d", c.Version)})
	}
	if len(holds) > 0 {
		return contractPlan{kind: planHeld, contract: c, holds: holds}, nil
	}
	return contractPlan{kind: planDue, contract: c}, nil
}

// contractWithinLock is the gate's second stage on contract c, under the
// commit lock, after the fetch: it re-reads its premise at the fresh tracking
// head (c the remote's next contract, this store fast-forward of it with c
// its next contract too) and judges the contract hold and the writer record
// at the head it sends, then raises the remote by a leased edit: c applied
// and this checkout's entry recorded, on the head it judged. The step is
// raised the moment the lease holds, where the remote took c, so a landing
// that fails after it reports the raise beside its error. A contract that
// does not apply is held, named, and the push sends as usual.
// [LAW:no-silent-failure]
func (s *Store) contractWithinLock(ctx context.Context, remote storage.RemoteName, branch string, setUpstream bool, c migrations.Contract) (storage.ContractStep, storage.SyncPushResult, error) {
	step := storage.ContractStep{Outcome: storage.ContractHeld, Schema: c.Version}
	none := storage.SyncPushResult{}
	held := func(kind storage.ContractHoldKind, format string, args ...any) (storage.ContractStep, storage.SyncPushResult, error) {
		step.Holds = append(step.Holds, storage.ContractHold{Kind: kind, Reason: fmt.Sprintf(format, args...)})
		return step, none, nil
	}
	hash, synced, err := s.trackingHeadHash(ctx, remote, branch)
	if err != nil {
		return step, none, err
	}
	if !synced {
		return held(storage.ContractRemoteNotReady, "%v", &RemoteHeadNotTakenError{Remote: remote, Branch: branch, Unfetched: true})
	}
	remoteLevel, err := s.contractLevelAt(ctx, hash)
	if err != nil {
		return step, none, err
	}
	if remoteLevel >= c.Version {
		return storage.ContractStep{Outcome: storage.ContractTaken, Schema: c.Version}, none, nil
	}
	set := s.env.Migrations()
	if next, ok := set.PendingAbove(remoteLevel); !ok || next.Version != c.Version {
		return held(storage.ContractRemoteNotReady, "%s/%s holds contract level %d, whose next contract is not v%d", remote, branch, remoteLevel, c.Version)
	}
	head, err := s.takenHeadAt(ctx, remote, branch, hash)
	var notTaken *RemoteHeadNotTakenError
	if errors.As(err, &notTaken) {
		return held(storage.ContractRemoteNotReady, "%v", notTaken)
	}
	if err != nil {
		return step, none, err
	}
	// A contract sits only on a schema that carries its expand, and never on a
	// remote whose owner holds its schema back: the head this push sends is
	// judged on both. [LAW:single-enforcer] the gate is the one raise.
	schema, err := s.remoteHeadSchema(ctx, head.local)
	if err != nil {
		return step, none, err
	}
	if schema < c.Expand {
		return held(storage.ContractRemoteNotReady, "this backlog's head is at schema %d, below contract v%d's expand %d", schema, c.Version, c.Expand)
	}
	schemaHold, err := s.schemaHoldAt(ctx, head.local, "the head this push sends")
	if err != nil {
		return step, none, err
	}
	if schemaHold.Bound == version.BoundHold {
		return held(storage.ContractSchemaHeld, "%s/%s's schema is held at %d (meta.schema_hold); `lit upgrade --remote %s` lifts it", remote, branch, schemaHold.Max, remote)
	}
	localLevel, err := s.contractLevel(ctx)
	if err != nil {
		return step, none, err
	}
	// The contract hold is read at the head this push sends, as the writer
	// record is: it fast-forwards the remote's, so it holds the remote's hold
	// and an owner's lift (`lit upgrade --remote`) this push carries.
	undone, err := s.contractHoldAt(ctx, head.local)
	if err != nil {
		return step, none, err
	}
	if undone.malformed != nil {
		return step, none, undone.malformed
	}
	if undone.present && undone.version < c.Version {
		return held(storage.ContractUndone, "%s/%s was stepped back below contract v%d (meta.%s = %d); `lit upgrade --remote %s` lifts it", remote, branch, c.Version, contractHoldKey, undone.version, remote)
	}
	if next, ok := set.PendingAbove(localLevel); !ok || next.Version != c.Version {
		return held(storage.ContractRemoteNotReady, "this backlog holds contract level %d, and %s/%s holds %d", localLevel, remote, branch, remoteLevel)
	}
	stamp := s.writerStamp()
	record, err := s.writerRecordAt(ctx, head.local, stamp.now)
	if err != nil {
		return step, none, err
	}
	if holds := judgeWriters(c, record); len(holds) > 0 {
		step.Holds = holds
		return step, none, nil
	}
	lease, pushed, err := s.leasedEdit(ctx, head, setUpstream, contractRaise{to: c.Version}, fmt.Sprintf("contract: schema %d", c.Version), func() error {
		if err := s.applyContract(ctx, c); err != nil {
			return err
		}
		_, err := s.recordOver(ctx, nil, stamp)
		return err
	})
	// A push whose transport ran and whose answer was lost may have raised
	// the remote, so it is announced as one that may have.
	// [LAW:no-silent-failure]
	switch lease {
	case storage.LeaseHeld:
		step.Outcome, step.LockedOutThrough = storage.ContractRaised, lockedOutThrough(c.Floor, s.env.Facts().Releases())
		return step, pushed, err
	case storage.LeaseUnsettled:
		step.Outcome, step.LockedOutThrough = storage.ContractRaiseUnsettled, lockedOutThrough(c.Floor, s.env.Facts().Releases())
		return step, none, err
	}
	var failed *contractApplyError
	if errors.As(err, &failed) {
		return held(storage.ContractApplyFailed, "%v", failed)
	}
	if err != nil {
		return step, none, err
	}
	step.Outcome = storage.ContractRaceLost
	return step, none, nil
}

// landRaised moves the data branch onto head, the contract a push raised the
// remote to, when a landing that failed left it below: a retry after a raise
// lands it, and never judges the remote again.
func (s *Store) landRaised(ctx context.Context, head string) error {
	local, err := s.headCommitWithinLock(ctx)
	if err != nil || local == head {
		return err
	}
	home, err := activeBranch(ctx, s.db)
	if err != nil {
		return err
	}
	return s.landScratch(ctx, home, head, attemptOnce)
}
