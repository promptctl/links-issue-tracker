package store

import (
	"context"
	"fmt"

	"github.com/promptctl/links-issue-tracker/internal/model"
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
		return storage.IssueGraph{}, fmt.Errorf("read issue graph: %w", err)
	}
	rows, err := s.scanIssueRows(ctx, `SELECT `+issueColumnsBare+` FROM issues`, nil)
	if err != nil {
		return storage.IssueGraph{}, fmt.Errorf("read issue graph: %w", err)
	}
	labels, err := s.loadAllLabels(ctx)
	if err != nil {
		return storage.IssueGraph{}, fmt.Errorf("read issue graph: %w", err)
	}
	types := make([]any, len(storage.StructuralRelationTypes))
	for i, relType := range storage.StructuralRelationTypes {
		types[i] = string(relType)
	}
	relations, err := queryRelations(ctx, s.db, `relations WHERE type IN (`+placeholders(len(types))+`)`, types...)
	if err != nil {
		return storage.IssueGraph{}, fmt.Errorf("read issue graph: %w", err)
	}
	stored := make([]storage.StoredIssue, len(rows))
	for i, row := range rows {
		stored[i] = storage.StoredIssue{Issue: rowFields(row.Issue, labels[row.Issue.ID]), Status: row.Status}
	}
	graph, err := storage.NewIssueGraph(stored, relations, set)
	if err != nil {
		return storage.IssueGraph{}, err
	}
	// [LAW:nothing-unseen] Every whole-ancestry read reports the framing edges
	// it read and what building the ancestry met, as loadRankAncestry does.
	observer := rankObserverFrom(ctx)
	observer.ReadParentEdges(graph.FramingEdges())
	observer.Ancestry(graph.AncestryShape())
	return graph, nil
}

// loadAllLabels reads every issue's labels, each issue's in label order.
func (s *Store) loadAllLabels(ctx context.Context) (map[model.ID][]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT issue_id, label FROM labels ORDER BY label ASC`)
	if err != nil {
		return nil, fmt.Errorf("load labels: %w", err)
	}
	defer rows.Close()
	out := map[model.ID][]string{}
	for rows.Next() {
		var issueID model.ID
		var label string
		if err := rows.Scan(&issueID, &label); err != nil {
			return nil, err
		}
		out[issueID] = append(out[issueID], label)
	}
	return out, rows.Err()
}
