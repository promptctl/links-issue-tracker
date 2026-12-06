package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/app"
	"github.com/promptctl/links-issue-tracker/internal/config"
	"github.com/promptctl/links-issue-tracker/internal/environ"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/store"
	"github.com/promptctl/links-issue-tracker/internal/telemetry"
	"github.com/promptctl/links-issue-tracker/internal/workspace"
)

type initReport struct {
	Status       string          `json:"status"`
	WorkspaceID  string          `json:"workspace_id"`
	IssuePrefix  string          `json:"issue_prefix"`
	DatabasePath string          `json:"database_path"`
	DBCreated    bool            `json:"db_created"`
	Hooks        string          `json:"hooks"`
	Sync         initSyncOutcome `json:"sync"`
	// Config is what init put in force, or why it put nothing, then how the
	// checkout's file stands against the config in force.
	Config []string `json:"config"`
}

// initLeaf declares `lit init` together with the acquisition it needs, because
// --prefix is an input to CREATING the workspace rather than something the work
// below could apply once it has one: in a repository whose name yields no legal
// prefix, acquiring the workspace is the step that fails. Returning both from
// one declaration keeps the flag's parsed storage in a single place that both
// the acquisition and the work read. [LAW:one-source-of-truth]
func initLeaf() (wsLeaf, wsAcquire) {
	fs := newCobraFlagSet("init").Detail(helpText("init"))
	skipHooks := fs.Bool("skip-hooks", false, "Skip git hook installation")
	prefix := fs.String("prefix", "", "Issue ID prefix for a new workspace (default: derived from the repository name)")

	// A flag the caller never typed is the zero request, which runs the default
	// derivation. A flag they DID type is minted through the same boundary
	// `lit prefix set` uses, so `--prefix ""` is refused here instead of being
	// demoted to "no flag" and then failing further in with a message telling
	// them to pass the flag they just passed. [LAW:no-silent-failure]
	acquire := func(ctx context.Context, stderr io.Writer, env environ.Env, dir WorkingDir) (workspace.Info, error) {
		// Arity is settled before anything is created -- upstream, in
		// parseLeaf, which every leaf's pipeline runs before it acquires.
		// The ordering matters more here than anywhere: acquiring resolves the
		// workspace, which writes config.json, so a check living in work() would
		// run only after the prefix was already on disk. A `--prefix` typed
		// alongside a bad argument would be persisted by a command that then
		// reports failure, and clearing it needs `lit prefix set` rather than a
		// corrected re-run. The effect must not precede the check that refuses
		// it. [LAW:effects-at-boundaries] [LAW:parse-dont-validate]
		//
		// init carries no arity check of its own: the guarantee it needs is the
		// one every leaf gets. The usage sentence it prints is `initUsage`, set
		// on the leaf below. [LAW:single-enforcer]
		if !fs.Changed("prefix") {
			return resolveWorkspace(ctx, stderr, env, dir, workspace.PrefixRequest{})
		}
		requested, err := workspace.RequestPrefix(*prefix)
		if err != nil {
			return workspace.Info{}, model.ValidationError{Message: fmt.Sprintf("invalid --prefix %q: %v", *prefix, err)}
		}
		return resolveWorkspace(ctx, stderr, env, dir, requested)
	}

	return wsLeaf{fs: fs, usage: initUsage, positionals: 0, work: func(ctx context.Context, inv Invocation, ws workspace.Info, positional []string) error {
		// A workspace init leaves behind has to be able to mint, so a stored
		// prefix the rules refuse is refused here, before any effect, with the
		// remediation naming the command that repairs it.
		prefix, err := mintablePrefix(ctx, ws.IssuePrefix)
		if err != nil {
			return err
		}
		// What init would put in force is decided on values before any store
		// is created or adopted; a refused file is reported and never stops
		// the workspace from being made. [LAW:effects-at-boundaries]
		file, err := readConfigFile(ctx, inv.Env, ws)
		if err != nil {
			return err
		}
		decision := decideInit(file)
		// Adopt runs BEFORE creating an empty store: when the remote carries a
		// backlog, adopt clones it directly into the target path, so the path's
		// first on-disk state is the cloned data (a pre-created empty store would
		// poison dolt's in-process chunk-store cache). [LAW:types-are-the-program]
		// adoptRemoteTicketsOnInit owns the whole decision and returns the
		// discriminated outcome; only initSyncAdopted means the store now exists.
		syncOutcome := adoptRemoteTicketsOnInit(ctx, inv.Stderr, inv.Env, ws)
		recordInitSyncTrace(inv.Stderr, inv.Env, ws, syncOutcome, time.Now())

		// A failed adopt is a genuinely uncertain result — lit could not confirm
		// whether it is safe to start fresh, whether because reading the local
		// store or resolving/probing the remote itself errored — never a
		// confirmed-empty one like the outcomes below. Falling through to create a
		// fresh store here would risk silently stranding whatever backlog the
		// remote (or the unreadable local store) actually holds behind a problem
		// lit merely failed to diagnose. So init hard-stops before any store
		// exists, surfacing the real underlying failure (already carried in
		// syncOutcome.Error) with no flag or prompt to proceed past it — the
		// caller re-runs `lit init` once the cause is fixed.
		// [LAW:no-silent-failure] [LAW:dataflow-not-control-flow] one sealed
		// discriminant decides both branches; no second "is this bad" check drifts
		// from the one adoptRemoteTicketsOnInit already made.
		if syncOutcome.State == initSyncFailed {
			// The wrapper stays deliberately generic — "confirm the workspace
			// state" rather than "confirm the remote" — because initSyncFailed also
			// covers a local store read failing (store.LocalHasTickets erroring),
			// which has nothing to do with the remote; syncOutcome.Error carries
			// the specific cause either way. buildNote rides along too: a stale
			// local binary silently missing a landed fix is a suspected cause of
			// exactly this failure, so a failure names it without a second
			// `lit version` round trip. [LAW:effects-at-boundaries]
			return fmt.Errorf(
				"could not confirm the workspace state, so init is refusing to create a fresh store: %s (%s)",
				syncOutcome.Error, resolveBuildStatusNote(time.Now()),
			)
		}

		// Every remaining non-adopt outcome (greenfield, local tickets already
		// present, no eligible remote, remote empty, no remote data) leaves the
		// workspace needing a local store; EnsureDatabase is idempotent, so a store
		// that already exists reports created=false. [LAW:dataflow-not-control-flow]
		// the create runs on a single value (did we adopt?), not a scatter of cases.
		dbCreated := true
		// An adopted store carries the remote's applies with it.
		var made initStore = storeFound{}
		if syncOutcome.State != initSyncAdopted {
			bootstrap, err := store.EnsureDatabase(ctx, inv.Env, inv.Stderr, ws.DatabasePath, ws.WorkspaceID)
			if err != nil {
				return err
			}
			// Recorded after any earlier open's report, so the event carries
			// the bootstrap of the one call here that can build.
			telemetry.Record(ctx, bootstrap.EventRecord(), nil)
			dbCreated = bootstrap.Built()
			made = initStoreOf(bootstrap)
		}
		telemetry.Set(ctx, "init.db_created", dbCreated)

		configLines, err := applyOnInit(ctx, inv, ws, made, file, decision)
		if err != nil {
			return err
		}
		report := initReport{
			Config:       configLines,
			Status:       "initialized",
			WorkspaceID:  ws.WorkspaceID,
			IssuePrefix:  prefix.Value(),
			DatabasePath: ws.DatabasePath,
			DBCreated:    dbCreated,
			Hooks:        "skipped",
			Sync:         syncOutcome,
		}

		if !*skipHooks {
			hookResult, hookErr := installHooks(inv.Env, ws)
			if hookErr != nil {
				return hookErr
			}
			if hookResult.Changed {
				report.Hooks = "installed"
			} else {
				report.Hooks = "unchanged"
			}
		}

		// Resolved for the human output, here at the boundary, and threaded through
		// as a value so writeInitHumanOutput/writeInitSyncLine stay pure renderers
		// over an already-known build status. This is a separate resolution from
		// the one adoptRemoteTicketsBlocking makes for the progress-line
		// announcement — that one covers the "start fresh" decision on the
		// progress channel, this one covers the adopted/failed line here.
		// [LAW:effects-at-boundaries]
		buildNote := resolveBuildStatusNote(time.Now())
		return writeInitHumanOutput(inv.Stdout, report, buildNote)
	}}, acquire
}

// initUsage is the one spelling of init's surface. [LAW:one-source-of-truth]
const initUsage = "usage: lit init [--prefix <prefix>] [--skip-hooks]"

type labeledStatus struct {
	label  string
	status string
	reason string
}

func formatLabeledEntry(item labeledStatus) string {
	entry := item.label
	if item.reason != "" {
		entry += " (" + item.reason + ")"
	}
	return entry
}

func writeInitHumanOutput(w io.Writer, report initReport, buildNote string) error {
	items := []labeledStatus{
		{"pre-push hook", report.Hooks, ""},
	}

	var updated, skipped, unchanged []string
	for _, item := range items {
		entry := formatLabeledEntry(item)
		switch item.status {
		case "created", "updated", "installed":
			updated = append(updated, entry)
		case "skipped":
			skipped = append(skipped, entry)
		case "unchanged":
			unchanged = append(unchanged, entry)
		}
	}

	if report.DBCreated {
		if _, err := fmt.Fprintf(w, "Initialized lit workspace\n"); err != nil {
			return err
		}
	} else {
		if _, err := fmt.Fprintf(w, "lit workspace already initialized\n"); err != nil {
			return err
		}
	}
	// Always printed, for every init, because the prefix lit STORED is not
	// always the prefix the caller typed: ConfiguredPrefix slugifies and
	// truncates at PrefixMaxLength, so `--prefix payment_service` becomes
	// `payment-serv`. Reporting it is how the caller learns the real value here
	// rather than from the first issue id — `lit prefix set` already echoes its
	// normalized result, and the two siblings should not differ on that.
	// [LAW:no-silent-failure] input we materially changed is reported, not
	// swallowed. [LAW:dataflow-not-control-flow] one unconditional line.
	if _, err := fmt.Fprintf(w, "  issue_prefix: %s\n", report.IssuePrefix); err != nil {
		return err
	}
	if err := writeInitSyncLine(w, report.Sync, buildNote); err != nil {
		return err
	}
	for _, line := range report.Config {
		if _, err := fmt.Fprintf(w, "  config: %s\n", line); err != nil {
			return err
		}
	}
	if len(updated) > 0 {
		if _, err := fmt.Fprintf(w, "  Updated: %s\n", strings.Join(updated, ", ")); err != nil {
			return err
		}
	}
	if len(unchanged) > 0 {
		if _, err := fmt.Fprintf(w, "  Up to date: %s\n", strings.Join(unchanged, ", ")); err != nil {
			return err
		}
	}
	if len(skipped) > 0 {
		if _, err := fmt.Fprintf(w, "  Skipped: %s\n", strings.Join(skipped, ", ")); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintf(w, "  Guidance: `lit workflows` shows the work lifecycle and the guidance active at each point (`lit workflows edit <id-or-point>` to customize)\n"); err != nil {
		return err
	}
	return nil
}

// applyOnInit carries out what init decided about the project config, on the
// store init just created or adopted. It learns the config in force from how
// init came by the store (initStore), and opens it to write only to apply: a
// write open records this checkout as a writer, a commit a clone that applies
// nothing would push for no change. An apply goes in over the defaults, so
// only into a store with nothing applied: one that already holds an apply
// keeps it, and the write's transaction refuses an apply another init made
// since. It returns the report's lines: what was put in force or why nothing
// was, then how the file stands against the config in force.
func applyOnInit(ctx context.Context, inv Invocation, ws workspace.Info, made initStore, file configFile, decision initDecision) ([]string, error) {
	held, err := made.configInForce(ctx, inv, ws)
	if err != nil {
		return nil, err
	}
	var lines []string
	switch d := decideInitOver(decision, held).(type) {
	case initNoFile:
	case initRefused:
		lines = append(lines, config.ProjectPath+" was not put in force: "+strings.Join(d.faults, "; "))
	case initKept:
		lines = append(lines, keptByInit(d.held))
	case initContent:
		var line string
		if held, line, err = applyInitContent(ctx, inv, ws, d.content); err != nil {
			return nil, err
		}
		lines = append(lines, line)
	default:
		// [LAW:types-are-the-program] exception: Go has no closed sum;
		// decideInit and decideInitOver return only the arms above, and
		// another stops here.
		panic(fmt.Sprintf("lit init: no arm for %T", d))
	}
	// What init leaves in force is recorded and, when this lit cannot run on
	// it, reported: an adopted store can hold a newer lit's apply.
	// [LAW:no-silent-failure]
	read := configOf(inv.Env, held)
	recordConfig(ctx, inv.Stderr, inv.Env, read)
	if _, err := read.run(); err != nil {
		lines = append(lines, err.Error())
	}
	if sentence := file.standing(held).sentence(); sentence != "" {
		lines = append(lines, sentence)
	}
	return lines, nil
}

// initStore is how init came by the store it leaves, which is what it knows
// of that store's config in force before any read.
type initStore interface {
	configInForce(ctx context.Context, inv Invocation, ws workspace.Info) (model.ConfigInForce, error)
}

// storeCreated is a store this init created. Nothing is applied to a store
// before it exists, so the defaults are in force, and init opens it only to
// apply: a store that nothing opens is not built until the first command
// that needs it.
type storeCreated struct{}

// storeFound is a store init adopted from a remote or found already in
// place, which may hold an apply.
type storeFound struct{}

func (storeCreated) configInForce(context.Context, Invocation, workspace.Info) (model.ConfigInForce, error) {
	return model.ConfigDefaults{}, nil
}

func (storeFound) configInForce(ctx context.Context, inv Invocation, ws workspace.Info) (model.ConfigInForce, error) {
	return initConfigInForce(ctx, inv, ws)
}

// initStoreOf is the store a bootstrap left: one it built, or one it found.
func initStoreOf(bootstrap storage.Bootstrap) initStore {
	if bootstrap.Built() {
		return storeCreated{}
	}
	return storeFound{}
}

// initConfigInForce is the config in force of a store init found or
// adopted, read without opening it to write.
func initConfigInForce(ctx context.Context, inv Invocation, ws workspace.Info) (model.ConfigInForce, error) {
	ap, err := app.Open(ctx, inv.Env, inv.Stderr, ws, app.AccessRead)
	if err != nil {
		return nil, err
	}
	var held model.ConfigInForce
	err = runThenMeasure(ctx, ws.DatabasePath, ap.Close, func() error {
		var err error
		if held, err = ap.Store.ConfigInForce(ctx); err != nil {
			return fmt.Errorf("read the config in force: %w", err)
		}
		return nil
	})
	return held, err
}

// applyInitContent puts content in force over the defaults, and says what is
// in force after and the report's line for it: the apply, or the apply the
// write found the store already holding, which it keeps.
func applyInitContent(ctx context.Context, inv Invocation, ws workspace.Info, content config.Checked) (model.ConfigInForce, string, error) {
	ap, err := app.Open(ctx, inv.Env, inv.Stderr, ws, app.AccessWriteRoutine)
	if err != nil {
		return nil, "", err
	}
	var held model.ConfigInForce
	var line string
	err = runThenMeasure(ctx, ws.DatabasePath, ap.Close, func() error {
		applied, err := ap.Store.ApplyConfig(ctx, storage.ApplyConfigInput{Content: content, By: resolveIdentity(inv.Env, ""), Against: model.ConfigDefaults{}})
		var changed storage.ConfigChangedError
		switch {
		case errors.As(err, &changed):
			held, line = changed.Held, keptByInit(changed.Held)
		case err != nil:
			return err
		default:
			held, line = applied, config.ProjectPath+" is in force ("+applied.Fact()+")"
		}
		return nil
	})
	return held, line, err
}

// keptByInit is the report's line for a store whose config in force init
// kept rather than apply the checkout's file over it.
func keptByInit(held model.ConfigInForce) string {
	return "this store already holds a config in force (" + held.Fact() + "); init left it as it was"
}
