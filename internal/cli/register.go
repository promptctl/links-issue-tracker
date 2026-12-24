package cli

import (
	"context"
	"fmt"
	"io"
	"math"
	"strings"

	"github.com/promptctl/links-issue-tracker/internal/app"
	"github.com/promptctl/links-issue-tracker/internal/environ"
	"github.com/promptctl/links-issue-tracker/internal/telemetry"
	"github.com/promptctl/links-issue-tracker/internal/workspace"
	"github.com/spf13/cobra"
)

// allPositionals lets every non-flag token reach a leaf's positionals, for the
// leaves whose argument list has no fixed arity (`rank set` takes a whole id
// sequence). splitArgs treats the count as a ceiling, so this admits any number
// rather than demanding one. [LAW:types-are-the-program] the unbounded arity is
// stated in the leaf's own declaration, not left for the body to re-derive.
const allPositionals = math.MaxInt

// CommandSpec is the data form of a CLI subcommand. Hand registration would
// encode the variability in an imperative call sequence; representing each
// subcommand as a row in a table lets newRootCommand run the same loop every
// time. [LAW:dataflow-not-control-flow]
type CommandSpec struct {
	Name    string
	Summary string
	GroupID string
	Run     CommandRunner
	// Subcommands is the visible first-argument tree for a family command (nil
	// for a leaf command). It is the registry's authoritative answer to "what
	// can follow this command", which the shell-completion projection reads so
	// the scripts cannot enumerate a subcommand the registry doesn't.
	// [LAW:one-source-of-truth]
	Subcommands []SubcommandSpec
	// Hidden keeps a real, dispatchable command out of the advertised surface —
	// root `--help` and the shell-completion projection — without removing it
	// from dispatch. A retired command stays invocable so it answers with a
	// documented pointer rather than cobra's bare "unknown command", but the
	// curated surface no longer lists it. Visibility is a typed property of the
	// spec, declared once here and read by both the cobra registration and the
	// completion model, so the two cannot disagree. [LAW:one-source-of-truth]
	Hidden bool
	// Retired marks a row kept only as a pointer: the command still dispatches
	// (a stale invocation gets its documented replacement, not cobra's
	// unknown-command noise) but it is withdrawn from the taught surface, so
	// shipped templates must not name it. Distinct from Hidden, which conceals
	// a live command without withdrawing it — the template dispatch gate reads
	// this field, never Hidden and never exit codes, because a retired command
	// exits 3 only at runtime while the gate runs at build time.
	// [LAW:types-are-the-program] retirement is a stated property of the spec,
	// not an inference from which runner it happens to hold. retiredSpec is
	// the one authoring path; the type cannot refuse a same-package literal
	// that states this field alone, so the registry coherence test is what
	// holds every retired row to all three retirement facets.
	Retired bool
}

// SubcommandSpec is one legal first-argument name plus its own nested tree
// (e.g. `sync remote` carries `ls`). Names here are derived from the owning
// commandFamily table, never restated. [LAW:one-source-of-truth]
// Hidden and Retired mean what they mean on CommandSpec, and the tree carries
// every row with both stated, as the registry carries every command: each
// consumer filters for its own surface, so completion drops a hidden row while
// the template dispatch gate still sees a retired one.
type SubcommandSpec struct {
	Name        string
	Subcommands []SubcommandSpec
	Hidden      bool
	Retired     bool
}

// CommandRunner is the fully-wrapped passthrough handler. Each spec's Run
// captures the workspace/app/validation pipeline appropriate for that command,
// so the registrar loop that turns specs into cobra commands does not branch
// on command identity.
type CommandRunner func(args []string) error

// GroupSpec is a cobra group rendered into the root command's help.
type GroupSpec struct {
	ID    string
	Title string
}

// commandGroups is the canonical group list used in the root help output.
var commandGroups = []GroupSpec{
	{ID: "bootstrap", Title: "Human Bootstrap"},
	{ID: "operations", Title: "Agent Operations"},
	{ID: "structure", Title: "Dependencies & Structure"},
	{ID: "data", Title: "Sync & Data"},
	{ID: "maintenance", Title: "Setup & Maintenance"},
	// Issue Retention holds the admin quartet (archive/unarchive/delete/restore) —
	// the RetentionAction axis of the transition sum, distinct from the core
	// status lifecycle (start/done/close/open). It sits low so the high-traffic
	// lifecycle verbs stand out in Agent Operations rather than being crowded by
	// the rare retention verbs. [LAW:one-type-per-behavior] the group boundary
	// mirrors the model's StatusAction/RetentionAction partition, not an ad-hoc
	// visual grouping.
	{ID: "retention", Title: "Issue Retention"},
	{ID: "guidance", Title: "Guidance & Tooling"},
}

// subcommandRow pairs one legal subcommand name with whatever that family's
// rows carry: access+handler for app families, a handler for workspace
// families, a completion script for the completion family. The routing
// behavior is identical across families, so it is written once and the
// variability lives in the payload value. [LAW:one-type-per-behavior]
type subcommandRow[P any] struct {
	name    string
	payload P
	// hidden keeps a real, dispatchable subcommand out of the advertised
	// surface (usage, help, completion) without removing it from resolve. The
	// background sync entrypoints are the only such rows. Visibility is a typed
	// property here, not a name omitted from a usage string by convention.
	// [LAW:types-are-the-program]
	hidden bool
	// retired, when non-nil, withdraws the subcommand: resolve answers every
	// invocation of it with this pointer, and the projection marks it Retired.
	// The whole answer is carried, not just its guidance half: the invoked path
	// the message names is the family's name joined to the row's, which
	// resolve's argv cannot supply — args[0] is the bare subcommand token, so an
	// error built from it would tell a caller who typed `lit bulk import` that
	// "import" was retired.
	retired *RetiredCommandError
	// nestedHelp, when non-nil, marks this subcommand as itself a command group
	// and carries that group's whole help answer — always the nested family's
	// own help(), never restated. [LAW:one-source-of-truth]
	// It lets the OUTER resolve answer `parent sub --help` itself: the dispatch
	// pipeline between the outer resolve and the nested family's own resolve
	// acquires the workspace, store, or app the real subcommand needs, and a
	// help request must acquire nothing — under store contention the nested
	// resolve would otherwise be reached only after a blocking open, or never.
	nestedHelp *HelpRequestedError
}

// commandFamily is the single source of truth for a subcommand family: which
// first arguments are legal and what each one means.
// [LAW:one-source-of-truth] Per-family path validators, args[0] string tests
// selecting read vs write, and per-family dispatch switches would each be a
// drifting copy of this table, repeating the usage string and the legal-name
// set independently.
type commandFamily[P any] struct {
	usage string
	// detail is the family's long-form description, printed above its usage
	// line when help is asked for; empty for a family whose usage says enough.
	detail      string
	subcommands []subcommandRow[P]
}

// help is the family's answer to a help request: its description, then its
// usage line. The top-level resolve and an outer family's nestedHelp both read
// it, so a group's help reads the same however it is reached.
// [LAW:one-source-of-truth]
func (f commandFamily[P]) help() *HelpRequestedError {
	return &HelpRequestedError{Usage: f.usage, Detail: f.detail}
}

// resolve returns the payload of the subcommand named by args[0].
// Lookup is validation: a missing, unknown, or flag-shaped first argument
// fails with the family usage before any app opens, so resolution cannot
// depend on a validator having run earlier. [LAW:no-ambient-temporal-coupling]
// The one flag-shaped exception is a help request, which is an answer, not a
// failure: the family's help() is its answer, and recognizing -h/--help here — at
// the one resolve every family, nested families included, routes through —
// means no group can answer help with an error. [LAW:single-enforcer]
// The match is exact — argv tokens arrive verbatim from the shell, and a
// table that trimmed names would claim inputs as legal that no dispatch
// ever honored. [FRAMING:representation]
//
// A matched subcommand is added to the invocation event's command path here,
// at the one resolve every family routes through, so an invocation a family
// answers itself — a nested family's help — is named as deep as it reached.
// [LAW:single-enforcer]
func (f commandFamily[P]) resolve(ctx context.Context, args []string) (P, error) {
	var zero P
	if len(args) == 0 {
		return zero, UsageError{Message: f.usage}
	}
	if isHelpFlag(args[0]) {
		return zero, *f.help()
	}
	for _, s := range f.subcommands {
		if s.name == args[0] {
			telemetry.Subcommand(ctx, s.name)
			// A retired row answers here, ahead of the parse and the workspace
			// open every pipeline runs after resolve, so its pointer reaches the
			// caller even outside a git repo. [LAW:no-silent-failure]
			if s.retired != nil {
				return zero, *s.retired
			}
			if s.nestedHelp != nil && len(args) > 1 && isHelpFlag(args[1]) {
				return zero, *s.nestedHelp
			}
			return s.payload, nil
		}
	}
	// [LAW:types-are-the-program] a typed usage refusal, not errors.New: the
	// untyped form would fall through every errors.As sink to the generic
	// "command_failed" reason, whose retry-then-doctor remediation can never
	// succeed for a bad path.
	return zero, UsageError{Message: f.usage}
}

// isHelpFlag is the one definition of a help request at a family's argv
// position: the token parsed by the help flag every leaf declares, so its value
// is the request at every level — `--help=true` asks, `--help=false` does not.
// A token that does not parse as that flag is no request, and falls through to
// the family's own refusal. [LAW:one-source-of-truth]
func isHelpFlag(arg string) bool {
	fs := newCobraFlagSet("")
	return fs.Parse([]string{arg}) == nil && *fs.help
}

// subcommandSpecs projects every row of the family, its visibility and
// retirement stated, from the one table resolve also reads — so completion, the
// template dispatch gate and dispatch can never disagree.
// [LAW:one-source-of-truth] A retired row is Hidden by construction: a
// withdrawn subcommand cannot still be advertised.
func (f commandFamily[P]) subcommandSpecs() []SubcommandSpec {
	subs := make([]SubcommandSpec, len(f.subcommands))
	for i, s := range f.subcommands {
		subs[i] = SubcommandSpec{Name: s.name, Hidden: s.hidden || s.retired != nil, Retired: s.retired != nil}
	}
	return subs
}

// nestUnder grafts a nested family's names beneath the subcommand named name,
// so a sub-subcommand surface (e.g. `sync remote ls`) is derived from that
// family rather than restated in the completion scripts. It panics when name is
// absent: the wiring topology and the family table must agree, and a silent
// miss would reintroduce exactly the drift this projection removes.
// [LAW:no-silent-failure]
func nestUnder(subs []SubcommandSpec, name string, children []SubcommandSpec) []SubcommandSpec {
	for i := range subs {
		if subs[i].Name == name {
			subs[i].Subcommands = children
			return subs
		}
	}
	panic(fmt.Sprintf("completion: no subcommand %q to nest under", name))
}

// appSubcommand is the row payload for app-mode families: the access the
// subcommand needs and the leaf that runs once the app is open in that
// mode. One row answers legality, access, and dispatch together, so the
// three can never disagree. [LAW:one-source-of-truth]
type appSubcommand struct {
	access  app.AccessMode
	declare appLeafFn
}

// retiredSubcommand builds the whole row for a subcommand retired from a
// family's surface, mirroring retiredSpec at the top level: the path the error
// names is this call's own two arguments joined. The row carries no payload,
// since resolve answers it before a payload is read. [LAW:single-enforcer] one
// authoring path for a subcommand retirement, in a family of any row type.
func retiredSubcommand[P any](family, name, replacement string) subcommandRow[P] {
	return subcommandRow[P]{
		name:    name,
		retired: &RetiredCommandError{Command: family + " " + name, Replacement: replacement},
	}
}

// leaf is a leaf command's two phases, split at the line acquisition must not
// cross. fs and positionals are the DECLARATION — the flag surface, plus how
// many leading argv tokens are the command's own positionals rather than flag
// values — and work is everything that needs the acquired resource R. Building
// this value opens nothing, which is precisely what lets the pipeline below
// render help, or reject a bad flag, with no workspace, store, or app.
//
// [LAW:decomposition] Fused inside one handler body, the only way to reach the
// flag surface would be to run the handler, and the only way to run the
// handler would be through an acquisition help never needs.
// [LAW:one-type-per-behavior] app-mode and workspace-mode leaves differ only in
// which resource their work takes, so they are one type over R, not two.
type leaf[R any] struct {
	fs          *cobraFlagSet
	positionals int
	// usage is the sentence the arity refusal prints: the act that works, in the
	// leaf's own words. WHETHER to refuse a surplus positional is a universal
	// rule and lives in parseLeaf; WHAT to tell the caller instead is local
	// knowledge and lives here. `lit dep add a b` is a caller who believes both
	// ids are positional, and "takes one positional argument" answers the wrong
	// question — "use <id> --blocked-by <id>" names the act. A remediation that
	// names no working act is a defect, so the generic phrasing is the
	// fallback, never the goal.
	// [LAW:decomposition] the rule is shared, the guidance is the leaf's.
	usage string
	work  func(ctx context.Context, inv Invocation, res R, positional []string) error
}

// adaptLeaf carries a leaf's DECLARATION across to a leaf over a different
// resource type, rewiring only the work. Were the pipeline adapters
// (withWorkspaceSchema, withSchemaMigrator, withSyncStore) each to rebuild the
// struct inline, there would be three hand-written copies of "what a
// declaration consists of", and the copies nobody updates are the bug: one
// that drops `usage` makes `lit upgrade v0.9.0` answer with the generic
// allowance instead of the `usage: lit upgrade [--to <version>]` its leaf
// declares.
//
// This does not make a dropped field a compile error — a field added to leaf
// and not added here would still vanish — so
// TestAdaptLeafCarriesTheWholeDeclaration pins it from the outside. What it
// does buy is that there is ONE place to update. [LAW:one-source-of-truth]
// [LAW:single-enforcer]
func adaptLeaf[R, S any](from leaf[R], work func(ctx context.Context, inv Invocation, res S, positional []string) error) leaf[S] {
	return leaf[S]{fs: from.fs, positionals: from.positionals, usage: from.usage, work: work}
}

// The two resources a leaf's work can need. A declaration function returns one
// of these; the pipeline holds it only after declaring, and calls its work only
// after acquiring. [LAW:types-are-the-program] that ordering is the only order
// these types can be used in, not a convention each handler carries.
//
// A bareLeaf acquires nothing before its work: the detached workers, whose
// workspace is built inside their own ordering (detachedWorkerLeaf).
type (
	appLeaf   = leaf[*app.App]
	wsLeaf    = leaf[workspace.Info]
	bareLeaf  = leaf[struct{}]
	appLeafFn = func() appLeaf
	wsLeafFn  = func() wsLeaf
)

// parseLeaf runs the whole pre-acquisition phase: split argv into the leaf's
// positionals and its flag tokens, then parse. A help request is answered right
// here — by the same parse every leaf already used — and comes back as
// errHelpHandled, which Run maps to exit 0, so every caller below returns before
// acquiring anything. [LAW:single-enforcer] one parse path for every leaf, at
// the one altitude that precedes acquisition.
//
// Being the one path every leaf passes through, it is also where the
// invocation's event learns which command ran — the leaf's flag set carries its
// whole invocation path — and which flags it was given, so no command has to
// name itself. [LAW:single-enforcer] [LAW:nothing-unseen]
func parseLeaf[R any](ctx context.Context, l leaf[R], args []string, inv Invocation) ([]string, error) {
	telemetry.Command(ctx, "lit "+l.fs.cmd.Use)
	positional, flagArgs, err := splitArgs(args, l.positionals, l.fs)
	if err != nil {
		// A shape the split will not perform, refused in the same sentence an
		// arity refusal uses: the act that works, then what was not understood.
		return nil, UsageError{Message: fmt.Sprintf("%s; %s", usageSentence(l.fs, l.positionals, l.usage), err)}
	}
	parseErr := parseFlagSet(l.fs, flagArgs, inv.Stdout)
	telemetry.Flags(ctx, setFlagNames(l.fs.cmd.Flags()))
	if parseErr != nil {
		return nil, parseErr
	}
	// Anything pflag has left over is a token the leaf's declared arity did not
	// admit: splitArgs fills positionals up to the ceiling and passes the rest
	// through, so a leftover here is precisely "one positional too many". Left
	// to each leaf, the rule would be written once per leaf, and a leaf that
	// forgot it would exit 0 having silently ignored part of the command line.
	// One rule, one place.
	// [LAW:single-enforcer] [LAW:no-silent-failure] [LAW:one-source-of-truth]
	//
	// It refuses BEFORE acquisition, so a mistyped command line never creates or
	// opens a store.
	if err := refuseSurplusPositionals(l.fs, l.positionals, l.usage); err != nil {
		return nil, err
	}
	if err := resolvePaths(l.fs, inv.Dir); err != nil {
		return nil, err
	}
	// A long text or an input file is input, not work: it is read here, before
	// acquisition, so waiting on it never holds the workspace and a mistaken
	// path is refused without opening one.
	if err := readInputFiles(l.fs); err != nil {
		return nil, err
	}
	if err := readLongTexts(ctx, l.fs, inv); err != nil {
		return nil, err
	}
	return positional, nil
}

// refuseSurplusPositionals is the arity refusal itself, as one function, so the
// handful of handlers that parse without going through parseLeaf (version,
// completion) refuse identically instead of each wording its own.
// [LAW:single-enforcer] one rule, one implementation, two call sites.
func refuseSurplusPositionals(fs *cobraFlagSet, declared int, usage string) error {
	extra := fs.cmd.Flags().Args()
	if len(extra) == 0 {
		return nil
	}
	usage = usageSentence(fs, declared, usage)
	// The offending tokens are named either way: the caller is told both what to
	// type and which part of what they typed was not understood.
	// [LAW:no-silent-failure]
	return UsageError{Message: fmt.Sprintf("%s; got unexpected argument(s) %q", usage, extra)}
}

// usageSentence is the one answer to "what does this leaf tell a caller to type":
// its own sentence when it has one, the derived sentence otherwise. Both
// refusals in this file need that answer, and they must not be able to give
// different ones for the same leaf. [LAW:one-source-of-truth]
func usageSentence(fs *cobraFlagSet, declared int, usage string) string {
	if usage == "" {
		return derivedUsage(fs, declared)
	}
	return usage
}

// derivedUsage is the sentence for a leaf that declares no usage of its own. It
// is BUILT from the flag set rather than written down, because everything it
// needs is already declared: the command path, the positional ceiling, and which
// flags take a value.
//
// The alternative is to hand-write a sentence onto every leaf that lacks one:
// fresh copies of facts the flag set already holds, so a flag added later
// leaves the sentence behind, and nothing says so. A leaf with genuinely local
// guidance still sets `usage` and wins outright; this only decides what a leaf
// that said nothing gets to say. [LAW:one-source-of-truth]
// [LAW:polishing-by-subtraction]
//
// Naming the value-taking flags is the whole point: `lit import spec.json` is a
// caller who thinks the path is positional, and `--path` is the act that works.
// Past a handful the list stops being readable and starts being a worse `--help`,
// so beyond that the sentence points at `--help` instead of reciting it —
// `lit ls` has fifteen.
func derivedUsage(fs *cobraFlagSet, declared int) string {
	line := fmt.Sprintf("usage: lit %s %s", fs.cmd.Use, positionalAllowance(declared))
	valued := fs.valueTakingFlagNames()
	switch {
	case len(valued) == 0:
		// Nothing takes a value this way, so the allowance is the whole truth
		// and adding to it would be padding. [LAW:no-silent-failure]
	case len(valued) <= maxNamedFlagsInUsage:
		line += "; values are passed as flags: " + strings.Join(valued, ", ")
	default:
		line += fmt.Sprintf("; values are passed as flags — run `lit %s --help`", fs.cmd.Use)
	}
	// An optional-value flag is the one shape the clause above cannot express:
	// pflag reads its value only with an equals sign, so written with a space
	// the token stays a positional and the command is refused for a reason that
	// names neither the flag nor the form that works. `lit doctor --fix rank`
	// and `lit quickstart --eject all` are the same defect; deriving the clause
	// answers both. [LAW:one-source-of-truth]
	for _, name := range fs.optionalValueFlagNames() {
		line += fmt.Sprintf("; %s takes its value as %s=<value>", name, name)
	}
	return line
}

// maxNamedFlagsInUsage is where naming the flags stops helping. Four covers the
// leaves where a caller plausibly typed one value in the wrong place
// (`--path`, `--to`, `--label`, `--mapping`, and the two-flag bulk commands);
// past it are the list and create commands, whose flag tables are what `--help`
// is for.
const maxNamedFlagsInUsage = 4

// positionalAllowance renders a leaf's declared arity as the phrase a usage
// message needs. It reads the SAME number splitArgs enforces, so the sentence
// cannot claim a limit the parser does not keep. [LAW:one-source-of-truth]
func positionalAllowance(count int) string {
	switch {
	case count == allPositionals:
		// The sentinel is a ceiling, not a capacity. No leaf reaches this arm
		// today, but the arm stays because the sentinel is representable here
		// and a leaf added later would otherwise print it. [LAW:no-silent-failure]
		return "takes any number of positional arguments"
	case count == 0:
		return "takes no positional arguments"
	case count == 1:
		return "takes 1 positional argument"
	default:
		return fmt.Sprintf("takes %d positional arguments", count)
	}
}

// commandRegistrar carries the entrypoint context shared by every spec's Run
// closure. Building specs through these methods absorbs the per-call variance
// (closure capture + access mode + validation) into data.
type commandRegistrar struct {
	ctx context.Context
	inv Invocation
}

func (r *commandRegistrar) appCmd(access app.AccessMode, declare appLeafFn) CommandRunner {
	return r.appCmdDynamic(func([]string) app.AccessMode { return access }, declare)
}

func (r *commandRegistrar) appCmdDynamic(resolve func([]string) app.AccessMode, declare appLeafFn) CommandRunner {
	return r.appCmdPipeline(resolve, func(args []string) (appLeaf, []string) { return declare(), args })
}

// appCmdDispatch is appCmd for a command whose flag surface depends on a leading
// subcommand token — `lit rank <id> --top` and `lit rank set <id>...` are two
// surfaces under one name. The token picks a leaf VALUE from argv alone, with
// nothing open, so either surface answers help before acquisition.
// [LAW:dataflow-not-control-flow] the token selects a value; it does not fork
// the pipeline.
func (r *commandRegistrar) appCmdDispatch(access app.AccessMode, dispatch func(args []string) (appLeaf, []string)) CommandRunner {
	return r.appCmdPipeline(func([]string) app.AccessMode { return access }, dispatch)
}

// appCmdPipeline seals the declare→parse→open→work ordering for every app-mode
// leaf; the three entrypoints above are specializations that differ only in how
// the access mode and the leaf are chosen. Declaration and parse precede the
// open, so a help request — and a malformed flag, equally a question the
// workspace has no part in — is answered without one.
// [LAW:no-ambient-temporal-coupling] the ordering has one owner here instead of
// being whatever order each handler body happened to write it in.
// [LAW:single-enforcer] one pipeline, so no entrypoint can acquire earlier than
// another.
func (r *commandRegistrar) appCmdPipeline(resolve func([]string) app.AccessMode, dispatch func(args []string) (appLeaf, []string)) CommandRunner {
	return func(args []string) error {
		l, rest := dispatch(args)
		positional, err := parseLeaf(r.ctx, l, rest, r.inv)
		if err != nil {
			return err
		}
		return runWithApp(r.ctx, r.inv, resolve(args), func(commandCtx context.Context, ap *app.App) error {
			return l.work(commandCtx, r.inv, ap, positional)
		})
	}
}

// familyCmd seals the same pipeline for an app-mode subcommand family: the
// table yields the row (or rejects the path), the row's leaf declares and
// parses, and only then does the app open in the row's access mode.
func (r *commandRegistrar) familyCmd(f commandFamily[appSubcommand]) CommandRunner {
	return func(args []string) error {
		sub, err := f.resolve(r.ctx, args)
		if err != nil {
			return err
		}
		l := sub.declare()
		positional, err := parseLeaf(r.ctx, l, args[1:], r.inv)
		if err != nil {
			return err
		}
		return runWithApp(r.ctx, r.inv, sub.access, func(commandCtx context.Context, ap *app.App) error {
			return l.work(commandCtx, r.inv, ap, positional)
		})
	}
}

// wsSubcommand is one workspace-family row: either the leaf that serves it, or a
// nested family that resolves one more argv token first. A nested family may
// also name the leaf for its BARE path — `lit sync reconcile` with no
// subcommand is the reconcile action itself, not a usage error.
// [LAW:types-are-the-program] Go has no sum type to say "leaf xor family", so
// resolveWsLeaf reads nested first and this table is the only author of either.
type wsSubcommand struct {
	declare wsLeafFn
	nested  *commandFamily[wsSubcommand]
	bare    wsLeafFn
	// acquire is what declare's leaf acquires with; nil is the working
	// directory's workspace, which every leaf but a workspace-free one needs.
	acquire wsAcquire
}

// acquisition is the acquire a resolved leaf row runs with.
func (s wsSubcommand) acquisition() wsAcquire {
	if s.acquire == nil {
		return acquireFromWD
	}
	return s.acquire
}

// nestedWsRow is a workspace row that is itself a command group, with bare as
// its default action (nil when the group has none). The family is named once,
// and both the walk into it and the outer resolve's help answer are read from
// that one argument, so a row cannot walk into one family while answering
// help for another, or walk into one with no help answer at all.
// [LAW:one-source-of-truth]
func nestedWsRow(name string, family *commandFamily[wsSubcommand], bare wsLeafFn) subcommandRow[wsSubcommand] {
	return subcommandRow[wsSubcommand]{name: name, nestedHelp: family.help(), payload: wsSubcommand{nested: family, bare: bare}}
}

// resolveWsLeaf walks a workspace family — to any depth — down to the leaf the
// argv names, returning it with what it acquires with and the argv left for
// that leaf to parse. The whole
// walk is table lookups and pure declarations, so a help request nested two
// families deep (`lit sync reconcile take --help`) is still resolved, declared,
// and answered with no workspace, sync store, or app open. [LAW:one-way-deps]
// resolution flows strictly downward through the tables; no level reaches back
// for a resource to decide the next.
func resolveWsLeaf(ctx context.Context, f commandFamily[wsSubcommand], args []string) (wsLeaf, wsAcquire, []string, error) {
	sub, err := f.resolve(ctx, args)
	if err != nil {
		return wsLeaf{}, nil, nil, err
	}
	rest := args[1:]
	if sub.nested == nil {
		return sub.declare(), sub.acquisition(), rest, nil
	}
	// A bare path is the nested family's default action, selected by the absence
	// of a subcommand name rather than by a flag. [LAW:dataflow-not-control-flow]
	if sub.bare != nil && (len(rest) == 0 || strings.HasPrefix(rest[0], "-")) {
		return sub.bare(), acquireFromWD, rest, nil
	}
	return resolveWsLeaf(ctx, *sub.nested, rest)
}

// workspaceFree is the acquire of a leaf that reads no workspace: it succeeds
// anywhere, with the zero workspace, which such a leaf never reads.
func workspaceFree(context.Context, io.Writer, environ.Env, WorkingDir) (workspace.Info, error) {
	return workspace.Info{}, nil
}

// wsCmdPipeline is appCmdPipeline's workspace-mode twin: it seals the
// dispatch→parse→resolve-workspace→work ordering for every workspace command,
// and the entrypoints below differ only in how argv chooses the leaf.
// [LAW:no-ambient-temporal-coupling] Usage failures and help must surface even
// outside a git repository, so dispatch and parse precede the workspace lookup
// here rather than relying on each caller to order them.
// [LAW:single-enforcer] one pipeline, so no entrypoint can acquire earlier than
// another.
func (r *commandRegistrar) wsCmdPipeline(dispatch func(args []string) (wsLeaf, wsAcquire, []string, error)) CommandRunner {
	return func(args []string) error {
		l, acquire, rest, err := dispatch(args)
		if err != nil {
			return err
		}
		positional, err := parseLeaf(r.ctx, l, rest, r.inv)
		if err != nil {
			return err
		}
		ws, err := acquire(r.ctx, r.inv.Stderr, r.inv.Env, r.inv.Dir)
		if err != nil {
			return err
		}
		return l.work(r.ctx, r.inv, ws, positional)
	}
}

// wsAcquire supplies the workspace a leaf's work runs against. It is a value
// the dispatch chooses rather than a call hard-coded into the pipeline, because
// `lit init --prefix` carries an input to the acquisition ITSELF — creating the
// workspace is what fails without it — and that input does not exist until the
// leaf's flags are parsed. [LAW:dataflow-not-control-flow] the pipeline always
// acquires; only the value it acquires with varies, so the ordering this
// pipeline owns stays one ordering rather than forking for one command.
type wsAcquire = func(ctx context.Context, stderr io.Writer, env environ.Env, dir WorkingDir) (workspace.Info, error)

// acquireFromWD is what every command but `lit init` acquires with: the
// workspace for the working directory, with no prefix of its own to offer.
func acquireFromWD(ctx context.Context, stderr io.Writer, env environ.Env, dir WorkingDir) (workspace.Info, error) {
	return resolveWorkspace(ctx, stderr, env, dir, workspace.PrefixRequest{})
}

// withWDAcquire lifts a dispatch that only chooses a leaf into the pipeline's
// shape, so a dispatch with nothing to say about acquisition does not have to
// carry one because init's leaf does. [LAW:locality-or-seam]
func withWDAcquire(dispatch func(args []string) (wsLeaf, []string, error)) func(args []string) (wsLeaf, wsAcquire, []string, error) {
	return func(args []string) (wsLeaf, wsAcquire, []string, error) {
		l, rest, err := dispatch(args)
		return l, acquireFromWD, rest, err
	}
}

// wsFamilyCmd is familyCmd for workspace-mode families: the family table
// rejects bad paths, and the leaf it yields declares the surface help answers.
func (r *commandRegistrar) wsFamilyCmd(f commandFamily[wsSubcommand]) CommandRunner {
	return r.wsCmdPipeline(func(args []string) (wsLeaf, wsAcquire, []string, error) { return resolveWsLeaf(r.ctx, f, args) })
}

func (r *commandRegistrar) wsCmd(declare wsLeafFn) CommandRunner {
	return r.wsCmdPipeline(withWDAcquire(func(args []string) (wsLeaf, []string, error) { return declare(), args, nil }))
}

// bareCmd runs a leaf that acquires nothing: parse, then work.
func (r *commandRegistrar) bareCmd(declare func() bareLeaf) CommandRunner {
	return func(args []string) error {
		l := declare()
		positional, err := parseLeaf(r.ctx, l, args, r.inv)
		if err != nil {
			return err
		}
		return l.work(r.ctx, r.inv, struct{}{}, positional)
	}
}

// wsCmdAcquiring is wsCmd for a command whose own flags decide how the
// workspace is acquired. The declaration hands back the leaf and the
// acquisition together so both close over the same parsed flag storage — read
// from anywhere else, the flag would have a second home and the two could
// disagree. [LAW:one-source-of-truth]
func (r *commandRegistrar) wsCmdAcquiring(declare func() (wsLeaf, wsAcquire)) CommandRunner {
	return r.wsCmdPipeline(func(args []string) (wsLeaf, wsAcquire, []string, error) {
		l, acquire := declare()
		return l, acquire, args, nil
	})
}

func (r *commandRegistrar) transitionCmd(spec transitionSpec) CommandRunner {
	return r.appCmd(app.AccessWriteRoutine, func() appLeaf { return transitionLeaf(spec) })
}

// commandSpecs returns the full registry. New commands are added here as a
// single row; the runtime path in newRootCommand never grows.
func commandSpecs(ctx context.Context, inv Invocation) []CommandSpec {
	r := &commandRegistrar{ctx: ctx, inv: inv}
	stdout := inv.Stdout

	completionRun := func(args []string) error {
		return runCompletion(ctx, stdout, args)
	}

	versionRun := func(args []string) error {
		return runVersion(stdout, inv.Env.ReleasedSchema(), args)
	}

	// Nested family surfaces are grafted onto their parent subcommand so the
	// completion projection carries the full `sync remote ls`, `sync reconcile
	// <...>`, and `bulk label <...>` trees — every name still sourced from the
	// owning family table. [LAW:one-source-of-truth]
	syncSubcommands := nestUnder(syncFamily.subcommandSpecs(), "remote", syncRemoteFamily.subcommandSpecs())
	syncSubcommands = nestUnder(syncSubcommands, "reconcile", reconcileFamily.subcommandSpecs())
	bulkSubcommands := nestUnder(bulkFamily.subcommandSpecs(), "label", bulkLabelFamily.subcommandSpecs())

	return []CommandSpec{
		{Name: "init", Summary: "Initialize links", GroupID: "bootstrap",
			Run: r.wsCmdAcquiring(initLeaf)},
		{Name: "quickstart", Summary: "Agent quickstart workflow", GroupID: "guidance",
			Run: r.wsCmd(quickstartLeaf)},
		{Name: "workflows", Summary: "See the work lifecycle and the guidance active at each point (`workflows show <id>` resolved, `edit <id-or-point>` to customize, `dry-run` to explain a hypothetical)", GroupID: "guidance",
			Run: r.wsCmdPipeline(func(args []string) (wsLeaf, wsAcquire, []string, error) { return workflowsDispatch(r.ctx, args) }), Subcommands: workflowsFamily.subcommandSpecs()},
		{Name: "completion", Summary: "Generate shell completion script", GroupID: "guidance",
			Run: completionRun, Subcommands: completionFamily.subcommandSpecs()},
		{Name: "version", Summary: "Print binary version, build metadata, and supported schema range", GroupID: "guidance",
			Run: versionRun},
		{Name: "hooks", Summary: "Install git hook automation", GroupID: "maintenance",
			Run: r.wsFamilyCmd(hooksFamily), Subcommands: hooksFamily.subcommandSpecs()},
		{Name: "sync", Summary: "Mirror Dolt data through git remotes", GroupID: "data",
			Run: r.wsFamilyCmd(syncFamily), Subcommands: syncSubcommands},
		// The detached sync workers a command spawns (spawnDetachedWorker):
		// hidden, because nobody runs them by hand, and top-level, because they
		// read no checkout and so acquire no workspace from one.
		{Name: backgroundMirrorSubcommand, Summary: "Detached on-change mirror worker", GroupID: "data", Hidden: true,
			Run: r.bareCmd(backgroundMirrorLeaf)},
		{Name: backgroundReceiveSubcommand, Summary: "Detached automatic-receive worker", GroupID: "data", Hidden: true,
			Run: r.bareCmd(backgroundReceiveLeaf)},
		{Name: "new", Summary: "Create an issue", GroupID: "operations",
			Run: r.appCmd(app.AccessWriteRoutine, newLeaf)},
		{Name: "followup", Summary: "File a follow-up beside a just-closed ticket, in its epic", GroupID: "operations",
			Run: r.appCmd(app.AccessWrite, followupLeaf)},
		// ready and queue are retired: next (one leaf) and backlog (the ranked
		// queue, blocked inline) are the only named workable views. Kept as hidden,
		// dispatchable specs so an old invocation gets the documented pointer, not
		// cobra's bare unknown-command error. [LAW:no-silent-failure]
		retiredSpec("ready", "operations", "use `lit backlog` or `lit next`", workableRetirementGuidance),
		{Name: "backlog", Summary: "List the workable backlog in priority/rank order (blocked items inline)", GroupID: "operations",
			Run: r.appCmd(app.AccessRead, workableLeafFn(backlogView))},
		retiredSpec("queue", "operations", "use `lit backlog` or `lit next`", workableRetirementGuidance),
		{Name: "next", Summary: "Print the next workable leaf to lit start, serving this checkout's lanes first", GroupID: "operations",
			Run: r.appCmd(app.AccessRead, nextLeaf)},
		{Name: "orphaned", Summary: "List active issues with no recent updates", GroupID: "operations",
			Run: r.appCmd(app.AccessRead, orphanedLeaf)},
		// ls is a raw runner (not appCmd) because `--at <store-dir>` points it at a
		// foreign store by path and must work outside the current workspace; the
		// standard appCmd wrapper would open the cwd store before the handler runs.
		// runList picks the store, then shares one query path. [LAW:one-source-of-truth]
		{Name: "ls", Summary: "List issues (rank by default; --at <store-dir> lists a discovered store read-only)", GroupID: "operations",
			Run: func(args []string) error { return runList(ctx, inv, lsSurface, args) }},
		{Name: "show", Summary: "Show issue details", GroupID: "operations",
			Run: r.appCmd(app.AccessRead, showLeaf)},
		{Name: "history", Summary: "Show an issue's state-transition history", GroupID: "operations",
			Run: r.appCmd(app.AccessRead, historyLeaf)},
		{Name: "update", Summary: "Update issue fields", GroupID: "operations",
			Run: r.appCmd(app.AccessWriteRoutine, updateLeaf)},
		{Name: "rank", Summary: "Reorder an issue's rank", GroupID: "operations",
			Run: r.appCmdDispatch(app.AccessWrite, rankDispatch), Subcommands: []SubcommandSpec{{Name: rankSetSubcommand}}},
		{Name: startSpec.name, Summary: "Start a ticket: assign it to you (see --by) and claim its lane for this checkout; refused when it would take a blocked ticket", GroupID: "operations",
			Run: r.transitionCmd(startSpec)},
		// assign is retired: reassigning is a single-field write folded into
		// `lit update --assignee`. Hidden+dispatchable so an old invocation gets the
		// documented pointer, not cobra's unknown-command error. [LAW:no-silent-failure]
		retiredSpec("assign", "operations", "use `lit update <id> --assignee <name>`", assignRetirementGuidance),
		{Name: doneSpec.name, Summary: "Finish work (success path; from any non-closed state)", GroupID: "operations",
			Run: r.transitionCmd(doneSpec)},
		{Name: closeSpec.name, Summary: "Close without finishing (wontfix / obsolete / duplicate; from any non-closed state)", GroupID: "operations",
			Run: r.transitionCmd(closeSpec)},
		{Name: openSpec.name, Summary: "Reopen issue(s)", GroupID: "operations",
			Run: r.transitionCmd(openSpec)},
		{Name: moveSpec.name, Summary: "Move a ticket to another status of its category", GroupID: "operations",
			Run: r.transitionCmd(moveSpec)},
		retiredSpec("phase", "operations", "use `lit move <id> --to <status>`", "a ticket's phase is its status now: move it with `lit move <id> --to <status>`"),
		// Retention quartet: distinct RetentionAction transitions, grouped apart
		// from the status lifecycle so the core verbs stay prominent. Each stays a
		// first-class command — moved in help, unchanged in dispatch.
		{Name: archiveSpec.name, Summary: "Archive issue(s)", GroupID: "retention",
			Run: r.transitionCmd(archiveSpec)},
		{Name: unarchiveSpec.name, Summary: "Unarchive issue(s)", GroupID: "retention",
			Run: r.transitionCmd(unarchiveSpec)},
		{Name: deleteSpec.name, Summary: "Delete issue(s)", GroupID: "retention",
			Run: r.transitionCmd(deleteSpec)},
		{Name: restoreSpec.name, Summary: "Restore deleted issue(s)", GroupID: "retention",
			Run: r.transitionCmd(restoreSpec)},
		{Name: "purge", Summary: "Permanently remove an issue and everything it owns", GroupID: "retention",
			Run: r.appCmd(app.AccessWriteRoutine, purgeLeaf)},
		{Name: "verdict", Summary: "Record a law review of one version of an issue's plan: pass or fail, citing laws", GroupID: "operations",
			Run: r.appCmd(app.AccessWriteRoutine, verdictLeaf)},
		{Name: "config", Summary: "Put the committed project config in force (`config apply`), and see how the checkout's file stands against it (`config status`)", GroupID: "bootstrap",
			Run: r.familyCmd(configFamily), Subcommands: configFamily.subcommandSpecs()},
		{Name: "comment", Summary: "Add issue comments", GroupID: "operations",
			Run: r.familyCmd(commentFamily), Subcommands: commentFamily.subcommandSpecs()},
		{Name: "label", Summary: "Manage labels", GroupID: "operations",
			Run: r.familyCmd(labelFamily), Subcommands: labelFamily.subcommandSpecs()},
		{Name: "parent", Summary: "Manage parent relationships", GroupID: "structure",
			Run: r.familyCmd(parentFamily), Subcommands: parentFamily.subcommandSpecs()},
		// children is `ls --parent <id>` under its own name: the same leaf, so it
		// takes every ls flag and cannot drift from ls. [LAW:one-type-per-behavior]
		{Name: "children", Summary: "List an issue's direct children by rank (`lit ls --parent <id>`; takes every ls flag)", GroupID: "structure",
			Run: func(args []string) error { return runList(ctx, inv, childrenSurface, args) }},
		{Name: "dep", Summary: "Manage dependency edges", GroupID: "structure",
			Run: r.familyCmd(depFamily), Subcommands: depFamily.subcommandSpecs()},
		// export/backup/snapshots are three snapshot-shaped names over two distinct
		// mechanisms; the summaries below name the mechanism so a reader can tell the
		// JSON data-export family (export → backup) from the Dolt filesystem/database
		// snapshots (snapshots). The mechanisms are deliberately NOT merged.
		{Name: "export", Summary: "Write the whole workspace out as one versioned JSON export (the data-export primitive; `backup restore` reads it back)", GroupID: "data",
			Run: r.appCmd(app.AccessRead, exportLeaf)},
		// import lists beside update and bulk because editing many issues is what
		// an agent comes to it for; the export/backup pair keeps the data-recovery
		// story in Sync & Data.
		{Name: "import", Summary: "Create or edit many issues from one .yaml file (`lit ls --format yaml` writes it), or create them from a JSON tree spec", GroupID: "operations",
			Run: r.appCmd(app.AccessWrite, importTreeLeaf)},
		{Name: "workspace", Summary: "Show workspace metadata", GroupID: "maintenance",
			Run: r.wsCmd(workspaceLeaf)},
		{Name: "stores", Summary: "List discovered lit store locations under the given roots (default: current directory); --counts reports each store's ready / in-flight / blocked counts instead. Readiness is store-intrinsic; per-repo required-fields policy is not applied, so counts can differ from a project's own `lit backlog` when it configures required_fields", GroupID: "maintenance",
			Run: func(args []string) error { return runStores(ctx, inv, args) }},
		// ls-at is folded into `lit ls --at <store-dir>`; overview is folded into
		// `lit stores --counts`. Both kept hidden+dispatchable for the documented
		// pointer. [LAW:no-silent-failure]
		retiredSpec("ls-at", "maintenance", "use `lit ls --at <store-dir>`", lsAtRetirementGuidance),
		retiredSpec("overview", "maintenance", "use `lit stores --counts`", overviewRetirementGuidance),
		{Name: "prefix", Summary: "Manage the cosmetic issue ID prefix", GroupID: "maintenance",
			Run: r.wsFamilyCmd(prefixFamily), Subcommands: prefixFamily.subcommandSpecs()},
		{Name: "doctor", Summary: "Health check", GroupID: "maintenance",
			Run: r.appCmdDynamic(resolveDoctorAccessMode, doctorLeaf)},
		{Name: "backup", Summary: "Rotating JSON data-export backups — create/list/restore (wraps `export`; the data-recovery family, distinct from `snapshots`)", GroupID: "data",
			Run: r.familyCmd(backupFamily), Subcommands: backupFamily.subcommandSpecs()},
		{Name: "snapshots", Summary: "Dolt filesystem-level database snapshots — new/list/restore (the whole-database mechanism, distinct from JSON `backup`)", GroupID: "data",
			Run: r.wsFamilyCmd(snapshotsFamily), Subcommands: snapshotsFamily.subcommandSpecs()},
		{Name: "lifeboat", Summary: "Below-the-gate data recovery: dump a workspace's raw contents at any schema version, or recover it to a clean rebuild", GroupID: "maintenance",
			Run: r.wsFamilyCmd(lifeboatFamily), Subcommands: lifeboatFamily.subcommandSpecs()},
		{Name: "downgrade", Summary: "Reverse schema migrations and atomically install a prior lit binary, or lower a shared remote and hold it there", GroupID: "maintenance",
			Run: r.wsCmd(downgradeLeaf)},
		{Name: "unquarantine", Summary: "Clear the quarantine a failed migration left, so the next command that opens the store runs it again", GroupID: "maintenance",
			Run: r.wsCmd(unquarantineLeaf)},
		{Name: "upgrade", Summary: "Atomically install a newer lit binary to operate a workspace whose schema is ahead of this one", GroupID: "maintenance",
			Run: r.wsCmd(upgradeLeaf)},
		{Name: "undo", Summary: "List recent writes and what each moved, or revert chosen ones from the store's history as one bulk edit", GroupID: "operations",
			Run: r.familyCmd(undoFamily), Subcommands: undoFamily.subcommandSpecs()},
		{Name: "bulk", Summary: "Bulk issue operations", GroupID: "operations",
			Run: r.familyCmd(bulkFamily), Subcommands: bulkSubcommands},
	}
}

// applyRegistry installs every group and command from the registry on root.
// The loop is uniform: every spec runs through the same code path.
func applyRegistry(root *cobra.Command, groups []GroupSpec, specs []CommandSpec) {
	for _, group := range groups {
		root.AddGroup(&cobra.Group{ID: group.ID, Title: group.Title})
	}
	for _, spec := range specs {
		root.AddCommand(buildPassthroughCommand(spec))
	}
}

// buildPassthroughCommand turns a spec row into a cobra command. Short is the
// one-line summary the root help's group listing shows; the command's own help
// page is not cobra's to render — DisableFlagParsing hands `--help` straight to
// spec.Run, whose leaf owns both the description and the real flag table, and
// rewriteHelpCommand sends `lit help <cmd>` down that same path.
// [LAW:single-enforcer]
func buildPassthroughCommand(spec CommandSpec) *cobra.Command {
	return &cobra.Command{
		Use:                spec.Name,
		Short:              spec.Summary,
		GroupID:            spec.GroupID,
		Hidden:             spec.Hidden,
		DisableFlagParsing: true,
		Args:               cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			// The command is named as soon as dispatch reaches it, so an
			// invocation its family answers itself — help, a usage refusal — is
			// named too; the leaf's parse refines it to the full path.
			telemetry.Command(cmd.Context(), "lit "+spec.Name)
			return spec.Run(args)
		},
	}
}

// workableRetirementGuidance names where the retired workable views' intent now
// lives, so `lit ready` and `lit queue` both point the caller at the curated
// surface. [LAW:one-source-of-truth] one pointer, shared by both retirements.
const workableRetirementGuidance = "use `lit backlog` for the ranked queue (blocked items shown inline) or `lit next` for the single leaf to start"

// Retirement pointers for the single-purpose commands folded into flags. Each
// names the surviving flag so a stale invocation is redirected, never
// silently broken. [LAW:no-silent-failure] The intent stays reachable; only the
// standalone verb is gone.
const (
	assignRetirementGuidance     = "reassigning is a field write: use `lit update <id> --assignee <name>` (with an optional `--reason`)"
	lsAtRetirementGuidance       = "use `lit ls --at <store-dir>` — listing a discovered store read-only is now a flag on `ls`, not a separate command"
	overviewRetirementGuidance   = "use `lit stores --counts` — the cross-project ready / in-flight / blocked rollup is now a flag on `stores`"
	bulkImportRetirementGuidance = "to edit tickets in bulk, read them out with `lit ls --format yaml` and write them back with `lit import --path <f.yaml>`; `lit backup restore --path <export.json>` replaces the whole workspace from an export, the restore `bulk import` duplicated"
)

// retiredSpec builds the whole registry row for a retired command. Retirement
// has three inseparable facets — hidden from the advertised surface, marked
// Retired for the template dispatch gate, dispatchable only to a pointer at
// its replacement — assembled here and nowhere else. [LAW:single-enforcer] Go
// cannot stop a same-package literal from stating one facet without the
// others, so the registry coherence test enforces the coupling the type
// cannot. The summary is the short pointer shown to a reader browsing hidden
// help; replacement is the full guidance the runner returns on invocation.
func retiredSpec(name, groupID, summary, replacement string) CommandSpec {
	return CommandSpec{
		Name:    name,
		Summary: "(retired) " + summary,
		GroupID: groupID,
		Hidden:  true,
		Retired: true,
		Run:     retiredCommandRun(name, replacement),
	}
}

// retiredCommandRun builds the handler for a command retired from the surface:
// it runs nothing and returns a RetiredCommandError naming its replacement. The
// command stays registered (Hidden) so the invocation yields this documented
// pointer instead of cobra's bare unknown-command error — the break is
// deliberate and explained, never silent. [LAW:no-silent-failure]
func retiredCommandRun(command, replacement string) CommandRunner {
	return func([]string) error {
		return RetiredCommandError{Command: command, Replacement: replacement}
	}
}
