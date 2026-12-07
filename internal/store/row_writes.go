package store

import (
	"slices"
	"strings"
)

// writeColumn is a column a whole-row writer names, and the expression its
// value binds through ("?", or one that normalizes it on the way in).
type writeColumn struct{ name, bind string }

// plainColumns are columns whose values bind as given.
func plainColumns(names ...string) []writeColumn {
	columns := make([]writeColumn, len(names))
	for i, name := range names {
		columns[i] = writeColumn{name: name, bind: "?"}
	}
	return columns
}

// rowWrites are a hand-written table's two whole-row writers, both built from
// one column list whose first keys columns are the table's primary key: the
// insert, and the in-place write of every other column of the row the key
// names, which leaves a column it does not name (one a newer schema added) as
// it stands. A row's value tuple, in the list's order, fills either.
// [LAW:one-source-of-truth] a table's columns are stated once for both.
type rowWrites struct {
	insert, update string
	keys           int
}

func rowWritesOf(table string, keys int, columns []writeColumn) rowWrites {
	names := make([]string, len(columns))
	binds := make([]string, len(columns))
	for i, c := range columns {
		names[i], binds[i] = c.name, c.bind
	}
	sets := make([]string, 0, len(columns)-keys)
	for _, c := range columns[keys:] {
		sets = append(sets, c.name+" = "+c.bind)
	}
	where := make([]string, keys)
	for i, c := range columns[:keys] {
		where[i] = c.name + " = " + c.bind
	}
	return rowWrites{
		insert: "INSERT INTO " + table + "(" + strings.Join(names, ", ") + ") VALUES (" + strings.Join(binds, ", ") + ")",
		update: "UPDATE " + table + " SET " + strings.Join(sets, ", ") + " WHERE " + strings.Join(where, " AND "),
		keys:   keys,
	}
}

// updateArgs orders a row's value tuple for update: the non-key values the SET
// binds, then the key values the WHERE binds.
func (w rowWrites) updateArgs(values []any) []any {
	return append(slices.Clone(values[w.keys:]), values[:w.keys]...)
}
