package cli

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/config"
	"github.com/promptctl/links-issue-tracker/internal/engine"
	"github.com/promptctl/links-issue-tracker/internal/environ"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/telemetry"
	"github.com/promptctl/links-issue-tracker/internal/workspace"
)

// configInForce is the config a decision on st runs on now: st's config in
// force, under the person's global config. A decision reads it from the
// store it holds at the moment it decides, since an apply, or a sync that
// lands one, changes it within a command. It records and prints nothing: a
// command records the config it ran on once (recordConfigInForce).
// [LAW:one-source-of-truth] the store owns the config in force.
func configInForce(ctx context.Context, env environ.Env, st storage.ConfigStore) (config.Config, model.ConfigInForce, error) {
	held, err := st.ConfigInForce(ctx)
	if err != nil {
		return config.Config{}, nil, fmt.Errorf("read the config in force: %w", err)
	}
	cfg, err := loadInForce(env, held)
	return cfg, held, err
}

// loadInForce is the config held puts in force, under the global config.
func loadInForce(env environ.Env, held model.ConfigInForce) (config.Config, error) {
	project, err := projectOf(held)
	if err != nil {
		return config.Config{}, err
	}
	return config.Load(env, project)
}

// projectOf is the project config held puts in force: none for the defaults
// or a schema that predates applies, else the apply's content, or
// CannotRunError when this lit cannot run on it. [LAW:parse-dont-validate] an
// apply read back from a store may come from a newer lit, so it is checked
// once, here, on its way in.
func projectOf(held model.ConfigInForce) (config.Checked, error) {
	applied, ok := held.(model.ConfigApplied)
	if !ok {
		return config.Checked{}, nil
	}
	checked, err := config.Check([]byte(applied.Apply.Content))
	if err != nil {
		return config.Checked{}, CannotRunError{Apply: applied.Apply, Faults: err}
	}
	return checked, nil
}

// CannotRunError is a project config in force that this lit cannot run on,
// most likely applied by a newer lit. A decision that needs config refuses
// rather than run on a config the store's other clones are not running.
type CannotRunError struct {
	Apply  model.ConfigApply
	Faults error
}

func (e CannotRunError) Error() string {
	return fmt.Sprintf("the project config in force (applied:%s, by %s at %s) is one this lit cannot run on, likely applied by a newer lit; upgrade lit (`lit upgrade`) to run on it: %v",
		e.Apply.Digest(), e.Apply.CreatedBy.Raw(), e.Apply.CreatedAt.Format(time.RFC3339), e.Faults)
}

// orGlobal is cfg when err is nil, else the defaults under the global config
// alone, with a line on stderr saying why: for the readers that must produce
// their output whatever the config in force is — the quickstart guidance and
// a worker paging its owner. [LAW:no-silent-failure]
func orGlobal(stderr io.Writer, env environ.Env, cfg config.Config, err error, what string) config.Config {
	if err == nil {
		return cfg
	}
	fmt.Fprintf(stderr, "lit: %s runs on the defaults and your global config: %v\n", what, err)
	global, globalErr := config.Load(env, config.Checked{})
	if globalErr != nil {
		fmt.Fprintf(stderr, "lit: %s runs on the built-in defaults: %v\n", what, globalErr)
		return config.Defaults()
	}
	return global
}

// recordConfigInForce is what a command records about the config it ran on,
// once: config.project names it (applied:<digest>, defaults, or
// predates-applies), and each key the global file or the project config in
// force sets that is no setting is a warning on stderr. A config that could
// not be read is recorded as its error. The command runs either way, because
// a key that changes nothing is a reason to look, not to stop.
// [LAW:single-enforcer] it runs once per command, where the command reads
// the config it ran on, not inside configInForce, which a command can call
// several times. [LAW:nothing-unseen]
func recordConfigInForce(ctx context.Context, stderr io.Writer, env environ.Env, held model.ConfigInForce, err error) {
	telemetry.Set(ctx, "config.project_error", telemetry.ErrorText(err))
	if held == nil {
		return
	}
	telemetry.Set(ctx, "config.project", held.Fact())
	// An apply this lit cannot run on is err, recorded above; its keys are
	// read by no setting of this lit's, and are not listed.
	project, _ := projectOf(held)
	unknown, unknownErr := config.UnknownKeys(env, project)
	telemetry.Set(ctx, "config.unknown_keys", unknown)
	telemetry.Set(ctx, "config.unknown_keys_error", telemetry.ErrorText(unknownErr))
	fmt.Fprint(stderr, unknownConfigKeyWarnings(unknown, unknownErr))
}

// peekConfigInForce is the config in force of ws's store, read without
// migrating the store or waiting on its hold (engine.PeekConfigInForce),
// under the global config.
func peekConfigInForce(ctx context.Context, inv Invocation, ws workspace.Info) (config.Config, model.ConfigInForce, error) {
	held, err := engine.PeekConfigInForce(ctx, inv.Env, inv.Stderr, ws.DatabasePath, ws.WorkspaceID)
	if err != nil {
		return config.Config{}, nil, fmt.Errorf("read the config in force: %w", err)
	}
	cfg, err := loadInForce(inv.Env, held)
	return cfg, held, err
}

// guidanceConfig is the config bare `lit` and `lit quickstart` render on.
// They print their guidance whatever state the store is in, so they peek at
// it, and say on stderr what they ran on when it is not the config in force:
// a store busy or unreadable, an apply this lit cannot run on, or a schema
// that predates applied config, which is never reported as nothing applied.
func guidanceConfig(ctx context.Context, inv Invocation, ws workspace.Info) config.Config {
	cfg, held, err := peekConfigInForce(ctx, inv, ws)
	recordConfigInForce(ctx, inv.Stderr, inv.Env, held, err)
	if _, predates := held.(model.ConfigPredatesApplies); predates {
		fmt.Fprintln(inv.Stderr, "lit: this store's schema predates applied config; the guidance runs on the defaults and your global config")
	}
	return orGlobal(inv.Stderr, inv.Env, cfg, err, "the guidance")
}

// launcherConfig is the config in force a unit of work's store held as it
// closed, after the unit's own writes: what every step after the close runs
// on — the auto-sync policy, the pages it sends — and what the workers it
// launches are handed, for the failures they meet before they hold a store
// of their own. A read that failed carries its error, which stops exactly
// the steps that decide on config.
type launcherConfig struct {
	// held is the config in force the unit read, nil when the read failed or
	// when the config was handed to a worker rather than read by it.
	held model.ConfigInForce
	wire handedConfig
	cfg  config.Config
	err  error
}

// closedConfig is st's config in force as its unit of work closes it.
func closedConfig(ctx context.Context, env environ.Env, st storage.ConfigStore) launcherConfig {
	cfg, held, err := configInForce(ctx, env, st)
	return launcherConfig{held: held, wire: handedOf(held, err), cfg: cfg, err: err}
}

// handedLauncher is the launcher's config a worker was handed, loaded in the
// worker's env.
func handedLauncher(env environ.Env, h handedConfig) launcherConfig {
	cfg, err := h.load(env)
	return launcherConfig{wire: h, cfg: cfg, err: err}
}

// owner is the config a page sent on l reads its hook from.
func (l launcherConfig) owner(stderr io.Writer, env environ.Env) ownerConfig {
	return func() config.Config { return orGlobal(stderr, env, l.cfg, l.err, "the owner's page") }
}

// handedConfig is a launcher's config in force as a worker is handed it: the
// fact naming it (config.project's value), the apply's content when one is in
// force, and the launcher's error when it could not read it.
type handedConfig struct {
	Fact    string `json:"fact"`
	Content string `json:"content,omitempty"`
	Error   string `json:"error,omitempty"`
}

// unreadableConfig is the fact of a config in force that could not be read.
const unreadableConfig = "unreadable"

// handedOf is the config held, read with err, as a worker is handed it.
func handedOf(held model.ConfigInForce, err error) handedConfig {
	if held == nil {
		return handedConfig{Fact: unreadableConfig, Error: err.Error()}
	}
	h := handedConfig{Fact: held.Fact()}
	if applied, ok := held.(model.ConfigApplied); ok {
		h.Content = applied.Apply.Content
	}
	return h
}

// load is the config h hands over, under the global config in env.
func (h handedConfig) load(env environ.Env) (config.Config, error) {
	if h.Error != "" {
		return config.Config{}, fmt.Errorf("the launcher could not read the config in force: %s", h.Error)
	}
	project, err := config.Check([]byte(h.Content))
	if err != nil {
		return config.Config{}, fmt.Errorf("the launcher's config in force (%s) is one this lit cannot run on: %w", h.Fact, err)
	}
	return config.Load(env, project)
}

// recordLauncherConfig records the config in force a command's store held as
// it closed, the one a command run through runWithApp ran on.
func recordLauncherConfig(ctx context.Context, stderr io.Writer, env environ.Env, l launcherConfig) {
	recordConfigInForce(ctx, stderr, env, l.held, l.err)
}

// recordSyncConfig records the config in force a sync command ran on, read
// as its session closed, and the config in force before its work when a step
// of it — a pull, a reconcile, a take — landed another clone's apply. Both
// facts are always set, so a sync that changed nothing reads that way.
// [LAW:nothing-unseen]
func recordSyncConfig(ctx context.Context, stderr io.Writer, env environ.Env, before, after launcherConfig) {
	recordConfigInForce(ctx, stderr, env, after.held, after.err)
	telemetry.Set(ctx, "config.before", before.wire.Fact)
	telemetry.Set(ctx, "config.after", after.wire.Fact)
}
