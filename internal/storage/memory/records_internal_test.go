package memory

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/config"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// writers write one row of each declared record collection through the
// engine's own commands, since this engine takes no restore. A collection
// declared without one fails the test below until it has one.
var writers = map[string]func(t *testing.T, e *Engine, n int){
	"comments": func(t *testing.T, e *Engine, n int) {
		body, err := model.ParseCommentBody(fmt.Sprintf("comment %d", n))
		if err != nil {
			t.Fatalf("ParseCommentBody: %v", err)
		}
		if _, _, err := e.AddComment(context.Background(), storage.AddCommentInput{IssueID: fileIssue(t, e, n, ""), Body: body, CreatedBy: "ada"}); err != nil {
			t.Fatalf("AddComment: %v", err)
		}
	},
	// Filing an issue records its creation.
	"events": func(t *testing.T, e *Engine, n int) { fileIssue(t, e, n, "") },
	"plan_reviews": func(t *testing.T, e *Engine, n int) {
		plan := fmt.Sprintf("plan %d", n)
		in := storage.AddPlanReviewInput{IssueID: fileIssue(t, e, n, plan), Plan: string(model.DigestPlan(plan)), Verdict: string(model.PlanPass), CreatedBy: "ada"}
		if _, err := e.AddPlanReview(context.Background(), in); err != nil {
			t.Fatalf("AddPlanReview: %v", err)
		}
	},
	// Each apply is decided against the config in force the one before it
	// left.
	"config_applies": func(t *testing.T, e *Engine, n int) {
		over, err := e.ConfigInForce(context.Background())
		if err != nil {
			t.Fatalf("ConfigInForce: %v", err)
		}
		content, faults := config.Check([]byte(fmt.Sprintf("[snapshot]\nretention_budget = %d\n", n+1)))
		if faults != nil {
			t.Fatalf("Check: %v", faults)
		}
		if _, _, err := e.ApplyConfig(context.Background(), storage.ApplyConfigInput{Content: content, By: "ada", Against: over}); err != nil {
			t.Fatalf("ApplyConfig: %v", err)
		}
	},
	"purges": func(t *testing.T, e *Engine, n int) {
		if _, err := e.Purge(context.Background(), storage.PurgeInput{IssueID: fileIssue(t, e, n, ""), Actor: "ada"}); err != nil {
			t.Fatalf("Purge: %v", err)
		}
	},
}

func fileIssue(t *testing.T, e *Engine, n int, plan string) model.ID {
	t.Helper()
	issue, err := e.CreateIssue(context.Background(), storage.CreateIssueInput{Title: storage.MustParseTitle(fmt.Sprintf("row %d", n)), Lane: storage.DefaultLane, Topic: "core", Prefix: "rec", IssueType: model.TypeEpic, Plan: plan})
	if err != nil {
		t.Fatalf("CreateIssue: %v", err)
	}
	return issue.ID
}

// The engine's clone and export reach every declared collection through the
// registry. Rows of every collection are written, the state cloned, more rows
// of every collection written, and the clone put back: an export must then
// hold exactly what it held at the clone, so a collection the clone dropped,
// or shares with the live state, fails here by name.
func TestEngineExportAndCloneHoldEveryRecordCollection(t *testing.T) {
	e, err := New("ws", storage.SystemClock)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	write := func(n int) {
		for _, c := range model.Declared().All() {
			writer, ok := writers[c.Name()]
			if !ok {
				t.Fatalf("record collection %s has no writer in this test", c.Name())
			}
			writer(t, e, n)
		}
	}
	rowsOf := func(c model.Collection) []model.Row {
		export, err := e.Export(context.Background())
		if err != nil {
			t.Fatalf("Export: %v", err)
		}
		rows, err := c.Rows(export)
		if err != nil {
			t.Fatalf("collection %q: %v", c.Name(), err)
		}
		return rows
	}

	write(0)
	held := map[string][]model.Row{}
	for _, c := range model.Declared().All() {
		if held[c.Name()] = rowsOf(c); len(held[c.Name()]) == 0 {
			t.Errorf("collection %q: export holds no rows, want the ones written", c.Name())
		}
	}
	saved := e.state.clone(e.records)
	write(1)
	e.state = saved
	for _, c := range model.Declared().All() {
		if got := rowsOf(c); !reflect.DeepEqual(got, held[c.Name()]) {
			t.Errorf("collection %q: export after restoring the clone holds %d row(s), want the %d it held when cloned", c.Name(), len(got), len(held[c.Name()]))
		}
	}
}
