package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/deadline"
	"github.com/promptctl/links-issue-tracker/internal/engine"
	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/suiteenv"
	"github.com/promptctl/links-issue-tracker/internal/workspace"
	"github.com/promptctl/links-issue-tracker/internal/workspace/workspacetest"
)

// The backstop runs after mutating commands, so what keeps it off every
// command's latency path is the probe interval — without it, every mutation
// would pay an engine open to ask a question whose answer is almost always
// "nothing is due". A fresh marker must block; an aged one must allow.
func TestCompactProbeIntervalGatesTheBackstop(t *testing.T) {
	t.Parallel()
	ws := workspacetest.New(t, runEnv(t))
	now := time.Now()

	if !shouldRunNow(compactMarkerPath(ws), now, compactProbeInterval) {
		t.Fatal("a workspace that has never been probed must be allowed to probe")
	}

	if err := markRunAttempt(ws, compactMarkerPath(ws)); err != nil {
		t.Fatalf("markRunAttempt error = %v", err)
	}
	if _, err := os.Stat(compactMarkerPath(ws)); err != nil {
		t.Fatalf("marker not created: %v", err)
	}

	if shouldRunNow(compactMarkerPath(ws), now.Add(time.Second), compactProbeInterval) {
		t.Fatal("a probe inside the interval must be blocked; otherwise every mutation opens an engine")
	}
	if !shouldRunNow(compactMarkerPath(ws), now.Add(compactProbeInterval+time.Second), compactProbeInterval) {
		t.Fatal("a probe past the interval must be allowed; otherwise the store stops being maintained")
	}
}

// The marker is written BEFORE the pass, not after, which is what bounds a
// store that fails every attempt to one try per interval rather than one per
// command. A marker written only on success would leave a broken store stalling
// every mutation forever.
func TestCompactMarkerIsDistinctFromTheReceiveMarker(t *testing.T) {
	t.Parallel()
	ws := workspacetest.New(t, runEnv(t))

	if compactMarkerPath(ws) == receiveMarkerPath(ws) {
		t.Fatal("compaction and receive share a debounce marker; one would silently suppress the other")
	}
}

// The mirror waits a bounded time for its spawning parent to release the
// engine, and that bound must sit above everything the parent legitimately
// schedules after the spawn — the compaction backstop included. A bound inside
// the parent's own tail abandons a mirror that owed a push, for work the parent
// was designed to do.
//
// This asserts the relationship rather than either number, so retuning any term
// stays free and only breaking the ordering fails. [LAW:behavior-not-structure]
func TestMirrorParentWaitExceedsThePostSpawnTail(t *testing.T) {
	t.Parallel()

	for name, d := range map[string]deadline.Deadlines{"shipped": deadline.Shipped(), "suite": suiteenv.Deadlines()} {
		if tail := parentPostSpawnTail(d); tail < d.Compaction() {
			t.Fatalf("%s: the parent's post-spawn tail (%s) omits the compaction deadline (%s); a step that runs after the spawn must be summed into the tail",
				name, tail, d.Compaction())
		}
		if wait, tail := workerParentWait(d), parentPostSpawnTail(d); wait <= tail {
			t.Fatalf("%s: the worker's parent wait (%s) is inside the parent's designed tail (%s); a healthy parent would be abandoned mid-tail",
				name, wait, tail)
		}
	}
}

// compactSyncer answers SyncCompact and nothing else. The interface is embedded
// rather than hand-stubbed so that a handler reaching for any other capability
// panics on the nil call instead of quietly receiving a zero value — the fake
// fails loudly at exactly the point a stub would have lied.
// [LAW:no-silent-failure]
type compactSyncer struct {
	storage.Syncer
	gotMode storage.GCMode
	outcome storage.CompactionOutcome
	// pruned and footprint are the ceiling's half of a maintenance probe;
	// SyncCompact never reports them.
	pruned    []string
	footprint storage.Footprint
	err       error
}

func (s *compactSyncer) SyncCompact(_ context.Context, mode storage.GCMode) (storage.CompactionOutcome, error) {
	s.gotMode = mode
	return s.outcome, s.err
}

// MaintainIfDue answers the backstop from the same configured outcome, so one
// fake serves both compaction entry points and neither can be tested against a
// engine the other never sees.
func (s *compactSyncer) MaintainIfDue(context.Context) (storage.MaintenanceOutcome, error) {
	return storage.MaintenanceOutcome{Compaction: s.outcome, SnapshotsPruned: s.pruned, Footprint: s.footprint}, s.err
}

// refusingWriter is a stdout that has gone away — a closed pipe, a full disk.
type refusingWriter struct{}

func (refusingWriter) Write([]byte) (int, error) { return 0, errors.New("stdout is gone") }

// readSyncTraces returns every sync trace this workspace recorded, so a test can
// assert the durable trail an operator or `lit doctor` would read later rather
// than only the output that scrolled past.
func readSyncTraces(t *testing.T, ws workspace.Info) []syncTraceRecord {
	t.Helper()
	dir := syncTraceDir(ws)
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatalf("read sync trace dir: %v", err)
	}
	records := make([]syncTraceRecord, 0, len(entries))
	for _, entry := range entries {
		payload, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatalf("read trace %s: %v", entry.Name(), err)
		}
		var record syncTraceRecord
		if err := json.Unmarshal(payload, &record); err != nil {
			t.Fatalf("parse trace %s: %v", entry.Name(), err)
		}
		records = append(records, record)
	}
	return records
}

// The depth is the whole point of this command, so the flag that selects it, the
// account it prints, and the record it leaves are its contract. Asserting all
// three together is what makes the handler's behavior visible — the depth alone
// would pass while the operator was told nothing, and the output alone would
// pass while the durable trail stayed empty. [LAW:behavior-not-structure]
func TestRunSyncCompactCarriesTheDepthAndReportsThePass(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		args []string
		want storage.GCMode
	}{
		{"the bare form takes the shallow depth", nil, storage.GCNewGen},
		{"--full reaches the deep one", []string{"--full"}, storage.GCFull},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ws := workspacetest.New(t, runEnv(t))
			syncer := &compactSyncer{outcome: storage.CompactionOutcome{
				Ran: true, Depth: tc.want, Detail: "journal 4.0 KiB -> 0 B",
			}}
			var out bytes.Buffer

			if err := runSyncCompact(t, context.Background(), &out, ws, syncSession{syncer: syncer}, tc.args); err != nil {
				t.Fatalf("runSyncCompact() error = %v", err)
			}

			if syncer.gotMode != tc.want {
				t.Fatalf("engine was asked for depth %v, want %v", syncer.gotMode, tc.want)
			}
			want := "compacted (" + tc.want.String() + "): journal 4.0 KiB -> 0 B\n"
			if out.String() != want {
				t.Fatalf("stdout = %q, want %q", out.String(), want)
			}
			traces := readSyncTraces(t, ws)
			if len(traces) != 1 {
				t.Fatalf("recorded %d traces, want exactly one", len(traces))
			}
			if traces[0].Decision != "compacted" || traces[0].Status != "ok" {
				t.Fatalf("trace = %+v, want a recorded success", traces[0])
			}
			if traces[0].Metadata["depth"] != tc.want.String() {
				t.Fatalf("trace depth = %q, want %q — the trail cannot tell a shallow pass from a deep one without it",
					traces[0].Metadata["depth"], tc.want.String())
			}
			if traces[0].Metadata["detail"] != "journal 4.0 KiB -> 0 B" {
				t.Fatalf("trace detail = %q, want the engine's own account — a scheduled pass may have nobody reading its stdout, leaving this the only record of what it reclaimed",
					traces[0].Metadata["detail"])
			}
		})
	}
}

// Both compaction paths record through one renderer, so the durable trail
// carries a single shape whichever entry point ran; paths spelling their own
// keys would drift, and a reader would have to know which path ran before it
// knew which key to read. Pinning the vocabulary here is what keeps a third
// call site from inventing another spelling. [LAW:one-source-of-truth]
// Both entry points describe a completed pass the same way, and only Command
// says which one ran — otherwise an operator filtering the trail for successful
// compactions would see only one path's half. Asserting both paths in one loop
// is the point: a test that only ever drives one lets the two diverge unseen.
// [LAW:one-source-of-truth]
func TestBothCompactionPathsRecordOneDecision(t *testing.T) {
	t.Parallel()
	outcome := storage.CompactionOutcome{
		Ran: true, Depth: storage.GCNewGen, Detail: "journal 8.0 KiB -> 0 B",
	}

	record := map[string]func(workspace.Info){
		compactTraceCommand: func(ws workspace.Info) {
			maintainThrough(context.Background(), testStderr(t), runEnv(t), ws, &compactSyncer{outcome: outcome})
		},
		syncCompactTraceCommand: func(ws workspace.Info) {
			recordCompactionSuccess(testStderr(t), runEnv(t), ws, syncCompactTraceCommand, outcome)
		},
	}
	for command, recordPass := range record {
		ws := workspacetest.New(t, runEnv(t))
		recordPass(ws)

		traces := readSyncTraces(t, ws)
		if len(traces) != 1 {
			t.Fatalf("%s: recorded %d traces, want exactly one", command, len(traces))
		}
		if traces[0].Decision != "compacted" {
			t.Fatalf("%s: decision = %q, want %q — a trail filtered on one decision must not miss the other path",
				command, traces[0].Decision, "compacted")
		}
		if traces[0].Command != command {
			t.Fatalf("%s: command = %q — Command is the only axis allowed to distinguish the two paths",
				command, traces[0].Command)
		}
		if traces[0].Metadata["depth"] != outcome.Depth.String() {
			t.Fatalf("%s: metadata depth = %q, want %q", command, traces[0].Metadata["depth"], outcome.Depth.String())
		}
		if traces[0].Metadata["detail"] != outcome.Detail {
			t.Fatalf("%s: metadata detail = %q, want %q", command, traces[0].Metadata["detail"], outcome.Detail)
		}
	}
}

func TestCompactionAttemptMetadataRendersOneShapeForEveryPath(t *testing.T) {
	t.Parallel()

	got := compactionAttemptMetadata(storage.CompactionOutcome{
		Ran: true, Depth: storage.GCFull, Detail: "journal 1.0 KiB -> 0 B",
	})
	want := map[string]string{"depth": "full", "detail": "journal 1.0 KiB -> 0 B"}

	if len(got) != len(want) {
		t.Fatalf("metadata = %v, want exactly the keys %v", got, want)
	}
	for key, value := range want {
		if got[key] != value {
			t.Fatalf("metadata[%q] = %q, want %q", key, got[key], value)
		}
	}
}

// A pass that failed has to reach both the caller and the durable trail: the
// exit status is the operator's signal now, the trace is the record later, and a
// failure present in only one of them leaves the other lying.
// [LAW:no-silent-failure]
func TestRunSyncCompactSurfacesAndTracesAFailedPass(t *testing.T) {
	t.Parallel()
	ws := workspacetest.New(t, runEnv(t))
	failure := errors.New("dolt gc: store is read-only")
	var out bytes.Buffer

	// The engine reports the depth it attempted even when the pass failed, which
	// is what a real Store does: compactWithinLock sets it before anything can
	// go wrong. The command does not spell the depth itself, so this is the only
	// place it can come from — and that is the point, since a second spelling
	// would let this vocabulary drift.
	syncer := &compactSyncer{outcome: storage.CompactionOutcome{Depth: storage.GCNewGen}, err: failure}

	err := runSyncCompact(t, context.Background(), &out, ws, syncSession{syncer: syncer}, nil)

	if !errors.Is(err, failure) {
		t.Fatalf("runSyncCompact() error = %v, want the engine's own failure", err)
	}
	if out.Len() != 0 {
		t.Fatalf("stdout = %q, want nothing printed for a pass that never ran", out.String())
	}
	traces := readSyncTraces(t, ws)
	if len(traces) != 1 || traces[0].Status != "error" {
		t.Fatalf("traces = %+v, want exactly one recorded error", traces)
	}
	if traces[0].Reason != failure.Error() {
		t.Fatalf("trace reason = %q, want the engine's message %q", traces[0].Reason, failure.Error())
	}
	if traces[0].Metadata["depth"] != storage.GCNewGen.String() {
		t.Fatalf("failure trace depth = %q, want %q — a scheduled deep pass that keeps failing is indistinguishable from a shallow one unless the record says which was asked for",
			traces[0].Metadata["depth"], storage.GCNewGen.String())
	}
}

// maintainThrough is what the backstop records with, and these are the
// things the durable trail can say about an automatic pass. None is reachable
// from the cadence e2e tests: they drive a fresh workspace whose footprint is
// under every threshold and its ceiling, so MaintainIfDue does nothing there.
// [LAW:behavior-not-structure]
func TestMaintainThroughRecordsEachOutcome(t *testing.T) {
	t.Parallel()

	t.Run("a pass that ran is recorded under the backstop's own name", func(t *testing.T) {
		t.Parallel()
		ws := workspacetest.New(t, runEnv(t))
		syncer := &compactSyncer{outcome: storage.CompactionOutcome{
			Ran: true, Depth: storage.GCFull, Detail: "journal 2.0 KiB -> 0 B",
		}}

		maintainThrough(context.Background(), testStderr(t), runEnv(t), ws, syncer)

		traces := readSyncTraces(t, ws)
		if len(traces) != 1 {
			t.Fatalf("recorded %d traces, want exactly one", len(traces))
		}
		if traces[0].Command != compactTraceCommand {
			t.Fatalf("trace command = %q, want %q — the automatic pass must stay tellable from the one an operator ran",
				traces[0].Command, compactTraceCommand)
		}
		if traces[0].Decision != "compacted" {
			t.Fatalf("trace decision = %q, want %q — the same decision the explicit command records", traces[0].Decision, "compacted")
		}
		if traces[0].Metadata["depth"] != storage.GCFull.String() {
			t.Fatalf("trace depth = %q, want %q", traces[0].Metadata["depth"], storage.GCFull.String())
		}
	})

	t.Run("a declined pass records nothing", func(t *testing.T) {
		t.Parallel()
		ws := workspacetest.New(t, runEnv(t))

		// The zero outcome: nothing was owed, which is the common case on every
		// mutating command. A trace here would be one row per command forever.
		maintainThrough(context.Background(), testStderr(t), runEnv(t), ws, &compactSyncer{})

		if traces := readSyncTraces(t, ws); len(traces) != 0 {
			t.Fatalf("traces = %+v, want none — nothing was owed, and recording that would drown the trail", traces)
		}
	})

	t.Run("an engine failure is recorded", func(t *testing.T) {
		t.Parallel()
		ws := workspacetest.New(t, runEnv(t))
		failure := errors.New("dolt gc: store is read-only")

		maintainThrough(context.Background(), testStderr(t), runEnv(t), ws, &compactSyncer{err: failure})

		traces := readSyncTraces(t, ws)
		if len(traces) != 1 || traces[0].Status != "error" {
			t.Fatalf("traces = %+v, want exactly one recorded error — a backstop that fails on every command must be discoverable", traces)
		}
		if traces[0].Command != compactTraceCommand {
			t.Fatalf("trace command = %q, want %q", traces[0].Command, compactTraceCommand)
		}
	})

	// A due-check whose own measurement fails never reaches a depth, so the
	// trail must say nothing about one. A missing key is recoverable; a
	// fabricated one misleads whoever reads it during an incident.
	t.Run("a failure that never chose a depth records none", func(t *testing.T) {
		t.Parallel()
		ws := workspacetest.New(t, runEnv(t))

		maintainThrough(context.Background(), testStderr(t), runEnv(t), ws,
			&compactSyncer{err: errors.New("measure compaction signals: permission denied")})

		traces := readSyncTraces(t, ws)
		if len(traces) != 1 {
			t.Fatalf("recorded %d traces, want exactly one", len(traces))
		}
		traceAtStage(t, traces, compactTraceCommand, "maintenance", "error")
		if depth, ok := traces[0].Metadata["depth"]; ok {
			t.Fatalf("trace carried depth %q for a pass that never chose one; the trail must not invent a decision", depth)
		}
	})

	// The depth survives a pass that failed before reclaiming anything, which is
	// the diagnostic the whole failure path exists for: an operator scheduling
	// the deep form needs to know which depth keeps failing.
	t.Run("a failure that chose a depth records it without a reclaim", func(t *testing.T) {
		t.Parallel()
		ws := workspacetest.New(t, runEnv(t))

		maintainThrough(context.Background(), testStderr(t), runEnv(t), ws, &compactSyncer{
			outcome: storage.CompactionOutcome{Depth: storage.GCFull},
			err:     errors.New("compact dolt store (full): connection refused"),
		})

		traces := readSyncTraces(t, ws)
		if len(traces) != 1 {
			t.Fatalf("recorded %d traces, want exactly one", len(traces))
		}
		if traces[0].Metadata["depth"] != storage.GCFull.String() {
			t.Fatalf("trace depth = %q, want %q — a failing deep pass must be tellable from a failing shallow one",
				traces[0].Metadata["depth"], storage.GCFull.String())
		}
		if detail, ok := traces[0].Metadata["detail"]; ok {
			t.Fatalf("trace carried detail %q for a pass that never ran; there was no reclaim to describe", detail)
		}
	})

	// The engine's pass completed and the work after it failed, so the store
	// really was rewritten. Recording a bare error here would lose a durable —
	// possibly minutes-long, possibly old-generation-rewriting — side effect
	// behind an unrelated failure.
	t.Run("a pass that ran and then failed is recorded as the rewrite it was", func(t *testing.T) {
		t.Parallel()
		ws := workspacetest.New(t, runEnv(t))

		maintainThrough(context.Background(), testStderr(t), runEnv(t), ws, &compactSyncer{
			outcome: storage.CompactionOutcome{
				Ran: true, Depth: storage.GCFull, Detail: "journal 4.0 MiB -> 0 B, old-generation archives 148 -> 2",
			},
			err: errors.New("reopen dolt: context deadline exceeded"),
		})

		traces := readSyncTraces(t, ws)
		if len(traces) != 1 || traces[0].Status != "error" {
			t.Fatalf("traces = %+v, want exactly one recorded error", traces)
		}
		if traces[0].Metadata["depth"] != storage.GCFull.String() {
			t.Fatalf("trace depth = %q, want %q — the deep pass really ran and the trail is the only place that survives",
				traces[0].Metadata["depth"], storage.GCFull.String())
		}
		if !strings.Contains(traces[0].Metadata["detail"], "148 -> 2") {
			t.Fatalf("trace detail = %q, want the reclaim the completed pass reported", traces[0].Metadata["detail"])
		}
	})
}

func TestBackstopTraceIncludesMaintenanceSessionCloseError(t *testing.T) {
	t.Parallel()
	setRunEnv(t, DisableAutoSyncEnvVar, "0")
	repo := newInitTestRepo(t)
	failure := errors.New("maintenance session close failed")
	if out, err := runCLIOn(t, repo, closeErrorEngines{mode: engine.Maintenance, closeErr: failure}, "",
		"new", "--title", "backstop close probe", "--topic", "demo", "--type", "epic"); err != nil {
		t.Fatalf("write command error = %v\noutput:\n%s", err, out)
	}

	ws := workspacetest.Resolved(t, runEnv(t), repo)
	trace := traceAtStage(t, readSyncTraces(t, ws), compactTraceCommand, "close", "error")
	if !strings.Contains(trace.Reason, failure.Error()) {
		t.Fatalf("backstop close reason = %q, want %q", trace.Reason, failure)
	}
}

// The ceiling's half of a probe reaches the trail too: what retention retired,
// the store's governed bytes against its ceiling, and — the reason a stuck
// store stays discoverable — the part holding the bytes when it is still over.
// A probe within its ceiling that did nothing records nothing.
// [LAW:no-silent-failure]
func TestMaintainThroughRecordsTheCeiling(t *testing.T) {
	t.Parallel()
	footprint := func(chunkStore, snapshots, ceiling int64) storage.Footprint {
		return storage.Footprint{Ceiling: ceiling, Components: []storage.FootprintComponent{
			{Name: "chunk store", Bytes: chunkStore, Governed: true},
			{Name: "automatic snapshots", Bytes: snapshots, Governed: true},
			{Name: "remote cache", Bytes: 1 << 40, Governed: false},
		}}
	}

	t.Run("pruned snapshots are named, with the footprint they left", func(t *testing.T) {
		t.Parallel()
		ws := workspacetest.New(t, runEnv(t))

		maintainThrough(context.Background(), testStderr(t), runEnv(t), ws, &compactSyncer{
			pruned:    []string{"1-pre-reconcile-1", "2-pre-reconcile-2"},
			footprint: footprint(100, 50, 200),
		})

		traces := readSyncTraces(t, ws)
		if len(traces) != 1 {
			t.Fatalf("recorded %d traces, want exactly one", len(traces))
		}
		got := traces[0]
		if got.Decision != "pruned snapshots" {
			t.Fatalf("decision = %q, want %q", got.Decision, "pruned snapshots")
		}
		want := map[string]string{
			"snapshots_pruned": "1-pre-reconcile-1,2-pre-reconcile-2",
			"governed_bytes":   "150",
			"ceiling_bytes":    "200",
		}
		for key, value := range want {
			if got.Metadata[key] != value {
				t.Fatalf("metadata[%q] = %q, want %q (all: %v)", key, got.Metadata[key], value, got.Metadata)
			}
		}
		if over, ok := got.Metadata["over_ceiling"]; ok {
			t.Fatalf("metadata carried over_ceiling %q for a store within its ceiling", over)
		}
	})

	t.Run("a store still over names the part holding the bytes", func(t *testing.T) {
		t.Parallel()
		ws := workspacetest.New(t, runEnv(t))

		maintainThrough(context.Background(), testStderr(t), runEnv(t), ws, &compactSyncer{footprint: footprint(300, 50, 200)})

		traces := readSyncTraces(t, ws)
		if len(traces) != 1 {
			t.Fatalf("recorded %d traces, want exactly one — a store that has stopped shrinking must be discoverable", len(traces))
		}
		if traces[0].Decision != "over ceiling" {
			t.Fatalf("decision = %q, want %q", traces[0].Decision, "over ceiling")
		}
		if got := traces[0].Metadata["over_ceiling"]; got != "chunk store 300" {
			t.Fatalf("over_ceiling = %q, want the largest governed part, %q — the ungoverned remote cache is larger and must not be named", got, "chunk store 300")
		}
	})

	t.Run("a store within its ceiling that did nothing records nothing", func(t *testing.T) {
		t.Parallel()
		ws := workspacetest.New(t, runEnv(t))

		maintainThrough(context.Background(), testStderr(t), runEnv(t), ws, &compactSyncer{footprint: footprint(100, 50, 200)})

		if traces := readSyncTraces(t, ws); len(traces) != 0 {
			t.Fatalf("traces = %+v, want none — every write command would add one", traces)
		}
	})

	t.Run("a failure keeps what the probe still knew", func(t *testing.T) {
		t.Parallel()
		ws := workspacetest.New(t, runEnv(t))

		maintainThrough(context.Background(), testStderr(t), runEnv(t), ws, &compactSyncer{
			pruned: []string{"1-pre-migrate-1"},
			err:    errors.New("remove snapshot: permission denied"),
		})

		traces := readSyncTraces(t, ws)
		if len(traces) != 1 || traces[0].Status != "error" {
			t.Fatalf("traces = %+v, want exactly one recorded error", traces)
		}
		if got := traces[0].Metadata["snapshots_pruned"]; got != "1-pre-migrate-1" {
			t.Fatalf("snapshots_pruned = %q, want the snapshot retired before the failure", got)
		}
		if got, ok := traces[0].Metadata["governed_bytes"]; ok {
			t.Fatalf("governed_bytes = %q for a footprint that was never measured; the trail must not invent one", got)
		}
	})
}

// A store that was compacted but could not say so is not a successful run, so
// the write's failure is the command's. The trace still has to survive it: the
// pass really happened, and the record of it must not depend on stdout still
// being there to hear about it — which is why the trace is written first.
// [LAW:no-silent-failure]
func TestRunSyncCompactFailsWhenItCannotReportThePass(t *testing.T) {
	t.Parallel()
	ws := workspacetest.New(t, runEnv(t))
	syncer := &compactSyncer{outcome: storage.CompactionOutcome{
		Ran: true, Depth: storage.GCNewGen, Detail: "journal 4.0 KiB -> 0 B",
	}}

	err := runSyncCompact(t, context.Background(), refusingWriter{}, ws, syncSession{syncer: syncer}, nil)

	if err == nil {
		t.Fatal("runSyncCompact() = nil against a stdout that refused the write; a compacted store that could not report is not a success")
	}
	traces := readSyncTraces(t, ws)
	if len(traces) != 1 || traces[0].Decision != "compacted" {
		t.Fatalf("traces = %+v, want the pass recorded despite the failed write", traces)
	}
}
