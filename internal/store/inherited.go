package store

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// epicChains reads, for each id, the epics it sits under, nearest first
// (storage.EpicsAbove). It climbs one batched level at a time: each level reads
// the parents of the ids it reached, by the contract's two-parent rule
// (queryParentByChild), and their types, and only a container parent not yet
// reached is climbed again. The cost is the depth of the deepest chain, not the
// size of the store, and the loading ends at a parent cycle because nothing is
// climbed twice; storage.EpicsAbove then refuses the cycle.
func epicChains(ctx context.Context, q rowQueryer, ids []model.ID) (map[model.ID][]model.ID, error) {
	parents := map[model.ID]model.ID{}
	types := map[model.ID]model.IssueType{}
	reached := make(map[model.ID]bool, len(ids))
	for _, id := range ids {
		reached[id] = true
	}
	for frontier := ids; len(frontier) > 0; {
		named, arg := newIDSet(frontier).rows("climb")
		level, err := queryParentByChild(ctx, q, named+` JOIN relations r ON r.src_id = climb.id`, arg)
		if err != nil {
			return nil, fmt.Errorf("climb to the epics above: %w", err)
		}
		levelTypes, err := issueTypesByIDs(ctx, q, slices.Collect(maps.Values(level)))
		if err != nil {
			return nil, err
		}
		maps.Copy(parents, level)
		maps.Copy(types, levelTypes)
		frontier = nil
		for _, parent := range level {
			if !reached[parent] && types[parent].IsContainer() {
				reached[parent] = true
				frontier = append(frontier, parent)
			}
		}
	}
	chains := make(map[model.ID][]model.ID, len(ids))
	for _, id := range ids {
		chain, err := storage.EpicsAbove(id, func(child model.ID) (storage.Parent, bool) {
			parent, ok := parents[child]
			return storage.Parent{ID: parent, Container: types[parent].IsContainer()}, ok
		})
		if err != nil {
			return nil, err
		}
		chains[id] = chain
	}
	return chains, nil
}

// inheritedLabels derives what each id inherits: every label of every epic
// above it, nearest epic first (model.InheritedLabels along epicChains).
func inheritedLabels(ctx context.Context, q rowQueryer, ids []model.ID) (map[model.ID][]model.Inheritance, error) {
	chains, err := epicChains(ctx, q, ids)
	if err != nil {
		return nil, err
	}
	var epics []model.ID
	for _, chain := range chains {
		epics = append(epics, chain...)
	}
	slices.Sort(epics)
	labels, err := loadLabelsByIssueIDs(ctx, q, slices.Compact(epics))
	if err != nil {
		return nil, err
	}
	out := make(map[model.ID][]model.Inheritance, len(ids))
	for id, chain := range chains {
		out[id] = model.InheritedLabels(chain, func(epic model.ID) []model.Text { return model.Texts(labels[epic]) })
	}
	return out, nil
}

// labelHolders is every issue that has every one of labels, its own or
// inherited, judged by the rule hydration reads (model.HeldLabels over the
// issue's own labels and inheritedLabels). An issue has the first label only
// by carrying it or by sitting under an epic that does, so the carriers of the
// first and everything below them are the only candidates: one descent finds
// them, and one read of their labels and one climb judge them all.
// [LAW:one-source-of-truth]
func (s *Store) labelHolders(ctx context.Context, labels []string) ([]model.ID, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT issue_id FROM labels WHERE label = ?`, labels[0])
	if err != nil {
		return nil, fmt.Errorf("list the issues labeled %s: %w", labels[0], err)
	}
	defer rows.Close()
	var candidates []model.ID
	for rows.Next() {
		var id model.ID
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan an issue labeled %s: %w", labels[0], err)
		}
		candidates = append(candidates, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	seen := map[model.ID]bool{}
	for _, id := range candidates {
		seen[id] = true
	}
	for frontier := slices.Clone(candidates); len(frontier) > 0; {
		children, err := s.childIDsOfParents(ctx, frontier)
		if err != nil {
			return nil, err
		}
		frontier = nil
		for _, child := range children {
			if !seen[child] {
				seen[child] = true
				frontier = append(frontier, child)
				candidates = append(candidates, child)
			}
		}
	}
	own, err := loadLabelsByIssueIDs(ctx, s.db, candidates)
	if err != nil {
		return nil, err
	}
	inherited, err := inheritedLabels(ctx, s.db, candidates)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(candidates, func(id model.ID) bool {
		return !storage.HasEveryLabel(model.HeldLabels(model.Texts(own[id]), inherited[id]), labels)
	}), nil
}
