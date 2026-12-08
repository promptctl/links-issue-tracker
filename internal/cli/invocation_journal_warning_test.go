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

	"github.com/dolthub/dolt/go/store/chunks"
	"github.com/dolthub/dolt/go/store/nbs"
	"github.com/sirupsen/logrus"

	"github.com/promptctl/links-issue-tracker/internal/store"
	"github.com/promptctl/links-issue-tracker/internal/telemetry"
	"github.com/promptctl/links-issue-tracker/internal/workspace/workspacetest"
)

// journalWarning is one dolt.journal_warnings occurrence, as the events file
// holds it.
type journalWarning struct {
	Store string `json:"dolt.journal_warning.store"`
	Error string `json:"dolt.journal_warning.error"`
}

// A read whose store passed over a journal index it could not read, and read
// the whole journal instead, says so on its event, naming the store: the
// warning Dolt reported is a dolt.journal_warnings occurrence, and it does not
// reach stderr through Dolt's logger. [LAW:nothing-unseen]
func TestAReadThatPassedOverTheJournalIndexSaysSoOnItsEvent(t *testing.T) {
	isolateEvents(t)
	repo := newInitTestRepo(t)
	newEpicInDir(t, repo, "Indexed epic")
	noms := nomsDir(t, repo)
	corruptMidFile(t, filepath.Join(noms, "journal.idx"))
	logged := captureDoltLogger(t)

	out := runCLIInDir(t, repo, "ls")

	requireJournalWarning(t, "lit ls", noms, "rebuilding from journal", logged, out)
}

// A write whose store recovered a journal tail an interrupted write left, one
// no record parser accepts, says so on its event the same way.
func TestAWriteThatRecoveredAJournalTailSaysSoOnItsEvent(t *testing.T) {
	isolateEvents(t)
	repo := newInitTestRepo(t)
	epic := newEpicInDir(t, repo, "Torn epic")
	noms := nomsDir(t, repo)
	appendUnparseableTail(t, filepath.Join(noms, chunks.JournalFileID))
	logged := captureDoltLogger(t)

	out := runCLIInDir(t, repo, "new", "--title", "after the tear", "--topic", "demo", "--type", "task", "--parent", epic)

	requireJournalWarning(t, "lit new", noms, "invalid journal record length", logged, out)
}

// A write whose store's journal holds no root record, the journal a process
// left when it died after a DOLT_GC between recreating the journal and recording
// the store's root in it, keeps every ticket the store held and says so on its
// event.
func TestAWriteThatMetAJournalHoldingNoRootRecordSaysSoOnItsEvent(t *testing.T) {
	isolateEvents(t)
	repo := newInitTestRepo(t)
	epic := newEpicInDir(t, repo, "Compacted epic")
	runCLIInDir(t, repo, "sync", "compact")
	noms := nomsDir(t, repo)
	if manifestNamesJournal(t, noms) {
		t.Fatal("the manifest lit sync compact left names the journal; the test needs a DOLT_GC's, which names none")
	}
	for _, name := range []string{chunks.JournalFileID, "journal.idx"} {
		if _, err := os.Stat(filepath.Join(noms, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s after lit sync compact: %v; a DOLT_GC deletes it", name, err)
		}
	}
	emptyJournal(t, noms)
	logged := captureDoltLogger(t)

	out := runCLIInDir(t, repo, "new", "--title", "after the crash", "--topic", "demo", "--type", "task", "--parent", epic)

	requireJournalWarning(t, "lit new", noms, "holds no root record: the store opens at its manifest's root", logged, out)
	listed := runCLIInDir(t, repo, "ls")
	for _, title := range []string{"Compacted epic", "after the crash"} {
		if !strings.Contains(listed, title) {
			t.Errorf("lit ls after the open of a journal holding no root record lists no %q:\n%s", title, listed)
		}
	}
}

// A store whose journal lost every record, or whose journal file is gone,
// while its manifest still names the journal holds no chunk for the manifest's
// root: a read and a write each fail naming the journal, on
// store_root_missing's exit, and leave the manifest as it was.
// [LAW:no-silent-failure]
func TestAStoreWhoseJournalLostItsRecordsIsRefusedByName(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		lose func(t *testing.T, noms string)
	}{
		{"emptied", emptyJournal},
		{"deleted", func(t *testing.T, noms string) {
			if err := os.Remove(filepath.Join(noms, chunks.JournalFileID)); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			isolateEvents(t)
			repo := newInitTestRepo(t)
			newEpicInDir(t, repo, "Lost epic")
			noms := nomsDir(t, repo)
			if !manifestNamesJournal(t, noms) {
				t.Fatal("the manifest names no journal; the test needs one whose root only the journal holds")
			}
			tc.lose(t, noms)
			manifest := filepath.Join(noms, "manifest")
			before, err := os.ReadFile(manifest)
			if err != nil {
				t.Fatal(err)
			}

			journal := filepath.Join(noms, chunks.JournalFileID)
			for _, args := range [][]string{{"ls"}, {"new", "--title", "never lands", "--topic", "demo", "--type", "task"}} {
				out, err := runCLIInDirAllowError(t, repo, args...)
				if err == nil || !strings.Contains(err.Error(), "chunk journal "+journal+" holds no root record and the store holds no chunk for its manifest's root") {
					t.Errorf("lit %s = %v (output %q), want the refusal naming %s", args[0], err, out, journal)
				}
				ev := lastEvent(t)
				if ev.ExitCode != ExitCorruption || ev.Reason != reasonStoreRootMissing.String() {
					t.Errorf("lit %s event = exit %d reason %q, want exit %d reason %q", args[0], ev.ExitCode, ev.Reason, ExitCorruption, reasonStoreRootMissing)
				}
				after, err := os.ReadFile(manifest)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(before, after) {
					t.Errorf("lit %s rewrote the manifest", args[0])
				}
			}
		})
	}
}

// The way out store_root_missing's remediation names works on the store it
// refuses. `lit snapshots new` copies nothing, since the copy would put the
// damage back on restore; `lit snapshots list` and `lit snapshots restore` put
// back a snapshot taken before the damage, with every ticket it held.
func TestTheSnapshotRestoreAStoreRootRefusalNamesRecoversTheStore(t *testing.T) {
	t.Parallel()
	isolateEvents(t)
	repo := newInitTestRepo(t)
	newEpicInDir(t, repo, "Kept epic")
	taken := strings.Fields(runCLIInDir(t, repo, "snapshots", "new", "--label", "before"))[0]
	emptyJournal(t, nomsDir(t, repo))
	listed := runCLIInDir(t, repo, "snapshots", "list")
	if !strings.Contains(listed, taken) {
		t.Fatalf("lit snapshots list on the damaged store does not name %s:\n%s", taken, listed)
	}

	out, err := runCLIInDirAllowError(t, repo, "snapshots", "new", "--label", "after")
	if ev := lastEvent(t); err == nil || ev.ExitCode != ExitCorruption || ev.Reason != reasonStoreRootMissing.String() {
		t.Errorf("lit snapshots new on the damaged store = %v, event exit %d reason %q (output %q), want reason %q", err, ev.ExitCode, ev.Reason, out, reasonStoreRootMissing)
	}
	if after := runCLIInDir(t, repo, "snapshots", "list"); after != listed {
		t.Errorf("lit snapshots new on the damaged store changed the snapshots:\nbefore:\n%s\nafter:\n%s", listed, after)
	}

	runCLIInDir(t, repo, "snapshots", "restore", taken)
	if tickets := runCLIInDir(t, repo, "ls"); !strings.Contains(tickets, "Kept epic") {
		t.Errorf("lit ls after restoring %s lists no Kept epic:\n%s", taken, tickets)
	}
}

// emptyJournal leaves the chunk journal of the store at noms an empty file,
// creating it where there is none.
func emptyJournal(t *testing.T, noms string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(noms, chunks.JournalFileID), nil, 0o644); err != nil {
		t.Fatal(err)
	}
}

// manifestNamesJournal reports whether the manifest of the store at noms names
// the chunk journal among its table files.
func manifestNamesJournal(t *testing.T, noms string) bool {
	t.Helper()
	f, err := os.Open(filepath.Join(noms, "manifest"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	info, err := nbs.ParseManifest(f)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < info.NumTableSpecs(); i++ {
		if info.GetTableSpecInfo(i).GetName() == chunks.JournalFileID {
			return true
		}
	}
	return false
}

// nomsDir is the noms directory of the workspace store at repo, where Dolt
// keeps its chunk journal and journal.idx.
func nomsDir(t *testing.T, repo string) string {
	t.Helper()
	ws := workspacetest.Resolved(t, runEnv(t), repo)
	return filepath.Dir(store.DoltJournalLockPath(ws.DatabasePath))
}

// captureDoltLogger sends Dolt's logger, logrus's standard one, to a buffer
// for the rest of the test. The logger is the process's, so a test that calls
// it does not run in parallel: Go runs every sequential top-level test before
// it resumes the parallel ones, and no other test logs into the buffer.
func captureDoltLogger(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logged bytes.Buffer
	prev := logrus.StandardLogger().Out
	logrus.SetOutput(&logged)
	t.Cleanup(func() { logrus.SetOutput(prev) })
	return &logged
}

// requireJournalWarning fails unless the last event is command's, and carries
// a dolt.journal_warnings occurrence from the store at noms whose error holds
// want, which neither Dolt's logger nor the command's output, stdout and stderr
// together, carried.
func requireJournalWarning(t *testing.T, command, noms, want string, logged *bytes.Buffer, out string) {
	t.Helper()
	ev := lastEvent(t)
	if ev.Event != command {
		t.Fatalf("last event = %q, want %s", ev.Event, command)
	}
	raw, err := json.Marshal(ev.Occurrences["dolt.journal_warnings"])
	if err != nil {
		t.Fatal(err)
	}
	var warnings []journalWarning
	if err := json.Unmarshal(raw, &warnings); err != nil {
		t.Fatalf("dolt.journal_warnings = %s, want entries naming a store and an error: %v", raw, err)
	}
	found := false
	for _, w := range warnings {
		found = found || (w.Store == noms && strings.Contains(w.Error, want))
	}
	if !found {
		t.Fatalf("dolt.journal_warnings = %s, want one from %s holding %q", raw, noms, want)
	}
	if strings.Contains(logged.String(), want) {
		t.Fatalf("Dolt's logger wrote %q; the warning belongs on the event alone", logged.String())
	}
	if strings.Contains(out, want) {
		t.Fatalf("%s wrote %q; the warning belongs on the event alone", command, out)
	}
}

// corruptMidFile overwrites 64 bytes in the middle of path, the way a torn
// write leaves a file no reader can parse.
func corruptMidFile(t *testing.T, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() < 128 {
		t.Fatalf("%s holds %d bytes; the test needs an index with records to corrupt", path, info.Size())
	}
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteAt(bytes.Repeat([]byte{0xA5}, 64), info.Size()/2); err != nil {
		t.Fatal(err)
	}
}

// appendUnparseableTail appends eight 0xFF bytes to path: a record length past
// the journal's maximum, the tail an interrupted write leaves.
func appendUnparseableTail(t *testing.T, path string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(bytes.Repeat([]byte{0xFF}, 8)); err != nil {
		t.Fatal(err)
	}
}

// An invocation that met nothing Dolt observes says so for each observer:
// git.cancels, git.gc_failures and dolt.journal_warnings are [], not absent.
func TestAnInvocationThatMetNoneRecordsEmptyObservations(t *testing.T) {
	t.Parallel()
	recorder := telemetry.Begin(telemetry.Event{})
	invocationContext(context.Background(), recorder)
	line, err := telemetry.Line(recorder.Finish(telemetry.End{At: time.Now()}))
	if err != nil {
		t.Fatal(err)
	}
	var ev struct {
		Occurrences map[string]json.RawMessage `json:"occurrences"`
	}
	if err := json.Unmarshal(line, &ev); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"git.cancels", "git.gc_failures", "dolt.journal_warnings"} {
		if got := string(ev.Occurrences[key]); got != "[]" {
			t.Errorf("%s = %q, want []", key, got)
		}
	}
}
