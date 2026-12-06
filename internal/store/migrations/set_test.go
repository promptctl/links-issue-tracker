package migrations

import (
	"strings"
	"testing"
	"testing/fstest"
)

// set builds a registry of files named for their versions, each with body.
func set(files map[string]string) fstest.MapFS {
	fsys := fstest.MapFS{}
	for name, body := range files {
		fsys[name] = &fstest.MapFile{Data: []byte(body)}
	}
	return fsys
}

// A contract is read off its file's first line, and a store meets the lowest
// one above it first and is governed by the highest at or below it.
func TestASetReadsItsContracts(t *testing.T) {
	t.Parallel()
	s, err := NewSet(set(map[string]string{
		"00001_baseline.sql":   "-- +goose Up\n",
		"00002_expand.sql":     "-- +goose Up\n",
		"00003_contract_a.sql": "-- lit:contract expand=2\n-- +goose Up\n",
		"00004_expand.sql":     "-- +goose Up\n",
		"00005_contract_b.sql": "-- lit:contract expand=4\n-- +goose Up\n",
	}))
	if err != nil {
		t.Fatalf("NewSet = %v", err)
	}
	if got := s.Contracts(); len(got) != 2 || got[0] != (Contract{Version: 3, Expand: 2}) || got[1] != (Contract{Version: 5, Expand: 4}) {
		t.Fatalf("Contracts() = %v", got)
	}
	for applied, want := range map[int64]int64{1: 3, 2: 3, 3: 5, 4: 5} {
		if c, ok := s.Pending(applied); !ok || c.Version != want {
			t.Errorf("Pending(%d) = %v, %v; want %d", applied, c, ok, want)
		}
	}
	if _, ok := s.Pending(5); ok {
		t.Error("Pending(5) found a contract, want none above the last")
	}
	for applied, want := range map[int64]int64{3: 3, 4: 3, 5: 5} {
		if c, ok := s.Governing(applied); !ok || c.Version != want {
			t.Errorf("Governing(%d) = %v, %v; want %d", applied, c, ok, want)
		}
	}
	if _, ok := s.Governing(2); ok {
		t.Error("Governing(2) found a contract, want none at or below it")
	}
}

// A declaration is refused when it is not expand=<version>, when the expand
// is not below the contract, is not in the registry, or is itself a contract.
func TestASetRefusesABadContractDeclaration(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		files map[string]string
		want  string
	}{
		"an ordinary migration naming the store's write floor": {map[string]string{"00001_a.sql": "-- +goose Up\nINSERT INTO meta (meta_key, meta_value) VALUES ('min_writer_schema', '1');\n"}, "only the store writes"},
		"no expand named":                           {map[string]string{"00001_a.sql": "", "00002_contract_c.sql": "-- lit:contract\n"}, "expand=<version>"},
		"a malformed expand":                        {map[string]string{"00001_a.sql": "", "00002_contract_c.sql": "-- lit:contract expand=x\n"}, "expand=<version>"},
		"a misspelled declaration":                  {map[string]string{"00001_a.sql": "", "00002_contract_c.sql": "-- lit:contracts expand=1\n"}, "expand=<version>"},
		"an expand not below":                       {map[string]string{"00001_a.sql": "", "00002_contract_c.sql": "-- lit:contract expand=2\n"}, "not below the contract"},
		"an expand the registry lacks":              {map[string]string{"00001_a.sql": "", "00003_contract_c.sql": "-- lit:contract expand=2\n"}, "does not hold"},
		"an expand that is a contract":              {map[string]string{"00001_a.sql": "", "00002_contract_b.sql": "-- lit:contract expand=1\n", "00003_contract_c.sql": "-- lit:contract expand=2\n"}, "itself a contract"},
		"a contract named so that declares nothing": {map[string]string{"00001_a.sql": "", "00002_contract_c.sql": "--lit:contract expand=1\n"}, "does only one of the two"},
		"a declared contract not named so":          {map[string]string{"00001_a.sql": "", "00002_c.sql": "-- lit:contract expand=1\n"}, "does only one of the two"},
	} {
		if _, err := NewSet(set(tc.files)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: NewSet = %v, want refused with %q", name, err, tc.want)
		}
	}
}

// The shipped set is the embedded registry, and it declares every contract
// its files do.
func TestTheShippedSetIsTheEmbeddedRegistry(t *testing.T) {
	t.Parallel()
	embedded, err := Embedded()
	if err != nil {
		t.Fatal(err)
	}
	if got := Shipped().Registry().MaxVersion(); got != embedded.MaxVersion() {
		t.Fatalf("Shipped() reaches v%d, the embedded registry v%d", got, embedded.MaxVersion())
	}
}

// A contract that adds only constraints and indexes, with comments and a
// backfill, is admitted.
func TestASetAdmitsAContractOfConstraintsOnly(t *testing.T) {
	t.Parallel()
	_, err := NewSet(set(map[string]string{
		"00001_a.sql":          "",
		"00002_contract_c.sql": "-- lit:contract expand=1\n-- +goose Up\n-- we add nothing a replay would reset; ADD COLUMN in a comment is no statement\n-- +goose StatementBegin\nUPDATE t SET v = 'a;b' WHERE v IS NULL;\n-- +goose StatementEnd\nALTER TABLE `t` ADD CONSTRAINT t_v CHECK (v IS NOT NULL);\nALTER TABLE t ADD UNIQUE KEY t_u (v);\nCREATE INDEX t_i ON t (v);\n-- +goose Down\nALTER TABLE t ADD COLUMN whatever INT;\n",
	}))
	if err != nil {
		t.Fatalf("NewSet(a constraints-only contract) = %v", err)
	}
}

// A contract holds only constraint statements: every statement that adds,
// drops, renames or retypes a column, makes a table, changes more than one
// thing in one ALTER, or writes meta is refused, however it is spelled.
func TestAContractHoldsOnlyConstraintStatements(t *testing.T) {
	t.Parallel()
	for name, stmt := range map[string]string{
		"ADD COLUMN":                 "ALTER TABLE issues ADD COLUMN probe text",
		"ADD without COLUMN":         "ALTER TABLE issues\n  ADD probe text",
		"ADD of a backquoted column": "ALTER TABLE issues ADD `probe` text",
		"ADD of a column list":       "ALTER TABLE issues ADD (c INT, d INT)",
		"CHANGE":                     "ALTER TABLE issues CHANGE COLUMN a b INT",
		"RENAME":                     "ALTER TABLE issues RENAME COLUMN a TO b",
		"DROP":                       "ALTER TABLE issues DROP COLUMN a",
		"MODIFY":                     "ALTER TABLE issues MODIFY a BIGINT",
		"two specifications":         "ALTER TABLE issues ADD CONSTRAINT c CHECK (a > 0), ADD COLUMN d INT",
		"CREATE TABLE":               "CREATE TABLE t (id INT)",
		"an UPDATE of meta":          "UPDATE `meta` SET meta_value = '1' WHERE meta_key = 'x'",
	} {
		files := map[string]string{"00001_a.sql": "", "00002_contract_c.sql": "-- lit:contract expand=1\n-- +goose Up\n" + stmt + ";\n"}
		if _, err := NewSet(set(files)); err == nil || !strings.Contains(err.Error(), "no constraint statement") {
			t.Errorf("%s: NewSet = %v, want the statement refused", name, err)
		}
	}
}
