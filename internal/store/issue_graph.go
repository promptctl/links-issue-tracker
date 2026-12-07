package store

import (
	"context"
	"fmt"

	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// ReadIssueGraph reads the whole store once: every issue row, every label,
// every structural relation and the statuses in force, one query each with no
// id set to join against, then builds the graph from them in memory. The four
// queries answer from the one root the engine opened (doc.go, ONE ROOT PER
// ENGINE), so the graph is one moment of the store.
//
// A whole read is what the workable queue costs least through: a backlog
// reads its listing, every listed issue's relations, claim evidence over every
// issue and the dependency order, and asked of the store one by one those
// would push each row through the engine several times.
func (s *Store) ReadIssueGraph(ctx context.Context) (storage.IssueGraph, error) {
	set, err := storage.StatusesInForce(ctx, s)
	if err != nil {
		return nil, fmt.Errorf("read issue graph: %w", err)
	}
	rows, err := s.scanIssueRows(ctx, `SELECT `+issueColumnsBare+` FROM issues`, nil)
	if err != nil {
		return nil, fmt.Errorf("read issue graph: %w", err)
	}
	labels, err := scanLabels(ctx, s.db, `SELECT issue_id, label FROM labels ORDER BY label ASC`)
	if err != nil {
		return nil, fmt.Errorf("read issue graph: %w", err)
	}
	types := storage.StructuralRelationTypes()
	args := make([]any, len(types))
	for i, relType := range types {
		args[i] = string(relType)
	}
	relations, err := queryRelations(ctx, s.db, `relations WHERE type IN (`+placeholders(len(args))+`)`, args...)
	if err != nil {
		return nil, fmt.Errorf("read issue graph: %w", err)
	}
	stored := make([]storage.StoredIssue, len(rows))
	for i, row := range rows {
		stored[i] = storage.StoredIssue{Issue: rowFields(row.Issue, labels[row.Issue.ID]), Status: row.Status}
	}
	// [LAW:nothing-unseen] Every whole-ancestry read reports the framing edges
	// it read and what building the ancestry met, as loadRankAncestry does,
	// and the graph reports before it hydrates, so a read that refuses a
	// parent loop has still said what it met.
	observer := rankObserverFrom(ctx)
	graph, err := storage.NewIssueGraph(stored, relations, set, func(framingEdges int, shape storage.AncestryShape) {
		observer.ReadParentEdges(framingEdges)
		observer.Ancestry(shape)
	})
	if err != nil {
		return nil, fmt.Errorf("read issue graph: %w", err)
	}
	return graph, nil
}
