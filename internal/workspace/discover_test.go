package workspace

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/parallel"
)

// addLitStore plants the marker Discover keys on — the store database directory
// that store.Open creates and OpenForRead stats — without standing up a real
// Dolt database. Discovery is defined by this path existing, so the fixture only
// needs the path, and the test stays fast and free of store internals.
// [LAW:behavior-not-structure]
func addLitStore(t *testing.T, repoDir string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(repoDir, ".git", "links", "dolt"), 0o755); err != nil {
		t.Fatalf("addLitStore(%q) error = %v", repoDir, err)
	}
}

// wantStore computes a repository's canonical StorageDir independently of
// Locate, so the assertion is a genuine oracle rather than the code
// checking itself.
func wantStore(t *testing.T, repoDir string) string {
	t.Helper()
	common, err := filepath.EvalSymlinks(filepath.Join(repoDir, ".git"))
	if err != nil {
		t.Fatalf("EvalSymlinks(%q/.git) error = %v", repoDir, err)
	}
	return filepath.Join(common, "links")
}

func mkdir(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatalf("MkdirAll(%q) error = %v", path, err)
	}
	return path
}

// TestDiscoverListsExactlyTheDistinctStores is the ticket criterion: a tree of
// known lit repos, plus non-lit directories, plus a multi-worktree repo, must
// yield exactly the distinct store locations — no misses, no duplicates, no
// non-lit directories.
func TestDiscoverListsExactlyTheDistinctStores(t *testing.T) {
	root := t.TempDir()

	repoA := mkdir(t, filepath.Join(root, "repoA"))
	run(t, repoA, "git", "init")
	addLitStore(t, repoA)

	repoB := mkdir(t, filepath.Join(root, "repoB"))
	run(t, repoB, "git", "init")
	addLitStore(t, repoB)

	// A multi-worktree lit repo: two working trees under the scanned root, one
	// shared store. Discovery must collapse them to a single location.
	wtMain := mkdir(t, filepath.Join(root, "wtMain"))
	run(t, wtMain, "git", "init")
	run(t, wtMain, "git", "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "--allow-empty", "-m", "init")
	addLitStore(t, wtMain)
	wtLinked := filepath.Join(root, "wtLinked")
	run(t, wtMain, "git", "worktree", "add", wtLinked)

	// A git repository that was never `lit init`ed — must be skipped.
	gitOnly := mkdir(t, filepath.Join(root, "gitOnly"))
	run(t, gitOnly, "git", "init")

	// A non-git directory (with a nested non-git subdir) — must be skipped.
	mkdir(t, filepath.Join(root, "plain", "nested"))

	found, err := Discover(testEnv(), []string{root}, parallel.Cores())
	locations := found.Locations
	if err != nil {
		t.Fatalf("Discover() error = %v", err)
	}

	got := make([]string, 0, len(locations))
	for _, loc := range locations {
		got = append(got, loc.StorageDir)
	}
	// Discover returns StorageDir-sorted; the wants are listed in that order.
	want := []string{wantStore(t, repoA), wantStore(t, repoB), wantStore(t, wtMain)}

	if len(got) != len(want) {
		t.Fatalf("Discover() returned %d stores, want %d\n got=%v\nwant=%v", len(got), len(want), got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("store[%d] = %q, want %q\n got=%v\nwant=%v", i, got[i], want[i], got, want)
		}
	}
}

// TestDiscoverReturnsNoStoresWhenNoneExist confirms a tree of only non-lit
// directories and lit-less git repos yields an empty result, not a false hit.
func TestDiscoverReturnsNoStoresWhenNoneExist(t *testing.T) {
	root := t.TempDir()
	gitOnly := mkdir(t, filepath.Join(root, "gitOnly"))
	run(t, gitOnly, "git", "init")
	mkdir(t, filepath.Join(root, "plain", "deeper"))

	found, err := Discover(testEnv(), []string{root}, parallel.Cores())
	locations := found.Locations
	if err != nil {
		t.Fatalf("Discover() error = %v", err)
	}
	if len(locations) != 0 {
		t.Fatalf("Discover() = %v, want no stores", locations)
	}
}

// TestDiscoverSurfacesBrokenGitInsteadOfEmptySuccess is the [LAW:no-silent-failure]
// guard: when git cannot run at all (here, an empty PATH), a directory that has a
// .git entry must not be silently skipped as "not a repo". Discovery must return
// a loud error rather than a false "no stores found" — the empty result that
// would send an operator down the wrong path.
func TestDiscoverSurfacesBrokenGitInsteadOfEmptySuccess(t *testing.T) {
	root := t.TempDir()
	repo := mkdir(t, filepath.Join(root, "repo"))
	run(t, repo, "git", "init")
	addLitStore(t, repo)

	// Emptying PATH makes exec.Command("git") fail to resolve the binary — an
	// *exec.Error, not an *exec.ExitError — the infrastructure failure class.
	t.Setenv("PATH", "")

	found, err := Discover(testEnv(), []string{root}, parallel.Cores())
	locations := found.Locations
	if err == nil {
		t.Fatalf("Discover() returned nil error with %d locations; want a surfaced git failure", len(locations))
	}
}

// TestDiscoverSkipsFileShapedStoreDatabase guards the openability contract: a
// regular file where the store database directory should be (a leftover from a
// failed operation) exists but is not openable, so it must not be reported as a
// store. [LAW:types-are-the-program]
func TestDiscoverSkipsFileShapedStoreDatabase(t *testing.T) {
	root := t.TempDir()
	repo := mkdir(t, filepath.Join(root, "repo"))
	run(t, repo, "git", "init")
	// Plant links/ but make dolt a regular file rather than the store directory.
	mkdir(t, filepath.Join(repo, ".git", "links"))
	if err := os.WriteFile(filepath.Join(repo, ".git", "links", "dolt"), []byte("not a store\n"), 0o644); err != nil {
		t.Fatalf("WriteFile(dolt file) error = %v", err)
	}

	found, err := Discover(testEnv(), []string{root}, parallel.Cores())
	locations := found.Locations
	if err != nil {
		t.Fatalf("Discover() error = %v", err)
	}
	if len(locations) != 0 {
		t.Fatalf("Discover() = %v, want no stores (dolt is a file, not a directory)", locations)
	}
}

// TestDiscoverMatchesResolveDerivation locks the discovery/resolve seam: the
// location Discover reports for a repo is byte-identical to the store Resolve
// opens there. If the two derivations ever drift, discovery would list a store
// the tracker doesn't actually use.
func TestDiscoverMatchesResolveDerivation(t *testing.T) {
	root := t.TempDir()
	repo := mkdir(t, filepath.Join(root, "repo"))
	run(t, repo, "git", "init")

	info, err := Resolve(testEnv(), repo)
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
	// Resolve created the store directory; a store database still has to exist for
	// discovery to count it, mirroring a real `lit init`.
	addLitStore(t, repo)

	found, err := Discover(testEnv(), []string{root}, parallel.Cores())
	locations := found.Locations
	if err != nil {
		t.Fatalf("Discover() error = %v", err)
	}
	if len(locations) != 1 {
		t.Fatalf("Discover() = %v, want exactly the one resolved store", locations)
	}
	if locations[0].StorageDir != info.StorageDir {
		t.Fatalf("Discover StorageDir = %q, Resolve StorageDir = %q", locations[0].StorageDir, info.StorageDir)
	}
	if locations[0].DatabasePath != info.DatabasePath {
		t.Fatalf("Discover DatabasePath = %q, Resolve DatabasePath = %q", locations[0].DatabasePath, info.DatabasePath)
	}
}

// unreadable makes dir unlistable for the rest of the test, and readable again
// at cleanup so t.TempDir can remove it.
func unreadable(t *testing.T, dir string) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root reads a directory whatever its mode")
	}
	if err := os.Chmod(dir, 0o000); err != nil {
		t.Fatalf("Chmod(%q) error = %v", dir, err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
}

// A store whose repository sits inside another repository's working tree
// belongs to that tree's contents, which the walk does not enter: the outer
// root reports the outer store alone, and naming the inner repository's
// directory as a root reports the inner one.
func TestDiscoverDoesNotLookInsideAWorkingTree(t *testing.T) {
	root := t.TempDir()
	outer := mkdir(t, filepath.Join(root, "outer"))
	run(t, outer, "git", "init")
	addLitStore(t, outer)
	inner := mkdir(t, filepath.Join(outer, "vendor", "inner"))
	run(t, inner, "git", "init")
	addLitStore(t, inner)

	for _, tc := range []struct {
		root string
		want string
	}{
		{root: root, want: wantStore(t, outer)},
		{root: inner, want: wantStore(t, inner)},
	} {
		found, err := Discover(testEnv(), []string{tc.root}, parallel.Cores())
		if err != nil {
			t.Fatalf("Discover(%q) error = %v", tc.root, err)
		}
		if len(found.Locations) != 1 || found.Locations[0].StorageDir != tc.want {
			t.Fatalf("Discover(%q) = %v, want the one store %q", tc.root, found.Locations, tc.want)
		}
	}
}

// The walk never reads a working tree's directories: one inside a working
// tree that cannot be listed fails nothing, while the same directory outside
// every working tree fails the scan.
func TestDiscoverNeverListsAWorkingTreesDirectories(t *testing.T) {
	root := t.TempDir()
	repo := mkdir(t, filepath.Join(root, "repo"))
	run(t, repo, "git", "init")
	addLitStore(t, repo)
	unreadable(t, mkdir(t, filepath.Join(repo, "node_modules")))

	found, err := Discover(testEnv(), []string{root}, parallel.Cores())
	if err != nil {
		t.Fatalf("Discover() error = %v, want the walk never to list a directory inside a working tree", err)
	}
	if len(found.Locations) != 1 {
		t.Fatalf("Discover() = %v, want the one store", found.Locations)
	}

	// unlisted sorts after repo, so the walk reaches the tree before it fails.
	unreadable(t, mkdir(t, filepath.Join(root, "unlisted")))
	found, err = Discover(testEnv(), []string{root}, parallel.Cores())
	if err == nil {
		t.Fatal("Discover() over an unlistable directory outside every working tree returned nil error")
	}
	// A failed scan still says what it visited: root, repo's root and
	// unlisted, and repo's one git query; it found no stores.
	if found.Directories != 3 || found.WorkingTrees != 1 || found.Locations != nil {
		t.Fatalf("failed Discover() visited %d directories and %d working trees and found %v, want 3, 1 and none",
			found.Directories, found.WorkingTrees, found.Locations)
	}
}

// Working trees are derived side by side, but the error a scan reports is the
// first in walk order: a tree's failed derivation before a later tree's, and
// before the directory the walk stopped at, on every run.
func TestDiscoverReportsTheFirstErrorInWalkOrder(t *testing.T) {
	root := t.TempDir()
	// Each of a and b is a repository whose store database cannot be stat'd,
	// a derivation error; z, last in walk order, is a directory the walk
	// cannot list.
	for _, name := range []string{"a", "b"} {
		repo := mkdir(t, filepath.Join(root, name))
		run(t, repo, "git", "init")
		unreadable(t, mkdir(t, filepath.Join(repo, ".git", "links")))
	}
	unreadable(t, mkdir(t, filepath.Join(root, "z")))
	want := filepath.Join(root, "a")

	for range 20 {
		_, err := Discover(testEnv(), []string{root}, parallel.Cores())
		if err == nil {
			t.Fatal("Discover() returned nil error over two broken stores and an unlistable directory")
		}
		if !strings.Contains(err.Error(), "stat store database") || !strings.Contains(err.Error(), want) {
			t.Fatalf("Discover() error = %v, want a's store database stat, the first in walk order", err)
		}
	}
}

// A Discovery says what the scan visited: every directory outside a working
// tree plus each working tree's root, and one git query per working tree,
// whether or not it holds a store.
func TestDiscoverCountsWhatItVisited(t *testing.T) {
	root := t.TempDir()
	withStore := mkdir(t, filepath.Join(root, "withStore"))
	run(t, withStore, "git", "init")
	addLitStore(t, withStore)
	mkdir(t, filepath.Join(withStore, "src", "deep"))
	gitOnly := mkdir(t, filepath.Join(root, "gitOnly"))
	run(t, gitOnly, "git", "init")
	mkdir(t, filepath.Join(root, "plain", "nested"))

	found, err := Discover(testEnv(), []string{root}, parallel.Cores())
	if err != nil {
		t.Fatalf("Discover() error = %v", err)
	}
	// root, gitOnly, plain, plain/nested, withStore.
	if found.Directories != 5 || found.WorkingTrees != 2 || len(found.Locations) != 1 {
		t.Fatalf("Discover() visited %d directories and %d working trees and found %d stores, want 5, 2 and 1",
			found.Directories, found.WorkingTrees, len(found.Locations))
	}
}
