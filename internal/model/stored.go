package model

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// This file is a record collection's stored form: the cells its rows hold in
// its tables, column by declared column. Every whole-store path that writes,
// reads, compares or counts rows speaks this form — the Dolt store's SQL, the
// export delta, the lifeboat and verify — so a collection states its columns
// once, in its declaration, and none of those paths keeps a column list of its
// own. [LAW:one-source-of-truth]

// ColumnKind is how a declared column stores its value. Every record column
// holds text; the kind says whether NULL stands for the empty text and whether
// the text spells an instant.
type ColumnKind uint8

const (
	// TextColumn is NOT NULL text.
	TextColumn ColumnKind = iota + 1
	// NullableTextColumn stores the empty text as NULL.
	NullableTextColumn
	// InstantColumn is a NOT NULL instant, spelled in UTC RFC3339Nano: one
	// spelling per instant, so a key holding one compares by its text.
	InstantColumn
)

// Cell is one stored value: text, or NULL.
type Cell struct {
	text  string
	valid bool
}

// TextCell is a cell holding text; NullCell is a NULL; InstantCell is an
// instant in its stored spelling.
func TextCell(text string) Cell      { return Cell{text: text, valid: true} }
func NullCell() Cell                 { return Cell{} }
func InstantCell(t time.Time) Cell   { return TextCell(t.UTC().Format(time.RFC3339Nano)) }
func (c Cell) Value() (string, bool) { return c.text, c.valid }

// Cells is one stored row, in its Shape's column order.
type Cells []Cell

// Column is one column of a record collection's table, with the one way a row
// gives its value. A column is built by its kind's constructor, so the getter
// always has the kind's type and the cell always the kind's spelling.
//
// Encoding walks the columns, so their order is stated here and nowhere else.
// Decoding reads by name (Values), because a field can span two columns: an
// event's attribution is one value built from stream_id and workspace_id
// together. [LAW:one-source-of-truth]
type Column[R any] struct {
	spec ColumnSpec
	cell func(R) Cell
}

// TextCol is a NOT NULL text column.
func TextCol[R any](name, field string, get func(R) string) Column[R] {
	return Column[R]{spec: ColumnSpec{Name: name, Field: field, Kind: TextColumn}, cell: func(row R) Cell { return TextCell(get(row)) }}
}

// NullableTextCol is a text column whose empty text is stored as NULL.
func NullableTextCol[R any](name, field string, get func(R) string) Column[R] {
	return Column[R]{spec: ColumnSpec{Name: name, Field: field, Kind: NullableTextColumn}, cell: func(row R) Cell {
		if text := get(row); text != "" {
			return TextCell(text)
		}
		return NullCell()
	}}
}

// InstantCol is a NOT NULL instant column.
func InstantCol[R any](name, field string, get func(R) time.Time) Column[R] {
	return Column[R]{spec: ColumnSpec{Name: name, Field: field, Kind: InstantColumn}, cell: func(row R) Cell { return InstantCell(get(row)) }}
}

// ColumnSpec is a column as the paths that never see a typed row read it: its
// SQL name, the field the lifeboat names it by, and its kind. The two names
// differ where the schema's spelling and the lifeboat's do (stream_id is the
// lifeboat's events.stream); a lifeboat mapping an operator wrote names the
// field, so the field is a contract of its own.
type ColumnSpec struct {
	Name  string
	Field string
	Kind  ColumnKind
}

// Shape is one table of a record collection: its name, the collection the
// lifeboat files its rows under, its columns, and the columns of its primary
// key. Parent is set only on a nested table: the column holding the key of the
// main row each nested row belongs to, whose rows cascade with it.
type Shape struct {
	Table      string
	Collection string
	Columns    []ColumnSpec
	Key        []string
	Parent     string
}

// TableShape is every table one record collection is stored in: its main table
// and the tables nested under it.
type TableShape struct {
	Main   Shape
	Nested []Shape
}

// ColumnNames are the shape's column names, in its order.
func (s Shape) ColumnNames() []string {
	names := make([]string, len(s.Columns))
	for i, c := range s.Columns {
		names[i] = c.Name
	}
	return names
}

// index is the position of the named column, and a declaration that decodes a
// column it never declared is a defect in that declaration, caught by its
// round-trip test, not a state a running store can reach.
func (s Shape) index(column string) int {
	i := slices.IndexFunc(s.Columns, func(c ColumnSpec) bool { return c.Name == column })
	if i < 0 {
		panic(fmt.Sprintf("table %s declares no column %q", s.Table, column))
	}
	return i
}

// KeyOf is the identity of a row of this shape: its key columns' cells. Two
// rows are one row exactly when their stored keys are equal, the same rule the
// table's primary key enforces. [LAW:one-source-of-truth] A key column is
// never nullable (newRecords), so every key cell holds text.
func (s Shape) KeyOf(cells Cells) RowKey {
	parts := make([]string, len(s.Key))
	for i, column := range s.Key {
		parts[i], _ = cells[s.index(column)].Value()
	}
	return RowKey(strings.Join(parts, "\x1f"))
}

// ParentOf is the key of the main row a nested row belongs to: its Parent
// cell, which holds the main table's one key column.
func (s Shape) ParentOf(cells Cells) RowKey {
	text, _ := cells[s.index(s.Parent)].Value()
	return RowKey(text)
}

// RowKey is a row's identity within its collection: its key cells, joined.
type RowKey string

// Parts are the key's cells, in the shape's key order: the values a statement
// addressing the row binds.
func (k RowKey) Parts() []string { return strings.Split(string(k), "\x1f") }

// Stored is everything a collection's tables hold for one record: its main
// row, and for each nested table, the rows nested under it. Only Encode and a
// shape's Group build one, so it holds a run for every nested table of its
// shape. [LAW:types-are-the-program]
type Stored struct {
	Cells  Cells
	nested [][]Cells
}

// Nested is the rows of the shape's i-th nested table under this record.
func (s Stored) Nested(i int) []Cells { return s.nested[i] }

// Equal reports whether two stored forms hold the same content: the same
// cells in the main row and in every nested row, in order. Encode puts nested
// rows in key order, so two encodings of one record are Equal.
// [LAW:one-source-of-truth] "the same record" is the same stored cells.
func (s Stored) Equal(other Stored) bool {
	return slices.Equal(s.Cells, other.Cells) &&
		slices.EqualFunc(s.nested, other.nested, func(a, b []Cells) bool { return slices.EqualFunc(a, b, slices.Equal[Cells]) })
}

// Orphan is a nested row whose parent is none of the main rows it was grouped
// with.
type Orphan struct {
	Table Shape
	Cells Cells
}

// Group is each main row as a stored form holding the nested rows that name it
// as their parent, in the order given, and the nested rows whose parent is none
// of them. nested holds one run per nested table of the shape, in its order.
func (t TableShape) Group(main []Cells, nested [][]Cells) (stored []Stored, orphans []Orphan) {
	if len(nested) != len(t.Nested) {
		panic(fmt.Sprintf("table %s: grouped with %d nested runs, its shape has %d", t.Main.Table, len(nested), len(t.Nested)))
	}
	stored = make([]Stored, len(main))
	at := make(map[RowKey]int, len(main))
	for i, cells := range main {
		stored[i] = Stored{Cells: cells, nested: make([][]Cells, len(t.Nested))}
		at[t.Main.KeyOf(cells)] = i
	}
	for n, rows := range nested {
		for _, cells := range rows {
			i, ok := at[t.Nested[n].ParentOf(cells)]
			if !ok {
				orphans = append(orphans, Orphan{Table: t.Nested[n], Cells: cells})
				continue
			}
			stored[i].nested[n] = append(stored[i].nested[n], cells)
		}
	}
	return stored, orphans
}

// Row is a stored record with its key.
type Row struct {
	Key RowKey
	Stored
}

// Values reads one stored row by column name, for a declaration's decode.
type Values struct {
	shape *Shape
	cells Cells
}

// Text is the named column's text; NULL reads as the empty text.
func (v Values) Text(column string) string {
	text, _ := v.cells[v.shape.index(column)].Value()
	return text
}

// Instant is the instant the named column spells.
func (v Values) Instant(column string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339Nano, v.Text(column))
	if err != nil {
		return time.Time{}, fmt.Errorf("%s.%s: %w", v.shape.Table, column, err)
	}
	return t, nil
}
