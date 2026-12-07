package store

import (
	"context"
	"database/sql"
	"reflect"
	"slices"

	"github.com/promptctl/links-issue-tracker/internal/model"
)

// The provenance replay lands one commit per folded commit, and a folded commit
// almost always touches a handful of rows out of the whole backlog. Rewriting
// every table for every step spends O(chain × backlog) DB writes to express
// O(chain × touched) of change. This file is the diff that closes that gap: the
// transition from one export to the next as the rows that actually differ.
//
// [FRAMING:representation] the export is the map, the live tables are the
// territory; a delta is only meaningful relative to a KNOWN territory, so
// nothing here takes "the previous export" from a caller's belief — spineWriter
// owns that state and seeds it from a real read.

// The row deletes this file addresses, and the primary-key types that address
// them, live in row_deletes.go — under both this layer and the CRUD commands
// that share them. [LAW:one-way-deps]

// tableDelta is the change to one table: the keys whose row must go, the rows
// whose value changed under a stable key, and the rows that must land. A
// changed row is written in place, naming only this binary's columns, so a
// column a newer schema added keeps its value and no ON DELETE CASCADE fires
// on the row's children, in tables this binary may not know. Only a row the
// wanted state lacks is deleted. [LAW:one-type-per-behavior] every table, one
// cutter; only the key function and the three SQL statements differ, and those
// cross the boundary as values.
type tableDelta[K comparable, R any] struct {
	remove []K
	change []rowChange[R]
	add    []R
}

// rowChange is one row whose value changed under its key: what it held, and
// what it holds now. A record's nested rows are diffed between the two.
type rowChange[R any] struct {
	was, now R
}

// empty reports whether the delta asks for no work at all — the common case for
// a table a folded commit never touched.
func (d tableDelta[K, R]) empty() bool {
	return len(d.remove) == 0 && len(d.change) == 0 && len(d.add) == 0
}

// diffTable computes the transition from the rows currently live to the rows
// wanted, comparing each row's PERSISTED form with same so a change in a
// non-key column is caught, and keying deletions so the row can be addressed
// in SQL.
//
// It walks the input SLICES rather than the index maps so the emitted order is
// the caller's order rather than Go's randomized map order — a deterministic
// delta is a reviewable one, and identical inputs must produce an identical
// statement sequence. [LAW:no-ambient-temporal-coupling]
//
// `same` is the comparison, and each table's states what the table stores. A
// record's is sameStored: the cells its tables hold, nested rows included. The
// hand-written tables compare a projection (sameProjection). For relations and
// labels the model type is the row and the projection is the identity
// (wholeRow); for issues it is issueRowValues, because model.Issue is a
// hydrated view that also carries labels from another table and, for a
// container, a lifecycle derived from its children. Comparing those would make
// every label edit and every child status change look like a row change and
// write that issue's row for nothing.
//
// Indexing by key collapses same-key rows, which would hide a duplicate the
// database should have rejected — but only for rows reached through `live`,
// and `live` is always an export this code just produced: merge.ThreeWay keys
// every child table by exactly these primary keys and emits from a map, so a
// projected export cannot carry two rows for one key. A restore's untrusted
// export arrives as `wanted` against an empty `live`, where the add loop walks
// the slice and every duplicate still reaches the INSERT and still fails
// loudly. [LAW:no-silent-failure]
func diffTable[K comparable, R any](live, wanted []R, key func(R) K, same func(a, b R) bool) tableDelta[K, R] {
	liveByKey := make(map[K]R, len(live))
	for _, row := range live {
		liveByKey[key(row)] = row
	}
	wantedByKey := make(map[K]R, len(wanted))
	for _, row := range wanted {
		wantedByKey[key(row)] = row
	}
	var delta tableDelta[K, R]
	for _, row := range live {
		if _, ok := wantedByKey[key(row)]; !ok {
			delta.remove = append(delta.remove, key(row))
		}
	}
	for _, row := range wanted {
		have, ok := liveByKey[key(row)]
		switch {
		case !ok:
			delta.add = append(delta.add, row)
		case !same(have, row):
			delta.change = append(delta.change, rowChange[R]{was: have, now: row})
		}
	}
	return delta
}

// sameProjection compares two rows by what persisted projects them to, made
// TOTAL by reflect.DeepEqual, so a column added to the projection is compared
// without anyone remembering to extend a hand-written field list. Its failure
// direction is the safe one — two values that are semantically equal but
// structurally distinct (say, equal instants in different time.Location) are
// reported as changed, which costs a redundant rewrite of that one row and
// never a missed one. [LAW:types-are-the-program]
func sameProjection[R any](persisted func(R) any) func(a, b R) bool {
	return func(a, b R) bool { return reflect.DeepEqual(persisted(a), persisted(b)) }
}

// wholeRow is the projection for the tables whose model type IS their row —
// relations and labels carry exactly their persisted columns. Only issues
// needs a narrower projection, because only model.Issue is a hydrated view
// carrying fields no issues column holds.
func wholeRow[R any](row R) any { return row }

// sameStored compares two records by the cells their tables hold, nested rows
// included. [LAW:one-source-of-truth] "the same record" is model.Stored.Equal.
func sameStored(a, b model.Row) bool { return a.Stored.Equal(b.Stored) }

// exportDelta is the whole transition, one tableDelta per table, in the order
// the foreign keys demand: issues exist before anything references them. The
// record collections are the registry's, one recordDelta each, so a delta
// carries every collection the store declares.
type exportDelta struct {
	issues    tableDelta[model.ID, model.Issue]
	relations tableDelta[relationKey, model.Relation]
	labels    tableDelta[labelKey, model.Label]
	records   []recordDelta
}

// recordDelta is the change to one record collection's tables, its rows
// addressed by their stored key.
type recordDelta struct {
	shape model.TableShape
	rows  tableDelta[model.RowKey, model.Row]
}

// empty reports whether the two exports hold the same rows, so a caller can tell
// a genuinely no-op step from one that merely looks small.
func (d exportDelta) empty() bool {
	return d.issues.empty() && d.relations.empty() && d.labels.empty() &&
		!slices.ContainsFunc(d.records, func(r recordDelta) bool { return !r.rows.empty() })
}

// diffExports derives the row work that turns live tables holding prev into
// tables holding next.
//
// The whole correctness of this function rests on one schema fact: every child
// table is ON DELETE CASCADE from issues (and a nested record table from its
// main table). So a child row's survival is NOT what prev says — it is what
// prev says MINUS everything whose parent issue this delta is about to delete,
// which is an issue next lacks; a changed issue is written in place and keeps
// its children.
// cascadeSurvivors names that set, and each child diff is computed against the
// post-cascade live rows rather than against prev's rows. Get this wrong in
// either direction and the tables silently disagree with the export, which in
// the replay means a corrupted commit diff with nothing to point at.
//
// Nested rows need no layer of their own here: a record's stored form carries
// them, so a record whose nested rows differ is a changed value, and writing
// it in place diffs its nested rows (updateStored).
//
// An error is a record a declaration refuses to encode — an event change
// naming no field — found here, before any table is touched.
//
// [LAW:effects-at-boundaries] pure: the SQL lives in applyExportDelta.
func diffExports(records model.Registry, prev, next model.Export) (exportDelta, error) {
	// The issues diff is computed FIRST because the child diffs are derived from
	// its answer, not from a second opinion about the same question.
	issues := diffTable(prev.Issues, next.Issues,
		func(i model.Issue) model.ID { return i.ID },
		sameProjection(func(i model.Issue) any { return issueRowValues(i) }))
	survivors := cascadeSurvivors(prev.Issues, issues.remove)
	delta := exportDelta{
		issues: issues,
		relations: diffTable(
			// A relation cascades away if EITHER endpoint does.
			filterRows(prev.Relations, func(r model.Relation) bool { return survivors[r.SrcID] && survivors[r.DstID] }),
			next.Relations,
			func(r model.Relation) relationKey {
				return relationKey{srcID: r.SrcID, dstID: r.DstID, kind: r.Type}
			}, sameProjection(wholeRow[model.Relation])),
		labels: diffTable(
			filterRows(prev.Labels, func(l model.Label) bool { return survivors[l.IssueID] }),
			next.Labels,
			func(l model.Label) labelKey { return labelKey{issueID: l.IssueID, name: l.Name} }, sameProjection(wholeRow[model.Label])),
	}
	// An owned record cascades away with its issue; a store-wide one
	// references no issue row, so the cut leaves it and it diffs against prev
	// whole.
	live := records.Cut(prev, func(id model.ID) bool { return survivors[id] })
	for _, c := range records.All() {
		liveRows, err := c.Rows(live)
		if err != nil {
			return exportDelta{}, err
		}
		wantedRows, err := c.Rows(next)
		if err != nil {
			return exportDelta{}, err
		}
		delta.records = append(delta.records, recordDelta{
			shape: c.Shape(),
			rows:  diffTable(liveRows, wantedRows, func(r model.Row) model.RowKey { return r.Key }, sameStored),
		})
	}
	return delta, nil
}

// cascadeSurvivors names the issue ids whose row this delta will NOT delete —
// every prev id the issues diff did not queue for removal. Only an issue gone
// from next is deleted, taking its children with it; a changed issue is
// written in place.
//
// Survival is READ OFF the issues diff rather than recomputed from the two
// exports. The cascade accounting is only correct if survival is decided by
// exactly the rule the diff used — an issue the diff deletes but this calls a
// survivor leaves its children unrestored, and one this calls dead but the diff
// keeps loses them outright — and the way to guarantee two answers agree is to
// have one answer. Taking the complement of `removed` means there is no second
// comparison to keep in step, no second place a future change to the equality
// mechanism would have to be mirrored, and nothing a test has to police.
// [LAW:single-enforcer] [LAW:types-are-the-program] the disagreement is not
// caught here, it is unrepresentable.
func cascadeSurvivors(prev []model.Issue, removed []model.ID) map[model.ID]bool {
	doomed := make(map[model.ID]bool, len(removed))
	for _, id := range removed {
		doomed[id] = true
	}
	survivors := make(map[model.ID]bool, len(prev))
	for _, issue := range prev {
		if !doomed[issue.ID] {
			survivors[issue.ID] = true
		}
	}
	return survivors
}

func filterRows[R any](rows []R, keep func(R) bool) []R {
	out := make([]R, 0, len(rows))
	for _, row := range rows {
		if keep(row) {
			out = append(out, row)
		}
	}
	return out
}

// applyExportDelta performs the delta inside one transaction, touching issues
// first so that every child row inserted after it has its foreign key
// satisfied.
func applyExportDelta(ctx context.Context, tx *sql.Tx, delta exportDelta) error {
	if err := applyTableDelta(ctx, tx, delta.issues, deleteIssueTx, updateIssueTx, insertIssueTx); err != nil {
		return err
	}
	if err := applyTableDelta(ctx, tx, delta.relations, deleteRelationRowTx, updateRelationTx, insertRelationTx); err != nil {
		return err
	}
	if err := applyTableDelta(ctx, tx, delta.labels, deleteLabelTx, updateLabelTx, insertLabelTx); err != nil {
		return err
	}
	for _, records := range delta.records {
		remove := func(ctx context.Context, tx *sql.Tx, key model.RowKey) (int64, error) {
			return deleteStored(ctx, tx, records.shape.Main, key)
		}
		update := func(ctx context.Context, tx *sql.Tx, change rowChange[model.Row]) error {
			return updateStored(ctx, tx, records.shape, change.was.Stored, change.now.Stored)
		}
		add := func(ctx context.Context, tx *sql.Tx, row model.Row) error {
			return insertStored(ctx, tx, records.shape, row.Stored)
		}
		if err := applyTableDelta(ctx, tx, records.rows, remove, update, add); err != nil {
			return err
		}
	}
	return nil
}

// applyTableDelta is the one body every table's change runs through: deletes,
// then in-place writes, then inserts. The table's three statements cross the
// boundary as function values rather than selecting a branch.
// [LAW:dataflow-not-control-flow] [LAW:single-enforcer]
func applyTableDelta[K comparable, R any](
	ctx context.Context,
	tx *sql.Tx,
	delta tableDelta[K, R],
	remove func(context.Context, *sql.Tx, K) (int64, error),
	update func(context.Context, *sql.Tx, rowChange[R]) error,
	add func(context.Context, *sql.Tx, R) error,
) error {
	for _, key := range delta.remove {
		// The row count is the CRUD callers' concern: the diff already
		// established this key is present, so a zero here would be a bug the
		// next step's constraint or the equivalence test surfaces, not a
		// condition to branch on. [LAW:dataflow-not-control-flow]
		if _, err := remove(ctx, tx, key); err != nil {
			return err
		}
	}
	for _, change := range delta.change {
		if err := update(ctx, tx, change); err != nil {
			return err
		}
	}
	for _, row := range delta.add {
		if err := add(ctx, tx, row); err != nil {
			return err
		}
	}
	return nil
}
