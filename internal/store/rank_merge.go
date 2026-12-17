package store

import (
	"fmt"
	"slices"

	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// RankConflictError names an order a merge would reverse.
type RankConflictError struct {
	Side          string
	Before, After model.ID
}

func (e RankConflictError) Error() string {
	return fmt.Sprintf("unresolved rank ordering conflict: the %s order places %s before %s, but the merge would reverse them. The local branch is unchanged.", e.Side, e.Before, e.After)
}

// A rank is meaningful only among siblings. Each snapshot keeps the same
// (key, ID) order that collision repair preserves. [LAW:one-source-of-truth]
type rankSnapshot struct {
	rows   []rankedIssue
	keys   map[model.ID]string
	parent map[model.ID]model.ID
}

func snapshotRanks(export model.Export) rankSnapshot {
	rows := placedIssues(export)
	slices.SortFunc(rows, compareRankedIssues)
	keys := make(map[model.ID]string, len(rows))
	for _, row := range rows {
		keys[row.id] = row.rank
	}
	retention := make(map[model.ID]model.Retention, len(export.Issues))
	for _, issue := range export.Issues {
		retention[issue.ID] = issue.Retention()
	}
	var links []model.Relation
	for _, rel := range export.Relations {
		if parent, ok := retention[rel.DstID]; ok && storage.Frames(rel, parent) {
			links = append(links, rel)
		}
	}
	parents := storage.ParentsByChild(links)
	return rankSnapshot{rows, keys, parents}
}

func checkRankMerge(base, local, remote, merged model.Export) error {
	if len(base.Issues) == 0 {
		return nil
	}
	b, l, r, m := snapshotRanks(base), snapshotRanks(local), snapshotRanks(remote), snapshotRanks(merged)
	if err := m.checkPlacements("local", b, l, r); err != nil {
		return err
	}
	return m.checkPlacements("remote", b, r, l)
}

// fixedNeighbors identifies each row's gap by the preceding sibling
// whose key and parent stayed fixed across the two snapshots. A respace
// alone cannot move a row across such a sibling.
func (s rankSnapshot) fixedNeighbors(other rankSnapshot) map[model.ID]model.ID {
	last := map[model.ID]model.ID{}
	gaps := map[model.ID]model.ID{}
	for _, row := range s.rows {
		parent := s.parent[row.id]
		if row.rank == other.keys[row.id] && parent == other.parent[row.id] {
			last[parent] = row.id
		} else {
			gaps[row.id] = last[parent]
		}
	}
	return gaps
}

// [LAW:no-silent-failure] A disjoint placement among respaced peers can
// acquire a distinct but wrong key. Check order, including the case where
// both sides rewrote the placed row and only its neighbors stayed fixed.
func (m rankSnapshot) checkPlacements(side string, base, source, other rankSnapshot) error {
	before, after := base.fixedNeighbors(other), other.fixedNeighbors(base)
	// In source order, an inversion involves a placement if this row is
	// one or an earlier placement would now come after it. Two maxima per
	// frame suffice, including when the reversed pair isn't adjacent.
	type frontier struct{ all, placed rankedIssue }
	frames := map[model.ID]frontier{}
	for _, row := range source.rows {
		id := row.id
		parent := source.parent[id]
		if m.keys[id] == "" || m.parent[id] != parent {
			continue
		}
		if other.keys[id] != "" && parent == base.parent[id] && (other.parent[id] != parent || before[id] != after[id]) {
			// The peer changed frames or crossed a stationary sibling in the
			// other workspace. A placement into a new frame on this side
			// still counts, even though the other side sees its old parent.
			continue
		}
		placed := row.rank != base.keys[id] || parent != base.parent[id]
		f := frames[parent]
		prior := f.placed
		if placed {
			prior = f.all
		}
		next := rankedIssue{id: id, rank: m.keys[id]}
		if compareRankedIssues(prior, next) > 0 {
			return RankConflictError{Side: side, Before: prior.id, After: id}
		}
		if compareRankedIssues(next, f.all) > 0 {
			f.all = next
		}
		if placed {
			f.placed = next
		}
		frames[parent] = f
	}
	return nil
}
