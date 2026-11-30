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
// explicit filter that only matches closed issues (resolution=wontfix) must
// return those issues, not an empty list, while a bare `lit ls` still shows
// only active work. [LAW:no-silent-failure]
func TestListClosedOnlyFilterIsNotSilentlyEmptied(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epic := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("filtering"), Lane: storage.SharedLane, IssueType: model.TypeEpic, Topic: "filtering"})
	openBug := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("still open"), Lane: storage.SharedLane, IssueType: model.TypeBug, Topic: "filtering", ParentID: epic.ID})
	wontfixBug := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("declined bug"), Lane: storage.SharedLane, IssueType: model.TypeBug, Topic: "filtering", ParentID: epic.ID})
	if _, err := h.ap.Store.Apply(h.ctx, wontfixBug.ID, storage.Change{
		Action: model.Close{Outcome: model.Wontfix{}},
		Actor:  "tester",
		Reason: "not doing it",
	}); err != nil {
		t.Fatalf("Apply(close wontfix) error = %v", err)
	}
	ap := h.ap

	// The closed-only filter must surface the wontfix-closed issue.
	got := runLs(t, ap, "--query", "resolution=wontfix")
	if !strings.Contains(got, wontfixBug.ID.Raw()) {
		t.Fatalf("ls --query resolution=wontfix omitted the wontfix issue %q; output:\n%s", wontfixBug.ID, got)
	}
	if strings.Contains(got, openBug.ID.Raw()) {
		t.Fatalf("ls --query resolution=wontfix leaked the open issue %q; output:\n%s", openBug.ID, got)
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

// A listing runs its --query, whose printed default is the work still to do,
// and every other flag narrows that query: a flag never lists an issue its
// query would not. A --query given replaces the default and is read as
// written, so a selector reaching closed issues through a path, a count or a
// field only closed issues hold lists them; --status states the states in place
// of the default; and an empty --query is the empty conjunction, every issue.
func TestAListingNarrowsTheQueryItRuns(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	finished := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("finished"), Lane: storage.SharedLane, IssueType: model.TypeEpic, Topic: "scope"})
	closedLeaf := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("closed leaf"), Lane: storage.SharedLane, IssueType: model.TypeTask, Topic: "scope", ParentID: finished.ID})
	unfinished := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("unfinished"), Lane: storage.SharedLane, IssueType: model.TypeEpic, Topic: "scope"})
	openLeaf := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("open leaf"), Lane: storage.SharedLane, IssueType: model.TypeTask, Topic: "scope", ParentID: unfinished.ID})
	if _, err := h.ap.Store.Apply(h.ctx, closedLeaf.ID, storage.Change{Action: model.Close{Outcome: model.Wontfix{}}, Actor: "tester", Reason: "done with it"}); err != nil {
		t.Fatalf("Apply(close) error = %v", err)
	}
	cases := []struct {
		args      []string
		listed    []model.ID
		notListed []model.ID
	}{
		{[]string{"--query", "parent/status=closed"}, []model.ID{closedLeaf.ID}, []model.ID{openLeaf.ID}},
		{[]string{"--query", "type=epic children(status!=closed)/count=0"}, []model.ID{finished.ID}, []model.ID{unfinished.ID}},
		{[]string{"--query", "closed_at<now+1d"}, []model.ID{closedLeaf.ID}, []model.ID{openLeaf.ID}},
		{[]string{"--type", "task"}, []model.ID{openLeaf.ID}, []model.ID{closedLeaf.ID}},
		{[]string{"--parent", finished.ID.Raw()}, nil, []model.ID{closedLeaf.ID}},
		{[]string{"--parent", unfinished.ID.Raw()}, []model.ID{openLeaf.ID}, nil},
		{[]string{"--query", "type=task"}, []model.ID{openLeaf.ID, closedLeaf.ID}, nil},
		{[]string{"--type", "task", "--query", "parent/status=closed"}, []model.ID{closedLeaf.ID}, []model.ID{openLeaf.ID}},
		{nil, []model.ID{openLeaf.ID}, []model.ID{closedLeaf.ID}},
		{[]string{"--query", ""}, []model.ID{openLeaf.ID, closedLeaf.ID}, nil},
		{[]string{"--status", "closed"}, []model.ID{closedLeaf.ID}, []model.ID{openLeaf.ID}},
		{[]string{"--status", "closed", "--type", "task"}, []model.ID{closedLeaf.ID}, []model.ID{openLeaf.ID}},
		{[]string{"--status", "closed", "--query", "type=epic"}, []model.ID{finished.ID}, []model.ID{unfinished.ID, openLeaf.ID, closedLeaf.ID}},
	}
	for _, tc := range cases {
		got := runLs(t, h.ap, tc.args...)
		for _, id := range tc.listed {
			if !strings.Contains(got, id.Raw()) {
				t.Errorf("ls %v omitted %s; output:\n%s", tc.args, id, got)
			}
		}
		for _, id := range tc.notListed {
			if strings.Contains(got, id.Raw()) {
				t.Errorf("ls %v listed %s; output:\n%s", tc.args, id, got)
			}
		}
	}
}
