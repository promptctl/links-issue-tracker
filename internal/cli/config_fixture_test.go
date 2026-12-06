package cli

import (
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/model"
)

// launcherOf is the config a command's store held in force as it closed,
// put in force from toml, as a test hands it to the steps after the close:
// the defaults when toml is empty. It is read the way a store's config in
// force is read (configOf). [LAW:one-source-of-truth] every test in this
// package that hands a config to those steps builds it here.
func launcherOf(t testing.TB, toml string) configRead {
	t.Helper()
	var held model.ConfigInForce = model.ConfigDefaults{}
	if toml != "" {
		held = model.ConfigApplied{Apply: model.ConfigApply{ID: "cfg-test", Content: toml}}
	}
	read := configOf(runEnv(t), held)
	if _, err := read.run(); err != nil {
		t.Fatalf("load the config %q: %v", toml, err)
	}
	return read
}

// ownerOf is the config a page of the owner reads its hook from, put in
// force from toml.
func ownerOf(t testing.TB, toml string) ownerConfig {
	t.Helper()
	return ownerOn(launcherOf(t, toml))
}
