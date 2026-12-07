package storage

import (
	"cmp"
	"context"
	"maps"
	"slices"

	"github.com/promptctl/links-issue-tracker/internal/model"
)

// StoredIssue is one issue as its engine stores it: every field a read
// returns, with no lifecycle yet, beside the status its row records. A
// container's row records no status of its own; its state is derived from its
// children's, which is why the graph, holding every row, is what hydrates it.
type StoredIssue struct {
	Issue  model.Issue
	Status model.StatusView
}

// StructuralRelationTypes are the edges an issue's relations are read from:
// parentage and dependency. related-to is not among them, so a batch read of
// relations never hydrates a related issue it has no slot for.
// [LAW:one-source-of-truth] Every engine's relations read and the graph read
// these types.
var StructuralRelationTypes = []model.RelationType{model.RelBlockedBy, model.RelParentChild}

// LiveFilter lists the live issues: neither archived nor deleted, and not
// started or active. They are the workable population a queue is drawn from,
// and the issues whose blocked-by edges a dependency order reads.
// [LAW:one-source-of-truth] The memory engine's DependencyOrder and the graph
// select the live set by this filter; the SQL engine's liveIssueIDs is its
// rendering over state rows.
var LiveFilter = ListIssuesFilter{Statuses: CategoryCriteria(model.CategoryNotStarted, model.CategoryActive)}

// VisibleUnder decides whether a child counts toward its container's derived
// state. A live container shows only live children, so archiving a child
// removes it from the epic's progress; a container that is itself out of the
// flow keeps its whole child set, so an archived epic's state stays the state
// it had when it left rather than collapsing to an empty container's open.
// The SQL engine's scanChildStates is this rule rendered as a WHERE clause.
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

// StateRow is what a container's state reads of one child: its type, the
// status its row records, and its retention, which decides whether it counts.
type StateRow struct {
	ID        model.ID
	IssueType model.IssueType
	Status    model.StatusView
	Retention model.Retention
}

// ChildStates is the states row's state derives from: none for a leaf, whose
// state is its own status, and for a container each child VisibleUnder it, in
// the order childrenOf gives them, a container child's state composed from its
// own children's in turn. A container that is its own
// descendant has no state to derive, so the descent refuses the loop with
// ParentCycleError, naming it from the container nearest the child up to the
// child, rather than descending into it again. [LAW:no-silent-failure]
//
// The SQL engine descends a level of every container at once
// (childStatesBelow), the same rule batched for the planner.
func ChildStates(row StateRow, childrenOf func(model.ID) []StateRow, set model.StatusSet) ([]model.State, error) {
	return containerChildStates(row, &chain{id: row.ID}, childrenOf, set)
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

func childStatesAlong(container StateRow, below *chain, childrenOf func(model.ID) []StateRow, set model.StatusSet) ([]model.State, error) {
	states := []model.State{}
	for _, child := range childrenOf(container.ID) {
		if !VisibleUnder(container.Retention, child.Retention) {
			continue
		}
		if loop := below.loopTo(child.ID); len(loop) > 0 {
			return nil, ParentCycleError{Cycle: loop}
		}
		grandchildren, err := containerChildStates(child, &chain{id: child.ID, up: below}, childrenOf, set)
		if err != nil {
			return nil, err
		}
		states = append(states, model.StateOf(child.IssueType, child.Status, grandchildren, set))
	}
	return states, nil
}

// containerChildStates is a row's children's states when it is a container
// and none when it is a leaf, whose state is its own status.
func containerChildStates(row StateRow, below *chain, childrenOf func(model.ID) []StateRow, set model.StatusSet) ([]model.State, error) {
	if !row.IssueType.IsContainer() {
		return nil, nil
	}
	return childStatesAlong(row, below, childrenOf, set)
}

// BucketRelations sorts the structural edges incident to focalID into the
// four relation slices, each counterpart taken from issuesByID; an edge whose
// counterpart is not there is not in the result, and a child two parent edges
// name is read under ReadParent's. It is the one reading of "src blocked-by
// dst" and "src child-of dst". [LAW:single-enforcer]
// Children come back in sibling order, because siblings compare on their own
// keys; the blocked-by and blocks lists cross frames, so the caller sorts them
// in tree order with the ancestry it holds.
func BucketRelations(focalID model.ID, relations []model.Relation, issuesByID map[model.ID]model.Issue) IssueRelations {
	out := IssueRelations{Children: []model.Issue{}, BlockedBy: []model.Issue{}, Blocks: []model.Issue{}}
	for _, rel := range relations {
		var bucket *[]model.Issue
		var otherID model.ID
		switch {
		case rel.Type == model.RelBlockedBy && rel.SrcID == focalID:
			bucket, otherID = &out.BlockedBy, rel.DstID
		case rel.Type == model.RelBlockedBy && rel.DstID == focalID:
			bucket, otherID = &out.Blocks, rel.SrcID
		case rel.Type == model.RelParentChild && rel.DstID == focalID:
			bucket, otherID = &out.Children, rel.SrcID
		case rel.Type == model.RelParentChild && rel.SrcID == focalID:
			otherID = rel.DstID
		default:
			continue
		}
		other, present := issuesByID[otherID]
		if !present {
			continue
		}
		if bucket == nil {
			out.Parent = ReadParent(out.Parent, other)
			continue
		}
		*bucket = append(*bucket, other)
	}
	SortSiblings(out.Children)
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
// Nothing it returns shares a slice a caller could write through into it.
// [LAW:types-are-the-program]
type IssueGraph struct {
	issues       []model.Issue
	byID         map[model.ID]model.Issue
	incident     map[model.ID][]model.Relation
	parents      map[model.ID]model.ID
	ancestry     RankAncestry
	framingEdges int
	live         []model.ID
	dependencies []DependencyEdge
}

// NewIssueGraph hydrates every stored issue under set and reads relations,
// which may hold any edge type: the graph keeps the structural ones. Each issue
// gets its container state from its children's (ChildStates) and the labels it
// inherits along EpicsAbove, as the engines' hydration derives them, and a
// parent loop either derivation would have to walk is refused with
// ParentCycleError.
func NewIssueGraph(rows []StoredIssue, relations []model.Relation, set model.StatusSet) (IssueGraph, error) {
	stored := make(map[model.ID]StoredIssue, len(rows))
	for _, row := range rows {
		stored[row.Issue.ID] = row
	}
	structural := slices.DeleteFunc(slices.Clone(relations), func(rel model.Relation) bool {
		return !slices.Contains(StructuralRelationTypes, rel.Type)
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
	for _, kids := range children {
		slices.SortFunc(kids, func(a, b StoredIssue) int {
			return cmp.Or(cmp.Compare(a.Issue.Rank, b.Issue.Rank), cmp.Compare(a.Issue.ID, b.Issue.ID))
		})
	}
	childrenOf := func(id model.ID) []StateRow {
		rows := make([]StateRow, len(children[id]))
		for i, child := range children[id] {
			rows[i] = stateRowOf(child)
		}
		return rows
	}

	parents := ParentsByChild(structural)
	parentOf := func(child model.ID) (Parent, bool) {
		parent, ok := parents[child]
		held, present := stored[parent]
		return Parent{ID: parent, Container: present && held.Issue.IssueType.IsContainer()}, ok && present
	}
	byID := make(map[model.ID]model.Issue, len(rows))
	issues := make([]model.Issue, 0, len(rows))
	for _, row := range rows {
		states, err := ChildStates(stateRowOf(row), childrenOf, set)
		if err != nil {
			return IssueGraph{}, err
		}
		epics, err := EpicsAbove(row.Issue.ID, parentOf)
		if err != nil {
			return IssueGraph{}, err
		}
		row.Issue.Inherited = model.InheritedLabels(epics, func(epic model.ID) []model.Text { return stored[epic].Issue.Labels })
		issue, err := model.HydrateRow(row.Issue, row.Status, states, set)
		if err != nil {
			return IssueGraph{}, err
		}
		byID[issue.ID] = issue
		issues = append(issues, issue)
	}

	ancestry := NewRankAncestry(links)
	order, err := IssueOrdering(nil, ancestry, set)
	if err != nil {
		return IssueGraph{}, err
	}
	slices.SortStableFunc(issues, order)

	liveCriteria, err := ParseIssueCriteria(LiveFilter)
	if err != nil {
		return IssueGraph{}, err
	}
	liveSet := map[model.ID]struct{}{}
	var live []model.ID
	for _, issue := range issues {
		if liveCriteria.Selects(issue) {
			liveSet[issue.ID] = struct{}{}
			live = append(live, issue.ID)
		}
	}
	return IssueGraph{
		issues:       issues,
		byID:         byID,
		incident:     incident,
		parents:      parents,
		ancestry:     ancestry,
		framingEdges: len(links),
		live:         live,
		dependencies: DependencyEdgesBetween(liveSet, structural),
	}, nil
}

// DependencyEdgesBetween is the blocked-by edges whose two ends are both in
// live, in (dependent, dependency) order: what a dependency order reads.
func DependencyEdgesBetween(live map[model.ID]struct{}, relations []model.Relation) []DependencyEdge {
	var edges []DependencyEdge
	for _, rel := range relations {
		_, srcLive := live[rel.SrcID]
		_, dstLive := live[rel.DstID]
		if rel.Type == model.RelBlockedBy && srcLive && dstLive {
			edges = append(edges, DependencyEdge{Dependent: rel.SrcID, Dependency: rel.DstID})
		}
	}
	slices.SortFunc(edges, func(a, b DependencyEdge) int {
		return cmp.Or(cmp.Compare(a.Dependent, b.Dependent), cmp.Compare(a.Dependency, b.Dependency))
	})
	return edges
}

func stateRowOf(row StoredIssue) StateRow {
	return StateRow{ID: row.Issue.ID, IssueType: row.Issue.IssueType, Status: row.Status, Retention: row.Issue.Retention()}
}

// Issues is every issue, archived and deleted included, in tree order.
func (g IssueGraph) Issues() []model.Issue {
	return slices.Clone(g.issues)
}

// Live is the live issues (LiveFilter) in tree order, each with its
// relations.
func (g IssueGraph) Live() []IssueRelations {
	out := make([]IssueRelations, len(g.live))
	for i, id := range g.live {
		out[i] = g.relationsOf(id)
	}
	return out
}

// GetRelationsByIDs is each id's relations, as the engine's GetRelationsByIDs
// answers it; an id the graph holds no issue for is absent.
func (g IssueGraph) GetRelationsByIDs(_ context.Context, ids []model.ID) (map[model.ID]IssueRelations, error) {
	out := make(map[model.ID]IssueRelations, len(ids))
	for _, id := range ids {
		if _, held := g.byID[id]; held {
			out[id] = g.relationsOf(id)
		}
	}
	return out, nil
}

func (g IssueGraph) relationsOf(id model.ID) IssueRelations {
	rel := BucketRelations(id, g.incident[id], g.byID)
	rel.Issue = g.byID[id]
	g.ancestry.Sort(rel.BlockedBy)
	g.ancestry.Sort(rel.Blocks)
	return rel
}

// DependencyOrder is the blocked-by edges between live issues in tree order,
// as the engine's DependencyOrder reads them.
func (g IssueGraph) DependencyOrder(context.Context) (DependencyOrder, error) {
	return NewDependencyOrder(g.ancestry, g.dependencies), nil
}

// ParentByChild is RelationStore.ParentByChild's answer over the graph.
func (g IssueGraph) ParentByChild() map[model.ID]model.ID {
	return maps.Clone(g.parents)
}

// FramingEdges is how many framing edges tree order was built from, and
// AncestryShape what building it met: the facts an engine reports to its rank
// observer for every whole-ancestry read.
func (g IssueGraph) FramingEdges() int { return g.framingEdges }

// AncestryShape is what building the graph's tree order met.
func (g IssueGraph) AncestryShape() AncestryShape { return g.ancestry.Shape() }
