package engine

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"iter"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"

	"google.golang.org/protobuf/proto"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/host"
	"maragu.dev/s4ql/internal/s4qlpb"
)

// memory is a [database] in memory, for the fuzz test, which runs many more statements with it than it
// could on the storage core. It scans by an index as [memTx.scan] says. A write
// transaction changes a copy of the tables, which its commit puts in place. A real that is -0.0 is
// stored as 0.0, as the core stores it, and the keys are compared as SQLite compares them.
type memory struct {
	tables map[string]*memTable
}

type memTable struct {
	ct *s4qlpb.CreateTable
	// rows by the key of the values of their primary key, as [memKeyOf] gives it.
	rows map[string][]*s4qlpb.Value
	// indexes of the table, in the order in which they were created. A memory holds the definition
	// of an index and nothing else: a scan by one sorts the rows of the table.
	indexes []*s4qlpb.CreateIndex
	// made numbers the tables of the memory in the order in which they were created.
	made int
}

// memKeyOf the values of a primary key: each value has its length before it, so that no two keys have one text.
func memKeyOf(key []*s4qlpb.Value) string {
	var b strings.Builder
	for _, v := range key {
		k := memKey(v)
		fmt.Fprintf(&b, "%v:%v", len(k), k)
	}
	return b.String()
}

// compareKeys compares two primary keys, value by value.
func compareKeys(a, b []*s4qlpb.Value) int {
	return slices.CompareFunc(a, b, compareValues)
}

// memKey of a value of a primary key: values that SQLite takes for one key, such as 0.0 and -0.0,
// have one memKey.
func memKey(v *s4qlpb.Value) string {
	switch v.WhichKind() {
	case s4qlpb.Value_Integer_case:
		return fmt.Sprint("i", v.GetInteger())
	case s4qlpb.Value_Real_case:
		r := v.GetReal()
		if r == 0 {
			r = 0
		}
		return fmt.Sprint("r", math.Float64bits(r))
	case s4qlpb.Value_Text_case:
		return "t" + v.GetText()
	case s4qlpb.Value_Blob_case:
		return "b" + string(v.GetBlob())
	}
	panic(fmt.Sprintf("engine: a key of kind %v", v.WhichKind()))
}

// compareValues of one type, as SQLite compares them: integers and reals by their number, and text
// and blobs byte by byte.
func compareValues(a, b *s4qlpb.Value) int {
	switch a.WhichKind() {
	case s4qlpb.Value_Integer_case:
		return cmp.Compare(a.GetInteger(), b.GetInteger())
	case s4qlpb.Value_Real_case:
		return cmp.Compare(a.GetReal(), b.GetReal())
	case s4qlpb.Value_Text_case:
		return strings.Compare(a.GetText(), b.GetText())
	case s4qlpb.Value_Blob_case:
		return bytes.Compare(a.GetBlob(), b.GetBlob())
	}
	panic(fmt.Sprintf("engine: a key of kind %v", a.WhichKind()))
}

// compareBy compares the values a and b of the columns by, each in its direction, with NULL before
// every value ascending and after every value descending, as SQLite orders the values of a column.
func compareBy(by []core.KeyColumn, a, b []*s4qlpb.Value) int {
	for i, c := range by {
		var n int
		switch {
		case a[i].HasNull() && b[i].HasNull():
		case a[i].HasNull():
			n = -1
		case b[i].HasNull():
			n = 1
		default:
			n = compareValues(a[i], b[i])
		}
		if c.Descending {
			n = -n
		}
		if n != 0 {
			return n
		}
	}
	return 0
}

// sorted rows of the table, in the order of their keys.
func (t *memTable) sorted() [][]*s4qlpb.Value {
	key := primaryKey(t.ct)
	rows := slices.Collect(maps.Values(t.rows))
	slices.SortFunc(rows, func(a, b []*s4qlpb.Value) int { return compareKeys(valuesAt(a, key), valuesAt(b, key)) })
	return rows
}

// clone of the tables, with rows that are not shared.
func (m *memory) clone() map[string]*memTable {
	tables := make(map[string]*memTable, len(m.tables))
	for k, t := range m.tables {
		tables[k] = &memTable{ct: t.ct, rows: maps.Clone(t.rows), indexes: slices.Clone(t.indexes), made: t.made}
	}
	return tables
}

func (m *memory) begin(context.Context) (writeTx, error) {
	return &memTx{m: m, tables: m.clone()}, nil
}

// reader of the memory, which is the memory itself: it runs any number of read transactions at
// once.
func (m *memory) reader(context.Context) (readConn, error) {
	return m, nil
}

// lengthLimit of the memory is SQLite's default.
func (m *memory) lengthLimit() int {
	return 1_000_000_000
}

// stopped is nil: the memory never stops.
func (m *memory) stopped() error {
	return nil
}

func (m *memory) close(context.Context) error {
	return nil
}

func (m *memory) read(context.Context) (readTx, error) {
	return &memTx{m: m, tables: m.tables}, nil
}

// memTx is a transaction of a memory.
type memTx struct {
	m      *memory
	tables map[string]*memTable
	// saved is the state of tables at the savepoint that is open.
	saved map[string]*memTable
	// read is the number of rows that the scans and the gets of the transaction gave.
	read int64
}

// objects of the schema as [schemaTable] holds them, worked out from the definitions of the tables.
func (x *memTx) objects() *memTable {
	t := &memTable{ct: schemaTable, rows: map[string][]*s4qlpb.Value{}, indexes: schemaIndexes}
	add := func(values ...string) {
		var row []*s4qlpb.Value
		for _, v := range values {
			row = append(row, s4qlpb.Value_builder{Text: new(v)}.Build())
		}
		t.rows[memKeyOf(row[1:2])] = row
	}
	for _, of := range x.tables {
		add("table", of.ct.GetTable(), of.ct.GetTable())
		for _, ix := range of.indexes {
			add("index", ix.GetIndex(), of.ct.GetTable())
		}
	}
	return t
}

// named gives the table of the name, or [schemaTable] with its rows, or nil.
func (x *memTx) named(name string) *memTable {
	if isSchema(name) {
		return x.objects()
	}
	return x.tables[fold(name)]
}

func (x *memTx) table(_ context.Context, name string) (*s4qlpb.CreateTable, error) {
	if t := x.named(name); t != nil {
		return t.ct, nil
	}
	return nil, nil
}

func (x *memTx) indexes(_ context.Context, name string) ([]*s4qlpb.CreateIndex, error) {
	return x.named(name).indexes, nil
}

func (x *memTx) index(_ context.Context, name string) (*s4qlpb.CreateIndex, error) {
	for _, t := range x.tables {
		for _, ix := range t.indexes {
			if fold(ix.GetIndex()) == fold(name) && !strings.HasPrefix(ix.GetIndex(), "sqlite_") {
				return ix, nil
			}
		}
	}
	return nil, nil
}

// compareNullable is [compareValues] of two values of a column that takes NULL, of which NULL is
// the least, as SQLite sorts it.
func compareNullable(a, b *s4qlpb.Value) int {
	switch {
	case a.HasNull() && b.HasNull():
		return 0
	case a.HasNull():
		return -1
	case b.HasNull():
		return 1
	}
	return compareValues(a, b)
}

// scan the rows of the table as the storage core does, by a way of its own: it sorts every row by
// the key of the index, each column in its direction, and then keeps the rows whose leading columns
// are equal to the pinned values, NULL to NULL, and whose next column is not NULL and within the
// bounds; for a scan of several values it keeps those with one of them in their column, which is none of
// the pinned ones. For a scan with an order, it then sorts those rows by the columns of the order, and the
// rows that tie by the primary key, or by its reverse for a scan backward, and counts every one of
// them as read before it gives the first, as the core does.
func (x *memTx) scan(_ context.Context, name string, scan core.IndexScan) iter.Seq2[[]*s4qlpb.Value, error] {
	return func(yield func([]*s4qlpb.Value, error) bool) {
		t := x.named(name)
		var key []int
		descending := map[int]bool{}
		if scan.Index != "" {
			var found *s4qlpb.CreateIndex
			for _, ix := range t.indexes {
				if fold(ix.GetIndex()) == fold(scan.Index) {
					found = ix
				}
			}
			if found == nil {
				yield(nil, internalError("a scan of the index %v, which the table %v does not have", scan.Index, name))
				return
			}
			for _, c := range found.GetColumns() {
				key = append(key, int(c.GetColumn()))
				descending[int(c.GetColumn())] = c.GetDescending()
			}
		}
		for _, position := range t.ct.GetPrimaryKey() {
			if !slices.Contains(key, int(position)) {
				key = append(key, int(position))
			}
		}
		rows := slices.Collect(maps.Values(t.rows))
		slices.SortFunc(rows, func(a, b []*s4qlpb.Value) int {
			for i, position := range key {
				c := compareNullable(a[position], b[position])
				if descending[position] != (scan.ReverseFrom <= i && i < scan.ReverseTo) {
					c = -c
				}
				if c != 0 {
					return c
				}
			}
			return 0
		})
		if scan.Backward {
			slices.Reverse(rows)
		}
		in, key := lookedUp(key, scan)
		var within [][]*s4qlpb.Value
	rows:
		for _, row := range rows {
			if in >= 0 && !slices.ContainsFunc(scan.In, func(v *s4qlpb.Value) bool { return compareNullable(row[in], v) == 0 }) {
				continue
			}
			for i, v := range scan.Equal {
				if compareNullable(row[key[i]], v) != 0 {
					continue rows
				}
			}
			if scan.Lower.Value != nil || scan.Upper.Value != nil {
				v := row[key[len(scan.Equal)]]
				if v.HasNull() {
					continue
				}
				if scan.Lower.Value != nil {
					if c := compareValues(v, scan.Lower.Value); c < 0 || c == 0 && scan.Lower.Open {
						continue
					}
				}
				if scan.Upper.Value != nil {
					if c := compareValues(v, scan.Upper.Value); c > 0 || c == 0 && scan.Upper.Open {
						continue
					}
				}
			}
			if len(scan.Order) > 0 {
				within = append(within, row)
				continue
			}
			x.read++
			if !yield(row, nil) {
				return
			}
		}
		primary := primaryKey(t.ct)
		slices.SortFunc(within, func(a, b []*s4qlpb.Value) int {
			for _, o := range scan.Order {
				c := compareNullable(a[o.Position], b[o.Position])
				if o.Descending {
					c = -c
				}
				if c != 0 {
					return c
				}
			}
			c := compareKeys(valuesAt(a, primary), valuesAt(b, primary))
			if scan.Backward {
				c = -c
			}
			return c
		})
		x.read += int64(len(within))
		for _, row := range within {
			if !yield(row, nil) {
				return
			}
		}
	}
}

// lookedUp gives the position of the column whose values In of the scan has, or -1, and the other columns of
// the key, of which Equal pins the first and the bounds are on the next.
func lookedUp(key []int, scan core.IndexScan) (int, []int) {
	if len(scan.In) == 0 {
		return -1, key
	}
	return key[scan.InAt], slices.Delete(slices.Clone(key), scan.InAt, scan.InAt+1)
}

func (x *memTx) get(_ context.Context, name string, key []*s4qlpb.Value) ([]*s4qlpb.Value, error) {
	row := x.named(name).rows[memKeyOf(key)]
	if row != nil {
		x.read++
	}
	return row, nil
}

func (x *memTx) rowsRead() int64 {
	return x.read
}

func (x *memTx) createIndex(_ context.Context, ci *s4qlpb.CreateIndex) error {
	t := x.tables[fold(ci.GetTable())]
	if ci.GetUnique() {
		for _, row := range t.rows {
			if s := setOf(ci); t.holds(s, row, true) {
				return t.failed(s)
			}
		}
	}
	t.indexes = append(t.indexes, ci)
	return nil
}

func (x *memTx) dropIndex(_ context.Context, name string) error {
	for _, t := range x.tables {
		t.indexes = slices.DeleteFunc(t.indexes, func(ix *s4qlpb.CreateIndex) bool { return fold(ix.GetIndex()) == fold(name) })
	}
	return nil
}

// dropColumn takes the column out of the table, its rows, and the positions of its key and its indexes.
func (x *memTx) dropColumn(_ context.Context, name string, position int) error {
	t := x.tables[fold(name)]
	moved := func(positions []uint32) []uint32 {
		var to []uint32
		for _, p := range positions {
			if int(p) != position {
				to = append(to, p-uint32(min(1, max(0, int(p)-position))))
			}
		}
		return to
	}
	ct := proto.CloneOf(t.ct)
	ct.SetColumns(slices.Delete(ct.GetColumns(), position, position+1))
	ct.SetPrimaryKey(moved(ct.GetPrimaryKey()))
	for _, u := range ct.GetUnique() {
		u.SetColumns(moved(u.GetColumns()))
	}
	ct.SetForeignKeys(slices.DeleteFunc(ct.GetForeignKeys(), func(k *s4qlpb.ForeignKey) bool { return slices.Contains(k.GetColumns(), uint32(position)) }))
	for _, k := range ct.GetForeignKeys() {
		k.SetColumns(moved(k.GetColumns()))
	}
	dropped := &memTable{ct: ct, rows: map[string][]*s4qlpb.Value{}}
	for _, ix := range t.indexes {
		ix = proto.CloneOf(ix)
		for _, c := range ix.GetColumns() {
			c.SetColumn(moved([]uint32{c.GetColumn()})[0])
		}
		dropped.indexes = append(dropped.indexes, ix)
	}
	for k, row := range t.rows {
		dropped.rows[k] = slices.Delete(slices.Clone(row), position, position+1)
	}
	x.tables[fold(name)] = dropped
	return nil
}

// addColumn writes the default of the column, or NULL, into every row. Its commit puts the tables in
// place, so it takes every column that SQLite takes on a table whose rows the transaction deleted.
func (x *memTx) addColumn(_ context.Context, name string, c *s4qlpb.Column, keys []*s4qlpb.ForeignKey, withRows error) error {
	t := x.tables[fold(name)]
	c = proto.CloneOf(c)
	d := c.GetDefault().GetLiteral()
	if d.HasReal() && d.GetReal() == 0 {
		c.SetDefault(s4qlpb.Expression_builder{Literal: s4qlpb.Value_builder{Real: new(0.0)}.Build()}.Build())
	}
	if len(t.rows) > 0 && withRows != nil {
		return withRows
	}
	ct := proto.CloneOf(t.ct)
	ct.SetColumns(append(ct.GetColumns(), c))
	for _, k := range keys {
		k = proto.CloneOf(k)
		k.SetColumns([]uint32{uint32(len(ct.GetColumns()) - 1)})
		ct.SetForeignKeys(append(ct.GetForeignKeys(), k))
	}
	rows := map[string][]*s4qlpb.Value{}
	for k, row := range t.rows {
		v := c.GetDefault().GetLiteral()
		if v == nil {
			v = null()
		}
		rows[k] = append(slices.Clone(row), v)
	}
	x.tables[fold(name)] = &memTable{ct: ct, rows: rows, indexes: t.indexes, made: t.made}
	return nil
}

// renamed makes each table again, with every foreign key that references the table of the name changed by
// key, and that table and its indexes by table. The tables can be shared with other transactions, so none is
// changed in place.
func (x *memTx) renamed(name string, key func(k *s4qlpb.ForeignKey), table func(ct *s4qlpb.CreateTable, indexes []*s4qlpb.CreateIndex)) {
	tables := map[string]*memTable{}
	for folded, t := range x.tables {
		t = &memTable{ct: proto.CloneOf(t.ct), rows: t.rows, indexes: slices.Clone(t.indexes)}
		for _, k := range t.ct.GetForeignKeys() {
			if fold(k.GetParent()) == fold(name) {
				key(k)
			}
		}
		if folded == fold(name) {
			for i, ix := range t.indexes {
				t.indexes[i] = proto.CloneOf(ix)
			}
			table(t.ct, t.indexes)
		}
		tables[fold(t.ct.GetTable())] = t
	}
	x.tables = tables
}

func (x *memTx) renameColumn(_ context.Context, name string, position int, to string) error {
	old := x.tables[fold(name)].ct.GetColumns()[position].GetName()
	x.renamed(name, func(k *s4qlpb.ForeignKey) {
		columns := k.GetParentColumns()
		for i, c := range columns {
			if fold(c) == fold(old) {
				columns[i] = to
			}
		}
	}, func(ct *s4qlpb.CreateTable, _ []*s4qlpb.CreateIndex) { ct.GetColumns()[position].SetName(to) })
	return nil
}

func (x *memTx) renameTable(_ context.Context, name, to string) error {
	x.renamed(name, func(k *s4qlpb.ForeignKey) { k.SetParent(to) }, func(ct *s4qlpb.CreateTable, indexes []*s4qlpb.CreateIndex) {
		for _, ix := range indexes {
			ix.SetTable(to)
			if n, ok := strings.CutPrefix(ix.GetIndex(), "sqlite_autoindex_"+ct.GetTable()+"_"); ok {
				ix.SetIndex("sqlite_autoindex_" + to + "_" + n)
			}
		}
		ct.SetTable(to)
	})
	return nil
}

// createTable keeps a default of -0.0 as 0.0, as the core does, which is what SQLite stores for it.
func (x *memTx) createTable(_ context.Context, ct *s4qlpb.CreateTable) error {
	ct = proto.CloneOf(ct)
	for _, c := range ct.GetColumns() {
		if d := c.GetDefault().GetLiteral(); d.HasReal() && d.GetReal() == 0 {
			c.SetDefault(s4qlpb.Expression_builder{Literal: s4qlpb.Value_builder{Real: new(0.0)}.Build()}.Build())
		}
	}
	t := &memTable{ct: ct, rows: map[string][]*s4qlpb.Value{}, made: 1}
	for _, other := range x.tables {
		t.made = max(t.made, other.made+1)
	}
	for i, u := range ct.GetUnique() {
		n := i + 1
		if i >= int(ct.GetUniqueBeforePrimaryKey()) {
			// The index of the primary key comes before it.
			n++
		}
		ix := s4qlpb.CreateIndex_builder{Index: new(fmt.Sprint("sqlite_autoindex_", ct.GetTable(), "_", n)), Table: new(ct.GetTable()), Unique: new(true)}
		for _, position := range u.GetColumns() {
			ix.Columns = append(ix.Columns, s4qlpb.IndexColumn_builder{Column: new(position)}.Build())
		}
		t.indexes = append(t.indexes, ix.Build())
	}
	x.tables[fold(ct.GetTable())] = t
	return nil
}

func (x *memTx) dropTable(_ context.Context, name string) error {
	delete(x.tables, fold(name))
	return nil
}

func (x *memTx) upsert(_ context.Context, name string, row []*s4qlpb.Value) error {
	t := x.tables[fold(name)]
	if s, ok := t.collides(row, false); ok {
		return t.failed(s)
	}
	stored := make([]*s4qlpb.Value, len(row))
	for i, v := range row {
		if v.HasReal() && v.GetReal() == 0 {
			v = s4qlpb.Value_builder{Real: new(0.0)}.Build()
		}
		stored[i] = v
	}
	t.rows[memKeyOf(valuesAt(stored, primaryKey(t.ct)))] = stored
	return nil
}

// insertNew does not measure the record of the row, as a memory holds rows of any length.
func (x *memTx) insertNew(ctx context.Context, name string, row []*s4qlpb.Value, on core.Conflict) (bool, error) {
	t := x.tables[fold(name)]
	if len(on.Target) > 0 {
		if s := (uniqueSet{columns: on.Target}); t.holds(s, row, false) {
			return false, nil
		}
	}
	if s, ok := t.collides(row, true); ok {
		if on.Any {
			return false, nil
		}
		return false, t.failed(s)
	}
	return true, x.upsert(ctx, name, row)
}

// collides gives the first set of unique columns of t, in the order in which SQLite checks them, in which
// a row of t has the values of row: a new row, or one of the key of row as it is now if not.
func (t *memTable) collides(row []*s4qlpb.Value, isNew bool) (uniqueSet, bool) {
	var sets []uniqueSet
	key := uniqueSet{columns: primaryKey(t.ct)}
	for i, ix := range t.indexes {
		if i == int(t.ct.GetUniqueBeforePrimaryKey()) {
			sets = append(sets, key)
		}
		if ix.GetUnique() {
			sets = append(sets, setOf(ix))
		}
	}
	if len(t.indexes) <= int(t.ct.GetUniqueBeforePrimaryKey()) {
		sets = append(sets, key)
	}
	for _, s := range slices.Backward(sets) {
		if t.holds(s, row, !isNew) {
			return s, true
		}
	}
	return uniqueSet{}, false
}

// holds reports whether a row of t, or if other one with another key, has the values of row in the columns
// of s.
func (t *memTable) holds(s uniqueSet, row []*s4qlpb.Value, other bool) bool {
	key := memKeyOf(valuesAt(row, primaryKey(t.ct)))
	for k, r := range t.rows {
		if other && k == key {
			continue
		}
		if !slices.ContainsFunc(s.columns, func(p int) bool { return r[p].HasNull() || row[p].HasNull() || !equalValues(r[p], row[p]) }) {
			return true
		}
	}
	return false
}

// setOf the columns of the unique index ix.
func setOf(ix *s4qlpb.CreateIndex) uniqueSet {
	s := uniqueSet{index: ix.GetIndex()}
	for _, c := range ix.GetColumns() {
		s.columns = append(s.columns, int(c.GetColumn()))
	}
	return s
}

func (t *memTable) failed(s uniqueSet) error {
	return uniqueFailed(&core.UniqueError{PrimaryKey: s.index == "", Message: s.failure(t.ct)})
}

func (x *memTx) delete(_ context.Context, name string, key []*s4qlpb.Value) (bool, error) {
	t := x.tables[fold(name)]
	k := memKeyOf(key)
	_, ok := t.rows[k]
	delete(t.rows, k)
	return ok, nil
}

// keys runs f with a set of keys in memory, whose all gives the least key above the one before, each
// time it looks, or, for a set in the order of the columns by, the keys in that order, as
// [compareBy] orders them.
func (x *memTx) keys(_ context.Context, name string, by []core.KeyColumn, f func(keySet) error) error {
	k := &memKeys{keys: map[string][]*s4qlpb.Value{}, by: by, rows: map[string][]*s4qlpb.Value{}}
	if by != nil {
		for _, position := range primaryKey(x.tables[fold(name)].ct) {
			k.at = append(k.at, slices.IndexFunc(by, func(c core.KeyColumn) bool { return c.Position == position }))
		}
	}
	return f(k)
}

type memKeys struct {
	keys map[string][]*s4qlpb.Value
	// by is the order of the set, and nil for the order of the key; rows holds the values of the
	// columns of by of each key, and at the places of the columns of the key in them.
	by   []core.KeyColumn
	rows map[string][]*s4qlpb.Value
	at   []int
}

func (k *memKeys) add(_ context.Context, key []*s4qlpb.Value) error {
	if k.by != nil {
		k.rows[memKeyOf(valuesAt(key, k.at))] = key
		return nil
	}
	k.keys[memKeyOf(key)] = key
	return nil
}

func (k *memKeys) all(context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	if k.by != nil {
		return func(yield func([]*s4qlpb.Value, error) bool) {
			rows := slices.Collect(maps.Values(k.rows))
			slices.SortFunc(rows, func(a, b []*s4qlpb.Value) int { return compareBy(k.by, a, b) })
			for _, r := range rows {
				if !yield(valuesAt(r, k.at), nil) {
					return
				}
			}
		}
	}
	return func(yield func([]*s4qlpb.Value, error) bool) {
		var last []*s4qlpb.Value
		for {
			var next []*s4qlpb.Value
			for _, key := range k.keys {
				if (last == nil || compareKeys(key, last) > 0) && (next == nil || compareKeys(key, next) < 0) {
					next = key
				}
			}
			if next == nil || !yield(next, nil) {
				return
			}
			last = next
		}
	}
}

func (k *memKeys) has(_ context.Context, key []*s4qlpb.Value) (bool, error) {
	_, ok := k.keys[memKeyOf(key)]
	return ok, nil
}

func (x *memTx) position() format.Name                  { return format.EmptyLog }
func (x *memTx) annotate(context.Context, string) error { return nil }
func (x *memTx) rollback(context.Context) error         { return nil }
func (x *memTx) end(context.Context) error              { return nil }
func (x *memTx) serving(context.Context) error          { return nil }
func (x *memTx) lost() error                            { return nil }
func (x *memTx) aborted() error                         { return nil }
func (x *memTx) release(context.Context) error          { x.saved = nil; return nil }

func (x *memTx) savepoint(context.Context) error {
	x.saved = (&memory{tables: x.tables}).clone()
	return nil
}

func (x *memTx) rollbackTo(context.Context) error {
	x.tables, x.saved = x.saved, nil
	return nil
}

func (x *memTx) commit(context.Context) error {
	x.m.tables = x.tables
	return nil
}

// state of the memory: each table, in the order of the names as bytes, with its columns, each with
// NULL after its type if it takes NULL, and its rows in the order of the key, and each value as text
// gives it.
func (m *memory) state(text func(*s4qlpb.Value) string) string {
	tables := slices.Collect(maps.Values(m.tables))
	slices.SortFunc(tables, func(a, b *memTable) int { return cmp.Compare(a.ct.GetTable(), b.ct.GetTable()) })
	var b strings.Builder
	for _, t := range tables {
		var columns []string
		for _, c := range t.ct.GetColumns() {
			column := c.GetName() + " " + typeName(c.GetType())
			if c.GetNullable() {
				column += " NULL"
			}
			if c.HasDefault() {
				column += " DEFAULT " + DefaultText(c, text)
			}
			columns = append(columns, column)
		}
		if key := primaryKey(t.ct); len(key) > 1 {
			names := make([]string, len(key))
			for i, k := range key {
				names[i] = t.ct.GetColumns()[k].GetName()
			}
			columns = append(columns, "KEY "+strings.Join(names, " "))
		}
		var rows []string
		for _, row := range t.sorted() {
			values := make([]string, len(row))
			for i, v := range row {
				values[i] = text(v)
			}
			rows = append(rows, strings.Join(values, ","))
		}
		fmt.Fprintf(&b, "%v (%v): %v\n", t.ct.GetTable(), strings.Join(columns, ", "), strings.Join(rows, " "))
	}
	// The indexes of the tables, as the tests of the engine on the core give them.
	for _, t := range tables {
		var indexes []string
		for _, ci := range t.indexes {
			var cs []string
			for _, c := range ci.GetColumns() {
				column := strconv.Quote(t.ct.GetColumns()[c.GetColumn()].GetName())
				if c.GetDescending() {
					column += " desc"
				}
				cs = append(cs, column)
			}
			unique := ""
			if ci.GetUnique() {
				unique = " unique"
			}
			indexes = append(indexes, strconv.Quote(ci.GetIndex())+unique+" ("+strings.Join(cs, ", ")+")")
		}
		if len(indexes) > 0 {
			fmt.Fprintf(&b, "%v: %v\n", strconv.Quote(t.ct.GetTable()), strings.Join(indexes, " "))
		}
	}
	for _, t := range tables {
		b.WriteString(ForeignKeysText(t.ct))
	}
	return b.String()
}

// ForeignKeysText of the table in the text of a state: a line for each of its foreign keys, in the order of
// the lines, since the storage orders the keys of a table in a way of its own.
func ForeignKeysText(ct *s4qlpb.CreateTable) string {
	var lines []string
	for _, k := range ct.GetForeignKeys() {
		var columns []string
		for _, position := range k.GetColumns() {
			columns = append(columns, ct.GetColumns()[position].GetName())
		}
		action := map[s4qlpb.DeleteAction]string{s4qlpb.DeleteAction_DELETE_ACTION_NO_ACTION: "NO ACTION", s4qlpb.DeleteAction_DELETE_ACTION_CASCADE: "CASCADE", s4qlpb.DeleteAction_DELETE_ACTION_SET_NULL: "SET NULL"}[k.GetOnDelete()]
		if k.GetOnUpdate() == s4qlpb.UpdateAction_UPDATE_ACTION_CASCADE {
			action += " ON UPDATE CASCADE"
		}
		lines = append(lines, fmt.Sprintf("%v (%v) references %v (%v) %v\n", ct.GetTable(), strings.Join(columns, ", "), k.GetParent(), strings.Join(k.GetParentColumns(), ", "), action))
	}
	slices.Sort(lines)
	return strings.Join(lines, "")
}

// references to the table, in the order of the core: those of the table that was created last first, and of
// one table first the keys that were written after the columns, the last first.
func (x *memTx) references(_ context.Context, name string) ([]core.Reference, error) {
	var references []core.Reference
	parent := x.tables[fold(name)].ct
	for _, t := range slices.SortedFunc(maps.Values(x.tables), func(a, b *memTable) int { return b.made - a.made }) {
		ct := t.ct
		keys := slices.Clone(ct.GetForeignKeys())
		slices.SortStableFunc(keys, func(a, b *s4qlpb.ForeignKey) int {
			place := func(k *s4qlpb.ForeignKey) int {
				if k.GetTableConstraint() {
					return len(ct.GetColumns())
				}
				return int(k.GetColumns()[0])
			}
			return place(a) - place(b)
		})
		for _, k := range slices.Backward(keys) {
			if fold(k.GetParent()) != fold(name) {
				continue
			}
			r := core.Reference{Child: ct.GetTable(), OnDelete: k.GetOnDelete(), OnUpdate: k.GetOnUpdate()}
			for i, position := range k.GetColumns() {
				r.Columns = append(r.Columns, int(position))
				r.Parent = append(r.Parent, columnPositions(parent)[fold(k.GetParentColumns()[i])])
			}
			references = append(references, r)
		}
	}
	return references, nil
}

// children in the order of the primary key.
func (x *memTx) children(_ context.Context, r core.Reference, of []*s4qlpb.Value) iter.Seq2[[]*s4qlpb.Value, error] {
	return func(yield func([]*s4qlpb.Value, error) bool) {
		for {
			// The table is read anew for each, since it changes in between.
			rows := x.tables[fold(r.Child)].sorted()
			i := slices.IndexFunc(rows, func(row []*s4qlpb.Value) bool { return sameKey(valuesAt(row, r.Columns), of) })
			if i < 0 || !yield(rows[i], nil) {
				return
			}
		}
	}
}

// childKeys looks at every row of the child.
func (x *memTx) childKeys(ctx context.Context, r core.Reference, of []*s4qlpb.Value, f func(keySet) error) error {
	t := x.tables[fold(r.Child)]
	return x.keys(ctx, r.Child, nil, func(k keySet) error {
		found := false
		for _, row := range t.rows {
			if sameKey(valuesAt(row, r.Columns), of) {
				found = true
				if err := k.add(ctx, valuesAt(row, primaryKey(t.ct))); err != nil {
					return err
				}
			}
		}
		if !found {
			return nil
		}
		return f(k)
	})
}

// sameKey reports whether a and b are the same values, none of them NULL.
func sameKey(a, b []*s4qlpb.Value) bool {
	null := (*s4qlpb.Value).HasNull
	return !slices.ContainsFunc(a, null) && !slices.ContainsFunc(b, null) && compareKeys(a, b) == 0
}

// foreignKeysBroken looks at every row of every table that has a foreign key.
func (x *memTx) foreignKeysBroken(ctx context.Context) (bool, error) {
	for name := range x.tables {
		references, _ := x.references(ctx, name)
		for _, r := range references {
			for _, row := range x.tables[fold(r.Child)].rows {
				values := valuesAt(row, r.Columns)
				if slices.ContainsFunc(values, (*s4qlpb.Value).HasNull) {
					continue
				}
				found := false
				for _, parent := range x.tables[name].rows {
					found = found || sameKey(valuesAt(parent, r.Parent), values)
				}
				if !found {
					return true, nil
				}
			}
		}
	}
	return false, nil
}

// NewMemory engine with the options, on a database in memory, and a function that gives the state of
// the database as text, with each value as its argument gives it.
func NewMemory(h host.Host, options Options, spoolDB func() *core.DB) (*Engine, func(text func(*s4qlpb.Value) string) string) {
	m := &memory{tables: map[string]*memTable{}}
	e := newEngine(m, h, options)
	e.newSpool = func(ctx context.Context, dirs []bool, usage *core.SpoolUsage) (*core.ReadSpool, error) {
		return spoolDB().NewReadSpool(ctx, dirs, usage)
	}
	e.newBufferedSpool = func(ctx context.Context, dirs []bool, usage *core.SpoolUsage, limit int64, compare func(a, b *s4qlpb.Value) (int, error)) (*core.ReadSpool, error) {
		return spoolDB().NewBufferedReadSpool(ctx, dirs, usage, limit, compare)
	}
	e.newValueSet = func(usage *core.SpoolUsage, limit int64) (*core.ValueSet, error) {
		return spoolDB().NewValueSet(usage, limit)
	}
	return e, m.state
}

// DefaultText of the default of the column c in the text of a state, or "" for a column without one:
// its literal as text gives it, or the tree of its expression, which [TreeText] writes.
func DefaultText(c *s4qlpb.Column, text func(*s4qlpb.Value) string) string {
	switch {
	case !c.HasDefault():
		return ""
	case c.GetDefault().HasLiteral():
		return text(c.GetDefault().GetLiteral())
	}
	return TreeText(c.GetDefault(), text)
}

// TreeText of the tree e of a default, read from the values of the commit format alone, and not
// through the tables of the engine: each literal as text gives it, a negation as -( ), every other
// operation in parentheses with its operator between its two operands, and a call with its argument.
// A node of another kind, or with another number of operands, is written as what it is, which no
// text of a state of SQLite has.
func TreeText(e *s4qlpb.Expression, text func(*s4qlpb.Value) string) string {
	of := func(operands []*s4qlpb.Expression) []string {
		texts := make([]string, len(operands))
		for i, o := range operands {
			texts[i] = TreeText(o, text)
		}
		return texts
	}
	switch e.WhichKind() {
	case s4qlpb.Expression_Literal_case:
		return text(e.GetLiteral())
	case s4qlpb.Expression_Operation_case:
		operands := of(e.GetOperation().GetOperands())
		operator, ok := map[s4qlpb.Operator]string{
			s4qlpb.Operator_OPERATOR_ADD:         "+",
			s4qlpb.Operator_OPERATOR_SUBTRACT:    "-",
			s4qlpb.Operator_OPERATOR_MULTIPLY:    "*",
			s4qlpb.Operator_OPERATOR_DIVIDE:      "/",
			s4qlpb.Operator_OPERATOR_CONCATENATE: "||",
		}[e.GetOperation().GetOperator()]
		condition, isCondition := map[s4qlpb.Operator]string{
			s4qlpb.Operator_OPERATOR_EQUAL:            "=",
			s4qlpb.Operator_OPERATOR_NOT_EQUAL:        "!=",
			s4qlpb.Operator_OPERATOR_LESS:             "<",
			s4qlpb.Operator_OPERATOR_LESS_OR_EQUAL:    "<=",
			s4qlpb.Operator_OPERATOR_GREATER:          ">",
			s4qlpb.Operator_OPERATOR_GREATER_OR_EQUAL: ">=",
		}[e.GetOperation().GetOperator()]
		switch {
		case isCondition && len(operands) == 2:
			return operands[0] + " " + condition + " " + operands[1]
		case e.GetOperation().GetOperator() == s4qlpb.Operator_OPERATOR_IS_NULL && len(operands) == 1:
			return operands[0] + " IS NULL"
		case e.GetOperation().GetOperator() == s4qlpb.Operator_OPERATOR_IS_NOT_NULL && len(operands) == 1:
			return operands[0] + " IS NOT NULL"
		case e.GetOperation().GetOperator() == s4qlpb.Operator_OPERATOR_IN && len(operands) > 1:
			return operands[0] + " IN (" + strings.Join(operands[1:], ", ") + ")"
		case e.GetOperation().GetOperator() == s4qlpb.Operator_OPERATOR_NOT_IN && len(operands) > 1:
			return operands[0] + " NOT IN (" + strings.Join(operands[1:], ", ") + ")"
		case e.GetOperation().GetOperator() == s4qlpb.Operator_OPERATOR_AND:
			return strings.Join(operands, " and ")
		case e.GetOperation().GetOperator() == s4qlpb.Operator_OPERATOR_CASE:
			return CaseText("case", operands)
		case e.GetOperation().GetOperator() == s4qlpb.Operator_OPERATOR_CASE_OF && len(operands) > 0:
			return CaseText("case "+operands[0], operands[1:])
		case e.GetOperation().GetOperator() == s4qlpb.Operator_OPERATOR_NEGATE && len(operands) == 1:
			return "-(" + operands[0] + ")"
		case ok && len(operands) == 2:
			return "(" + operands[0] + " " + operator + " " + operands[1] + ")"
		}
		return fmt.Sprintf("the operator %v of %v", e.GetOperation().GetOperator(), operands)
	case s4qlpb.Expression_Call_case:
		arguments := of(e.GetCall().GetArguments())
		function, ok := map[s4qlpb.Function]string{
			s4qlpb.Function_FUNCTION_LOWER:      "lower",
			s4qlpb.Function_FUNCTION_HEX:        "hex",
			s4qlpb.Function_FUNCTION_STRFTIME:   "strftime",
			s4qlpb.Function_FUNCTION_RANDOMBLOB: "randomblob",
			s4qlpb.Function_FUNCTION_DATE:       "date",
			s4qlpb.Function_FUNCTION_TIME:       "time",
			s4qlpb.Function_FUNCTION_DATETIME:   "datetime",
			s4qlpb.Function_FUNCTION_UNIXEPOCH:  "unixepoch",
			s4qlpb.Function_FUNCTION_JULIANDAY:  "julianday",
		}[e.GetCall().GetFunction()]
		if ok && len(arguments) <= 1 {
			return function + "(" + strings.Join(arguments, "") + ")"
		}
		if function, ok := map[s4qlpb.Function]string{
			s4qlpb.Function_FUNCTION_COALESCE: "coalesce",
			s4qlpb.Function_FUNCTION_IFNULL:   "ifnull",
			s4qlpb.Function_FUNCTION_NULLIF:   "nullif",
			s4qlpb.Function_FUNCTION_IIF:      "iif",
			s4qlpb.Function_FUNCTION_IF:       "if",
		}[e.GetCall().GetFunction()]; ok {
			return function + "(" + strings.Join(arguments, ", ") + ")"
		}
		if f := e.GetCall().GetFunction(); f >= s4qlpb.Function_FUNCTION_LENGTH && f <= s4qlpb.Function_FUNCTION_MAX {
			// The value of the enumeration has the name of the function, and of the type of a cast.
			name := strings.TrimPrefix(f.String(), "FUNCTION_")
			if typ, ok := strings.CutPrefix(name, "CAST_"); ok {
				return "cast(" + strings.Join(arguments, ", ") + " as " + typ + ")"
			}
			return strings.ToLower(name) + "(" + strings.Join(arguments, ", ") + ")"
		}
		return fmt.Sprintf("the function %v of %v", e.GetCall().GetFunction(), arguments)
	}
	return fmt.Sprintf("a node of the kind %v", e.WhichKind())
}

// CaseText is the text of a CASE that starts with head, of the texts of its pairs and of its ELSE.
func CaseText(head string, operands []string) string {
	for ; len(operands) > 1; operands = operands[2:] {
		head += " when " + operands[0] + " then " + operands[1]
	}
	if len(operands) == 1 {
		head += " else " + operands[0]
	}
	return head + " end"
}
