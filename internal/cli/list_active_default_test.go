package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/app"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// runLs drives the shared list logic against the app's store and returns its
// rendered lines. It calls runListWithStore directly (the store-choosing runList
// entrypoint routes cwd-vs-`--at`); these tests exercise the query itself.
func runLs(t *testing.T, ap *app.App, args ...string) string {
	t.Helper()
	var buf bytes.Buffer
	if err := runListWithStore(t, context.Background(), &buf, ap.Store, noReadyPolicy, args); err != nil {
		t.Fatalf("runListWithStore(%v) error = %v", args, err)
	}
	return buf.String()
}

// TestListClosedOnlyFilterIsNotSilentlyEmptied is the kkew.3 acceptance: an
// explicit filter that only matches closed issues (resolution:wontfix) must
// return those issues, not an empty list, while a bare `lit ls` still shows
// only active work. [LAW:no-silent-failure]
func TestListClosedOnlyFilterIsNotSilentlyEmptied(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epic := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("filtering"), Lane: storage.DefaultLane, IssueType: model.TypeEpic, Topic: "filtering"})
	openBug := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("still open"), Lane: storage.DefaultLane, IssueType: model.TypeBug, Topic: "filtering", ParentID: epic.ID})
	wontfixBug := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("declined bug"), Lane: storage.DefaultLane, IssueType: model.TypeBug, Topic: "filtering", ParentID: epic.ID})
	if _, err := h.ap.Store.Apply(h.ctx, wontfixBug.ID, storage.Change{
		Action: model.Close{Outcome: model.Wontfix{}},
		Actor:  "tester",
		Reason: "not doing it",
	}); err != nil {
		t.Fatalf("Apply(close wontfix) error = %v", err)
	}
	ap := h.ap

	// The closed-only filter must surface the wontfix-closed issue.
	got := runLs(t, ap, "--query", "resolution:wontfix")
	if !strings.Contains(got, wontfixBug.ID.Raw()) {
		t.Fatalf("ls --query resolution:wontfix omitted the wontfix issue %q; output:\n%s", wontfixBug.ID, got)
	}
	if strings.Contains(got, openBug.ID.Raw()) {
		t.Fatalf("ls --query resolution:wontfix leaked the open issue %q; output:\n%s", openBug.ID, got)
	}

	// A bare `lit ls` still shows only active work — the wontfix issue is hidden.
	bare := runLs(t, ap)
	if !strings.Contains(bare, openBug.ID.Raw()) {
		t.Fatalf("bare ls omitted the open issue %q; output:\n%s", openBug.ID, bare)
	}
	if strings.Contains(bare, wontfixBug.ID.Raw()) {
		t.Fatalf("bare ls leaked the closed wontfix issue %q; the active-work default must still hide it; output:\n%s", wontfixBug.ID, bare)
	}
}
