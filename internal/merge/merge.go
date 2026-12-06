package merge

import (
	"reflect"
	"slices"
	"sort"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/model"
)

// MergeResult is the whole-export merge: the converged export plus the prose
// fields that diverged on both sides and need the calling agent's semantic
// merge. The export is reachable only through Settled (gated) or Provisional
// (explicitly named) for the same reason IssueResolution gates its row — a
// caller must not commit a provisional export while prose is unresolved.
// [LAW:single-enforcer] One merge policy lives in this package — the per-row
// field-aware decisions are ResolveIssue's; ThreeWay only fans it across the
// export and unions the append-only tables.
type MergeResult struct {
	export  model.Export
	Pending []ProsePending
	// Collisions are ids two disconnected stores minted independently — two
	// tickets wearing one name. Unlike Pending these are not a merge awaiting an
	// author's text: nothing about them is resolvable by combining, so they gate
	// the commit and travel to an operator whole. Empty on every ordinary merge.
	Collisions []Collision
	// Conflicts are keys of a store-wide record collection whose tie is
	// Conflicting that the two sides hold with different content. No side's
	// row is kept for one, so they withhold the export as Collisions do.
	// Empty on every ordinary merge.
	Conflicts []model.Conflict
	// StatusSettles is every ticket the merge moved off the status its winning
	// side stored (model.StatusSettle), for the store to record.
	StatusSettles []model.StatusSettle
}

// Settled returns the merged export to commit autonomously, and ok=true ONLY
// when no prose field anywhere in the export needs the agent, no id collided
// and no record conflicted. Any of the three being non-empty returns ok=false,
// so the autonomous-commit path can publish neither provisional prose nor an
// export in which one of two colliding tickets or conflicting records is
// silently the survivor. [LAW:no-silent-failure] the gate is the return value,
// not a convention.
func (r MergeResult) Settled() (model.Export, bool) {
	return r.export, len(r.Pending) == 0 && len(r.Collisions) == 0 && len(r.Conflicts) == 0
}

// Provisional returns the merged export carrying provisional prose values, for
// the reconcile boundary that persists the code-resolved fields while holding
// the Pending prose for the agent surface. The name marks the callsite that has
// accepted responsibility for the unresolved prose.
//
// ok=false when an id collided or a record conflicted: no level of
// provisionality makes two tickets under one name mergeable, or keeps one of two
// rows a collection declares must not be settled silently, so the export is
// withheld here rather than by the order in which a caller happens to check
// Collisions and Conflicts. [LAW:no-silent-failure]
func (r MergeResult) Provisional() (model.Export, bool) {
	return r.export, len(r.Collisions) == 0 && len(r.Conflicts) == 0
}

// side names which of the two exports a child row came from. It is a set so that
// one value spells "both sides" — the ordinary case — without a second type.
type side uint8

const (
	fromLocal side = 1 << iota
	fromRemote
	bothSides = fromLocal | fromRemote
)

// issueScope says, per surviving issue id, which sides' child rows describe it.
// Every merged id takes both, except one whose two sides were different tickets:
// there the surviving row is ours alone, so their relations, comments, labels and
// events describe work it never did and unioning them would fuse the pair one
// level below the fields. The other exception is a ticket one side dropped and
// the other edited: only the edited side holds it, so only its child rows do.
// [LAW:types-are-the-program] which rows belong is a fact about (id, side), so
// that is the shape the child merges read.
type issueScope map[model.ID]side

// admits reports whether a child row of issueID, read from that side, belongs to
// the merged export. An id the merge dropped admits neither side.
func (s issueScope) admits(issueID model.ID, from side) bool { return s[issueID]&from != 0 }

// sidedRows is one side's rows together with the side they came from.
type sidedRows[T any] struct {
	from side
	rows []T
}

// bothSidesOf walks locals then remotes, the order that keeps a remote row the
// tie-winner on a shared key.
func bothSidesOf[T any](locals, remotes []T) []sidedRows[T] {
	return []sidedRows[T]{{from: fromLocal, rows: locals}, {from: fromRemote, rows: remotes}}
}

// ThreeWay merges local and remote from their base, carrying the record
// collections records declares: a store passes the registry it holds, so the
// rules it merges by are the ones it restores and takes by.
func ThreeWay(records model.Registry, base model.Export, local model.Export, remote model.Export) (MergeResult, error) {
	merged := model.Export{
		Version:     model.ExportVersion,
		WorkspaceID: local.WorkspaceID,
		ExportedAt:  local.ExportedAt,
	}
	// Store-wide records belong to no issue, so they merge before any issue is
	// compared; the purges among them are then applied to every side before a
	// single row is compared, so a purged id is in none of the three and
	// nothing below can keep it — not an edit on the other side, which would
	// otherwise outrank a removal, and not a union of unrelated histories.
	// [LAW:single-enforcer] the rows go through ApplyPurges, the one place a
	// purge is applied.
	conflicts := records.MergeStoreWide(&merged, base, local, remote)
	base, local, remote = records.ApplyPurges(base, merged.Purges), records.ApplyPurges(local, merged.Purges), records.ApplyPurges(remote, merged.Purges)
	// Every side is carried onto the statuses the merged config puts in force
	// before anything compares them, so a status one side's apply renamed is the
	// same status on the side that wrote it under the old name.
	held, err := model.InForce(merged.ConfigApplies)
	if err != nil {
		return MergeResult{}, err
	}
	set, err := held.Statuses()
	if err != nil {
		return MergeResult{}, err
	}
	var carried [3]carriedSide
	for i, side := range []model.Export{base, local, remote} {
		if carried[i], err = carryOnto(side, merged.ConfigApplies, held, set); err != nil {
			return MergeResult{}, err
		}
	}
	base, local, remote = carried[0].export, carried[1].export, carried[2].export
	localNewest, remoteNewest := newestStatusEvents(local.Events), newestStatusEvents(remote.Events)

	baseMap := mapIssues(base.Issues)
	localMap := mapIssues(local.Issues)
	remoteMap := mapIssues(remote.Issues)

	allIDs := unionIssueIDs(baseMap, localMap, remoteMap)
	mergedIssues := make([]model.Issue, 0, len(allIDs))
	pending := make([]ProsePending, 0)
	collisions := make([]Collision, 0)
	scope := make(issueScope, len(allIDs))
	// [LAW:types-are-the-program] a ticket is kept together with the sides whose
	// child rows describe it, so no branch can keep one and forget to say.
	keep := func(issue model.Issue, from side) {
		mergedIssues = append(mergedIssues, issue)
		scope[issue.ID] = from
	}

	for _, id := range allIDs {
		baseIssue, hasBase := baseMap[id]
		localIssue, hasLocal := localMap[id]
		remoteIssue, hasRemote := remoteMap[id]
		basePtr := optionalIssuePtr(baseIssue, hasBase)
		localPtr := optionalIssuePtr(localIssue, hasLocal)
		remotePtr := optionalIssuePtr(remoteIssue, hasRemote)

		localChanged := issueChanged(basePtr, localPtr)
		remoteChanged := issueChanged(basePtr, remotePtr)

		switch {
		case !localChanged && !remoteChanged:
			if hasBase {
				keep(baseIssue, bothSides)
			}
		case localChanged && !remoteChanged:
			if hasLocal {
				keep(localIssue, bothSides)
			}
		case !localChanged && remoteChanged:
			if hasRemote {
				keep(remoteIssue, bothSides)
			}
		default:
			// Both sides changed. A field-aware merge needs both rows present; a
			// missing side here means one machine removed the whole row while the
			// other edited it. (Routine deletion is soft — a DeletedAt stamp on a
			// still-present row — and a purge never reaches here, having been
			// applied to all three sides above, so this whole-row-absence path is
			// reached only by a row removed without a purge record, and presence
			// is a collection fact, not a field.)
			switch {
			case hasLocal && hasRemote:
				same, collision := Classify(basePtr, localIssue, remoteIssue, local.WorkspaceID, remote.WorkspaceID)
				if collision != nil {
					// Two tickets, one id. Report both and leave OUR row exactly as it
					// stands: a field merge here would return an answer-shaped void —
					// a well-formed ticket carrying one job's title over another job's
					// description, with the loser gone and nothing said.
					// [LAW:parse-dont-validate] No accessor hands out the export while
					// this is unresolved, so the surviving row is never a silent pick.
					collisions = append(collisions, *collision)
					keep(localIssue, fromLocal)
					continue
				}
				resolution := ResolveIssue(same, statusRule{set: set, newer: newerSide(localNewest[id], remoteNewest[id])})
				keep(resolution.Provisional(), bothSides)
				pending = append(pending, resolution.Pending...)
			case hasLocal:
				// remote removed it, local edited -> preserve the surviving edit,
				// and with it the surviving side's child rows: the side that
				// dropped the row has none, which against a base that had them
				// would read as removing every edge and label of a live ticket.
				keep(localIssue, fromLocal)
			case hasRemote:
				// local removed it, remote edited -> preserve the surviving edit.
				keep(remoteIssue, fromRemote)
				// both removed a base-only row -> converged removal, append nothing.
			}
		}
	}

	sort.Slice(mergedIssues, func(i, j int) bool { return mergedIssues[i].ID < mergedIssues[j].ID })

	merged.Issues = mergedIssues
	merged.Relations = mergeRelations(scope, base.Relations, local.Relations, remote.Relations)
	merged.Labels = mergeLabels(scope, base.Labels, local.Labels, remote.Labels)
	merged = mergeOwned(records, scope, base, local, remote, merged)
	return MergeResult{export: merged, Pending: pending, Collisions: SortCollisions(collisions), Conflicts: conflicts, StatusSettles: statusSettles(mergedIssues, carried[1], carried[2])}, nil
}

// newerSide is the side whose newest status event for an issue is the later
// one; zero when they are the same event or neither side holds one.
func newerSide(local, remote model.IssueEvent) side {
	switch order := model.EventOrdering(local, remote); {
	case local.ID == remote.ID:
		return 0
	case order > 0:
		return fromLocal
	case order < 0:
		return fromRemote
	}
	return 0
}

// statusSettles is every merged ticket standing in a status other than the one
// the side its status came from stored. The local side's carried status wins
// the attribution when it matches, since local history is the one the merge
// lands on.
func statusSettles(merged []model.Issue, local, remote carriedSide) []model.StatusSettle {
	localStatus := map[model.ID]model.StatusName{}
	for _, issue := range local.export.Issues {
		localStatus[issue.ID] = issue.StatusName()
	}
	var settles []model.StatusSettle
	for _, issue := range merged {
		if issue.IsContainer() {
			continue
		}
		to := issue.StatusName()
		from, ok := local.raw[issue.ID]
		if status, held := localStatus[issue.ID]; !held || status != to {
			from, ok = remote.raw[issue.ID]
		}
		if ok && from != to {
			settles = append(settles, model.StatusSettle{IssueID: issue.ID, From: from, To: to})
		}
	}
	return settles
}

func mapIssues(issues []model.Issue) map[model.ID]model.Issue {
	out := make(map[model.ID]model.Issue, len(issues))
	for _, issue := range issues {
		out[issue.ID] = issue
	}
	return out
}

func optionalIssuePtr(issue model.Issue, ok bool) *model.Issue {
	if !ok {
		return nil
	}
	copy := issue
	return &copy
}

func unionIssueIDs(maps ...map[model.ID]model.Issue) []model.ID {
	set := map[model.ID]struct{}{}
	for _, mapped := range maps {
		for id := range mapped {
			set[id] = struct{}{}
		}
	}
	out := make([]model.ID, 0, len(set))
	for id := range set {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

func issueChanged(base *model.Issue, current *model.Issue) bool {
	return !issueEqual(base, current)
}

func issueEqual(left *model.Issue, right *model.Issue) bool {
	if left == nil && right == nil {
		return true
	}
	if left == nil || right == nil {
		return false
	}
	return reflect.DeepEqual(issueProjectionFrom(*left), issueProjectionFrom(*right))
}

type issueProjection struct {
	ID          model.ID
	Title       model.Text
	Description string
	Prompt      string
	Plan        string
	Priority    model.Priority
	IssueType   model.IssueType
	Topic       model.Text
	Assignee    model.Text
	Rank        string
	Lane        model.Text
	Labels      []model.Text
	FollowsUp   model.ID
	CreatedAt   time.Time
	UpdatedAt   time.Time
	Retention   model.Retention
	// Capabilities carries the whole lifecycle payload (status value, closed_at,
	// resolution) as the one StatusView type ResolveIssue merges through, rather
	// than a per-field mirror the change-gate maintains by hand.
	Capabilities model.Capabilities
}

func issueProjectionFrom(issue model.Issue) issueProjection {
	// [LAW:one-source-of-truth] The change-gate and the resolver read the lifecycle
	// through the same projection (model.Capabilities / its StatusView), so the
	// field set that decides "did this side move" cannot drift from the field set
	// ResolveIssue merges — a new lifecycle field is covered by construction.
	// [LAW:no-silent-failure] Omission would over-report a change (routed to the
	// field-aware resolver) instead of silently reading a real edit as "unchanged".
	return issueProjection{
		ID:           issue.ID,
		Title:        issue.Title,
		Description:  issue.Description,
		Prompt:       issue.Prompt,
		Plan:         issue.Plan,
		Priority:     issue.Priority,
		IssueType:    issue.IssueType,
		Topic:        issue.Topic,
		Assignee:     issue.AssigneeValue(),
		Rank:         issue.Rank,
		Lane:         issue.Lane,
		Labels:       append([]model.Text{}, issue.Labels...),
		FollowsUp:    issue.FollowsUp,
		CreatedAt:    issue.CreatedAt,
		UpdatedAt:    issue.UpdatedAt,
		Retention:    issue.Retention(),
		Capabilities: issue.Capabilities(),
	}
}

// mergeMembers decides which rows of a membership table survive a three-way
// merge. A row is a fact that exists or does not, so it has no value to
// reconcile, only presence: per key the two-tier rule reads whether each side
// moved it off base, which is what lets a removal win over a side that merely
// kept the row. A side that does not admit a key (issueScope) has no say over
// it: it presents base's presence, so the admitting side decides alone and a
// side filtered out of scope is not read as having removed anything. The row
// kept for a surviving key comes from the admitting sides, in bothSidesOf order.
// [LAW:one-type-per-behavior] [LAW:single-enforcer] relations, labels and every
// owned record collection are tables whose rows only exist or do not, and share
// this one rule; each supplies only its key and the scope question for it.
func mergeMembers[K comparable, R any](admits func(K, side) bool, keyOf func(R) K, base, locals, remotes []R) []R {
	byKey := func(rows []R) map[K]R {
		out := make(map[K]R, len(rows))
		for _, row := range rows {
			out[keyOf(row)] = row
		}
		return out
	}
	baseRows, localRows, remoteRows := byKey(base), byKey(locals), byKey(remotes)
	candidates := map[K]struct{}{}
	for _, rows := range []map[K]R{baseRows, localRows, remoteRows} {
		for k := range rows {
			candidates[k] = struct{}{}
		}
	}
	supplied := map[K]R{}
	for _, sided := range bothSidesOf(locals, remotes) {
		for _, row := range sided.rows {
			if k := keyOf(row); admits(k, sided.from) {
				supplied[k] = row
			}
		}
	}

	out := make([]R, 0, len(candidates))
	for k := range candidates {
		// A key no single side admits has no row to keep: a relation whose two
		// endpoints are each held by a different side is described by neither.
		if !admits(k, fromLocal) && !admits(k, fromRemote) {
			continue
		}
		_, inBase := baseRows[k]
		has := func(rows map[K]R, from side) bool {
			if !admits(k, from) {
				return inBase
			}
			_, in := rows[k]
			return in
		}
		// base is always supplied; an empty base makes every present row an add.
		if !twoTier(true, inBase, has(localRows, fromLocal), has(remoteRows, fromRemote), presentOr) {
			continue
		}
		if row, ok := supplied[k]; ok {
			out = append(out, row)
		}
	}
	return out
}

func mergeRelations(scope issueScope, base, locals, remotes []model.Relation) []model.Relation {
	type key struct {
		Src, Dst model.ID
		Type     model.RelationType
	}
	out := mergeMembers(
		func(k key, from side) bool { return scope.admits(k.Src, from) && scope.admits(k.Dst, from) },
		func(r model.Relation) key { return key{Src: r.SrcID, Dst: r.DstID, Type: r.Type} },
		base, locals, remotes,
	)
	out = enforceSingleParent(out)
	sort.Slice(out, func(i, j int) bool {
		if out[i].SrcID != out[j].SrcID {
			return out[i].SrcID < out[j].SrcID
		}
		if out[i].DstID != out[j].DstID {
			return out[i].DstID < out[j].DstID
		}
		return out[i].Type < out[j].Type
	})
	return out
}

// enforceSingleParent collapses concurrent parent-child edges so each child
// keeps exactly one parent. blocks / related-to are additive and pass through;
// only parent-child is single-valued (a child's parent relation is stored
// src=child, dst=parent, one per child). [LAW:decomposition] This is the
// "choose-only, no semantic winner" branch of the merge cut: two parents cannot
// be combined, so a deterministic, symmetric tiebreak picks one without
// inventing a clock. Two sides that each moved a different ticket under the
// other can still union into a loop; the landing every merged export goes
// through cuts it and says so (storage.BreakParentCycles). [LAW:single-enforcer]
func enforceSingleParent(relations []model.Relation) []model.Relation {
	parentOf := map[model.ID]model.Relation{}
	out := make([]model.Relation, 0, len(relations))
	for _, relation := range relations {
		if relation.Type != model.RelParentChild {
			out = append(out, relation)
			continue
		}
		existing, seen := parentOf[relation.SrcID]
		if !seen || relation.DstID > existing.DstID {
			parentOf[relation.SrcID] = relation
		}
	}
	for _, relation := range parentOf {
		out = append(out, relation)
	}
	return out
}

// mergeOwned sets every owned record collection of merged by the membership
// rule: a record is written once and never edited, so like a label it has no
// value to reconcile, only presence, and a record one side deleted since the
// base (a removed comment) stays deleted rather than coming back from the side
// that merely kept it. A key both sides hold keeps the remote's row.
// [LAW:one-type-per-behavior] [LAW:single-enforcer] one presence rule for every
// table whose rows only exist or do not.
func mergeOwned(records model.Registry, scope issueScope, base, local, remote, merged model.Export) model.Export {
	type key struct {
		owner model.ID
		row   model.RowKey
	}
	for _, c := range records.Owned() {
		merged = c.Set(merged, mergeMembers(
			func(k key, from side) bool { return scope.admits(k.owner, from) },
			func(r model.OwnedRow) key { return key{owner: r.Owner, row: r.Key} },
			c.Held(base), c.Held(local), c.Held(remote),
		))
	}
	return merged
}

// mergeLabels converges the authoritative label table: per (issue, name) the
// shared membership rule decides, so a label one side removed is not resurrected
// by the other side merely retaining it. base is the merge-base label set that
// supplies that "which side changed" causality. [LAW:one-source-of-truth] The
// label table is authoritative (issue.Labels is a derived view); this is where
// removal must be honored.
func mergeLabels(scope issueScope, base, locals, remotes []model.Label) []model.Label {
	type key struct {
		IssueID model.ID
		Name    string
	}
	out := mergeMembers(
		func(k key, from side) bool { return scope.admits(k.IssueID, from) },
		func(l model.Label) key { return key{IssueID: l.IssueID, Name: l.Name} },
		base, locals, remotes,
	)
	sort.Slice(out, func(i, j int) bool {
		if out[i].IssueID != out[j].IssueID {
			return out[i].IssueID < out[j].IssueID
		}
		return out[i].Name < out[j].Name
	})
	return out
}
