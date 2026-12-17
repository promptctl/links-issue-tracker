package cli

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

func TestRankRequiresNamingTheEpicThatMoves(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ap := newTestCLIApp(t)
	create := func(title string, parent model.ID) string {
		t.Helper()
		kind := model.TypeTask
		if parent == "" {
			kind = model.TypeEpic
		}
		issue, err := ap.Store.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle(title), Lane: storage.DefaultLane, Topic: "frame", IssueType: kind, ParentID: parent, Placement: storage.RankBottom})
		if err != nil {
			t.Fatal(err)
		}
		return issue.ID.Raw()
	}
	a, b := create("A", ""), create("B", "")
	a1, a2 := create("a1", model.ID(a)), create("a2", model.ID(a))
	b1, b2 := create("b1", model.ID(b)), create("b2", model.ID(b))
	check := func(want ...string) {
		t.Helper()
		rows, err := ap.Store.ListIssues(ctx, storage.ListIssuesFilter{})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, row := range rows {
			got = append(got, row.ID.Raw())
		}
		if !slices.Equal(got, want) {
			t.Fatalf("order %v, want %v", got, want)
		}
	}
	original := []string{a, a1, a2, b, b1, b2}
	check(original...)
	var out bytes.Buffer
	for _, tc := range []struct{ issue, flag, target, epic, anchor string }{
		{a1, "--below", b2, a, b}, {b2, "--above", a1, b, a},
	} {
		err := runRank(t, ctx, &out, ap, []string{tc.issue, tc.flag, tc.target})
		retry := "lit rank " + tc.epic + " " + tc.flag + " " + tc.anchor
		if CommandExitCode(err) != ExitValidation || !strings.Contains(err.Error(), retry) {
			t.Fatalf("got %v, want refusal with %q", err, retry)
		}
		check(original...)
	}
	if err := runRankSet(t, ctx, &out, ap, []string{b2, a1}); CommandExitCode(err) != ExitValidation {
		t.Fatalf("mixed rank set: %v", err)
	}
	check(original...)
	file := writeImportFile(t, "mixed.yaml", fmt.Sprintf("title: extra\ntype: epic\ntopic: frame\n---\nid: %s\nrank: top\n---\nid: %s\nrank: top\n", b2, a1))
	if err := runImportTree(t, ctx, &out, ap, []string{"--path", file}); err == nil || !strings.Contains(err.Error(), "rank set") {
		t.Fatalf("mixed import: %v", err)
	}
	check(original...)
	rank := func(args ...string) {
		t.Helper()
		out.Reset()
		if err := runRank(t, ctx, &out, ap, args); err != nil {
			t.Fatalf("rank %v: %v", args, err)
		}
	}
	rank(a, "--below", b)
	check(b, b1, b2, a, a1, a2)
	rank(a, "--above", b)
	check(original...)
	rank(b, "--above", a1)
	if !strings.Contains(out.String(), a1+" is inside "+a) {
		t.Errorf("missing anchor explanation: %s", out.String())
	}
	check(b, b1, b2, a, a1, a2)
	rank(a2, "--above", a1)
	check(b, b1, b2, a, a2, a1)
	rank(a2, "--bottom")
	check(b, b1, b2, a, a1, a2)
	rank(a2, "--top")
	check(b, b1, b2, a, a2, a1)
}

// TestRankSetNamesTheFrameItStackedIn covers the summary line of lit rank set.
//
// rank set anchors at the top of the representatives' own frame, so ordering
// three children of an epic leads that epic's children and moves nothing in the
// queue at large. A summary saying "ranked 3 issues at top" would read as the
// head of the backlog. Agents read this output as ground truth, so a summary
// that overstates the scope of the move is a wrong answer, not a cosmetic one.
// [LAW:no-silent-failure]
func TestRankSetNamesTheFrameItStackedIn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ap := newTestCLIApp(t)

	epic, err := ap.Store.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic"), Lane: storage.DefaultLane, Topic: "set", IssueType: "epic", Placement: storage.RankBottom})
	if err != nil {
		t.Fatalf("CreateIssue(epic) error = %v", err)
	}
	children := make([]string, 0, 2)
	for _, title := range []string{"C1", "C2"} {
		child, err := ap.Store.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle(title), Lane: storage.DefaultLane, Topic: "set", IssueType: "task", ParentID: epic.ID, Placement: storage.RankBottom})
		if err != nil {
			t.Fatalf("CreateIssue(%s) error = %v", title, err)
		}
		children = append(children, child.ID.Raw())
	}
	// Top-level, so an epic: the backlog frame holds epics and nothing else.
	outsider, err := ap.Store.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Outsider"), Lane: storage.DefaultLane, Topic: "set", IssueType: "epic", Placement: storage.RankBottom})
	if err != nil {
		t.Fatalf("CreateIssue(outsider) error = %v", err)
	}

	// Siblings: the stack lands inside the epic, and the summary must say so.
	var stdout bytes.Buffer
	if err := runRankSet(t, ctx, &stdout, ap, []string{children[1], children[0]}); err != nil {
		t.Fatalf("rank set siblings error = %v", err)
	}
	out := stdout.String()
	if !strings.Contains(out, "at the top of "+epic.ID.Raw()) {
		t.Errorf("rank set output = %q, want it to name the epic %s the stack landed in", out, epic.ID)
	}

	// Top level: the summary must name the backlog rather than an epic.
	stdout.Reset()
	if err := runRankSet(t, ctx, &stdout, ap, []string{outsider.ID.Raw(), epic.ID.Raw()}); err != nil {
		t.Fatalf("rank set top-level error = %v", err)
	}
	out = stdout.String()
	if !strings.Contains(out, "at the top of the backlog") {
		t.Errorf("rank set output = %q, want it to name the backlog for a top-level stack", out)
	}
	if strings.Contains(out, "at the top of "+epic.ID.Raw()) {
		t.Errorf("rank set output = %q, named the epic %s for a stack that landed at the top level", out, epic.ID)
	}
}
