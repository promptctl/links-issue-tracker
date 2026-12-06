package memory

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// ApplyConfig records the apply storage.ConfigApplyOf decides against the
// config in force this engine holds, stamped with its id and time, and in the
// same hold carries every ticket onto the statuses it puts in force
// (storage.SettleOnto), each move a settle event in that ticket's history, so
// no reader sees the apply beside a ticket in a status it renamed or removed.
func (e *Engine) ApplyConfig(ctx context.Context, in storage.ApplyConfigInput) (model.ConfigApplied, []model.StatusSettle, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	applies := *model.ConfigApplies().In(e.rows)
	held, err := model.InForce(applies)
	if err != nil {
		return model.ConfigApplied{}, nil, err
	}
	apply, err := storage.ConfigApplyOf(held, model.ConfigHeads(applies), in)
	if err != nil {
		return model.ConfigApplied{}, nil, err
	}
	prior, err := held.Statuses()
	if err != nil {
		return model.ConfigApplied{}, nil, err
	}
	next, err := model.StatusesOf(in.Content.Content())
	if err != nil {
		return model.ConfigApplied{}, nil, err
	}
	pos := e.positions()
	leaves := make([]model.Issue, 0, len(e.issues))
	for _, rec := range e.issues {
		issue, err := e.hydrate(rec, pos, prior)
		if err != nil {
			return model.ConfigApplied{}, nil, err
		}
		leaves = append(leaves, issue)
	}
	// Settled in id order, so two engines given one store write one history.
	slices.SortFunc(leaves, func(a, b model.Issue) int { return cmp.Compare(a.ID, b.ID) })
	settles, err := storage.SettleOnto(leaves, prior, next)
	if err != nil {
		return model.ConfigApplied{}, nil, err
	}
	apply.ID = storage.NewConfigApplyID()
	apply.CreatedAt = e.clock.Now()
	filed, err := model.ConfigApplies().File(apply)
	if err != nil {
		return model.ConfigApplied{}, nil, err
	}
	model.ConfigApplies().Add(e.rows, filed)
	newest := make([]time.Time, len(settles))
	for i, settle := range settles {
		newest[i] = e.newestIn(model.LaneFamily(settle.After.ID, e.relations))
	}
	stamps := e.stamps.StampEach(e.clock, newest)
	records := make([]model.StatusSettle, 0, len(settles))
	for i, settle := range settles {
		rec := e.issues[settle.After.ID]
		now := stamps[i]
		events, err := e.fileEvents(rec.id, []eventSpec{{
			action:  model.ActionSettle,
			reason:  storage.ConfigApplySettleReason(filed.Row().ID),
			actor:   in.By,
			changes: settle.Changes(),
		}}, now)
		if err != nil {
			return model.ConfigApplied{}, nil, err
		}
		post := settle.After
		post.UpdatedAt = now
		e.writeIssue(rec, post)
		e.recordEvents(events)
		records = append(records, settle.Record())
	}
	return model.ConfigApplied{Apply: filed.Row().Clone()}, records, nil
}

// ConfigInForce is the config this engine's decisions run on now. The engine
// always holds applies: it has no schema below them.
func (e *Engine) ConfigInForce(ctx context.Context) (model.ConfigInForce, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return model.InForce(*model.ConfigApplies().In(e.rows))
}
