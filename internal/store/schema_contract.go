package store

import (
	"context"
	"errors"
	"fmt"
	"github.com/pressly/goose/v3"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/store/migrations"
	"github.com/promptctl/links-issue-tracker/internal/version"
)

// schemaSupport is the schema support of the migration set the store
// migrates through (environ.Env.SchemaRegistry). [LAW:one-source-of-truth]
// every reader of this store's support derives it here.
func (s *Store) schemaSupport() version.SchemaSupport {
	return version.SupportOf(s.env.SchemaRegistry().Registry())
}

// contractSchemaKey is the meta row naming the contract a store's write floor
// (minWriterSchemaKey) comes from: the contract's own version. A lit the floor
// refuses reads it to name the schema whoever owns the remote steps back below
// (`lit downgrade --schema <contract-1>`), since that lit does not carry the
// contract's migration. A reconcile reads it at a remote head to tell a head
// ahead only by its contract, which adds no column a replay would reset.
const contractSchemaKey = "contract_schema"

// ownedRows is the store-owned meta rows (minWriterSchemaKey,
// contractSchemaKey) as a store holds them, keyed by meta key.
type ownedRows map[string]string

// readOwnedRows is the store's owned rows, none before the baseline makes the
// meta table.
func (s *Store) readOwnedRows(ctx context.Context) (ownedRows, error) {
	columns, err := s.tableColumns(ctx, "meta")
	if err != nil || len(columns) == 0 {
		return ownedRows{}, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT meta_key, meta_value FROM meta WHERE meta_key IN (?, ?)`, minWriterSchemaKey, contractSchemaKey)
	if err != nil {
		return nil, fmt.Errorf("read the store-owned meta rows: %w", err)
	}
	defer rows.Close()
	owned := ownedRows{}
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return nil, fmt.Errorf("read the store-owned meta rows: %w", err)
		}
		owned[key] = value
	}
	return owned, rows.Err()
}

// settleContractRows writes the rows a contract owns for the version a
// migration step landed at: the minimum writer schema at the governing
// contract's version minus one, and contract_schema at its version, or
// neither row below every contract. before is the rows as they stood before
// the step, read by readOwnedRows: a step whose SQL changed either row is
// refused, naming it, since this settle would overwrite what it wrote and the
// floor it meant would vanish unseen. Every migration step, up or down, ends
// here, so this is the one place a migration is held to the rule.
// [LAW:single-enforcer] [LAW:no-silent-failure]
func (s *Store) settleContractRows(ctx context.Context, landed int64, before ownedRows) error {
	after, err := s.readOwnedRows(ctx)
	if err != nil {
		return err
	}
	if !maps.Equal(before, after) {
		return fmt.Errorf("the migration step to v%d changed the store-owned meta rows from %v to %v; only the store writes %s and %s, from a contract's declaration (internal/store/migrations/README.md)",
			landed, before, after, minWriterSchemaKey, contractSchemaKey)
	}
	governing, governed := s.env.SchemaRegistry().Governing(landed)
	if !governed {
		return s.clearMetaRows(ctx, nil, minWriterSchemaKey, contractSchemaKey)
	}
	return s.setMetaRows(ctx, nil, []metaRow{
		{key: minWriterSchemaKey, value: strconv.FormatInt(governing.Version-1, 10)},
		{key: contractSchemaKey, value: strconv.FormatInt(governing.Version, 10)},
	})
}

// contractSchemaAt is the contract a commit records (contractSchemaKey), 0
// when it records none. A row that is not a schema version is an error, as it
// is everywhere a schema-version row is read: a contract that cannot be read
// tells a reconcile nothing it may act on. [LAW:no-silent-failure]
func (s *Store) contractSchemaAt(ctx context.Context, commitHash string) (int64, error) {
	if !isDoltCommitHash(commitHash) {
		return 0, fmt.Errorf("contract schema at %q: not a Dolt commit hash", commitHash)
	}
	query := fmt.Sprintf(`SELECT meta_value FROM meta AS OF '%s' WHERE meta_key = ?`, commitHash)
	read, err := metaSchemaVersionRow(contractSchemaKey, s.db.QueryRowContext(ctx, query, contractSchemaKey))
	if err != nil {
		return 0, err
	}
	if read.malformed != nil {
		return 0, fmt.Errorf("at %s: %w", commitHash, read.malformed)
	}
	return read.version, nil
}

// contractScratchPrefix names the branch a contract is applied on before its
// push: the data branch moves to it only once the push lands, so a crash or a
// lost race leaves a scratch branch to sweep and never a store contracted
// while its remote is not.
const contractScratchPrefix = "lit-contract/"

// contractAdmission is the contract a push may send across, at the remote
// head the contract's gate judged. The zero value admits none.
type contractAdmission struct {
	contract int64
	head     string
}

// contractSendBound is the ceiling a pending contract puts on a push to
// remoteHead: the version below the lowest contract above the remote's
// schema, unless admit names that contract at that head. A remote this store
// holds no head of, or one past every contract, is unbounded by it.
func (s *Store) contractSendBound(remoteHead remoteSchema, admit contractAdmission) version.SchemaCeiling {
	if !remoteHead.known {
		return version.UnboundedSchemaCeiling()
	}
	pending, ok := s.env.SchemaRegistry().Pending(remoteHead.version)
	if !ok || (admit.contract == pending.Version && admit.head == remoteHead.head) {
		return version.UnboundedSchemaCeiling()
	}
	return version.SchemaCeiling{
		Max:    pending.Version - 1,
		Source: fmt.Sprintf("contract v%d reaches a remote only through its gate, on `lit sync push`", pending.Version),
		Bound:  version.BoundContract,
	}
}

// contractPlanKind is what the gate's first stage decided for a push.
type contractPlanKind int

const (
	// planNone: the store stands at the version below no contract.
	planNone contractPlanKind = iota
	// planSkipped: a forced push, which replaces the remote's head and runs
	// no gate.
	planSkipped
	// planHeld: held before the remote is read, by the holds the plan names.
	planHeld
	// planDue: the second stage fetches the remote and judges it.
	planDue
)

// contractPlan is what the gate's first stage decided for a push: its kind,
// the contract, and, held, the holds. [LAW:types-are-the-program] a due plan
// carries no step: the step it reports is the second stage's to decide.
type contractPlan struct {
	kind     contractPlanKind
	contract migrations.Contract
	holds    []storage.ContractHold
}

// reported is the step a push reports for a plan the first stage decided,
// and none for a due plan, whose step the second stage decides.
func (p contractPlan) reported() storage.ContractStep {
	switch p.kind {
	case planSkipped:
		return storage.ContractStep{Outcome: storage.ContractSkipped, Schema: p.contract.Version, Expand: p.contract.Expand}
	case planHeld:
		return storage.ContractStep{Outcome: storage.ContractHeld, Schema: p.contract.Version, Expand: p.contract.Expand, Holds: p.holds}
	default:
		return storage.ContractStep{}
	}
}

// planContract is the gate's first stage for a push from this store: no
// contract when the store does not stand at the version just below one (a
// store with no version table yet has none applied); skipped on a forced push,
// which replaces the remote's head and runs no gate; otherwise held by every
// hold that needs no read of the remote: the release history's (the minimum
// wait), and this lit's own, when its released-schema ceiling is below the
// contract or it is no release. [LAW:single-enforcer] the one producer of the
// step a push reports before the remote is read.
func (s *Store) planContract(ctx context.Context, force bool) (contractPlan, error) {
	_, applied, err := s.appliedVersions(ctx)
	if err != nil {
		return contractPlan{}, err
	}
	contract, pending := s.env.SchemaRegistry().Pending(applied)
	if !pending || applied != contract.Version-1 {
		return contractPlan{}, nil
	}
	if force {
		return contractPlan{kind: planSkipped, contract: contract}, nil
	}
	holds := judgeReleases(contract, s.env.Facts().Releases(), s.clock.Now())
	if released := s.env.ReleasedSchema(); released.Max < contract.Version {
		holds = append(holds, storage.ContractHold{Kind: storage.ContractCeilingBelow,
			Reason: fmt.Sprintf("this lit's released-schema ceiling is %d (%s), below contract v%d", released.Max, released.Source, contract.Version)})
	}
	if !s.env.RaisePolicy().Release {
		holds = append(holds, storage.ContractHold{Kind: storage.ContractNotRelease,
			Reason: fmt.Sprintf("this lit is no release, and only a release raises a remote to contract v%d", contract.Version)})
	}
	if len(holds) > 0 {
		return contractPlan{kind: planHeld, contract: contract, holds: holds}, nil
	}
	return contractPlan{kind: planDue, contract: contract}, nil
}

// contractWithinLock is the gate's second stage, under the commit lock the
// push holds, after a fetch moved the tracking ref: it judges contract c at
// the remote's fresh head and, when the gate passes, applies c on a scratch
// branch at this store's head, records this checkout in the same commit, and
// pushes that branch with a lease on the head it judged. Only a held lease
// moves the data branch onto it. It holds c when the remote is not at the
// version below c, holds its schema lower, or is not a head this store has
// taken, or when the writer record holds it. A raise whose landing failed is
// returned raised, with the push and the landing's error: the remote took it.
func (s *Store) contractWithinLock(ctx context.Context, remote storage.RemoteName, branch string, setUpstream bool, c migrations.Contract) (storage.ContractStep, storage.SyncPushResult, error) {
	step := storage.ContractStep{Outcome: storage.ContractHeld, Schema: c.Version, Expand: c.Expand}
	none := storage.SyncPushResult{}
	notReady := func(format string, args ...any) (storage.ContractStep, storage.SyncPushResult, error) {
		step.Holds = append(step.Holds, storage.ContractHold{Kind: storage.ContractRemoteNotReady, Reason: fmt.Sprintf(format, args...)})
		return step, none, nil
	}
	// The plan read the store before the lock; under it, the store must still
	// stand at the version just below c, with every version below c applied,
	// or the step would apply another migration than the one it judged.
	applied, highest, err := s.appliedVersions(ctx)
	if err != nil {
		return step, none, err
	}
	for _, m := range s.env.SchemaRegistry().Registry().Migrations() {
		if m.Version < c.Version && !applied[m.Version] {
			return notReady("this store has not applied v%d, below contract v%d", m.Version, c.Version)
		}
	}
	if highest != c.Version-1 {
		return notReady("this store stands at v%d, and contract v%d is applied from v%d", highest, c.Version, c.Version-1)
	}
	remoteHash, synced, err := s.trackingHeadHash(ctx, remote, branch)
	if err != nil {
		return step, none, err
	}
	if !synced {
		return notReady("%s has no %s branch to raise", remote, branch)
	}
	remoteHead, err := s.remoteHeadAt(ctx, remoteHash, remote, branch)
	if err != nil {
		return step, none, err
	}
	if remoteHead.version != c.Version-1 {
		return notReady("%s/%s is at schema %d, and contract v%d raises a remote from %d", remote, branch, remoteHead.version, c.Version, c.Version-1)
	}
	if remoteHead.hold.Max < c.Version {
		return notReady("%s/%s holds its schema at %d (%s)", remote, branch, remoteHead.hold.Max, remoteHead.hold.Source)
	}
	home, err := activeBranch(ctx, s.db)
	if err != nil {
		return step, none, err
	}
	localHead, err := s.headCommitWithinLock(ctx)
	if err != nil {
		return step, none, err
	}
	base, err := mergeBase(ctx, s.db, localHead, remoteHash)
	if err != nil {
		return step, none, err
	}
	if shared, ok := base.shared(); !ok || shared != remoteHash {
		return notReady("this backlog has not taken %s/%s's head; `lit sync pull` takes it", remote, branch)
	}
	stamp, err := s.writerStamp()
	if err != nil {
		return step, none, err
	}
	record, err := s.writerRecordAt(ctx, localHead, stamp.now)
	if err != nil {
		return step, none, err
	}
	step.RecordRead = true
	if holds := judgeWriters(c, record); len(holds) > 0 {
		step.Holds = holds
		return step, none, nil
	}
	scratch := contractScratchPrefix + branch
	var lease storage.LeaseOutcome
	var pushed storage.SyncPushResult
	err = s.runOnScratch(ctx, home, []string{scratch}, localHead, attemptOnce, func() error {
		provider, err := s.newGooseProvider()
		if err != nil {
			return err
		}
		if err := s.applyContract(ctx, provider, c); err != nil {
			return err
		}
		if _, err := s.recordOver(ctx, nil, stamp); err != nil {
			return err
		}
		if err := s.commitWorkingSetOnce(ctx, s.db, commitStamp{Message: fmt.Sprintf("contract: schema %d (gate at %s)", c.Version, remoteHash)}); err != nil {
			return fmt.Errorf("commit contract v%d: %w", c.Version, err)
		}
		if s.contractLeaseHookForTest != nil {
			if err := s.contractLeaseHookForTest(); err != nil {
				return err
			}
		}
		lease, pushed, err = s.pushLeasedWithinLock(ctx, remote, scratch, branch, remoteHash, setUpstream, contractAdmission{contract: c.Version, head: remoteHash})
		if err != nil || lease != storage.LeaseHeld {
			return err
		}
		// The remote took the contract: the step is decided here, where
		// the effect happened, so a landing that fails below reports the
		// raise beside its error, and a retry lands, never judges again.
		step.Outcome, step.LockedOutThrough = storage.ContractRaised, lockedOutThrough(c, s.env.Facts().Releases())
		return s.landScratch(ctx, home, pushed.Head, attemptOnce)
	})
	if step.Outcome == storage.ContractRaised {
		return step, pushed, err
	}
	var changed *contractColumnsError
	if errors.As(err, &changed) {
		step.Holds = append(step.Holds, storage.ContractHold{Kind: storage.ContractChangesColumns, Reason: changed.Error()})
		return step, none, nil
	}
	if err != nil {
		return step, none, err
	}
	if lease != storage.LeaseHeld {
		step.Outcome = storage.ContractRaceLost
	}
	return step, none, nil
}

// landRaised moves the data branch onto head, the contract a push raised the
// remote to, when a landing that failed left it below: a retry after a raise
// lands it, and never judges the remote again. [LAW:no-ambient-temporal-coupling]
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

// applyContract applies contract c, the step just above the store, and
// refuses it when it changed a column. A contract changes no column because a
// lit at the version below it syncs onto a contracted head by replaying the
// columns it knows: a column the contract added would be reset by that
// replay, and one it dropped, renamed or retyped would be written as it was.
// What a contract changed is read off the store it was applied to, never off
// its SQL, so no spelling of a column change passes: this is the one place a
// contract is applied, and the one judgement of it. [LAW:single-enforcer]
func (s *Store) applyContract(ctx context.Context, provider *goose.Provider, c migrations.Contract) error {
	before, err := s.columnShape(ctx)
	if err != nil {
		return err
	}
	result, _, err := s.upByOne(ctx, provider, RaiseContract, s.env.ReleasedSchema(), nil)
	if err != nil {
		return fmt.Errorf("apply contract v%d: %w", c.Version, err)
	}
	if result.Source.Version != c.Version {
		return fmt.Errorf("the contract step applied v%d where it judged contract v%d", result.Source.Version, c.Version)
	}
	after, err := s.columnShape(ctx)
	if err != nil {
		return err
	}
	if changed := columnChanges(before, after); len(changed) > 0 {
		return &contractColumnsError{contract: c.Version, changed: changed}
	}
	return nil
}

// contractColumnsError is a contract that changed columns: each change,
// named.
type contractColumnsError struct {
	contract int64
	changed  []string
}

func (e *contractColumnsError) Error() string {
	return fmt.Sprintf("contract v%d changes columns (%s), and a contract changes none", e.contract, strings.Join(e.changed, "; "))
}

// columnShape is every column of every table in the store, "table.column"
// mapped to its type.
func (s *Store) columnShape(ctx context.Context) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT table_name, column_name, column_type FROM information_schema.columns WHERE table_schema = DATABASE()`)
	if err != nil {
		return nil, fmt.Errorf("read the store's columns: %w", err)
	}
	defer rows.Close()
	shape := map[string]string{}
	for rows.Next() {
		var table, column, kind string
		if err := rows.Scan(&table, &column, &kind); err != nil {
			return nil, fmt.Errorf("read the store's columns: %w", err)
		}
		shape[strings.ToLower(table)+"."+strings.ToLower(column)] = strings.ToLower(kind)
	}
	return shape, rows.Err()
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
