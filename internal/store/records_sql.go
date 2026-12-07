package store

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"

	"github.com/promptctl/links-issue-tracker/internal/model"
)

// This file is the SQL every declared record collection is written, deleted
// and read through, derived from the collection's model.TableShape. No
// statement here names a collection, so a collection declared in
// internal/model is stored by the same code as every other, and its columns
// are stated once, in its declaration. [LAW:one-source-of-truth]
// [LAW:single-enforcer]

// recordCodec is a declaration as a typed caller uses it: a live command that
// writes one row, a read that returns the rows of one issue.
type recordCodec[R any] interface {
	Shape() model.TableShape
	Encode(R) (model.Stored, error)
	DecodeAll([]model.Stored) ([]R, error)
}

// insertRecord writes one row a command made, through its declaration's
// encode: the same write a restore and a replay make of rows another store
// wrote.
func insertRecord[R any](ctx context.Context, tx *sql.Tx, c recordCodec[R], row R) error {
	stored, err := c.Encode(row)
	if err != nil {
		return err
	}
	return insertStored(ctx, tx, c.Shape(), stored)
}

// insertStored writes one record: its main row, then the rows nested under it,
// which reference it.
func insertStored(ctx context.Context, tx *sql.Tx, shape model.TableShape, stored model.Stored) error {
	if err := insertCells(ctx, tx, shape.Main, stored.Cells); err != nil {
		return err
	}
	for i, nested := range shape.Nested {
		for _, cells := range stored.Nested(i) {
			if err := insertCells(ctx, tx, nested, cells); err != nil {
				return err
			}
		}
	}
	return nil
}

func insertCells(ctx context.Context, tx *sql.Tx, shape model.Shape, cells model.Cells) error {
	stmt := "INSERT INTO " + shape.Table + "(" + strings.Join(shape.ColumnNames(), ", ") + ") VALUES (" + placeholders(len(cells)) + ")"
	if _, err := tx.ExecContext(ctx, stmt, cellArgs(cells)...); err != nil {
		return fmt.Errorf("insert %s %v: %w", shape.Table, shape.KeyOf(cells).Parts(), err)
	}
	return nil
}

// updateStored writes a changed record in place: its main row's columns, and
// its nested rows diffed by their keys, so a nested row the change keeps is
// written in place and only one it dropped is deleted. Nothing outside the
// columns its shapes name is touched, and no cascade fires on a row it keeps.
func updateStored(ctx context.Context, tx *sql.Tx, shape model.TableShape, was, now model.Stored) error {
	if err := updateCells(ctx, tx, shape.Main, now.Cells); err != nil {
		return err
	}
	for i, nested := range shape.Nested {
		delta := diffTable(was.Nested(i), now.Nested(i), nested.KeyOf, slices.Equal[model.Cells])
		remove := func(ctx context.Context, tx *sql.Tx, key model.RowKey) (int64, error) {
			return deleteStored(ctx, tx, nested, key)
		}
		update := func(ctx context.Context, tx *sql.Tx, change rowChange[model.Cells]) error {
			return updateCells(ctx, tx, nested, change.now)
		}
		add := func(ctx context.Context, tx *sql.Tx, cells model.Cells) error {
			return insertCells(ctx, tx, nested, cells)
		}
		if err := applyTableDelta(ctx, tx, delta, remove, update, add); err != nil {
			return err
		}
	}
	return nil
}

// updateCells writes the non-key columns of the row cells' key names.
func updateCells(ctx context.Context, tx *sql.Tx, shape model.Shape, cells model.Cells) error {
	var sets []string
	var args []any
	values := cellArgs(cells)
	for i, column := range shape.ColumnNames() {
		if !slices.Contains(shape.Key, column) {
			sets = append(sets, column+" = ?")
			args = append(args, values[i])
		}
	}
	key := shape.KeyOf(cells).Parts()
	conditions := make([]string, len(shape.Key))
	for i, column := range shape.Key {
		conditions[i] = column + " = ?"
		args = append(args, key[i])
	}
	stmt := "UPDATE " + shape.Table + " SET " + strings.Join(sets, ", ") + " WHERE " + strings.Join(conditions, " AND ")
	if _, err := tx.ExecContext(ctx, stmt, args...); err != nil {
		return fmt.Errorf("write %s %v: %w", shape.Table, key, err)
	}
	return nil
}

// cellArgs binds each cell as its text, or NULL.
func cellArgs(cells model.Cells) []any {
	args := make([]any, len(cells))
	for i, cell := range cells {
		if text, valid := cell.Value(); valid {
			args[i] = text
		}
	}
	return args
}

// deleteStored deletes one record by its key. The rows nested under it go
// with it: every nested table cascades from its main table.
func deleteStored(ctx context.Context, tx *sql.Tx, shape model.Shape, key model.RowKey) (int64, error) {
	parts := key.Parts()
	conditions := make([]string, len(shape.Key))
	args := make([]any, len(parts))
	for i, column := range shape.Key {
		conditions[i] = column + " = ?"
		args[i] = parts[i]
	}
	return execDelete(ctx, tx, "DELETE FROM "+shape.Table+" WHERE "+strings.Join(conditions, " AND "),
		fmt.Sprintf("%s %v", shape.Table, parts), args...)
}

// selectStored reads the stored form of every record where selects from the
// live tables. where is a whole WHERE clause on the main table, or "" for
// every record; a nested table's rows are read for the records it selects.
func selectStored(ctx context.Context, q rowQueryer, shape model.TableShape, where string, args ...any) ([]model.Stored, error) {
	read := func(table model.Shape, from string, args []any) ([]model.Cells, error) {
		rows, err := q.QueryContext(ctx, selectCellsQuery(table, from), args...)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", table.Table, err)
		}
		defer rows.Close()
		var out []model.Cells
		for rows.Next() {
			cells, err := scanCells(rows, len(table.Columns))
			if err != nil {
				return nil, fmt.Errorf("read %s: %w", table.Table, err)
			}
			out = append(out, cells)
		}
		return out, rows.Err()
	}
	main, err := read(shape.Main, shape.Main.Table+" "+where, args)
	if err != nil {
		return nil, err
	}
	nested := make([][]model.Cells, len(shape.Nested))
	for i, table := range shape.Nested {
		from, nestedArgs := table.Table, []any(nil)
		if where != "" {
			from += " WHERE " + table.Parent + " IN (SELECT " + shape.Main.Key[0] + " FROM " + shape.Main.Table + " " + where + ")"
			nestedArgs = args
		}
		if nested[i], err = read(table, from, nestedArgs); err != nil {
			return nil, err
		}
	}
	// A nested row whose main row is gone is orphan history, which Doctor
	// reports; it belongs to no record, so a read returns it in none.
	stored, _ := shape.Group(main, nested)
	return stored, nil
}

// selectStoredAt reads the stored form of every record at a commit, AS OF
// its hash, so no branch moves. A commit that predates the collection's
// tables holds none of its records (queryAsOf).
func selectStoredAt(ctx context.Context, db *sql.DB, shape model.TableShape, commitHash string) ([]model.Stored, error) {
	read := func(table model.Shape) ([]model.Cells, error) {
		var out []model.Cells
		err := queryAsOf(ctx, db, commitHash, selectCellsQuery(table, table.Table+" AS OF '%s'"), func(rows *sql.Rows) error {
			cells, err := scanCells(rows, len(table.Columns))
			if err != nil {
				return err
			}
			out = append(out, cells)
			return nil
		})
		return out, err
	}
	main, err := read(shape.Main)
	if err != nil {
		return nil, err
	}
	nested := make([][]model.Cells, len(shape.Nested))
	for i, table := range shape.Nested {
		if nested[i], err = read(table); err != nil {
			return nil, err
		}
	}
	stored, _ := shape.Group(main, nested)
	return stored, nil
}

// selectCellsQuery selects a table's declared columns from the FROM clause
// given, ordered by its key: a nested table's rows then come in their key's
// order under each main row, so two reads of a record nothing touched are the
// same record.
func selectCellsQuery(table model.Shape, from string) string {
	return "SELECT " + strings.Join(table.ColumnNames(), ", ") + " FROM " + from + " ORDER BY " + strings.Join(table.Key, ", ")
}

func scanCells(rows *sql.Rows, n int) (model.Cells, error) {
	values := make([]sql.NullString, n)
	dest := make([]any, n)
	for i := range values {
		dest[i] = &values[i]
	}
	if err := rows.Scan(dest...); err != nil {
		return nil, err
	}
	return cellsOf(values), nil
}

func cellsOf(values []sql.NullString) model.Cells {
	cells := make(model.Cells, len(values))
	for i, value := range values {
		if value.Valid {
			cells[i] = model.TextCell(value.String)
		}
	}
	return cells
}

// putRecords is e with each collection's rows set to what the live tables
// hold.
func putRecords(ctx context.Context, q rowQueryer, collections []model.Collection, e model.Export) (model.Export, error) {
	for _, c := range collections {
		stored, err := selectStored(ctx, q, c.Shape(), "")
		if err != nil {
			return model.Export{}, err
		}
		if e, err = c.Put(e, stored); err != nil {
			return model.Export{}, err
		}
	}
	return e, nil
}

// putRecordsAt is e with each collection's rows set to what a commit holds.
func putRecordsAt(ctx context.Context, db *sql.DB, collections []model.Collection, commitHash string, e model.Export) (model.Export, error) {
	for _, c := range collections {
		stored, err := selectStoredAt(ctx, db, c.Shape(), commitHash)
		if err != nil {
			return model.Export{}, err
		}
		if e, err = c.Put(e, stored); err != nil {
			return model.Export{}, err
		}
	}
	return e, nil
}

// recordsAt is one declared collection's rows at a commit, for a path that
// reads it by its role: purges, as the tombstones a partition drops.
func recordsAt[R any](ctx context.Context, db *sql.DB, c recordCodec[R], commitHash string) ([]R, error) {
	stored, err := selectStoredAt(ctx, db, c.Shape(), commitHash)
	if err != nil {
		return nil, err
	}
	return c.DecodeAll(stored)
}

// recordsWhere is one declared collection's rows where selects, for a read of
// one issue's rows or one row by id.
func recordsWhere[R any](ctx context.Context, q rowQueryer, c recordCodec[R], where string, args ...any) ([]R, error) {
	stored, err := selectStored(ctx, q, c.Shape(), where, args...)
	if err != nil {
		return nil, err
	}
	return c.DecodeAll(stored)
}
