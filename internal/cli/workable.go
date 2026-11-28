package cli

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/annotation"
	"github.com/promptctl/links-issue-tracker/internal/app"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/selector"
	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/telemetry"
	"github.com/promptctl/links-issue-tracker/internal/workflows"
)

// backlog is the one consumer of gatherWorkableAnnotated's shared query
// through the workableView preset shape below. `next` has a genuinely different
// shape — a multi-step precedence over claim standings producing a
// discriminated outcome, not a single-row keep() over an ordered list — so it
// lives in its own file (next.go) rather than stretching this preset to fit a
// shape it wasn't designed for. [LAW:carrying-cost]

// workableKnobs carries the parsed values of every knob a workable view can
// expose. A view that does not expose a knob leaves it at the zero value,
// which every downstream stage already treats as "no narrowing" / "no-op".
// [LAW:dataflow-not-control-flow] downstream stages never ask which knobs
// exist; they consume the values unconditionally.
type workableKnobs struct {
	filter  workableFilter
	limit   storage.Limit
	columns []columnSpec
	all     bool
}

// workableView is the preset that specializes the one workable runner into a
// named command. The order/keep/render stages are function values so each
// preset is exactly the existing sort/selection/printer for that command —
// the runner itself stays branchless.
type workableView struct {
	name       string
	hasLimit   bool
	hasColumns bool
	order      func(rows []annotation.AnnotatedIssue, details map[model.ID]storage.IssueRelations, knobs workableKnobs)
	keep       func(rows []annotation.AnnotatedIssue) []annotation.AnnotatedIssue
	// render receives the relationship cells already derived from the rows and
	// the graph, so a view that lets its caller NAME a relation column cannot
	// render one without the data behind it. The runner owns that derivation
	// rather than each renderer, which is what keeps the next view added here
	// from re-introducing a projection whose `parent` and `blocked` cells are
	// permanently "-". [LAW:one-source-of-truth]
	// rows are what the view prints; facts are what is true of the whole queue
	// they were drawn from. They are separate because the per-row facts a
	// renderer prints are not all facts about the printed rows: "what closing
	// this unblocks" and the rank-inversion count are properties of the workable
	// queue, and computing them from the view makes them shrink as the view does,
	// silently. They are separate TYPES because with the queue as a second
	// []annotation.AnnotatedIssue, reading the wrong one would compile, run and
	// print a shorter truth. [LAW:types-are-the-program]
	render func(w io.Writer, columns []columnSpec, rows []annotation.AnnotatedIssue, facts queueFacts, details map[model.ID]storage.IssueRelations, cells map[model.ID]derivedColumns, cc claimContext, notice focusNotice) error
	// occasion builds the workflow event this view fires once render has
	// already succeeded on the same rows — backlog's is a constant (a
	// backlog-wide view names no single ticket), next's reads the one row
	// render just printed. [LAW:one-type-per-behavior] a third preset
	// function alongside order/keep/render, not a branch on view identity.
	occasion func(rows []annotation.AnnotatedIssue) workflows.Occasion
}

// usage derives the positional-argument error string from the knob set, in the
// fixed fragment order filters, assignee, all, limit, columns.
// [LAW:one-source-of-truth] the knobs a view exposes and the usage line that
// names them cannot drift.
func (v workableView) usage() string {
	parts := []string{"usage: lit " + v.name, "[--type ...] [--status ...] [--labels ...]", "[--assignee <user>]", "[--all]"}
	if v.hasLimit {
		parts = append(parts, "[--limit N]")
	}
	if v.hasColumns {
		parts = append(parts, "[--columns ...]")
	}
	return strings.Join(parts, " ")
}

// readinessColumnsFor builds the derived cells for annotated rows. `parent`
// comes from the graph; `blocked` comes from ClassifyReadiness.
// [LAW:one-source-of-truth] the annotation registry decides what blocks, and
// rendering may not carry a shorter list; deriving this cell from BlockedBy
// edges alone would carry exactly that shorter list, and it would disagree on
// screen for any row gated by an earlier sibling, a missing field, or a
// reserved blocking label.
//
// This is the ONLY producer of a blocked cell. `lit ls` runs the annotation
// pipeline when `blocked` is projected and lands here too, which is why there
// is one function rather than a shorter sibling.
func readinessColumnsFor(rows []annotation.AnnotatedIssue, details map[model.ID]storage.IssueRelations) map[model.ID]derivedColumns {
	out := make(map[model.ID]derivedColumns, len(rows))
	for _, row := range rows {
		out[row.ID] = derivedColumns{
			parentID: parentIDOf(details[row.ID]),
			blocked:  !ClassifyReadiness(row.Annotations).IsReady(),
		}
	}
	return out
}

func orderCanonical([]annotation.AnnotatedIssue, map[model.ID]storage.IssueRelations, workableKnobs) {
}

func keepAll(rows []annotation.AnnotatedIssue) []annotation.AnnotatedIssue { return rows }

// Each view answers a different question over the same query, and the answer
// is encoded entirely in its preset values:
// `backlog` — "why is the queue shaped this way": canonical rank order with
// blocked items interleaved at their ranked position, full per-row context.
var backlogView = workableView{
	name:     "backlog",
	hasLimit: true, hasColumns: true,
	order:    orderCanonical,
	keep:     keepAll,
	render:   printBacklogOutput,
	occasion: func([]annotation.AnnotatedIssue) workflows.Occasion { return backlogOccasion() },
}

// workableLeafFn binds a preset to the registry's leaf-declaration shape.
func workableLeafFn(view workableView) appLeafFn {
	return func() appLeaf { return workableLeaf(view) }
}

// workableLeaf is the single leaf behind every workable command. It declares
// the shared flags exactly once, marshals the workableFilter exactly once, and
// executes the fixed pipeline parse → gather → order → keep → limit → render.
// [LAW:single-enforcer] the flag surface and its marshaling live only here.
func workableLeaf(view workableView) appLeaf {
	fs := newCobraFlagSet(view.name)
	fs.Retire("by", "--by is retired here: this command reads no identity, because a lane belongs to the checkout — run it from the checkout that holds your work")
	filterFlags := registerWorkableFilter(fs)
	// [LAW:no-mode-explosion] This flag's cap is the focus label: it selects
	// between two values of ONE scope, it is deleted the day `focus` is, and no
	// stage downstream branches on it — runWorkable resolves it to a scope and
	// the pipeline consumes that. It exists so a scope stays a groove with the
	// way out written on it rather than a wall an agent can only escape by
	// deleting someone else's label.
	all := fs.Bool("all", false, "Ignore the focus scope and list the whole queue")
	limit := optionalInt(fs, view.hasLimit, "limit", "Limit results")
	columnsExpr := optionalString(fs, view.hasColumns, "columns", columnsFlagUsage())
	return appLeaf{fs: fs, positionals: 0, usage: view.usage(), work: func(ctx context.Context, inv Invocation, ap *app.App, positional []string) error {
		// One instant for the whole command. [LAW:no-ambient-temporal-coupling]
		now := time.Now()
		filter, err := filterFlags.parse(now)
		if err != nil {
			return err
		}
		// Parsed alongside the other flag boundaries, and so before the staleness
		// warning below prints: a bad column name must not reach the caller as a
		// rejection that already emitted output.
		columns, err := parseColumnSelection(*columnsExpr)
		if err != nil {
			return err
		}
		limitValue, err := parseLimit(*limit)
		if err != nil {
			return fmt.Errorf("parse --limit: %w", err)
		}
		// Backlog is exactly the "ordinary read command" surface: printed first,
		// so unpushed/unfetched drift is the first thing on screen rather than a
		// diagnostic nobody runs. (`next` — next.go — prints the same warning at
		// the same position, independently.)
		if err := printStalenessWarning(ctx, inv.Stderr, inv.Env, inv.Stdout, ap.Workspace, ap.Store, now); err != nil {
			return err
		}
		// Beside it, for the same reason: a config edit that is not in force is
		// a difference between what the reader expects and what lit runs on.
		configNotice, err := configStandingNotice(ctx, inv.Env, ap)
		if err != nil {
			return err
		}
		fmt.Fprint(inv.Stderr, configNotice)
		knobs := workableKnobs{
			filter:  filter,
			limit:   limitValue,
			columns: columns,
			all:     *all,
		}
		gathered, err := gatherWorkableAnnotated(ctx, inv.Env, ap, knobs.filter)
		if err != nil {
			return err
		}
		// The view's workload, as `lit next` records its own: what a duration
		// on this event was spent over. [LAW:one-source-of-truth] one key shape.
		telemetry.Count(ctx, view.name+".rows_gathered", len(gathered.rows))
		cc, err := gatherClaimContext(ctx, inv.Env, inv.Stdout, ap, now)
		if err != nil {
			return err
		}
		// The scope narrows MEMBERSHIP and nothing else, which is why it runs before
		// ordering rather than as one more sort: what is left is then in stored rank
		// order and the preamble that says so is true again. --all resolves to the
		// unfocused scope — the same value an unlabeled workspace produces — so one
		// partition serves every case and nothing downstream learns the flag exists.
		// [LAW:dataflow-not-control-flow]
		//
		// It owns this checkout's lanes and the rest of their epics exactly as
		// `lit next`'s does, so the work next routes over first is never missing
		// from the list. A dependency next hands back from outside them is not
		// this checkout's until `lit start` claims its lane; until then it shows
		// on the row it blocks, as that row's `blocked by:` line. The claim
		// context is read before the partition because the scope needs it.
		scope := gathered.scope.scopeFor(knobs.all).owning(ownScope(cc.standings, cc.self))
		scoped, excluded := scope.partition(gathered.rows, gathered.details)
		view.order(scoped, gathered.details, knobs)
		kept := view.keep(scoped)
		rows := storage.Cut(kept, knobs.limit)
		// Built AFTER the trim it reports, not beside the partition: --limit cuts
		// rows the scope kept, so a notice constructed two lines up could only ever
		// describe half the gap between what was gathered and what is printed —
		// and would print "Nothing is hidden" over the other half.
		//
		// trimmed spans keep → limit, not scope → limit, because the sentence it
		// feeds names --limit as the cause. keepAll is identity today, so the two
		// spans are equal and no output changes; they stop being equal the moment a
		// view keeps a subset, and the wider span would then report that view's own
		// drops as a --limit trim.
		// The endpoints say which narrowing is being measured.
		// [LAW:one-source-of-truth]
		//
		// ownOffPath is the scope's decision too, so it is read from kept, before
		// --limit: an own row the trim cut is still one the scope kept, and the
		// trim count is what accounts for it.
		notice := focusNotice{
			scope:      gathered.scope,
			applied:    !knobs.all,
			offPath:    withheldByScope(excluded),
			ownOffPath: rowIDs(slices.DeleteFunc(slices.Clone(kept), scope.onPath)),
			trimmed:    len(kept) - len(rows),
			escape:     "`lit " + view.name + " --all`",
		}
		notice.record(ctx)
		// Derived unconditionally from the rows and graph data already gathered
		// above: no extra query, and no branch deciding whether the renderer gets
		// its data. [LAW:dataflow-not-control-flow]
		if err := view.render(inv.Stdout, knobs.columns, rows, gathered.facts, gathered.details, readinessColumnsFor(rows, gathered.details), cc, notice); err != nil {
			return err
		}
		return dispatchOccasion(ctx, inv, ap.Workspace, view.occasion(rows))
	}}
}

// workableStatus refuses a --status no workable row can hold: closed, which
// would select nothing by construction, a question the user didn't mean to ask,
// and anything that names no state, a blank included. The status atom itself is
// the selector's, built from the same value. [LAW:no-silent-failure] lenient
// DefaultOpen coercion stays at ingestion boundaries (store/import); the CLI
// flag fails loudly instead.
func workableStatus(raw string) error {
	if state, err := model.ParseState(raw); err != nil || state == model.StateClosed {
		return model.ValidationError{Message: fmt.Sprintf("invalid --status %q (valid: open, in_progress)", raw)}
	}
	return nil
}

// workableFilterFlags is the narrowing surface `lit backlog` and `lit next`
// share: declared once, parsed once, into the one workableFilter both commands
// gather with. [LAW:single-enforcer] Two copies of this block are how the
// commands could come to disagree about what `--type bug --type task` means.
type workableFilterFlags struct {
	fs        *cobraFlagSet
	assignee  *[]string
	issueType *[]string
	status    *string
	labels    *[]string
}

// registerWorkableFilter declares the filter flags. The set-valued ones are
// StringArrays, so a second occurrence widens the set rather than replacing the
// first. [LAW:no-silent-failure]
func registerWorkableFilter(fs *cobraFlagSet) workableFilterFlags {
	return workableFilterFlags{
		fs:        fs,
		assignee:  fs.StringArray("assignee", assigneeFlagUsage),
		issueType: fs.StringArray("type", "Filter by issue type, comma-separated or repeated: "+issueTypeChoices()),
		status:    fs.String("status", "", "Filter by status: open|in_progress"),
		labels:    fs.StringArray("labels", "Labels all of which must match, comma-separated or repeated"),
	}
}

// parse reads the flag occurrences as the filter's selector, each flag the atom
// it stands for in `lit ls`, so a type or label the listing refuses is refused
// here too, with the same exit code.
func (f workableFilterFlags) parse(now time.Time) (workableFilter, error) {
	statuses := occurrence(f.fs.Changed("status"), *f.status)
	for _, raw := range statuses {
		if err := workableStatus(raw); err != nil {
			return workableFilter{}, err
		}
	}
	sel, err := flagSelector(now, []flagAtom{
		{flag: "status", path: storage.IssueStatus.Name(), op: selector.Eq, values: statuses},
		{flag: "type", path: storage.IssueType.Name(), op: selector.Eq, values: *f.issueType, split: true},
		{flag: "assignee", path: storage.IssueAssignee.Name(), op: selector.Eq, values: *f.assignee, split: true},
		{flag: "labels", path: storage.IssueLabels.Name(), op: selector.Eq, values: *f.labels, split: true, each: true},
	})
	return workableFilter{selector: sel}, err
}

// optionalString registers the flag only when the view exposes it; an
// unexposed knob reads as the zero value, which the pipeline treats as "no
// narrowing". A hidden-but-registered flag would silently accept input the
// command does not honor, so unexposed means unknown-flag, loudly.
// [LAW:no-silent-failure]
func optionalString(fs *cobraFlagSet, enabled bool, name, usage string) *string {
	if !enabled {
		return new(string)
	}
	return fs.String(name, "", usage)
}

func optionalInt(fs *cobraFlagSet, enabled bool, name, usage string) *int {
	if !enabled {
		return new(int)
	}
	return fs.Int(name, 0, usage)
}
