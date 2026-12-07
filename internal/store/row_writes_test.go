package store

import (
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

// A declaration the statements cannot serve is refused when it is built.
func TestRowWritesRefuseADeclarationTheyCannotServe(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		columns, key  []string
		wantInRefusal string
	}{
		{"every column in the key", []string{"a", "b"}, []string{"a", "b"}, "no column outside its key"},
		{"a key column not declared", []string{"a", "b"}, []string{"c"}, `column "c"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				r := recover()
				if r == nil || !strings.Contains(r.(string), tc.wantInRefusal) {
					t.Errorf("rowWritesOf(%v, key %v) refusal = %v, want one naming %q", tc.columns, tc.key, r, tc.wantInRefusal)
				}
			}()
			rowWritesOf("t", tc.columns, tc.key, func(row []any) []any { return row })
		})
	}
}
