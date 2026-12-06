package migrations

import (
	"io/fs"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

// dir is a migration directory of the named files and contents.
func dir(files map[string]string) fstest.MapFS {
	fsys := fstest.MapFS{}
	for name, body := range files {
		fsys[name] = &fstest.MapFile{Data: []byte(body)}
	}
	return fsys
}

// names is the file names in fsys's top level.
func names(t *testing.T, fsys fs.FS) []string {
	t.Helper()
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, entry := range entries {
		out = append(out, entry.Name())
	}
	return out
}

// A set reads each contract with the expand it declares, keeps contracts out
// of its registry, and shows goose two directories that never overlap.
func TestASetReadsItsContractsApartFromTheForwardChain(t *testing.T) {
	t.Parallel()
	s, err := NewSet(dir(map[string]string{
		"00001_a.sql":          "-- +goose Up\n",
		"00002_b.sql":          "-- +goose Up\n",
		"00003_contract_b.sql": "-- lit:contract expand=2\n-- +goose Up\n",
		"00004_c.sql":          "-- +goose Up\n",
		"README.md":            "notes",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Contracts(); len(got) != 1 || got[0] != (Contract{Version: 3, Expand: 2, Name: "00003_contract_b.sql"}) {
		t.Fatalf("Contracts = %+v", got)
	}
	if got := s.Registry().MaxVersion(); got != 4 {
		t.Fatalf("the forward chain's max = %d, want 4", got)
	}
	for _, m := range s.Registry().Migrations() {
		if m.Version == 3 {
			t.Fatalf("the forward chain holds the contract: %+v", s.Registry().Migrations())
		}
	}
	if got := names(t, s.Forward()); !slices.Equal(got, []string{"00001_a.sql", "00002_b.sql", "00004_c.sql", "README.md"}) {
		t.Fatalf("Forward = %v", got)
	}
	if got := names(t, s.ContractFiles()); !slices.Equal(got, []string{"00003_contract_b.sql"}) {
		t.Fatalf("ContractFiles = %v", got)
	}
	if _, err := s.Forward().Open("00003_contract_b.sql"); err == nil {
		t.Fatal("the forward directory opens the contract")
	}
}

// A contract's name and declaration agree, and its declaration names a
// forward migration below it; anything else is refused, however misspelled.
func TestASetRefusesABadContract(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		files map[string]string
		want  string
	}{
		"a declared contract not named so":       {map[string]string{"00001_a.sql": "", "00002_b.sql": "-- lit:contract expand=1\n"}, "does only one of the two"},
		"a contract named so that declares none": {map[string]string{"00001_a.sql": "", "00002_contract_b.sql": "--lit:contract expand=1\n"}, "does only one of the two"},
		"a misspelled expand":                    {map[string]string{"00001_a.sql": "", "00002_contract_b.sql": "-- lit:contract expnad=1\n"}, "is not"},
		"no expand":                              {map[string]string{"00001_a.sql": "", "00002_contract_b.sql": "-- lit:contract\n"}, "is not"},
		"an expand above the contract":           {map[string]string{"00001_a.sql": "", "00002_contract_b.sql": "-- lit:contract expand=3\n", "00003_c.sql": ""}, "not a forward migration below it"},
		"an expand not in the registry":          {map[string]string{"00001_a.sql": "", "00003_contract_b.sql": "-- lit:contract expand=2\n"}, "not a forward migration below it"},
		"an expand that is a contract":           {map[string]string{"00001_a.sql": "", "00002_contract_b.sql": "-- lit:contract expand=1\n", "00003_contract_c.sql": "-- lit:contract expand=2\n"}, "not a forward migration below it"},
		"a contract sharing a forward version":   {map[string]string{"00001_a.sql": "", "00002_b.sql": "", "00002_contract_b.sql": "-- lit:contract expand=1\n"}, "claimed by both"},
		"only contracts":                         {map[string]string{"00002_contract_b.sql": "-- lit:contract expand=1\n"}, "registry is empty"},
	} {
		if _, err := NewSet(dir(tc.files)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: NewSet = %v, want refused with %q", name, err, tc.want)
		}
	}
}

// The shipped set reads.
func TestTheShippedSetReads(t *testing.T) {
	t.Parallel()
	if Shipped().IsZero() {
		t.Fatal("the shipped set is the zero Set")
	}
}
