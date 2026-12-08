package workspace

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// tokenOf mints and returns a checkout's identity, the way a first mutating
// command in it would.
func tokenOf(t *testing.T, worktree string) string {
	t.Helper()
	info, err := Resolve(testEnv(), worktree)
	if err != nil {
		t.Fatalf("Resolve(%q) error = %v", worktree, err)
	}
	id, err := EnsureStream(info.PrivateGitDir)
	if err != nil {
		t.Fatalf("EnsureStream(%q) error = %v", worktree, err)
	}
	return id.Value()
}

// resolved is the workspace Info of the checkout at path, the value every
// enumeration starts from.
func resolved(t *testing.T, path string) Info {
	t.Helper()
	info, err := Resolve(testEnv(), path)
	if err != nil {
		t.Fatalf("Resolve(%q) error = %v", path, err)
	}
	return info
}

// liveTokens is the enumeration reduced to the only thing the claim predicate
// compares: the set of tokens belonging to checkouts that still exist.
func liveTokens(t *testing.T, cwd string) []string {
	t.Helper()
	checkouts, err := LiveCheckouts(testEnv(), resolved(t, cwd))
	if err != nil {
		t.Fatalf("LiveCheckouts(%q) error = %v", cwd, err)
	}
	var tokens []string
	for _, checkout := range checkouts {
		if checkout.Stream.Present() {
			tokens = append(tokens, checkout.Stream.Value())
		}
	}
	return tokens
}

// requireRelativeGitdir skips unless git wrote the worktree at dir with a
// relative `gitdir`. git older than 2.48 ignores worktree.useRelativePaths and
// writes an absolute one, which would quietly re-run the absolute case.
func requireRelativeGitdir(t *testing.T, dir string) {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(resolved(t, dir).PrivateGitDir, "gitdir"))
	if err != nil {
		t.Fatal(err)
	}
	if filepath.IsAbs(strings.TrimSpace(string(content))) {
		t.Skipf("this git wrote an absolute gitdir (%q) under worktree.useRelativePaths; relative gitdirs need git 2.48 or newer", content)
	}
}

// TestLiveCheckoutsPairsEveryWorktreeWithItsOwnToken is the enumeration's
// contract: every working tree of the repository, each carrying the identity
// that checkout minted and no other's.
//
// The third worktree is the "absent is not dead" case, and it is here rather
// than in its own test because it is only meaningful alongside the others: a
// checkout that has only ever been read holds no token, is still enumerated as
// live, and contributes nothing to the token set. Reading its absence as
// deletion would be the same mistake in the opposite direction.
func TestLiveCheckoutsPairsEveryWorktreeWithItsOwnToken(t *testing.T) {
	primary := litRepoWithCommit(t)
	mutated := filepath.Join(t.TempDir(), "mutated")
	readOnly := filepath.Join(t.TempDir(), "read-only")
	run(t, primary, "git", "worktree", "add", mutated)
	run(t, primary, "git", "worktree", "add", readOnly)

	primaryToken := tokenOf(t, primary)
	mutatedToken := tokenOf(t, mutated)

	checkouts, err := LiveCheckouts(testEnv(), resolved(t, primary))
	if err != nil {
		t.Fatalf("LiveCheckouts() error = %v", err)
	}
	if len(checkouts) != 3 {
		t.Fatalf("enumerated %d checkouts, want 3: %+v", len(checkouts), checkouts)
	}

	tokens := liveTokens(t, primary)
	slices.Sort(tokens)
	want := []string{primaryToken, mutatedToken}
	slices.Sort(want)
	if !slices.Equal(tokens, want) {
		t.Fatalf("live tokens = %v, want exactly the two minted ones %v — a never-mutated checkout holds no identity and must contribute none", tokens, want)
	}
	if primaryToken == mutatedToken {
		t.Fatal("two worktrees shared one token; the enumeration cannot tell them apart")
	}
}

// TestLiveCheckoutsCarriesTheAddress pins the second thing the enumeration is
// for: a claimant that is a live worktree of this store on this machine can be
// walked over to, and this is where its path and branch come from. Rendering
// them is the visibility ticket's job; producing them without storing them is
// this one's.
func TestLiveCheckoutsCarriesTheAddress(t *testing.T) {
	primary := litRepoWithCommit(t)
	onBranch := filepath.Join(t.TempDir(), "on-branch")
	detached := filepath.Join(t.TempDir(), "detached")
	run(t, primary, "git", "worktree", "add", "-b", "side-quest", onBranch)
	run(t, primary, "git", "worktree", "add", "--detach", detached)

	checkouts, err := LiveCheckouts(testEnv(), resolved(t, primary))
	if err != nil {
		t.Fatalf("LiveCheckouts() error = %v", err)
	}
	addresses := map[string]string{}
	for _, checkout := range checkouts {
		addresses[physicalPath(t, checkout.Path.Raw())] = checkout.Branch.Raw()
	}

	branchPath := physicalPath(t, onBranch)
	if got, ok := addresses[branchPath]; !ok || got != "side-quest" {
		t.Fatalf("branch at %q = %q (found %v), want %q rendered short", branchPath, got, ok, "side-quest")
	}

	detachedPath := physicalPath(t, detached)
	got, ok := addresses[detachedPath]
	if !ok {
		t.Fatalf("detached worktree %q missing from the enumeration: %v", detachedPath, addresses)
	}
	if got != "" {
		t.Fatalf("detached HEAD rendered branch %q; a detached checkout is on no branch and must say so by carrying none", got)
	}
}

// TestRemovedWorktreeIsGoneFromTheEnumeration is the acceptance at this layer:
// `git worktree remove` takes the checkout's identity with the directory, and
// the very next enumeration no longer counts it live. Nothing of lit's runs to
// make that happen.
func TestRemovedWorktreeIsGoneFromTheEnumeration(t *testing.T) {
	primary := litRepoWithCommit(t)
	doomed := filepath.Join(t.TempDir(), "doomed")
	run(t, primary, "git", "worktree", "add", doomed)

	survivor := tokenOf(t, primary)
	condemned := tokenOf(t, doomed)
	if !slices.Contains(liveTokens(t, primary), condemned) {
		t.Fatal("the worktree was not live before it was removed; the removal below proves nothing")
	}

	run(t, primary, "git", "worktree", "remove", "--force", doomed)

	after := liveTokens(t, primary)
	if slices.Contains(after, condemned) {
		t.Fatalf("removed worktree's token %q is still live: %v", condemned, after)
	}
	if !slices.Contains(after, survivor) {
		t.Fatalf("the surviving checkout's token %q vanished with its neighbor: %v", survivor, after)
	}
}

// TestDeletedWorktreeDirectoryIsNotLiveThoughItsTokenSurvives is the reason this
// asks git instead of listing <git-common-dir>/worktrees.
//
// A worktree deleted with `rm -rf` rather than `git worktree remove` leaves its
// private git directory — token and all — sitting under the common dir until
// somebody prunes. The test asserts that file is still there, so an
// implementation that enumerated the directory would pass a liveness check for a
// checkout that has been gone for as long as anyone cares to leave it. Git calls
// the record prunable; that judgment is the whole answer.
func TestDeletedWorktreeDirectoryIsNotLiveThoughItsTokenSurvives(t *testing.T) {
	primary := litRepoWithCommit(t)
	deleted := filepath.Join(t.TempDir(), "deleted")
	run(t, primary, "git", "worktree", "add", deleted)

	orphan := tokenOf(t, deleted)
	info, err := Resolve(testEnv(), deleted)
	if err != nil {
		t.Fatalf("Resolve(deleted) error = %v", err)
	}
	tokenPath := filepath.Join(info.PrivateGitDir, streamTokenFile)

	if err := os.RemoveAll(deleted); err != nil {
		t.Fatalf("RemoveAll(%q) error = %v", deleted, err)
	}
	if _, err := os.Stat(tokenPath); err != nil {
		t.Fatalf("this test is only meaningful while the orphaned token survives at %s: %v", tokenPath, err)
	}

	if live := liveTokens(t, primary); slices.Contains(live, orphan) {
		t.Fatalf("token %q of a deleted worktree is still live: %v — the enumeration is reading the filesystem, not asking git", orphan, live)
	}
}

// TestLockedWorktreeWhoseDirectoryIsGoneStaysLive is the machine the claim
// leg has to read correctly: a locked worktree whose directory is gone (an
// unplugged disk), the same with a relative `gitdir`, a worktree deleted with
// no lock, and a stray file among the private git dirs. The enumeration succeeds,
// both locked worktrees keep the identity they minted, at the path git lists
// them at, and only the deleted worktree's token leaves the live set — so its
// claims end at once on this machine while the unplugged ones' hold.
func TestLockedWorktreeWhoseDirectoryIsGoneStaysLive(t *testing.T) {
	primary := litRepoWithCommit(t)
	unplugged := filepath.Join(t.TempDir(), "unplugged")
	run(t, primary, "git", "worktree", "add", unplugged)
	relative := filepath.Join(primary, "..", filepath.Base(primary)+"-relative")
	run(t, primary, "git", "-c", "worktree.useRelativePaths=true", "worktree", "add", relative)
	requireRelativeGitdir(t, relative)
	deleted := filepath.Join(t.TempDir(), "deleted")
	run(t, primary, "git", "worktree", "add", deleted)
	held := map[string]string{tokenOf(t, unplugged): physicalPath(t, unplugged), tokenOf(t, relative): physicalPath(t, relative)}
	gone := tokenOf(t, deleted)

	run(t, primary, "git", "worktree", "lock", unplugged)
	run(t, primary, "git", "worktree", "lock", relative)
	for _, dir := range []string{unplugged, relative, deleted} {
		if err := os.RemoveAll(dir); err != nil {
			t.Fatalf("RemoveAll(%q) error = %v", dir, err)
		}
	}
	info := resolved(t, primary)
	if err := os.WriteFile(filepath.Join(info.GitCommonDir, "worktrees", ".DS_Store"), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	checkouts, err := LiveCheckouts(testEnv(), info)
	if err != nil {
		t.Fatalf("LiveCheckouts() error = %v, want every checkout enumerated", err)
	}
	for token, at := range held {
		i := slices.IndexFunc(checkouts, func(c Checkout) bool { return c.Stream.Present() && c.Stream.Value() == token })
		if i < 0 {
			t.Fatalf("locked worktree's token %q is not live: %+v", token, checkouts)
		}
		if got := checkouts[i].Path.Raw(); filepath.Clean(got) != at {
			t.Fatalf("token %q is enumerated at %q, want %q", token, got, at)
		}
	}
	if slices.ContainsFunc(checkouts, func(c Checkout) bool { return c.Stream.Present() && c.Stream.Value() == gone }) {
		t.Fatalf("token %q of a worktree deleted with no lock is still live: %+v", gone, checkouts)
	}
}

// TestWorktreeReachedThroughASymlinkKeepsItsIdentity covers the join between
// the path git lists and the private git dir that names it when a directory
// above the worktree is replaced by a symlink after `git worktree add`. git
// prints an absolute `gitdir` as written, through the symlink, and a relative
// one resolved past it, so the join holds only if each key is computed the way
// git computes the path it prints. git follows the symlink even once its
// target is gone — a locked worktree on unplugged media behind it — and so
// must the key.
func TestWorktreeReachedThroughASymlinkKeepsItsIdentity(t *testing.T) {
	for _, tc := range []struct {
		name      string
		add       []string
		relative  bool
		unplugged bool
	}{
		{"an absolute gitdir", []string{"worktree", "add"}, false, false},
		{"a relative gitdir", []string{"-c", "worktree.useRelativePaths=true", "worktree", "add"}, true, false},
		{"an absolute gitdir, the symlink's target unplugged", []string{"worktree", "add"}, false, true},
		{"a relative gitdir, the symlink's target unplugged", []string{"-c", "worktree.useRelativePaths=true", "worktree", "add"}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			primary := litRepoWithCommit(t)
			base := filepath.Join(primary, "..", filepath.Base(primary)+"-base")
			run(t, primary, "git", append(tc.add, filepath.Join(base, "real", "linked"))...)
			if tc.relative {
				requireRelativeGitdir(t, filepath.Join(base, "real", "linked"))
			}
			if err := os.Rename(filepath.Join(base, "real"), filepath.Join(base, "moved")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("moved", filepath.Join(base, "real")); err != nil {
				t.Fatal(err)
			}
			linked := filepath.Join(base, "real", "linked")
			token := tokenOf(t, linked)
			if tc.unplugged {
				run(t, primary, "git", "worktree", "lock", linked)
				if err := os.RemoveAll(filepath.Join(base, "moved")); err != nil {
					t.Fatal(err)
				}
			}
			if live := liveTokens(t, primary); !slices.Contains(live, token) {
				t.Fatalf("token %q of a worktree behind a symlink is not live: %v", token, live)
			}
		})
	}
}

// TestDamagedIdentityOfAnUnpluggedWorktreeFailsLoudly is the damaged-identity
// rule for the worktree whose identity is read from its private git dir
// because its directory is gone.
func TestDamagedIdentityOfAnUnpluggedWorktreeFailsLoudly(t *testing.T) {
	primary := litRepoWithCommit(t)
	unplugged := filepath.Join(t.TempDir(), "unplugged")
	run(t, primary, "git", "worktree", "add", unplugged)
	tokenPath := filepath.Join(resolved(t, unplugged).PrivateGitDir, streamTokenFile)
	tokenOf(t, unplugged)
	run(t, primary, "git", "worktree", "lock", unplugged)
	if err := os.RemoveAll(unplugged); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tokenPath, []byte("not a token"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := LiveCheckouts(testEnv(), resolved(t, primary)); err == nil || !strings.Contains(err.Error(), "malformed") {
		t.Fatalf("LiveCheckouts() error = %v, want the malformed-token diagnosis", err)
	}
}

// TestWorktreeTwoPrivateGitDirsNameFailsLoudly: two private git dirs naming one working
// tree give it two identities, and picking either would void the other's
// claims.
func TestWorktreeTwoPrivateGitDirsNameFailsLoudly(t *testing.T) {
	primary := litRepoWithCommit(t)
	linked := filepath.Join(t.TempDir(), "linked")
	run(t, primary, "git", "worktree", "add", linked)
	admin := filepath.Join(resolved(t, primary).GitCommonDir, "worktrees")
	if err := os.CopyFS(filepath.Join(admin, "copy"), os.DirFS(filepath.Join(admin, "linked"))); err != nil {
		t.Fatal(err)
	}

	if _, err := LiveCheckouts(testEnv(), resolved(t, primary)); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("LiveCheckouts() error = %v, want the ambiguous-identity refusal", err)
	}
}

// TestListedPathComputesThePathGitLists pins each step of git's
// get_linked_worktree, since the join compares its result to git's output byte
// for byte: an absolute `gitdir` is taken as written, neither cleaned nor
// resolved; trailing whitespace is git's four bytes and no others; a relative
// one is anchored at the private git dir and resolved, its missing tail kept;
// and a directory git lists nothing from yields no path.
func TestListedPathComputesThePathGitLists(t *testing.T) {
	base := physicalPath(t, t.TempDir())
	// Built by hand, not by filepath.Join, which would clean the ".." away.
	absolute := filepath.ToSlash(base) + "/a/../wt"
	cases := []struct {
		name   string
		gitdir *string
		want   string
	}{
		{name: "absolute, as written", gitdir: ptr(absolute + "/.git\n"), want: absolute},
		{name: "CRLF, spaces and tabs trimmed", gitdir: ptr(absolute + "/.git \t\r\n"), want: absolute},
		{name: "a vertical tab is not git whitespace", gitdir: ptr(absolute + "/.git\v"), want: absolute + "/.git\v"},
		{name: "relative, anchored and resolved", gitdir: ptr("../../../rel-wt/.git\n"), want: filepath.ToSlash(filepath.Join(base, "rel-wt"))},
		{name: "an empty gitdir", gitdir: ptr("")},
		{name: "no gitdir", gitdir: nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			privateGitDir := filepath.Join(base, "common", "worktrees", strings.NewReplacer(" ", "-", ",", "").Replace(tc.name))
			if err := os.MkdirAll(privateGitDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if tc.gitdir != nil {
				if err := os.WriteFile(filepath.Join(privateGitDir, "gitdir"), []byte(*tc.gitdir), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			got, err := listedPath(privateGitDir)
			if (err == nil) != (tc.want != "") || got != tc.want {
				t.Fatalf("listedPath() = %q, %v; want %q (an error exactly when git lists nothing)", got, err, tc.want)
			}
		})
	}
	// git follows a dangling link from the directory it sits in as resolved, so
	// a ".." in its target climbs out of the symlinked parent's target, not out
	// of the parent's name.
	t.Run("relative, through a dangling link under a symlinked parent", func(t *testing.T) {
		dir := physicalPath(t, t.TempDir())
		if err := os.MkdirAll(filepath.Join(dir, "data", "work"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join("data", "work"), filepath.Join(dir, "work")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join("..", "real", "missing"), filepath.Join(dir, "data", "work", "link")); err != nil {
			t.Fatal(err)
		}
		privateGitDir := filepath.Join(dir, "common", "worktrees", "linked")
		if err := os.MkdirAll(privateGitDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(privateGitDir, "gitdir"), []byte("../../../work/link/wt/.git\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		want := filepath.ToSlash(filepath.Join(dir, "data", "real", "missing", "wt"))
		if got, err := listedPath(privateGitDir); err != nil || got != want {
			t.Fatalf("listedPath() = %q, %v; want %q, the path git lists", got, err, want)
		}
	})
	// A dangling link that leads back to itself through a missing directory is
	// never reported as a loop by the filesystem, only as missing; git stops it
	// at MAXSYMLINKS, and so must this, with an error rather than a crash.
	t.Run("relative, through a dangling link that loops", func(t *testing.T) {
		dir := physicalPath(t, t.TempDir())
		// Written raw: filepath.Join would clean "missing/.." away and leave a
		// plain self-loop, which EvalSymlinks already reports.
		if err := os.Symlink(filepath.FromSlash("missing/../cycle"), filepath.Join(dir, "cycle")); err != nil {
			t.Fatal(err)
		}
		privateGitDir := filepath.Join(dir, "common", "worktrees", "looped")
		if err := os.MkdirAll(privateGitDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(privateGitDir, "gitdir"), []byte("../../../cycle/wt/.git\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if got, err := listedPath(privateGitDir); err == nil || !strings.Contains(err.Error(), "symbolic links followed") {
			t.Fatalf("listedPath() = %q, %v; want the error for more symbolic links than git follows", got, err)
		}
	})
	// The rest of git's realpath walk, each expected path the one git 2.52
	// lists for the same `gitdir` under a locked worktree.
	walk := physicalPath(t, t.TempDir())
	for _, dir := range []string{"real/sub", "chainreal"} {
		if err := os.MkdirAll(filepath.Join(walk, filepath.FromSlash(dir)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	links := map[string]string{
		// ".." after a symlink applies to the link's target, not its name.
		"S": filepath.FromSlash("real/sub"), "L": filepath.FromSlash("S/../N"),
		// An absolute target is followed from the root.
		"A": filepath.Join(walk, "abs", "missing"),
		// c0 -> c1 -> ... -> c33 -> chainreal: 34 links from c0, 33 from c1.
		"c33": "chainreal",
	}
	for i := range 33 {
		links[fmt.Sprintf("c%d", i)] = fmt.Sprintf("c%d", i+1)
	}
	for name, target := range links {
		if err := os.Symlink(target, filepath.Join(walk, name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name, through, want string
	}{
		// The gitdir's own ".." after a symlink, which cleaning before the walk
		// would apply to the link's name.
		{"relative, climbing out of a symlink in the gitdir itself", "S/../N", filepath.Join(walk, "real", "N", "wt")},
		{"relative, through a link whose target climbs out of a symlink", "L", filepath.Join(walk, "real", "N", "wt")},
		{"relative, through a dangling link with an absolute target", "A", filepath.Join(walk, "abs", "missing", "wt")},
		{"relative, through as many links as git follows", "c1", filepath.Join(walk, "chainreal", "wt")},
		{"relative, through one link more than git follows", "c0", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			privateGitDir := filepath.Join(walk, "common", "worktrees", strings.ReplaceAll(tc.through, "/", "-"))
			if err := os.MkdirAll(privateGitDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(privateGitDir, "gitdir"), []byte("../../../"+tc.through+"/wt/.git\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			got, err := listedPath(privateGitDir)
			if tc.want == "" {
				if err == nil || !strings.Contains(err.Error(), "symbolic links followed") {
					t.Fatalf("listedPath() = %q, %v; want the error for more symbolic links than git follows", got, err)
				}
				return
			}
			if want := filepath.ToSlash(tc.want); err != nil || got != want {
				t.Fatalf("listedPath() = %q, %v; want %q, the path git lists", got, err, want)
			}
		})
	}
	t.Run("a stray file under worktrees/", func(t *testing.T) {
		stray := filepath.Join(base, "common", "worktrees", ".DS_Store")
		if err := os.WriteFile(stray, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if got, err := listedPath(stray); err == nil {
			t.Fatalf("listedPath(%q) = %q, want an error", stray, got)
		}
	})
}

func ptr(s string) *string { return &s }

// TestAWorktreeGitCannotListTakesGitsPruneJudgment: a private git dir whose
// `gitdir` is empty, missing or unreadable is listed by no `git worktree list`,
// and git decides its fate by the lock, not the damage. An unlocked one git
// prunes, so it is dead here and the enumeration goes on without it. A locked
// one git keeps, so dropping it would void a kept checkout's claims, and the
// enumeration fails instead.
func TestAWorktreeGitCannotListTakesGitsPruneJudgment(t *testing.T) {
	damages := []struct {
		name   string
		damage func(t *testing.T, gitdirFile string)
	}{
		{"empty", func(t *testing.T, gitdirFile string) {
			if err := os.WriteFile(gitdirFile, nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		{"missing", func(t *testing.T, gitdirFile string) {
			if err := os.Remove(gitdirFile); err != nil {
				t.Fatal(err)
			}
		}},
		{"unreadable", func(t *testing.T, gitdirFile string) {
			if runtime.GOOS == "windows" || os.Geteuid() == 0 {
				t.Skip("needs a file mode that denies this process a read")
			}
			if err := os.Chmod(gitdirFile, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.Chmod(gitdirFile, 0o644) })
		}},
	}
	for _, damage := range damages {
		for _, lock := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, locked=%v", damage.name, lock), func(t *testing.T) {
				primary := litRepoWithCommit(t)
				damaged := filepath.Join(t.TempDir(), "damaged")
				run(t, primary, "git", "worktree", "add", damaged)
				token := tokenOf(t, damaged)
				if lock {
					run(t, primary, "git", "worktree", "lock", damaged)
				}
				gitdirFile := filepath.Join(resolved(t, damaged).PrivateGitDir, "gitdir")
				damage.damage(t, gitdirFile)

				checkouts, err := LiveCheckouts(testEnv(), resolved(t, primary))
				if lock {
					if err == nil || !strings.Contains(err.Error(), "locked") {
						t.Fatalf("LiveCheckouts() = %+v, %v; want the locked worktree's refusal", checkouts, err)
					}
					return
				}
				if err != nil {
					t.Fatalf("LiveCheckouts() error = %v, want the pruned worktree left out", err)
				}
				if slices.ContainsFunc(checkouts, func(c Checkout) bool { return c.Stream.Present() && c.Stream.Value() == token }) {
					t.Fatalf("token %q of a worktree git prunes is still live: %+v", token, checkouts)
				}
			})
		}
	}
}

// A listed worktree no private git dir names fails rather than dropping out,
// even beside a private git dir that names another.
func TestPrivateGitDirOfAListedPathNothingNamesFails(t *testing.T) {
	commonDir := t.TempDir()
	other := filepath.Join(commonDir, "worktrees", "other")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, "gitdir"), []byte(filepath.ToSlash(filepath.Join(t.TempDir(), "other"))+"/.git\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	index, err := indexPrivateGitDirs(commonDir)
	if err != nil {
		t.Fatalf("indexPrivateGitDirs() error = %v", err)
	}
	if got, err := index.privateGitDirOf(filepath.ToSlash(filepath.Join(t.TempDir(), "listed"))); err == nil {
		t.Fatalf("privateGitDirOf() = %q, want an error", got)
	}
}

// TestDamagedIdentityInAnotherCheckoutFailsLoudly holds the difference between
// "this checkout has no identity" and "this checkout's identity is unreadable".
// The first is the ordinary never-mutated state and contributes no token; the
// second is damage, and laundering it into the first would let a corrupted file
// in a neighbouring worktree void every claim that worktree holds — the loudest
// possible consequence reached by the quietest possible path.
func TestDamagedIdentityInAnotherCheckoutFailsLoudly(t *testing.T) {
	primary := litRepoWithCommit(t)
	neighbour := filepath.Join(t.TempDir(), "neighbour")
	run(t, primary, "git", "worktree", "add", neighbour)
	tokenOf(t, neighbour)

	info, err := Resolve(testEnv(), neighbour)
	if err != nil {
		t.Fatalf("Resolve(neighbour) error = %v", err)
	}
	tokenPath := filepath.Join(info.PrivateGitDir, streamTokenFile)
	if err := os.WriteFile(tokenPath, []byte("not a token"), 0o644); err != nil {
		t.Fatalf("WriteFile error = %v", err)
	}

	if _, err := LiveCheckouts(testEnv(), resolved(t, primary)); err == nil {
		t.Fatal("a checkout whose identity file is damaged must fail the enumeration, not be counted as having none")
	} else if !strings.Contains(err.Error(), "malformed") {
		t.Fatalf("LiveCheckouts() error = %q, want the malformed-token diagnosis", err)
	}
}

// TestBareRepositoryContributesNoCheckout covers the other record with no
// working tree. A bare repository can host linked worktrees, and lit cannot even
// resolve a workspace inside one, so it mints no identity and can hold no claim
// — but it does appear in the list, and counting it would put a checkout in the
// enumeration that nobody can ever be standing in.
func TestBareRepositoryContributesNoCheckout(t *testing.T) {
	seed := litRepoWithCommit(t)
	bare := filepath.Join(t.TempDir(), "bare.git")
	run(t, seed, "git", "clone", "--bare", seed, bare)
	linked := filepath.Join(t.TempDir(), "linked")
	run(t, bare, "git", "worktree", "add", linked)

	checkouts, err := LiveCheckouts(testEnv(), resolved(t, linked))
	if err != nil {
		t.Fatalf("LiveCheckouts() error = %v", err)
	}
	if len(checkouts) != 1 {
		t.Fatalf("enumerated %d checkouts, want only the one working tree: %+v", len(checkouts), checkouts)
	}
	if got, want := physicalPath(t, checkouts[0].Path.Raw()), physicalPath(t, linked); got != want {
		t.Fatalf("enumerated %q, want the linked worktree %q", got, want)
	}
}

// TestWorktreePathWhoseTailLooksLikeAnAttributeStaysLive runs the real thing
// against real git, because unit tests can be entirely green while nothing
// constructs the path.
//
// A newline is a legal byte in a POSIX filename. Under the newline-terminated
// porcelain format, a worktree at a path ending in "\nprunable" emits the word
// `prunable` as its own line, which a parser reads as an attribute of the live
// record it has just opened — so the checkout drops from the enumeration and
// its claims are voided with no error anywhere. The name is hostile on
// purpose; nobody has to do this deliberately for it to be wrong.
func TestWorktreePathWhoseTailLooksLikeAnAttributeStaysLive(t *testing.T) {
	awkward := dirNamedExactly(t, t.TempDir(), "wt\nprunable")
	primary := litRepoWithCommit(t)
	// The branch is named explicitly because `git worktree add` would otherwise
	// derive one from the basename, and a newline is legal in a path but not in
	// a ref. That asymmetry is the whole reason this path shape is reachable
	// while looking impossible.
	run(t, primary, "git", "worktree", "add", "-b", "awkward", awkward)

	token := tokenOf(t, awkward)
	live := liveTokens(t, primary)
	if !slices.Contains(live, token) {
		t.Fatalf("token %q of a live worktree at %q is missing from %v — its path's tail was read as an attribute and the checkout was silently dropped", token, awkward, live)
	}

	checkouts, err := LiveCheckouts(testEnv(), resolved(t, primary))
	if err != nil {
		t.Fatalf("LiveCheckouts() error = %v", err)
	}
	found := false
	for _, checkout := range checkouts {
		if checkout.Stream.Value() != token {
			continue
		}
		found = true
		if got, want := physicalPath(t, checkout.Path.Raw()), physicalPath(t, awkward); got != want {
			t.Fatalf("address = %q, want %q byte for byte: a truncated path is not an address anyone can walk to", got, want)
		}
	}
	if !found {
		t.Fatal("the awkward checkout carried no token at all")
	}
}

// TestParseWorktreeListReadsEveryDocumentedShape walks the record grammar one
// row at a time, because the cost of misreading any single attribute is a live
// checkout counted dead or a deleted one counted live.
func TestParseWorktreeListReadsEveryDocumentedShape(t *testing.T) {
	cases := []struct {
		name   string
		output string
		want   []worktreeRecord
	}{
		{
			name:   "a branch ref renders short",
			output: "worktree /w\x00HEAD abc\x00branch refs/heads/feature/nested\x00\x00",
			want:   []worktreeRecord{{path: "/w", main: true, branch: "feature/nested"}},
		},
		{
			name:   "detached leaves no branch",
			output: "worktree /w\x00HEAD abc\x00detached\x00\x00",
			want:   []worktreeRecord{{path: "/w", main: true}},
		},
		{
			name:   "prunable with a reason",
			output: "worktree /w\x00HEAD abc\x00branch refs/heads/gone\x00prunable gitdir file points to non-existent location\x00\x00",
			want:   []worktreeRecord{{path: "/w", main: true, branch: "gone", prunable: true}},
		},
		{
			name:   "prunable with no reason",
			output: "worktree /w\x00HEAD abc\x00prunable\x00\x00",
			want:   []worktreeRecord{{path: "/w", main: true, prunable: true}},
		},
		{
			// A lock says nothing about prunability, which is git's call and
			// stays git's call: the locked tree is an inhabited record.
			name:   "locked is still not prunable",
			output: "worktree /w\x00HEAD abc\x00branch refs/heads/held\x00locked on a usb stick\x00\x00",
			want:   []worktreeRecord{{path: "/w", main: true, branch: "held"}},
		},
		{
			name:   "a bare repository",
			output: "worktree /repo.git\x00bare\x00\x00",
			want:   []worktreeRecord{{path: "/repo.git", main: true, bare: true}},
		},
		{
			name:   "an attribute git has not invented yet is ignored",
			output: "worktree /w\x00HEAD abc\x00branch refs/heads/main\x00quarantined by a future release\x00\x00",
			want:   []worktreeRecord{{path: "/w", main: true, branch: "main"}},
		},
		{
			name:   "a path containing spaces survives intact",
			output: "worktree /some where/my worktree\x00HEAD abc\x00detached\x00\x00",
			want:   []worktreeRecord{{path: "/some where/my worktree", main: true}},
		},
		{
			// The shape this format exists to make unrepresentable: under the
			// newline-terminated output this path's tail arrives as its own line,
			// the word `prunable` reads as an attribute of the live record just
			// opened, and that record drops from the enumeration with no error —
			// voiding a live checkout's claims silently.
			name:   "a path whose tail collides with an attribute key",
			output: "worktree /w/evil\nprunable\x00HEAD abc\x00branch refs/heads/evil\x00\x00",
			want:   []worktreeRecord{{path: "/w/evil\nprunable", main: true, branch: "evil"}},
		},
		{
			name:   "a path whose tail collides with the bare key",
			output: "worktree /w/evil\nbare\x00HEAD abc\x00detached\x00\x00",
			want:   []worktreeRecord{{path: "/w/evil\nbare", main: true}},
		},
		{
			name:   "several records separated by blank lines",
			output: "worktree /a\x00HEAD abc\x00branch refs/heads/main\x00\x00worktree /b\x00HEAD def\x00prunable\x00\x00worktree /c\x00HEAD ghi\x00detached\x00\x00",
			want: []worktreeRecord{
				{path: "/a", main: true, branch: "main"},
				{path: "/b", prunable: true},
				{path: "/c"},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseWorktreeList(tc.output)
			if err != nil {
				t.Fatalf("parseWorktreeList() error = %v", err)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("parseWorktreeList() = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// TestParseWorktreeListRefusesOutputThatIsNotTheFormat pins the two ways the
// answer can fail to be an answer. Both matter for the same reason: an
// enumeration that silently yields no live checkouts is not "no worktrees" — it
// is this machine voiding every claim its workspace holds.
func TestParseWorktreeListRefusesOutputThatIsNotTheFormat(t *testing.T) {
	cases := []struct {
		name   string
		output string
	}{
		{name: "empty output", output: ""},
		{name: "record separators only", output: "\x00\x00"},
		{name: "an attribute before any worktree field", output: "HEAD abc\x00worktree /w\x00\x00"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseWorktreeList(tc.output)
			if err == nil {
				t.Fatalf("parseWorktreeList(%q) = %+v, want an error", tc.output, got)
			}
		})
	}
}

// TestUninhabitedCoversBothRecordsWithNoWorkingTree states the filter as a truth
// table, so a record kind added to worktreeRecord without a decision here shows
// up as a missing row rather than as a default answer.
func TestUninhabitedCoversBothRecordsWithNoWorkingTree(t *testing.T) {
	cases := []struct {
		record worktreeRecord
		want   bool
	}{
		{record: worktreeRecord{path: "/w", branch: "main"}, want: false},
		{record: worktreeRecord{path: "/w"}, want: false},
		{record: worktreeRecord{path: "/w", prunable: true}, want: true},
		{record: worktreeRecord{path: "/w", bare: true}, want: true},
	}
	for _, tc := range cases {
		if got := tc.record.uninhabited(); got != tc.want {
			t.Errorf("worktreeRecord%+v.uninhabited() = %v, want %v", tc.record, got, tc.want)
		}
	}
}
