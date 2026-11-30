package cli

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// --status is validated once, at the shared flag seam
// (workableStatus), so one table over every workable command is the
// whole contract: each rejects the same inputs with the same validation
// refusal, exit 3 as `lit ls --status` gives, whether it runs through the
// workableView preset (backlog) or its own runner (next).
// [LAW:single-enforcer]
var workableCmds = []struct {
	name string
	run  func(h readyTestHarness, args ...string) error
}{
	{name: backlogView.name, run: func(h readyTestHarness, args ...string) error { return h.runViewErr(backlogView, args...) }},
	{name: "next", run: func(h readyTestHarness, args ...string) error {
		var stdout bytes.Buffer
		return runNext(h.t, h.ctx, &stdout, h.ap, args)
	}},
}

func (h readyTestHarness) runViewErr(view workableView, args ...string) error {
	h.t.Helper()
	var stdout bytes.Buffer
	return runWorkable(h.t, h.ctx, &stdout, h.ap, args, view)
}

// An unrecognized status, a blank one included, is rejected rather than read as
// open or as no narrowing, either of which would answer a different question
// than asked; closed is rejected too because a
// workable row is never closed — the result would be empty by construction.
func TestWorkableStatusRejectsInvalidValues(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epic := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.SharedLane, Topic: "status", IssueType: "epic", Priority: 1})
	h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Open leaf"), Lane: storage.SharedLane, Topic: "status", IssueType: "task", Priority: 1, ParentID: epic.ID})

	for _, cmd := range workableCmds {
		for _, value := range []string{"weird", "closed", "CLOSED", "done", "", "  "} {
			err := cmd.run(h, "--status", value)
			var validationErr model.ValidationError
			if !errors.As(err, &validationErr) {
				t.Fatalf("lit %s --status %s error = %v, want model.ValidationError", cmd.name, value, err)
			}
			if got := ExitCode(err); got != ExitValidation {
				t.Fatalf("lit %s --status %s exit code = %d, want %d", cmd.name, value, got, ExitValidation)
			}
			if !strings.Contains(err.Error(), "open, in_progress") {
				t.Fatalf("lit %s --status %s error = %q, want the legal values named", cmd.name, value, err)
			}
			if !strings.Contains(err.Error(), value) {
				t.Fatalf("lit %s --status %s error = %q, want the rejected value echoed", cmd.name, value, err)
			}
		}
	}
}

func TestWorkableStatusAcceptsLegalValues(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epic := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.SharedLane, Topic: "status", IssueType: "epic", Priority: 1})
	issue := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Open leaf"), Lane: storage.SharedLane, Topic: "status", IssueType: "task", Priority: 1, ParentID: epic.ID})

	text := h.runWorkableText("--status", "open")
	if !strings.Contains(text, issue.ID.Raw()) {
		t.Fatalf("backlog --status open output = %q, want %q listed", text, issue.ID)
	}

	// in_progress matches nothing here; the point is it parses (no usage
	// error) and narrows honestly instead of coercing.
	err := h.runViewErr(backlogView, "--status", "in_progress")
	if err != nil {
		t.Fatalf("backlog --status in_progress error = %v, want nil", err)
	}
	text = h.runWorkableText("--status", "in_progress")
	if strings.Contains(text, issue.ID.Raw()) {
		t.Fatalf("backlog --status in_progress output = %q, want %q filtered out", text, issue.ID)
	}
}
