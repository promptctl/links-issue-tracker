package store

import (
	"context"
	"fmt"
	"strconv"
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
