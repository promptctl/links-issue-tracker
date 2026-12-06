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

// configRead is what a read of the config in force came to: a config this
// lit runs on (configRuns), one it cannot run on (configRefused), or none,
// because the read failed (configUnreadable). A unit of work reads it from
// the store it holds at the moment it decides, since an apply, or a sync that
// lands one, changes it within a command; the steps after a unit's store
// closes run on the read it made as it closed, after its own writes, and the
// workers it launches are handed that read. [LAW:types-are-the-program] each
// arm holds only what it has, and a config is reached only through run, which
// says why there is none.
type configRead interface {
	// run is the config a decision runs on, or why there is none.
	run() (config.Config, error)
	// fact names it on an event: config.project's value.
	fact() string
	// handed is it as a worker the unit launches is handed it.
	handed() handedConfig
	// layer is the project layer whose keys the command checks against the
	// settings: the empty layer when there is none this lit can read.
	layer() config.Checked
	// notice is the line a command that ran on it prints about it, "" for
	// none.
	notice() string
}

// configRuns is a config this lit runs on, and the fact naming it.
type configRuns struct {
	named   string
	project config.Checked
	cfg     config.Config
	note    string
}

// configRefused is a config in force this lit cannot run on: an apply a
// newer lit made, or a global config that faults under it.
type configRefused struct {
	named   string
	content string
	// project is the layer whose keys are checked: the empty layer when the
	// project config itself is what this lit cannot run on.
	project config.Checked
	err     error
}

// configUnreadable is a config in force that could not be read.
type configUnreadable struct{ err error }

// unreadableConfig is the fact of a config in force that could not be read.
const unreadableConfig = "unreadable"

func (c configRuns) run() (config.Config, error)       { return c.cfg, nil }
func (c configRefused) run() (config.Config, error)    { return config.Config{}, c.err }
func (c configUnreadable) run() (config.Config, error) { return config.Config{}, c.err }

func (c configRuns) fact() string     { return c.named }
func (c configRefused) fact() string  { return c.named }
func (configUnreadable) fact() string { return unreadableConfig }

func (c configRuns) handed() handedConfig {
	return handedConfig{Fact: c.named, Content: string(c.project.Content())}
}
func (c configRefused) handed() handedConfig {
	return handedConfig{Fact: c.named, Content: c.content, Error: c.err.Error()}
}
func (c configUnreadable) handed() handedConfig {
	return handedConfig{Fact: unreadableConfig, Error: c.err.Error()}
}

func (c configRuns) layer() config.Checked     { return c.project }
func (c configRefused) layer() config.Checked  { return c.project }
func (configUnreadable) layer() config.Checked { return config.Checked{} }

func (c configRuns) notice() string     { return c.note }
func (configRefused) notice() string    { return "" }
func (configUnreadable) notice() string { return "" }

// readConfig is st's config in force now, under the person's global config.
// [LAW:one-source-of-truth] the store owns the config in force.
func readConfig(ctx context.Context, env environ.Env, st storage.ConfigStore) configRead {
	held, err := st.ConfigInForce(ctx)
	if err != nil {
		return configUnreadable{err: fmt.Errorf("read the config in force: %w", err)}
	}
	return configOf(env, held)
}

// peekConfig is the config in force of ws's store, read without migrating
// the store or waiting on its hold (engine.PeekConfigInForce), under the
// global config.
func peekConfig(ctx context.Context, inv Invocation, ws workspace.Info) configRead {
	held, err := engine.PeekConfigInForce(ctx, inv.Env, inv.Stderr, ws.DatabasePath, ws.WorkspaceID)
	if err != nil {
		return configUnreadable{err: fmt.Errorf("read the config in force: %w", err)}
	}
	return configOf(inv.Env, held)
}

// configOf is the config held puts in force, under the global config.
// [LAW:parse-dont-validate] an apply read back from a store may come from a
// newer lit, so it is checked once, here, on its way in.
func configOf(env environ.Env, held model.ConfigInForce) configRead {
	switch held := held.(type) {
	case model.ConfigApplied:
		project, err := config.Check([]byte(held.Apply.Content))
		if err != nil {
			return configRefused{named: held.Fact(), content: held.Apply.Content, err: CannotRunError{Apply: held.Apply, Faults: err}}
		}
		return loaded(env, held.Fact(), project, "")
	case model.ConfigDefaults:
		return loaded(env, held.Fact(), config.Checked{}, "")
	case model.ConfigPredatesApplies:
		return loaded(env, held.Fact(), config.Checked{}, "this store's schema predates applied config, so this command runs on the defaults and your global config")
	}
	// [LAW:types-are-the-program] exception: Go has no closed sum; model's
	// three arms are every config in force, and a fourth stops here at its
	// first read.
	panic(fmt.Sprintf("no config for the config in force %T", held))
}

// loaded is project under the global config in env, named by named.
func loaded(env environ.Env, named string, project config.Checked, note string) configRead {
	cfg, err := config.Load(env, project)
	if err != nil {
		return configRefused{named: named, content: string(project.Content()), project: project, err: err}
	}
	return configRuns{named: named, project: project, cfg: cfg, note: note}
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

// Where a config a reader falls back to came from, when the config in force
// gave it none.
const (
	// fallbackGlobal: the defaults under the person's global config alone.
	fallbackGlobal = "global"
	// fallbackBuiltIn: the built-in defaults, the global config faulting too.
	fallbackBuiltIn = "built-in"
)

// fallbackConfig is the config read runs on, or, when there is none, the
// defaults under the global config alone, saying why on stderr; and the fact
// naming what it ran on: read's own, fallbackGlobal or fallbackBuiltIn. It is
// for the readers that produce their output whatever the config in force is:
// the quickstart guidance, and a page to the owner.
// [LAW:no-silent-failure] exception: those readers exist to reach the person
// when the store's config cannot be read or run on, so they run on what can
// be; stderr says why, the command's event carries the read's error, and a
// page's trace names the config it ran on.
func fallbackConfig(stderr io.Writer, env environ.Env, read configRead, what string) (config.Config, string) {
	cfg, err := read.run()
	if err == nil {
		return cfg, read.fact()
	}
	fmt.Fprintf(stderr, "lit: %s runs on the defaults and your global config: %v\n", what, err)
	global, globalErr := config.Load(env, config.Checked{})
	if globalErr != nil {
		fmt.Fprintf(stderr, "lit: %s runs on the built-in defaults: %v\n", what, globalErr)
		return config.Defaults(), fallbackBuiltIn
	}
	return global, fallbackGlobal
}

// recordConfig is what a command records about the config it ran on, once:
// config.project names it (applied:<digest>, defaults, predates-applies or
// unreadable), config.project_error says why there is no config to run on,
// the read's notice is printed, and each key the global file or the project
// config in force sets that is no setting is a warning on stderr. The command
// runs either way, because a key that changes nothing is a reason to look,
// not to stop. [LAW:nothing-unseen]
func recordConfig(ctx context.Context, stderr io.Writer, env environ.Env, read configRead) {
	_, err := read.run()
	telemetry.Set(ctx, "config.project", read.fact())
	telemetry.Set(ctx, "config.project_error", telemetry.ErrorText(err))
	if note := read.notice(); note != "" {
		fmt.Fprintf(stderr, "lit: %s\n", note)
	}
	unknown, unknownErr := config.UnknownKeys(env, read.layer())
	telemetry.Set(ctx, "config.unknown_keys", unknown)
	telemetry.Set(ctx, "config.unknown_keys_error", telemetry.ErrorText(unknownErr))
	fmt.Fprint(stderr, unknownConfigKeyWarnings(unknown, unknownErr))
}

// guidanceConfig is the config bare `lit` and `lit quickstart` render on.
// They print their guidance whatever state the store is in, so they peek at
// it, and say on stderr what they ran on when it is not the config in force:
// a store busy or unreadable, or an apply this lit cannot run on.
func guidanceConfig(ctx context.Context, inv Invocation, ws workspace.Info) config.Config {
	read := peekConfig(ctx, inv, ws)
	recordConfig(ctx, inv.Stderr, inv.Env, read)
	cfg, _ := fallbackConfig(inv.Stderr, inv.Env, read, "the guidance")
	return cfg
}

// handedConfig is a launcher's config in force as a worker is handed it: the
// fact naming it (config.project's value), the apply's content when one is in
// force, and why the launcher had no config to run on when it had none.
// configRead.handed writes it and read reads it back, the one encoding of a
// read on the wire.
type handedConfig struct {
	Fact    string `json:"fact"`
	Content string `json:"content,omitempty"`
	Error   string `json:"error,omitempty"`
}

// read is the config h hands over, under the global config in env.
func (h handedConfig) read(env environ.Env) configRead {
	switch {
	case h.Fact == unreadableConfig:
		return configUnreadable{err: fmt.Errorf("the launcher could not read the config in force: %s", h.Error)}
	case h.Error != "":
		return configRefused{named: h.Fact, content: h.Content, err: fmt.Errorf("the launcher could not run on the config in force (%s): %s", h.Fact, h.Error)}
	}
	project, err := config.Check([]byte(h.Content))
	if err != nil {
		return configRefused{named: h.Fact, content: h.Content, err: fmt.Errorf("the launcher's config in force (%s) is one this lit cannot run on: %w", h.Fact, err)}
	}
	return loaded(env, h.Fact, project, "")
}

// recordSyncConfig records the config in force a sync command ran on, read
// as its session closed, and the config in force before its work: they
// differ when a step of it — a pull, a reconcile, a take — landed another
// clone's apply. Both facts are always set, so a sync that changed nothing
// reads that way. [LAW:nothing-unseen]
func recordSyncConfig(ctx context.Context, stderr io.Writer, env environ.Env, before, after configRead) {
	recordConfig(ctx, stderr, env, after)
	telemetry.Set(ctx, "config.before", before.fact())
	telemetry.Set(ctx, "config.after", after.fact())
}
