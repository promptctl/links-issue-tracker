// Package workflows is the definition model for `lit workflows`:
// user-authored guidance that lit injects into agent-facing output at declared
// work-lifecycle moments.
//
// A workflow definition is a markdown file with YAML frontmatter, discovered
// recursively under a layer root (`.lit/workflows/` in the project,
// `<config>/workflows/` globally, embedded defaults last). The folder
// hierarchy is arbitrary and user-defined — the path carries no activation
// meaning; frontmatter alone decides where a definition activates, along
// three declarative dimensions:
//
//   - labels: the acted-on ticket carries any of the listed labels
//   - states: the ticket enters or exits any of the listed states
//   - events: any of the listed semantic events fired (see events.go)
//
// Within a dimension the listed values are alternatives (OR); a definition
// with several dimensions requires all of them (AND). A dimension left out
// constrains nothing. A definition with no dimensions at all is inert: it
// loads, it is visible, it never fires.
//
// Workflow bodies are injected text, never executed, and no lifecycle is
// enforced or gated — this package only answers "which guidance is in place,
// and does it apply to this moment".
package workflows

import (
	"cmp"
	"fmt"
	"path/filepath"
	"slices"

	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/templates"
)

// When says from which side a state activation observes a transition: the
// ticket entering the state, or exiting it. A transition between two states
// is expressible as exit-of-one plus enter-of-the-other; there is no separate
// transition concept.
type When string

const (
	WhenEnter When = "enter"
	WhenExit  When = "exit"
)

// StateActivation binds a definition to one state from one side. A state is a
// status name, held as text: the statuses are each workspace's to define, and
// one definition file can serve more than one workspace, so loading checks no
// name against a set. A binding to a name the workspace's set does not define
// never fires there, and lit workflows says so (Set.StatusWarnings).
// [LAW:one-type-per-behavior]
type StateActivation struct {
	State string
	When  When
}

// StatusWarnings is a warning for every state binding a definition makes to a
// name statuses does not define: a ticket only ever stands in a status of the
// workspace's set, so that binding never fires in it. In definition order.
// [LAW:no-silent-failure]
func (s Set) StatusWarnings(statuses model.StatusSet) []Warning {
	var warnings []Warning
	for _, def := range s.Definitions {
		for _, activation := range def.States {
			name := model.StatusName(activation.State)
			if !statuses.Defines(name) {
				warnings = append(warnings, Warning{Source: def.Source, Path: def.Path, Root: def.Root,
					Message: fmt.Sprintf("its %s binding never fires: %v", activation.When, model.UnknownStatusError{Name: name, Set: statuses})})
			}
		}
	}
	return warnings
}

// Definition is one loaded workflow definition: its identity, the activation
// dimensions parsed from frontmatter, the guidance body, and where it came
// from.
type Definition struct {
	// ID is the definition's primary key across layers: a nearer layer's
	// definition overrides a farther one with the same ID. Defaults to the
	// layer-relative path with the ".md" suffix removed and spaces replaced
	// by underscores.
	ID string
	// Name is an optional pretty name for display surfaces.
	Name string

	Labels []string
	States []StateActivation
	Events []Event

	// Body is the guidance markdown injected when the definition fires.
	Body string

	// Source is the layer the definition was resolved from; Path is its
	// layer-relative file path; Root is the directory Path is relative to,
	// empty for the embedded layer, which has no directory. All three exist
	// for display and debuggability, and Root is what tells apart two
	// LIT_WORKFLOW_PATH directories, which share one Source.
	Source templates.Source
	Path   string
	Root   string
}

// Location is where the definition's file can be opened: Root joined with
// Path, or Path alone for the embedded layer.
func (d Definition) Location() string {
	return joinRoot(d.Root, d.Path)
}

// Inert reports whether the definition declares no activation dimension at
// all. An inert definition never fires.
func (d Definition) Inert() bool {
	return len(d.Labels) == 0 && len(d.States) == 0 && len(d.Events) == 0
}

// Warning is a non-fatal problem found while loading definitions. Loading
// never fails a lit invocation; every problem becomes a warning for the
// observability surfaces to print. [LAW:no-silent-failure]
type Warning struct {
	Source  templates.Source
	Path    string
	Root    string
	Message string
}

// Location is where the warned-about file can be opened, as for Definition.
func (w Warning) Location() string {
	return joinRoot(w.Root, w.Path)
}

func joinRoot(root, path string) string {
	if root == "" {
		return path
	}
	return filepath.Join(root, path)
}

// Set is the merged, precedence-resolved collection of workflow definitions
// for a workspace, plus every warning produced while loading it.
type Set struct {
	// Definitions holds one definition per ID, nearest layer winning,
	// sorted by ID. Dispatch iterates this order; display reads
	// DefinitionsByLayer.
	Definitions []Definition
	Warnings    []Warning
}

// layerRank is the one statement of layer specificity, least specific first:
// the defaults the binary ships, then the directories LIT_WORKFLOW_PATH names,
// then the user's global definitions, then the project's own. Load's claim
// order (nearest first) is precedence; this rank is the reading order.
// [LAW:one-source-of-truth]
func layerRank(source templates.Source) int {
	switch source {
	case templates.SourceEmbedded:
		return 0
	case templates.SourcePath:
		return 1
	case templates.SourceGlobal:
		return 2
	case templates.SourceProject:
		return 3
	}
	// Load only ever stamps the four layers above; any other source is a
	// broken invariant, reported where it is found. [LAW:no-silent-failure]
	panic(fmt.Sprintf("workflows: no specificity rank for layer %q", source))
}

// DefinitionsByLayer returns the definitions least specific first: embedded
// defaults, then global, then project, each layer in ID order. It is a display
// view; Matching keeps the Set's ID order, so what fires and in what order is
// unchanged.
func (s Set) DefinitionsByLayer() []Definition {
	out := slices.Clone(s.Definitions)
	slices.SortStableFunc(out, func(a, b Definition) int {
		return cmp.Compare(layerRank(a.Source), layerRank(b.Source))
	})
	return out
}

// WarningsByLayer returns the warnings in the same least-specific-first order
// as DefinitionsByLayer, keeping load order within each layer.
func (s Set) WarningsByLayer() []Warning {
	out := slices.Clone(s.Warnings)
	slices.SortStableFunc(out, func(a, b Warning) int {
		return cmp.Compare(layerRank(a.Source), layerRank(b.Source))
	})
	return out
}

// Lookup returns the definition with the given ID, if one is loaded. IDs are
// unique within a resolved Set by construction (Load claims each ID once
// across layers), so at most one definition can match.
func (s Set) Lookup(id string) (Definition, bool) {
	for _, def := range s.Definitions {
		if def.ID == id {
			return def, true
		}
	}
	return Definition{}, false
}
