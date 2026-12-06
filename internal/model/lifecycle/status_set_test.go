package lifecycle

import (
	"slices"
	"strings"
	"testing"
)

// TestDefaultStatusesNeverChange pins the default set every release offers: a
// workspace that applied no [statuses] relies on every lit agreeing on it.
func TestDefaultStatusesNeverChange(t *testing.T) {
	t.Parallel()
	set := DefaultStatuses()
	want := map[Category][]StatusName{
		NotStarted: {"open"},
		Active:     {"plan", "impl", "review", "merge"},
		Finished:   {"closed"},
	}
	for _, c := range Categories() {
		if got := set.In(c); !slices.Equal(got, want[c]) {
			t.Errorf("DefaultStatuses().In(%s) = %v, want %v", c, got, want[c])
		}
	}
	if got := set.Names(); !slices.Equal(got, []StatusName{"open", "plan", "impl", "review", "merge", "closed"}) {
		t.Errorf("DefaultStatuses().Names() = %v", got)
	}
}

func TestStatusSetFirstAndCategory(t *testing.T) {
	t.Parallel()
	set := mustSet(t, []string{"todo", "icebox"}, []string{"doing", "qa"}, []string{"shipped", "dropped"}, nil)
	for c, want := range map[Category]StatusName{NotStarted: "todo", Active: "doing", Finished: "shipped"} {
		if got := set.First(c); got != want {
			t.Errorf("First(%s) = %q, want %q", c, got, want)
		}
	}
	for name, want := range map[StatusName]Category{"icebox": NotStarted, "qa": Active, "dropped": Finished} {
		if got, defined := set.CategoryOf(name); got != want || !defined {
			t.Errorf("CategoryOf(%q) = %s, %t, want %s, true", name, got, defined, want)
		}
	}
	for _, name := range []StatusName{"", "gone"} {
		if got, defined := set.CategoryOf(name); defined {
			t.Errorf("CategoryOf(%q) = %s, defined; want undefined", name, got)
		}
	}
	if !(set.Order("todo") < set.Order("icebox") && set.Order("icebox") < set.Order("doing") && set.Order("qa") < set.Order("shipped")) {
		t.Errorf("Order does not follow category then declared order: %v", set.Names())
	}
	if set.Order("gone") != set.Order("") || set.Order("") >= set.Order("todo") {
		t.Errorf("an undefined name and no status should sort together, before every defined status")
	}
}

func TestNewStatusSetNamesEveryFault(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                     string
		notStarted, active, done []string
		renamed                  map[string][]string
		wantFaults               []string
	}{
		{name: "empty category", notStarted: []string{"open"}, done: []string{"closed"},
			wantFaults: []string{"statuses: active holds no status"}},
		{name: "uppercase", notStarted: []string{"Open"}, active: []string{"a"}, done: []string{"d"},
			wantFaults: []string{`status name "Open" must be lowercase`}},
		{name: "too long", notStarted: []string{strings.Repeat("a", 33)}, active: []string{"a"}, done: []string{"d"},
			wantFaults: []string{"longer than 32 characters"}},
		{name: "category token", notStarted: []string{"active"}, active: []string{"a"}, done: []string{"d"},
			wantFaults: []string{`status name "active" is a category`}},
		{name: "duplicate across categories", notStarted: []string{"x"}, active: []string{"x"}, done: []string{"d"},
			wantFaults: []string{`"x" is declared twice (in not_started and active)`}},
		{name: "rename to undefined", notStarted: []string{"o"}, active: []string{"a"}, done: []string{"d"},
			renamed:    map[string][]string{"review": {"qa"}},
			wantFaults: []string{`statuses.renamed_from: "review" is not a status this config defines`}},
		{name: "rename from a current name", notStarted: []string{"o"}, active: []string{"a", "b"}, done: []string{"d"},
			renamed:    map[string][]string{"a": {"b"}},
			wantFaults: []string{`"b" is still a status this config defines`}},
		{name: "one old name, two targets", notStarted: []string{"o"}, active: []string{"a", "b"}, done: []string{"d"},
			renamed:    map[string][]string{"a": {"qa"}, "b": {"qa"}},
			wantFaults: []string{`"qa" is renamed to both "a" and "b"`}},
		{name: "two faults at once", notStarted: []string{"Bad"}, done: []string{"d"},
			wantFaults: []string{"active holds no status", `"Bad" must be lowercase`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := NewStatusSet(tc.notStarted, tc.active, tc.done, tc.renamed)
			if err == nil {
				t.Fatalf("NewStatusSet() error = nil, want faults %q", tc.wantFaults)
			}
			for _, want := range tc.wantFaults {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("NewStatusSet() error = %q, want it to name %q", err, want)
				}
			}
		})
	}
}

// TestCarryKeepsTheCategory is the step every change of statuses takes: a
// ticket keeps its category, and its name when the new set holds it there.
func TestCarryKeepsTheCategory(t *testing.T) {
	t.Parallel()
	newer := mustSet(t, []string{"todo", "icebox"}, []string{"plan", "review", "qa"}, []string{"shipped", "dropped"},
		map[string][]string{"review": {"check"}, "dropped": {"wontfix"}, "qa": {"stuck"}})
	for _, tc := range []struct {
		name string
		from StatusName
		in   Category
		want StatusName
	}{
		{"kept", "plan", Active, "plan"},
		{"kept, not first of its category", "dropped", Finished, "dropped"},
		{"renamed", "check", Active, "review"},
		{"renamed finished", "wontfix", Finished, "dropped"},
		{"removed not started", "open", NotStarted, "todo"},
		{"removed active", "merge", Active, "plan"},
		{"removed finished", "closed", Finished, "shipped"},
		{"held in another category", "review", Finished, "shipped"},
		{"renamed into another category", "stuck", NotStarted, "todo"},
	} {
		if got := newer.Carry(tc.from, tc.in); got != tc.want {
			t.Errorf("%s: Carry(%q, %s) = %q, want %q", tc.name, tc.from, tc.in, got, tc.want)
		}
	}
}

// TestCarryBackUndoesARename is Carry's inverse, toward the set a newer one
// replaced, and it keeps the category too.
func TestCarryBackUndoesARename(t *testing.T) {
	t.Parallel()
	older := mustSet(t, []string{"open"}, []string{"plan", "qa"}, []string{"closed", "wontfix"}, nil)
	newer := mustSet(t, []string{"open"}, []string{"plan", "review", "blocked"}, []string{"closed", "dropped"},
		map[string][]string{"review": {"qa"}, "dropped": {"wontfix"}})
	for _, tc := range []struct {
		name string
		from StatusName
		in   Category
		want StatusName
	}{
		{"both define it", "plan", Active, "plan"},
		{"renamed from one of older's", "review", Active, "qa"},
		{"renamed finished", "dropped", Finished, "wontfix"},
		{"older never had it", "blocked", Active, "plan"},
		{"older holds it in another category", "plan", Finished, "closed"},
	} {
		if got := newer.CarryBack(tc.from, tc.in, older); got != tc.want {
			t.Errorf("%s: CarryBack(%q, %s) = %q, want %q", tc.name, tc.from, tc.in, got, tc.want)
		}
	}
}

// TestCheckRenamesOverRefusesARenameAcrossCategories: a carry keeps the
// category, so a rename whose old name the prior set holds in another category
// could never move a ticket, and is refused naming both.
func TestCheckRenamesOverRefusesARenameAcrossCategories(t *testing.T) {
	t.Parallel()
	prior := DefaultStatuses()
	for _, tc := range []struct {
		name    string
		renamed map[string][]string
		refused string
	}{
		{"within a category", map[string][]string{"qa": {"review"}}, ""},
		{"from a name the prior set never had", map[string][]string{"shipped": {"done"}}, ""},
		{"active into finished", map[string][]string{"shipped": {"review"}}, `"review" is active and "shipped" is finished`},
		{"not started into active", map[string][]string{"qa": {"open"}}, `"open" is not started and "qa" is active`},
	} {
		next := mustSet(t, []string{"todo"}, []string{"plan", "impl", "qa", "merge"}, []string{"shipped"}, tc.renamed)
		err := next.CheckRenamesOver(prior)
		switch {
		case tc.refused == "" && err != nil:
			t.Errorf("%s: CheckRenamesOver() error = %v, want nil", tc.name, err)
		case tc.refused != "" && (err == nil || !strings.Contains(err.Error(), tc.refused)):
			t.Errorf("%s: CheckRenamesOver() error = %v, want it to name %s", tc.name, err, tc.refused)
		}
	}
}

func mustSet(t *testing.T, notStarted, active, finished []string, renamed map[string][]string) StatusSet {
	t.Helper()
	set, err := NewStatusSet(notStarted, active, finished, renamed)
	if err != nil {
		t.Fatalf("NewStatusSet() error = %v", err)
	}
	return set
}
