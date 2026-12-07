package storage

import (
	"slices"

	"github.com/promptctl/links-issue-tracker/internal/model"
)

// Parent is an issue's parent as a climb reads it: its id, as ReadParent picks
// it, and whether it is a container, which decides whether the climb goes on.
type Parent struct {
	ID        model.ID
	Container bool
}

// EpicsAbove is the chain of epics an issue sits under, nearest first: its
// parent, that parent's parent, and so on while each is a container, ending at
// a parent that is not one or at an issue with no parent. parentOf names an
// issue's parent, and false for an issue that has none.
//
// It is the one climb: the labels a ticket inherits and the blocks its epics
// pass down to it are read along this chain, so they always name the same
// epics. [LAW:one-source-of-truth]
// [LAW:no-silent-failure] A chain that reaches an issue already on it is a
// stored parent loop, refused as ParentCycleError like every read that derives
// from the hierarchy, rather than ended where the loop closes.
func EpicsAbove(issue model.ID, parentOf func(model.ID) (Parent, bool)) ([]model.ID, error) {
	path := []model.ID{issue}
	for at := issue; ; {
		parent, ok := parentOf(at)
		if !ok || !parent.Container {
			return path[1:], nil
		}
		if looped := slices.Index(path, parent.ID); looped >= 0 {
			return nil, ParentCycleError{Cycle: path[looped:]}
		}
		path = append(path, parent.ID)
		at = parent.ID
	}
}
