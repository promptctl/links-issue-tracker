package cli

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/model"
)

// columnSpec is one printable column: the name `--columns` accepts and the cell
// that name renders, carried on a single value.
//
// Keeping name and renderer on one value is what makes a column that is
// acceptable but unrenderable — or renderable but unnamed — unrepresentable
// rather than merely absent today. [LAW:one-source-of-truth] the column
// vocabulary is this table and nothing else.
type columnSpec struct {
	name string
	// source names the data this column's cell is computed from. Selecting a
	// column above sourceIssue is what makes the list path pay for the load it
	// names. [LAW:dataflow-not-control-flow] the load is chosen by a value
	// carried on the selected columns, never by a branch on column identity.
	//
	// A nil cells map renders these as "-" for every row, which is the honest
	// zero only for a projection that names no derived column — the case of
	// the fixed, source-constant projections that pass nil. A surface whose
	// caller CHOOSES the columns has to supply the map, or it accepts a name
	// it cannot render and prints a dash indistinguishable from a real "no
	// parent". That is why the workable runner derives the map for its views
	// instead of leaving each renderer to remember.
	source columnSource
	// render receives the issue's own derivedColumns rather than the whole
	// map, so a renderer cannot read another issue's relations.
	render func(issue model.Issue, cells derivedColumns) string
}

// columnSource is the data a column's cell is computed from, as an ORDERED
// ladder: each level subsumes the one below it, so a projection's requirement
// is the maximum over its columns and one load satisfies every column at or
// below it.
//
// The ordering is the whole point. Two levels cannot express "this column
// needs strictly more than that one", so `blocked` — which needs the annotation
// registry's verdict — could only declare the relation graph and be served it,
// and the same column name would print different values on `lit ls` and `lit
// backlog`. A bool has no way to say a column is under-served, so nothing would
// fail; the cell would just quietly mean less. [LAW:types-are-the-program] the
// ladder is the strongest true theorem about this domain — three levels,
// strictly ordered — and it moves the guarantee off the loader and onto the
// declaration: given what each column declares, columnSourceFor makes "served
// less than the projection's maximum rung" unrepresentable rather than merely
// absent today.
//
// Be precise about what that does NOT cover: the type cannot check that a
// column declares the RIGHT rung. Writing `source: sourceRelations` on `blocked`
// compiles cleanly and makes `lit ls --columns blocked` answer "a still-open
// dependency edge" while `lit backlog` answers the registry's kinds, so the
// compiler is not the thing standing between the repo and a regression here —
// TestColumnSourceLadder is, alongside both blocked-column agreement tests.
// Verified by mutation: that one-word downgrade builds with no error and fails
// four tests.
// [LAW:no-mode-explosion] a new level is a new constant here, not a new flag
// threaded through every loader.
type columnSource int

const (
	// sourceIssue: the issue row alone, no store round-trip beyond the listing.
	// The zero value, so a registry entry that names no source costs nothing —
	// which is the truth for every column rendered off model.Issue.
	sourceIssue columnSource = iota
	// sourceRelations: the canonical relation graph (storage.IssueRelations).
	sourceRelations
	// sourceReadiness: the annotation registry's readiness verdict, which is
	// computed over the relation graph and so subsumes sourceRelations.
	sourceReadiness
)

// columnRegistry is the vocabulary. Adding a column here is the whole change:
// the accept-set, the `--columns` help text, the rejection message's list of
// valid names, and the decision of what data to load are all derived from this
// slice, so none of them can be updated late or forgotten. The load follows
// because each entry declares its own source; a new column cannot be added and
// then served less data than its cell needs.
var columnRegistry = []columnSpec{
	{name: "id", render: func(i model.Issue, _ derivedColumns) string { return fmt.Sprint(i.ID) }},
	{name: "state", render: func(i model.Issue, _ derivedColumns) string { return formatIssueState(i) }},
	{name: "type", render: func(i model.Issue, _ derivedColumns) string { return string(i.IssueType) }},
	{name: "topic", render: func(i model.Issue, _ derivedColumns) string { return fmt.Sprint(i.Topic) }},
	{name: "priority", render: func(i model.Issue, _ derivedColumns) string { return i.Priority.String() }},
	{name: "title", render: func(i model.Issue, _ derivedColumns) string { return fmt.Sprint(i.Title) }},
	// rank is printable because it is the key `lit ls` orders by; a listing
	// that cannot show its own sort key forces the reader to infer the order.
	{name: "rank", render: func(i model.Issue, _ derivedColumns) string { return emptyDash(i.Rank) }},
	{name: "assignee", render: func(i model.Issue, _ derivedColumns) string { return emptyDash(fmt.Sprint(i.AssigneeValue())) }},
	{name: "labels", render: func(i model.Issue, _ derivedColumns) string {
		return emptyDash(labelSummary(i, ","))
	}},
	{name: "updated_at", render: func(i model.Issue, _ derivedColumns) string {
		return i.UpdatedAt.Format(time.RFC3339)
	}},
	{name: "created_at", render: func(i model.Issue, _ derivedColumns) string {
		return i.CreatedAt.Format(time.RFC3339)
	}},
	{name: "parent", source: sourceRelations, render: func(_ model.Issue, cells derivedColumns) string {
		return emptyDash(fmt.Sprint(cells.parentID))
	}},
	// blocked is sourceReadiness, not sourceRelations: it means "the annotation
	// registry says this cannot be pulled", which is a still-open dependency, an
	// earlier same-lane sibling still open, a missing required field, or a
	// reserved blocking label. The registry is the single authority on what blocks and
	// rendering may not carry a shorter list, so the cell is computed from the
	// verdict and never re-derived from edges. [LAW:one-source-of-truth]
	{name: "blocked", source: sourceReadiness, render: func(_ model.Issue, cells derivedColumns) string {
		return blockedLabel(cells.blocked)
	}},
}

// columnsByName indexes the registry for exact-name lookup. Derived, never
// hand-written: a registry entry with no index row is not expressible.
var columnsByName = func() map[string]columnSpec {
	byName := make(map[string]columnSpec, len(columnRegistry))
	for _, spec := range columnRegistry {
		byName[spec.name] = spec
	}
	return byName
}()

// mustColumns resolves a projection this package writes itself — the default,
// and the fixed projections of commands that take no `--columns` flag. Those
// names are source constants, so a miss is a programmer error and not a user's:
// it panics rather than rendering a short row, which is the same refusal to
// paper over a missing column that parseColumnSelection gives the CLI caller.
// [LAW:no-silent-failure]
func mustColumns(names ...string) []columnSpec {
	out := make([]columnSpec, 0, len(names))
	for _, name := range names {
		spec, ok := columnsByName[name]
		if !ok {
			panic(fmt.Sprintf("cli: internal projection names unknown column %q; valid columns: %s",
				name, strings.Join(sortedColumnNames(), ", ")))
		}
		out = append(out, spec)
	}
	return out
}

// defaultColumns is the projection a caller who names no columns gets. It is
// spelled once and resolved through the same registry every named column goes
// through, so the default cannot name a column that does not exist.
func defaultColumns() []columnSpec {
	return mustColumns("id", "state", "topic", "title")
}

// sortedColumnNames is the advertised vocabulary, in one order, for the help
// text and the rejection message alike — the two places a caller learns which
// names exist, kept identical by construction.
func sortedColumnNames() []string {
	names := make([]string, 0, len(columnRegistry))
	for _, spec := range columnRegistry {
		names = append(names, spec.name)
	}
	slices.Sort(names)
	return names
}

// columnsFlagUsage is the `--columns` help string. It enumerates the vocabulary
// so the names are discoverable without first provoking a rejection.
func columnsFlagUsage() string {
	return "Comma-separated output columns: " + strings.Join(sortedColumnNames(), ", ")
}

// parseColumnSelection is the one checkpoint for `--columns`. It turns the raw
// flag expression into the columns to render, or fails loudly with a usage
// error naming both the offending word and the full vocabulary.
//
// The output type is the proof: a []columnSpec can only be assembled here, out
// of registry entries, so no stage downstream can be holding a column name that
// nothing knows how to render — and none of them re-checks, because inland
// there is nothing left to check. Mapping a failure onto the success-shaped
// default projection would return a well-formed table under exit 0 for
// `--columns bogus` — a value with the exact shape of a real answer meaning "I
// could not do my job". [LAW:parse-dont-validate] [LAW:no-silent-failure]
func parseColumnSelection(expr string, fallback []columnSpec) ([]columnSpec, error) {
	names := splitCSV(strings.ToLower(expr))
	if len(names) == 0 {
		// An empty expression is the caller asking for nothing in particular,
		// which the default projection answers. splitCSV also drops empty
		// elements, so a stray comma lands here rather than in the reject set.
		// Only a NAMED column can be wrong. Which projection answers it is the
		// command's to say.
		return fallback, nil
	}
	out := make([]columnSpec, 0, len(names))
	for _, name := range names {
		spec, ok := columnsByName[name]
		if !ok {
			return nil, UsageError{Message: fmt.Sprintf(
				"unknown --columns name %q; valid columns: %s",
				name, strings.Join(sortedColumnNames(), ", "))}
		}
		out = append(out, spec)
	}
	return out, nil
}

// columnNames renders the selected columns' headers.
func columnNames(columns []columnSpec) []string {
	names := make([]string, 0, len(columns))
	for _, spec := range columns {
		names = append(names, spec.name)
	}
	return names
}

// columnSourceFor reports the data a projection needs: the maximum over its
// columns, because the ladder is ordered and each level subsumes the one below.
// This is the data-shaped signal the list path uses to decide what to load, and
// taking the MAXIMUM is what makes the decision total — every column in the
// projection is served at least what its cell is computed from, so no column can
// be quietly answered from less. A projection naming no derived column comes
// back sourceIssue, the zero, and costs nothing.
// [LAW:dataflow-not-control-flow] the load is a value derived from the selected
// columns; the loader's only branch is on this domain enum.
func columnSourceFor(columns []columnSpec) columnSource {
	source := sourceIssue
	for _, spec := range columns {
		source = max(source, spec.source)
	}
	return source
}
