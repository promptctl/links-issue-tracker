package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/viper"

	"github.com/promptctl/links-issue-tracker/internal/environ"
	"github.com/promptctl/links-issue-tracker/internal/historywindow"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/pathspec"
)

// Config holds user-level settings loaded from ~/.config/links-issue-tracker/config.toml.
type Config struct {
	Ready      ReadyConfig      `mapstructure:"ready"`
	Quickstart QuickstartConfig `mapstructure:"quickstart"`
	Snapshot   SnapshotConfig   `mapstructure:"snapshot"`
	Sync       SyncConfig       `mapstructure:"sync"`
	Claims     ClaimsConfig     `mapstructure:"claims"`
}

type ReadyConfig struct {
	RequiredFields []string `mapstructure:"required_fields"`
}

type QuickstartConfig struct {
	SoilMode bool `mapstructure:"soil_mode"`
}

type SnapshotConfig struct {
	RetentionBudget int `mapstructure:"retention_budget"`
}

// ClaimsConfig tunes the read-time derivation of which checkout is working
// which lane (design-docs/work-claims.md).
type ClaimsConfig struct {
	// FreshnessWindow is T: how long a checkout's last work in a lane keeps
	// holding that lane. Past it the lane is available again.
	//
	// It is the same family of staleness heuristic as the orphaned-ticket
	// threshold, one level up — lane instead of ticket — and a heuristic for the
	// same reason: lit has no heartbeats and no liveness probes, so age is the
	// only honest evidence that a stream walked away. [LAW:one-source-of-truth]
	// It shares that threshold's value, not its subject (abandoned claim vs.
	// abandoned ticket), so the two stay separate constants, free to move apart.
	//
	// Filled by parseFreshnessWindow rather than by struct-tag decoding, which
	// is why the tag excludes it. Every other numeric setting in this file is a
	// bare integer, so `freshness_window = 72` is the mistake a reader of this
	// file is most likely to make — and viper's weak decoding would land it in
	// the Duration's underlying int64 as 72 *nanoseconds*, a positive value that
	// passes validation and expires every claim instantly.
	FreshnessWindow time.Duration `mapstructure:"-"`
}

// parseFreshnessWindow turns the raw claims.freshness_window value into a
// duration, and it is the reason that key is not decoded by struct tag. Its wire
// type is a duration *string* — "72h", "90m" — and viper's decode hook only
// converts a string source, so a bare number silently bypasses it and weak-decodes
// into nanoseconds. Reading the raw value as a string and parsing it here means a
// bare `72` fails as "missing unit in duration" instead of arriving as a plausible
// number that no later check can tell apart from a deliberate one.
//
// [LAW:parse-dont-validate] Validating that the number is positive never
// establishes that it is a duration at all, which is exactly the question that
// matters: 72ns is positive. One crossing, and past it the value is a duration
// because parsing is what produced it. [LAW:no-silent-failure] Both failure
// arms — unparseable, and parseable but non-positive — are loud.
func parseFreshnessWindow(raw string) (time.Duration, error) {
	window, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("config: claims.freshness_window must be a duration with a unit, like \"72h\" or \"90m\" (got %q): %w", raw, err)
	}
	if window <= 0 {
		return 0, fmt.Errorf("config: claims.freshness_window must be positive, got %s", window)
	}
	return window, nil
}

// parseHistoryWindow is sync.history_bound as the window it names, refused
// when either count is not a whole number of commits or the pair keeps none
// or drops none. A TOML integer, and the default, are int64; anything else is
// a value the user did not mean as a count. Both counts are judged, so a file
// with two bad counts names both. [LAW:parse-dont-validate]
func parseHistoryWindow(v *viper.Viper) (historywindow.Window, []error) {
	var faults []error
	count := func(key string) uint64 {
		n, ok := v.Get(key).(int64)
		if !ok || n < 0 {
			faults = append(faults, fmt.Errorf("config: %s must be a whole number of commits, got %#v (%T)", key, v.Get(key), v.Get(key)))
			return 0
		}
		return uint64(n)
	}
	reRootAt, keep := count("sync.history_bound.re_root_at"), count("sync.history_bound.keep")
	if len(faults) > 0 {
		return historywindow.Window{}, faults
	}
	window, err := historywindow.New(reRootAt, keep)
	if err != nil {
		return historywindow.Window{}, []error{fmt.Errorf("config: sync.history_bound: %w", err)}
	}
	return window, nil
}

type SyncConfig struct {
	Cadence SyncCadence `mapstructure:"cadence"`
	// Receive enables the background receive worker that fast-forwards the local
	// store to the remote head after a command, so an established clone sees
	// other machines' pushed tickets without a manual `lit sync pull`. It is
	// orthogonal to Cadence (which governs sending): a clone can receive
	// regardless of how it pushes. Default true — seamless multi-machine is the
	// goal; the off switch is the documented exception. [LAW:no-mode-explosion]
	// One boolean, one default, not a second cadence enum.
	Receive bool `mapstructure:"receive"`
	// OwnerNotifyCmd is the owner's out-of-band channel for degraded sync state:
	// a shell command lit runs when it detects a real divergence or a failing
	// push — e.g. a curl to an ntfy topic — with the event's facts in
	// LIT_NOTIFY_* environment variables. Empty (the default) means no channel
	// is configured and nothing runs. One string, not a mode: what to send and
	// where is the command's business, never lit's.
	// [LAW:no-mode-explosion]
	OwnerNotifyCmd string `mapstructure:"owner_notify_cmd"`
	// HistoryWindow is sync.history_bound: the window the sync branch's
	// history is kept inside. A push that leaves the remote head at height
	// re_root_at or above re-roots it, keeping keep commits. It is what sets a
	// store's size, since the store grows with every commit it keeps. The
	// defaults hold this repository's store between 35.8 MB and 64.7 MB,
	// measured on a copy of it (links-storage-3k6u.8ka). Filled by
	// parseHistoryWindow rather than by struct-tag decoding, whose weak decode
	// would take re_root_at = -1 as a height no push ever reaches.
	HistoryWindow historywindow.Window `mapstructure:"-"`
}

// SyncCadence selects when lit mirrors its Dolt store to the configured git
// remote. [LAW:no-mode-explosion] The set is deliberately closed to two values
// with one default; a new cadence is a new const in syncCadences with a doc
// line, never a per-command toggle or an independent boolean.
type SyncCadence string

const (
	// SyncCadenceOnPush mirrors only when the managed pre-push git hook runs
	// (one push per `git push`). Opt-in: a mutation on this cadence is only
	// durable on the remote once the user remembers to `git push`. Kept for
	// users who deliberately want to batch their network traffic, never as the
	// default a workspace falls into silently.
	SyncCadenceOnPush SyncCadence = "on-push"
	// SyncCadenceOnChange mirrors after every mutating lit command, shrinking
	// the window where local ticket state is invisible to other clones to
	// roughly zero. The default: a connected workspace's changes reach the
	// remote without a separate push step, so "durable locally" and "durable on
	// the remote" stop being two facts a human has to keep in sync by hand.
	// [LAW:one-source-of-truth]
	SyncCadenceOnChange SyncCadence = "on-change"
)

// syncCadences is the closed set of legal cadence values in documentation
// order. [LAW:one-source-of-truth] valid() and syncCadenceValues() both derive
// from this one list, so validation and the error message cannot drift from
// each other. The shipped default (sync.cadence in the settings table) is a
// separate, independently chosen literal — deliberately not "whichever value is
// first in this list" — so reordering this list alone never changes which
// cadence a workspace with no config file falls into.
var syncCadences = []SyncCadence{SyncCadenceOnPush, SyncCadenceOnChange}

func (c SyncCadence) valid() bool {
	for _, candidate := range syncCadences {
		if c == candidate {
			return true
		}
	}
	return false
}

func syncCadenceValues() string {
	parts := make([]string, len(syncCadences))
	for i, candidate := range syncCadences {
		parts[i] = string(candidate)
	}
	return strings.Join(parts, ", ")
}

const globalConfigPathEnv = "LIT_CONFIG_GLOBAL_PATH"

// WorkflowPathEnv lists extra workflow layer roots, separated as PATH is. A
// Claude Code plugin's SessionStart hook adds its own directory with `lit
// workflows register`, so the plugin's definitions are active exactly while
// the plugin is.
const WorkflowPathEnv = "LIT_WORKFLOW_PATH"

// ClaudeEnvFileEnv names the file Claude Code gives a SessionStart hook: each
// line the hook appends is sourced before every Bash command of the session.
// `lit workflows register` appends to it.
const ClaudeEnvFileEnv = "CLAUDE_ENV_FILE"

// PathEnvVars is every environment variable that points lit at a file or
// directory of the user's own: a config file in place of the one lit would
// otherwise read, extra workflow directories, and the session file `lit
// workflows register` writes. Test suites leave them all out, so no test reads
// or writes what a developer's shell or Claude session points at.
func PathEnvVars() []string {
	return []string{globalConfigPathEnv, WorkflowPathEnv, ClaudeEnvFileEnv}
}

// appDirName is lit's directory under each XDG base directory.
// [LAW:one-source-of-truth]
const appDirName = "links-issue-tracker"

// ConfigDir returns the canonical directory where global config and templates live.
func ConfigDir(env environ.Env) string {
	if xdg := env.Get("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(xdg, appDirName)
	}
	home, err := env.HomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".config", appDirName)
}

// StateDir returns the directory for lit's per-user state that outlives one
// invocation but is no project's data: XDG_STATE_HOME, by default
// ~/.local/state.
func StateDir(env environ.Env) (string, error) {
	if xdg := env.Get("XDG_STATE_HOME"); xdg != "" {
		return filepath.Join(xdg, appDirName), nil
	}
	home, err := env.HomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve state directory: %w", err)
	}
	return filepath.Join(home, ".local", "state", appDirName), nil
}

// settings is every key a config layer can set, with the value it takes when
// no layer sets it. [LAW:one-source-of-truth] Load's defaults and the keys
// UnknownKeys accepts are both this table, and TestSettingsAreTheKeysLoadReads
// holds it to the keys Load decodes, so a key cannot be read without a default
// or accepted without being read.
var settings = map[string]any{
	"ready.required_fields":         []string{},
	"quickstart.soil_mode":          false,
	"snapshot.retention_budget":     5,
	"sync.cadence":                  string(SyncCadenceOnChange),
	"sync.receive":                  true,
	"sync.owner_notify_cmd":         "",
	"sync.history_bound.re_root_at": int64(2000),
	"sync.history_bound.keep":       int64(1000),
	"claims.freshness_window":       "6h",
}

// legacyRequiredFieldsKey is the top-level spelling of ready.required_fields.
// It has no default of its own: each layer's value is appended to that layer's
// ready.required_fields list by mergeConfigFile.
const legacyRequiredFieldsKey = "required_fields"

// statusesPrefix starts every key of the [statuses] section, which
// model.StatusesOf judges, unknown keys included: it is workspace truth read
// off the config in force, never a setting Load decodes.
const statusesPrefix = "statuses."

// isSetting reports whether a key a config layer sets is one lit reads.
func isSetting(key string) bool {
	_, ok := settings[key]
	return ok || key == legacyRequiredFieldsKey || strings.HasPrefix(key, statusesPrefix)
}

// UnknownKey is a key a config file sets that is no setting of lit's, so
// setting it changes nothing: a misspelling, a removed setting, or one a newer
// lit added.
type UnknownKey struct {
	Key  string `json:"key"`
	File string `json:"file"`
}

// UnknownKeys lists the keys the global file sets that are no setting, and
// project, the ones the project config in force sets (Checked.UnknownKeys, or
// Faults.Unknown for an apply this lit cannot run on), in precedence order and alphabetically within
// each. Load does not refuse them: an applied project config may come from a
// newer lit, and refusing a key it added would break every command on an
// older one. A global file that does not parse is the error, and hides none
// of the project config's keys. Keys are as viper reads them, lowercased, which is also how Load
// matches them to settings.
func UnknownKeys(env environ.Env, project []string) ([]UnknownKey, error) {
	unknown := []UnknownKey{}
	global, err := readGlobal(env)
	if err == nil {
		path := globalConfigPath(env).String()
		for _, key := range unknownIn(global) {
			unknown = append(unknown, UnknownKey{Key: key, File: path})
		}
	}
	for _, key := range project {
		unknown = append(unknown, UnknownKey{Key: key, File: ProjectInForce})
	}
	return unknown, err
}

// ProjectInForce is how a message names the project config in force.
const ProjectInForce = "the project config in force"

// Load is the config a decision runs on: the built-in defaults, under the
// person's global file (~/.config/links-issue-tracker/config.toml), under the
// project config in force. A missing global file sets nothing. One rule spans
// two keys a layer can each set legally (sync.history_bound's keep below its
// re_root_at), so the merge is settled again, and a fault there names every
// fault in the merged config. [LAW:single-enforcer]
func Load(env environ.Env, project Checked) (Config, error) {
	global, err := readGlobal(env)
	if err != nil {
		return Config{}, err
	}
	if slices.ContainsFunc(global.AllKeys(), func(key string) bool { return strings.HasPrefix(key, statusesPrefix) }) {
		return Config{}, fmt.Errorf("the global config %s sets [statuses]; the statuses are the workspace's, so they go in %s and `lit config apply` puts them in force", globalConfigPath(env), ProjectPath)
	}
	projectFile, err := parseLayer(project.content)
	if err != nil {
		return Config{}, fmt.Errorf("parse the project config in force: %w", err)
	}
	v := withDefaults()
	var required []string
	for _, layer := range []*viper.Viper{global, projectFile} {
		if err := v.MergeConfigMap(layer.AllSettings()); err != nil {
			return Config{}, fmt.Errorf("merge config: %w", err)
		}
		required = append(required, layerRequiredFields(layer)...)
	}
	cfg, faults := settle(v, required)
	if len(faults) > 0 {
		return Config{}, fmt.Errorf("the global config %s under the project config in force: %w", globalConfigPath(env), errors.Join(faults...))
	}
	return cfg, nil
}

// Checked is one config layer's content that this lit can run on: content
// only Check makes, so holding one is the proof it parsed and every setting
// it sets is legal. It keeps the keys it sets that this lit does not read,
// which a caller judges for itself: a file being applied refuses them, and a
// config read back from a store, likely written by a newer lit, warns.
// [LAW:parse-dont-validate]
type Checked struct {
	content []byte
	unknown []string
}

// Content is the layer's bytes.
func (c Checked) Content() []byte { return slices.Clone(c.content) }

// UnknownKeys is every key the layer sets that is no setting of this lit's,
// alphabetically.
func (c Checked) UnknownKeys() []string { return slices.Clone(c.unknown) }

// Faults is a config layer this lit cannot run on: every fault in it, a TOML
// decode fault included, and beside them the keys it sets that this lit does
// not read, which a refused layer would otherwise hide from a caller that
// judges them. [LAW:no-silent-failure] It is Check's verdict, not an error:
// the error a refusal raises carries it (CannotRunError), so no *Faults can
// stand in an error interface, where a nil one would read as a failure.
type Faults struct {
	Faults  []error
	Unknown []string
}

func (f Faults) String() string {
	return errors.Join(f.Faults...).Error()
}

// Check parses content as one config layer over the built-in defaults and
// names every fault in it: a file that does not decode as TOML is one fault,
// and every setting it sets with an illegal value is one more. It is the one
// judge of whether content is a config this lit can run on, for a file being
// applied and for an apply read back from a store alike. [LAW:single-enforcer]
// [LAW:types-are-the-program] its one failure is Faults, nil for a layer this
// lit runs on, so no caller judges an error of another kind.
func Check(content []byte) (Checked, *Faults) {
	file, err := parseLayer(content)
	if err != nil {
		return Checked{}, &Faults{Faults: []error{err}}
	}
	v := withDefaults()
	if err := v.MergeConfigMap(file.AllSettings()); err != nil {
		return Checked{}, &Faults{Faults: []error{err}}
	}
	unknown := unknownIn(file)
	_, faults := settle(v, layerRequiredFields(file))
	if _, err := model.StatusesOf(content); err != nil {
		faults = append(faults, fmt.Errorf("config: %w", err))
	}
	if len(faults) > 0 {
		return Checked{}, &Faults{Faults: faults, Unknown: unknown}
	}
	return Checked{content: slices.Clone(content), unknown: unknown}, nil
}

// Defaults is the config with every setting at its built-in value, which is
// a config this lit runs on by construction: a default that settle refuses is
// a defect in the settings table.
func Defaults() Config {
	cfg, faults := settle(withDefaults(), nil)
	if len(faults) > 0 {
		panic(fmt.Sprintf("the built-in config defaults are refused: %v", errors.Join(faults...)))
	}
	return cfg
}

// withDefaults is a config with every setting at its built-in value.
func withDefaults() *viper.Viper {
	v := viper.New()
	for key, value := range settings {
		v.SetDefault(key, value)
	}
	return v
}

// settle is the config v holds, or every fault in it: each setting is read
// and judged on its own, so one bad value hides no other. required is the
// layers' required-field contributions in precedence order; none leaves the
// default. [LAW:single-enforcer] every legality rule a config's settings obey
// is judged here, once, so the trusted values downstream are never
// re-checked: snapshot.retention_budget is > 0 for every caller of
// dbsnapshot.Prune; sync.cadence is a legal cadence the one owner of sync
// scheduling switches on; claims.freshness_window is a positive duration
// (GetString, not GetDuration, since viper's cast would repeat the weak decode
// parseFreshnessWindow exists to refuse); sync.history_bound is a window that
// keeps and drops. [LAW:no-silent-failure] an illegal value fails loudly here
// rather than silently falling back.
func settle(v *viper.Viper, required []string) (Config, []error) {
	var cfg Config
	var faults []error
	decode := func(key string, into any) bool {
		if err := v.UnmarshalKey(key, into); err != nil {
			faults = append(faults, fmt.Errorf("config: %s: %w", key, err))
			return false
		}
		return true
	}
	decode("quickstart.soil_mode", &cfg.Quickstart.SoilMode)
	decode("sync.receive", &cfg.Sync.Receive)
	decode("sync.owner_notify_cmd", &cfg.Sync.OwnerNotifyCmd)
	decode("ready.required_fields", &cfg.Ready.RequiredFields)
	if len(required) > 0 {
		cfg.Ready.RequiredFields = required
	}
	if decode("snapshot.retention_budget", &cfg.Snapshot.RetentionBudget) && cfg.Snapshot.RetentionBudget <= 0 {
		faults = append(faults, fmt.Errorf("config: snapshot.retention_budget must be > 0, got %d", cfg.Snapshot.RetentionBudget))
	}
	if decode("sync.cadence", &cfg.Sync.Cadence) && !cfg.Sync.Cadence.valid() {
		faults = append(faults, fmt.Errorf("config: sync.cadence must be one of %s, got %q", syncCadenceValues(), cfg.Sync.Cadence))
	}
	window, err := parseFreshnessWindow(v.GetString("claims.freshness_window"))
	if err != nil {
		faults = append(faults, err)
	}
	cfg.Claims.FreshnessWindow = window
	historyWindow, historyFaults := parseHistoryWindow(v)
	faults = append(faults, historyFaults...)
	cfg.Sync.HistoryWindow = historyWindow
	return cfg, faults
}

func globalConfigPath(env environ.Env) pathspec.PathSpec {
	return pathspec.New(env.Get(globalConfigPathEnv)).
		Or(pathspec.New(ConfigDir(env)).Join("config.toml"))
}

// readGlobal is the person's global config file, parsed: no file sets
// nothing.
func readGlobal(env environ.Env) (*viper.Viper, error) {
	path := globalConfigPath(env)
	content, err := os.ReadFile(path.String())
	if errors.Is(err, os.ErrNotExist) {
		content, err = nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read config %s: %w", path, err)
	}
	file, err := parseLayer(content)
	if err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}
	return file, nil
}

// ProjectPath is the project config file's path from a checkout's root, as
// git names it: the one file `lit config apply` puts in force, read only to
// apply it and to say how it stands against the config in force.
const ProjectPath = ".lit/config.toml"

// ProjectFile is the project config file of the checkout at root.
// [LAW:one-source-of-truth] ProjectPath is its one spelling.
func ProjectFile(root pathspec.PathSpec) pathspec.PathSpec {
	return root.Join(filepath.FromSlash(ProjectPath))
}

// layerRequiredFields is the required fields one layer contributes: its
// ready.required_fields, then the top-level spelling's.
func layerRequiredFields(file *viper.Viper) []string {
	return append(file.GetStringSlice("ready.required_fields"), file.GetStringSlice(legacyRequiredFieldsKey)...)
}

// unknownIn is every key file sets that is no setting, alphabetically. Keys
// are as viper reads them, lowercased, which is also how settings are matched.
func unknownIn(file *viper.Viper) []string {
	unknown := []string{}
	for _, key := range file.AllKeys() {
		if !isSetting(key) {
			unknown = append(unknown, key)
		}
	}
	slices.Sort(unknown)
	return unknown
}

// parseLayer is content decoded as TOML.
func parseLayer(content []byte) (*viper.Viper, error) {
	file := viper.New()
	file.SetConfigType("toml")
	if err := file.ReadConfig(bytes.NewReader(content)); err != nil {
		return nil, err
	}
	return file, nil
}
