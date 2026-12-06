package cli

import (
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/config"
	"github.com/promptctl/links-issue-tracker/internal/config/configtest"
	"github.com/promptctl/links-issue-tracker/internal/model"
)

// launcherOf is the config a command's store held in force as it closed,
// put in force from toml, as a test hands it to the steps after the close:
// the defaults when toml is empty. [LAW:one-source-of-truth] every test in
// this package that hands a config to those steps builds it here.
func launcherOf(t testing.TB, toml string) launcherConfig {
	t.Helper()
	var held model.ConfigInForce = model.ConfigDefaults{}
	if toml != "" {
		held = model.ConfigApplied{Apply: model.ConfigApply{ID: "cfg-test", Content: toml}}
	}
	cfg, err := config.Load(runEnv(t), configtest.Project(t, toml))
	if err != nil {
		t.Fatalf("load the config %q: %v", toml, err)
	}
	return launcherConfig{held: held, wire: handedOf(held, nil), cfg: cfg}
}

// ownerOf is the config a page of the owner reads its hook from, put in
// force from toml.
func ownerOf(t testing.TB, toml string) ownerConfig {
	t.Helper()
	launch := launcherOf(t, toml)
	return func() config.Config { return launch.cfg }
}
