package model

import (
	"slices"
	"strings"
	"testing"
)

func TestStatusesOfAConfigWithNoSectionIsTheDefaultSet(t *testing.T) {
	t.Parallel()
	set, err := StatusesOf([]byte("[sync]\ncadence = \"manual\"\n"))
	if err != nil {
		t.Fatalf("StatusesOf() error = %v", err)
	}
	if got := set.Names(); !slices.Equal(got, DefaultStatuses().Names()) {
		t.Errorf("StatusesOf(no [statuses]) = %v, want the default set", got)
	}
}

// TestStatusesOfReplacesTheDefaultSetWhole pins that a present section is the
// whole set, in the arrays' order, with its renames.
func TestStatusesOfReplacesTheDefaultSetWhole(t *testing.T) {
	t.Parallel()
	set, err := StatusesOf([]byte(`
[statuses]
not_started = ["todo"]
active = ["doing", "qa"]
finished = ["shipped"]

[statuses.renamed_from]
qa = ["review"]
`))
	if err != nil {
		t.Fatalf("StatusesOf() error = %v", err)
	}
	if got := set.Names(); !slices.Equal(got, []StatusName{"todo", "doing", "qa", "shipped"}) {
		t.Errorf("Names() = %v, want [todo doing qa shipped]", got)
	}
	if got := set.Carry("review", CategoryActive); got != "qa" {
		t.Errorf("Carry(review) = %q, want qa", got)
	}
	if set.Defines("open") {
		t.Error("a present [statuses] kept the default set's open")
	}
}

func TestStatusesOfNamesEveryFault(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, toml string
		want       []string
	}{
		{"not a table", "statuses = 3\n", []string{"statuses must be a table"}},
		{"unknown key", "[statuses]\nnot_started=[\"o\"]\nactive=[\"a\"]\nfinished=[\"d\"]\nactve=[\"x\"]\n",
			[]string{"statuses.actve is not a key lit reads"}},
		{"not an array", "[statuses]\nnot_started=\"o\"\nactive=[\"a\"]\nfinished=[\"d\"]\n",
			[]string{"statuses.not_started: must be an array of status names"}},
		{"not strings", "[statuses]\nnot_started=[1]\nactive=[\"a\"]\nfinished=[\"d\"]\n",
			[]string{"statuses.not_started: must be an array of status names"}},
		{"missing category", "[statuses]\nnot_started=[\"o\"]\nfinished=[\"d\"]\n",
			[]string{"active holds no status"}},
		{"renamed_from not a table", "[statuses]\nnot_started=[\"o\"]\nactive=[\"a\"]\nfinished=[\"d\"]\nrenamed_from=[\"x\"]\n",
			[]string{"statuses.renamed_from must be a table"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := StatusesOf([]byte(tc.toml))
			if err == nil {
				t.Fatalf("StatusesOf() error = nil, want %q", tc.want)
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("StatusesOf() error = %q, want it to name %q", err, want)
				}
			}
		})
	}
}

func TestConfigInForceStatuses(t *testing.T) {
	t.Parallel()
	for _, held := range []ConfigInForce{ConfigDefaults{}, ConfigPredatesApplies{}} {
		set, err := held.Statuses()
		if err != nil || !slices.Equal(set.Names(), DefaultStatuses().Names()) {
			t.Errorf("%s Statuses() = %v, %v; want the default set", held.Fact(), set.Names(), err)
		}
	}
	applied := ConfigApplied{Apply: ConfigApply{Content: "[statuses]\nnot_started=[\"todo\"]\nactive=[\"doing\"]\nfinished=[\"done\"]\n"}}
	set, err := applied.Statuses()
	if err != nil || !slices.Equal(set.Names(), []StatusName{"todo", "doing", "done"}) {
		t.Errorf("applied Statuses() = %v, %v; want [todo doing done]", set.Names(), err)
	}
}
