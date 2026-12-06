package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/config"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/workspace/workspacetest"
)

// appliedFact reads the config a `lit config apply` put in force off its
// output: "applied:<digest>".
func appliedFact(t *testing.T, out string) string {
	t.Helper()
	fact := regexp.MustCompile(`applied:[0-9a-f]{64}`).FindString(out)
	if fact == "" {
		t.Fatalf("no applied config in %q", out)
	}
	return fact
}

// A clone whose init adopts a store from its remote runs on the apply that
// store carries, though the clone has no .lit/config.toml of its own: init
// reads what it adopted rather than take the defaults a store it created
// would hold.
func TestInitRunsOnTheApplyTheStoreItAdoptedCarries(t *testing.T) {
	t.Parallel()
	isolateEvents(t)
	base := t.TempDir()
	runGit(t, base, "init", "--bare", "remote.git")
	remote := filepath.Join(base, "remote.git")
	producer := filepath.Join(base, "alpha")
	runGit(t, base, "clone", remote, "alpha")
	if err := os.WriteFile(filepath.Join(producer, "readme.md"), []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, producer, "add", "-A")
	runGit(t, producer, "-c", "user.name=alpha", "-c", "user.email=a@a.co", "commit", "-m", "seed")
	runGit(t, producer, "push", "origin", "HEAD")
	runCLIInDir(t, producer, "init", "--skip-hooks")
	newEpicInDir(t, producer, "remote-epic")
	// The file is committed in alpha alone, never pushed through git: the
	// apply reaches the remote in the store.
	writeCheckoutProject(t, producer, "[ready]\nrequired_fields = [\"description\"]\n")
	fact := appliedFact(t, runCLIInDir(t, producer, "config", "status"))
	runCLIInDir(t, producer, "sync", "push", "--set-upstream")

	consumer := filepath.Join(base, "bravo")
	runGit(t, base, "clone", remote, "bravo")
	out := runCLIInDir(t, consumer, "init", "--skip-hooks")
	if !strings.Contains(out, "Pulled existing backlog") || !strings.Contains(out, "config: a project config is in force and this checkout has no .lit/config.toml") {
		t.Fatalf("bravo's init = %q; want the adopted backlog and its apply in force over no file", out)
	}
	if ev := lastEvent(t); ev.Facts["config.project"] != fact {
		t.Fatalf("bravo's init recorded config %v; want the adopted store's %s", ev.Facts["config.project"], fact)
	}
}

// The store a fresh init creates is not opened to write until a command
// needs it, and the readers that never migrate answer for it as it stands:
// nothing was applied to it, so they run on the defaults.
func TestTheReadersThatDoNotMigrateRunOnTheStoreAFreshInitLeft(t *testing.T) {
	t.Parallel()
	isolateEvents(t)
	repo := newInitTestRepo(t)
	stdout, stderr, err := runCLIInDirSplit(t, repo, "quickstart")
	if err != nil || stderr != "" {
		t.Fatalf("quickstart after a fresh init: err = %v, stderr = %q, stdout = %q; want it to run cleanly", err, stderr, stdout)
	}
	if ev := lastEvent(t); ev.Facts["config.project"] != (model.ConfigDefaults{}).Fact() {
		t.Fatalf("quickstart recorded config %v; want the defaults", ev.Facts["config.project"])
	}
	if out, err := runCLIInDirAllowError(t, repo, "snapshots", "new"); err != nil {
		t.Fatalf("snapshots new after a fresh init: %v\n%s", err, out)
	}
}

// One clone applies, both sync, and both run on the applied config, whatever
// each one's working file says: the other clone never pulled the file through
// git, and a working file it edits changes nothing until it is applied.
func TestTwoClonesRunOnTheOneAppliedConfig(t *testing.T) {
	t.Parallel()
	r, _ := newSharedCheckouts(t)
	isolateEvents(t)
	const committed = "[ready]\nrequired_fields = [\"description\"]\n"
	// The control: on the defaults, bravo's queue serves a ticket that has
	// no description.
	if next, _ := runCLIInDirAllowError(t, r.bravo, "next"); !strings.Contains(next, "shared-ticket") && !strings.Contains(next, "filler") {
		t.Fatalf("bravo's next on the defaults = %q; want it to serve a ticket with no description", next)
	}
	writeCheckoutProject(t, r.alpha, committed)
	fact := appliedFact(t, runCLIInDir(t, r.alpha, "config", "status"))
	runCLIInDir(t, r.alpha, "sync", "push")

	runCLIInDir(t, r.bravo, "sync", "pull")
	if ev := lastEvent(t); ev.Facts["config.project"] != fact || ev.Facts["config.before"] == fact || ev.Facts["config.after"] != fact {
		t.Fatalf("bravo's pull recorded config %v (before %v, after %v); want it to land %s", ev.Facts["config.project"], ev.Facts["config.before"], ev.Facts["config.after"], fact)
	}
	// bravo now decides on alpha's config: a ticket with no description is
	// not ready.
	if next, _ := runCLIInDirAllowError(t, r.bravo, "next"); strings.Contains(next, "shared-ticket") || strings.Contains(next, "filler") {
		t.Fatalf("bravo's next under the applied config = %q; want no ticket missing its description served", next)
	}
	status := runCLIInDir(t, r.bravo, "config", "status")
	if !strings.Contains(status, "in force: "+fact) || !strings.Contains(status, ".lit/config.toml does not exist") {
		t.Fatalf("bravo's status = %q; want alpha's apply in force and no file of its own", status)
	}
	if backlog := runCLIInDir(t, r.bravo, "backlog"); !strings.Contains(backlog, "config: a project config is in force and this checkout has no .lit/config.toml") {
		t.Fatalf("bravo's backlog = %q; want its one config line", backlog)
	}
	if ev := lastEvent(t); ev.Facts["config.project"] != fact {
		t.Fatalf("bravo's backlog ran on %v; want %s", ev.Facts["config.project"], fact)
	}
	// Read from outside its repo, the store still runs on its own config.
	runCLIInDir(t, t.TempDir(), "ls", "--at", workspacetest.Resolved(t, runEnv(t), r.bravo).StorageDir)
	if ev := lastEvent(t); ev.Facts["config.project"] != fact {
		t.Fatalf("ls --at ran on %v; want bravo's store's %s", ev.Facts["config.project"], fact)
	}
	runCLIInDir(t, t.TempDir(), "stores", "--counts", r.bravo)
	configs := lastEvent(t).Occurrences["stores.configs"]
	if len(configs) != 1 || configs[0].(map[string]any)["stores.config"] != fact {
		t.Fatalf("stores --counts recorded %v; want bravo's store counted on %s", configs, fact)
	}

	// An edit bravo has not applied changes nothing.
	if err := os.MkdirAll(filepath.Join(r.bravo, ".lit"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.bravo, ".lit", "config.toml"), []byte("[ready]\nrequired_fields = []\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	status = runCLIInDir(t, r.bravo, "config", "status")
	if !strings.Contains(status, "in force: "+fact) || !strings.Contains(status, "is not committed") {
		t.Fatalf("bravo's status after an edit = %q; want alpha's apply still in force and the edit not committed", status)
	}
}

// Two clones that each apply before they sync keep both applies, and both
// run on the newer.
func TestConcurrentAppliesKeepBothAndRunOnTheNewer(t *testing.T) {
	t.Parallel()
	r, _ := newSharedCheckouts(t)
	isolateEvents(t)
	writeCheckoutProject(t, r.alpha, "[sync]\nreceive = false\n")
	runCLIInDir(t, r.alpha, "sync", "push")
	writeCheckoutProject(t, r.bravo, "[quickstart]\nsoil_mode = true\n")
	newer := appliedFact(t, runCLIInDir(t, r.bravo, "config", "status"))

	runCLIInDir(t, r.bravo, "sync", "pull")
	runCLIInDir(t, r.bravo, "sync", "push")
	runCLIInDir(t, r.alpha, "sync", "pull")
	for _, clone := range []string{r.alpha, r.bravo} {
		if status := runCLIInDir(t, clone, "config", "status"); !strings.Contains(status, "in force: "+newer) {
			t.Fatalf("%s's status = %q; want the newer apply, %s, in force", filepath.Base(clone), status, newer)
		}
		var export model.Export
		if err := json.Unmarshal([]byte(runCLIInDir(t, clone, "export")), &export); err != nil {
			t.Fatalf("decode %s's export: %v", filepath.Base(clone), err)
		}
		if len(export.ConfigApplies) != 2 {
			t.Fatalf("%s holds %d applies, want both", filepath.Base(clone), len(export.ConfigApplies))
		}
	}
}

// A receive that lands another clone's apply runs what follows on it: the
// config in force after the landing is the one it landed.
func TestAReceiveRunsOnTheApplyItLanded(t *testing.T) {
	t.Parallel()
	r, _ := newSharedCheckouts(t)
	isolateEvents(t)
	writeCheckoutProject(t, r.alpha, "[sync]\ncadence = \"on-push\"\n")
	fact := appliedFact(t, runCLIInDir(t, r.alpha, "config", "status"))
	runCLIInDir(t, r.alpha, "sync", "push")

	runWorkerInDir(t, r.bravo, backgroundReceiveSubcommand)
	outcomes := lastEvent(t).Occurrences["receive.outcomes"]
	if len(outcomes) != 1 {
		t.Fatalf("receive.outcomes = %v; want one receive", outcomes)
	}
	outcome, _ := outcomes[0].(map[string]any)
	if outcome["receive.config_before"] != "defaults" || outcome["receive.config_after"] != fact {
		t.Fatalf("the receive ran on %v then %v; want defaults, then the landed %s", outcome["receive.config_before"], outcome["receive.config_after"], fact)
	}
}

// `lit config apply` refuses a file that is missing, not committed, changed
// since HEAD, or one this lit cannot run on, naming every fault and putting
// nothing in force; applying the file in force changes nothing.
func TestConfigApplyRefusesWhatItCannotPutInForce(t *testing.T) {
	t.Parallel()
	r, _ := newSharedCheckouts(t)
	dir := r.alpha
	path := filepath.Join(dir, ".lit", "config.toml")
	refused := func(want ...string) {
		t.Helper()
		out, err := runCLIInDirAllowError(t, dir, "config", "apply")
		if err == nil {
			t.Fatalf("config apply = %q; want it refused naming %q", out, want)
		}
		for _, fault := range want {
			if !strings.Contains(err.Error()+out, fault) {
				t.Errorf("config apply refused with %v; want it to name %q", err, fault)
			}
		}
		if status := runCLIInDir(t, dir, "config", "status"); !strings.Contains(status, "in force: the built-in defaults") {
			t.Fatalf("a refused apply left %q; want the defaults in force", status)
		}
	}
	refused("does not exist")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("[sync]\ncadence = \"hourly\"\nfuture = 1\n[snapshot]\nretention_budget = 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	refused("is not committed")
	runGit(t, dir, "add", "--", config.ProjectPath)
	runGit(t, dir, "commit", "--quiet", "-m", "a faulty config")
	refused("snapshot.retention_budget", "sync.cadence", `"sync.future"`)
	if err := os.WriteFile(path, []byte("[sync]\ncadence = \"on-push\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	refused("has changes since HEAD", "sync.cadence")

	runGit(t, dir, "commit", "--quiet", "-am", "a good config")
	fact := appliedFact(t, runCLIInDir(t, dir, "config", "apply"))
	if again := runCLIInDir(t, dir, "config", "apply"); !strings.Contains(again, "already in force ("+fact+"); nothing changed") {
		t.Fatalf("applying the file in force = %q; want nothing changed", again)
	}
	if status := runCLIInDir(t, dir, "config", "status"); !strings.Contains(status, "matches HEAD") || !strings.Contains(status, "and the config in force agree") {
		t.Fatalf("status = %q; want the file matching HEAD and the config in force", status)
	}
}

// `lit init` on a store with nothing applied puts the committed file in
// force, makes the workspace on the defaults when the file is refused, naming
// every fault, and needs no file at all.
func TestInitPutsTheCommittedFileInForce(t *testing.T) {
	t.Parallel()
	maskGlobalConfig(t)
	for _, tc := range []struct {
		name, content string
		inForce       string
		report        string
	}{
		{"no file", "", "in force: the built-in defaults", ""},
		{"a committed file", "[sync]\nreceive = false\n", "in force: applied:", "config: .lit/config.toml is in force (applied:"},
		{"a refused file", "[sync]\ncadence = \"hourly\"\n", "in force: the built-in defaults", "config: .lit/config.toml was not put in force: config: sync.cadence"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			runGit(t, dir, "init", "--quiet")
			if tc.content != "" {
				if err := os.MkdirAll(filepath.Join(dir, ".lit"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, ".lit", "config.toml"), []byte(tc.content), 0o644); err != nil {
					t.Fatal(err)
				}
				runGit(t, dir, "add", "--", config.ProjectPath)
				runGit(t, dir, "-c", "user.name=lit-test", "-c", "user.email=lit-test@example.invalid", "commit", "--quiet", "-m", "project config")
			}
			out := runCLIInDir(t, dir, "init", "--skip-hooks")
			if !strings.Contains(out, "Initialized lit workspace") || !strings.Contains(out, tc.report) {
				t.Fatalf("init = %q; want the workspace made, reporting %q", out, tc.report)
			}
			if status := runCLIInDir(t, dir, "config", "status"); !strings.Contains(status, tc.inForce) {
				t.Fatalf("status after init = %q; want %q", status, tc.inForce)
			}
		})
	}
}
