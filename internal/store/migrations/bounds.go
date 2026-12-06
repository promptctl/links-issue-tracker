package migrations

import (
	"cmp"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// Baseline is the schema version 00001_baseline.sql stamps. A pre-goose
// workspace already at the baseline shape is adopted by recording this version
// without re-running the CREATE TABLEs.
//
// [LAW:one-source-of-truth] The baseline is a property of the embedded registry
// (it is the lowest version in FS), not a parallel constant maintained in
// consumer packages. Code that needs "what is the baseline" reads it here.
const Baseline int64 = 1

// ParseVersion extracts the leading numeric version from a goose migration
// filename (e.g. "00002_add_foo.sql" -> 2). Returns false for any name that
// does not begin with `<digits>_` naming a version of at least 1.
//
// [LAW:types-are-the-program] The accept-shape is exact: a non-empty prefix
// of ASCII digits followed by '_', naming a number goose accepts as a version
// (its NumericComponent refuses anything below 1). fmt.Sscanf("%d") would have accepted
// leading whitespace, signs, or strings like "00001a" (which it would parse
// as 1, leaving "a" unread); strconv.ParseInt on a digit-validated substring
// rejects every shape the producer (goose, by convention) does not emit.
func ParseVersion(name string) (int64, bool) {
	base := filepath.Base(name)
	idx := strings.IndexByte(base, '_')
	if idx <= 0 {
		return 0, false
	}
	digits := base[:idx]
	for i := 0; i < len(digits); i++ {
		if digits[i] < '0' || digits[i] > '9' {
			return 0, false
		}
	}
	version, err := strconv.ParseInt(digits, 10, 64)
	if err != nil || version < 1 {
		return 0, false
	}
	return version, true
}

// Migration is one registry file: the goose version its name begins with, and
// the name.
type Migration struct {
	Version int64
	Name    string
}

// Registry is a migration registry: every *.sql file in its directory, each
// with the version its name begins with, in strictly ascending version order.
// It holds at least one migration.
//
// [LAW:parse-dont-validate] ParseRegistry is the only constructor, so a
// Registry is proof the registry rule held; nothing that holds one re-applies it.
// The zero Registry holds no migrations and is not a registry.
type Registry struct {
	migrations []Migration
	contracts  []Migration
}

// contractMark follows the version in a contract migration's file name,
// `<version>_contract_<name>.sql`.
const contractMark = "contract_"

// IsContractName reports whether name is a contract migration's file name:
// a version, then `_contract_`. A contract is applied apart from the forward
// chain (Set), so its name alone sorts it out of the registry's migrations.
func IsContractName(name string) bool {
	base := filepath.Base(name)
	idx := strings.IndexByte(base, '_')
	return idx > 0 && strings.HasPrefix(base[idx+1:], contractMark)
}

// ParseRegistry applies the registry rule to the file names in a migration
// directory: the *.sql files are the migrations, every one begins with a
// version, no two share a version, and at least one is a forward migration.
// A file named as a contract (IsContractName) is one of the registry's
// contracts, not one of its migrations: the migrations are the forward chain
// every open applies, and every version, schema maximum and ceiling read off
// a Registry is the forward chain's. A contract shares the forward chain's
// version space, so no contract and forward migration share a version either.
// Other files (README.md, Go sources) are not migrations.
//
// [LAW:one-source-of-truth] The one statement of the rule. The embedded
// registry and a release tag's registry (tools/schema-release-check) are both
// read through it, and it refuses every registry goose's provider refuses
// (version below 1, a version claimed twice), so no registry it accepts fails
// to open.
func ParseRegistry(names []string) (Registry, error) {
	var all []Migration
	for _, name := range names {
		if !strings.HasSuffix(name, ".sql") {
			continue
		}
		v, ok := ParseVersion(name)
		if !ok {
			return Registry{}, fmt.Errorf("migration file %q does not begin with a version (a number of at least 1, then '_')", name)
		}
		all = append(all, Migration{Version: v, Name: name})
	}
	slices.SortFunc(all, func(a, b Migration) int {
		return cmp.Or(cmp.Compare(a.Version, b.Version), strings.Compare(a.Name, b.Name))
	})
	for i := 1; i < len(all); i++ {
		if all[i].Version == all[i-1].Version {
			return Registry{}, fmt.Errorf("migration version %d is claimed by both %q and %q", all[i].Version, all[i-1].Name, all[i].Name)
		}
	}
	var registry Registry
	for _, m := range all {
		if IsContractName(m.Name) {
			registry.contracts = append(registry.contracts, m)
		} else {
			registry.migrations = append(registry.migrations, m)
		}
	}
	if len(registry.migrations) == 0 {
		return Registry{}, errors.New("migration registry is empty: it holds no forward migration")
	}
	return registry, nil
}

// Embedded is the registry FS embeds: the one the runner applies.
func Embedded() (Registry, error) {
	entries, err := FS.ReadDir(".")
	if err != nil {
		return Registry{}, fmt.Errorf("read migration registry: %w", err)
	}
	names := make([]string, len(entries))
	for i, entry := range entries {
		names[i] = entry.Name()
	}
	return ParseRegistry(names)
}

// Migrations is every forward migration in the registry, in ascending
// version order.
func (r Registry) Migrations() []Migration {
	return slices.Clone(r.migrations)
}

// Contracts is every contract migration in the registry, in ascending version
// order.
func (r Registry) Contracts() []Migration {
	return slices.Clone(r.contracts)
}

// Files is every migration file in the registry, forward and contract, in
// ascending version order: what a check about the files themselves (a
// released file's frozen Up, a Down section, a reused version) reads, where
// Migrations is the schema.
func (r Registry) Files() []Migration {
	files := append(slices.Clone(r.migrations), r.contracts...)
	slices.SortFunc(files, func(a, b Migration) int { return cmp.Compare(a.Version, b.Version) })
	return files
}

// MaxVersion is the highest version in the registry.
func (r Registry) MaxVersion() int64 {
	return r.migrations[len(r.migrations)-1].Version
}

// VersionOf is the version of the migration named name: its file name less
// the version and ".sql" (00012_config_applies.sql is "config_applies").
// [LAW:one-source-of-truth] the file name holds the number, so code gating on
// a migration names it and never restates the number a rebase can renumber.
func (r Registry) VersionOf(name string) (int64, error) {
	for _, m := range r.migrations {
		_, rest, _ := strings.Cut(m.Name, "_")
		if strings.TrimSuffix(rest, ".sql") == name {
			return m.Version, nil
		}
	}
	return 0, fmt.Errorf("no migration named %q in the registry", name)
}

// MaxVersion returns the highest version in the embedded registry. It bounds
// "pending" without touching the database and bounds "schema support" for
// internal/version without hand-maintaining a constant.
//
// [LAW:one-source-of-truth] Adding a migration changes this return value
// automatically; no parallel constant elsewhere to forget.
func MaxVersion() (int64, error) {
	r, err := Embedded()
	if err != nil {
		return 0, err
	}
	return r.MaxVersion(), nil
}

// BaselineFileName is the registry file whose version is Baseline.
func BaselineFileName() (string, error) {
	r, err := Embedded()
	if err != nil {
		return "", err
	}
	for _, m := range r.migrations {
		if m.Version == Baseline {
			return m.Name, nil
		}
	}
	return "", fmt.Errorf("no baseline migration (v%d) found in registry", Baseline)
}
