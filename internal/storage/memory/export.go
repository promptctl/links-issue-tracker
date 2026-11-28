package memory

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// Export serializes the whole store as one value.
//
// It is the campaign's differential oracle surface, which decides two things
// about it. It carries the WHOLE store — archived and deleted work included —
// because an export that honored the listing default would silently drop
// exactly the rows a diff exists to notice. And every collection comes back in
// a total order, so two stores holding the same facts serialize to the same
// bytes rather than to the same multiset.
func (e *Engine) Export(ctx context.Context) (model.Export, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	issues, err := e.listIssues(storage.Listing{Selection: storage.Selection{IncludeArchived: true, IncludeDeleted: true}})
	if err != nil {
		return model.Export{}, err
	}
	labels := make([]model.Label, 0)
	for _, rows := range e.labels {
		labels = append(labels, rows...)
	}
	slices.SortFunc(labels, func(a, b model.Label) int {
		return cmpThen(cmp.Compare(a.IssueID, b.IssueID), strings.Compare(a.Name, b.Name))
	})
	return model.Export{
		Version:     model.ExportVersion,
		WorkspaceID: e.workspaceID,
		ExportedAt:  e.clock.Now(),
		Issues:      issues,
		Relations:   e.relationsWhere(func(model.Relation) bool { return true }),
		Comments:    e.commentsWhere(func(model.Comment) bool { return true }),
		Labels:      labels,
		// allEvents, not ListAllEvents: that method is allEvents wrapped in
		// the lock Export is already holding, and calling it here deadlocks on
		// a non-reentrant mutex. Both routing through allEvents is what keeps
		// the ordering rule single-copy — an export whose events differed from
		// a listing's would be a divergence inside one engine, before the
		// oracle ever compared two. [LAW:single-enforcer]
		Events:        e.allEvents(),
		Purges:        e.purgeList(),
		PlanReviews:   clonePlanReviews(e.planReviews),
		ConfigApplies: e.configApplies(),
	}, nil
}

// cmpThen is lexicographic composition of two comparisons: the second decides
// only what the first left tied.
func cmpThen(first, second int) int {
	if first != 0 {
		return first
	}
	return second
}
