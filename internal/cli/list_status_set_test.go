package cli

import (
	"strings"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// statusSetFixture seeds one issue in each category — open, plan and closed
// under the default set — and returns their ids, so a listing's membership names which buckets it actually spanned.
func statusSetFixture(t *testing.T) (h readyTestHarness, openID, inProgressID, closedID string) {
	t.Helper()
	h = newReadyTestHarness(t)
	epic := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("filtering"), Lane: storage.DefaultLane, IssueType: model.TypeEpic, Topic: "filtering"})
	open := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("still open"), Lane: storage.DefaultLane, IssueType: model.TypeBug, Topic: "filtering", ParentID: epic.ID})
	started := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("being worked"), Lane: storage.DefaultLane, IssueType: model.TypeBug, Topic: "filtering", ParentID: epic.ID})
	closed := h.createIssue(storage.CreateIssueInput{Title: storage.MustParseTitle("finished"), Lane: storage.DefaultLane, IssueType: model.TypeBug, Topic: "filtering", ParentID: epic.ID})
	if _, err := h.ap.Store.Apply(h.ctx, started.ID, storage.Change{
		Action: model.Start{}, Actor: "tester", Reason: "picking it up",
	}); err != nil {
		t.Fatalf("Apply(start) error = %v", err)
	}
	if _, err := h.ap.Store.Apply(h.ctx, closed.ID, storage.Change{
		Action: model.Done{}, Actor: "tester", Reason: "shipped",
	}); err != nil {
		t.Fatalf("Apply(done) error = %v", err)
	}
	return h, open.ID.Raw(), started.ID.Raw(), closed.ID.Raw()
}

// TestListStatusSetSpansBucketsInOneListing is the links-listing-09m5
// acceptance. storage.ListIssuesFilter.Statuses is a set both engines already
// OR together; this pins that every spelling the CLI offers can actually reach
// that set, and that they all reach the SAME one.
//
// The repeated-flag row is the one that fails loudest on a regression: were
// `--status` a plain string flag, a second occurrence would overwrite the
// first, so `--status closed --status plan` would answer with closed
// work only and say nothing about the half it dropped. [LAW:no-silent-failure]
func TestListStatusSetSpansBucketsInOneListing(t *testing.T) {
	t.Parallel()
	h, openID, inProgressID, closedID := statusSetFixture(t)

	spellings := []struct {
		name string
		args []string
	}{
		{"flag, comma-joined", []string{"--status", "closed,plan"}},
		{"flag, repeated", []string{"--status", "closed", "--status", "plan"}},
		{"query, comma-joined", []string{"--query", "status:closed,plan"}},
		{"query, repeated terms", []string{"--query", "status:closed status:plan"}},
		{"flag and query together", []string{"--status", "closed", "--query", "status:plan"}},
		{"categories, comma-joined", []string{"--status", "finished,active"}},
		{"a category and a status", []string{"--status", "finished", "--query", "status:plan"}},
	}
	for _, sp := range spellings {
		t.Run(sp.name, func(t *testing.T) {
			got := runLs(t, h.ap, sp.args...)
			if !strings.Contains(got, closedID) {
				t.Fatalf("lit ls %v omitted the closed issue %q — the set did not widen; output:\n%s", sp.args, closedID, got)
			}
			if !strings.Contains(got, inProgressID) {
				t.Fatalf("lit ls %v omitted the started issue %q — the set did not widen; output:\n%s", sp.args, inProgressID, got)
			}
			// The union is still a narrowing: naming two states must not quietly
			// become "no filter" and hand back everything.
			if strings.Contains(got, openID) {
				t.Fatalf("lit ls %v leaked the open issue %q — the filter stopped narrowing; output:\n%s", sp.args, openID, got)
			}
		})
	}
}

// TestListStatusSetRejectsABadMemberLoudly pins that a typo anywhere in the
// set, and an empty value in either grammar, must fail before a single row
// prints — a partial or defaulted listing here looks exactly like a real answer
// to the question the caller asked.
// [LAW:no-silent-failure]
func TestListStatusSetRejectsABadMemberLoudly(t *testing.T) {
	t.Parallel()
	h, _, _, _ := statusSetFixture(t)

	for _, args := range [][]string{
		{"--status", "closed,todo"},
		{"--status", "todo,closed"},
		{"--status", "closed", "--status", "todo"},
		{"--status", ""},
		{"--status", "closed,"},
		{"--query", "status:closed,todo"},
		{"--query", "status:"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			var out strings.Builder
			err := runListWithStore(t, h.ctx, &out, h.ap.Store, noReadyPolicy, args)
			if err == nil {
				t.Fatalf("lit ls %v returned no error; output:\n%s", args, out.String())
			}
			if out.Len() != 0 {
				t.Fatalf("lit ls %v printed %q before rejecting — a rejection that already emitted rows is the partial answer this boundary exists to prevent", args, out.String())
			}
		})
	}
}
