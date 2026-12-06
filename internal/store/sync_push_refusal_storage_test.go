package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/fsperm"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// TestAPushTheRemotesStorageFailsIsNotARefusal is the control beside
// TestAPushRefusedOverAPeersCommitsIsDiverged: a remote whose directory refuses
// new entries opens, then fails the push's write. Its files stay writable
// because opening a file remote takes its LOCK file for writing, so a frozen
// remote would fail at open, before any write. The remote ruled nothing on
// history, so neither failure is a refusal: neither is judged diverged, and no
// fetch or freshness read is joined to it. The live store holds c4 and is only
// ahead of the remote. The clone diverged from it and pushes forced, so judging
// its failure would tell the user to merge what --force meant to overwrite.
func TestAPushTheRemotesStorageFailsIsNotARefusal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	race := buildDivergedClone(t, ctx)
	commitTitled(t, ctx, race.liveRoot, race.epicID, "c4")
	fsperm.Deny(t, race.remoteDir, fsperm.Write)

	for _, failed := range []struct {
		name  string
		root  string
		force bool
	}{
		{"SyncPush() of c4, only ahead", race.liveRoot, false},
		{"SyncPush(force) of the diverged c3", race.cloneRoot, true},
	} {
		st, err := OpenSync(ctx, testEnv(), testStderr(), failed.root, "ws")
		if err != nil {
			t.Fatalf("%s: OpenSync() error = %v", failed.name, err)
		}
		_, err = st.SyncPush(ctx, remoteName(t, "origin"), "master", false, failed.force)
		if closeErr := st.Close(); closeErr != nil {
			t.Fatalf("%s: Close() error = %v", failed.name, closeErr)
		}
		if err == nil || errors.As(err, new(pushRefusedError)) || errors.Is(err, storage.ErrPushDiverged) || strings.Contains(err.Error(), "could not be") {
			t.Fatalf("%s to a read-only remote error = %v; want the write's failure as it came, not a refusal and not storage.ErrPushDiverged", failed.name, err)
		}
	}
}
