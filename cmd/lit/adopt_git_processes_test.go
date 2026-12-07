//go:build !windows

package main

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/workspace/workspacetest"
)

// Adopting a git remote, a store's first pull of it, starts the same git
// processes, subcommand for subcommand, whether the remote holds a few table
// files or many: only the processes that carry a blob's bytes grow with the
// remote's object count. The adopt clones, reading every table file whole,
// which is where a git blobstore that asks git for each object's size in its
// own process (`cat-file -s`) shows it; the same per-object asking on the
// parts of chunked objects is what slowed a pull of a large remote, whose
// 50 MiB parts are beyond a test. The Dolt fork's Patch 21 (FORKS.md) takes
// sizes from the one tree listing instead.
//
// The deeper remote must also start more processes carrying blob bytes: that
// is the proof that the extra objects passed through the shim in the adopt
// being measured. [LAW:verifiable-goals]
//
// One producer feeds both depths: a consumer adopts the remote after one
// push, the producer pushes again, and a second consumer adopts it after two,
// so the test pays for one remote and two pushes.
func TestAdoptingAGitRemoteStartsGitProcessesThatDoNotGrowWithItsObjectCount(t *testing.T) {
	t.Parallel()
	rig := newAdoptRig(t)
	shallow := rig.adoptGitProcesses(t, rig.push(t, "first-pushed-ticket"))
	deep := rig.adoptGitProcesses(t, rig.push(t, "second-pushed-ticket"))
	if deep.blobBytes <= shallow.blobBytes {
		t.Fatalf("adopting the deeper remote started %d git processes carrying blob bytes, the shallower %d; want more for the deeper remote, whose extra objects pass through the shim", deep.blobBytes, shallow.blobBytes)
	}
	if !maps.Equal(shallow.besides, deep.besides) {
		t.Fatalf("git processes an adopt started, besides the ones carrying blob bytes, by subcommand:\n  shallower remote: %v\n  deeper remote: %v", shallow.besides, deep.besides)
	}
	t.Logf("an adopt started %d and %d git processes carrying blob bytes, and besides them, by subcommand: %v", shallow.blobBytes, deep.blobBytes, deep.besides)
}

// gitProcesses counts the git processes a run started: the ones carrying a
// blob's bytes, one per blob, and every other one by subcommand.
type gitProcesses struct {
	blobBytes int
	besides   map[string]int
}

// adoptRig is a git remote, seeded and lit-initialized by a producer, that
// consumers adopt.
type adoptRig struct {
	self, xdgConfigHome    string
	remote, producer, epic string
}

func newAdoptRig(t *testing.T) *adoptRig {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable() = %v", err)
	}
	base := t.TempDir()
	rig := &adoptRig{self: self, xdgConfigHome: filepath.Join(base, "xdg-config")}
	if err := os.Mkdir(rig.xdgConfigHome, 0o755); err != nil {
		t.Fatalf("mkdir xdg config home: %v", err)
	}
	rig.remote, rig.producer = seededRemote(t, base)
	joinDetachedWorkers(t, rig.producer)
	rig.lit(t, rig.producer, rig.quiet(), "init", "--skip-hooks")
	rig.epic = newEpicViaLit(t, rig.producer, self, rig.quiet(), "shared-epic")
	return rig
}

func (r *adoptRig) quiet() map[string]string { return isolatedEnv(r.xdgConfigHome, "1") }

// lit runs lit in dir, which has its worker join registered already, and
// fails t when the run fails.
func (r *adoptRig) lit(t *testing.T, dir string, env map[string]string, args ...string) string {
	t.Helper()
	out, err := execLit(dir, r.self, env, args...)
	if err != nil {
		t.Fatalf("lit %s in %s: %v\n%s", strings.Join(args, " "), dir, err, out)
	}
	return out
}

// push has the producer file a ticket titled |title| and push it, adding
// table files to the remote, and returns the title for an adopt to find.
func (r *adoptRig) push(t *testing.T, title string) string {
	t.Helper()
	r.lit(t, r.producer, r.quiet(), "new", "--title", title, "--topic", "demo", "--type", "task", "--parent", r.epic)
	r.lit(t, r.producer, r.quiet(), "sync", "push", "--set-upstream")
	return title
}

// adoptGitProcesses has a new consumer adopt the remote as it stands, checks
// that the adopt carried the ticket titled |pushed|, and counts the git
// processes the adopt started.
func (r *adoptRig) adoptGitProcesses(t *testing.T, pushed string) gitProcesses {
	t.Helper()
	spawnLog, shimmedPath := newGitSpawnLog(t, t.TempDir())
	adopting := r.quiet()
	adopting["PATH"] = shimmedPath
	consumer := gitClone(t, t.TempDir(), r.remote, "consumer")
	joinDetachedWorkers(t, consumer)
	r.lit(t, consumer, adopting, "init", "--skip-hooks")
	// A worker the adopt detached runs git through the same shim; the log is
	// complete only once every one of them has ended.
	if err := workersJoined(t, workspacetest.Resolved(t, testEnv(), consumer).StorageDir); err != nil {
		t.Fatalf("the adopt's detached workers did not end: %v", err)
	}
	spawns := spawnLog.spawns(t)

	if backlog := r.lit(t, consumer, r.quiet(), "backlog"); !strings.Contains(backlog, pushed) {
		t.Fatalf("the consumer's backlog after the adopt lacks %q, so it adopted no remote history:\n%s", pushed, backlog)
	}
	if len(spawns) == 0 {
		t.Fatal("the adopt started no git through the shim ahead of its PATH")
	}
	counted := gitProcesses{besides: map[string]int{}}
	for _, spawn := range spawns {
		sub, args := gitSubcommand(t, spawn)
		switch {
		case carriesBlobBytes(sub, args):
			counted.blobBytes++
		default:
			counted.besides[sub]++
		}
	}
	return counted
}

// gitSubcommand splits a logged git into its subcommand and the subcommand's
// arguments. Before the subcommand a git may carry config for that one run
// (`-c name=value` pairs, as the fork's git blobstore turns off automatic
// maintenance on its fetch), then only a repository scope:
// `--git-dir D`, as lit's mirrors (internal/store/remotecache.go) and the
// fork's git remote factory name the repository they work in, then
// `--work-tree D` when lit's workspace asks a repository-wide question
// (internal/workspace/repository.go), or `--work-tree R` with D the git
// directory R/.git when it asks about the checkout at R's own files
// (internal/workspace/work_tree.go). Any other leading option names a
// starter this count does not know, and fails it.
func gitSubcommand(t *testing.T, spawn gitSpawn) (string, []string) {
	t.Helper()
	args := spawn.args
	for len(args) >= 2 && args[0] == "-c" {
		args = args[2:]
	}
	if len(args) >= 2 && args[0] == "--git-dir" {
		gitDir := args[1]
		args = args[2:]
		if len(args) >= 2 && args[0] == "--work-tree" && (args[1] == gitDir || filepath.Join(args[1], ".git") == gitDir) {
			args = args[2:]
		}
	}
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		t.Fatalf("logged git %q: no subcommand after gitcmd's prefix and the workspace's repository scope", spawn.args)
	}
	return args[0], args[1:]
}

// carriesBlobBytes reports whether a git call moves one blob's bytes: `git
// cat-file blob <object>` reads one, and `git hash-object -w` writes one. The
// git blobstore starts each once per blob it reads or writes.
func carriesBlobBytes(sub string, args []string) bool {
	switch sub {
	case "cat-file":
		return slices.Equal(args[:min(1, len(args))], []string{"blob"})
	case "hash-object":
		return slices.Contains(args, "-w")
	default:
		return false
	}
}
