package merge

import (
	"reflect"
	"slices"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/model/recordstest"
)

// recordsSides is a base holding one ticket both sides keep unchanged, so the
// merge admits every side's rows of it, with each side's export built by fill.
func recordsSides(t *testing.T, fill func(e model.Export, side string) model.Export) (base, local, remote model.Export) {
	t.Helper()
	ticket := issueWithStatus(t, model.Issue{ID: "owner-1", Title: "owner", IssueType: "task", CreatedAt: recordstest.At, UpdatedAt: recordstest.At}, "open")
	empty := model.Export{Issues: []model.Issue{ticket}}
	return fill(empty, "base"), fill(empty, "local"), fill(empty, "remote")
}

func keysOf(t *testing.T, c model.Collection, exports ...model.Export) []model.RowKey {
	t.Helper()
	var keys []model.RowKey
	for _, e := range exports {
		rows, err := c.Rows(e)
		if err != nil {
			t.Fatalf("%s: Rows() error = %v", c.Name(), err)
		}
		for _, row := range rows {
			if !slices.Contains(keys, row.Key) {
				keys = append(keys, row.Key)
			}
		}
	}
	slices.Sort(keys)
	return keys
}

// A merge carries every declared collection: what the base held and what each
// side added, every row once.
func TestThreeWayCarriesEveryRecordCollection(t *testing.T) {
	for _, c := range model.Declared().All() {
		t.Run(c.Name(), func(t *testing.T) {
			example := recordstest.For(t, c)
			base, local, remote := recordsSides(t, func(e model.Export, side string) model.Export {
				rows := example.Rows(e, "base", "owner-1", 2)
				if side != "base" {
					rows = withRowsOf(t, c, rows, example.Rows(e, side, "owner-1", 2))
				}
				return rows
			})
			result := mustThreeWay(t, model.Declared(), base, local, remote)
			merged, ok := result.Settled()
			if !ok {
				t.Fatalf("merge did not settle: %+v", result)
			}
			if got, want := keysOf(t, c, merged), keysOf(t, c, base, local, remote); !slices.Equal(got, want) {
				t.Fatalf("collection %q: merge holds %d row(s) %v, want %d %v", c.Name(), len(got), got, len(want), want)
			}
		})
	}
}

// A record of a kept ticket that one side deleted since the base — a removed
// comment — stays deleted, whichever side deleted it: the side that merely
// kept it does not bring it back.
func TestThreeWayKeepsAnOwnedRecordDeletedOnOneSideDeleted(t *testing.T) {
	for _, c := range model.Declared().Owned() {
		for _, deleter := range []string{"local", "remote"} {
			t.Run(c.Name()+"/"+deleter, func(t *testing.T) {
				example := recordstest.For(t, c)
				var deleted model.RowKey
				base, local, remote := recordsSides(t, func(e model.Export, side string) model.Export {
					rows := example.Rows(e, "base", "owner-1", 2)
					stored := storedRows(t, c, rows)
					deleted = c.Shape().Main.KeyOf(stored[0].Cells)
					if side != deleter {
						return rows
					}
					out, err := c.Put(e, stored[1:])
					if err != nil {
						t.Fatalf("Put() error = %v", err)
					}
					return out
				})
				merged, ok := mustThreeWay(t, model.Declared(), base, local, remote).Settled()
				if !ok {
					t.Fatal("merge did not settle")
				}
				if got := keysOf(t, c, merged); slices.Contains(got, deleted) || len(got) != 1 {
					t.Fatalf("collection %q: merge holds %v, want the one row %s did not delete", c.Name(), got, deleter)
				}
			})
		}
	}
}

// withRowsOf is into holding its own rows of c and from's, through c's encode
// and decode, so the test names no collection.
func withRowsOf(t *testing.T, c model.Collection, into, from model.Export) model.Export {
	t.Helper()
	out, err := c.Put(into, append(storedRows(t, c, into), storedRows(t, c, from)...))
	if err != nil {
		t.Fatalf("%s: Put() error = %v", c.Name(), err)
	}
	return out
}

// conflictingCollections is every declared collection whose tie is
// Conflicting: one key held with different content is a conflict there, and
// every other collection settles it.
func conflictingCollections() []model.Collection {
	return []model.Collection{model.ConfigApplies()}
}

// One key the two sides hold with different content: an owned collection keeps
// the remote's row; a store-wide one whose tie settles keeps the row its tie
// picks, and reports no conflict.
func TestThreeWaySettlesASharedKeyByTheDeclaredRule(t *testing.T) {
	for _, c := range model.Declared().All() {
		if slices.ContainsFunc(conflictingCollections(), func(x model.Collection) bool { return x.Name() == c.Name() }) {
			continue
		}
		t.Run(c.Name(), func(t *testing.T) {
			example := recordstest.For(t, c)
			base, local, remote := recordsSides(t, func(e model.Export, side string) model.Export {
				switch side {
				case "local":
					return example.Rows(e, "shared", "owner-1", 1)
				case "remote":
					return example.Variant(e, "shared", "owner-1")
				}
				return e
			})
			result := mustThreeWay(t, model.Declared(), base, local, remote)
			if len(result.Conflicts) != 0 {
				t.Fatalf("collection %q: conflicts %v under its declared tie", c.Name(), result.Conflicts)
			}
			merged, _ := result.Settled()
			got := storedRows(t, c, merged)
			if len(got) != 1 {
				t.Fatalf("collection %q: merge holds %d rows of the shared key, want 1", c.Name(), len(got))
			}
			localRow, remoteRow := storedRows(t, c, local)[0], storedRows(t, c, remote)[0]
			if !reflect.DeepEqual(got[0], localRow) && !reflect.DeepEqual(got[0], remoteRow) {
				t.Fatalf("collection %q: merge holds a row neither side held", c.Name())
			}
			if isOwned(c) && !reflect.DeepEqual(got[0], remoteRow) {
				t.Fatalf("collection %q: merge kept the local row of a shared key, want the remote's", c.Name())
			}
		})
	}
}

// Under a Conflicting tie, as the config applies declare, one key held with
// different content withholds the export and names the key; nothing silently
// keeps one side's row.
func TestConflictsWithholdTheExport(t *testing.T) {
	for _, c := range conflictingCollections() {
		t.Run(c.Name(), func(t *testing.T) {
			example := recordstest.For(t, c)
			base, local, remote := recordsSides(t, func(e model.Export, side string) model.Export {
				switch side {
				case "local":
					return example.Rows(e, "shared", "owner-1", 1)
				case "remote":
					return example.Variant(e, "shared", "owner-1")
				}
				return e
			})
			result := mustThreeWay(t, model.Declared(), base, local, remote)
			want := []model.Conflict{{Collection: c.Name(), Key: storedKeys(t, c, local)[0].Parts()}}
			if !reflect.DeepEqual(result.Conflicts, want) {
				t.Fatalf("conflicts = %v, want %v", result.Conflicts, want)
			}
			if _, ok := result.Settled(); ok {
				t.Fatal("Settled() handed out an export with a conflict")
			}
			if _, ok := result.Provisional(); ok {
				t.Fatal("Provisional() handed out an export with a conflict")
			}
		})
	}
}

func storedRows(t *testing.T, c model.Collection, e model.Export) []model.Stored {
	t.Helper()
	rows, err := c.Rows(e)
	if err != nil {
		t.Fatalf("%s: Rows() error = %v", c.Name(), err)
	}
	out := make([]model.Stored, len(rows))
	for i, row := range rows {
		out[i] = row.Stored
	}
	return out
}

func storedKeys(t *testing.T, c model.Collection, e model.Export) []model.RowKey {
	t.Helper()
	rows, err := c.Rows(e)
	if err != nil {
		t.Fatalf("%s: Rows() error = %v", c.Name(), err)
	}
	out := make([]model.RowKey, len(rows))
	for i, row := range rows {
		out[i] = row.Key
	}
	return out
}

func isOwned(c model.Collection) bool {
	return slices.ContainsFunc(model.Declared().Owned(), func(o model.OwnedCollection) bool { return o.Name() == c.Name() })
}
