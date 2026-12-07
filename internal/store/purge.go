package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// Purge permanently removes an issue and leaves its purge record, in one
// mutation and so one Dolt commit. Existence, the containment refusal, the
// counts, the delete and the record are all read and written inside that one
// transaction, so the row proven present is the row removed and the counts
// describe exactly what the cascade took. [LAW:single-enforcer]
func (s *Store) Purge(ctx context.Context, in storage.PurgeInput) (storage.PurgeResult, error) {
	var result storage.PurgeResult
	err := s.withMutation(ctx, "purge issue", func(ctx context.Context, tx *sql.Tx) error {
		var id model.ID
		var createdAt string
		if err := tx.QueryRowContext(ctx, `SELECT id, created_at FROM issues WHERE id = ?`, in.IssueID).Scan(&id, &createdAt); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return storage.NotFoundError{Entity: "issue", ID: in.IssueID}
			}
			return fmt.Errorf("read issue %s: %w", in.IssueID, err)
		}
		born, err := scanTime(createdAt)
		if err != nil {
			return err
		}
		children, err := detachedChildrenTx(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := storage.RejectPurgeOfOccupiedContainer(id, children); err != nil {
			return err
		}
		// The cascade removes these rows without reporting them, so they are
		// counted first; the delete below is in the same transaction, so nothing
		// can land between the count and the removal it describes.
		if err := tx.QueryRowContext(ctx, `SELECT
			(SELECT COUNT(*) FROM comments WHERE issue_id = ?),
			(SELECT COUNT(*) FROM labels WHERE issue_id = ?),
			(SELECT COUNT(*) FROM relations WHERE src_id = ? OR dst_id = ?),
			(SELECT COUNT(*) FROM issue_events WHERE issue_id = ?),
			(SELECT COUNT(*) FROM plan_reviews WHERE issue_id = ?)`,
			id, id, id, id, id, id).Scan(&result.Comments, &result.Labels, &result.Relations, &result.Events, &result.PlanReviews); err != nil {
			return fmt.Errorf("count rows of issue %s: %w", id, err)
		}
		// [LAW:single-enforcer] one issues DELETE, shared with the replay's
		// delta; ON DELETE CASCADE takes the comments, labels, history, plan
		// reviews and edges.
		if _, err := issueWrites.deleteRow(ctx, tx, id); err != nil {
			return err
		}
		result.Purge = model.Purge{IssueID: id, IssueCreatedAt: born, PurgedAt: s.clock.Now(), PurgedBy: in.Actor}
		return insertRecord(ctx, tx, model.Purges(), result.Purge)
	})
	if err != nil {
		return storage.PurgeResult{}, err
	}
	return result, nil
}

// detachedChildrenTx reads every child filed under parentID, with the parent
// edges it keeps once its edge to parentID is gone.
func detachedChildrenTx(ctx context.Context, tx *sql.Tx, parentID model.ID) ([]storage.DetachedChild, error) {
	rows, err := tx.QueryContext(ctx, `
SELECT r.src_id, c.issue_type, COUNT(o.dst_id)
FROM relations r
JOIN issues c ON c.id = r.src_id
LEFT JOIN relations o ON o.src_id = r.src_id AND o.type = 'parent-child' AND o.dst_id <> r.dst_id
WHERE r.dst_id = ? AND r.type = 'parent-child'
GROUP BY r.src_id, c.issue_type`, parentID)
	if err != nil {
		return nil, fmt.Errorf("read children of %s: %w", parentID, err)
	}
	defer rows.Close()
	var out []storage.DetachedChild
	for rows.Next() {
		var child storage.DetachedChild
		if err := rows.Scan(&child.ID, &child.Type, &child.ParentsLeft); err != nil {
			return nil, err
		}
		out = append(out, child)
	}
	return out, rows.Err()
}
