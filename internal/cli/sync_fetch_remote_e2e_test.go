package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/workspace/workspacetest"
)

// TestSyncFetchSelectsTheSyncRemoteAndFailsOnAnUnreadableBranchRecord drives
// `lit sync fetch` in a workspace whose only remote is not named origin. With
// no --remote it fetches that remote, as pull and push select it. Then, with
// nothing in git naming the remote's default branch and the record that would
// name it unreadable, the fetch fails rather than skipping the re-root follow
// as if no branch were known.
func TestSyncFetchSelectsTheSyncRemoteAndFailsOnAnUnreadableBranchRecord(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	runGit(t, base, "init", "--bare", "remote.git")
	dir := filepath.Join(base, "solo")
	runGit(t, base, "clone", filepath.Join(base, "remote.git"), "solo")
	runGit(t, dir, "config", "user.email", "solo@example.com")
	runGit(t, dir, "config", "user.name", "solo")
	if err := os.WriteFile(filepath.Join(dir, "readme.md"), []byte("hi\n"), 0o644); err != nil {
		t.Fatalf("write readme error = %v", err)
	}
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-m", "seed")
	runGit(t, dir, "push", "origin", "HEAD")
	runGit(t, dir, "remote", "rename", "origin", "gh")

	setRunEnv(t, DisableAutoSyncEnvVar, "1")
	runCLIInDir(t, dir, "init", "--skip-hooks")
	runCLIInDir(t, dir, "sync", "push", "--set-upstream")

	if out := runCLIInDir(t, dir, "sync", "fetch", "--verbose"); strings.TrimSpace(out) != "fetched gh" {
		t.Fatalf("`lit sync fetch --verbose` = %q, want %q", out, "fetched gh")
	}

	ws := workspacetest.Resolved(t, runEnv(t), dir)
	runGit(t, dir, "remote", "set-head", "gh", "--delete")
	record := advertisedSyncBranchPath(ws, remoteName(t, "gh"))
	if err := os.RemoveAll(record); err != nil {
		t.Fatalf("remove sync branch record: %v", err)
	}
	if err := os.Mkdir(record, 0o755); err != nil {
		t.Fatalf("make sync branch record unreadable: %v", err)
	}
	out, err := runCLIInDirAllowError(t, dir, "sync", "fetch")
	if err == nil {
		t.Fatalf("`lit sync fetch` with an unreadable sync branch record succeeded:\n%s", out)
	}
	if !strings.Contains(err.Error(), "unreadable") {
		t.Fatalf("`lit sync fetch` error = %v, want the unreadable record named", err)
	}

	// Two remotes and no upstream select none: the fetch says it skipped,
	// without --verbose, since the staleness banner sends people to it.
	runGit(t, dir, "branch", "--unset-upstream")
	runGit(t, dir, "remote", "add", "other", filepath.Join(base, "remote.git"))
	if out := runCLIInDir(t, dir, "sync", "fetch"); strings.TrimSpace(out) != "skipped sync fetch: no eligible git remote; name one with --remote" {
		t.Fatalf("`lit sync fetch` with no remote selected = %q, want the skip said", out)
	}
}

// [LAW:behavior-not-structure] Distinct source heads make each real fetch's
// result observable without pinning the test to reconciliation helper calls.
func TestSyncFetchUsesCheckoutRelativeRemote(t *testing.T) {
	t.Parallel()
	setRunEnv(t, DisableAutoSyncEnvVar, "1")

	remoteA, producer, consumer, _, epicID := twoClonesOverOneDoltRemote(t)
	fetchedHead := func(dir, branch string) string {
		t.Helper()
		ws := workspacetest.Resolved(t, runEnv(t), dir)
		session, closeStore, err := openSyncSession(underInvocation(context.Background()), workerRun(t, testStderr(t)), ws)
		if err != nil {
			t.Fatalf("open sync session at %s: %v", dir, err)
		}
		defer func() {
			if err := closeStore(); err != nil {
				t.Errorf("close sync session at %s: %v", dir, err)
			}
		}()
		freshness, err := session.syncer.SyncFreshness(context.Background(), remoteName(t, "origin"), branch)
		if err != nil {
			t.Fatalf("SyncFreshness(%s, origin, %s): %v", dir, branch, err)
		}
		if !freshness.Synced {
			t.Fatalf("SyncFreshness(%s, origin, %s) is not synced after fetch", dir, branch)
		}
		return freshness.RemoteHead
	}

	// Capture A's branch head before producing B's different Dolt state.
	expectedAHead, expectedABranch := syncHeadAndBranch(t, producer)
	remoteB := filepath.Join(filepath.Dir(consumer), "deep", "remote.git")
	if err := os.MkdirAll(filepath.Dir(remoteB), 0o755); err != nil {
		t.Fatalf("make directory for remote B: %v", err)
	}
	// A real first push to an empty remote is intentionally skipped by lit.
	// Mirror A's existing Dolt data ref so the producer's next push can advance B.
	runGit(t, filepath.Dir(consumer), "clone", "--mirror", remoteA, remoteB)
	runGit(t, producer, "remote", "set-url", "origin", remoteB)
	runCLIInDir(t, producer, "new", "--title", "remote-b-only", "--topic", "demo", "--type", "task", "--parent", epicID)
	runCLIInDir(t, producer, "sync", "push")
	expectedBHead, expectedBBranch := syncHeadAndBranch(t, producer)
	if expectedABranch != expectedBBranch {
		t.Fatalf("source branches differ: A=%q, B=%q", expectedABranch, expectedBBranch)
	}
	if expectedAHead == expectedBHead {
		t.Fatalf("source heads are identical (%s); the two remotes cannot be distinguished", expectedAHead)
	}

	linked := filepath.Join(filepath.Dir(consumer), "deep", "linked")
	relativeA, err := filepath.Rel(consumer, remoteA)
	if err != nil {
		t.Fatalf("make remote A relative to checkout A: %v", err)
	}
	relativeB, err := filepath.Rel(linked, remoteB)
	if err != nil {
		t.Fatalf("make remote B relative to checkout B: %v", err)
	}
	if relativeA != relativeB {
		t.Fatalf("relative remotes differ: A=%q, B=%q", relativeA, relativeB)
	}
	if filepath.Clean(remoteA) == filepath.Clean(remoteB) {
		t.Fatalf("remote paths are identical: %s", remoteA)
	}
	// The same URL text resolves against the root of each checkout: A reaches
	// remoteA, while the deeper linked checkout reaches remoteB.
	runGit(t, consumer, "remote", "set-url", "origin", relativeA)
	runGit(t, consumer, "worktree", "add", "-b", "relative-remote-linked", linked)

	for _, tc := range []struct {
		name string
		dir  string
		want string
	}{
		{name: "A first", dir: consumer, want: expectedAHead},
		{name: "B", dir: linked, want: expectedBHead},
		{name: "A again", dir: consumer, want: expectedAHead},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runCLIInDir(t, tc.dir, "sync", "fetch")
			if got := fetchedHead(tc.dir, expectedABranch); got != tc.want {
				t.Fatalf("fetched head from %s = %s, want %s", tc.dir, got, tc.want)
			}
		})
	}

	// A fetch updates the tracking ref alone. The worker must also bring B's
	// ticket into the shared backlog before it can skip the next receive.
	ws := workspacetest.Resolved(t, runEnv(t), linked)
	if strings.Contains(runCLIInDir(t, linked, "backlog"), "remote-b-only") {
		t.Fatal("B ticket already present before automatic receive")
	}
	for _, want := range []string{string(storage.SyncReceiveFastForwarded), receiveDecisionRemoteUnmoved} {
		runWorkerInDir(t, linked, backgroundReceiveSubcommand)
		if trace := lastReceiveTrace(t, ws); trace.Decision != want {
			t.Fatalf("receive = %+v, want %s", trace, want)
		}
		if got := fetchedHead(linked, expectedBBranch); got != expectedBHead {
			t.Fatalf("%s tracking head = %s, want %s", want, got, expectedBHead)
		}
		if got := runCLIInDir(t, linked, "backlog"); !strings.Contains(got, "remote-b-only") {
			t.Fatalf("%s lost B ticket: %s", want, got)
		}
	}
	// Returning to a previously received URL must restore its tracking ref
	// even though the remote still advertises the same head.
	runCLIInDir(t, consumer, "sync", "fetch")
	runWorkerInDir(t, linked, backgroundReceiveSubcommand)
	if got := fetchedHead(linked, expectedBBranch); got != expectedBHead {
		t.Fatalf("after returning to B: got %s, want %s", got, expectedBHead)
	}
}

// [LAW:behavior-not-structure] Swap the live remote between fetch and
// landing while leaving the tracking head unchanged. The comparison at
// landing succeeds, but restoring the URL then clears that ref.
func TestReceiveRetriesAnAdvertisementWhenTheLandedRefIsLost(t *testing.T) {
	t.Parallel()
	setRunEnv(t, DisableAutoSyncEnvVar, "1")
	remote, producer, consumer, ws, epic := twoClonesOverOneDoltRemote(t)
	alias := filepath.Join(filepath.Dir(remote), "alias.git")
	runGit(t, filepath.Dir(remote), "clone", "--mirror", remote, alias)
	runCLIInDir(t, consumer, "sync", "fetch")
	runCLIInDir(t, producer, "new", "--title", "retry-this-ticket", "--topic", "demo", "--type", "task", "--parent", epic)
	runCLIInDir(t, producer, "sync", "push")
	ctx := underInvocation(context.Background())
	inv := workerRun(t, testStderr(t))
	observed, err := askRemote(ctx, inv.Env, ws)
	if err != nil {
		t.Fatal(err)
	}
	clone, err := takeReceiveClone(ctx, inv.Stderr, inv.Env, ws)
	if err != nil {
		t.Fatal(err)
	}
	defer removeReceiveClone(inv.Stderr, clone)
	fetch, err := fetchIntoClone(ctx, inv, ws, clone)
	if err != nil || fetch.fetchErr != nil {
		t.Fatalf("fetch: %+v, %v", fetch, err)
	}
	runGit(t, consumer, "remote", "set-url", "origin", alias)
	runCLIInDir(t, consumer, "sync", "fetch")
	runGit(t, consumer, "remote", "set-url", "origin", remote)
	outcome := landAndRecord(ctx, inv, ws, clone, fetch, observed, launcherOf(t, ""))
	if outcome.stopped != receiveStepSettle || outcome.err == nil {
		t.Fatalf("lost tracking ref: %+v", outcome)
	}
	if trace := lastReceiveTrace(t, ws); trace.Decision != "error" || trace.Metadata["stopped"] != "settle" {
		t.Fatalf("lost ref trace: %+v", trace)
	}
	if observed.unmoved(readReceivedRefs(inv.Stderr, ws)) {
		t.Fatal("failed settle consumed the advertisement")
	}
	runWorkerInDir(t, consumer, backgroundReceiveSubcommand)
	if got := runCLIInDir(t, consumer, "backlog"); !strings.Contains(got, "retry-this-ticket") {
		t.Fatalf("retry did not receive the ticket: %s", got)
	}
}
