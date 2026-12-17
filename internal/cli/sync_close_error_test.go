package cli

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/engine"
	"github.com/promptctl/links-issue-tracker/internal/environ"
	"github.com/promptctl/links-issue-tracker/internal/storage"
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

func TestMirrorSeparatesTransferFromCloneClose(t *testing.T) {
	t.Parallel()
	setRunEnv(t, debugSyncBranchEnvVar, "")
	_, _, consumer, ws, _ := twoClonesOverOneDoltRemote(t)
	head, _ := syncHeadAndBranch(t, consumer)
	closeErr := errors.New("clone session close failed")
	for _, tc := range []struct {
		name, status, decision string
		pushErr                error
	}{
		{"landed", "ok", pushDecisionPushed, nil},
		{"refused", "error", pushDecisionError, errors.New("transfer failed")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := map[string]bool{}
			for _, trace := range readSyncTraces(t, ws) {
				before[trace.ID] = true
			}
			engines := scriptedEnginesIn(t, consumer, syncScript{}, syncScript{
				push:        storage.SyncPushResult{Head: head},
				mirrorHolds: true,
				pushErr:     tc.pushErr,
				closeErr:    closeErr,
			})
			if out, err := runWorkerOn(t, consumer, engines, backgroundMirrorSubcommand); err != nil {
				t.Fatalf("mirror worker error = %v, want failures recorded out of band\n%s", err, out)
			}
			var traces []syncTraceRecord
			for _, trace := range readSyncTraces(t, ws) {
				if !before[trace.ID] && strings.HasPrefix(trace.Command, "lit sync push") {
					traces = append(traces, trace)
				}
			}
			if len(traces) != 2 {
				t.Fatalf("want one transfer and one close, got %+v", traces)
			}
			transfer := traceAtStage(t, traces, "lit sync push --remote origin", "transfer", tc.status)
			closeTrace := traceAtStage(t, traces, "lit sync push", "close", "error")
			if !strings.Contains(closeTrace.Reason, closeErr.Error()) || (tc.pushErr != nil && !strings.Contains(transfer.Reason, tc.pushErr.Error())) {
				t.Errorf("failure reasons attributed to the wrong stages: %+v", traces)
			}

			marker, _, ok := lastPushOutcome(testStderr(t), ws, time.Now())
			if !ok || marker.Decision != tc.decision || marker.Reason != transfer.Reason || marker.Remote != "origin" || marker.Branch != "master" {
				t.Errorf("push marker = %+v, present = %v, want %s at origin/master", marker, ok, tc.decision)
			}
			attempts := lastEvent(t).Occurrences["push.outcomes"]
			if len(attempts) != 1 {
				t.Fatalf("push.outcomes = %v, want one attempt", attempts)
			}
			event, ok := attempts[0].(map[string]any)
			if !ok || event["push.decision"] != tc.decision || event["push.reason"] != transfer.Reason {
				t.Errorf("push.outcomes = %v, want only the transfer result", attempts)
			}
		})
	}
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

func traceAtStage(t *testing.T, traces []syncTraceRecord, command, stage, status string) syncTraceRecord {
	t.Helper()
	for _, trace := range traces {
		if trace.Command == command && trace.Metadata["stage"] == stage && trace.Status == status {
			return trace
		}
	}
	t.Fatalf("no trace for %q stage %q status %q in %+v", command, stage, status, traces)
	return syncTraceRecord{}
}
