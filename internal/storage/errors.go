package storage

import (
	"fmt"
	"strings"

	"github.com/promptctl/links-issue-tracker/internal/model"
)

// NotFoundError is the contract's answer to "you named something that isn't
// there". Every engine returns it — wrapped or bare, matched with errors.As —
// for a read or a mutation against an id no issue, comment, or relation holds.
// It is part of the contract precisely because callers dispatch on it: the CLI
// maps it to its own exit code, so an engine that reported absence as a plain
// error would change observable behavior without changing a signature.
// [LAW:types-are-the-program] The classification lives in the type, never in
// message text a second engine would have to spell identically.
type NotFoundError struct {
	Entity string
	ID     model.ID
}

func (e NotFoundError) Error() string {
	return fmt.Sprintf("%s %q not found", e.Entity, e.ID)
}

// RelationExistsError is the contract's answer to adding an edge the graph
// already holds: the edge asked for is in place and, for a single-valued
// type, is its src's only edge of that type. The request is satisfied rather
// than refused, and a rerun gets the same answer: there is nothing to add and
// nothing to retry. Every engine returns it, so the CLI classifies
// the answer by its type and never by an engine's message or SQL error code.
// [LAW:types-are-the-program] [LAW:one-source-of-truth]
type RelationExistsError struct {
	SrcID model.ID
	DstID model.ID
	Type  model.RelationType
}

var _ model.StateRequestError = RelationExistsError{}

func (e RelationExistsError) Error() string {
	return fmt.Sprintf("relation src=%s dst=%s type=%s already exists, so there is nothing to add", e.SrcID, e.DstID, e.Type)
}

// Satisfied is always true: an edge that exists is the state the add asked for.
func (RelationExistsError) Satisfied() bool { return true }

// RelationAbsentError is the contract's answer to removing edges a src does
// not hold: clearing the parent of an issue that has none. The state asked
// for already holds, so the request is satisfied rather than refused, the
// mirror of RelationExistsError. `lit parent clear` and a bulk file's
// `parent: ""` both answer with it, so the two say one thing about one state.
// [LAW:one-source-of-truth]
type RelationAbsentError struct {
	SrcID model.ID
	Type  model.RelationType
}

var _ model.StateRequestError = RelationAbsentError{}

func (e RelationAbsentError) Error() string {
	return fmt.Sprintf("%s has no %s relation, so there is nothing to remove", e.SrcID, e.Type)
}

// Satisfied is always true: no edge is the state the removal asked for.
func (RelationAbsentError) Satisfied() bool { return true }

// RecordConflictError is a write refused because two sides hold one
// store-wide record — the same key — with different content, under a
// declaration whose tie settles no such pair. Nothing was written: no side's
// row is kept over the other's silently. Each conflict names the collection
// and the key. [LAW:no-silent-failure]
type RecordConflictError struct {
	Conflicts []model.Conflict
}

func (e RecordConflictError) Error() string {
	names := make([]string, len(e.Conflicts))
	for i, conflict := range e.Conflicts {
		names[i] = conflict.String()
	}
	return fmt.Sprintf("refusing to settle %d record(s) held with different content on the two sides: %s", len(e.Conflicts), strings.Join(names, "; "))
}
