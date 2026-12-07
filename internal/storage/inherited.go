package storage

import "github.com/promptctl/links-issue-tracker/internal/model"

// EpicsAbove is the chain of epics an issue sits under, nearest first: its
// parent, that parent's parent, and so on while each is a container, ending at
// a parent that is not one or at the first parent already on the chain (a
// parent cycle). parentOf names an issue's parent, as ReadParent picks it, and
// whether that parent is a container; ok is false for a parentless issue.
//
// It is the one climb: the labels a ticket inherits and the blocks its epics
// pass down to it are read along this chain, so they always name the same
// epics. [LAW:one-source-of-truth]
func EpicsAbove(issue model.ID, parentOf func(model.ID) (parent model.ID, container, ok bool)) []model.ID {
	var chain []model.ID
	seen := map[model.ID]bool{issue: true}
	for at := issue; ; {
		parent, container, ok := parentOf(at)
		if !ok || !container || seen[parent] {
			return chain
		}
		seen[parent] = true
		chain = append(chain, parent)
		at = parent
	}
}
