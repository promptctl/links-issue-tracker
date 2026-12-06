package store

import (
	"context"

	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// minWriterSchemaKey is the meta row naming the oldest schema version a lit
// must support to write to the store. A lit whose registry stops below it
// reads the store but refuses to write, because its writes would not obey the
// newer rule — the read-only compatible feature of ext4, where a kernel that
// lacks the feature may mount the filesystem read-only. The store is its one
// writer (settleContractRows, schema_contract.go): the version below the
// contract that governs the store's schema, and no row when none does. A
// migration's SQL never names it; migrations.NewSet refuses one that does.
// [LAW:single-enforcer]
const minWriterSchemaKey = "min_writer_schema"

// operability is what a lit whose registry tops out at maxSupported may do
// with a workspace at workspaceSchema. A schema at or below maxSupported is one
// the lit's own registry produced, so nothing restricts it; one ahead of it is
// readable while its baseline shape is intact, and writable while the lit
// also supports the store's minimum writer schema.
type operability struct {
	workspaceSchema, maxSupported int64
	// missingBaseline names the baseline tables and columns the live schema
	// lacks, the shape every lit operates against.
	missingBaseline []string
	// minWriterSchema is the store's meta.min_writer_schema, 0 when no
	// migration set it. It is read only from a schema ahead of the lit with its
	// baseline intact: below that, no migration the lit lacks could have set it.
	minWriterSchema int64
	// minWriterSchemaErr is why the row is not a schema version. The minimum
	// is then unknown, so the lit may not write; reading obeys no write rule,
	// so it may still read, and `lit upgrade` can still read the workspace's
	// schema version to fetch a lit that writes it.
	minWriterSchemaErr error
	// contractSchema is the contract the write floor comes from
	// (contractSchemaKey), 0 when the store records none; contractSchemaErr is
	// why its row is not a schema version. The row only names the refusal's
	// second remedy, so a malformed one is reported there, never a refused read.
	contractSchema    int64
	contractSchemaErr error
}

func (o operability) ahead() bool { return o.workspaceSchema > o.maxSupported }

func (o operability) readable() bool { return len(o.missingBaseline) == 0 }

func (o operability) writable() bool {
	return o.readable() && o.minWriterSchemaErr == nil && o.minWriterSchema <= o.maxSupported
}

// schemaAhead is the newer schema an open served, as the open reports it; the
// zero value when the workspace was not ahead of this binary.
func (o operability) schemaAhead() storage.SchemaAhead {
	if !o.ahead() {
		return storage.SchemaAhead{}
	}
	return storage.SchemaAhead{
		WorkspaceSchema:    o.workspaceSchema,
		MinWriterSchema:    o.minWriterSchema,
		MinWriterSchemaErr: o.minWriterSchemaErr,
		ReadOnly:           !o.writable(),
	}
}

// operability reads what decides whether a lit whose registry tops out at
// maxSupported may read and write this workspace, now at workspaceSchema.
// [LAW:single-enforcer] the open's refusal and the rollback search
// (snapshotWritable) both decide by this one rule, so the refusal never offers
// a snapshot it would refuse to write once restored.
func (s *Store) operability(ctx context.Context, workspaceSchema, maxSupported int64) (operability, error) {
	op := operability{workspaceSchema: workspaceSchema, maxSupported: maxSupported}
	if !op.ahead() {
		return op, nil
	}
	_, missing, err := s.verifyBaselineShape(ctx)
	if err != nil {
		return operability{}, err
	}
	op.missingBaseline = missing
	if !op.readable() {
		return op, nil
	}
	op.minWriterSchema, op.minWriterSchemaErr, err = s.minWriterSchema(ctx)
	if err != nil {
		return op, err
	}
	contract, err := metaSchemaVersionRow(contractSchemaKey, s.db.QueryRowContext(ctx, `SELECT meta_value FROM meta WHERE meta_key = ?`, contractSchemaKey))
	if err != nil {
		return op, err
	}
	op.contractSchema, op.contractSchemaErr = contract.version, contract.malformed
	return op, nil
}

// minWriterSchema reads meta.min_writer_schema: the version it declares, 0
// when no migration set the row; malformed, why the row is not a schema
// version; and err, why the row could not be read. The read is
// metaSchemaVersionRow's, shared with the schema hold (schema_hold.go).
func (s *Store) minWriterSchema(ctx context.Context) (version int64, malformed, err error) {
	row := s.db.QueryRowContext(ctx, `SELECT meta_value FROM meta WHERE meta_key = ?`, minWriterSchemaKey)
	read, err := metaSchemaVersionRow(minWriterSchemaKey, row)
	if err != nil {
		return 0, nil, err
	}
	return read.version, read.malformed, nil
}

// assessOperability classifies the workspace and reads what this binary may do
// with it, refusing one it may not read.
//
// [LAW:types-are-the-program] A goose log recording a version above this
// binary's registry is not a recovery event. goose tolerates unknown-ahead
// rows as "nothing to apply", so an ahead log is advisory noise the binary
// operates alongside. What decides operability is read from the live schema
// and the store (operability) — then either proceed (the ahead log is honest;
// leave it) or refuse with the reason named. There is no bookkeeping mutation:
// trimming the log would destroy true "these migrations ran" information and
// leave the live schema ahead of a reset log, the landmine a later registry
// catch-up detonates.
func (s *Store) assessOperability(ctx context.Context) (migrationState, operability, error) {
	state, err := s.classifyMigrationState(ctx)
	if err != nil {
		return migrationState{}, operability{}, err
	}
	op, err := s.operability(ctx, state.appliedVersion, state.support.Max)
	if err != nil {
		return migrationState{}, operability{}, err
	}
	if !op.readable() {
		return migrationState{}, operability{}, s.schemaAheadRefusal(ctx, op)
	}
	return state, op, nil
}

// refuseUnwritable is the floor a write rule sets, applied by every open whose
// engine writes: the migrating open and the sync open. A read open serves the
// same workspace, since reading obeys no write rule. [LAW:single-enforcer]
func (s *Store) refuseUnwritable(ctx context.Context, op operability) error {
	if op.writable() {
		return nil
	}
	return s.schemaAheadRefusal(ctx, op)
}

// schemaAheadRefusal is the refusal of a workspace ahead of this binary that op
// says it may not use, with the newest migration snapshot it may use offered
// as a lossy rollback.
func (s *Store) schemaAheadRefusal(ctx context.Context, op operability) *UnsupportedSchemaVersionError {
	search := s.searchRollbackSnapshot(ctx, op.maxSupported)
	return &UnsupportedSchemaVersionError{
		WorkspaceVersion:    op.workspaceSchema,
		MaxSupported:        op.maxSupported,
		MissingBaseline:     op.missingBaseline,
		MinWriterSchema:     op.minWriterSchema,
		MinWriterSchemaErr:  op.minWriterSchemaErr,
		ContractSchema:      op.contractSchema,
		ContractSchemaErr:   op.contractSchemaErr,
		SnapshotName:        search.snapshot,
		SnapshotLookupErr:   search.err,
		SnapshotsExamined:   search.examined,
		SnapshotsUnreadable: search.unreadable,
	}
}
