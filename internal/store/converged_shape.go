package store

import (
	"context"
	_ "embed"
	"fmt"
	"strings"
)

// schemaSnapshot is the SHOW CREATE TABLE of every table a fresh store holds
// once this binary's migration registry has run, which the drift canary
// (TestSchemaSnapshotMatchesConvergedSchema) keeps byte-equal to the registry.
//
//go:embed schema_snapshot.sql
var schemaSnapshot string

// convergedSchema is the table->columns shape this binary reads and writes: the
// registry's end state, minus the tables workspace bootstrap creates outside
// the registry (migration_quarantine), which no read depends on. It is what a
// store ahead of this binary must still hold for this binary to read it, so a
// newer migration that renames or drops anything this binary reads makes the
// store unreadable here, and one that only adds leaves it readable.
//
// [LAW:one-source-of-truth] The shape is the snapshot the drift canary proves
// equal to the registry, not a hand-kept list; the bootstrap tables are named
// by the statement that creates them.
func convergedSchema() (map[string][]string, error) {
	var ddl strings.Builder
	for _, line := range strings.Split(schemaSnapshot, "\n") {
		// The header's prose names "CREATE TABLE" too; only statements count.
		if strings.HasPrefix(line, "--") {
			continue
		}
		ddl.WriteString(line)
		ddl.WriteByte('\n')
	}
	schema := parseCreateTableColumns(ddl.String())
	for table := range parseCreateTableColumns(quarantineTableStmt) {
		delete(schema, table)
	}
	if len(schema) == 0 {
		return nil, fmt.Errorf("schema_snapshot.sql defines no tables")
	}
	return schema, nil
}

// verifyConvergedShape names every table and column of convergedSchema the
// store at r lacks.
func (s *Store) verifyConvergedShape(ctx context.Context, r revision) ([]string, error) {
	schema, err := convergedSchema()
	if err != nil {
		return nil, err
	}
	_, missing, err := s.shapeGaps(ctx, r, schema)
	return missing, err
}
