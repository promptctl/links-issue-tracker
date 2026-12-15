package cli

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/engine"
	"github.com/promptctl/links-issue-tracker/internal/environ"
	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/workspace"
)

func TestSyncCommandReturnsSessionCloseError(t *testing.T) {
	t.Parallel()
	repo := newInitTestRepo(t)
	failure := errors.New("session close failed")

	out, err := runCLIOn(t, repo, closeErrorEngines{mode: engine.Sync, closeErr: failure}, "", "sync", "status")
	if !errors.Is(err, failure) {
		t.Fatalf("lit sync status error = %v, want the session close failure\noutput:\n%s", err, out)
	}
}

func TestMirrorTraceIncludesCloneSessionCloseError(t *testing.T) {
	t.Parallel()
	_, _, consumer, ws, epicID := twoClonesOverOneDoltRemote(t)
	runCLIInDir(t, consumer, "new", "--title", "mirror close probe", "--topic", "demo", "--type", "task", "--parent", epicID)
	runCLIInDir(t, consumer, "sync", "push")
	head, _ := syncHeadAndBranch(t, consumer)
	failure := errors.New("clone session close failed")
	engines := scriptedEnginesIn(t, consumer, syncScript{}, syncScript{
		push:        storage.SyncPushResult{Head: head},
		mirrorHolds: true,
		closeErr:    failure,
	})

	out, err := runWorkerOn(t, consumer, engines, backgroundMirrorSubcommand)
	if err != nil {
		t.Fatalf("mirror worker error = %v; a close failure is recorded out of band\noutput:\n%s", err, out)
	}
	assertSyncTraceIncludesCloseError(t, ws, failure)
}

type closeErrorEngines struct {
	mode     engine.Mode
	closeErr error
}

func (e closeErrorEngines) open(ctx context.Context, env environ.Env, stderr io.Writer, mode engine.Mode, databasePath, workspaceID string) (storage.Store, error) {
	store, err := EmbeddedSyncEngines().open(ctx, env, stderr, mode, databasePath, workspaceID)
	if err != nil {
		return store, err
	}
	syncer, err := storage.Sync.Of(store)
	if err != nil {
		return nil, errors.Join(err, store.Close())
	}
	closeErr := e.closeErr
	if mode != e.mode {
		closeErr = nil
	}
	return closeErrorStore{Store: store, Syncer: syncer, closeErr: closeErr}, nil
}

type closeErrorStore struct {
	storage.Store
	storage.Syncer
	closeErr error
}

func (s closeErrorStore) Close() error {
	return errors.Join(s.Store.Close(), s.closeErr)
}

func assertSyncTraceIncludesCloseError(t *testing.T, ws workspace.Info, failure error) {
	t.Helper()
	for _, trace := range readSyncTraces(t, ws) {
		if trace.Status == "error" && strings.Contains(trace.Reason, failure.Error()) {
			return
		}
	}
	t.Fatalf("sync trace does not report close failure %q: %+v", failure, readSyncTraces(t, ws))
}
