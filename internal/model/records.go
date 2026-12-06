package model

import (
	"fmt"
	"slices"
	"strings"
)

// A record collection is a collection of rows written once and never edited:
// comments, events, plan reviews, purges. Each is declared once, as a value of
// OwnedRecords or StoreWideRecords, and every path that copies, merges,
// compares or verifies a whole store reaches it only through the Registry, so
// none keeps a list of these collections and none can leave one out.
// [LAW:one-source-of-truth]
//
// Issues, relations and labels are not record collections: their merges read
// the base (a field merge, a membership's presence), and the paths name them
// directly.

// Record is a row type a declaration can carry: one whose copy shares no slice
// with the row it was taken from, so a clone of a store is independent of it.
type Record[R any] interface {
	Clone() R
}

// RecordSpec is what every record collection states, owned or store-wide.
type RecordSpec[R Record[R]] struct {
	// Name is the collection's name: its export's JSON key and the
	// collection the lifeboat files its main rows under.
	Name string
	// Noun names one row in a report, Plural several: "purge record",
	// "purge records".
	Noun, Plural string
	// Since is the first export version that carries the collection. An
	// export older than that does not carry it, a different fact from
	// carrying no rows (Export.Carries).
	Since int
	// Field is the collection's slice in an Export.
	Field func(*Export) *[]R
	// Order is the total order every engine exports the rows in. An export's
	// order is part of its content: backup restore compares export digests.
	Order func(a, b R) int
	// Table, Columns and Key are the main table: its name, its columns in
	// their stored order, and its primary key's columns.
	Table   string
	Columns []Column[R]
	Key     []string
	// Decode builds a row from its main table's cells, read by column name.
	// Rows nested under it are attached by the collection's Nest.
	Decode func(Values) (R, error)
}

// Nest is a table whose rows are part of their main row's value — an event's
// field changes — stored in a table of their own and cascading with the main
// row. Only an owned collection nests, so a store-wide row's stored form is its
// main row alone and comparing two never fails.
type Nest[R any] interface {
	shape() Shape
	encode(row R, parent Cell) ([]Cells, error)
	attach(row R, shape *Shape, rows []Cells) (R, error)
}

// NestSpec states one nested table. Parent is the column holding the main
// row's key (the main table's key is one column when it nests rows); Columns
// follow it. Children reads a row's nested values and is the checkpoint every
// write passes, so it may refuse one; Decode reads one back; Attach sets them.
type NestSpec[R, C any] struct {
	Table      string
	Collection string
	Parent     string
	Columns    []Column[C]
	Key        []string
	Children   func(R) ([]C, error)
	Decode     func(Values) (C, error)
	Attach     func(R, []C) R
}

// NestOf is a NestSpec as the Nest its main collection carries.
func NestOf[R, C any](spec NestSpec[R, C]) Nest[R] { return spec }

func (n NestSpec[R, C]) shape() Shape {
	columns := []ColumnSpec{{Name: n.Parent, Field: n.Parent, Kind: TextColumn}}
	for _, c := range n.Columns {
		columns = append(columns, c.spec)
	}
	return Shape{Table: n.Table, Collection: n.Collection, Columns: columns, Key: n.Key, Parent: n.Parent}
}

func (n NestSpec[R, C]) encode(row R, parent Cell) ([]Cells, error) {
	children, err := n.Children(row)
	if err != nil {
		return nil, err
	}
	out := make([]Cells, len(children))
	for i, child := range children {
		cells := Cells{parent}
		for _, c := range n.Columns {
			cells = append(cells, c.cell(child))
		}
		out[i] = cells
	}
	return out, nil
}

func (n NestSpec[R, C]) attach(row R, shape *Shape, rows []Cells) (R, error) {
	children := make([]C, len(rows))
	for i, cells := range rows {
		child, err := n.Decode(Values{shape: shape, cells: cells})
		if err != nil {
			return row, err
		}
		children[i] = child
	}
	return n.Attach(row, children), nil
}

// records is what an owned and a store-wide declaration share: the spec, and
// the table shape derived from it once.
type records[R Record[R]] struct {
	spec   RecordSpec[R]
	shape  TableShape
	nested []Nest[R]
}

func newRecords[R Record[R]](spec RecordSpec[R], nested []Nest[R]) records[R] {
	columns := make([]ColumnSpec, len(spec.Columns))
	for i, c := range spec.Columns {
		columns[i] = c.spec
	}
	shape := TableShape{Main: Shape{Table: spec.Table, Collection: spec.Name, Columns: columns, Key: spec.Key}}
	for _, n := range nested {
		shape.Nested = append(shape.Nested, n.shape())
	}
	if len(nested) > 0 && len(spec.Key) != 1 {
		panic(fmt.Sprintf("%s nests rows, so its key must be one column, not %v", spec.Name, spec.Key))
	}
	for _, table := range append([]Shape{shape.Main}, shape.Nested...) {
		for _, column := range table.Key {
			if table.Columns[table.index(column)].Kind == NullableTextColumn {
				panic(fmt.Sprintf("%s.%s is in the key, so it cannot be nullable", table.Table, column))
			}
		}
	}
	return records[R]{spec: spec, shape: shape, nested: nested}
}

func (r records[R]) Name() string      { return r.spec.Name }
func (r records[R]) Noun() string      { return r.spec.Noun }
func (r records[R]) Plural() string    { return r.spec.Plural }
func (r records[R]) Since() int        { return r.spec.Since }
func (r records[R]) Shape() TableShape { return r.shape }

func (r records[R]) rowsOf(e Export) []R { return *r.spec.Field(&e) }

// cells is a row's main table cells.
func (r records[R]) cells(row R) Cells {
	out := make(Cells, len(r.spec.Columns))
	for i, c := range r.spec.Columns {
		out[i] = c.cell(row)
	}
	return out
}

// Encode is a row's stored form: its main row, then each nested table's rows
// in that table's key order, the order a read returns them in. So a record has
// one stored form however its children were ordered in memory, and two rows
// hold the same content exactly when their stored forms are equal.
// [LAW:one-source-of-truth] A nested value the write checkpoint refuses is an
// error here, before any table is touched.
func (r records[R]) Encode(row R) (Stored, error) {
	cells := r.cells(row)
	stored := Stored{Cells: cells}
	for i, n := range r.nested {
		rows, err := n.encode(row, cells[r.shape.Main.index(r.spec.Key[0])])
		if err != nil {
			return Stored{}, fmt.Errorf("%s %s: %w", r.spec.Noun, r.shape.Main.KeyOf(cells), err)
		}
		table := r.shape.Nested[i]
		slices.SortFunc(rows, func(a, b Cells) int { return slices.Compare(table.KeyOf(a).Parts(), table.KeyOf(b).Parts()) })
		stored.nested = append(stored.nested, rows)
	}
	return stored, nil
}

// Decode is the row a stored form holds.
func (r records[R]) Decode(s Stored) (R, error) {
	row, err := r.spec.Decode(Values{shape: &r.shape.Main, cells: s.Cells})
	if err != nil {
		return row, fmt.Errorf("%s: %w", r.spec.Noun, err)
	}
	for i, n := range r.nested {
		if row, err = n.attach(row, &r.shape.Nested[i], s.nested[i]); err != nil {
			return row, fmt.Errorf("%s: %w", r.spec.Noun, err)
		}
	}
	return row, nil
}

// DecodeAll is the rows the stored forms hold, in the collection's order.
func (r records[R]) DecodeAll(stored []Stored) ([]R, error) {
	out := make([]R, 0, len(stored))
	for _, s := range stored {
		row, err := r.Decode(s)
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	slices.SortFunc(out, r.spec.Order)
	return out, nil
}

// Rows is the collection's rows in e, stored, in e's order.
func (r records[R]) Rows(e Export) ([]Row, error) {
	rows := r.rowsOf(e)
	out := make([]Row, len(rows))
	for i, row := range rows {
		stored, err := r.Encode(row)
		if err != nil {
			return nil, err
		}
		out[i] = Row{Key: r.shape.Main.KeyOf(stored.Cells), Stored: stored}
	}
	return out, nil
}

// Put is e holding exactly the rows the stored forms hold, in the
// collection's order. It never leaves the collection nil.
func (r records[R]) Put(e Export, stored []Stored) (Export, error) {
	rows, err := r.DecodeAll(stored)
	if err != nil {
		return Export{}, err
	}
	*r.spec.Field(&e) = rows
	return e, nil
}

// key is a row's identity: its stored key.
func (r records[R]) key(row R) RowKey { return r.shape.Main.KeyOf(r.cells(row)) }

// set is e with rows as the collection, in its order and never nil.
func (r records[R]) set(e *Export, rows []R) {
	out := append([]R{}, rows...)
	slices.SortFunc(out, r.spec.Order)
	*r.spec.Field(e) = out
}

// cloned is a copy of rows sharing no slice with them, never nil.
func cloned[R Record[R]](rows []R) []R {
	out := make([]R, len(rows))
	for i, row := range rows {
		out[i] = row.Clone()
	}
	return out
}

// sorted is a copy of rows sharing no slice with them, in the collection's
// order and never nil.
func (r records[R]) sorted(rows []R) []R {
	out := cloned(rows)
	slices.SortFunc(out, r.spec.Order)
	return out
}

// OwnedRecords is a record collection every row of which belongs to one issue:
// a purge of the issue removes them, a merge keeps them only for an issue it
// keeps, and they cascade with the issue's row.
type OwnedRecords[R Record[R]] struct {
	records[R]
	issue func(R) ID
}

// OwnedByIssue declares an owned record collection: issue reads the issue a
// row belongs to, and nested are the tables nested under its main table.
//
// The rules an owned collection follows are its arm's, not choices: a merge
// keeps a row by its presence on each side against the base, as it keeps a
// label, so a row one side deleted stays deleted; a take keeps the chosen
// side's; a restore lands the export's, and an export that predates the
// collection lands none, as the issues the rows belong to are replaced with
// it.
func OwnedByIssue[R Record[R]](spec RecordSpec[R], issue func(R) ID, nested ...Nest[R]) OwnedRecords[R] {
	return OwnedRecords[R]{records: newRecords(spec, nested), issue: issue}
}

// Owner is the issue a row belongs to.
func (o OwnedRecords[R]) Owner(row R) ID { return o.issue(row) }

func (o OwnedRecords[R]) collection() {}

func (o OwnedRecords[R]) cut(e *Export, kept func(ID) bool) {
	*o.spec.Field(e) = slices.DeleteFunc(slices.Clone(o.rowsOf(*e)), func(row R) bool { return !kept(o.issue(row)) })
}

// OwnedRow is one row of an owned collection as a merge decides it: its
// stored key, the issue it belongs to, and the row itself, which only its
// collection reads back.
type OwnedRow struct {
	Key   RowKey
	Owner ID
	row   any
}

// Held is the collection's rows in e, as a merge reads them.
func (o OwnedRecords[R]) Held(e Export) []OwnedRow {
	rows := o.rowsOf(e)
	out := make([]OwnedRow, len(rows))
	for i, row := range rows {
		out[i] = OwnedRow{Key: o.key(row), Owner: o.issue(row), row: row}
	}
	return out
}

// Set is e holding exactly rows as the collection, in its order. Each row is
// one Held read of this collection.
func (o OwnedRecords[R]) Set(e Export, rows []OwnedRow) Export {
	typed := make([]R, len(rows))
	for i, row := range rows {
		typed[i] = row.row.(R)
	}
	o.set(&e, typed)
	return e
}

// StoreWideRecords is a record collection no issue owns: nothing cascades into
// it, a merge's issue scope never filters it, and a take keeps the rows of the
// side it discards.
type StoreWideRecords[R Record[R]] struct {
	records[R]
	tie     Tie[R]
	restore RestoreRule
}

// StoreWide declares a store-wide record collection: tie settles one key held
// with different content, and restore says what a whole-store write from an
// export does with the store's rows. Both are rules the collection must state,
// so a declaration missing either fails at init, not in the first merge or
// restore that reaches it.
func StoreWide[R Record[R]](spec RecordSpec[R], tie Tie[R], restore RestoreRule) StoreWideRecords[R] {
	if tie.pick == nil {
		panic(fmt.Sprintf("record collection %s declares no tie", spec.Name))
	}
	if restore != UnionWithHeld && restore != ReplaceWhenCarried {
		panic(fmt.Sprintf("record collection %s declares no restore rule", spec.Name))
	}
	return StoreWideRecords[R]{records: newRecords(spec, nil), tie: tie, restore: restore}
}

// Restated is this declaration under other rules: the same collection, rows
// and tables, merged, taken and restored as tie and restore say.
func (s StoreWideRecords[R]) Restated(tie Tie[R], restore RestoreRule) StoreWideRecords[R] {
	return StoreWide(s.spec, tie, restore)
}

func (s StoreWideRecords[R]) collection() {}

// Tie settles one key two sets hold with different content: pick returns the
// row to keep, or false for a conflict.
type Tie[R any] struct {
	pick func(a, b R) (R, bool)
}

// Earliest keeps the row cmp orders first, so every store keeps the same row
// whatever order the sets arrive in.
func Earliest[R any](cmp func(a, b R) int) Tie[R] {
	return Tie[R]{pick: func(a, b R) (R, bool) {
		if cmp(b, a) < 0 {
			return b, true
		}
		return a, true
	}}
}

// Conflicting settles nothing: one key held with different content is a
// conflict, which refuses the merge, take or restore rather than keep either
// side's row.
func Conflicting[R any]() Tie[R] {
	return Tie[R]{pick: func(a, _ R) (R, bool) { return a, false }}
}

// RestoreRule is what a whole-store write from an export (a restore) does with
// a store-wide collection's rows.
type RestoreRule uint8

const (
	// UnionWithHeld keeps the store's rows and adds the export's: a set
	// that only grows, as purges do.
	UnionWithHeld RestoreRule = iota + 1
	// ReplaceWhenCarried lands the export's rows when it carries the
	// collection, and leaves the store's as they are when it does not,
	// reporting that it left them.
	ReplaceWhenCarried
)

// Conflict is one key two sides hold with different content, in a collection
// whose tie is Conflicting.
type Conflict struct {
	Collection string
	Key        []string
}

func (c Conflict) String() string { return fmt.Sprintf("%s %v", c.Collection, c.Key) }

// RecordConflictError is a merge, take or restore refused because two sides
// hold one store-wide record — the same key — with different content, under a
// declaration whose tie settles no such pair. Nothing is written: no side's
// row is kept over the other's silently. Each conflict names the collection
// and the key. [LAW:no-silent-failure]
type RecordConflictError struct {
	Conflicts []Conflict
}

func (e RecordConflictError) Error() string {
	names := make([]string, len(e.Conflicts))
	for i, conflict := range e.Conflicts {
		names[i] = conflict.String()
	}
	return fmt.Sprintf("refusing to settle %d record(s) held with different content on the two sides: %s", len(e.Conflicts), strings.Join(names, "; "))
}

// refusal is the error conflicts refuse a write with, nil for none: the one
// place a list of conflicts becomes an error. A refused Take, Restore or
// Missing returns it alone, so no caller can land a result that silently
// picked one side of a key. [LAW:parse-dont-validate]
func refusal(conflicts []Conflict) error {
	if len(conflicts) == 0 {
		return nil
	}
	return RecordConflictError{Conflicts: conflicts}
}

// union is every row the sets hold, once by key: rows with equal stored cells
// are one row, and a key held with different content is settled by the tie or
// reported. [LAW:one-source-of-truth] "the same content" is the stored cells,
// the rule the export delta compares by.
func (s StoreWideRecords[R]) union(sets ...[]R) ([]R, []Conflict) {
	byKey := map[RowKey]R{}
	var order []RowKey
	var conflicts []Conflict
	conflicted := map[RowKey]bool{}
	for _, set := range sets {
		for _, row := range set {
			k := s.key(row)
			held, ok := byKey[k]
			if !ok {
				byKey[k] = row
				order = append(order, k)
				continue
			}
			if slices.Equal(s.cells(held), s.cells(row)) {
				continue
			}
			kept, settled := s.tie.pick(held, row)
			if !settled {
				if !conflicted[k] {
					conflicted[k] = true
					conflicts = append(conflicts, Conflict{Collection: s.spec.Name, Key: k.Parts()})
				}
				continue
			}
			byKey[k] = kept
		}
	}
	out := make([]R, 0, len(order))
	for _, k := range order {
		out = append(out, byKey[k])
	}
	slices.SortFunc(out, s.spec.Order)
	return out, conflicts
}

func (s StoreWideRecords[R]) merge(into *Export, sides []Export) []Conflict {
	sets := make([][]R, len(sides))
	for i, side := range sides {
		sets[i] = s.rowsOf(side)
	}
	rows, conflicts := s.union(sets...)
	s.set(into, rows)
	return conflicts
}

func (s StoreWideRecords[R]) take(into *Export, chosen, discarded Export) []Conflict {
	rows, conflicts := s.union(s.rowsOf(chosen), s.rowsOf(discarded))
	s.set(into, rows)
	return conflicts
}

func (s StoreWideRecords[R]) restoreRows(into *Export, incoming, held Export) (bool, []Conflict) {
	switch s.restore {
	case UnionWithHeld:
		rows, conflicts := s.union(s.rowsOf(held), s.rowsOf(incoming))
		s.set(into, rows)
		return false, conflicts
	case ReplaceWhenCarried:
		if incoming.Carries(s) {
			s.set(into, s.rowsOf(incoming))
			return false, nil
		}
		s.set(into, s.rowsOf(held))
		return true, nil
	}
	panic(fmt.Sprintf("%s declares no restore rule", s.spec.Name))
}

// missing counts the rows a take adopting there lands beyond there's own: a
// row held whose key there lacks, or one the tie keeps over there's row of the
// key. [LAW:single-enforcer] it is the take's own union compared with there,
// so what a take would carry and what it carries are one decision.
func (s StoreWideRecords[R]) missing(held, there Export) (int, []Conflict) {
	var taken Export
	conflicts := s.take(&taken, there, held)
	holds := map[RowKey]Cells{}
	for _, row := range s.rowsOf(there) {
		holds[s.key(row)] = s.cells(row)
	}
	count := 0
	for _, row := range s.rowsOf(taken) {
		if cells, ok := holds[s.key(row)]; !ok || !slices.Equal(cells, s.cells(row)) {
			count++
		}
	}
	return count, conflicts
}

// Collection is a declared record collection as a whole-store path sees it:
// its names, its tables, and its rows in their stored form. It is sealed:
// only OwnedRecords and StoreWideRecords are collections.
type Collection interface {
	Name() string
	Noun() string
	Plural() string
	Since() int
	Shape() TableShape
	Rows(Export) ([]Row, error)
	Put(Export, []Stored) (Export, error)
	newRows() any
	cloneRows(any) any
	exportRows(any, *Export)
	collection()
}

// OwnedCollection is a declared collection whose rows belong to issues, as a
// merge reads and sets them: the merge decides each row's presence by the
// same rule as a membership's, so the rule has one home, the merge's.
type OwnedCollection interface {
	Collection
	Held(Export) []OwnedRow
	Set(Export, []OwnedRow) Export
	cut(*Export, func(ID) bool)
	cutRows(any, func(ID) bool)
}

type storeWideCollection interface {
	Collection
	merge(*Export, []Export) []Conflict
	take(*Export, Export, Export) []Conflict
	restoreRows(*Export, Export, Export) (bool, []Conflict)
	missing(Export, Export) (int, []Conflict)
}

// Registry is the declared record collections. Every whole-store path
// iterates it, so a collection declared here reaches all of them with no edit
// of their own.
type Registry struct {
	all       []Collection
	owned     []OwnedCollection
	storeWide []storeWideCollection
}

// NewRegistry is a registry of these collections, in this order.
func NewRegistry(collections ...Collection) Registry {
	var r Registry
	names := map[string]bool{}
	for _, c := range collections {
		if names[c.Name()] {
			panic(fmt.Sprintf("record collection %s is declared twice", c.Name()))
		}
		names[c.Name()] = true
		if c.Since() < 1 || c.Since() > ExportVersion {
			panic(fmt.Sprintf("record collection %s is first carried by export version %d, outside 1..%d", c.Name(), c.Since(), ExportVersion))
		}
		r.all = append(r.all, c)
		switch c := c.(type) {
		case OwnedCollection:
			r.owned = append(r.owned, c)
		case storeWideCollection:
			r.storeWide = append(r.storeWide, c)
		}
	}
	return r
}

// All is every declared collection; Owned and StoreWide are each arm's.
func (r Registry) All() []Collection { return slices.Clone(r.all) }

func (r Registry) Owned() []OwnedCollection { return slices.Clone(r.owned) }

func (r Registry) StoreWide() []Collection {
	out := make([]Collection, len(r.storeWide))
	for i, c := range r.storeWide {
		out[i] = c
	}
	return out
}

// Cut is e with no owned row of an issue kept refuses. Store-wide rows are
// nobody's, so nothing here touches them.
func (r Registry) Cut(e Export, kept func(ID) bool) Export {
	for _, c := range r.owned {
		c.cut(&e, kept)
	}
	return e
}

// MergeStoreWide sets every store-wide collection of into to the union of the
// sides' rows, settled by each collection's tie, and reports the keys a
// Conflicting tie could not settle. Store-wide rows need no issue scope, so a
// merge runs this first and cuts by the merged purges.
func (r Registry) MergeStoreWide(into *Export, sides ...Export) []Conflict {
	var conflicts []Conflict
	for _, c := range r.storeWide {
		conflicts = append(conflicts, c.merge(into, sides)...)
	}
	return conflicts
}

// Take is chosen with every store-wide collection's rows unioned with
// discarded's, cut by the purges that union holds: a take adopts one side's
// history, owned rows included, and keeps what the other side recorded
// store-wide. A key the two hold with different content that a tie does not
// settle refuses it.
func (r Registry) Take(chosen, discarded Export) (Export, error) {
	out := chosen
	var conflicts []Conflict
	for _, c := range r.storeWide {
		conflicts = append(conflicts, c.take(&out, chosen, discarded)...)
	}
	if err := refusal(conflicts); err != nil {
		return Export{}, err
	}
	return r.ApplyPurges(out, out.Purges), nil
}

// Restore is what a whole-store write of incoming lands, given the store-wide
// rows held: the owned rows are incoming's, and each store-wide collection's
// follow its restore rule. Then the purges landed cut it, so an old export
// cannot bring back a ticket the store purged. kept names the collections
// incoming does not carry whose held rows were left as they are.
func (r Registry) Restore(incoming, held Export) (landed Export, kept []Collection, err error) {
	landed = incoming
	var conflicts []Conflict
	for _, c := range r.storeWide {
		left, cs := c.restoreRows(&landed, incoming, held)
		if left {
			kept = append(kept, c)
		}
		conflicts = append(conflicts, cs...)
	}
	if err := refusal(conflicts); err != nil {
		return Export{}, nil, err
	}
	return r.ApplyPurges(landed, landed.Purges), kept, nil
}

// Missing counts, per store-wide collection, the rows a take adopting there
// lands beyond there's own: what adopting there would lose unless carried.
func (r Registry) Missing(held, there Export) (map[string]int, error) {
	counts := map[string]int{}
	var conflicts []Conflict
	for _, c := range r.storeWide {
		n, cs := c.missing(held, there)
		counts[c.Name()] = n
		conflicts = append(conflicts, cs...)
	}
	if err := refusal(conflicts); err != nil {
		return nil, err
	}
	return counts, nil
}
