package store

import (
	"context"

	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// minWriterSchemaKey is the meta row holding the store's minimum writer
// schema: the oldest schema version a lit must support to write to the store,
// the highest expand any contract the store holds declares. A lit whose
// registry stops below it reads the store but refuses to write, because its
// writes would not obey the contract's rule (storage.Operability). No row
// means no contract the store holds declares one. Only the store writes it, from the contract level; a contract names
// its expand as internal/store/migrations/README.md says.
const minWriterSchemaKey = "min_writer_schema"

// operability reads what decides whether a lit whose registry tops out at
// maxSupported may read and write this workspace, now at workspaceSchema.
// [LAW:single-enforcer] the open's refusal and the rollback search
// (snapshotWritable) both decide by this one rule, so the refusal never offers
// a snapshot it would refuse to write once restored.
func (s *Store) operability(ctx context.Context, r revision, workspaceSchema, maxSupported int64) (storage.Operability, error) {
	op := storage.Operability{Schema: workspaceSchema, MaxSupported: maxSupported}
	if !op.Ahead() {
		return op, nil
	}
	missing, err := s.verifyConvergedShape(ctx, r)
	if err != nil {
		return storage.Operability{}, err
	}
	op.MissingShape = missing
	if !op.Readable() {
		return op, nil
	}
	op.MinWriterSchema, op.MinWriterSchemaErr, err = s.minWriterSchema(ctx, r)
	if err != nil {
		return op, err
	}
	op.LockingContract, err = s.lowestContractAbove(ctx, r, maxSupported)
	return op, err
}

// minWriterSchema reads meta.min_writer_schema: the version it declares, 0
// when no migration set the row; malformed, why the row is not a schema
// version; and err, why the row could not be read. The read is
// metaSchemaVersionRow's, shared with the schema hold (schema_hold.go).
func (s *Store) minWriterSchema(ctx context.Context, r revision) (version int64, malformed, err error) {
	row := s.db.QueryRowContext(ctx, `SELECT meta_value FROM `+r.table("meta")+` WHERE meta_key = ?`, minWriterSchemaKey)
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
func (s *Store) assessOperability(ctx context.Context) (migrationState, storage.Operability, error) {
	state, err := s.classifyMigrationState(ctx)
	if err != nil {
		return migrationState{}, storage.Operability{}, err
	}
	op, err := s.operability(ctx, liveRevision, state.appliedVersion, state.support.Max)
	if err != nil {
		return migrationState{}, storage.Operability{}, err
	}
	if !op.Readable() {
		return migrationState{}, storage.Operability{}, s.schemaAheadRefusal(ctx, op)
	}
	return state, op, nil
}

// refuseUnwritable is the minimum writer schema, applied by every open whose
// engine writes: the migrating open and the sync open. A read open serves the
// same workspace, since reading obeys no write rule. [LAW:single-enforcer]
func (s *Store) refuseUnwritable(ctx context.Context, op storage.Operability) error {
	if op.Writable() {
		return nil
	}
	return s.schemaAheadRefusal(ctx, op)
}

// schemaAheadRefusal is the refusal of a workspace ahead of this binary that op
// says it may not use, with the newest migration snapshot it may use offered
// as a lossy rollback.
func (s *Store) schemaAheadRefusal(ctx context.Context, op storage.Operability) *UnsupportedSchemaVersionError {
	search := s.searchRollbackSnapshot(ctx)
	return &UnsupportedSchemaVersionError{
		Operability:         op,
		SnapshotName:        search.snapshot,
		SnapshotLookupErr:   search.err,
		SnapshotsExamined:   search.examined,
		SnapshotsUnreadable: search.unreadable,
	}
}
