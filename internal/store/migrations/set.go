package migrations

import (
	"bufio"
	"bytes"
	"fmt"
	"io/fs"
	"path"
	"strconv"
	"strings"
	"sync"
)

// contractDeclaration begins the first line of every contract migration:
// `-- lit:contract expand=<version>`, naming the forward migration whose new
// shape the contract enforces.
const contractDeclaration = "-- lit:contract"

// Contract is a contract migration: its own version, the version of the
// expand it contracts, the minimum writer schema of a store holding it (the
// highest expand any contract at or below it declares), and its file's name. Its version is its identity in
// the forward chain's version space ("schema N"), though no open applies it:
// a contract reaches a store apart from the forward chain (internal/store,
// schema_contract.go).
type Contract struct {
	Version         int64
	Expand          int64
	MinWriterSchema int64
	Name            string
}

// Set is a migration directory read whole: its registry (the forward chain
// every open applies, ParseRegistry) and its contracts, each with the expand
// it declares. [LAW:parse-dont-validate] NewSet is the only constructor, so a
// Set is proof every contract's declaration held; the zero Set is none.
type Set struct {
	fsys      fs.FS
	registry  Registry
	contracts []Contract
}

// NewSet reads the migration directory fsys. A file named as a contract
// (IsContractName) declares its expand on its first line, and a file that
// declares one is named as one: a misspelling in either reads as the two
// disagreeing, never as an ordinary migration every open applies.
// [LAW:no-silent-failure] A declaration names an expand that is a forward
// migration below the contract and that no other contract names; anything
// else is refused.
func NewSet(fsys fs.FS) (Set, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return Set{}, fmt.Errorf("read migration registry: %w", err)
	}
	names := make([]string, len(entries))
	for i, entry := range entries {
		names[i] = entry.Name()
	}
	registry, err := ParseRegistry(names)
	if err != nil {
		return Set{}, err
	}
	forward := map[int64]bool{}
	for _, m := range registry.Migrations() {
		forward[m.Version] = true
	}
	set := Set{fsys: fsys, registry: registry}
	contracted := map[int64]string{}
	var minWriter int64
	for _, m := range append(registry.Migrations(), registry.Contracts()...) {
		data, err := fs.ReadFile(fsys, m.Name)
		if err != nil {
			return Set{}, fmt.Errorf("read migration %q: %w", m.Name, err)
		}
		expand, declared, err := declaredExpand(data)
		if err != nil {
			return Set{}, fmt.Errorf("migration %q: %w", m.Name, err)
		}
		if named := IsContractName(m.Name); named != declared {
			return Set{}, fmt.Errorf("migration %q: a contract is named <version>_%s<name>.sql and declares %q on its first line, and this one does only one of the two", m.Name, contractMark, contractDeclaration+" expand=<version>")
		}
		if !declared {
			continue
		}
		if expand >= m.Version || !forward[expand] {
			return Set{}, fmt.Errorf("contract %q declares expand %d, which is not a forward migration below it", m.Name, expand)
		}
		if other, taken := contracted[expand]; taken {
			return Set{}, fmt.Errorf("contracts %q and %q both declare expand %d, and an expand has one contract", other, m.Name, expand)
		}
		contracted[expand] = m.Name
		minWriter = max(minWriter, expand)
		set.contracts = append(set.contracts, Contract{Version: m.Version, Expand: expand, MinWriterSchema: minWriter, Name: m.Name})
	}
	return set, nil
}

// declaredExpand reads the contract declaration on data's first line: the
// expand it names, and whether it declares one. A first line that begins
// with the declaration and is not exactly `-- lit:contract expand=<version>`
// is an error.
func declaredExpand(data []byte) (int64, bool, error) {
	first, _, _ := bufio.NewReader(bytes.NewReader(data)).ReadLine()
	line := strings.TrimRight(string(first), " \t\r")
	rest, declared := strings.CutPrefix(line, contractDeclaration)
	if !declared {
		return 0, false, nil
	}
	digits, ok := strings.CutPrefix(rest, " expand=")
	expand, err := strconv.ParseInt(digits, 10, 64)
	if !ok || err != nil || expand < 1 {
		return 0, true, fmt.Errorf("its first line %q is not %q", line, contractDeclaration+" expand=<version>")
	}
	return expand, true, nil
}

// shipped is the set this binary embeds, read once.
var shipped = sync.OnceValues(func() (Set, error) { return NewSet(FS) })

// Shipped is the set this binary embeds. A shipped set that does not read is
// a build defect every test that opens a store reports, so it panics.
func Shipped() Set {
	set, err := shipped()
	if err != nil {
		panic(fmt.Sprintf("migrations: the embedded set does not read: %v", err))
	}
	return set
}

// IsZero reports whether s is the zero Set, which NewSet never builds.
func (s Set) IsZero() bool { return s.fsys == nil }

// Registry is the set's registry: its forward chain.
func (s Set) Registry() Registry { return s.registry }

// Contracts is every contract in the set, in ascending version order.
func (s Set) Contracts() []Contract {
	out := make([]Contract, len(s.contracts))
	copy(out, s.contracts)
	return out
}

// PendingAbove is the contract a store at contract level holds next: the
// lowest contract above it. Contracts apply strictly in order, so a store at
// level holds every contract at or below it.
func (s Set) PendingAbove(level int64) (Contract, bool) {
	for _, c := range s.contracts {
		if c.Version > level {
			return c, true
		}
	}
	return Contract{}, false
}

// Between is every contract above level lo and at or below hi, in ascending
// version order: what a store at lo takes to reach hi.
func (s Set) Between(lo, hi int64) []Contract {
	var out []Contract
	for _, c := range s.contracts {
		if lo < c.Version && c.Version <= hi {
			out = append(out, c)
		}
	}
	return out
}

// MinWriterSchemaAt is the minimum writer schema of a store at contract level:
// that of the highest contract at or below level, which every writer must carry to write
// the shape those contracts enforce, and false below every contract.
func (s Set) MinWriterSchemaAt(level int64) (int64, bool) {
	var at Contract
	for _, c := range s.contracts {
		if c.Version <= level {
			at = c
		}
	}
	return at.MinWriterSchema, at.MinWriterSchema > 0
}

// Contract is the set's contract at version, and whether the set carries one
// there.
func (s Set) Contract(version int64) (Contract, bool) {
	for _, c := range s.contracts {
		if c.Version == version {
			return c, true
		}
	}
	return Contract{}, false
}

// LevelCarried is the highest contract level a store at forward schema can
// hold: the highest contract whose minimum writer schema the schema carries,
// 0 for none. Contracts apply in order and minimum writer schemas only rise,
// so every contract at or below it is carried too.
func (s Set) LevelCarried(schema int64) int64 {
	var level int64
	for _, c := range s.contracts {
		if c.MinWriterSchema <= schema {
			level = c.Version
		}
	}
	return level
}

// ReadFile reads the named migration file of the set.
func (s Set) ReadFile(name string) ([]byte, error) { return fs.ReadFile(s.fsys, name) }

// Forward is the set's forward migrations as a directory: what goose's
// provider for the forward chain reads, so no open ever sees a contract.
func (s Set) Forward() fs.FS {
	return subsetFS{fsys: s.fsys, keep: func(name string) bool { return !IsContractName(name) }}
}

// ContractFiles is the set's contract migrations as a directory: what the
// contract runner's goose provider reads.
func (s Set) ContractFiles() fs.FS {
	return subsetFS{fsys: s.fsys, keep: IsContractName}
}

// subsetFS is fsys with only the top-level files keep admits.
type subsetFS struct {
	fsys fs.FS
	keep func(name string) bool
}

func (f subsetFS) Open(name string) (fs.File, error) {
	if name != "." && !f.keep(path.Base(name)) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	return f.fsys.Open(name)
}

func (f subsetFS) ReadDir(name string) ([]fs.DirEntry, error) {
	entries, err := fs.ReadDir(f.fsys, name)
	if err != nil {
		return nil, err
	}
	kept := entries[:0:0]
	for _, entry := range entries {
		if f.keep(entry.Name()) {
			kept = append(kept, entry)
		}
	}
	return kept, nil
}
