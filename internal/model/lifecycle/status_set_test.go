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
	for name, want := range map[StatusName]Category{"icebox": NotStarted, "qa": Active, "dropped": Finished, "": NotStarted, "gone": NotStarted} {
		if got := set.CategoryOf(name); got != want {
			t.Errorf("CategoryOf(%q) = %s, want %s", name, got, want)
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

// TestCarryMovesATicketOntoANewSet is the step every change of statuses takes:
// kept, renamed, or reset to no status.
func TestCarryMovesATicketOntoANewSet(t *testing.T) {
	t.Parallel()
	newer := mustSet(t, []string{"open"}, []string{"plan", "review"}, []string{"closed"}, map[string][]string{"review": {"qa", "check"}})
	for from, want := range map[StatusName]StatusName{
		"plan":  "plan",   // kept
		"qa":    "review", // renamed
		"check": "review", // renamed, second old name
		"merge": "",       // removed
		"":      "",       // no status stays none
	} {
		if got := newer.Carry(from); got != want {
			t.Errorf("Carry(%q) = %q, want %q", from, got, want)
		}
	}
}

// TestCarryBackUndoesARename is Carry's inverse, toward the set a newer one
// replaced.
func TestCarryBackUndoesARename(t *testing.T) {
	t.Parallel()
	older := mustSet(t, []string{"open"}, []string{"plan", "qa"}, []string{"closed"}, nil)
	newer := mustSet(t, []string{"open"}, []string{"plan", "review", "blocked"}, []string{"closed"}, map[string][]string{"review": {"qa"}})
	for from, want := range map[StatusName]StatusName{
		"plan":    "plan", // both define it
		"review":  "qa",   // the newer set renamed qa to review
		"blocked": "",     // the older set never had it
	} {
		if got := newer.CarryBack(from, older); got != want {
			t.Errorf("CarryBack(%q) = %q, want %q", from, got, want)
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
