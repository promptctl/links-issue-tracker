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
		"no expand named":                              {map[string]string{"00001_a.sql": "", "00002_contract_c.sql": "-- lit:contract\n"}, "expand=<version>"},
		"a malformed expand":                           {map[string]string{"00001_a.sql": "", "00002_contract_c.sql": "-- lit:contract expand=x\n"}, "expand=<version>"},
		"a misspelled declaration":                     {map[string]string{"00001_a.sql": "", "00002_contract_c.sql": "-- lit:contracts expand=1\n"}, "expand=<version>"},
		"an expand not below":                          {map[string]string{"00001_a.sql": "", "00002_contract_c.sql": "-- lit:contract expand=2\n"}, "not below the contract"},
		"an expand the registry lacks":                 {map[string]string{"00001_a.sql": "", "00003_contract_c.sql": "-- lit:contract expand=2\n"}, "does not hold"},
		"an expand that is a contract":                 {map[string]string{"00001_a.sql": "", "00002_contract_b.sql": "-- lit:contract expand=1\n", "00003_contract_c.sql": "-- lit:contract expand=2\n"}, "itself a contract"},
		"a contract that adds a column":                {map[string]string{"00001_a.sql": "", "00002_contract_c.sql": "-- lit:contract expand=1\n-- +goose Up\nALTER TABLE issues ADD COLUMN probe text;\n-- +goose Down\n"}, "adds a column"},
		"a contract that adds a column without COLUMN": {map[string]string{"00001_a.sql": "", "00002_contract_c.sql": "-- lit:contract expand=1\n-- +goose Up\nALTER TABLE issues\n  ADD probe text;\n-- +goose Down\n"}, "adds a column"},
		"a contract named so that declares nothing":    {map[string]string{"00001_a.sql": "", "00002_contract_c.sql": "--lit:contract expand=1\n"}, "does only one of the two"},
		"a declared contract not named so":             {map[string]string{"00001_a.sql": "", "00002_c.sql": "-- lit:contract expand=1\n"}, "does only one of the two"},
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
		"00002_contract_c.sql": "-- lit:contract expand=1\n-- +goose Up\n-- we add nothing a replay would reset\nUPDATE t SET v = '' WHERE v IS NULL;\nALTER TABLE t ADD CONSTRAINT t_v CHECK (v <> 'x');\nALTER TABLE t ADD UNIQUE KEY t_u (v);\nALTER TABLE t MODIFY v VARCHAR(8) NOT NULL;\n-- +goose Down\nALTER TABLE t ADD COLUMN whatever INT;\n",
	}))
	if err != nil {
		t.Fatalf("NewSet(a constraints-only contract) = %v", err)
	}
}
