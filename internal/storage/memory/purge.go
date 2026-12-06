package memory

import (
	"context"

	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// Purge removes the issue from every structure that holds it — the record, its
// place in the rank order, its comments, plan reviews, labels, history, and every edge with
// it at either end — and keeps the purge record, under the one hold, so no
// reader sees the issue half gone.
func (e *Engine) Purge(ctx context.Context, in storage.PurgeInput) (storage.PurgeResult, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	id := in.IssueID
	if _, ok := e.issues[id]; !ok {
		return storage.PurgeResult{}, storage.NotFoundError{Entity: "issue", ID: id}
	}
	if err := storage.RejectPurgeOfOccupiedContainer(id, e.detachedChildren(id)); err != nil {
		return storage.PurgeResult{}, err
	}
	purge, err := model.Purges().File(model.Purge{IssueID: id, IssueCreatedAt: e.issues[id].createdAt, PurgedAt: e.clock.Now(), PurgedBy: in.Actor})
	if err != nil {
		return storage.PurgeResult{}, err
	}
	result := storage.PurgeResult{
		Purge:       purge.Row(),
		Comments:    len(model.Comments().In(e.rows)[id]),
		Events:      len(model.Events().In(e.rows)[id]),
		PlanReviews: len(model.PlanReviews().In(e.rows)[id]),
	}
	// Every owned record collection's rows of the issue go with it.
	e.records.CutSet(e.rows, func(issue model.ID) bool { return issue != id })
	result.Relations = e.dropRelations(func(r model.Relation) bool { return r.SrcID == id || r.DstID == id })
	result.Labels = len(e.labels[id])
	delete(e.labels, id)
	e.detach(id)
	delete(e.issues, id)
	model.Purges().Add(e.rows, purge)
	return result, nil
}

// detachedChildren is every child filed under parentID, with the parent edges
// it keeps once its edge to parentID is gone.
func (e *Engine) detachedChildren(parentID model.ID) []storage.DetachedChild {
	var out []storage.DetachedChild
	for _, rel := range e.relations {
		if rel.Type != model.RelParentChild || rel.DstID != parentID {
			continue
		}
		out = append(out, storage.DetachedChild{ID: rel.SrcID, Type: e.issues[rel.SrcID].issueType, ParentsLeft: e.parentsLeftWithout(rel.SrcID, parentID)})
	}
	return out
}
