// Package recordstest holds an example of every declared record collection,
// for the tests that prove each whole-store path carries every collection.
// Those tests iterate the registry and fill each collection from its example
// here, so a newly declared collection is covered by every one of them once it
// has an example, with no test of its own; Check fails until it has one.
package recordstest

import (
	"fmt"
	"testing"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/model"
)

// Example fills one declared collection in an export.
type Example struct {
	// Rows sets the collection in e to n rows, distinct by key and named by
	// ns, so calls with different ns never share a key. Each row of an owned
	// collection belongs to owner; a store-wide collection's rows name no
	// issue of the store.
	Rows func(e model.Export, ns string, owner model.ID, n int) model.Export
	// Variant sets the collection in e to one row with the key of Rows' first
	// row for the same ns and owner, and different content.
	Variant func(e model.Export, ns string, owner model.ID) model.Export
}

// At is the instant the examples' rows are written at, with a fraction a
// trimmed spelling would shorten.
var At = time.Date(2026, 11, 30, 12, 0, 0, 120000000, time.UTC)

// examples is every declared collection's example, by collection name, reached
// through For.
var examples = map[string]Example{
	"comments": {
		Rows: func(e model.Export, ns string, owner model.ID, n int) model.Export {
			e.Comments = nil
			for i := range n {
				e.Comments = append(e.Comments, comment(ns, owner, i, "a comment"))
			}
			return e
		},
		Variant: func(e model.Export, ns string, owner model.ID) model.Export {
			e.Comments = []model.Comment{comment(ns, owner, 0, "another comment")}
			return e
		},
	},
	"events": {
		Rows: func(e model.Export, ns string, owner model.ID, n int) model.Export {
			e.Events = nil
			for i := range n {
				e.Events = append(e.Events, event(ns, owner, i, "edited"))
			}
			return e
		},
		Variant: func(e model.Export, ns string, owner model.ID) model.Export {
			e.Events = []model.IssueEvent{event(ns, owner, 0, "re-edited")}
			return e
		},
	},
	"purges": {
		Rows: func(e model.Export, ns string, _ model.ID, n int) model.Export {
			e.Purges = nil
			for i := range n {
				e.Purges = append(e.Purges, purge(ns, i, "purger"))
			}
			return e
		},
		Variant: func(e model.Export, ns string, _ model.ID) model.Export {
			e.Purges = []model.Purge{purge(ns, 0, "another-purger")}
			return e
		},
	},
	"config_applies": {
		Rows: func(e model.Export, ns string, _ model.ID, n int) model.Export {
			e.ConfigApplies = nil
			for i := range n {
				e.ConfigApplies = append(e.ConfigApplies, configApply(ns, i, "applier"))
			}
			return e
		},
		Variant: func(e model.Export, ns string, _ model.ID) model.Export {
			e.ConfigApplies = []model.ConfigApply{configApply(ns, 0, "another-applier")}
			return e
		},
	},
	"plan_reviews": {
		Rows: func(e model.Export, ns string, owner model.ID, n int) model.Export {
			e.PlanReviews = nil
			for i := range n {
				e.PlanReviews = append(e.PlanReviews, review(ns, owner, i, model.PlanPass))
			}
			return e
		},
		Variant: func(e model.Export, ns string, owner model.ID) model.Export {
			e.PlanReviews = []model.PlanReview{review(ns, owner, 0, model.PlanFail)}
			return e
		},
	},
}

// For is c's example; a collection with none fails the test.
func For(t testing.TB, c model.Collection) Example {
	t.Helper()
	example, ok := examples[c.Name()]
	if !ok {
		t.Fatalf("record collection %s has no example in recordstest", c.Name())
	}
	return example
}

// Filled is e with n rows of every declared collection, named by ns; owned
// rows belong to owner.
func Filled(t testing.TB, e model.Export, ns string, owner model.ID, n int) model.Export {
	t.Helper()
	for _, c := range model.Declared().All() {
		e = For(t, c).Rows(e, ns, owner, n)
	}
	return e
}

// Check fails for each declared collection with no example.
func Check(t testing.TB) {
	t.Helper()
	for _, c := range model.Declared().All() {
		if _, ok := examples[c.Name()]; !ok {
			t.Errorf("record collection %s has no example in recordstest", c.Name())
		}
	}
}

func at(i int) time.Time { return At.Add(time.Duration(i) * time.Minute) }

func comment(ns string, owner model.ID, i int, body string) model.Comment {
	return model.Comment{
		ID:        model.ID(fmt.Sprintf("cmt-%s-%d", ns, i)),
		IssueID:   owner,
		Body:      body,
		CreatedAt: at(i),
		CreatedBy: "commenter",
	}
}

func event(ns string, owner model.ID, i int, reason string) model.IssueEvent {
	return model.IssueEvent{
		ID:          model.ID(fmt.Sprintf("evt-%s-%d", ns, i)),
		IssueID:     owner,
		Action:      "update",
		Reason:      model.Text(reason),
		Actor:       "editor",
		CreatedAt:   at(i),
		Attribution: model.NewAttribution("stream-"+ns, "workspace-"+ns),
		Changes: []model.FieldChange{
			{Field: "title", From: "before", To: "after"},
			{Field: "closed_at", To: at(i).Format(time.RFC3339Nano)},
		},
	}
}

func purge(ns string, i int, by string) model.Purge {
	return model.Purge{
		IssueID:        model.ID(fmt.Sprintf("purged-%s-%d", ns, i)),
		IssueCreatedAt: at(i),
		PurgedAt:       at(i + 1),
		PurgedBy:       by,
	}
}

func review(ns string, owner model.ID, i int, verdict model.PlanVerdict) model.PlanReview {
	return model.PlanReview{
		ID:         model.ID(fmt.Sprintf("rev-%s-%d", ns, i)),
		IssueID:    owner,
		PlanDigest: model.DigestPlan("the plan"),
		Verdict:    verdict,
		Laws:       []model.Law{"one-source-of-truth"},
		CreatedAt:  at(i),
		CreatedBy:  "reviewer",
	}
}

// configApply is the i-th apply of a chain: the first is decided over
// nothing, and each later one over the one before it, so every apply it is
// decided over is one the export holds.
func configApply(ns string, i int, by string) model.ConfigApply {
	apply := model.ConfigApply{
		ID:        model.ID(fmt.Sprintf("cfg-%s-%d", ns, i)),
		Content:   fmt.Sprintf("[snapshot]\nretention_budget = %d\n", i+1),
		CreatedAt: at(i),
		CreatedBy: model.Text(by),
	}
	if i > 0 {
		apply.Over = []model.ID{model.ID(fmt.Sprintf("cfg-%s-%d", ns, i-1))}
	}
	return apply
}
