package cli

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/merge"
	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/workspace"
	"github.com/promptctl/links-issue-tracker/internal/workspace/workspacetest"
)

// settledEngine offers sync and reconcile, and every reconcile settles on
// result.
type settledEngine struct {
	syncOnlyEngine
	result storage.SyncReconcileResult
}

func (e settledEngine) SyncReconcile(context.Context, storage.RemoteName, string) (storage.SyncReconcileResult, error) {
	return e.result, nil
}

func (e settledEngine) SyncReconcileCombine(context.Context, storage.RemoteName, string) (storage.SyncReconcileResult, error) {
	return e.result, nil
}

func (e settledEngine) SyncReconcileResolved(context.Context, storage.RemoteName, string, []merge.ProseResolution, string) (storage.SyncReconcileResult, error) {
	return e.result, nil
}

func (e settledEngine) SyncResolveUnrelated(context.Context, storage.RemoteName, string, storage.UnrelatedResolution, string) (storage.SyncReconcileResult, error) {
	return e.result, nil
}

func (e settledEngine) SyncResetToRemoteHead(context.Context, storage.RemoteName, string) error {
	return errors.New("settledEngine settles every reconcile; it resets nothing")
}

// writerRecordTraced is the writer_record value ws's sync traces record,
// failing the test unless exactly one trace records one.
func writerRecordTraced(t *testing.T, ws workspace.Info) string {
	t.Helper()
	var traced []string
	for _, record := range readSyncTraces(t, ws) {
		if value, ok := record.Metadata["writer_record"]; ok {
			traced = append(traced, value)
		}
	}
	if len(traced) != 1 {
		t.Fatalf("traces record writer_record %v, want it once", traced)
	}
	return traced[0]
}

// Every reconcile's trace records what its marker did with this checkout's
// writer record entry, each outcome under its own name: the automatic
// receive's, `lit sync reconcile`'s and a take's.
func TestEveryReconcileTraceRecordsTheWriterRecord(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	reporters := map[string]func(t *testing.T, ws workspace.Info, recorded storage.WriterRecordOutcome){
		"automatic receive": func(t *testing.T, ws workspace.Info, recorded storage.WriterRecordOutcome) {
			engine := settledEngine{result: storage.SyncReconcileResult{State: storage.SyncReconcileLinearized, WriterRecord: recorded}}
			if _, err := performInlineReconcile(ctx, testStderr(t), runEnv(t), syncSession{engine: engine}, ws, remoteName(t, "origin"), "master"); err != nil {
				t.Fatalf("performInlineReconcile = %v", err)
			}
		},
		"lit sync reconcile": func(t *testing.T, ws workspace.Info, recorded storage.WriterRecordOutcome) {
			result := storage.SyncReconcileResult{State: storage.SyncReconcileLinearized, WriterRecord: recorded}
			if err := reportReconcileResult(ctx, testStderr(t), runEnv(t), io.Discard, ws, ownerOf(t, ""), "lit sync reconcile", remoteName(t, "origin"), "master", result, false); err != nil {
				t.Fatalf("reportReconcileResult = %v", err)
			}
		},
		"take": func(t *testing.T, ws workspace.Info, recorded storage.WriterRecordOutcome) {
			result := storage.SyncReconcileResult{State: storage.SyncReconcileTookLocal, Unrelated: &storage.UnrelatedInventory{}, WriterRecord: recorded}
			if err := reportTakeOutcome(testStderr(t), runEnv(t), io.Discard, ws, "lit sync reconcile take-local", remoteName(t, "origin"), "master", result); err != nil {
				t.Fatalf("reportTakeOutcome = %v", err)
			}
		},
	}
	outcomes := map[storage.WriterRecordOutcome]string{
		storage.WriterRecordNotReached: "not_reached",
		storage.WriterRecordCurrent:    "current",
		storage.WriterRecordWritten:    "written",
		storage.WriterRecordReplaced:   "replaced_malformed",
	}
	for name, report := range reporters {
		for recorded, want := range outcomes {
			t.Run(name+"/"+want, func(t *testing.T) {
				t.Parallel()
				ws := workspacetest.New(t, runEnv(t))
				report(t, ws, recorded)
				if got := writerRecordTraced(t, ws); got != want {
					t.Fatalf("writer_record = %q, want %q", got, want)
				}
			})
		}
	}
}

// A pull that reconciles records what it did with this checkout's writer
// record entry: written while the remote lacks it, current once this
// checkout's push has put it there current.
func TestAPullTracesWhetherItCarriedTheWriterRecord(t *testing.T) {
	_, producer, consumer, ws, epicID := twoClonesOverOneDoltRemote(t)
	runCLIInDir(t, consumer, "sync", "pull")
	for _, want := range []string{"written", "current"} {
		runCLIInDir(t, producer, "new", "--title", "producer-"+want, "--topic", "demo", "--type", "task", "--parent", epicID)
		runCLIInDir(t, producer, "sync", "push")
		runCLIInDir(t, consumer, "new", "--title", "consumer-"+want, "--topic", "demo", "--type", "task", "--parent", epicID)
		before := len(readSyncTraces(t, ws))
		runCLIInDir(t, consumer, "sync", "pull")
		var pulls []syncTraceRecord
		for _, record := range readSyncTraces(t, ws)[before:] {
			if record.Command == "lit sync pull" {
				pulls = append(pulls, record)
			}
		}
		if len(pulls) != 1 || pulls[0].Decision != string(storage.SyncPullLinearized) || pulls[0].Metadata["writer_record"] != want {
			t.Fatalf("pull traces = %+v, want one linearized pull with writer_record=%s", pulls, want)
		}
		runCLIInDir(t, consumer, "sync", "push")
		runCLIInDir(t, producer, "sync", "pull")
	}
}
