package store

import (
	"context"
	"strings"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/model"
)

// Every table a record collection declares has the three whole-row
// statements, so a declaration that keys on a column it never declares, or
// declares nothing outside its key, fails here and not at a store's first
// write of it.
func TestEveryDeclaredTableHasItsWholeRowStatements(t *testing.T) {
	t.Parallel()
	for _, c := range model.Declared().All() {
		shape := c.Shape()
		for _, table := range append([]model.Shape{shape.Main}, shape.Nested...) {
			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Errorf("table %s: %v", table.Table, r)
					}
				}()
				cellWrites(table)
			}()
		}
	}
}

// A key column the row's columns do not declare is refused when the
// statements are built.
func TestRowWritesRefuseAKeyColumnTheRowDoesNotDeclare(t *testing.T) {
	t.Parallel()
	defer func() {
		if r := recover(); r == nil || !strings.Contains(r.(string), `keys on column "c"`) {
			t.Errorf("rowWritesOf keyed on an undeclared column: refusal = %v, want one naming column c", r)
		}
	}()
	rowWritesOf("t", []column[string]{bind("c", func(k string) any { return k })},
		bind("a", func(row string) any { return row }))
}

// A table whose every column is in its key has an insert and a delete, and no
// in-place write: one key is one whole row there. Asking for one fails, naming
// the table, before any statement runs.
func TestATableWhollyKeyedHasNoInPlaceWrite(t *testing.T) {
	t.Parallel()
	w := rowWritesOf("pairs",
		[]column[[2]string]{bind("a", func(k [2]string) any { return k[0] }), bind("b", func(k [2]string) any { return k[1] })},
		bind("a", func(r [2]string) any { return r[0] }), bind("b", func(r [2]string) any { return r[1] }))
	err := w.updateRow(context.Background(), nil, [2]string{"x", "y"})
	if err == nil || !strings.Contains(err.Error(), "write pairs [x y]: the table has no column outside its key") {
		t.Fatalf("updateRow on a wholly keyed table = %v, want a refusal naming the table and the row", err)
	}
}
