package cli

import (
	"errors"
	"strings"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/model"
)

// newerLitApply is an apply this lit cannot run on: a value no setting of
// this lit's accepts.
var newerLitApply = model.ConfigApplied{Apply: model.ConfigApply{ID: "cfg-newer", Content: "[snapshot]\nretention_budget = -1\n"}}

// A worker handed a read gets back the read its launcher made: a config it
// runs on, one its launcher could not run on, refused for the launcher's
// reason, and one its launcher could not read, which stays unreadable even
// when the reason is missing from the wire.
func TestAHandedReadIsTheLaunchersRead(t *testing.T) {
	env := runEnv(t)
	runs := launcherOf(t, "[sync]\nreceive = false\n")
	refused := configOf(env, newerLitApply)
	globalFault := configRefused{named: runs.fact(), content: "[sync]\nreceive = false\n", err: errors.New("the global config faults under it")}
	unreadable := configUnreadable{err: errors.New("the store is gone")}
	for _, tc := range []struct {
		name     string
		wire     handedConfig
		wantFact string
		wantErr  string
	}{
		{"runs", runs.handed(), runs.fact(), ""},
		{"refused", refused.handed(), refused.fact(), "cannot run on"},
		{"refused by the global config", globalFault.handed(), globalFault.fact(), "the global config faults"},
		{"unreadable", unreadable.handed(), unreadableConfig, "the store is gone"},
		{"unreadable with no reason", handedConfig{Fact: unreadableConfig}, unreadableConfig, "could not read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.wire.read(env)
			if got.fact() != tc.wantFact {
				t.Fatalf("fact() = %q, want %q", got.fact(), tc.wantFact)
			}
			_, err := got.run()
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("run() error = %v, want a config to run on", err)
			case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
				t.Fatalf("run() error = %v, want one naming %q", err, tc.wantErr)
			}
		})
	}
	cfg, err := runs.handed().read(env).run()
	if err != nil || cfg.Sync.Receive {
		t.Fatalf("the handed config = %+v, %v; want the launcher's, receive off", cfg.Sync, err)
	}
}

// A reader that must produce its output runs on the config in force when it
// can, and on the global config alone when the config in force cannot be run
// on or read, and says which it ran on.
func TestAFallbackSaysWhatItRanOn(t *testing.T) {
	env := runEnv(t)
	for _, tc := range []struct {
		name string
		read configRead
		want string
	}{
		{"the config in force", launcherOf(t, "[sync]\nreceive = false\n"), "applied:" + string(model.ConfigApply{Content: "[sync]\nreceive = false\n"}.Digest())},
		{"an apply this lit cannot run on", configOf(env, newerLitApply), fallbackGlobal},
		{"an unreadable config", configUnreadable{err: errors.New("gone")}, fallbackGlobal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stderr strings.Builder
			if _, ranOn := fallbackConfig(&stderr, env, tc.read, "the page"); ranOn != tc.want {
				t.Fatalf("ran on %q, want %q", ranOn, tc.want)
			}
			if said := stderr.String() != ""; said != (tc.want == fallbackGlobal) {
				t.Fatalf("stderr = %q; a fallback says why, and the config in force says nothing", stderr.String())
			}
		})
	}
}

// A store whose schema predates applies runs on the defaults and the global
// config, and a command that ran on it says the schema predates applied
// config, never that nothing is applied; a store with nothing applied says
// nothing.
func TestAStoreThatPredatesAppliesSaysSo(t *testing.T) {
	env := runEnv(t)
	predates := configOf(env, model.ConfigPredatesApplies{})
	if _, err := predates.run(); err != nil || predates.fact() != "predates-applies" {
		t.Fatalf("predates: fact %q, run error %v; want predates-applies on the defaults", predates.fact(), err)
	}
	if !strings.Contains(predates.notice(), "predates applied config") {
		t.Fatalf("predates notice = %q, want it to say the schema predates applied config", predates.notice())
	}
	if defaults := configOf(env, model.ConfigDefaults{}); defaults.notice() != "" {
		t.Fatalf("defaults notice = %q, want none", defaults.notice())
	}
}
