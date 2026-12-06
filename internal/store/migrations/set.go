package migrations

import (
	"bytes"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// contractDeclaration begins the first line of a contract migration: a
// migration that tightens what a write may do (constraints) after its expand
// taught every writer the new shape. The rest of the line names the expand,
// `expand=<version>`.
//
// A first line that begins with the marker is a declaration, read or refused:
// one misspelled after it is never read as an ordinary migration, which every
// open would apply, a contract with no gate. [LAW:no-silent-failure]
const contractDeclaration = "-- lit:contract"

// contractNameMark follows the version in every contract file's name,
// `<version>_contract_<name>.sql`. A contract is named so and declared so on
// its first line, and the two must agree: a misspelling in either reads as
// the other's disagreement, never as an ordinary migration every open
// applies. [LAW:no-silent-failure]
const contractNameMark = "_contract_"

// constraintForms are the words the one ADD of a contract's ALTER TABLE may
// begin with: every form that adds a constraint or an index.
var constraintForms = map[string]bool{"constraint": true, "check": true, "index": true, "key": true, "unique": true, "foreign": true, "primary": true, "fulltext": true, "spatial": true}

// alterTable is an ALTER TABLE statement, normalized: its table, backquoted or
// not, and the rest.
var alterTable = regexp.MustCompile("^alter table `?[a-z_][a-z0-9_]*`? (.*)$")

// storeOwnedMetaKeys are the meta rows only the store writes
// (internal/store, settleContractRows): a migration's SQL that names one
// would set a write floor the store then clears.
var storeOwnedMetaKeys = []string{"min_writer_schema", "contract_schema"}

// Contract is a contract migration: its own version, and the version of the
// expand it contracts.
type Contract struct {
	Version int64
	Expand  int64
}

// Set is a migration registry with its files and the contracts its files
// declare: the schema a store migrates through. The shipped set is the one
// this binary embeds (Shipped); a test hands a store another.
// [LAW:parse-dont-validate] NewSet is the only constructor of a set that
// holds a migration, so such a Set is proof its declarations held; the zero
// Set holds none and is refused where a set is handed over
// (environ.Env.WithSchemaRegistry).
type Set struct {
	fsys      fs.FS
	registry  Registry
	contracts []Contract
}

// NewSet reads the migration registry in fsys and the contract each file
// declares. A declaration names an expand below the contract that is itself
// in the registry and is no contract, and a contract's Up adds no column;
// anything else is refused. A contract adds none because a lit carrying
// everything below it reconciles onto a contracted head by re-creating every
// column it knows (internal/store's contract-only gap): a column the contract
// added would be reset by that replay.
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
	set := Set{fsys: fsys, registry: registry}
	versions := map[int64]bool{}
	for _, m := range registry.Migrations() {
		versions[m.Version] = true
		data, err := fs.ReadFile(fsys, m.Name)
		if err != nil {
			return Set{}, fmt.Errorf("read migration %q: %w", m.Name, err)
		}
		contract, declared, err := declaredContract(m, data)
		if err != nil {
			return Set{}, err
		}
		if named := strings.HasPrefix(strings.TrimLeft(m.Name, "0123456789"), contractNameMark); named != declared {
			return Set{}, fmt.Errorf("migration %q: a contract is named <version>%s<name>.sql and declares %q on its first line, and this one does only one of the two", m.Name, contractNameMark, contractDeclaration+" expand=<version>")
		}
		for _, key := range storeOwnedMetaKeys {
			if strings.Contains(strings.ToLower(string(data)), key) {
				return Set{}, fmt.Errorf("migration %q names meta %s, which only the store writes, from a contract's declaration", m.Name, key)
			}
		}
		if declared {
			for _, stmt := range statements(UpSQL(data)) {
				if !constraintStatement(stmt) {
					return Set{}, fmt.Errorf("contract %q holds %q, which is no constraint statement; a contract holds only an UPDATE backfill, CREATE [UNIQUE] INDEX, and ALTER TABLE with one ADD of a constraint or an index", m.Name, stmt)
				}
			}
			set.contracts = append(set.contracts, contract)
		}
	}
	for _, c := range set.contracts {
		if !versions[c.Expand] {
			return Set{}, fmt.Errorf("contract v%d declares expand v%d, which the registry does not hold", c.Version, c.Expand)
		}
		if _, isContract := set.ContractAt(c.Expand); isContract {
			return Set{}, fmt.Errorf("contract v%d declares expand v%d, which is itself a contract", c.Version, c.Expand)
		}
	}
	return set, nil
}

// declaredContract reads the contract m's first line declares, if it declares
// one.
func declaredContract(m Migration, data []byte) (Contract, bool, error) {
	first, _, _ := bytes.Cut(data, []byte("\n"))
	line := strings.TrimSpace(string(first))
	rest, declared := strings.CutPrefix(line, contractDeclaration)
	if !declared {
		return Contract{}, false, nil
	}
	digits, named := strings.CutPrefix(rest, " expand=")
	expand, err := strconv.ParseInt(digits, 10, 64)
	if !named || err != nil || expand < 1 {
		return Contract{}, false, fmt.Errorf("migration %q declares a contract as %q, which is not %q followed by expand=<version>", m.Name, line, contractDeclaration)
	}
	if expand >= m.Version {
		return Contract{}, false, fmt.Errorf("migration %q declares expand v%d, which is not below the contract itself", m.Name, expand)
	}
	return Contract{Version: m.Version, Expand: expand}, true, nil
}

// statements is sql's statements, comment lines left out, each trimmed and
// with its whitespace collapsed to one space: split at the semicolons outside
// a quoted string or identifier.
func statements(sql string) []string {
	var code []string
	for _, line := range strings.Split(sql, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "--") {
			code = append(code, line)
		}
	}
	var out []string
	var current strings.Builder
	var quote rune
	flush := func() {
		if stmt := strings.Join(strings.Fields(current.String()), " "); stmt != "" {
			out = append(out, stmt)
		}
		current.Reset()
	}
	for _, r := range strings.Join(code, "\n") {
		switch {
		case quote != 0 && r == quote:
			quote = 0
		case quote == 0 && (r == '\'' || r == '"' || r == '`'):
			quote = r
		case quote == 0 && r == ';':
			flush()
			continue
		}
		current.WriteRune(r)
	}
	flush()
	return out
}

// constraintStatement reports whether stmt is one a contract may hold, an
// allowlist over whole statements, so anything that is not one of them is
// refused: an UPDATE backfill of any table but meta; CREATE [UNIQUE] INDEX;
// and ALTER TABLE with exactly one specification, an ADD of a constraint or an
// index. Every way to add, drop, rename or retype a column, and every new
// table, is outside it. [LAW:parse-dont-validate]
func constraintStatement(stmt string) bool {
	lower := strings.ToLower(stmt)
	switch {
	case strings.HasPrefix(lower, "update "):
		table := strings.Trim(strings.Fields(lower)[1], "`")
		return table != "meta"
	case strings.HasPrefix(lower, "create index "), strings.HasPrefix(lower, "create unique index "):
		return true
	}
	match := alterTable.FindStringSubmatch(lower)
	if match == nil {
		return false
	}
	words := strings.Fields(match[1])
	if len(words) < 2 || words[0] != "add" || !constraintForms[words[1]] {
		return false
	}
	return !hasTopLevelComma(match[1])
}

// hasTopLevelComma reports whether s has a comma outside parentheses and
// quotes: an ALTER TABLE with more than one specification.
func hasTopLevelComma(s string) bool {
	depth := 0
	var quote rune
	for _, r := range s {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			}
		case r == '\'' || r == '"' || r == '`':
			quote = r
		case r == '(':
			depth++
		case r == ')':
			depth--
		case r == ',' && depth == 0:
			return true
		}
	}
	return false
}

// shippedSet is the set this binary embeds, read once.
var shippedSet = sync.OnceValues(func() (Set, error) { return NewSet(FS) })

// Shipped is the migration set this binary embeds. A registry the build
// embedded that cannot be read is a broken build, so it panics, as the
// embedded registry's other readers fail at once.
func Shipped() Set {
	set, err := shippedSet()
	if err != nil {
		panic("the embedded migration registry is unreadable: " + err.Error())
	}
	return set
}

// IsZero reports whether s is the zero Set, which holds no migration.
func (s Set) IsZero() bool { return len(s.registry.migrations) == 0 }

// Registry is the set's migration registry.
func (s Set) Registry() Registry { return s.registry }

// FS is the set's migration files, as goose reads them.
func (s Set) FS() fs.FS { return s.fsys }

// ReadFile is the content of the set's migration file name.
func (s Set) ReadFile(name string) ([]byte, error) { return fs.ReadFile(s.fsys, name) }

// Contracts is every contract the set declares, in ascending version order.
func (s Set) Contracts() []Contract { return slices.Clone(s.contracts) }

// ContractAt is the contract at version v, if v is one.
func (s Set) ContractAt(v int64) (Contract, bool) {
	i := slices.IndexFunc(s.contracts, func(c Contract) bool { return c.Version == v })
	if i < 0 {
		return Contract{}, false
	}
	return s.contracts[i], true
}

// Pending is the lowest contract above applied: the one a store at applied
// meets first on its way up, which an open never applies.
func (s Set) Pending(applied int64) (Contract, bool) {
	i := slices.IndexFunc(s.contracts, func(c Contract) bool { return c.Version > applied })
	if i < 0 {
		return Contract{}, false
	}
	return s.contracts[i], true
}

// Governing is the highest contract at or below applied: the one whose rows
// a store at applied holds.
func (s Set) Governing(applied int64) (Contract, bool) {
	for _, c := range slices.Backward(s.contracts) {
		if c.Version <= applied {
			return c, true
		}
	}
	return Contract{}, false
}
