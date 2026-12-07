package model

import (
	"slices"
	"strings"
)

// NormalizeLabel returns a label's canonical form: lowercased and trimmed.
// Empty (after trimming) and comma-carrying labels are rejected — commas are
// reserved as the list separator on label input surfaces.
// [LAW:single-enforcer] This is the one definition of canonical label form;
// the store persists it and every matching surface (e.g. workflow label
// activation) compares against it. Callsites must not re-derive it locally.
func NormalizeLabel(label string) (string, error) {
	normalized := strings.ToLower(strings.TrimSpace(label))
	if normalized == "" {
		return "", ValidationError{Message: "label is required"}
	}
	if strings.Contains(normalized, ",") {
		return "", ValidationError{Message: "label cannot contain commas"}
	}
	return normalized, nil
}

// CanonicalizeLabels reduces an authored list to its stored form: every name
// in canonical form, duplicates dropped, sorted. Order and duplication are not
// label-set facts, so two authorings of one set canonicalize to one list and
// compare equal.
// [LAW:one-source-of-truth] The set-level form belongs beside the name-level
// one. Both engines read it here rather than deriving it locally from
// NormalizeLabel: two copies of one algorithm are a divergence waiting on
// whichever copy someone edits first.
func CanonicalizeLabels(labels []string) ([]string, error) {
	out := make([]string, 0, len(labels))
	seen := map[string]struct{}{}
	for _, label := range labels {
		name, err := NormalizeLabel(label)
		if err != nil {
			return nil, err
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		out = append(out, name)
	}
	slices.Sort(out)
	return out, nil
}

// Inheritance is what one epic above a ticket passes down to it: the epic,
// and the labels it carries. A ticket has them while it sits under that epic
// and loses them when moved out, so they are derived each time the ticket is
// read and never stored on the ticket.
type Inheritance struct {
	From   ID     `json:"from"`
	Labels []Text `json:"labels"`
}

// InheritedLabels lists what a ticket inherits: one Inheritance for every epic
// above it that carries a label, nearest first, from the chain of epics it
// sits under and each epic's own labels.
// [LAW:single-enforcer] Both engines derive through this one rule.
func InheritedLabels(epicsAbove []ID, ownLabels func(ID) []Text) []Inheritance {
	var out []Inheritance
	for _, epic := range epicsAbove {
		if labels := ownLabels(epic); len(labels) > 0 {
			out = append(out, Inheritance{From: epic, Labels: labels})
		}
	}
	return out
}

// Carriers is the epics, nearest first, that pass label down.
func Carriers(inherited []Inheritance, label Text) []ID {
	var carriers []ID
	for _, from := range inherited {
		if slices.Contains(from.Labels, label) {
			carriers = append(carriers, from.From)
		}
	}
	return carriers
}

// AllLabels is every label the issue has (HeldLabels). It is what "does this
// ticket have label X" reads — a filter, a workflow binding — while Labels
// stays the ticket's own, the ones it stores and an edit can change.
func (i Issue) AllLabels() []Text { return HeldLabels(i.Labels, i.Inherited) }

// HeldLabels is every label an issue carrying own and inheriting inherited
// has: its own, then each it inherits that it does not also carry itself,
// once. [LAW:one-source-of-truth] The one rule for which labels an issue has,
// read off a hydrated issue (AllLabels) and off its stored rows alike.
func HeldLabels(own []Text, inherited []Inheritance) []Text {
	all := slices.Clone(own)
	for _, from := range inherited {
		for _, label := range from.Labels {
			if !slices.Contains(all, label) {
				all = append(all, label)
			}
		}
	}
	return all
}
