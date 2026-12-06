package lifecycle

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Category is what a status means to lit. Every status a workspace defines
// declares one, and start, done, claims, the ready queue and epic progress
// read only the category, never the status name, so a workspace names its
// statuses freely and lit's behavior follows. The set is sealed: the three
// below are the whole domain, in the order work moves through them.
// [LAW:types-are-the-program] status names are data; categories are the
// theorem the machinery is written against.
type Category string

const (
	NotStarted Category = "not_started"
	Active     Category = "active"
	Finished   Category = "finished"
)

// Categories is the sealed set in the order work moves through it, a fresh
// slice per call so no caller can widen it.
func Categories() []Category { return []Category{NotStarted, Active, Finished} }

// ParseCategory maps a category token onto the sealed set.
func ParseCategory(value string) (Category, error) {
	for _, c := range Categories() {
		if Category(value) == c {
			return c, nil
		}
	}
	return "", fmt.Errorf("unknown status category %q (valid: not_started, active, finished)", value)
}

// Display is the category as prose: "not started", "active", "finished".
func (c Category) Display() string { return strings.ReplaceAll(string(c), "_", " ") }

// StatusName names one status a workspace defines.
type StatusName string

// maxStatusNameLen is the width of the column a status is stored in.
const maxStatusNameLen = 32

var statusNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)

// ParseStatusName is the one judge of a status name's spelling: lowercase,
// starting with a letter, then letters, digits, `_` or `-`, at most 32
// characters, and not a category token (a filter takes both, so the two must
// never collide). [LAW:parse-dont-validate]
func ParseStatusName(value string) (StatusName, error) {
	switch {
	case !statusNamePattern.MatchString(value):
		return "", fmt.Errorf("status name %q must be lowercase letters, digits, `_` or `-`, starting with a letter", value)
	case len(value) > maxStatusNameLen:
		return "", fmt.Errorf("status name %q is longer than %d characters", value, maxStatusNameLen)
	}
	if _, err := ParseCategory(value); err == nil {
		return "", fmt.Errorf("status name %q is a category; a status may not share a category's name", value)
	}
	return StatusName(value), nil
}

// StatusSet is the statuses a workspace defines, in order within each
// category, and the renames its config declares (each new name with the old
// names it replaces). The first status of a category is the one a verb that
// moves a ticket into that category enters: create and open enter the first
// not-started status, start the first active, done and close the first
// finished. Only NewStatusSet mints one, so every set in hand holds at least
// one status per category, unique names, and renames that name a status the
// set defines. [LAW:parse-dont-validate]
type StatusSet struct {
	names       []StatusName
	category    map[StatusName]Category
	renamedFrom map[StatusName][]StatusName
}

// NewStatusSet builds a set from each category's names and the declared
// renames (new name -> old names), naming every fault at once.
func NewStatusSet(notStarted, active, finished []string, renamedFrom map[string][]string) (StatusSet, error) {
	set := StatusSet{category: map[StatusName]Category{}, renamedFrom: map[StatusName][]StatusName{}}
	var faults []error
	for _, group := range []struct {
		category Category
		names    []string
	}{{NotStarted, notStarted}, {Active, active}, {Finished, finished}} {
		if len(group.names) == 0 {
			faults = append(faults, fmt.Errorf("statuses: %s holds no status; every category needs at least one", group.category))
		}
		for _, raw := range group.names {
			name, err := ParseStatusName(raw)
			if err != nil {
				faults = append(faults, fmt.Errorf("statuses.%s: %w", group.category, err))
				continue
			}
			if prior, dup := set.category[name]; dup {
				faults = append(faults, fmt.Errorf("statuses: %q is declared twice (in %s and %s)", name, prior, group.category))
				continue
			}
			set.names = append(set.names, name)
			set.category[name] = group.category
		}
	}
	claimed := map[StatusName]StatusName{}
	for _, rawNew := range sortedKeys(renamedFrom) {
		target := StatusName(rawNew)
		if _, ok := set.category[target]; !ok {
			faults = append(faults, fmt.Errorf("statuses.renamed_from: %q is not a status this config defines", rawNew))
			continue
		}
		for _, rawOld := range renamedFrom[rawNew] {
			old, err := ParseStatusName(rawOld)
			if err != nil {
				faults = append(faults, fmt.Errorf("statuses.renamed_from.%s: %w", rawNew, err))
				continue
			}
			if _, current := set.category[old]; current {
				faults = append(faults, fmt.Errorf("statuses.renamed_from.%s: %q is still a status this config defines, so nothing is renamed from it", rawNew, old))
				continue
			}
			if prior, taken := claimed[old]; taken {
				faults = append(faults, fmt.Errorf("statuses.renamed_from: %q is renamed to both %q and %q", old, prior, target))
				continue
			}
			claimed[old] = target
			set.renamedFrom[target] = append(set.renamedFrom[target], old)
		}
	}
	if len(faults) > 0 {
		return StatusSet{}, errors.Join(faults...)
	}
	return set, nil
}

func sortedKeys(m map[string][]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// DefaultStatuses is the set in force in a workspace that has applied no
// [statuses]. It never changes between releases: a workspace that relies on
// it relies on every lit agreeing what it is.
func DefaultStatuses() StatusSet {
	set, err := NewStatusSet([]string{"open"}, []string{"plan", "impl", "review", "merge"}, []string{"closed"}, nil)
	if err != nil {
		panic(fmt.Sprintf("lifecycle: the default status set is malformed: %v", err))
	}
	return set
}

// Names is every status in the set, not-started first, then active, then
// finished, each category in its declared order.
func (s StatusSet) Names() []StatusName { return slices.Clone(s.names) }

// In is the statuses of one category, in declared order.
func (s StatusSet) In(c Category) []StatusName {
	var out []StatusName
	for _, name := range s.names {
		if s.category[name] == c {
			out = append(out, name)
		}
	}
	return out
}

// First is the status a verb moving a ticket into category c enters.
func (s StatusSet) First(c Category) StatusName { return s.In(c)[0] }

// CategoryOf is the category name holds in this set, and whether this set
// defines name at all. A name it does not define has no category here: only
// a source written outside lit holds one, since a carry never writes one, and
// its row's close decides where its ticket reads (rowCategory).
func (s StatusSet) CategoryOf(name StatusName) (Category, bool) {
	c, ok := s.category[name]
	return c, ok
}

// Defines reports whether name is a status of this set.
func (s StatusSet) Defines(name StatusName) bool {
	_, ok := s.CategoryOf(name)
	return ok
}

// Order is name's position for sorting: categories in the order work moves
// through them, then the set's declared order; a name the set does not define
// sorts first.
func (s StatusSet) Order(name StatusName) int { return slices.Index(s.names, name) + 1 }

// StatusCarrier is where a ticket in a status of category c, written under one
// config, stands under another: the composition of the steps along the path
// between them (model.CarryBetween). Every step keeps the category
// (StatusSet.Carry), so the composition does too.
type StatusCarrier func(name StatusName, c Category) StatusName

// Carry is where a ticket standing in status name, in category c, stands once
// this set replaces the set it was written under, the one step every change of
// statuses takes. The ticket keeps its category, since only a verb moves a
// ticket across one: it keeps its name if this set holds that name in c, takes
// the status this set declares renamed from it in c, and otherwise enters this
// set's first status of c.
// [LAW:types-are-the-program] the result is always a status of this set in c,
// so no carry crosses a category or leaves a ticket without a status.
// [LAW:single-enforcer] apply and sync move tickets by this step.
func (s StatusSet) Carry(name StatusName, c Category) StatusName {
	if s.category[name] == c {
		return name
	}
	for _, target := range s.In(c) {
		if slices.Contains(s.renamedFrom[target], name) {
			return target
		}
	}
	return s.First(c)
}

// CarryBack is where a ticket standing in status name, in category c, written
// under this set, stands under older, the set this one replaced. It is Carry's
// inverse, the step a path toward a common ancestor of two configs takes: the
// ticket keeps its category, keeps its name if older holds it in c, takes the
// name this set renamed it from if older holds that in c, and otherwise enters
// older's first status of c.
func (s StatusSet) CarryBack(name StatusName, c Category, older StatusSet) StatusName {
	if older.category[name] == c {
		return name
	}
	for _, old := range s.renamedFrom[name] {
		if older.category[old] == c {
			return old
		}
	}
	return older.First(c)
}

// RenamedTo is the status this set declares renamed from old, if any.
func (s StatusSet) RenamedTo(old StatusName) (StatusName, bool) {
	for _, target := range s.names {
		if slices.Contains(s.renamedFrom[target], old) {
			return target, true
		}
	}
	return "", false
}

// CheckRenamesOver names every rename this set declares that prior, the set
// it replaces, puts in another category than the status it is renamed to.
// A carry keeps a ticket's category, so such a rename could never move a
// ticket, and an apply refuses it rather than ignore it.
// [LAW:no-silent-failure]
func (s StatusSet) CheckRenamesOver(prior StatusSet) error {
	var faults []error
	for _, target := range s.names {
		for _, old := range s.renamedFrom[target] {
			if from, ok := prior.category[old]; ok && from != s.category[target] {
				faults = append(faults, fmt.Errorf("statuses.renamed_from.%s: %q is %s and %q is %s; a rename keeps a ticket's category, and only a verb (start, done, close, open) moves a ticket across one", target, old, from.Display(), target, s.category[target].Display()))
			}
		}
	}
	return errors.Join(faults...)
}
