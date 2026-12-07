package store

import (
	"context"
	"database/sql"
	"slices"

	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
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

// The statements this file's deltas run, and the primary-key types that
// address them, live in row_writes.go, under both this layer and the CRUD
// commands that share them. [LAW:one-way-deps]

// tableDelta is the change to one table: the keys whose row must go, the rows
// whose value changed under a stable key, and the rows that must land. A
// changed row is written in place, naming only this binary's columns, so a
// column a newer schema added keeps its value and no ON DELETE CASCADE fires
// on the row's children, in tables this binary may not know. Only a row the
// wanted state lacks is deleted. [LAW:locality-or-seam] what a newer schema
// adds needs no edit here, because nothing here names it.
// [LAW:one-type-per-behavior] every table, one cutter; only the key function
// and the three SQL statements differ, and those cross the boundary as values.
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

// rowWrites counts the rows the delta removes, writes in place and adds.
func (d tableDelta[K, R]) rowWrites() storage.RowWrites {
	return storage.RowWrites{Removed: len(d.remove), Changed: len(d.change), Added: len(d.add)}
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
// `same` is the comparison, and each table's compares what the table stores. A
// record's is sameStored: the cells its tables hold, nested rows included. A
// hand-written table's is its rowWrites' same: the value tuple its statements
// write. For issues that matters twice over: model.Issue is a hydrated view
// that also carries labels from another table and, for a container, a
// lifecycle derived from its children, and comparing those would write an
// issue's row for every label edit and child status change; and an in-place
// write must change the row it was called for (rowWrites.updateRow), which
// holds only if "changed" is judged on exactly what gets written.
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

// rowWrites counts the rows the delta removes, writes in place and adds, by
// table, every table present.
func (d exportDelta) rowWrites() map[string]storage.RowWrites {
	rows := map[string]storage.RowWrites{
		issueWrites.table:    d.issues.rowWrites(),
		relationWrites.table: d.relations.rowWrites(),
		labelWrites.table:    d.labels.rowWrites(),
	}
	for _, r := range d.records {
		r.countRows(rows)
	}
	return rows
}

// countRows adds the rows the record delta writes to rows, each under its own
// table: a removed record is its main row, whose nested rows cascade with it
// as an issue's children do; a changed record is each table's diff, the diff
// updateStored writes; an added record is that diff from no rows at all.
// Counting the diff of no rows against no rows puts each of the shape's
// tables in rows at zero, so a table the delta touches none of is present.
func (d recordDelta) countRows(rows map[string]storage.RowWrites) {
	none := make([][]model.Cells, 1+len(d.shape.Nested))
	count := func(was, now [][]model.Cells) {
		for _, table := range storedDelta(d.shape, was, now) {
			rows[table.table] = rows[table.table].Plus(table.delta.rowWrites())
		}
	}
	count(none, none)
	rows[d.shape.Main.Table] = rows[d.shape.Main.Table].Plus(storage.RowWrites{Removed: len(d.rows.remove)})
	for _, change := range d.rows.change {
		count(tableRows(d.shape, change.was.Stored), tableRows(d.shape, change.now.Stored))
	}
	for _, row := range d.rows.add {
		count(none, tableRows(d.shape, row.Stored))
	}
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
		issueWrites.same)
	survivors := cascadeSurvivors(prev.Issues, issues.remove)
	delta := exportDelta{
		issues: issues,
		relations: diffTable(
			// A relation cascades away if EITHER endpoint does.
			filterRows(prev.Relations, func(r model.Relation) bool { return survivors[r.SrcID] && survivors[r.DstID] }),
			next.Relations,
			func(r model.Relation) relationKey {
				return relationKey{srcID: r.SrcID, dstID: r.DstID, kind: r.Type}
			}, relationWrites.same),
		labels: diffTable(
			filterRows(prev.Labels, func(l model.Label) bool { return survivors[l.IssueID] }),
			next.Labels,
			func(l model.Label) labelKey { return labelKey{issueID: l.IssueID, name: l.Name} }, labelWrites.same),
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
	if err := applyRowDelta(ctx, tx, issueWrites, delta.issues); err != nil {
		return err
	}
	if err := applyRowDelta(ctx, tx, relationWrites, delta.relations); err != nil {
		return err
	}
	if err := applyRowDelta(ctx, tx, labelWrites, delta.labels); err != nil {
		return err
	}
	for _, records := range delta.records {
		remove := func(ctx context.Context, tx *sql.Tx, key model.RowKey) error {
			return cellWrites(records.shape.Main).removeRow(ctx, tx, key)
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
	remove func(context.Context, *sql.Tx, K) error,
	update func(context.Context, *sql.Tx, rowChange[R]) error,
	add func(context.Context, *sql.Tx, R) error,
) error {
	for _, key := range delta.remove {
		if err := remove(ctx, tx, key); err != nil {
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
