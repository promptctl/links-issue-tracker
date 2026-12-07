package store

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/promptctl/links-issue-tracker/internal/model"
)

// rowWrites are one table's whole-row statements, all built from its column
// names and the names of its primary-key columns: the insert, the in-place
// write of every non-key column of the row a key names, and the delete of
// that row. values is the row's value tuple in the column order, so the
// column list and the tuple that fills it are declared together. A column the
// list does not name (one a newer schema added) is left as it stands by the
// in-place write. [LAW:one-source-of-truth] a table's columns are stated once
// for all three statements. [LAW:one-type-per-behavior] every table, record
// shapes included, writes through this one type.
type rowWrites[R any] struct {
	table                  string
	values                 func(R) []any
	keyAt, setAt           []int
	insert, update, delete string
}

// rowWritesOf builds a table's statements. A key column the list does not
// name, or a table whose every column is in its key, is a defect in the
// declaration: the second has no in-place write to make.
func rowWritesOf[R any](table string, columns, key []string, values func(R) []any) rowWrites[R] {
	w := rowWrites[R]{table: table, values: values}
	var sets, where []string
	for _, name := range key {
		i := slices.Index(columns, name)
		if i < 0 {
			panic(fmt.Sprintf("table %s keys on column %q it does not declare", table, name))
		}
		w.keyAt = append(w.keyAt, i)
		where = append(where, name+" = ?")
	}
	for i, name := range columns {
		if !slices.Contains(key, name) {
			w.setAt = append(w.setAt, i)
			sets = append(sets, name+" = ?")
		}
	}
	if len(sets) == 0 {
		panic(fmt.Sprintf("table %s has no column outside its key, so no in-place write", table))
	}
	w.insert = "INSERT INTO " + table + "(" + strings.Join(columns, ", ") + ") VALUES (" + placeholders(len(columns)) + ")"
	w.update = "UPDATE " + table + " SET " + strings.Join(sets, ", ") + " WHERE " + strings.Join(where, " AND ")
	w.delete = "DELETE FROM " + table + " WHERE " + strings.Join(where, " AND ")
	return w
}

// pick is the values at the given positions, in that order.
func pick(values []any, at []int) []any {
	out := make([]any, len(at))
	for i, p := range at {
		out[i] = values[p]
	}
	return out
}

// same reports whether two rows write the same value tuple: the comparison a
// delta judges "changed" by, so it is judged on exactly what updateRow writes.
// reflect.DeepEqual makes it total, so a column added to the tuple is compared
// without a hand-kept field list. [LAW:one-source-of-truth]
func (w rowWrites[R]) same(a, b R) bool { return reflect.DeepEqual(w.values(a), w.values(b)) }

// insertRow writes one new row.
func (w rowWrites[R]) insertRow(ctx context.Context, tx *sql.Tx, row R) error {
	values := w.values(row)
	if _, err := tx.ExecContext(ctx, w.insert, values...); err != nil {
		return fmt.Errorf("insert %s %v: %w", w.table, pick(values, w.keyAt), err)
	}
	return nil
}

// updateRow writes the non-key columns of the row the key names, and fails
// unless it changed exactly that row. lit's sessions report changed rows, not
// matched ones, so this holds only because a caller writes a row it compared
// as changed, comparing the same value tuple it writes: zero means the row was
// absent or the comparison and the stored row disagree, and either is a
// defect to surface, not a write to drop. [LAW:no-silent-failure]
func (w rowWrites[R]) updateRow(ctx context.Context, tx *sql.Tx, row R) error {
	values := w.values(row)
	key := pick(values, w.keyAt)
	res, err := tx.ExecContext(ctx, w.update, append(pick(values, w.setAt), key...)...)
	if err != nil {
		return fmt.Errorf("write %s %v: %w", w.table, key, err)
	}
	changed, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("write %s %v: rows affected: %w", w.table, key, err)
	}
	if changed != 1 {
		return fmt.Errorf("write %s %v: changed %d rows, want 1", w.table, key, changed)
	}
	return nil
}

// deleteRow deletes the row its key values name and reports how many rows it
// removed: the commands that delete a row tell "removed" from "there was
// nothing there" by it.
func (w rowWrites[R]) deleteRow(ctx context.Context, tx *sql.Tx, key ...any) (int64, error) {
	res, err := tx.ExecContext(ctx, w.delete, key...)
	if err != nil {
		return 0, fmt.Errorf("delete %s %v: %w", w.table, key, err)
	}
	removed, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("delete %s %v: rows affected: %w", w.table, key, err)
	}
	return removed, nil
}

// applyRowDelta performs one table's delta through its statements: key gives
// a deleted row's key values.
func applyRowDelta[K comparable, R any](ctx context.Context, tx *sql.Tx, w rowWrites[R], delta tableDelta[K, R], key func(K) []any) error {
	return applyTableDelta(ctx, tx, delta,
		func(ctx context.Context, tx *sql.Tx, k K) (int64, error) { return w.deleteRow(ctx, tx, key(k)...) },
		func(ctx context.Context, tx *sql.Tx, change rowChange[R]) error { return w.updateRow(ctx, tx, change.now) },
		w.insertRow)
}

// relationKey is a relations row's primary key. A relation also carries
// created_at/created_by OUTSIDE that key, so two relations can share a key and
// still differ, which is why the delta compares row values and addresses a
// row by key. [LAW:types-are-the-program] the key type is exactly the schema's
// PRIMARY KEY (src_id, dst_id, type), so a partial key cannot be built.
type relationKey struct {
	srcID model.ID
	dstID model.ID
	kind  model.RelationType
}

func (k relationKey) values() []any { return []any{k.srcID, k.dstID, string(k.kind)} }

// labelKey is a labels row's primary key (issue_id, label).
type labelKey struct {
	issueID model.ID
	name    string
}

func (k labelKey) values() []any { return []any{k.issueID, k.name} }

// The deleteRow statements address exactly one row by its full primary key.
// The package's other deletes remove a SET matched by a partial predicate, so
// they are separate statements, not strays from this one:
// setSingleValuedEdgeTx (relations.go, every edge of a type from one source),
// ClearParent (relations.go, the parent edge by src and type), and the
// self-edge sweep in import_export.go. Routing those through deleteRow would
// mean reading the rows first to delete them one at a time.
// [LAW:single-enforcer] applies per operation, not per table.
