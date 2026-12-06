package model_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/model/recordstest"
)

func TestEveryDeclarationHasAnExample(t *testing.T) {
	recordstest.Check(t)
}

// Every collection an Export carries is either one the paths name directly
// (issues, relations, labels) or reached by exactly one declaration, under the
// name its JSON carries it by. A collection added to Export with no
// declaration fails here, before any path can drop it.
func TestEveryExportCollectionIsDeclared(t *testing.T) {
	named := map[string]bool{"issues": true, "relations": true, "labels": true}
	declared := map[string]int{}
	for _, c := range model.Declared().All() {
		declared[c.Name()]++
	}
	exportType := reflect.TypeFor[model.Export]()
	seen := map[string]bool{}
	for field := range exportType.Fields() {
		if field.Type.Kind() != reflect.Slice || !field.IsExported() {
			continue
		}
		name := strings.Split(field.Tag.Get("json"), ",")[0]
		seen[name] = true
		switch {
		case named[name] && declared[name] > 0:
			t.Errorf("Export.%s is named by the paths and also declared", field.Name)
		case named[name]:
		case declared[name] != 1:
			t.Errorf("Export.%s (json %q) is reached by %d declarations, want 1", field.Name, name, declared[name])
		}
	}
	for name := range declared {
		if !seen[name] {
			t.Errorf("declaration %s names no collection Export carries", name)
		}
	}
}

// A row encoded to its columns and decoded back holds the same content — the
// same stored form, whatever order its nested rows came in — and its cells fit
// its table: one per column, NULL only where the column admits it, and a
// nested row's parent cell holding its main row's key.
func TestRecordsRoundTripThroughTheirColumns(t *testing.T) {
	for _, c := range model.Declared().All() {
		t.Run(c.Name(), func(t *testing.T) {
			want := recordstest.For(t, c).Rows(model.Export{}, "rt", "owner-1", 3)
			rows, err := c.Rows(want)
			if err != nil {
				t.Fatalf("Rows() error = %v", err)
			}
			shape := c.Shape()
			stored := make([]model.Stored, len(rows))
			for i, row := range rows {
				checkCells(t, shape.Main, row.Cells)
				for n, nested := range shape.Nested {
					for _, cells := range row.Nested(n) {
						checkCells(t, nested, cells)
						parent, _ := cells[0].Value()
						if model.RowKey(parent) != row.Key {
							t.Errorf("%s row's parent is %q, want its main row's key %q", nested.Table, parent, row.Key)
						}
					}
				}
				stored[i] = row.Stored
			}
			got, err := c.Put(model.Export{}, stored)
			if err != nil {
				t.Fatalf("Put() error = %v", err)
			}
			if again := storedForms(t, c, got); !reflect.DeepEqual(again, stored) {
				t.Fatalf("decoded rows store as %+v\nwant %+v", again, stored)
			}
			mains := make([]model.Cells, len(stored))
			backward := make([][]model.Cells, len(shape.Nested))
			for i, s := range stored {
				mains[i] = s.Cells
				for n := range shape.Nested {
					backward[n] = append(backward[n], s.Nested(n)...)
				}
			}
			for _, rows := range backward {
				slices.Reverse(rows)
			}
			reordered, _ := shape.Group(mains, backward)
			got, err = c.Put(model.Export{}, reordered)
			if err != nil {
				t.Fatalf("Put(reordered) error = %v", err)
			}
			if again := storedForms(t, c, got); !reflect.DeepEqual(again, stored) {
				t.Fatalf("rows whose nested rows came in reverse store as %+v\nwant %+v", again, stored)
			}
		})
	}
}

// storedForms is c's rows in e, as stored.
func storedForms(t *testing.T, c model.Collection, e model.Export) []model.Stored {
	t.Helper()
	rows, err := c.Rows(e)
	if err != nil {
		t.Fatalf("Rows() error = %v", err)
	}
	out := make([]model.Stored, len(rows))
	for i, row := range rows {
		out[i] = row.Stored
	}
	return out
}

func checkCells(t *testing.T, shape model.Shape, cells model.Cells) {
	t.Helper()
	if len(cells) != len(shape.Columns) {
		t.Fatalf("%s row has %d cells, want %d", shape.Table, len(cells), len(shape.Columns))
	}
	for i, column := range shape.Columns {
		if _, valid := cells[i].Value(); !valid && column.Kind != model.NullableTextColumn {
			t.Errorf("%s.%s is NULL in a column that admits none", shape.Table, column.Name)
		}
	}
}

// An export carries a collection exactly from the collection's Since on; at a
// version that carries it, an empty list is no rows, not "not carried".
func TestDecodeCarriesWhatTheVersionCarries(t *testing.T) {
	for _, c := range model.Declared().All() {
		for version := 1; version <= model.ExportVersion; version++ {
			var e model.Export
			doc := fmt.Sprintf(`{"version":%d,%q:[]}`, version, c.Name())
			if err := json.Unmarshal([]byte(doc), &e); err != nil {
				t.Fatalf("Unmarshal(%s) error = %v", doc, err)
			}
			if got, want := e.Carries(c), version >= c.Since(); got != want {
				t.Errorf("version %d carries %s = %v, want %v", version, c.Name(), got, want)
			}
		}
		if !(model.Export{}).Carries(c) {
			t.Errorf("an export a store built does not carry %s", c.Name())
		}
	}
}

// A file a newer lit wrote may carry collections this one does not declare, so
// decoding it is refused, never read as the current format.
func TestDecodeRefusesANewerFormat(t *testing.T) {
	var e model.Export
	doc := fmt.Sprintf(`{"version":%d}`, model.ExportVersion+1)
	if err := json.Unmarshal([]byte(doc), &e); err == nil || !strings.Contains(err.Error(), "newer than this lit reads") {
		t.Fatalf("Unmarshal(%s) error = %v, want a refusal naming the newer format", doc, err)
	}
}

// A store-wide declaration states its tie and its restore rule, and one
// missing either fails where it is declared, not in the first merge or
// restore that reaches the rule.
func TestStoreWideRefusesAMissingRule(t *testing.T) {
	for name, declare := range map[string]func(){
		"no tie":          func() { model.Purges().Restated(model.Tie[model.Purge]{}, model.UnionWithHeld) },
		"no restore rule": func() { model.Purges().Restated(model.Conflicting[model.Purge](), 0) },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("declared without panicking")
				}
			}()
			declare()
		})
	}
	model.Purges().Restated(model.Conflicting[model.Purge](), model.ReplaceWhenCarried)
}

// Decoding reads every field an export carries, so a field added to Export is
// decoded with no list to extend.
func TestDecodeKeepsEveryField(t *testing.T) {
	want := recordstest.Filled(t, model.Export{Version: model.ExportVersion, WorkspaceID: "ws", ExportedAt: recordstest.At}, "dec", "owner-1", 2)
	data, err := json.Marshal(want)
	if err != nil {
		t.Fatalf("Marshal() error = %v", err)
	}
	var got model.Export
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("decoded = %+v\nwant %+v", got, want)
	}
}

// A purge cuts every owned collection's rows of the purged issue, and no other.
func TestApplyPurgesCutsEveryOwnedCollection(t *testing.T) {
	gone := model.Issue{ID: "gone", CreatedAt: recordstest.At}
	kept := model.Issue{ID: "kept", CreatedAt: recordstest.At}
	for _, c := range model.Declared().Owned() {
		t.Run(c.Name(), func(t *testing.T) {
			example := recordstest.For(t, c)
			goneRows := mustRows(t, c, example.Rows(model.Export{}, "gone", gone.ID, 2))
			keptRows := mustRows(t, c, example.Rows(model.Export{}, "kept", kept.ID, 2))
			var both []model.Stored
			for _, row := range append(goneRows, keptRows...) {
				both = append(both, row.Stored)
			}
			in, err := c.Put(model.Export{Issues: []model.Issue{gone, kept}}, both)
			if err != nil {
				t.Fatalf("Put() error = %v", err)
			}
			out := model.Declared().ApplyPurges(in, []model.Purge{{IssueID: gone.ID, IssueCreatedAt: gone.CreatedAt}})
			got := mustRows(t, c, out)
			if !slices.EqualFunc(got, keptRows, func(a, b model.Row) bool { return reflect.DeepEqual(a, b) }) {
				t.Fatalf("after the purge %s holds %d rows, want the %d of the kept issue", c.Name(), len(got), len(keptRows))
			}
		})
	}
}

// The rules the project config's applies declare, proved on the purge
// collection restated under them.
func TestStrictRulesConflictKeepAndLeave(t *testing.T) {
	strict := recordstest.Strict()
	purges := model.Purges()
	example := recordstest.For(t, purges)
	held := example.Rows(model.Export{}, "p", "", 2)
	variant := example.Variant(model.Export{}, "p", "")
	others := example.Rows(model.Export{}, "q", "", 1)

	t.Run("a merge reports one key held with different content", func(t *testing.T) {
		var merged model.Export
		conflicts := strict.MergeStoreWide(&merged, model.Export{}, held, variant)
		want := []model.Conflict{{Collection: "purges", Key: mustRows(t, purges, variant)[0].Key.Parts()}}
		if !reflect.DeepEqual(conflicts, want) {
			t.Fatalf("conflicts = %v, want %v", conflicts, want)
		}
		if declared := model.Declared().MergeStoreWide(&model.Export{}, model.Export{}, held, variant); len(declared) != 0 {
			t.Fatalf("the declared purges conflict: %v", declared)
		}
	})
	t.Run("a take keeps the discarded side's rows", func(t *testing.T) {
		got, err := strict.Take(others, held)
		if err != nil {
			t.Fatalf("Take() error = %v", err)
		}
		if len(got.Purges) != len(held.Purges)+len(others.Purges) {
			t.Fatalf("take holds %d purge records, want %d", len(got.Purges), len(held.Purges)+len(others.Purges))
		}
	})
	t.Run("a restore from an export that does not carry them leaves them", func(t *testing.T) {
		var old model.Export
		if err := json.Unmarshal([]byte(fmt.Sprintf(`{"version":%d}`, purges.Since()-1)), &old); err != nil {
			t.Fatal(err)
		}
		landed, kept, err := strict.Restore(old, held)
		if err != nil {
			t.Fatalf("Restore() error = %v", err)
		}
		if !reflect.DeepEqual(landed.Purges, held.Purges) || len(kept) != 1 || kept[0].Name() != "purges" {
			t.Fatalf("landed %v, kept %v; want the held records, kept [purges]", landed.Purges, kept)
		}
		if landed, kept, err = strict.Restore(others, held); err != nil {
			t.Fatalf("Restore() error = %v", err)
		}
		if !reflect.DeepEqual(landed.Purges, others.Purges) || len(kept) != 0 {
			t.Fatalf("landed %v, kept %v; want the export's records, kept none", landed.Purges, kept)
		}
	})
	t.Run("a take and a count of what it carries refuse one key held with different content, and yield nothing else", func(t *testing.T) {
		var refusal model.RecordConflictError
		taken, err := strict.Take(variant, held)
		if !errors.As(err, &refusal) || len(refusal.Conflicts) != 1 {
			t.Fatalf("Take() error = %v, want one record conflict", err)
		}
		if !reflect.DeepEqual(taken, model.Export{}) {
			t.Fatalf("a refused Take() returned %+v beside its error, want nothing", taken)
		}
		counts, err := strict.Missing(held, variant)
		if !errors.As(err, &refusal) || len(refusal.Conflicts) != 1 {
			t.Fatalf("Missing() error = %v, want one record conflict", err)
		}
		if counts != nil {
			t.Fatalf("a refused Missing() returned %v beside its error, want nothing", counts)
		}
	})
}

// What a take would carry is what the take itself lands beyond the side it
// adopts: under the declared purges a key both sides hold counts when the
// held record is the earlier, which the take keeps, and not when the adopted
// side's is.
func TestMissingCountsWhatTheTakeLands(t *testing.T) {
	purges := model.Purges()
	example := recordstest.For(t, purges)
	held := example.Rows(model.Export{}, "p", "", 2)
	earlier := example.Variant(model.Export{}, "p", "")
	for _, tc := range []struct {
		name        string
		held, there model.Export
		want        int
	}{
		{"the adopted side's record is the earlier", held, earlier, 1},
		{"the held record is the earlier", earlier, held, 1},
		{"the adopted side holds every key with the held content", earlier, earlier, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			counts, err := model.Declared().Missing(tc.held, tc.there)
			if err != nil {
				t.Fatalf("Missing() error = %v", err)
			}
			taken, err := model.Declared().Take(tc.there, tc.held)
			if err != nil {
				t.Fatalf("Take() error = %v", err)
			}
			if counts[purges.Name()] != tc.want {
				t.Fatalf("missing = %d, want %d; the take lands %v over %v", counts[purges.Name()], tc.want, taken.Purges, tc.there.Purges)
			}
		})
	}
}

func mustRows(t *testing.T, c model.Collection, e model.Export) []model.Row {
	t.Helper()
	rows, err := c.Rows(e)
	if err != nil {
		t.Fatalf("Rows() error = %v", err)
	}
	return rows
}

// An event's changes pass the events declaration on the way into any table, in
// either engine: a change naming no field, and a second change to one field
// (the change table's key), are refused there.
func TestEventChangesPassTheDeclaration(t *testing.T) {
	event := func(fields ...string) model.IssueEvent {
		e := model.IssueEvent{ID: "evt-1", IssueID: "owner-1", Action: "updated", CreatedAt: recordstest.At}
		for _, field := range fields {
			e.Changes = append(e.Changes, model.FieldChange{Field: field, To: "x"})
		}
		return e
	}
	for name, tc := range map[string]struct {
		event model.IssueEvent
		want  string
	}{
		"a change naming no field": {event("title", " "), "field name cannot be empty"},
		"one field changed twice":  {event("title", "priority", "title"), `field "title" changes twice`},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := model.Events().File(tc.event); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("File() error = %v, want one naming %q", err, tc.want)
			}
		})
	}
	if _, err := model.Events().File(event("title", "priority")); err != nil {
		t.Fatalf("File() of distinct fields error = %v", err)
	}
}
