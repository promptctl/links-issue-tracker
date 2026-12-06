package store

import (
	"context"
	"fmt"
	"strconv"

	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/store/migrations"
	"github.com/promptctl/links-issue-tracker/internal/version"
)

// contractSchemaKey is the meta row naming the contract a store's write floor
// (minWriterSchemaKey) comes from: the contract's own version. A lit the floor
// refuses reads it to name the schema whoever owns the remote steps back below
// (`lit downgrade --schema <contract-1>`), since that lit does not carry the
// contract's migration. A reconcile reads it at a remote head to tell a head
// ahead only by its contract, which adds no column a replay would reset.
const contractSchemaKey = "contract_schema"

// settleContractRows sets the store's contract rows to what the version the
// working set landed at says: the write floor at the governing contract's
// version - 1 and that contract's version, or neither row when no contract
// governs it. Every migration step settles them, up and down, so a down step
// restores the previous contract's rows by construction. A lit that can sync
// onto a contracted remote carries everything below the contract, so the
// floor is the version below it. [LAW:single-enforcer] the one writer of both
// rows. [LAW:dataflow-not-control-flow] every step runs it; the set decides
// what it writes.
func (s *Store) settleContractRows(ctx context.Context, landed int64) error {
	governing, governed := s.env.SchemaRegistry().Governing(landed)
	if !governed {
		if _, err := s.db.ExecContext(ctx, `DELETE FROM meta WHERE meta_key IN (?, ?)`, minWriterSchemaKey, contractSchemaKey); err != nil {
			return fmt.Errorf("clear the contract rows at v%d: %w", landed, err)
		}
		return nil
	}
	return s.setMetaRows(ctx, nil, []metaRow{
		{key: minWriterSchemaKey, value: strconv.FormatInt(governing.Version-1, 10)},
		{key: contractSchemaKey, value: strconv.FormatInt(governing.Version, 10)},
	})
}

// contractSchemaAt is the contract a commit records (contractSchemaKey), 0
// when it records none. A row that is not a schema version records none a
// reader can trust, so it reads as none: the remote is then judged by its
// schema alone, the stricter reading. [LAW:no-silent-failure] the strict side.
func (s *Store) contractSchemaAt(ctx context.Context, commitHash string) (int64, error) {
	if !isDoltCommitHash(commitHash) {
		return 0, fmt.Errorf("contract schema at %q: not a Dolt commit hash", commitHash)
	}
	query := fmt.Sprintf(`SELECT meta_value FROM meta AS OF '%s' WHERE meta_key = ?`, commitHash)
	read, err := metaSchemaVersionRow(contractSchemaKey, s.db.QueryRowContext(ctx, query, contractSchemaKey))
	if err != nil || read.malformed != nil {
		return 0, err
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

// contractDue is the contract this store's next push gates, when the store
// stands at the version just below it, with the holds the release history
// alone puts on it: those cost no fetch, so a push during the minimum wait
// reads nothing from the remote for the contract.
//
// A store with no version table yet (one created empty and never migrated)
// has nothing applied, so no contract is due on it.
func (s *Store) contractDue(ctx context.Context) (migrations.Contract, bool, []storage.ContractHold, error) {
	_, applied, err := s.appliedVersions(ctx)
	if err != nil {
		return migrations.Contract{}, false, nil, err
	}
	contract, pending := s.env.SchemaRegistry().Pending(applied)
	if !pending || applied != contract.Version-1 {
		return migrations.Contract{}, false, nil, nil
	}
	return contract, true, judgeContract(contract, s.env.Facts().Releases(), writerRecord{}, s.clock.Now()), nil
}

// contractWithinLock is the contract step of a push, under the commit lock
// the push holds, after a fetch moved the tracking ref: it judges contract c
// at the remote's fresh head and, when the gate passes, applies c on a
// scratch branch at this store's head, records this checkout in the same
// commit, and pushes that branch with a lease on the head it judged. Only a
// held lease moves the data branch onto it. It holds c when the remote is not
// at the version below c, holds its schema lower, or is not a head this store
// has taken; when this lit is no release carrying c; or when the gate holds.
func (s *Store) contractWithinLock(ctx context.Context, remote storage.RemoteName, branch string, setUpstream bool, c migrations.Contract) (storage.ContractStep, storage.SyncPushResult, error) {
	step := storage.ContractStep{Outcome: storage.ContractHeld, Schema: c.Version, Expand: c.Expand}
	none := storage.SyncPushResult{}
	notReady := func(format string, args ...any) (storage.ContractStep, storage.SyncPushResult, error) {
		step.Holds = append(step.Holds, storage.ContractHold{Kind: storage.ContractRemoteNotReady, Reason: fmt.Sprintf(format, args...)})
		return step, none, nil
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
	if released := s.env.ReleasedSchema(); released.Max < c.Version || !s.env.RaisePolicy().Release {
		return notReady("this lit is no release carrying schema %d (%s)", c.Version, released.Source)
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
	releases := s.env.Facts().Releases()
	if holds := judgeContract(c, releases, record, stamp.now); len(holds) > 0 {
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
		if _, _, err := s.upByOne(ctx, provider, RaiseContract, s.env.ReleasedSchema(), nil); err != nil {
			return fmt.Errorf("apply contract v%d: %w", c.Version, err)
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
		return s.landScratch(ctx, home, pushed.Head, attemptOnce)
	})
	if err != nil {
		return step, none, err
	}
	if lease != storage.LeaseHeld {
		step.Outcome = storage.ContractRaceLost
		return step, none, nil
	}
	step.Outcome, step.LockedOutThrough = storage.ContractRaised, lockedOutThrough(c, releases)
	return step, pushed, nil
}

// contractsAddingColumns names every contract in set whose Up adds a column.
// A contract adds none: a lit carrying everything below it re-creates every
// column a contracted head has, which is what lets it reconcile onto that head
// (contractOnlyGap). TestEveryShippedContractAddsNoColumn holds the shipped
// set to it.
func contractsAddingColumns(set migrations.Set) ([]string, error) {
	var adding []string
	for _, c := range set.Contracts() {
		adds, err := columnAddsThroughVersion(set, c.Version)
		if err != nil {
			return nil, err
		}
		for _, m := range adds {
			if m.version == c.Version && len(m.adds) > 0 {
				adding = append(adding, m.name)
			}
		}
	}
	return adding, nil
}
