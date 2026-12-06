package model

import (
	"fmt"
	"maps"
	"slices"
)

// This file is a store's record rows held in memory, for an engine that keeps
// them there: a RecordSet, built, cloned, cut and exported by the registry
// that declares its collections, and read through each declaration.

// heldIn is what set holds of the collection, as the shape its kind keeps.
func heldIn[T any](set RecordSet, name string) T {
	rows, ok := set.rows[name].(T)
	if !ok {
		panic(fmt.Sprintf("record set holds no %s: it was built by a registry that does not declare them", name))
	}
	return rows
}

// In is the collection's rows in a RecordSet, each issue's run under its id
// in the order it was written, for an engine that holds them there: one
// issue's rows are a lookup, not a scan of the whole store's.
func (o OwnedRecords[R]) In(set RecordSet) map[ID][]R {
	return heldIn[map[ID][]R](set, o.spec.Name)
}

// Filed is a row as its collection stores it: past the declaration's write
// checkpoint, its nested rows in key order, as a read of the tables returns
// it. A set holds only filed rows, so an engine keeping rows in memory holds
// what a store reading its tables would. [LAW:parse-dont-validate]
type Filed[R any] struct{ row R }

// File is row as its stored form reads back, or the checkpoint's refusal. An
// engine files before it touches anything, so a refused row refuses the whole
// write. [LAW:single-enforcer]
func (r records[R]) File(row R) (Filed[R], error) {
	stored, err := r.Encode(row)
	if err != nil {
		return Filed[R]{}, err
	}
	row, err = r.Decode(stored)
	return Filed[R]{row: row}, err
}

// Row is the filed row.
func (f Filed[R]) Row() R { return f.row }

// Add puts a filed row in set under the issue it belongs to.
func (o OwnedRecords[R]) Add(set RecordSet, f Filed[R]) {
	runs := o.In(set)
	runs[o.issue(f.row)] = append(runs[o.issue(f.row)], f.row)
}

// Of is a copy of one issue's rows in set, in the collection's order.
func (o OwnedRecords[R]) Of(set RecordSet, issue ID) []R {
	return o.sorted(o.In(set)[issue])
}

// All is a copy of every row in set, in the collection's order.
func (o OwnedRecords[R]) All(set RecordSet) []R {
	return o.sorted(slices.Concat(slices.Collect(maps.Values(o.In(set)))...))
}

func (o OwnedRecords[R]) newRows() any { return map[ID][]R{} }

func (o OwnedRecords[R]) cloneRows(rows any) any {
	src := rows.(map[ID][]R)
	out := make(map[ID][]R, len(src))
	for id, run := range src {
		out[id] = cloned(run)
	}
	return out
}

func (o OwnedRecords[R]) exportRows(rows any, e *Export) {
	*o.spec.Field(e) = o.sorted(slices.Concat(slices.Collect(maps.Values(rows.(map[ID][]R)))...))
}

func (o OwnedRecords[R]) cutRows(rows any, kept func(ID) bool) {
	maps.DeleteFunc(rows.(map[ID][]R), func(issue ID, _ []R) bool { return !kept(issue) })
}

// In is the collection's rows in a RecordSet, in the order they were written,
// for an engine that holds them there.
func (s StoreWideRecords[R]) In(set RecordSet) *[]R {
	return heldIn[*[]R](set, s.spec.Name)
}

// Add puts a filed row in set.
func (s StoreWideRecords[R]) Add(set RecordSet, f Filed[R]) {
	rows := s.In(set)
	*rows = append(*rows, f.row)
}

func (s StoreWideRecords[R]) newRows() any { return &[]R{} }

func (s StoreWideRecords[R]) cloneRows(rows any) any {
	out := cloned(*rows.(*[]R))
	return &out
}

func (s StoreWideRecords[R]) exportRows(rows any, e *Export) {
	*s.spec.Field(e) = s.sorted(*rows.(*[]R))
}

// RecordSet holds a store's record rows, for an engine that keeps them in
// memory: each owned collection's rows by the issue they belong to, each
// store-wide collection's in one run, reached through its declaration's In.
type RecordSet struct {
	rows map[string]any
}

// NewSet is a set holding no rows of each declared collection.
func (r Registry) NewSet() RecordSet {
	set := RecordSet{rows: map[string]any{}}
	for _, c := range r.all {
		set.rows[c.Name()] = c.newRows()
	}
	return set
}

// CloneSet is a copy of set sharing no row with it.
func (r Registry) CloneSet(set RecordSet) RecordSet {
	out := RecordSet{rows: map[string]any{}}
	for _, c := range r.all {
		out.rows[c.Name()] = c.cloneRows(set.rows[c.Name()])
	}
	return out
}

// CutSet removes every owned row of an issue kept refuses.
func (r Registry) CutSet(set RecordSet, kept func(ID) bool) {
	for _, c := range r.owned {
		c.cutRows(set.rows[c.Name()], kept)
	}
}

// ExportSet sets every declared collection of e to a copy of set's rows, in
// the collection's order.
func (r Registry) ExportSet(set RecordSet, e *Export) {
	for _, c := range r.all {
		c.exportRows(set.rows[c.Name()], e)
	}
}
