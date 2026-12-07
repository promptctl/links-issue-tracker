package cli

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/annotation"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/telemetry"
)

// backlogPreamble is the legend for the view: the order, the hierarchy, and
// the three verdicts, so a reader reading top to bottom can read every row on
// first sight. It has to state how the layout says a group's fact, because the
// layout says it once — an agent that reads an epic's "blocked:" line and then
// finds no reason under a child must know the line above holds for it.
// [LAW:one-source-of-truth] The preamble is a map of the view; its verdict
// line is drawn from verdicts, the table the rows are judged by, so the two
// cannot name different verdicts.
var backlogPreamble = `Backlog by priority, then rank, highest first; blocked rows keep their place, so the order shows why.
Rows are indented under their epics; a line under an epic holds for every row beneath it.
` + verdictLegend() + `. Any other reason a row waits for is under it or on its epics' lines.
A lane another checkout holds refuses ` + "`lit start`" + ` without --take. Use ` + "`lit next`" + ` to pick work.`

// focusNotice is the one sentence a view owes its reader about WHICH rows it is
// answering over. It is printed on every run, focused or not, because "every
// workable item is here" and "only the focus path is here" are the two readings
// a reader picks between, and a view that says nothing leaves them picking by
// assumption.
//
// [FRAMING:representation] The notice is a map of the row set, so it carries
// every narrowing that stands between the gathered rows and the printed ones —
// the focus scope AND the --limit trim that runs after it. A notice derived
// from the scope alone could not see the second, and would print "Nothing is
// hidden" over a truncated list.
//
// It also names the rows the scope kept off the path because they sit in this
// checkout's lanes or the rest of their epics. A reader who could not tell them
// from path rows would take the epic they are in for part of the goal's chain.
type focusNotice struct {
	scope      focusScope
	applied    bool         // false when --all asked for the whole queue anyway
	offPath    withheldRows // rows the scope excluded from this view
	ownOffPath []model.ID   // ids the scope kept off the path, for this checkout's lanes and their epics
	trimmed    int          // rows --limit cut AFTER the scope partition
	escape     string
}

// line renders the notice: what the scope did, which of the rows it kept are
// off the path for this checkout's lanes and epics, then what --limit did.
// Separate clauses because they are separate causes, and one number covering
// two would tell a reader rows are off the focus path when --limit is what
// removed them. [LAW:one-source-of-truth]
func (n focusNotice) line() string {
	return n.scopeClause() + n.ownClause() + n.trimClause()
}

// record puts the notice's narrowings on the command's event: which goals
// narrowed the view, the rows the scope withheld, the rows it kept off the path
// for this checkout's lanes and epics, and how many --limit cut. The withheld
// rows are written as `lit next` writes its own, through the same encoder, so
// the off_path suffix means one shape on both commands. The goals are empty
// when nothing narrowed the run — an unfocused workspace, or --all.
// [LAW:nothing-unseen] [LAW:one-source-of-truth]
func (n focusNotice) record(ctx context.Context) {
	goals := []model.ID{}
	if n.applied {
		goals = append(goals, n.scope.goals...)
	}
	telemetry.Set(ctx, "backlog.focus_goals", model.RawIDs(goals))
	telemetry.Set(ctx, "backlog.off_path", offPathFacts(n.offPath))
	telemetry.Set(ctx, "backlog.own_off_path", model.RawIDs(n.ownOffPath))
	telemetry.Set(ctx, "backlog.trimmed", n.trimmed)
}

// scopeClause states what the focus scope did — the unfocused workspace stating
// the completeness, or a scope in force naming the goals, the count it
// withheld, and the flag that lifts it: a groove with the way out written on
// it, never a wall. It claims completeness only when --limit left the list
// whole, since "nothing is hidden" is a claim about the printed rows and not
// about the scope alone.
func (n focusNotice) scopeClause() string {
	switch {
	case !n.scope.active() && n.trimmed == 0:
		return "Nothing is hidden: every workable item is listed."
	case !n.scope.active():
		return "Every workable item is in scope."
	case !n.applied:
		return fmt.Sprintf("Focus is on %s; this run bypassed it and lists the whole queue.", n.scope.describe())
	}
	return fmt.Sprintf("Focused on %s — listing only its unfinished prerequisite path and this checkout's lanes with the rest of their epics, by priority, then rank; %d workable row(s) outside them are not shown (%s for the whole queue).", n.scope.describe(), len(n.offPath), n.escape)
}

// ownClause names the rows the scope kept although they are off the focus path,
// because they sit in this checkout's lanes or the rest of their epics, which
// the scope never narrows away. The rest of an epic may be held by another
// checkout, whose claim line says so; the clause says where a row sits, not who
// holds it. It is empty when there are none, which is every unfocused or --all
// run. [LAW:dataflow-not-control-flow] no such rows render the identity string.
func (n focusNotice) ownClause() string {
	if len(n.ownOffPath) == 0 {
		return ""
	}
	return fmt.Sprintf(" Off that path but in this checkout's lanes or their epics: %s.", model.JoinIDs(n.ownOffPath, ", "))
}

// trimClause names the narrowing the scope cannot see. It is empty when --limit
// cut nothing. [LAW:dataflow-not-control-flow] the zero trim renders the
// identity string rather than selecting a different notice.
func (n focusNotice) trimClause() string {
	if n.trimmed == 0 {
		return ""
	}
	return fmt.Sprintf(" --limit trimmed this run: %d more workable row(s) are not shown.", n.trimmed)
}

// emptyLine says WHICH emptiness this is. An empty focused view over a backlog
// that still holds off-path work is not an empty backlog, and answering both
// with "(backlog empty)" collapses two facts into one value the reader cannot
// pull apart again. [LAW:parse-dont-validate]
func (n focusNotice) emptyLine() string {
	if n.scope.active() && n.applied && len(n.offPath) > 0 {
		return fmt.Sprintf("(nothing workable on the focus path — %d row(s) off it, %s to see them)", len(n.offPath), n.escape)
	}
	return "(backlog empty)"
}

// viewInput is everything a workable view renders from, gathered and narrowed
// by the runner. rows are what the view prints; facts are what is true of the
// whole workable queue they were drawn from. A row's "unblocks" line and the
// inversion count come from facts, because both describe the queue rather than
// this view of it: read off rows, they would shrink as the view does, and the
// loss would land on the row that survived — a narrowing that cuts the
// DEPENDENT deletes the leverage line from the PREREQUISITE's row, and nothing
// on screen prompts the reader to doubt it. They are separate TYPES so reading
// the wrong one cannot compile. [LAW:types-are-the-program]
//
// paths holds the epics above each row, outermost first, from the ancestry the
// gather already loaded, so drawing the hierarchy costs no query.
type viewInput struct {
	columns []columnSpec
	rows    []annotation.AnnotatedIssue
	facts   queueFacts
	details map[model.ID]storage.IssueRelations
	cells   map[model.ID]derivedColumns
	paths   epicPaths
	cc      claimContext
	notice  focusNotice
	now     time.Time
}

// epicPath is the epics a row sits under, outermost first: the headers the
// backlog draws above it, in the order it draws them. It is epicChains read for
// drawing — the other way round, and holding the epics' titles.
type epicPath []model.Issue

// epicPaths is the path of every row the view prints.
type epicPaths map[model.ID]epicPath

// of is id's path. Every printed row's path is read before the layout, so a row
// without one is a bug, and it panics, as epicChains.of does, rather than
// drawing the row at the margin under no epic. [LAW:no-silent-failure]
func (p epicPaths) of(id model.ID) epicPath {
	path, read := p[id]
	if !read {
		panic(fmt.Sprintf("epicPaths: %s was not among the rows the paths were read for", id))
	}
	return path
}

// epicPathsOf reads each row's path off the ancestry the gather loaded:
// epicChains holds the epics above a row nearest first, and a path is read from
// the outside in. Every row's chain was loaded, and every epic on one, so a
// missing one panics in the accessors rather than drawing a row under no epic.
// [LAW:no-silent-failure]
func epicPathsOf(rows []annotation.AnnotatedIssue, ancestry epicAncestry) epicPaths {
	paths := make(epicPaths, len(rows))
	for _, row := range rows {
		chain := ancestry.above.of(row.ID)
		path := make(epicPath, len(chain))
		for i, id := range chain {
			path[len(chain)-1-i] = ancestry.epic(id).Issue
		}
		paths[row.ID] = path
	}
	return paths
}

// printBacklogOutput writes the preamble, the notice, the laid-out rows, and
// the rank-inversion tail. With no rows, the notice's empty line stands where
// the rows would be, and the tail still runs: a view narrowed to nothing still
// owes the repo's rank inversions, and an early return here would be a filter
// deciding whether a repo-wide warning is shown.
// [LAW:dataflow-not-control-flow]
//
// It hands back how many rows it judged each verdict, for the runner to put on
// the command's event: the verdicts are the view's decisions, and the runner
// holds the run's event. [LAW:nothing-unseen]
func printBacklogOutput(w io.Writer, in viewInput) (verdictCounts, error) {
	rows, counts := layoutBacklog(in)
	lines := append([]string{backlogPreamble, in.notice.line(), strings.Repeat("─", 80), ""}, rows...)
	if len(in.rows) == 0 {
		lines = append(lines, in.notice.emptyLine())
	}
	for _, line := range lines {
		if _, err := fmt.Fprintln(w, line); err != nil {
			return counts, err
		}
	}
	return counts, printRankInversions(w, in.facts.RankInversions())
}

// rowVerdict is what a reader most needs from a row at a glance: can it be
// started, and if not, is the open row directly above the only thing in the
// way. It is computed from the row's blocking reasons and the row printed
// above it — never from status — so it agrees with readiness by construction.
// [LAW:types-are-the-program]
type rowVerdict int

const (
	verdictReady rowVerdict = iota
	verdictQueued
	verdictBlocked
)

// verdictDefinition is a verdict as the row prints it and as the legend
// defines it.
type verdictDefinition struct{ name, means string }

// verdicts is every verdict's definition: the one table the rows, the legend,
// the counts and the widest name are read from, and that `lit backlog --help`
// is held to. [LAW:one-source-of-truth]
var verdicts = [...]verdictDefinition{
	verdictReady:   {"ready", "nothing blocks it"},
	verdictQueued:  {"queued", "waits for the row directly above it"},
	verdictBlocked: {"blocked", "waits for something else"},
}

func (v rowVerdict) String() string { return verdicts[v].name }

// verdictLegend is the legend's verdict line: every verdict with what it
// means, in verdict order.
func verdictLegend() string {
	defined := make([]string, len(verdicts))
	for i, v := range verdicts {
		defined[i] = v.name + ": " + v.means
	}
	return strings.Join(defined, " · ")
}

// verdictWidth is the widest verdict, so the ids after it line up.
var verdictWidth = len(slices.MaxFunc(verdicts[:], func(a, b verdictDefinition) int { return cmp.Compare(len(a.name), len(b.name)) }).name)

// verdictCounts is how many printed rows were judged each verdict.
type verdictCounts [len(verdicts)]int

// record puts every verdict's count on the command's event, zero included, so
// a view that judged no row ready says so rather than saying nothing.
func (c verdictCounts) record(ctx context.Context, view string) {
	for verdict, n := range c {
		telemetry.Count(ctx, view+".rows_"+rowVerdict(verdict).String(), n)
	}
}

// printedRow is one row as the layout reads it: the issue, the epics
// it sits under, its lane, and what holds it back, each read once, so the
// header above a row and the row's own verdict read one value.
// [LAW:one-source-of-truth]
type printedRow struct {
	annotation.AnnotatedIssue
	path    epicPath
	lane    model.LaneID
	reasons []BlockingReason
}

// printedRowsOf reads every row the view prints. The gather loads the
// relations of every row it keeps, so a row without them is a bug, and it
// panics rather than taking the zero parent's lane. [LAW:no-silent-failure]
func printedRowsOf(in viewInput) []printedRow {
	rows := make([]printedRow, len(in.rows))
	for i, entry := range in.rows {
		relations, read := in.details[entry.ID]
		if !read {
			panic(fmt.Sprintf("backlog: %s was printed without its relations", entry.ID))
		}
		rows[i] = printedRow{
			AnnotatedIssue: entry,
			path:           in.paths.of(entry.ID),
			lane:           model.LaneOf(entry.Issue, relations.Parent),
			reasons:        ClassifyReadiness(entry.Annotations).BlockingReasons(),
		}
	}
	return rows
}

// judgeRow reads a row's verdict off its reasons, the row printed directly
// above it, and the epic headers it sits under, and returns the reasons the
// row still has to say: every one the screen does not already say.
//
// Two things on screen say a reason. An earlier same-lane sibling that IS the
// row above is said by the layout: rank order put it there, and "queued" names
// it. A reason an open header states is said on that header. Every other
// reason still has to be said, so a queued row can carry more beneath it. The
// verdict reads the whole list, because a reason a header says still holds the
// row. A sibling that is not the row above — a --limit or focus cut it, or
// another lane interleaved — is not on screen, so it keeps its full phrase and
// the row reads blocked. [FRAMING:representation]
func judgeRow(reasons []BlockingReason, above model.ID, open []epicHeader) (rowVerdict, []BlockingReason) {
	behind := func(reason BlockingReason) bool { return reason.inWaitersLane() && reason.ticket() == above }
	said := func(reason BlockingReason) bool {
		return behind(reason) || slices.ContainsFunc(open, func(header epicHeader) bool { return header.stating(reason) })
	}
	rest := slices.DeleteFunc(slices.Clone(reasons), said)
	switch {
	case len(reasons) == 0:
		return verdictReady, rest
	case slices.ContainsFunc(reasons, behind):
		return verdictQueued, rest
	default:
		return verdictBlocked, rest
	}
}

// epicHeader is an epic's line on screen and the reasons it states for every
// row beneath it, as the rows carry them: passed down from this epic.
type epicHeader struct {
	epic   model.Issue
	states []BlockingReason
}

// stating reports whether this header already said reason, a reason a row
// below it carries.
func (h epicHeader) stating(reason BlockingReason) bool {
	return slices.ContainsFunc(h.states, func(stated BlockingReason) bool { return sameReason(stated, reason) })
}

// reasonLines is the header's reasons worded as the epic's own, because on the
// epic's own line "via epic E" would only repeat the line it sits on. The
// wording drops the via; the reasons the header holds keep it.
func (h epicHeader) reasonLines() []string {
	own := slices.Clone(h.states)
	for i := range own {
		own[i].Via = ""
	}
	return reasonLines(own)
}

// sameReason compares two reasons by what they say and where they were passed
// from: the kind, its detail and the epic it came through.
func sameReason(a, b BlockingReason) bool {
	return a.Kind == b.Kind && a.Detail == b.Detail && a.Via == b.Via
}

// sharedPassedReasons is what an epic's header states: the reasons the epic
// passes down that EVERY row in its run carries. A reason only some of them
// carry — the epic is blocked by one of its own children, which is not held by
// itself — stays on the rows it holds, so "a line under an epic holds for every
// row beneath it" is true of every line printed there. The run is the rows from
// here on whose path still has the epic at this depth.
// [LAW:one-source-of-truth] the header is derived from the rows' own reasons,
// so it cannot claim a block readiness did not find.
func sharedPassedReasons(epic model.ID, depth int, rest []printedRow) []BlockingReason {
	var shared []BlockingReason
	for i, row := range rest {
		if len(row.path) <= depth || row.path[depth].ID != epic {
			break
		}
		passed := slices.DeleteFunc(slices.Clone(row.reasons), func(reason BlockingReason) bool {
			return reason.Via != epic
		})
		if i == 0 {
			shared = passed
			continue
		}
		shared = slices.DeleteFunc(shared, func(reason BlockingReason) bool {
			return !slices.ContainsFunc(passed, func(other BlockingReason) bool { return sameReason(reason, other) })
		})
	}
	return shared
}

// layoutBacklog lays the rows out under their epics, in the order they arrive
// (by priority, then rank), as the lines to print. Pure: the decisions — which headers open, what each states,
// each row's verdict and the reasons left for it to say — are made here, and
// printBacklogOutput only writes. [LAW:effects-at-boundaries]
//
// Before each row, the headers on screen are cut back to the longest prefix
// they share with the row's path, and the rest of its path opens. That one rule
// draws nesting, a standalone row (an empty path, back at the margin), and a
// run that resumes after another epic's rows interrupted it (its header opens
// again, because a reader who scrolled past the first one no longer has it).
// [LAW:dataflow-not-control-flow]
func layoutBacklog(in viewInput) ([]string, verdictCounts) {
	rows := printedRowsOf(in)
	var lines []string
	var counts verdictCounts
	var open []epicHeader
	var above backlogRun
	for i, row := range rows {
		open = open[:sharedDepth(open, row.path)]
		for depth := len(open); depth < len(row.path); depth++ {
			header := epicHeader{epic: row.path[depth], states: sharedPassedReasons(row.path[depth].ID, depth, rows[i:])}
			open = append(open, header)
			lines = append(lines, indentAt(depth)+fmt.Sprintf("%s  %s", header.epic.ID, header.epic.Title))
			lines = append(lines, indented(indentAt(depth)+contextIndent, header.reasonLines())...)
		}

		verdict, rest := judgeRow(row.reasons, above.row, open)
		counts[verdict]++
		rowIndent := indentAt(len(row.path))
		lines = append(lines, fmt.Sprintf("%s%2d. %-*s  %s", rowIndent, i+1, verdictWidth, verdict, formatIssueColumns(row.Issue, in.columns, "  ", in.cells)))

		group := above.advance(in.cc, row.ID, row.lane, in.now)
		context := reasonLines(rest)
		if row.Category() == model.CategoryActive {
			context = append(context, fmt.Sprintf("%s: %s", row.StatusName(), inProgressSuffix(row.AnnotatedIssue, group.laneHeld, in.now)))
		}
		context = append(context, nonEmpty(group.claim)...)
		context = append(context, nonEmpty(idListLine("unblocks", in.facts.Unblocks(row.ID)))...)
		lines = append(lines, indented(rowIndent+contextIndent, context)...)

		above = group.run
	}
	return lines, counts
}

// sharedDepth is how many of the headers on screen the path still sits under.
func sharedDepth(open []epicHeader, path epicPath) int {
	depth := 0
	for depth < len(open) && depth < len(path) && open[depth].epic.ID == path[depth].ID {
		depth++
	}
	return depth
}

// indentAt is the margin of a line at depth in the hierarchy: one indent per
// epic above it, the width every context line already uses.
func indentAt(depth int) string { return strings.Repeat(contextIndent, depth) }

func indented(indent string, lines []string) []string {
	out := make([]string, len(lines))
	for i, line := range lines {
		out[i] = indent + line
	}
	return out
}

// nonEmpty is the line text as a list: none for the empty string, which is
// every context producer's "nothing to say". [LAW:dataflow-not-control-flow]
func nonEmpty(line string) []string {
	if line == "" {
		return nil
	}
	return []string{line}
}

// reasonLines says reasons the way every backlog line says them, on a row or
// on an epic's header: open dependencies as concrete ids on a "blocked by:"
// line, since closing one is the remedy, and every other kind through
// BlockingReason.Phrase on a "blocked:" line, joined by "; ".
// [LAW:one-source-of-truth] the registry is the single authority on what
// blocks, Phrase on how it reads; rendering may not carry a shorter list of
// either.
func reasonLines(reasons []BlockingReason) []string {
	return append(nonEmpty(listLine("blocked", "; ", nonDependencyPhrases(reasons))), nonEmpty(idListLine("blocked by", dependencyLabels(reasons)))...)
}

// nonDependencyPhrases is reasons' phrases, less the dependencies that
// reasonLines names on their own line. The sibling gate names its blocker too,
// because the remedy differs from a declared edge's — close, re-rank, or
// re-lane the sibling, never `lit dep`.
func nonDependencyPhrases(reasons []BlockingReason) []string {
	return phrases(slices.DeleteFunc(slices.Clone(reasons), func(reason BlockingReason) bool {
		_, ok := reason.dependency()
		return ok
	}))
}

// backlogRun is the row printed above, and the lane whose claim the rows above
// already described. A claim
// is a fact about a lane, not a row — every member of a lane shares one claim —
// so a list that derived it per row would print the same sentence verbatim
// under each sibling and bury the lines that ARE per-row.
// [LAW:one-source-of-truth] The row that opens a run is where the fact is
// stated; the rows below it read it from there. The zero value has stated
// nothing, so row 1 always opens.
//
// Adjacency, not a set of every lane seen: a run that resumes further down the
// list states its claim again, because a reader who has scrolled past the first
// mention no longer has it on screen.
//
// claim is the claim text standing over the reader — carried alongside the lane
// that owns it, so a row can tell whether staying silent would leave a claim
// standing that is not true of it.
type backlogRun struct {
	row   model.ID
	lane  model.LaneID
	claim string
}

// backlogRowContext is the lane-scoped half of one row's context, resolved
// against the run above it, together with the run it leaves behind. Returning
// both from one call keeps them honest: the run recorded is by construction
// the run just rendered. [LAW:one-source-of-truth]
//
// The zero value of claim carries two facts at once — "the row above said it"
// and "there is nothing to say" — because both are the same instruction to the
// printer. [LAW:dataflow-not-control-flow]
type backlogRowContext struct {
	claim string
	run   backlogRun
	// laneHeld is whether anybody holds this row's lane right now. It is
	// resolved here, beside the claim line and off the same lane, because the
	// two describe one hold: an "<status>: ... (ORPHANED)" line above a
	// claim line naming a live worktree is a self-contradiction, and deriving
	// both from one lookup is what makes it unspellable. [LAW:one-source-of-truth]
	laneHeld bool
}

// advance resolves what row, in lane, states for itself given the run above
// it. The claim is looked up on every row; only the values differ.
func (above backlogRun) advance(cc claimContext, row model.ID, lane model.LaneID, now time.Time) backlogRowContext {
	// formatClaimLine answers "" and false for an unclaimed lane: "" is already
	// the printer's "no line" value, and false is the lane nobody holds.
	claim, held := formatClaimLine(cc, lane, now)
	here := backlogRun{row: row, lane: lane, claim: claim}
	return backlogRowContext{
		claim:    openingRun(claimStatement(here.claim, above.claim), here.lane, above.lane),
		run:      here,
		laneHeld: held,
	}
}

// claimStatement is what a row states when it opens a lane run. A run that
// opens unclaimed says so when a claim is standing above it: otherwise its
// blank would mean both "this lane is unclaimed" and "this row continues the
// claimed lane above", an absence shaped like an answer — and misreading who
// holds a lane is the kind of thing an agent then routes on.
// [FRAMING:representation]
//
// Only when something is standing, because LaneOf gives a leaf with no epic
// parent a lane of one keyed by its own id, so every standalone row opens its
// own lane run, and nearly every lane is unclaimed — marking them all would put
// a line under almost every row. With nothing standing there is nothing to
// correct and silence is already unambiguous.
func claimStatement(claim, standing string) string {
	if claim == "" && standing != "" {
		return "unclaimed"
	}
	return claim
}

// openingRun returns value when subject differs from the subject the row above
// stated, and the zero value when the run continues.
//
// A subject need only be comparable, never a string. Requiring a string would
// force callers to hand over a rendering of the value instead of the value,
// and LaneID.String — which exists "for logs and test failures" — is lossy: it
// joins epic and lane with "#", so epic "AB" lane "C#D" reads the same as epic
// "AB#C" lane "D", and a solo lane renders as a bare issue id that an
// epic-scoped lane can also spell. Two distinct lanes comparing equal would
// swallow a claim line the reader is owed. [LAW:types-are-the-program] the
// constraint is comparability, so that is what the signature asks for.
func openingRun[T any, S comparable](value T, subject, above S) T {
	if subject == above {
		var restated T
		return restated
	}
	return value
}
