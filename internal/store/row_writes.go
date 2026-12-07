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

// execer is what a statement runs on: a transaction, or the database a
// caller holds outside one.
type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// column is one column of a table's statements: its name and the value a T
// binds to it. A row's columns and a key's columns are both lists of these, so
// a column's name and its value are declared side by side.
type column[T any] struct {
	name  string
	value func(T) any
}

// bind is the column name, bound to value.
func bind[T any](name string, value func(T) any) column[T] {
	return column[T]{name: name, value: value}
}

// rowWrites are one table's whole-row statements, all built from one list of
// its columns and one list of its primary key's columns: the insert, the
// in-place write of every non-key column of the row a key names, and the
// delete of that row. A column the list does not name (one a newer schema
// added) is left as it stands by the in-place write.
// [LAW:one-source-of-truth] a column's name and the value that fills it are
// one declaration, for all three statements and for the delta's comparison.
// [LAW:one-type-per-behavior] every table, record shapes included, writes
// through this one type.
type rowWrites[K, R any] struct {
	table        string
	key          []column[K]
	columns      []column[R]
	keyAt, setAt []int
	insert       string
	// update is "" for a table whose every column is in its key: one key is
	// one whole row there, so no row of it is ever changed in place.
	update, delete string
}

// rowWritesOf builds a table's statements. A key column the row's columns do
// not declare is a defect in the declaration, refused when it is built.
func rowWritesOf[K, R any](table string, key []column[K], columns ...column[R]) rowWrites[K, R] {
	w := rowWrites[K, R]{table: table, key: key, columns: columns}
	names := make([]string, len(columns))
	for i, c := range columns {
		names[i] = c.name
	}
	var where []string
	for _, k := range key {
		i := slices.Index(names, k.name)
		if i < 0 {
			panic(fmt.Sprintf("table %s keys on column %q it does not declare", table, k.name))
		}
		w.keyAt = append(w.keyAt, i)
		where = append(where, k.name+" = ?")
	}
	var sets []string
	for i, name := range names {
		if !slices.ContainsFunc(key, func(k column[K]) bool { return k.name == name }) {
			w.setAt = append(w.setAt, i)
			sets = append(sets, name+" = ?")
		}
	}
	w.insert = "INSERT INTO " + table + "(" + strings.Join(names, ", ") + ") VALUES (" + placeholders(len(names)) + ")"
	if len(sets) > 0 {
		w.update = "UPDATE " + table + " SET " + strings.Join(sets, ", ") + " WHERE " + strings.Join(where, " AND ")
	}
	w.delete = "DELETE FROM " + table + " WHERE " + strings.Join(where, " AND ")
	return w
}

// values is a row's value for every column, in the columns' order.
func (w rowWrites[K, R]) values(row R) []any {
	out := make([]any, len(w.columns))
	for i, c := range w.columns {
		out[i] = c.value(row)
	}
	return out
}

// keyValues is a key's value for every key column, in the key's order.
func (w rowWrites[K, R]) keyValues(key K) []any {
	out := make([]any, len(w.key))
	for i, c := range w.key {
		out[i] = c.value(key)
	}
	return out
}

// pick is the values at the given positions, in that order.
func pick(values []any, at []int) []any {
	out := make([]any, len(at))
	for i, p := range at {
		out[i] = values[p]
	}
	return out
}

// same reports whether two rows write the same values: the comparison a delta
// judges "changed" by, so it is judged on exactly what updateRow writes.
// reflect.DeepEqual makes it total, so a column added to the list is compared
// without a hand-kept field list. [LAW:one-source-of-truth]
func (w rowWrites[K, R]) same(a, b R) bool { return reflect.DeepEqual(w.values(a), w.values(b)) }

// exec runs one statement, naming the table and the key in its error.
func (w rowWrites[K, R]) exec(ctx context.Context, x execer, verb, stmt string, key []any, args ...any) (int64, error) {
	res, err := x.ExecContext(ctx, stmt, args...)
	if err != nil {
		return 0, fmt.Errorf("%s %s %v: %w", verb, w.table, key, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("%s %s %v: rows affected: %w", verb, w.table, key, err)
	}
	return n, nil
}

// exactlyOne fails unless a statement changed exactly the one row it names.
// lit's sessions report changed rows, not matched ones. [LAW:no-silent-failure]
func (w rowWrites[K, R]) exactlyOne(verb string, key []any, n int64, err error) error {
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("%s %s %v: changed %d rows, want 1", verb, w.table, key, n)
	}
	return nil
}

// insertRow writes one new row.
func (w rowWrites[K, R]) insertRow(ctx context.Context, x execer, row R) error {
	values := w.values(row)
	_, err := w.exec(ctx, x, "insert", w.insert, pick(values, w.keyAt), values...)
	return err
}

// updateRow writes the non-key columns of the row the key names, and fails
// unless it changed exactly that row. That holds only because a caller writes
// a row it compared as changed by same, on the values it writes: zero means
// the row was absent or the comparison and the stored row disagree, and
// either is a defect to surface, not a write to drop.
func (w rowWrites[K, R]) updateRow(ctx context.Context, x execer, row R) error {
	values := w.values(row)
	key := pick(values, w.keyAt)
	if w.update == "" {
		return fmt.Errorf("write %s %v: the table has no column outside its key to write in place", w.table, key)
	}
	n, err := w.exec(ctx, x, "write", w.update, key, append(pick(values, w.setAt), key...)...)
	return w.exactlyOne("write", key, n, err)
}

// deleteRow deletes the row a key names and reports how many rows it removed:
// a command that deletes a row tells "removed" from "there was nothing there"
// by it.
func (w rowWrites[K, R]) deleteRow(ctx context.Context, x execer, key K) (int64, error) {
	values := w.keyValues(key)
	return w.exec(ctx, x, "delete", w.delete, values, values...)
}

// removeRow deletes a row its caller read as present, and fails unless it
// removed exactly that row.
func (w rowWrites[K, R]) removeRow(ctx context.Context, x execer, key K) error {
	n, err := w.deleteRow(ctx, x, key)
	return w.exactlyOne("delete", w.keyValues(key), n, err)
}

// applyRowDelta performs one table's delta through its statements. The delta
// was read off the rows the tables hold, so each statement changes exactly the
// row it names.
func applyRowDelta[K comparable, R any](ctx context.Context, tx *sql.Tx, w rowWrites[K, R], delta tableDelta[K, R]) error {
	return applyTableDelta(ctx, tx, delta,
		func(ctx context.Context, tx *sql.Tx, key K) error { return w.removeRow(ctx, tx, key) },
		func(ctx context.Context, tx *sql.Tx, change rowChange[R]) error {
			return w.updateRow(ctx, tx, change.now)
		},
		func(ctx context.Context, tx *sql.Tx, row R) error { return w.insertRow(ctx, tx, row) })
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

// labelKey is a labels row's primary key (issue_id, label).
type labelKey struct {
	issueID model.ID
	name    string
}

// The delete statements address exactly one row by its full primary key. The
// package's other deletes remove a SET matched by a partial predicate, so they
// are separate statements, not strays from this one:
// setSingleValuedEdgeTx (relations.go, every edge of a type from one source),
// ClearParent (relations.go, the parent edge by src and type), and the
// self-edge sweep in import_export.go. Routing those through deleteRow would
// mean reading the rows first to delete them one at a time.
// [LAW:single-enforcer] applies per operation, not per table.
