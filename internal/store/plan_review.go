package store

import (
	"context"
	"database/sql"

	"github.com/google/uuid"

	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// AddPlanReview records the review storage.PlanReviewOf decides for the issue
// as it stands, with its history, stamped with this store's id and time.
func (s *Store) AddPlanReview(ctx context.Context, in storage.AddPlanReviewInput) (model.PlanReview, error) {
	issue, err := s.GetIssue(ctx, in.IssueID)
	if err != nil {
		return model.PlanReview{}, err
	}
	events, err := s.ListEvents(ctx, issue.ID)
	if err != nil {
		return model.PlanReview{}, err
	}
	review, err := storage.PlanReviewOf(issue, events, in)
	if err != nil {
		return model.PlanReview{}, err
	}
	// Read outside the mutation: the review depends only on the history
	// holding the named text, and a history only gains texts.
	review.ID = model.ID("rvw-" + uuid.NewString())
	review.CreatedAt = s.clock.Now()
	if err := s.withMutation(ctx, "add plan review", func(ctx context.Context, tx *sql.Tx) error {
		return insertRecord(ctx, tx, model.PlanReviews(), review)
	}); err != nil {
		return model.PlanReview{}, err
	}
	return review, nil
}

// ListPlanReviews is every review of issueID's plan, in
// model.PlanReviewOrdering.
func (s *Store) ListPlanReviews(ctx context.Context, issueID model.ID) ([]model.PlanReview, error) {
	return recordsWhere(ctx, s.db, model.PlanReviews(), `WHERE issue_id = ?`, issueID)
}
