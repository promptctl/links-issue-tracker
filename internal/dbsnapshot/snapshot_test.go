package dbsnapshot

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestTake_RejectsMissingSource(t *testing.T) {
	t.Parallel()
	db := filepath.Join(t.TempDir(), "nonexistent")
	_, err := Take(context.Background(), os.Stderr, db, "", listEveryCopy)
	if err == nil {
		t.Fatalf("Take against missing source should error")
	}
	if _, err := os.Stat(DirFor(db)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a refused Take must leave no snapshots directory behind, stat err=%v", err)
	}
}

// The location is the on-disk contract every released lit binary reads
// snapshots from, so the expectations are literals, not DirFor's own output.
func TestDirFor_IsTheDatabaseSiblingNamedSnapshots(t *testing.T) {
	t.Parallel()
	want := filepath.FromSlash("/w/.links/snapshots")
	for _, db := range []string{"/w/.links/dolt", "/w/.links/dolt/", "/w/.links/./dolt"} {
		if got := DirFor(filepath.FromSlash(db)); got != want {
			t.Errorf("DirFor(%q) = %q, want %q", db, got, want)
		}
	}
}

func TestTakeAndList_NewestFirst(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	src := filepath.Join(root, "src")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, err := Take(context.Background(), os.Stderr, src, "", listEveryCopy); err != nil {
			t.Fatalf("Take %d: %v", i, err)
		}
	}
	list, err := List(src)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 {
		t.Fatalf("List len=%d, want 3", len(list))
	}
	if list[0].Created.Before(list[1].Created) || list[1].Created.Before(list[2].Created) {
		t.Fatalf("not newest-first: %v, %v, %v", list[0].Created, list[1].Created, list[2].Created)
	}
}

func TestList_IgnoresUnrecognizedNames(t *testing.T) {
	t.Parallel()
	db := filepath.Join(t.TempDir(), "db")
	snapshotsDir := DirFor(db)
	// Names that don't start with <digits>: leftover from prior snapshot designs.
	for _, junk := range []string{"snap-old-junk", "backup_2024", "README.txt"} {
		path := filepath.Join(snapshotsDir, junk)
		if strings.HasSuffix(junk, ".txt") {
			if err := os.WriteFile(path, []byte("note"), 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	list, err := List(db)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 0 {
		t.Fatalf("want 0 recognized snapshots, got %d", len(list))
	}
}

func TestList_RefusesFileAtSnapshotsDir(t *testing.T) {
	t.Parallel()
	db := filepath.Join(t.TempDir(), "db")
	snapshotsDir := DirFor(db)
	if err := os.MkdirAll(filepath.Dir(snapshotsDir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(snapshotsDir, []byte("not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}
	list, err := List(db)
	if !errors.Is(err, syscall.ENOTDIR) {
		t.Fatalf("List with a file at the snapshots dir = %d snapshots, %v; want ENOTDIR", len(list), err)
	}
}

func TestList_IgnoresTmpAndReserveDirectories(t *testing.T) {
	t.Parallel()
	db := filepath.Join(t.TempDir(), "db")
	snapshotsDir := DirFor(db)
	// Crash-leftovers: a .tmp from a mid-clone crash, and a .reserve sentinel
	// from a crash between reservation and clone start.
	for _, leaf := range []string{"1700000000000000000.tmp", "1700000000000000000.reserve"} {
		if err := os.MkdirAll(filepath.Join(snapshotsDir, leaf), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	list, err := List(db)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 0 {
		t.Fatalf("want 0 snapshots (only crash-leftovers), got %d", len(list))
	}
}

func TestRestore_RoundTrip(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	src := filepath.Join(root, "db")
	if err := os.MkdirAll(filepath.Join(src, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "top.txt"), []byte("top"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "sub", "deep.txt"), []byte("deep"), 0o644); err != nil {
		t.Fatal(err)
	}
	snap, err := Take(context.Background(), os.Stderr, src, "", listEveryCopy)
	if err != nil {
		t.Fatal(err)
	}
	// Mutate the source after snapshot: delete a subtree, rewrite a file.
	if err := os.RemoveAll(filepath.Join(src, "sub")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "top.txt"), []byte("MUTATED"), 0o644); err != nil {
		t.Fatal(err)
	}
	rotated, err := Restore(src, snap.Name)
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if rotated == "" {
		t.Fatal("rotated path should be non-empty when src existed")
	}
	if got, err := os.ReadFile(filepath.Join(src, "top.txt")); err != nil || string(got) != "top" {
		t.Fatalf("top.txt after restore: %q err=%v", got, err)
	}
	if got, err := os.ReadFile(filepath.Join(src, "sub", "deep.txt")); err != nil || string(got) != "deep" {
		t.Fatalf("sub/deep.txt after restore: %q err=%v", got, err)
	}
	if got, err := os.ReadFile(filepath.Join(rotated, "top.txt")); err != nil || string(got) != "MUTATED" {
		t.Fatalf("rotated top.txt: %q err=%v", got, err)
	}
}

func TestRestore_TrailingSeparatorRotatesToSibling(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	src := filepath.Join(root, "db")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	snap, err := Take(context.Background(), os.Stderr, src, "", listEveryCopy)
	if err != nil {
		t.Fatal(err)
	}
	rotated, err := Restore(src+string(filepath.Separator), snap.Name)
	if err != nil {
		t.Fatalf("Restore with a trailing separator: %v", err)
	}
	if filepath.Dir(rotated) != root || !strings.HasPrefix(filepath.Base(rotated), "db.pre-restore-") {
		t.Fatalf("rotated path %q must be a db.pre-restore-* sibling in %q", rotated, root)
	}
}

func TestRestore_SurvivesMissingDatabaseDir(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	src := filepath.Join(root, "db")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	snap, err := Take(context.Background(), os.Stderr, src, "", listEveryCopy)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(src); err != nil {
		t.Fatal(err)
	}
	rotated, err := Restore(src, snap.Name)
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if rotated != "" {
		t.Fatalf("rotated should be empty when src absent, got %q", rotated)
	}
	if got, err := os.ReadFile(filepath.Join(src, "a.txt")); err != nil || string(got) != "a" {
		t.Fatalf("restored content: %q err=%v", got, err)
	}
}

func TestRestore_RejectsUnsafeNames(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	src := filepath.Join(root, "db")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	// Pre-create an irrelevant sibling so a successful traversal would
	// have something to hit; the assertion is that Restore refuses to look.
	sibling := filepath.Join(root, "sibling")
	if err := os.MkdirAll(sibling, 0o755); err != nil {
		t.Fatal(err)
	}
	cases := []string{
		"",
		".",
		"..",
		"../sibling",
		"sub/dir",
		"/etc/passwd",
		"1700000000-../etc",             // parseName head digits, but contains separator
		"snap-1700000000-abc",           // legacy naming scheme
		"1700000000000000000.tmp",       // crash-leftover form
		"1700000000000000000-label.tmp", // labeled crash-leftover: digit head parses, suffix must still refuse
		"trailing/",
	}
	for _, name := range cases {
		_, err := Restore(src, name)
		if err == nil {
			t.Fatalf("Restore(%q) accepted unsafe name", name)
		}
	}
}

func TestRestore_RejectsSymlinkAtSnapshotPath(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	src := filepath.Join(root, "db")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	snapshotsDir := DirFor(src)
	if err := os.MkdirAll(snapshotsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Plant a directory outside the snapshots tree (the "attacker target") and
	// a symlink inside snapshotsDir with a canonical-looking name pointing at it.
	target := filepath.Join(root, "target")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	symlinkName := "1700000000000000000"
	if err := os.Symlink(target, filepath.Join(snapshotsDir, symlinkName)); err != nil {
		t.Fatal(err)
	}
	_, err := Restore(src, symlinkName)
	if err == nil {
		t.Fatal("Restore should refuse a symlink at the snapshot path")
	}
	// Database dir should still exist at src (no rotation should have happened).
	if _, err := os.Stat(src); err != nil {
		t.Fatalf("database dir went missing after rejected restore: %v", err)
	}
	// Symlink should still be at snapshotsDir (Restore must not have moved it).
	if _, err := os.Lstat(filepath.Join(snapshotsDir, symlinkName)); err != nil {
		t.Fatalf("symlink should still be present, got %v", err)
	}
}

func TestRestore_MissingSnapshotReturnsSentinel(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	src := filepath.Join(root, "db")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := Restore(src, "1700000000000000000")
	if !errors.Is(err, ErrSnapshotMissing) {
		t.Fatalf("want ErrSnapshotMissing, got %v", err)
	}
}

func TestPrune_KeepsExactlyN(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	src := filepath.Join(root, "src")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "x"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	snapshotsDir := DirFor(src)
	for i := 0; i < 7; i++ {
		if _, err := Take(context.Background(), os.Stderr, src, "", listEveryCopy); err != nil {
			t.Fatal(err)
		}
	}
	if err := Prune(src, 3); err != nil {
		t.Fatal(err)
	}
	list, err := List(src)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 {
		t.Fatalf("len=%d after prune, want 3", len(list))
	}
	entries, _ := os.ReadDir(snapshotsDir)
	dirCount := 0
	for _, e := range entries {
		if e.IsDir() && !strings.HasSuffix(e.Name(), ".tmp") {
			dirCount++
		}
	}
	if dirCount != 3 {
		t.Fatalf("on-disk dir count=%d after prune, want 3", dirCount)
	}
}

func TestPrune_RejectsNonPositive(t *testing.T) {
	t.Parallel()
	db := filepath.Join(t.TempDir(), "db")
	if err := Prune(db, 0); err == nil {
		t.Fatal("want error for keep=0")
	}
	if err := Prune(db, -1); err == nil {
		t.Fatal("want error for keep=-1")
	}
}

func TestPrune_EmptyDirIsNoop(t *testing.T) {
	t.Parallel()
	db := filepath.Join(t.TempDir(), "db")
	if err := os.MkdirAll(DirFor(db), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Prune(db, 5); err != nil {
		t.Fatalf("Prune on empty dir: %v", err)
	}
}

// TestPruneMatching_KindAwareRetention pins the kind-aware retention
// contract: PruneMatching evicts only snapshots that satisfy the match
// predicate, and only when the *matching* count exceeds keep. Snapshots
// failing the predicate are left untouched regardless of age. This is the
// guarantee the migrate() / `lit snapshots new` two-producer arrangement
// depends on.
func TestPruneMatching_KindAwareRetention(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	src := filepath.Join(root, "src")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "x"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Six matching snapshots (label="kind-a") and five non-matching
	// (label="kind-b"). With keep=2 against an "a" matcher, only "a"
	// snapshots should be pruned, leaving 2 of them; every "b" must remain.
	for i := 0; i < 6; i++ {
		if _, err := Take(context.Background(), os.Stderr, src, "kind-a", listEveryCopy); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 5; i++ {
		if _, err := Take(context.Background(), os.Stderr, src, "kind-b", listEveryCopy); err != nil {
			t.Fatal(err)
		}
	}
	match := func(name string) bool { return strings.Contains(name, "-kind-a") }
	if err := PruneMatching(src, 2, match); err != nil {
		t.Fatal(err)
	}

	list, err := List(src)
	if err != nil {
		t.Fatal(err)
	}
	var a, b int
	for _, s := range list {
		if match(s.Name) {
			a++
		} else {
			b++
		}
	}
	if a != 2 {
		t.Errorf("matching snapshots after prune = %d, want 2", a)
	}
	if b != 5 {
		t.Errorf("non-matching snapshots after prune = %d, want 5 (must not be touched)", b)
	}
}

// TestPruneMatching_NilMatchPrunesAll pins backwards-compatible Prune
// semantics: PruneMatching(..., nil) treats every snapshot as matching, so
// it is equivalent to Prune. Prune itself is defined as a thin wrapper.
func TestPruneMatching_NilMatchPrunesAll(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	src := filepath.Join(root, "src")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "x"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		if _, err := Take(context.Background(), os.Stderr, src, "", listEveryCopy); err != nil {
			t.Fatal(err)
		}
	}
	if err := PruneMatching(src, 2, nil); err != nil {
		t.Fatal(err)
	}
	list, err := List(src)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("len=%d after nil-match prune, want 2", len(list))
	}
}

func TestTake_LabelAppearsInName(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	src := filepath.Join(root, "src")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	snap, err := Take(context.Background(), os.Stderr, src, "pre-migration #5 / foo!", listEveryCopy)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(snap.Name, "-") {
		t.Fatalf("expected sanitized label suffix in name: %s", snap.Name)
	}
	if _, err := os.Stat(snap.Path); err != nil {
		t.Fatalf("stat snapshot path: %v", err)
	}
}

func TestCloneTree_PreservesContentAndStructure(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	src := filepath.Join(root, "src")
	dst := filepath.Join(root, "dst")
	if err := os.MkdirAll(filepath.Join(src, "nested", "deeper"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a"), []byte("alpha"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "nested", "b"), []byte("beta"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "nested", "deeper", "c"), []byte("gamma"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := cloneTree(context.Background(), src, dst, cloneOmits); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		path string
		want string
	}{
		{filepath.Join(dst, "a"), "alpha"},
		{filepath.Join(dst, "nested", "b"), "beta"},
		{filepath.Join(dst, "nested", "deeper", "c"), "gamma"},
	}
	for _, tc := range cases {
		got, err := os.ReadFile(tc.path)
		if err != nil {
			t.Fatalf("read %s: %v", tc.path, err)
		}
		if string(got) != tc.want {
			t.Fatalf("%s: %q, want %q", tc.path, got, tc.want)
		}
	}
}

func TestTake_HandlesRapidConsecutive(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	src := filepath.Join(root, "src")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for i := 0; i < 50; i++ {
		s, err := Take(context.Background(), os.Stderr, src, "", listEveryCopy)
		if err != nil {
			t.Fatalf("Take %d: %v", i, err)
		}
		if seen[s.Name] {
			t.Fatalf("duplicate name at iteration %d: %s", i, s.Name)
		}
		seen[s.Name] = true
	}
	list, err := List(src)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 50 {
		t.Fatalf("List len=%d, want 50", len(list))
	}
}

func TestTake_ConcurrentNoCollisions(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	src := filepath.Join(root, "src")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	const N = 20
	results := make(chan Snapshot, N)
	errs := make(chan error, N)
	var wg sync.WaitGroup
	for i := 0; i < N; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s, err := Take(context.Background(), os.Stderr, src, "", listEveryCopy)
			if err != nil {
				errs <- err
				return
			}
			results <- s.Snapshot
		}()
	}
	wg.Wait()
	close(results)
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent Take: %v", err)
	}
	seen := map[string]bool{}
	for s := range results {
		if seen[s.Name] {
			t.Fatalf("duplicate name across concurrent Takes: %s", s.Name)
		}
		seen[s.Name] = true
	}
	if len(seen) != N {
		t.Fatalf("got %d distinct snapshots, want %d", len(seen), N)
	}
	list, err := List(src)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != N {
		t.Fatalf("List len = %d, want %d", len(list), N)
	}
}

func TestReserveSnapshotPaths_RetriesPastExistingCandidate(t *testing.T) {
	t.Parallel()
	snapshotsDir := t.TempDir()
	// Pre-create the directory at the lowest plausible candidate so the next
	// Take must increment; the assertion is that reservation finds a free name
	// rather than blowing up on collision.
	first, err := reserveSnapshotPaths(snapshotsDir, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(first.finalPath, 0o755); err != nil {
		t.Fatal(err)
	}
	second, err := reserveSnapshotPaths(snapshotsDir, "")
	if err != nil {
		t.Fatal(err)
	}
	if second.finalPath == first.finalPath {
		t.Fatalf("reservation returned colliding path: %s", second.finalPath)
	}
}

func TestPlainFileCopy_PreservesPerms(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	src := filepath.Join(root, "a")
	if err := os.WriteFile(src, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	// 0o666 is what a umask of 022 strips to 0o644 when the copy is created,
	// so only a copy that sets its mode outright reads back as the source's.
	if err := os.Chmod(src, 0o666); err != nil {
		t.Fatal(err)
	}
	srcInfo, err := os.Stat(src)
	if err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(root, "b")
	if err := plainFileCopy(context.Background(), src, dst); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(dst)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != srcInfo.Mode().Perm() {
		t.Fatalf("perm: %v, want the source's %v", info.Mode().Perm(), srcInfo.Mode().Perm())
	}
}

func TestParseName(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		ok   bool
	}{
		{"1700000000000000000", true},
		{"1700000000000000000-label", true},
		{"1700000000000000000-pre-migration-foo", true},
		{"snap-1700000000-abc", false},
		{"abc-def", false},
		{"", false},
		{"0", false},
		// The numeric head round-trips through FormatInt: ParseInt's sign and
		// leading-zero tolerance would otherwise admit shapes no lit producer
		// ever mints — "+<ns>.tmp" would classify as collectible and be
		// destroyed.
		{"+1700000000000000000", false},
		{"01700000000000000000", false},
		// The label part must be a shape sanitizeLabel can emit: a dotted or
		// dash-terminated label rides a digit prefix into the listing — and
		// into the collector's destructive arm — though lit cannot mint it.
		{"1700000000000000000-my.backup", false},
		{"1700000000000000000-", false},
		{"1700000000000000000--edges-", false},
		// Producer artifacts are rejected by parseName itself so every
		// consumer (List, Restore's validateSnapshotName) refuses them from
		// one predicate. The labeled ".tmp" form is the sharpest case: its
		// digit head parses.
		{"1700000000000000000.tmp", false},
		{"1700000000000000000-label.tmp", false},
		{"1700000000000000000.reserve", false},
		{"1700000000000000000-label.reserve", false},
		{"1700000000000000000.tmp.condemned", false},
		{"1700000000000000000.tmp.1755250000000000000.condemned", false},
	}
	for _, tc := range cases {
		_, ok := parseName(tc.name)
		if ok != tc.ok {
			t.Errorf("parseName(%q) ok=%v, want %v", tc.name, ok, tc.ok)
		}
	}
}

func TestFormatName_RoundTripsThroughParseName(t *testing.T) {
	t.Parallel()
	created := time.Date(2026, 5, 14, 12, 0, 0, 123456789, time.UTC)
	name := formatName(created, "")
	parsed, ok := parseName(name)
	if !ok {
		t.Fatalf("parseName(%q) failed", name)
	}
	if !parsed.Equal(created) {
		t.Fatalf("round trip: parsed=%v want=%v", parsed, created)
	}
}

// TestSanitizeLabel_BoundsWorstCaseMintedName pins the label cap: even a
// wildly long label yields a snapshot name whose longest derived form — the
// condemnation rename <name>.reserve.<ns>.condemned — fits a 255-byte
// NAME_MAX, and the label is truncated (lossy-normalizer contract), never
// rejected.
func TestSanitizeLabel_BoundsWorstCaseMintedName(t *testing.T) {
	t.Parallel()
	name := formatName(time.Unix(0, 1700000000000000001), strings.Repeat("x", 300))
	worst := len(name) + len(reserveSuffix) + len(".1700000000000000001") + len(condemnedSuffix)
	if worst > 255 {
		t.Fatalf("worst-case minted name is %d bytes, exceeds NAME_MAX 255 (name=%q)", worst, name)
	}
	if !strings.HasPrefix(name, "1700000000000000001-xxx") {
		t.Fatalf("long label should truncate, not vanish: %q", name)
	}
	if _, ok := parseName(name); !ok {
		t.Fatalf("truncated-label name must still parse: %q", name)
	}
}

// listEveryCopy is Take's refusal for a test whose source is not a lit store:
// it lists every copy. The store package's tests ask store.RefuseCopyWithoutRoot,
// the refusal every caller passes, of real stores.
func listEveryCopy(context.Context, string) error { return nil }

// A copy its check refuses is never listed: the take fails with the check's
// error, and the copy and its reservation are gone.
func TestTakeListsNoCopyItsCheckRefuses(t *testing.T) {
	t.Parallel()
	src := filepath.Join(t.TempDir(), "src")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	refused := errors.New("the copy does not open")
	var checked string
	_, err := Take(context.Background(), os.Stderr, src, "", func(_ context.Context, copyRoot string) error {
		checked = copyRoot
		if _, statErr := os.Stat(filepath.Join(copyRoot, "a.txt")); statErr != nil {
			t.Errorf("the check ran on %s before the copy was whole: %v", copyRoot, statErr)
		}
		return refused
	})
	if !errors.Is(err, refused) {
		t.Fatalf("Take = %v, want the check's refusal", err)
	}
	list, err := List(src)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 0 {
		t.Errorf("List after a refused copy = %v, want none", list)
	}
	entries, err := os.ReadDir(DirFor(src))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != producerBeaconName {
			t.Errorf("a refused copy left %s in the snapshots directory (the check ran on %s)", e.Name(), checked)
		}
	}
}
