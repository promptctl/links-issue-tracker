package model

import (
	"fmt"
	"maps"
	"slices"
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
		stored.Nested = append(stored.Nested, rows)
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
		var nested []Cells
		if i < len(s.Nested) {
			nested = s.Nested[i]
		}
		if row, err = n.attach(row, &r.shape.Nested[i], nested); err != nil {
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

// heldIn is what set holds of the collection, as the shape its kind keeps.
func heldIn[T any](set RecordSet, name string) T {
	rows, ok := set.rows[name].(T)
	if !ok {
		panic(fmt.Sprintf("record set holds no %s: it was built by a registry that does not declare them", name))
	}
	return rows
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
// keeps every row both sides hold of the issues it keeps, the remote's on a
// shared key; a take keeps the chosen side's; a restore lands the export's,
// and an export that predates the collection lands none, as the issues the
// rows belong to are replaced with it.
func OwnedByIssue[R Record[R]](spec RecordSpec[R], issue func(R) ID, nested ...Nest[R]) OwnedRecords[R] {
	return OwnedRecords[R]{records: newRecords(spec, nested), issue: issue}
}

// Owner is the issue a row belongs to.
func (o OwnedRecords[R]) Owner(row R) ID { return o.issue(row) }

// In is the collection's rows in a RecordSet, each issue's run under its id
// in the order it was written, for an engine that holds them there: one
// issue's rows are a lookup, not a scan of the whole store's.
func (o OwnedRecords[R]) In(set RecordSet) map[ID][]R {
	return heldIn[map[ID][]R](set, o.spec.Name)
}

// Add files row in set under the issue it belongs to.
func (o OwnedRecords[R]) Add(set RecordSet, row R) {
	runs := o.In(set)
	runs[o.issue(row)] = append(runs[o.issue(row)], row)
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

func (o OwnedRecords[R]) collection() {}

func (o OwnedRecords[R]) cut(e *Export, kept func(ID) bool) {
	rows := o.rowsOf(*e)
	if rows == nil {
		return
	}
	*o.spec.Field(e) = slices.DeleteFunc(slices.Clone(rows), func(row R) bool { return !kept(o.issue(row)) })
}

func (o OwnedRecords[R]) cutRows(rows any, kept func(ID) bool) {
	maps.DeleteFunc(rows.(map[ID][]R), func(issue ID, _ []R) bool { return !kept(issue) })
}

// merge keeps every row a side admits, once by key, a later side's on a shared
// key. [LAW:one-type-per-behavior]
func (o OwnedRecords[R]) merge(into *Export, sides []Side) {
	byKey := map[RowKey]R{}
	for _, side := range sides {
		for _, row := range o.rowsOf(side.Rows) {
			if side.Admits(o.issue(row)) {
				byKey[o.key(row)] = row
			}
		}
	}
	rows := make([]R, 0, len(byKey))
	for _, row := range byKey {
		rows = append(rows, row)
	}
	o.set(into, rows)
}

func (o OwnedRecords[R]) take(into *Export, chosen Export) {
	o.set(into, o.rowsOf(chosen))
}

func (o OwnedRecords[R]) restore(into *Export, incoming Export) {
	o.set(into, o.rowsOf(incoming))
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
// export does with the store's rows.
func StoreWide[R Record[R]](spec RecordSpec[R], tie Tie[R], restore RestoreRule) StoreWideRecords[R] {
	return StoreWideRecords[R]{records: newRecords(spec, nil), tie: tie, restore: restore}
}

// In is the collection's rows in a RecordSet, in the order they were written,
// for an engine that holds them there.
func (s StoreWideRecords[R]) In(set RecordSet) *[]R {
	return heldIn[*[]R](set, s.spec.Name)
}

func (s StoreWideRecords[R]) newRows() any { return &[]R{} }

func (s StoreWideRecords[R]) cloneRows(rows any) any {
	out := cloned(*rows.(*[]R))
	return &out
}

func (s StoreWideRecords[R]) exportRows(rows any, e *Export) {
	*s.spec.Field(e) = s.sorted(*rows.(*[]R))
}

// Restated is this declaration under other rules: the same collection, rows
// and tables, merged, taken and restored as tie and restore say.
func (s StoreWideRecords[R]) Restated(tie Tie[R], restore RestoreRule) StoreWideRecords[R] {
	return StoreWideRecords[R]{records: s.records, tie: tie, restore: restore}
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

// Conflicting keeps neither: one key held with different content is a
// conflict, reported, never settled by silently keeping one side's row.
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

// missing counts the rows held whose key there lacks: what a take that adopts
// there would lose. A key there holds with different content is not missing;
// under a Conflicting tie it is a conflict.
func (s StoreWideRecords[R]) missing(held, there Export) (int, []Conflict) {
	thereByKey := map[RowKey]R{}
	for _, row := range s.rowsOf(there) {
		thereByKey[s.key(row)] = row
	}
	count := 0
	var conflicts []Conflict
	for _, row := range s.rowsOf(held) {
		k := s.key(row)
		other, ok := thereByKey[k]
		switch {
		case !ok:
			count++
		case !slices.Equal(s.cells(row), s.cells(other)):
			if _, settled := s.tie.pick(row, other); !settled {
				conflicts = append(conflicts, Conflict{Collection: s.spec.Name, Key: k.Parts()})
			}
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

type ownedCollection interface {
	Collection
	cut(*Export, func(ID) bool)
	cutRows(any, func(ID) bool)
	merge(*Export, []Side)
	take(*Export, Export)
	restore(*Export, Export)
}

type storeWideCollection interface {
	Collection
	merge(*Export, []Export) []Conflict
	take(*Export, Export, Export) []Conflict
	restoreRows(*Export, Export, Export) (bool, []Conflict)
	missing(Export, Export) (int, []Conflict)
}

// Side is one side of a merge: its rows, and which issues' rows it may give.
type Side struct {
	Rows   Export
	Admits func(issue ID) bool
}

// Registry is the declared record collections. Every whole-store path
// iterates it, so a collection declared here reaches all of them with no edit
// of their own.
type Registry struct {
	all       []Collection
	owned     []ownedCollection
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
		case ownedCollection:
			r.owned = append(r.owned, c)
		case storeWideCollection:
			r.storeWide = append(r.storeWide, c)
		}
	}
	return r
}

// All is every declared collection; Owned and StoreWide are each arm's.
func (r Registry) All() []Collection { return slices.Clone(r.all) }

func (r Registry) Owned() []Collection {
	out := make([]Collection, len(r.owned))
	for i, c := range r.owned {
		out[i] = c
	}
	return out
}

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

// MergeOwned sets every owned collection of into to the rows the sides admit,
// a later side's on a shared key.
func (r Registry) MergeOwned(into *Export, sides ...Side) {
	for _, c := range r.owned {
		c.merge(into, sides)
	}
}

// Take is chosen with every store-wide collection's rows unioned with
// discarded's, cut by the purges that union holds: a take adopts one side's
// history and keeps what the other side recorded store-wide.
func (r Registry) Take(chosen, discarded Export) (Export, []Conflict) {
	out := chosen
	var conflicts []Conflict
	for _, c := range r.owned {
		c.take(&out, chosen)
	}
	for _, c := range r.storeWide {
		conflicts = append(conflicts, c.take(&out, chosen, discarded)...)
	}
	return r.ApplyPurges(out, out.Purges), conflicts
}

// Restore is what a whole-store write of incoming lands, given the store-wide
// rows held: each owned collection's rows are incoming's; each store-wide
// collection's follow its restore rule. Then the purges landed cut it, so an
// old export cannot bring back a ticket the store purged. kept names the
// collections incoming does not carry whose held rows were left as they are.
func (r Registry) Restore(incoming, held Export) (landed Export, kept []Collection, conflicts []Conflict) {
	landed = incoming
	for _, c := range r.owned {
		c.restore(&landed, incoming)
	}
	for _, c := range r.storeWide {
		left, cs := c.restoreRows(&landed, incoming, held)
		if left {
			kept = append(kept, c)
		}
		conflicts = append(conflicts, cs...)
	}
	return r.ApplyPurges(landed, landed.Purges), kept, conflicts
}

// Missing counts, per store-wide collection, the rows held whose key there
// lacks: what adopting there would lose unless carried.
func (r Registry) Missing(held, there Export) (map[string]int, []Conflict) {
	counts := map[string]int{}
	var conflicts []Conflict
	for _, c := range r.storeWide {
		n, cs := c.missing(held, there)
		counts[c.Name()] = n
		conflicts = append(conflicts, cs...)
	}
	return counts, conflicts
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
