package storage

import (
	"cmp"
	"context"
	"maps"
	"slices"

	"github.com/promptctl/links-issue-tracker/internal/model"
)

// StoredIssue is one issue as its engine stores it: every field a read
// returns, with no lifecycle and no inherited labels yet, beside the status its
// row records. A container's row records no status of its own; its state is
// derived from its children's, which is why hydration reads more than the row.
type StoredIssue struct {
	Issue  model.Issue
	Status model.StatusView
}

// StructuralRelationTypes are the edges an issue's relations are read from:
// parentage and dependency. related-to is not among them, so a batch read of
// relations never hydrates a related issue it has no slot for. A fresh slice
// each call, so no caller can change what another reads.
// [LAW:one-source-of-truth] Every engine's relations read and the graph read
// these types.
func StructuralRelationTypes() []model.RelationType {
	return []model.RelationType{model.RelBlockedBy, model.RelParentChild}
}

// VisibleUnder decides whether a child counts toward its container's derived
// state. A live container shows only live children, so archiving a child
// removes it from the epic's progress; a container that is itself out of the
// flow keeps its whole child set, so an archived epic's state stays the state
// it had when it left rather than collapsing to an empty container's open.
func VisibleUnder(parent, child model.Retention) bool {
	return model.Frozen(parent) || !model.Frozen(child)
}

// Frames reports whether rel places its child in its parent's frame: a
// parent-child edge whose parent is not deleted. A deleted container frames
// nothing, so its child falls back to the top level. The SQL engine's
// frameColumn and rankLinksQuery are this rule rendered for the planner.
func Frames(rel model.Relation, parent model.Retention) bool {
	_, deleted := parent.(model.Deleted)
	return rel.Type == model.RelParentChild && !deleted
}

// ParentsByChild maps each child to its parent over relations, keeping the
// lower parent id when restored data gives a child two, whatever either
// parent's retention: the rule [RelationStore.ParentByChild] states.
func ParentsByChild(relations []model.Relation) map[model.ID]model.ID {
	out := map[model.ID]model.ID{}
	for _, rel := range relations {
		if held, ok := out[rel.SrcID]; rel.Type == model.RelParentChild && (!ok || rel.DstID < held) {
			out[rel.SrcID] = rel.DstID
		}
	}
	return out
}

// ParentsOf is the parent EpicsAbove climbs to from each child: the one
// parents names, a container when typeOf says the stored issue is one. A
// parent no issue is stored for ends the climb like a leaf parent does.
// [LAW:one-source-of-truth] Every reader of inherited labels climbs through
// this one reading.
func ParentsOf(parents map[model.ID]model.ID, typeOf func(model.ID) (model.IssueType, bool)) func(model.ID) (Parent, bool) {
	return func(child model.ID) (Parent, bool) {
		parent, ok := parents[child]
		issueType, stored := typeOf(parent)
		return Parent{ID: parent, Container: stored && issueType.IsContainer()}, ok && stored
	}
}

// StateRow is what a container's state reads of one child: its type, the
// status its row records, and its retention, which decides whether it counts.
type StateRow struct {
	ID        model.ID
	IssueType model.IssueType
	Status    model.StatusView
	Retention model.Retention
}

// ContainerStates is, for each container among rows, the states its own state
// derives from: each child VisibleUnder it, in the order childrenOf gives
// them, a container child's state composed from its own children's in turn.
// It descends one level of the hierarchy at a time, asking childrenOf for the
// children of every container on the level at once, which is what lets an
// engine answer a level with one query. A container that is its own
// descendant has no state to derive, so the descent refuses the loop with
// ParentCycleError, naming it from the container nearest the child up to the
// child, rather than descending into it again. [LAW:no-silent-failure]
// [LAW:single-enforcer] The one descent: both engines and the graph derive
// every container's state through it.
func ContainerStates(rows []StateRow, childrenOf func(containers []model.ID) (map[model.ID][]StateRow, error), set model.StatusSet) (map[model.ID][]model.State, error) {
	level := make([]descended, 0, len(rows))
	for _, row := range rows {
		if row.IssueType.IsContainer() {
			level = append(level, descended{row: row, chain: &chain{id: row.ID}})
		}
	}
	return statesBelow(level, childrenOf, set)
}

// descended is a container reached by the descent, with the chain of
// containers it was reached through, itself nearest.
type descended struct {
	row   StateRow
	chain *chain
}

// chain is the containers a descent passed through to reach a row, nearest
// first.
type chain struct {
	id model.ID
	up *chain
}

// loopTo returns the chain from its nearest container up to id, or nothing
// when id is not on it.
func (c *chain) loopTo(id model.ID) []model.ID {
	var loop []model.ID
	for at := c; at != nil; at = at.up {
		loop = append(loop, at.id)
		if at.id == id {
			return loop
		}
	}
	return nil
}

func statesBelow(level []descended, childrenOf func([]model.ID) (map[model.ID][]StateRow, error), set model.StatusSet) (map[model.ID][]model.State, error) {
	states := make(map[model.ID][]model.State, len(level))
	if len(level) == 0 {
		return states, nil
	}
	ids := make([]model.ID, len(level))
	for i, at := range level {
		ids[i] = at.row.ID
	}
	children, err := childrenOf(ids)
	if err != nil {
		return nil, err
	}
	type counted struct {
		parent model.ID
		row    StateRow
	}
	var visible []counted
	var deeper []descended
	reached := map[model.ID]bool{}
	for _, at := range level {
		for _, child := range children[at.row.ID] {
			if !VisibleUnder(at.row.Retention, child.Retention) {
				continue
			}
			if loop := at.chain.loopTo(child.ID); len(loop) > 0 {
				return nil, ParentCycleError{Cycle: loop}
			}
			visible = append(visible, counted{parent: at.row.ID, row: child})
			if child.IssueType.IsContainer() && !reached[child.ID] {
				reached[child.ID] = true
				deeper = append(deeper, descended{row: child, chain: &chain{id: child.ID, up: at.chain}})
			}
		}
	}
	grandchildren, err := statesBelow(deeper, childrenOf, set)
	if err != nil {
		return nil, err
	}
	for _, c := range visible {
		state, err := model.StateOf(c.row.IssueType, c.row.Status, grandchildren[c.row.ID], set)
		if err != nil {
			return nil, err
		}
		states[c.parent] = append(states[c.parent], state)
	}
	return states, nil
}

// Hydrate is a stored issue as every read returns it: its lifecycle composed
// from its status and, for a container, its children's states (from
// ContainerStates), and the labels it inherits from the epics above it
// (EpicsAbove along parentOf, each epic's own labels from labelsOf).
// [LAW:single-enforcer] The memory engine and the graph hydrate each issue
// here; the SQL engine batches the same two derivations by query.
func Hydrate(row StoredIssue, states []model.State, parentOf func(model.ID) (Parent, bool), labelsOf func(model.ID) []model.Text, set model.StatusSet) (model.Issue, error) {
	epics, err := EpicsAbove(row.Issue.ID, parentOf)
	if err != nil {
		return model.Issue{}, err
	}
	row.Issue.Inherited = model.InheritedLabels(epics, labelsOf)
	return model.HydrateRow(row.Issue, row.Status, states, set)
}

// BucketRelations sorts the structural edges incident to focalID into the
// four relation slices, each counterpart taken from issuesByID; an edge whose
// counterpart is not there is not in the result, and a child two parent edges
// name is read under ReadParent's. Each end of an edge is read on its own, so
// an edge from an issue to itself is both of its readings. It is the one
// reading of "src blocked-by dst" and "src child-of dst". [LAW:single-enforcer]
// Children come back in sibling order, because siblings compare on their own
// keys; the blocked-by and blocks lists cross frames, so the caller sorts them
// in tree order with the ancestry it holds.
func BucketRelations(focalID model.ID, relations []model.Relation, issuesByID map[model.ID]model.Issue) IssueRelations {
	out := IssueRelations{Children: []model.Issue{}, BlockedBy: []model.Issue{}, Blocks: []model.Issue{}}
	for _, rel := range relations {
		src, srcHeld := issuesByID[rel.SrcID]
		dst, dstHeld := issuesByID[rel.DstID]
		switch rel.Type {
		case model.RelBlockedBy:
			// src blocked-by dst: src waits, dst is what it waits for.
			if rel.SrcID == focalID && dstHeld {
				out.BlockedBy = append(out.BlockedBy, dst)
			}
			if rel.DstID == focalID && srcHeld {
				out.Blocks = append(out.Blocks, src)
			}
		case model.RelParentChild:
			if rel.SrcID == focalID && dstHeld {
				out.Parent = ReadParent(out.Parent, dst)
			}
			if rel.DstID == focalID && srcHeld {
				out.Children = append(out.Children, src)
			}
		}
	}
	SortSiblings(out.Children)
	return out
}

// BlockedByEdges is relations' blocked-by edges as dependency edges, in
// (dependent, dependency) order: the order the SQL engine reads them in.
func BlockedByEdges(relations []model.Relation) []DependencyEdge {
	var edges []DependencyEdge
	for _, rel := range relations {
		if rel.Type == model.RelBlockedBy {
			edges = append(edges, DependencyEdge{Dependent: rel.SrcID, Dependency: rel.DstID})
		}
	}
	slices.SortFunc(edges, func(a, b DependencyEdge) int {
		return cmp.Or(cmp.Compare(a.Dependent, b.Dependent), cmp.Compare(a.Dependency, b.Dependency))
	})
	return edges
}

// LiveDependencies keeps the edges between two live issues, deduped, in the
// order given. An edge with an endpoint outside live (closed, archived or
// deleted work) says nothing about where live work sits, and one edge counted
// twice would leave its dependent blocked by a dependency that is only placed
// once. [LAW:single-enforcer] Every dependency order, the rank repair and
// doctor's rank checks keep their edges here.
func LiveDependencies(edges []DependencyEdge, live map[model.ID]struct{}) []DependencyEdge {
	seen := make(map[DependencyEdge]struct{}, len(edges))
	out := make([]DependencyEdge, 0, len(edges))
	for _, e := range edges {
		_, dependencyLive := live[e.Dependency]
		_, dependentLive := live[e.Dependent]
		if _, dup := seen[e]; dup || !dependencyLive || !dependentLive {
			continue
		}
		seen[e] = struct{}{}
		out = append(out, e)
	}
	return out
}

// IssueGraph is a whole store read once: every issue hydrated, the structural
// relations between them, and tree order. A command that reads the whole
// queue, its relations, claim evidence and the dependency order derives all of
// them from one graph instead of reading the store once for each, so a row is
// read once per command however many of those answers it appears in.
//
// It answers GetRelationsByIDs and DependencyOrder exactly as the engine it
// was read from does, so code written against those two reads takes either.
// The slices it returns are its caller's; the issues in them share their label
// slices with the graph, as every hydrated issue shares its own, and no reader
// writes into them.
//
// It is an interface so that only NewIssueGraph can make one: there is no
// graph of a store that was not read, and a nil one fails at its first use
// rather than answering as an empty store. [LAW:types-are-the-program]
type IssueGraph interface {
	// Issues is every issue, archived and deleted included, in tree order.
	Issues() []model.Issue
	// IssueCount is how many issues the graph holds.
	IssueCount() int
	// Live is the live issues (model.InPlay) in tree order, each with its
	// relations: the workable population a queue is drawn from, and the issues
	// whose blocked-by edges a dependency order reads.
	Live() []IssueRelations
	// GetRelationsByIDs is each id's relations, as the engine's answers it;
	// an id the graph holds no issue for is absent.
	GetRelationsByIDs(ctx context.Context, ids []model.ID) (map[model.ID]IssueRelations, error)
	// DependencyOrder is the blocked-by edges between live issues in tree
	// order, as the engine's reads them.
	DependencyOrder(ctx context.Context) (DependencyOrder, error)
	// ParentByChild is RelationStore.ParentByChild's answer over the graph.
	ParentByChild() map[model.ID]model.ID
	// read seals the interface: no type outside this package can implement
	// it, so every IssueGraph is one NewIssueGraph read.
	read()
}

// AncestryReport receives what building a graph's tree order read and met:
// the framing edges, and the ancestry's shape.
type AncestryReport func(framingEdges int, shape AncestryShape)

type issueGraph struct {
	issues       []model.Issue
	byID         map[model.ID]model.Issue
	incident     map[model.ID][]model.Relation
	parents      map[model.ID]model.ID
	ancestry     RankAncestry
	live         []model.ID
	dependencies []DependencyEdge
}

// NewIssueGraph hydrates every stored issue under set (Hydrate, with every
// container's states from ContainerStates) and reads relations, which may hold
// any edge type: the graph keeps the structural ones. A parent loop either
// derivation would have to walk is refused with ParentCycleError; rows are
// hydrated in id order, so which loop a store with two reports is fixed.
// report hears tree order's framing edges and shape before any row is
// hydrated, so a read that refuses a loop has still said what it met.
func NewIssueGraph(rows []StoredIssue, relations []model.Relation, set model.StatusSet, report AncestryReport) (IssueGraph, error) {
	rows = slices.SortedFunc(slices.Values(rows), func(a, b StoredIssue) int { return cmp.Compare(a.Issue.ID, b.Issue.ID) })
	stored := make(map[model.ID]StoredIssue, len(rows))
	for _, row := range rows {
		stored[row.Issue.ID] = row
	}
	types := StructuralRelationTypes()
	structural := slices.DeleteFunc(slices.Clone(relations), func(rel model.Relation) bool {
		return !slices.Contains(types, rel.Type)
	})
	slices.SortFunc(structural, RelationOrdering)

	var links []ParentLink
	children := map[model.ID][]StoredIssue{}
	incident := make(map[model.ID][]model.Relation, len(rows))
	for _, rel := range structural {
		incident[rel.SrcID] = append(incident[rel.SrcID], rel)
		if rel.DstID != rel.SrcID {
			incident[rel.DstID] = append(incident[rel.DstID], rel)
		}
		parent, parentStored := stored[rel.DstID]
		child, childStored := stored[rel.SrcID]
		if rel.Type != model.RelParentChild || !parentStored {
			continue
		}
		if Frames(rel, parent.Issue.Retention()) {
			links = append(links, ParentLink{ChildID: rel.SrcID, ParentID: rel.DstID, ParentRank: parent.Issue.Rank})
		}
		if childStored {
			children[rel.DstID] = append(children[rel.DstID], child)
		}
	}
	ancestry := NewRankAncestry(links)
	report(len(links), ancestry.Shape())

	for _, kids := range children {
		slices.SortFunc(kids, func(a, b StoredIssue) int {
			return cmp.Or(cmp.Compare(a.Issue.Rank, b.Issue.Rank), cmp.Compare(a.Issue.ID, b.Issue.ID))
		})
	}
	stateRows := make([]StateRow, len(rows))
	for i, row := range rows {
		stateRows[i] = stateRowOf(row)
	}
	states, err := ContainerStates(stateRows, func(containers []model.ID) (map[model.ID][]StateRow, error) {
		out := make(map[model.ID][]StateRow, len(containers))
		for _, id := range containers {
			for _, child := range children[id] {
				out[id] = append(out[id], stateRowOf(child))
			}
		}
		return out, nil
	}, set)
	if err != nil {
		return nil, err
	}
	parents := ParentsByChild(structural)
	parentOf := ParentsOf(parents, func(id model.ID) (model.IssueType, bool) {
		row, ok := stored[id]
		return row.Issue.IssueType, ok
	})
	labelsOf := func(epic model.ID) []model.Text { return stored[epic].Issue.Labels }
	byID := make(map[model.ID]model.Issue, len(rows))
	issues := make([]model.Issue, 0, len(rows))
	for _, row := range rows {
		issue, err := Hydrate(row, states[row.Issue.ID], parentOf, labelsOf, set)
		if err != nil {
			return nil, err
		}
		byID[issue.ID] = issue
		issues = append(issues, issue)
	}
	order, err := IssueOrdering(nil, ancestry, set)
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(issues, order)

	liveSet := map[model.ID]struct{}{}
	var live []model.ID
	for _, issue := range issues {
		if issue.InPlay() {
			liveSet[issue.ID] = struct{}{}
			live = append(live, issue.ID)
		}
	}
	return &issueGraph{
		issues:       issues,
		byID:         byID,
		incident:     incident,
		parents:      parents,
		ancestry:     ancestry,
		live:         live,
		dependencies: LiveDependencies(BlockedByEdges(structural), liveSet),
	}, nil
}

func stateRowOf(row StoredIssue) StateRow {
	return StateRow{ID: row.Issue.ID, IssueType: row.Issue.IssueType, Status: row.Status, Retention: row.Issue.Retention()}
}

func (g *issueGraph) Issues() []model.Issue { return slices.Clone(g.issues) }

func (g *issueGraph) IssueCount() int { return len(g.issues) }

func (g *issueGraph) Live() []IssueRelations {
	out := make([]IssueRelations, len(g.live))
	for i, id := range g.live {
		out[i] = g.relationsOf(id)
	}
	return out
}

func (g *issueGraph) GetRelationsByIDs(_ context.Context, ids []model.ID) (map[model.ID]IssueRelations, error) {
	out := make(map[model.ID]IssueRelations, len(ids))
	for _, id := range ids {
		if _, held := g.byID[id]; held {
			out[id] = g.relationsOf(id)
		}
	}
	return out, nil
}

func (g *issueGraph) relationsOf(id model.ID) IssueRelations {
	rel := BucketRelations(id, g.incident[id], g.byID)
	rel.Issue = g.byID[id]
	g.ancestry.Sort(rel.BlockedBy)
	g.ancestry.Sort(rel.Blocks)
	return rel
}

func (g *issueGraph) DependencyOrder(context.Context) (DependencyOrder, error) {
	return NewDependencyOrder(g.ancestry, g.dependencies), nil
}

func (g *issueGraph) ParentByChild() map[model.ID]model.ID { return maps.Clone(g.parents) }

func (g *issueGraph) read() {}
