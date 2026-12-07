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

// InheritedLabel is a label a ticket has because an epic above it carries it:
// the label, and the epic that carries it. A ticket has it while it sits under
// that epic and loses it when moved out, so it is derived each time the ticket
// is read and never stored on the ticket.
type InheritedLabel struct {
	Label Text `json:"label"`
	From  ID   `json:"from"`
}

// InheritedLabels lists, for every epic above a ticket nearest first, each
// label that epic carries: the store's derivation of what the ticket inherits,
// from the chain of epics it sits under and each epic's own labels.
// [LAW:single-enforcer] Both engines derive through this one rule.
func InheritedLabels(epicsAbove []ID, ownLabels func(ID) []Text) []InheritedLabel {
	var out []InheritedLabel
	for _, epic := range epicsAbove {
		for _, label := range ownLabels(epic) {
			out = append(out, InheritedLabel{Label: label, From: epic})
		}
	}
	return out
}

// AllLabels is every label the issue has: its own, then each it inherits that
// it does not also carry itself, once. It is what "does this ticket have label
// X" reads — a filter, a workflow binding — while Labels stays the ticket's
// own, the ones it stores and an edit can change.
func (i Issue) AllLabels() []Text {
	all := slices.Clone(i.Labels)
	for _, inherited := range i.Inherited {
		if !slices.Contains(all, inherited.Label) {
			all = append(all, inherited.Label)
		}
	}
	return all
}
