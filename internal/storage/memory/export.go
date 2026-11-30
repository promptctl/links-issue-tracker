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
	export := model.Export{
		Version:     model.ExportVersion,
		WorkspaceID: e.workspaceID,
		ExportedAt:  e.clock.Now(),
		Issues:      issues,
		Relations:   e.relationsWhere(func(model.Relation) bool { return true }),
		Labels:      labels,
	}
	// Every record collection in its declaration's order, the order its
	// listings read in too, so an export's history cannot differ from a
	// listing's. [LAW:single-enforcer]
	e.records.ExportSet(e.rows, &export)
	return export, nil
}

// cmpThen is lexicographic composition of two comparisons: the second decides
// only what the first left tied.
func cmpThen(first, second int) int {
	if first != 0 {
		return first
	}
	return second
}
