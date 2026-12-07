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

// labelHolders is every issue that has label, its own or inherited: the issues
// carrying it, and each issue under one of them whose chain of epics
// (epicChains, the climb hydration reads too) passes through a carrier. The
// descent from the carriers only finds candidates; the climb decides, so a
// child restored data gives two parents has the label only through the parent
// it is read under. [LAW:one-source-of-truth]
func (s *Store) labelHolders(ctx context.Context, label string) ([]model.ID, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT issue_id FROM labels WHERE label = ?`, label)
	if err != nil {
		return nil, fmt.Errorf("list the issues labeled %s: %w", label, err)
	}
	defer rows.Close()
	carriers := map[model.ID]bool{}
	var holders []model.ID
	for rows.Next() {
		var id model.ID
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan an issue labeled %s: %w", label, err)
		}
		carriers[id] = true
		holders = append(holders, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var candidates []model.ID
	seen := maps.Clone(carriers)
	for frontier := slices.Clone(holders); len(frontier) > 0; {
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
	chains, err := epicChains(ctx, s.db, candidates)
	if err != nil {
		return nil, err
	}
	for _, candidate := range candidates {
		if slices.ContainsFunc(chains[candidate], func(epic model.ID) bool { return carriers[epic] }) {
			holders = append(holders, candidate)
		}
	}
	return holders, nil
}
