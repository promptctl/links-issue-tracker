package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/workspace"
	"github.com/promptctl/links-issue-tracker/internal/workspace/workspacetest"
)

// TestMirrorCycleSweepsADeadMirrorsClone pins the residue contract: a clone a
// crashed mirror left behind is collected by the next cycle before it takes
// its own, and nothing of either survives the cycle — the next mirror trips on
// nothing. It also pins the healthy cycle's log shape, which is the record a
// field check reads: each hold on the live store reports its own elapsed
// time, and the cycle end carries the phases apart. The clone's push is
// scripted to land the live store's head, an up-to-date push, so the cycle
// records it; the clone's open is the real engine's.
func TestMirrorCycleSweepsADeadMirrorsClone(t *testing.T) {
	t.Parallel()
	r, _ := newSharedCheckouts(t)
	ws := workspacetest.Resolved(t, runEnv(t), r.alpha)
	corpse := filepath.Join(mirrorCloneBase(ws), "1", "dolt")
	if err := os.MkdirAll(corpse, 0o755); err != nil {
		t.Fatalf("plant a dead mirror's clone: %v", err)
	}
	if err := os.WriteFile(filepath.Join(corpse, "residue"), []byte("x"), 0o644); err != nil {
		t.Fatalf("plant residue: %v", err)
	}
	head, _ := syncHeadAndBranch(t, r.alpha)
	engines := scriptedEnginesIn(t, r.alpha, syncScript{}, syncScript{push: storage.SyncPushResult{Head: head}})

	out, err := runWorkerOn(t, r.alpha, engines, backgroundMirrorSubcommand)
	if err != nil {
		t.Fatalf("mirror cycle: %v\noutput:\n%s", err, out)
	}
	if !strings.Contains(out, "attempted=true push_deadline_cut=false") {
		t.Fatalf("the cycle did not push healthily:\noutput:\n%s", out)
	}
	assertNoMirrorClone(t, ws)
	for _, want := range []string{
		"mirror hold released step=clone elapsed=",
		"mirror hold released step=record elapsed=",
		" hold=", " record=", " open=", " push=", " elapsed=",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("cycle log lacks %q — the field check reads the holds' elapsed= off this log:\noutput:\n%s", want, out)
		}
	}
	// open= is the clone engine's open and push= the whole span that holds
	// it, the push after it and the close, both read from the span's one
	// start (pushSpan), so the open is a share of push= at any speed.
	if open, push := cycleEndDuration(t, out, "open"), cycleEndDuration(t, out, "push"); open < 0 || open > push {
		t.Fatalf("open=%s is not a share of push=%s:\noutput:\n%s", open, push, out)
	}
}

// TestAPushSpanReadsTheOpenAndThePushFromOneStart pins what the cycle-end
// line's two phases mean: open= runs from the span's start to the clone
// session's open, and push= from the same start to its close.
func TestAPushSpanReadsTheOpenAndThePushFromOneStart(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	span := pushSpan{start: start, opened: start.Add(3 * time.Millisecond), closed: start.Add(10 * time.Millisecond)}
	if open, push := span.open(), span.push(); open != 3*time.Millisecond || push != 10*time.Millisecond {
		t.Fatalf("open=%s push=%s; want the open's 3ms and the whole session's 10ms, both from the span's start", open, push)
	}
}

// cycleEndDuration reads one duration field off the log's cycle-end line.
func cycleEndDuration(t *testing.T, log, field string) time.Duration {
	t.Helper()
	for _, line := range strings.Split(log, "\n") {
		if !strings.Contains(line, "mirror cycle end ") {
			continue
		}
		for _, tok := range strings.Fields(line) {
			if value, ok := strings.CutPrefix(tok, field+"="); ok {
				d, err := time.ParseDuration(value)
				if err != nil {
					t.Fatalf("cycle end %s=%q is not a duration: %v", field, value, err)
				}
				return d
			}
		}
	}
	t.Fatalf("no cycle-end line carries %s=:\n%s", field, log)
	return 0
}

// assertNoMirrorClone pins that no clone survives a cycle: the base directory
// is absent or holds nothing.
func assertNoMirrorClone(t *testing.T, ws workspace.Info) {
	t.Helper()
	entries, err := os.ReadDir(mirrorCloneBase(ws))
	if err != nil && os.IsNotExist(err) {
		return
	}
	if err != nil {
		t.Fatalf("read mirror clone base: %v", err)
	}
	if len(entries) != 0 {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("a mirror clone survived the cycle: %v", names)
	}
}
