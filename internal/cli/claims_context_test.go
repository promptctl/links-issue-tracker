package cli

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The event of a command that reads claims says how many live checkouts this
// machine enumerated, and, when it could not enumerate them, why: that run is
// the one where freshness alone decided who holds a lane, and its printed
// warning is gone with the terminal.
func TestClaimReadingRecordsTheEnumerationOnTheEvent(t *testing.T) {
	t.Run("enumerated", func(t *testing.T) {
		isolateEvents(t)
		repo := newInitTestRepo(t)
		runCLIInDir(t, repo, "backlog")
		assertFacts(t, map[string]string{"claims.checkouts_error": "<nil>"})
		if got, ok := lastEvent(t).Counts["claims.live_checkouts"]; !ok || got != 1 {
			t.Fatalf("claims.live_checkouts = %d (recorded %v), want 1", got, ok)
		}
	})
	t.Run("not enumerated", func(t *testing.T) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("needs a file mode that denies this process a read")
		}
		isolateEvents(t)
		repo := newInitTestRepo(t)
		linked := filepath.Join(t.TempDir(), "linked")
		runGit(t, repo, "worktree", "add", linked)
		// Locked, so git keeps it however damaged its gitdir is, and lit
		// cannot place its identity.
		runGit(t, repo, "worktree", "lock", linked)
		gitdirFile := filepath.Join(repo, ".git", "worktrees", "linked", "gitdir")
		if err := os.Chmod(gitdirFile, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(gitdirFile, 0o644) })

		runCLIInDir(t, repo, "backlog")
		event := lastEvent(t)
		if got, ok := event.Counts["claims.live_checkouts"]; ok {
			t.Fatalf("claims.live_checkouts = %d on a run that enumerated nothing, want it unrecorded", got)
		}
		facts := writtenFacts(t, event)
		if got, ok := facts["claims.checkouts_error"].(string); !ok || !strings.Contains(got, "gitdir") {
			t.Fatalf("claims.checkouts_error = %v, want the enumeration's failure naming the unreadable gitdir", facts["claims.checkouts_error"])
		}
	})
}
