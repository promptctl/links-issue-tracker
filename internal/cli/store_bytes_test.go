package cli

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/engine"
	"github.com/promptctl/links-issue-tracker/internal/telemetry"
	"github.com/promptctl/links-issue-tracker/internal/workspace"
	"github.com/promptctl/links-issue-tracker/internal/workspace/workspacetest"
)

var numberedBacklogRow = regexp.MustCompile(`(?m)^\s*\d+\. `)

// A command's event says how long it ran by the wall clock, measured from
// outside it, and what it ran over: the store's size on disk and the rows the
// view gathered. The clock is held to the right order of magnitude, so a clock
// started late (after the store open, say) or stopped early fails here, where
// a non-negative check would pass it.
func TestAnInvocationsDurationIsItsWallClock(t *testing.T) {
	t.Parallel()
	isolateEvents(t)
	repo := newInitTestRepo(t)
	epic := newEpicInDir(t, repo, "Measured epic")
	for _, title := range []string{"first", "second", "third"} {
		runCLIInDir(t, repo, "new", "--title", title, "--topic", "demo", "--type", "task", "--parent", epic)
	}

	began := time.Now()
	out := runCLIInDir(t, repo, "backlog")
	measured := time.Since(began).Milliseconds()

	ev := lastEvent(t)
	if ev.Event != "lit backlog" {
		t.Fatalf("last event = %q, want lit backlog", ev.Event)
	}
	if ev.DurationMS <= 0 || ev.DurationMS > measured || ev.DurationMS*2 < measured {
		t.Fatalf("duration_ms = %d against a measured %dms; want it within (measured/2, measured]", ev.DurationMS, measured)
	}
	printed := len(numberedBacklogRow.FindAllString(out, -1))
	if printed == 0 {
		t.Fatalf("backlog printed no rows:\n%s", out)
	}
	if got := writtenEvent(t, ev).Counts["backlog.rows_gathered"]; got != printed {
		t.Errorf("backlog.rows_gathered = %d, want the %d rows a backlog narrowed by nothing printed", got, printed)
	}
	// The read the view was drawn from held every issue: the epic and its three.
	if got := writtenEvent(t, ev).Counts["backlog.issues_read"]; got != 4 {
		t.Errorf("backlog.issues_read = %d, want the store's 4 issues", got)
	}
	assertStoreMeasured(t, ev)
}

// Every seam that runs a command against a store records that store's size:
// the sync family's, and `ls --at`'s, whose store is the one --at names.
func TestEveryStoreSeamRecordsTheStoresSize(t *testing.T) {
	t.Parallel()
	t.Run("sync", func(t *testing.T) {
		isolateEvents(t)
		repo := newInitTestRepo(t)
		runCLIInDir(t, repo, "sync", "status")
		ev := lastEvent(t)
		if ev.Event != "lit sync status" {
			t.Fatalf("last event = %q, want lit sync status", ev.Event)
		}
		assertStoreMeasured(t, ev)
	})
	// The automatic receive fetches through a clone and lands on the live
	// store; what it records is the workspace's store, read once.
	t.Run("automatic receive", func(t *testing.T) {
		isolateEvents(t)
		_, producer, consumer, _, epicID := twoClonesOverOneDoltRemote(t)
		runCLIInDir(t, producer, "new", "--title", "second-ticket", "--topic", "demo", "--type", "task", "--parent", epicID)
		runCLIInDir(t, producer, "sync", "push")
		runWorkerInDir(t, consumer, backgroundReceiveSubcommand)
		ev := lastEvent(t)
		if ev.Event != "lit "+backgroundReceiveSubcommand {
			t.Fatalf("last event = %q, want the receive worker's", ev.Event)
		}
		assertStoreMeasured(t, ev)
		ws := workspacetest.Resolved(t, runEnv(t), consumer)
		want, err := engine.ChunkStoreBytes(ws.DatabasePath)
		if err != nil {
			t.Fatal(err)
		}
		if got := writtenFacts(t, ev)["store.chunk_store_bytes"]; got != float64(want) {
			t.Errorf("store.chunk_store_bytes = %v, want %v: the workspace store's own size", got, want)
		}
	})
	t.Run("ls --at", func(t *testing.T) {
		isolateEvents(t)
		storeDir, _ := foreignStore(t, "ws-foreign", "proj")
		runCLIInDir(t, t.TempDir(), "ls", "--at", storeDir)
		ev := lastEvent(t)
		if ev.Event != "lit ls" {
			t.Fatalf("last event = %q, want lit ls", ev.Event)
		}
		assertStoreMeasured(t, ev)
		want, err := engine.ChunkStoreBytes(workspace.LocationFromStorageDir(storeDir).DatabasePath)
		if err != nil {
			t.Fatal(err)
		}
		if got := writtenFacts(t, ev)["store.chunk_store_bytes"]; got != float64(want) {
			t.Errorf("store.chunk_store_bytes = %v, want %v: the --at store's own size", got, want)
		}
	})
}

// A reading that fails is recorded as null bytes beside its reason, never as a
// store of 0 bytes: a store with no chunk store, and one whose chunk store
// cannot be read.
func TestAFailedStoreReadingIsNullBytesAndItsReason(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root reads a directory whatever its mode")
	}
	unreadable := t.TempDir()
	noms := filepath.Join(unreadable, "links", ".dolt", "noms")
	if err := os.MkdirAll(filepath.Join(noms, "oldgen"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(noms, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(noms, 0o755) })

	for name, root := range map[string]string{
		"absent":     filepath.Join(t.TempDir(), "dolt"),
		"unreadable": unreadable,
	} {
		t.Run(name, func(t *testing.T) {
			recorder := telemetry.Begin(telemetry.Event{})
			recordStoreBytes(telemetry.With(context.Background(), recorder), root)
			facts := writtenFacts(t, recorder.Finish(telemetry.End{At: time.Now()}))
			if got, ok := facts["store.chunk_store_bytes"]; !ok || got != nil {
				t.Errorf("store.chunk_store_bytes = %#v (present %v), want null", got, ok)
			}
			if got, _ := facts["store.chunk_store_bytes_error"].(string); got == "" {
				t.Errorf("store.chunk_store_bytes_error = %#v, want the reading's reason", facts["store.chunk_store_bytes_error"])
			}
		})
	}
}

// assertStoreMeasured holds an event to a successful store reading: a size
// above zero and no error.
func assertStoreMeasured(t *testing.T, ev telemetry.Event) {
	t.Helper()
	facts := writtenFacts(t, ev)
	if got, _ := facts["store.chunk_store_bytes"].(float64); got <= 0 {
		t.Errorf("store.chunk_store_bytes = %#v, want a size above zero", facts["store.chunk_store_bytes"])
	}
	if got, ok := facts["store.chunk_store_bytes_error"]; !ok || got != nil {
		t.Errorf("store.chunk_store_bytes_error = %#v (present %v), want null", got, ok)
	}
}
