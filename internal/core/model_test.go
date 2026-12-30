package core_test

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"

	"google.golang.org/protobuf/proto"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sqlite"
	"maragu.dev/s4ql/internal/store/simstore"
)

// The model is a second, simpler account of what the database holds: tables and rows in maps,
// changed by its own code, and never by the code under test. The tests compare everything that the
// core returns and everything that it stores with it.

// mtable is a table of the model.
type mtable struct {
	create *s4qlpb.CreateTable
	// rows by the text of their primary key.
	rows map[string][]*s4qlpb.Value
	// indexes of the table, in the order in which they were created.
	indexes []*s4qlpb.CreateIndex
}

// key of a row of the table: the values of its primary-key columns, in key order.
func (t *mtable) key(row []*s4qlpb.Value) []*s4qlpb.Value {
	key := make([]*s4qlpb.Value, len(t.create.GetPrimaryKey()))
	for i, position := range t.create.GetPrimaryKey() {
		key[i] = row[position]
	}
	return key
}

// sorted rows of the table, in the order of the primary key.
func (t *mtable) sorted() [][]*s4qlpb.Value {
	rows := make([][]*s4qlpb.Value, 0, len(t.rows))
	for _, row := range t.rows {
		rows = append(rows, row)
	}
	slices.SortFunc(rows, func(a, b []*s4qlpb.Value) int { return compareKeys(t.key(a), t.key(b)) })
	return rows
}

// has reports whether the table has a column of the name.
func (t *mtable) has(name string) bool {
	return slices.ContainsFunc(t.create.GetColumns(), func(c *s4qlpb.Column) bool { return foldName(c.GetName()) == foldName(name) })
}

// filled reports whether the column c says what a row that is older than it holds there: a literal
// other than NULL, or NULL, for no default and for DEFAULT NULL, if it takes NULL.
func filled(c *s4qlpb.Column) bool {
	switch {
	case !c.HasDefault() || c.GetDefault().GetLiteral().HasNull():
		return c.GetNullable()
	default:
		return c.GetDefault().HasLiteral()
	}
}

// addColumn c to the table, after its last column, with its foreign keys, and with the value of its
// default, or NULL, at the end of every row. A row and a create table are shared with other states, so it
// changes neither.
func (t *mtable) addColumn(c *s4qlpb.Column, keys ...*s4qlpb.ForeignKey) {
	t.create = proto.CloneOf(t.create)
	for _, k := range keys {
		k = proto.CloneOf(k)
		k.SetColumns([]uint32{uint32(len(t.create.GetColumns()))})
		t.create.SetForeignKeys(append(t.create.GetForeignKeys(), k))
	}
	t.create.SetColumns(append(t.create.GetColumns(), proto.CloneOf(c)))
	for key, row := range t.rows {
		v := s4qlpb.Value_builder{Null: &s4qlpb.Null{}}.Build()
		if c.HasDefault() {
			v = c.GetDefault().GetLiteral()
		}
		t.rows[key] = append(slices.Clone(row), v)
	}
}

// holds reports whether the column at position is in the primary key, in a constraint of uniqueness, in an
// index, or in a foreign key that is a constraint of the table, any of which keeps it in the table.
func (t *mtable) holds(position uint32) bool {
	held := slices.Contains(t.create.GetPrimaryKey(), position)
	for _, u := range t.create.GetUnique() {
		held = held || slices.Contains(u.GetColumns(), position)
	}
	for _, k := range t.create.GetForeignKeys() {
		held = held || k.GetTableConstraint() && slices.Contains(k.GetColumns(), position)
	}
	for _, ci := range t.indexes {
		for _, c := range ci.GetColumns() {
			held = held || c.GetColumn() == position
		}
	}
	return held
}

// dropColumn at position, which nothing holds, from the table, with the foreign keys of it and its value in
// every row. It makes the create table, the indexes, and the rows again, since other states share them.
func (t *mtable) dropColumn(position uint32) {
	moved := func(positions []uint32) []uint32 {
		var to []uint32
		for _, p := range positions {
			switch {
			case p < position:
				to = append(to, p)
			case p > position:
				to = append(to, p-1)
			}
		}
		return to
	}
	was := t.create
	t.create = proto.CloneOf(was)
	t.create.SetColumns(slices.Delete(t.create.GetColumns(), int(position), int(position)+1))
	t.create.SetPrimaryKey(moved(was.GetPrimaryKey()))
	for i, u := range was.GetUnique() {
		t.create.GetUnique()[i].SetColumns(moved(u.GetColumns()))
	}
	var keys []*s4qlpb.ForeignKey
	for _, k := range t.create.GetForeignKeys() {
		if !slices.Contains(k.GetColumns(), position) {
			k.SetColumns(moved(k.GetColumns()))
			keys = append(keys, k)
		}
	}
	t.create.SetForeignKeys(keys)
	indexes := make([]*s4qlpb.CreateIndex, len(t.indexes))
	for i, ci := range t.indexes {
		indexes[i] = proto.CloneOf(ci)
		for _, c := range indexes[i].GetColumns() {
			c.SetColumn(moved([]uint32{c.GetColumn()})[0])
		}
	}
	t.indexes = indexes
	for key, row := range t.rows {
		t.rows[key] = slices.Delete(slices.Clone(row), int(position), int(position)+1)
	}
}

// position of the column of the name in the table, or -1.
func (t *mtable) position(name string) int {
	return slices.IndexFunc(t.create.GetColumns(), func(c *s4qlpb.Column) bool { return foldName(c.GetName()) == foldName(name) })
}

// renameKeys changes each foreign key of every table of the state that references the table t with rename. A
// create table is shared with other states, so it changes none.
func (s *mstate) renameKeys(t *mtable, rename func(k *s4qlpb.ForeignKey)) {
	name := foldName(t.create.GetTable())
	for _, child := range s.tables {
		child.create = proto.CloneOf(child.create)
		for _, k := range child.create.GetForeignKeys() {
			if foldName(k.GetParent()) == name {
				rename(k)
			}
		}
	}
}

// renameColumn at position of the table t of the state, and in each foreign key that references it.
func (s *mstate) renameColumn(t *mtable, position int, name string) {
	old := foldName(t.create.GetColumns()[position].GetName())
	s.renameKeys(t, func(k *s4qlpb.ForeignKey) {
		columns := slices.Clone(k.GetParentColumns())
		for i, c := range columns {
			if foldName(c) == old {
				columns[i] = name
			}
		}
		k.SetParentColumns(columns)
	})
	t.create.GetColumns()[position].SetName(name)
}

// renameTable t of the state, and in its indexes and in each foreign key that references it.
func (s *mstate) renameTable(t *mtable, name string) {
	s.renameKeys(t, func(k *s4qlpb.ForeignKey) { k.SetParent(name) })
	delete(s.tables, foldName(t.create.GetTable()))
	t.create.SetTable(name)
	for i, ci := range t.indexes {
		t.indexes[i] = proto.CloneOf(ci)
		t.indexes[i].SetTable(name)
	}
	s.tables[foldName(name)] = t
}

// mkeyColumn is a column of the key of an index or of a primary key in the model.
type mkeyColumn struct {
	position   uint32
	descending bool
}

// keyOf the index ci of the table, or of its primary key if ci is nil: the columns of the index,
// each in its direction, and then the primary-key columns that the index does not hold, ascending.
func (t *mtable) keyOf(ci *s4qlpb.CreateIndex) []mkeyColumn {
	var key []mkeyColumn
	for _, c := range ci.GetColumns() {
		key = append(key, mkeyColumn{c.GetColumn(), c.GetDescending()})
	}
	for _, position := range t.create.GetPrimaryKey() {
		if !slices.ContainsFunc(key, func(c mkeyColumn) bool { return c.position == position }) {
			key = append(key, mkeyColumn{position: position})
		}
	}
	return key
}

// sortedBy gives the rows of the table in the order of the key of its index ci, or of its primary
// key if ci is nil, or in the reverse of it, with NULL before every other value of a column: see
// [mtable.keyOf].
func (t *mtable) sortedBy(ci *s4qlpb.CreateIndex, backward bool) [][]*s4qlpb.Value {
	key := t.keyOf(ci)
	rows := make([][]*s4qlpb.Value, 0, len(t.rows))
	for _, row := range t.rows {
		rows = append(rows, row)
	}
	slices.SortFunc(rows, func(a, b []*s4qlpb.Value) int {
		for _, c := range key {
			d := compareValues(a[c.position], b[c.position])
			if c.descending != backward {
				d = -d
			}
			if d != 0 {
				return d
			}
		}
		return 0
	})
	return rows
}

// scanned rows of the table by its index ci, or by its primary key if ci is nil, as the scan says,
// in the order of [mtable.sortedBy]: those whose values in the leading columns of the key are
// those of Equal, where a NULL is the same as a NULL only, and whose value in the column after
// those is within both bounds, which no NULL is.
func (t *mtable) scanned(ci *s4qlpb.CreateIndex, scan core.IndexScan) [][]*s4qlpb.Value {
	key := t.keyOf(ci)
	// within reports whether v is within the bound b, which is the lower bound if lower is true.
	within := func(v *s4qlpb.Value, b core.Bound, lower bool) bool {
		switch {
		case b.Value == nil:
			return true
		case v.WhichKind() == s4qlpb.Value_Null_case:
			return false
		}
		d := compareValues(v, b.Value)
		if !lower {
			d = -d
		}
		return d > 0 || d == 0 && !b.Open
	}
	var rows [][]*s4qlpb.Value
	for _, row := range t.sortedBy(ci, scan.Backward) {
		matches := true
		for i, v := range scan.Equal {
			matches = matches && compareValues(row[key[i].position], v) == 0
		}
		if len(scan.Equal) < len(key) {
			v := row[key[len(scan.Equal)].position]
			matches = matches && within(v, scan.Lower, true) && within(v, scan.Upper, false)
		}
		if matches {
			rows = append(rows, row)
		}
	}
	return rows
}

// compareValues of one column as SQLite orders them: NULL before every other value, and the others
// as [compareKeys] compares them.
func compareValues(a, b *s4qlpb.Value) int {
	switch an, bn := a.WhichKind() == s4qlpb.Value_Null_case, b.WhichKind() == s4qlpb.Value_Null_case; {
	case an && bn:
		return 0
	case an:
		return -1
	case bn:
		return 1
	}
	return compareKeys([]*s4qlpb.Value{a}, []*s4qlpb.Value{b})
}

// compareKeys as SQLite orders the keys of a table, whose columns each hold values of one kind:
// integers and reals by their number, with -0.0 the same as 0.0, and text and blobs byte by byte, as
// the collation BINARY compares text.
func compareKeys(a, b []*s4qlpb.Value) int {
	for i := range a {
		var c int
		switch a[i].WhichKind() {
		case s4qlpb.Value_Integer_case:
			c = cmp.Compare(a[i].GetInteger(), b[i].GetInteger())
		case s4qlpb.Value_Real_case:
			c = cmp.Compare(a[i].GetReal(), b[i].GetReal())
		case s4qlpb.Value_Text_case:
			c = strings.Compare(a[i].GetText(), b[i].GetText())
		case s4qlpb.Value_Blob_case:
			c = bytes.Compare(a[i].GetBlob(), b[i].GetBlob())
		default:
			panic(fmt.Sprint("a key of kind ", a[i].WhichKind()))
		}
		if c != 0 {
			return c
		}
	}
	return 0
}

// keyText is the text of a primary key, by which the model finds its row: the same for -0.0 and 0.0,
// which are one key, although a column keeps the sign.
func keyText(key []*s4qlpb.Value) string {
	folded := slices.Clone(key)
	for i, v := range folded {
		if v.HasReal() && v.GetReal() == 0 {
			folded[i] = s4qlpb.Value_builder{Real: new(0.0)}.Build()
		}
	}
	return text(folded)
}

// mstate is a state of the database in the model: its tables, by their folded names.
type mstate struct {
	tables map[string]*mtable
}

// index of the state with the given name, compared as SQLite compares names: its table and its
// place among the indexes of its table, or nil.
func (s *mstate) index(name string) (*mtable, int) {
	for _, t := range s.tables {
		for i, ci := range t.indexes {
			if foldName(ci.GetIndex()) == foldName(name) {
				return t, i
			}
		}
	}
	return nil, 0
}

func newState() *mstate {
	return &mstate{tables: map[string]*mtable{}}
}

// foldName as SQLite compares names: the ASCII letters in lowercase.
func foldName(name string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + 32
		}
		return r
	}, name)
}

// clone the state. Rows are shared, because nothing changes a row.
func (s *mstate) clone() *mstate {
	c := newState()
	for name, t := range s.tables {
		rows := make(map[string][]*s4qlpb.Value, len(t.rows))
		for key, row := range t.rows {
			rows[key] = row
		}
		c.tables[name] = &mtable{create: t.create, rows: rows, indexes: slices.Clone(t.indexes)}
	}
	return c
}

// dump the state as [dump] dumps what a transaction reads.
func (s *mstate) dump() map[string][]string {
	state := map[string][]string{}
	for _, t := range s.tables {
		rows := []string{}
		for _, row := range t.sorted() {
			rows = append(rows, text(row))
		}
		state[describe(t.create)+describeIndexes(t.indexes)] = rows
	}
	return state
}

// text of the state, as [show] shows a dump.
func (s *mstate) text() string {
	return show(s.dump())
}

// mcommit is one commit object as the model reads it.
type mcommit struct {
	name   format.Name
	parent format.Name
	// lines of its changes and annotations, as [changes] gives them.
	lines []string
	// ids of the transactions that its annotations name.
	ids []uint64
}

// apply the changes of a commit object to the state, strictly: what the core never writes is an
// error. A commit object drops indexes before it changes a table, and only indexes that are there. It then
// changes the schema of tables, each change on a table that is there, to names that no table, index, or
// other column has, and it adds a column only where the rows have a
// value for it, and drops a column only that nothing holds, as [mtable.holds] says. Then come its rows: it lists a primary key of a table at most once, and deletes only rows that
// are there, of tables that it did not create, before it upserts
// any of their table. It leaves no two rows of a table with the same unique values, and no row without the
// row that its foreign key references, as [mstate.orphan] says. It creates indexes after everything else,
// on tables and columns that are there, under names that no table and no index has.
func (s *mstate) apply(name format.Name, data []byte) (*mcommit, error) {
	parent, lines, err := changes(name, data)
	if err != nil {
		return nil, err
	}
	c := &mcommit{name: name, parent: parent, lines: lines}

	type seen struct {
		created, upserted bool
		keys              map[string]bool
	}
	tables := map[*mtable]*seen{}
	of := func(t *mtable) *seen {
		if tables[t] == nil {
			tables[t] = &seen{keys: map[string]bool{}}
		}
		return tables[t]
	}
	// taken reports what has the name.
	taken := func(name string) string {
		if s.tables[foldName(name)] != nil {
			return "table"
		}
		if t, _ := s.index(name); t != nil {
			return "index"
		}
		return ""
	}
	// changedTable is whether the commit object has created, dropped, or altered a table or changed a row so
	// far, changedRow whether it has changed a row, and createdIndex whether it has created an index.
	var changedTable, changedRow, createdIndex bool

	r := format.NewCommitReader(strings.NewReader(string(data)), name)
	for {
		change, annotation, err := r.Next()
		if err != nil {
			// The end: changes read the whole commit object before.
			break
		}
		if annotation == nil && !change.HasCreateIndex() && createdIndex {
			return nil, errors.New("it changes something after it created an index")
		}
		if annotation == nil && !change.HasCreateIndex() && !change.HasDropIndex() {
			changedTable = true
			switch {
			case change.HasUpsertRows() || change.HasDeleteRows():
				changedRow = true
			case changedRow:
				return nil, errors.New("it changes a table after it changed a row")
			}
		}
		switch {
		case annotation == nil && change.HasDropIndex():
			index := change.GetDropIndex().GetIndex()
			if changedTable {
				return nil, fmt.Errorf("it drops the index %q after it changed a table", index)
			}
			t, i := s.index(index)
			if t == nil {
				return nil, fmt.Errorf("it drops the index %q, which is not there", index)
			}
			t.indexes = slices.Delete(t.indexes, i, i+1)

		case annotation == nil && change.HasCreateIndex():
			ci := change.GetCreateIndex()
			createdIndex = true
			t := s.tables[foldName(ci.GetTable())]
			if t == nil {
				return nil, fmt.Errorf("it creates the index %q on the table %q, which is not there", ci.GetIndex(), ci.GetTable())
			}
			if other, _ := s.index(ci.GetIndex()); other != nil || s.tables[foldName(ci.GetIndex())] != nil {
				return nil, fmt.Errorf("it creates the index %q, and a table or an index has the name", ci.GetIndex())
			}
			for _, c := range ci.GetColumns() {
				if int(c.GetColumn()) >= len(t.create.GetColumns()) {
					return nil, fmt.Errorf("it creates the index %q on column %v of the table %q", ci.GetIndex(), c.GetColumn(), ci.GetTable())
				}
			}
			t.indexes = append(t.indexes, ci)

		case annotation != nil:
			var id uint64
			if _, err := fmt.Sscanf(annotation.GetStatement().GetSql(), "transaction %d", &id); err == nil {
				c.ids = append(c.ids, id)
			}

		case change.HasDropTable():
			table := change.GetDropTable().GetTable()
			t := s.tables[foldName(table)]
			if t == nil {
				return nil, fmt.Errorf("it drops the table %q, which is not there", table)
			}
			delete(s.tables, foldName(table))

		case change.HasCreateTable():
			ct := change.GetCreateTable()
			if what := taken(ct.GetTable()); what != "" {
				return nil, fmt.Errorf("it creates the table %q, and a %v has the name", ct.GetTable(), what)
			}
			t := &mtable{create: ct, rows: map[string][]*s4qlpb.Value{}}
			of(t).created = true
			s.tables[foldName(ct.GetTable())] = t

		case change.HasAddColumn():
			ac := change.GetAddColumn()
			t := s.tables[foldName(ac.GetTable())]
			if t == nil {
				return nil, fmt.Errorf("it adds a column to the table %q, which is not there", ac.GetTable())
			}
			if t.has(ac.GetColumn().GetName()) {
				return nil, fmt.Errorf("it adds the column %q to the table %q, which has it", ac.GetColumn().GetName(), ac.GetTable())
			}
			if len(t.rows) > 0 && !filled(ac.GetColumn()) {
				return nil, fmt.Errorf("it adds the column %q to the table %q, whose rows have no value for it", ac.GetColumn().GetName(), ac.GetTable())
			}
			t.addColumn(ac.GetColumn(), ac.GetForeignKeys()...)

		case change.HasDropColumn():
			dc := change.GetDropColumn()
			t := s.tables[foldName(dc.GetTable())]
			if t == nil {
				return nil, fmt.Errorf("it drops a column of the table %q, which is not there", dc.GetTable())
			}
			if int(dc.GetColumn()) >= len(t.create.GetColumns()) || t.holds(dc.GetColumn()) {
				return nil, fmt.Errorf("it drops column %v of the table %q, which is not one that can go", dc.GetColumn(), dc.GetTable())
			}
			t.dropColumn(dc.GetColumn())

		case change.HasRenameColumn():
			rc := change.GetRenameColumn()
			t := s.tables[foldName(rc.GetTable())]
			if t == nil {
				return nil, fmt.Errorf("it renames a column of the table %q, which is not there", rc.GetTable())
			}
			if int(rc.GetColumn()) >= len(t.create.GetColumns()) {
				return nil, fmt.Errorf("it renames column %v of the table %q", rc.GetColumn(), rc.GetTable())
			}
			if other := t.position(rc.GetName()); other >= 0 && other != int(rc.GetColumn()) {
				return nil, fmt.Errorf("it renames column %v of the table %q to %q, which column %v has", rc.GetColumn(), rc.GetTable(), rc.GetName(), other)
			}
			s.renameColumn(t, int(rc.GetColumn()), rc.GetName())

		case change.HasRenameTable():
			rt := change.GetRenameTable()
			t := s.tables[foldName(rt.GetTable())]
			if t == nil {
				return nil, fmt.Errorf("it renames the table %q, which is not there", rt.GetTable())
			}
			if what := taken(rt.GetName()); what != "" {
				return nil, fmt.Errorf("it renames the table %q to %q, and a %v has the name", rt.GetTable(), rt.GetName(), what)
			}
			s.renameTable(t, rt.GetName())

		case change.HasUpsertRows():
			ur := change.GetUpsertRows()
			t := s.tables[foldName(ur.GetTable())]
			if t == nil {
				return nil, fmt.Errorf("it upserts rows of the table %q, which is not there", ur.GetTable())
			}
			if !slices.Equal(ur.GetColumns(), columnPositions(len(t.create.GetColumns()))) {
				return nil, fmt.Errorf("it upserts the columns %v of the table %q", ur.GetColumns(), ur.GetTable())
			}
			seen := of(t)
			seen.upserted = true
			for _, row := range ur.GetRows() {
				for i, v := range row.GetValues() {
					if err := fits(t.create.GetColumns()[i], v); err != nil {
						return nil, fmt.Errorf("it upserts into the table %q %v", ur.GetTable(), err)
					}
				}
				key := keyText(t.key(row.GetValues()))
				if seen.keys[key] {
					return nil, fmt.Errorf("it lists the key %v of the table %q twice", key, ur.GetTable())
				}
				seen.keys[key] = true
				t.rows[key] = row.GetValues()
			}

		case change.HasDeleteRows():
			dr := change.GetDeleteRows()
			t := s.tables[foldName(dr.GetTable())]
			if t == nil {
				return nil, fmt.Errorf("it deletes rows of the table %q, which is not there", dr.GetTable())
			}
			seen := of(t)
			if seen.created {
				return nil, fmt.Errorf("it deletes rows of the table %q, which it created", dr.GetTable())
			}
			if seen.upserted {
				return nil, fmt.Errorf("it deletes rows of the table %q after it upserted some", dr.GetTable())
			}
			for _, pk := range dr.GetPrimaryKeys() {
				key := keyText(pk.GetValues())
				if seen.keys[key] {
					return nil, fmt.Errorf("it lists the key %v of the table %q twice", key, dr.GetTable())
				}
				seen.keys[key] = true
				if t.rows[key] == nil {
					return nil, fmt.Errorf("it deletes the row %v of the table %q, which is not there", key, dr.GetTable())
				}
				delete(t.rows, key)
			}
		}
	}
	for _, t := range s.tables {
		for _, set := range t.uniques() {
			if key := t.duplicate(set, nil); key != "" {
				return nil, fmt.Errorf("it leaves rows of the table %q with the same values in the columns %v, one of them at %v", t.create.GetTable(), set, key)
			}
		}
	}
	if orphan := s.orphan(); orphan != "" {
		return nil, errors.New("it leaves " + orphan)
	}
	return c, nil
}

// orphan describes a row of the state whose foreign key, all of whose values are other than NULL, references
// a row that is not there, or a key that references a table or a column that is not there or is of another
// type. It gives "" if there is none.
func (s *mstate) orphan() string {
	for _, child := range s.tables {
		for _, k := range child.create.GetForeignKeys() {
			parent := s.tables[foldName(k.GetParent())]
			if parent == nil {
				return fmt.Sprintf("the table %q with a key to the table %q, which is not there", child.create.GetTable(), k.GetParent())
			}
			positions := make([]int, len(k.GetParentColumns()))
			for i, name := range k.GetParentColumns() {
				positions[i] = slices.IndexFunc(parent.create.GetColumns(), func(c *s4qlpb.Column) bool { return foldName(c.GetName()) == foldName(name) })
				if positions[i] < 0 {
					return fmt.Sprintf("the table %q with a key to the column %q of the table %q, which is not there", child.create.GetTable(), name, k.GetParent())
				}
			}
			there := map[string]bool{}
			for _, row := range parent.rows {
				values := make([]*s4qlpb.Value, len(positions))
				for i, position := range positions {
					values[i] = row[position]
				}
				there[text(values)] = true
			}
			for key, row := range child.rows {
				values := make([]*s4qlpb.Value, len(positions))
				for i, position := range k.GetColumns() {
					values[i] = row[position]
				}
				if !slices.ContainsFunc(values, isNull) && !there[text(values)] {
					return fmt.Sprintf("the row %v of the table %q, which references the row %v of the table %q, which is not there", key, child.create.GetTable(), text(values), k.GetParent())
				}
			}
		}
	}
	return ""
}

// uniques are the sets of columns, beside the primary key, whose values no two rows of the table share.
func (t *mtable) uniques() [][]uint32 {
	var sets [][]uint32
	for _, u := range t.create.GetUnique() {
		sets = append(sets, u.GetColumns())
	}
	for _, ci := range t.indexes {
		if !ci.GetUnique() {
			continue
		}
		var set []uint32
		for _, c := range ci.GetColumns() {
			set = append(set, c.GetColumn())
		}
		sets = append(sets, set)
	}
	return sets
}

// duplicate gives the primary key of a row of the table that has the values of another row in the
// columns of set, or those of row if it is not nil, unless it has the primary key of row. It gives ""
// if there is none. A NULL is the same as no value.
func (t *mtable) duplicate(set []uint32, row []*s4qlpb.Value) string {
	of := func(row []*s4qlpb.Value) string {
		values := make([]*s4qlpb.Value, len(set))
		for i, position := range set {
			if values[i] = row[position]; isNull(values[i]) {
				return ""
			}
		}
		return text(values)
	}
	if row != nil {
		want := of(row)
		for key, other := range t.rows {
			if want != "" && of(other) == want && key != text(t.key(row)) {
				return key
			}
		}
		return ""
	}
	seen := map[string]bool{}
	for key, other := range t.rows {
		values := of(other)
		if values != "" && seen[values] {
			return key
		}
		seen[values] = true
	}
	return ""
}

// fits reports why the value v does not fit the column c, or nil if it does: a value of the kind of
// the column's type, or NULL if the column takes NULL.
func fits(c *s4qlpb.Column, v *s4qlpb.Value) error {
	switch {
	case v.WhichKind() == s4qlpb.Value_Null_case && c.GetNullable():
		return nil
	case v.WhichKind() == s4qlpb.Value_Null_case:
		return fmt.Errorf("NULL in the column %q, which does not take NULL", c.GetName())
	// The edges of a type are values of its kind.
	case len(edges[c.GetType()]) == 0 || v.WhichKind() != edges[c.GetType()][0].WhichKind():
		return fmt.Errorf("a value of kind %v in the column %q of type %v", v.WhichKind(), c.GetName(), c.GetType())
	}
	return nil
}

func columnPositions(n int) []uint32 {
	positions := make([]uint32, n)
	for i := range positions {
		positions[i] = uint32(i)
	}
	return positions
}

// mtx is a write transaction in the model: the state as the transaction sees it, and what it has
// done to each table, from which the model says what its commit object must hold. It is the
// model's own account of the net effect, kept in maps.
type mtx struct {
	// before is the state when the transaction began, and now the state as it sees it.
	before, now *mstate
	// order of what it has done to each table, by first change, and places the places in order of the tables
	// that are there, by their folded names.
	order  []*mchanged
	places map[string]int
	// schema holds the changes of the schema of the tables, in their order.
	schema []mschema
	// droppedIndexes are the names of the indexes that were there when the transaction began and
	// that it dropped by their names, in that order, and createdIndexes the folded names of the
	// indexes that it created and that are there, in the order in which it created them.
	droppedIndexes, createdIndexes []string
}

// mschema is a change of the schema of the table at a place in the order of a transaction, as a line of
// [changes], with the folded name that it gives the table, or "", and those of the tables that it
// references.
type mschema struct {
	table      int
	line       string
	name       string
	references []string
}

type mchanged struct {
	place int
	// was is the folded name that the table had when the transaction began, and now the one that it has, or
	// "" once it is dropped.
	was, now string
	// created is whether the transaction created the table.
	created bool
	// touched are the keys of the rows that the transaction upserted or deleted in a table that was
	// there when it began.
	touched map[string][]*s4qlpb.Value
}

func newTx(before *mstate) *mtx {
	return &mtx{before: before, now: before.clone(), places: map[string]int{}}
}

// clone the transaction, as a savepoint keeps it. The state before is shared, because nothing
// changes it.
func (m *mtx) clone() *mtx {
	c := &mtx{before: m.before, now: m.now.clone(), places: maps.Clone(m.places), schema: slices.Clone(m.schema),
		droppedIndexes: slices.Clone(m.droppedIndexes), createdIndexes: slices.Clone(m.createdIndexes)}
	for _, ch := range m.order {
		clone := *ch
		clone.touched = maps.Clone(ch.touched)
		c.order = append(c.order, &clone)
	}
	return c
}

// changed is what the transaction has done to the table of the name, or nil.
func (m *mtx) changed(name string) *mchanged {
	place, ok := m.places[foldName(name)]
	if !ok {
		return nil
	}
	return m.order[place]
}

func (m *mtx) change(name string) *mchanged {
	folded := foldName(name)
	place, ok := m.places[folded]
	if !ok {
		place = len(m.order)
		m.places[folded] = place
		m.order = append(m.order, &mchanged{place: place, was: folded, now: folded, touched: map[string][]*s4qlpb.Value{}})
	}
	return m.order[place]
}

// changeSchema of the table of c, as the line says.
func (m *mtx) changeSchema(c *mchanged, line ...any) {
	m.schema = append(m.schema, mschema{table: c.place, line: fmt.Sprint(line...)})
}

// named adds the name and the foreign keys to the last change of the schema.
func (m *mtx) named(name string, keys []*s4qlpb.ForeignKey) {
	last := &m.schema[len(m.schema)-1]
	last.name = foldName(name)
	for _, k := range keys {
		last.references = append(last.references, foldName(k.GetParent()))
	}
}

// prune takes out the changes of the created and dropped tables, but for those with a name that a change
// which stays references: it takes them all out first, and then puts them back until nothing is missing.
func (m *mtx) prune() {
	out := map[int]bool{}
	for _, c := range m.order {
		out[c.place] = c.created && c.now == ""
	}
	for again := true; again; {
		again = false
		for _, child := range m.schema {
			for _, parent := range m.schema {
				if !out[child.table] && out[parent.table] && slices.Contains(child.references, parent.name) {
					out[parent.table], again = false, true
				}
			}
		}
	}
	m.schema = slices.DeleteFunc(slices.Clone(m.schema), func(s mschema) bool { return out[s.table] })
}

// taken is the error of creating a table or an index with the given name, which a table and an
// index share: one that says that a table has it, or that an index has it, or nil.
func (m *mtx) taken(name string) error {
	if m.now.tables[foldName(name)] != nil {
		return core.ErrTableExists
	}
	if t, _ := m.now.index(name); t != nil {
		return core.ErrIndexExists
	}
	return nil
}

// createIndex on a table that is there, and return nil, or the error of [mtx.taken] if a table or
// an index has its name.
func (m *mtx) createIndex(ci *s4qlpb.CreateIndex) error {
	if err := m.taken(ci.GetIndex()); err != nil {
		return err
	}
	t := m.now.tables[foldName(ci.GetTable())]
	t.indexes = append(t.indexes, ci)
	m.createdIndexes = append(m.createdIndexes, foldName(ci.GetIndex()))
	return nil
}

// dropIndex with the given name, and report whether there was one.
func (m *mtx) dropIndex(name string) bool {
	t, i := m.now.index(name)
	if t == nil {
		return false
	}
	if at := slices.Index(m.createdIndexes, foldName(name)); at >= 0 {
		m.createdIndexes = slices.Delete(m.createdIndexes, at, at+1)
	} else {
		m.droppedIndexes = append(m.droppedIndexes, t.indexes[i].GetIndex())
	}
	t.indexes = slices.Delete(t.indexes, i, i+1)
	return true
}

// create the table, and report whether no table and no index had the name.
func (m *mtx) create(ct *s4qlpb.CreateTable) bool {
	if m.taken(ct.GetTable()) != nil {
		return false
	}
	m.now.tables[foldName(ct.GetTable())] = &mtable{create: ct, rows: map[string][]*s4qlpb.Value{}}
	c := m.change(ct.GetTable())
	c.created = true
	m.changeSchema(c, "create ", describe(ct))
	m.named(ct.GetTable(), ct.GetForeignKeys())
	return true
}

// drop the table, and report whether there was one.
func (m *mtx) drop(name string) bool {
	t := m.now.tables[foldName(name)]
	if t == nil {
		return false
	}
	c := m.change(name)
	m.changeSchema(c, "drop ", t.create.GetTable())
	c.now = ""
	m.prune()
	delete(m.places, foldName(name))
	// The indexes of the table go with it.
	for _, ci := range t.indexes {
		m.createdIndexes = slices.DeleteFunc(m.createdIndexes, func(folded string) bool { return folded == foldName(ci.GetIndex()) })
	}
	delete(m.now.tables, foldName(name))
	return true
}

// addColumn c to the table, and return nil, or the error of a table that is not there, of a column
// that it has, or of one that its rows, or the rows that the transaction deleted, have no value for.
func (m *mtx) addColumn(name string, c *s4qlpb.Column, keys ...*s4qlpb.ForeignKey) error {
	t := m.now.tables[foldName(name)]
	switch {
	case t == nil:
		return core.ErrNoTable
	case t.has(c.GetName()):
		return core.ErrColumnExists
	case !filled(c) && len(t.rows) > 0:
		return core.ErrTableHasRows
	}
	if ch := m.changed(name); !filled(c) && ch != nil && !ch.created && len(m.before.tables[ch.was].rows) > 0 {
		return core.ErrTableEmptied
	}
	t.addColumn(c, keys...)
	m.changeSchema(m.change(name), "add ", t.create.GetTable(), " ", describeColumn(c), describeKeys(keys))
	m.named("", keys)
	return nil
}

// dropColumn at position from the table, which it is in, and return nil, or the error of one that something
// holds.
func (m *mtx) dropColumn(name string, position uint32) error {
	t := m.now.tables[foldName(name)]
	if t.holds(position) {
		return core.ErrColumnHeld
	}
	t.dropColumn(position)
	m.changeSchema(m.change(name), "drop column ", position, " of ", t.create.GetTable())
	return nil
}

// renameColumn from the one name to the other, and return nil, or the error of a table that is not there
// or of a name that another column has. The table has the column.
func (m *mtx) renameColumn(table, from, to string) error {
	t := m.now.tables[foldName(table)]
	if t == nil {
		return core.ErrNoTable
	}
	position := t.position(from)
	if at := t.position(to); at >= 0 && at != position {
		return core.ErrColumnExists
	}
	if t.create.GetColumns()[position].GetName() == to {
		return nil
	}
	m.now.renameColumn(t, position, to)
	m.changeSchema(m.change(table), "rename ", t.create.GetTable(), " column ", position, " to ", to)
	return nil
}

// renameTable from the one name to the other, and return nil, or the error of a table that is not there
// or of a name that is taken.
func (m *mtx) renameTable(from, to string) error {
	t := m.now.tables[foldName(from)]
	if t == nil {
		return core.ErrNoTable
	}
	if err := m.taken(to); err != nil {
		return err
	}
	c := m.change(from)
	m.changeSchema(c, "rename ", t.create.GetTable(), " to ", to)
	m.named(to, nil)
	m.now.renameTable(t, to)
	delete(m.places, c.now)
	c.now = foldName(to)
	m.places[c.now] = c.place
	return nil
}

// insert the row unless its key is taken, as for Conflict{Any: true} on a table
// with no other unique constraint. A skipped row leaves no mark in the log.
func (m *mtx) insert(name string, row []*s4qlpb.Value) bool {
	t := m.now.tables[foldName(name)]
	if t.rows[keyText(t.key(row))] != nil {
		return false
	}
	return m.upsert(name, row)
}

// upsert the row, and report whether the table is there.
func (m *mtx) upsert(name string, row []*s4qlpb.Value) bool {
	t := m.now.tables[foldName(name)]
	if t == nil {
		return false
	}
	key := t.key(row)
	m.touch(name, key)
	t.rows[keyText(key)] = row
	return true
}

// touch the row of the key: a table that existed when the transaction began keeps the key, with 0.0 for
// -0.0, which is how a delete in the commit object names the row.
func (m *mtx) touch(name string, key []*s4qlpb.Value) {
	if c := m.change(name); !c.created {
		key = slices.Clone(key)
		for i, v := range key {
			if v.HasReal() && v.GetReal() == 0 {
				key[i] = row(0.0)[0]
			}
		}
		c.touched[keyText(key)] = key
	}
}

// remove the row with the key, and report whether the table is there and whether the row was.
func (m *mtx) remove(name string, key []*s4qlpb.Value) (table, found bool) {
	t := m.now.tables[foldName(name)]
	if t == nil {
		return false, false
	}
	m.touch(name, key)
	found = t.rows[keyText(key)] != nil
	delete(t.rows, keyText(key))
	return true, found
}

// effect is what the transaction did, as the lines of [changes] for its commit object
// without the annotations.
func (m *mtx) effect() []string {
	var lines []string
	for _, name := range m.droppedIndexes {
		lines = append(lines, "drop index "+name)
	}
	for _, change := range m.schema {
		lines = append(lines, change.line)
	}
	for _, c := range m.order {
		if c.now == "" {
			continue
		}
		t := m.now.tables[c.now]
		columns := columnPositions(len(t.create.GetColumns()))
		if c.created {
			for _, row := range t.sorted() {
				lines = append(lines, fmt.Sprint("upsert ", t.create.GetTable(), " ", columns, " ", text(row)))
			}
			continue
		}
		keys := make([][]*s4qlpb.Value, 0, len(c.touched))
		for _, key := range c.touched {
			keys = append(keys, key)
		}
		slices.SortFunc(keys, compareKeys)
		was := m.before.tables[c.was]
		for _, key := range keys {
			if t.rows[keyText(key)] == nil && was != nil && was.rows[keyText(key)] != nil {
				lines = append(lines, fmt.Sprint("delete ", t.create.GetTable(), " ", text(key)))
			}
		}
		for _, key := range keys {
			if row := t.rows[keyText(key)]; row != nil {
				lines = append(lines, fmt.Sprint("upsert ", t.create.GetTable(), " ", columns, " ", text(row)))
			}
		}
	}
	for _, folded := range m.createdIndexes {
		t, i := m.now.index(folded)
		lines = append(lines, "create index "+describeIndex(t.indexes[i]))
	}
	return lines
}

// model of the log of one database in a simulated store, read through the store's direct view.
type model struct {
	store  *simstore.Store
	prefix string

	mu sync.Mutex
	// chain of the commit objects of the log, oldest first, and the state after each. The state at
	// index 0 is the one of the empty log, so the commit object at chain[i] gives states[i+1].
	chain  []*mcommit
	states []*mstate
	// index in states of the state after each commit object, by its name. The empty log is at 0.
	index map[format.Name]int
	// commit object of each transaction, by the ID in its annotation.
	byID map[uint64]int
	// broken is the first thing that is wrong with the log, after which the model reads no further.
	broken error
}

func newModel(store *simstore.Store, prefix string) *model {
	return &model{
		store:  store,
		prefix: prefix,
		states: []*mstate{newState()},
		index:  map[format.Name]int{format.EmptyLog: 0},
		byID:   map[uint64]int{},
	}
}

// sync the model with the log as the store has it now. It fails if the log is not one that the
// rules allow: the head of the manifest is not a commit object on top of the log so far, or a
// commit object is not a net effect.
func (m *model) sync() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.syncLocked()
}

func (m *model) syncLocked() error {
	if m.broken != nil {
		return m.broken
	}
	data, _, ok := m.store.Object(m.prefix + "/manifest.json")
	if !ok {
		return nil
	}
	man, err := format.ParseManifest(data)
	if err != nil {
		m.broken = fmt.Errorf("the manifest: %w", err)
		return m.broken
	}
	if err := m.extend(man.Head); err != nil {
		m.broken = err
	}
	return m.broken
}

// extend the chain up to the commit object head, which must lead back to the newest one that the
// model has.
func (m *model) extend(head format.Name) error {
	if _, ok := m.index[head]; ok {
		if m.index[head] != len(m.states)-1 {
			return fmt.Errorf("the head of the log went back to commit %v, from commit %v", m.index[head], len(m.states)-1)
		}
		return nil
	}
	last := format.EmptyLog
	if len(m.chain) > 0 {
		last = m.chain[len(m.chain)-1].name
	}
	// The commit objects between the newest one that the model has and the head, newest first.
	type object struct {
		name format.Name
		data []byte
	}
	var missing []object
	for name := head; name != last; {
		if name == format.EmptyLog {
			return fmt.Errorf("the log that ends at %v does not hold its commit %v, %v", head, len(m.chain), last)
		}
		data, _, ok := m.store.Object(commitKey(m.prefix, name))
		if !ok {
			return fmt.Errorf("the log names the commit object %v, which the store does not have", name)
		}
		parent, _, err := changes(name, data)
		if err != nil {
			return fmt.Errorf("the commit object %v: %w", name, err)
		}
		missing = append(missing, object{name, data})
		name = parent
	}
	for _, o := range slices.Backward(missing) {
		state := m.states[len(m.states)-1].clone()
		c, err := state.apply(o.name, o.data)
		if err != nil {
			return fmt.Errorf("commit %v, %v, is no net effect: %w", len(m.states), o.name, err)
		}
		m.chain = append(m.chain, c)
		m.states = append(m.states, state)
		m.index[o.name] = len(m.states) - 1
		for _, id := range c.ids {
			if at, ok := m.byID[id]; ok {
				return fmt.Errorf("the log holds the transaction %v twice, as commit %v and as commit %v", id, at, len(m.states)-1)
			}
			m.byID[id] = len(m.states) - 1
		}
	}
	return nil
}

// at returns the number of the commit with the given name in the log, from 1, or 0 for the empty
// log, and the state after it. It reports false if the log does not hold it.
func (m *model) at(name format.Name) (int, *mstate, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	_ = m.syncLocked()
	i, ok := m.index[name]
	if !ok {
		return 0, nil, false
	}
	return i, m.states[i], true
}

// of returns the number of the commit of the transaction with the given ID, and its commit object,
// or false if the log does not hold it.
func (m *model) of(id uint64) (int, *mcommit, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	_ = m.syncLocked()
	i, ok := m.byID[id]
	if !ok {
		return 0, nil, false
	}
	return i, m.chain[i-1], true
}

// head is the number of the newest commit of the log.
func (m *model) head() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	_ = m.syncLocked()
	return len(m.states) - 1
}

// commits are the names of the commit objects of the log, oldest first.
func (m *model) commits() []format.Name {
	m.mu.Lock()
	defer m.mu.Unlock()
	_ = m.syncLocked()
	var names []format.Name
	for _, c := range m.chain {
		names = append(names, c.name)
	}
	return names
}

// commitKey of the commit object with the given name in the database under the prefix: in a
// folder named by the first two hexadecimal digits of the name, under the whole name.
func commitKey(prefix string, name format.Name) string {
	s := name.String()
	return prefix + "/commits/" + s[:2] + "/" + s
}

// cacheDump reads the cache at path with a connection of its own and SQL of its own: its recorded
// position, and its tables, with their indexes, and rows as [dump] gives them. It fails if SQLite's
// integrity check finds a fault in the cache, such as an index that does not hold what its table
// holds.
func cacheDump(path string) (position format.Name, state map[string][]string, err error) {
	c, err := sqlite.Open(path)
	if err != nil {
		return format.Name{}, nil, err
	}
	defer func() { err = errors.Join(err, c.Close()) }()

	query := func(sql string, row func(s *sqlite.Stmt)) error {
		s, err := c.Prepare(sql)
		if err != nil {
			return err
		}
		for {
			ok, err := s.Step()
			if err != nil {
				_ = s.Finalize()
				return err
			}
			if !ok {
				return s.Finalize()
			}
			row(s)
		}
	}
	quoted := func(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }
	literal := func(name string) string { return `'` + strings.ReplaceAll(name, `'`, `''`) + `'` }

	var head string
	if err := query("select head from s4ql_cache", func(s *sqlite.Stmt) { head = s.ColumnText(0) }); err != nil {
		return format.Name{}, nil, err
	}
	if position, err = format.ParseName(head); err != nil {
		return format.Name{}, nil, err
	}

	var faults []string
	if err := query("pragma integrity_check", func(s *sqlite.Stmt) {
		if fault := s.ColumnText(0); fault != "ok" {
			faults = append(faults, fault)
		}
	}); err != nil {
		return format.Name{}, nil, err
	}
	if len(faults) > 0 {
		return format.Name{}, nil, fmt.Errorf("the integrity check of the cache at %v: %v", path, strings.Join(faults, "; "))
	}

	var names []string
	if err := query("select name from sqlite_schema where type = 'table'", func(s *sqlite.Stmt) { names = append(names, s.ColumnText(0)) }); err != nil {
		return format.Name{}, nil, err
	}
	state = map[string][]string{}
	for _, name := range names {
		if strings.HasPrefix(name, "s4ql_") {
			continue
		}
		ct := s4qlpb.CreateTable_builder{Table: new(name)}
		keyed := map[int64]uint32{}
		// A column outside the primary key that takes NULL is declared without "not null". A default is
		// what SQLite reads its literal as, which is the value that it would store for it.
		if err := query(`select name, type, pk, pk = 0 and not "notnull", dflt_value from pragma_table_info(`+literal(name)+") order by cid", func(s *sqlite.Stmt) {
			if pk := s.ColumnInt64(2); pk > 0 {
				keyed[pk] = uint32(len(ct.Columns))
			}
			// SQLite reports the type of a column of a strict table in capitals.
			typ := s4qlpb.Type_TYPE_UNSPECIFIED
			for t, n := range typeNames {
				if strings.ToUpper(n) == s.ColumnText(1) {
					typ = t
				}
			}
			if typ == s4qlpb.Type_TYPE_UNSPECIFIED {
				err = fmt.Errorf("the column %v of the table %v has the type %v", s.ColumnText(0), name, s.ColumnText(1))
			}
			column := s4qlpb.Column_builder{Name: new(s.ColumnText(0)), Type: new(typ)}
			if s.ColumnInt64(3) == 1 {
				column.Nullable = new(true)
			}
			if s.ColumnType(4) != sqlite.TypeNull {
				// A default that is an operation or a call is declared as a call that SQLite cannot compute and the
				// bytes of the tree as a blob literal, which SQLite reads here without the call, and
				// which are read as the Protocol Buffers message that they are. No other default holds a
				// call, so for any other text the prefix is not there to trim.
				dflt := s.ColumnText(4)
				blob := strings.TrimPrefix(dflt, "abs(-9223372036854775808) || ")
				if qerr := query("select "+blob, func(s *sqlite.Stmt) {
					if blob == dflt {
						column.Default = s4qlpb.Expression_builder{Literal: columnValue(s, 0)}.Build()
						return
					}
					e := &s4qlpb.Expression{}
					if uerr := proto.Unmarshal(columnValue(s, 0).GetBlob(), e); uerr != nil || e.WhichKind() == s4qlpb.Expression_Literal_case || s.ColumnType(0) != sqlite.TypeBlob {
						err = fmt.Errorf("the default %v of the column %v of the table %v is no tree: %v", dflt, *column.Name, name, uerr)
					}
					column.Default = e
				}); qerr != nil {
					err = fmt.Errorf("the default %v of the column %v of the table %v: %w", dflt, s.ColumnText(0), name, qerr)
				}
			}
			ct.Columns = append(ct.Columns, column.Build())
		}); err != nil {
			return format.Name{}, nil, err
		}
		var order []string
		for i := range len(keyed) {
			ct.PrimaryKey = append(ct.PrimaryKey, keyed[int64(i+1)])
			order = append(order, quoted(ct.Columns[keyed[int64(i+1)]].GetName()))
		}
		// SQLite lists the keys from the last declared to the first, which has the number 0 in the table of
		// the actions.
		references := 0
		if err := query("select count(*) from pragma_foreign_key_list("+literal(name)+")", func(s *sqlite.Stmt) { references = int(s.ColumnInt64(0)) }); err != nil {
			return format.Name{}, nil, err
		}
		// A cache of an earlier layout has no table of the actions, and no keys.
		actions := `(select on_delete from s4ql_foreign_keys where lower(child) = lower(` + literal(name) + `) and id = (select max(id) from pragma_foreign_key_list(` + literal(name) + `)) - f.id)`
		if references == 0 {
			actions = "null"
		}
		if err := query(`select f."table", f."to", f.seq, `+actions+`, `+strings.Replace(actions, "on_delete", "table_constraint", 1)+`, `+strings.Replace(actions, "on_delete", "on_update", 1)+`,
				(select cid from pragma_table_info(`+literal(name)+`) where name = f."from") from pragma_foreign_key_list(`+literal(name)+") as f order by f.id desc, f.seq", func(s *sqlite.Stmt) {
			if s.ColumnInt64(2) == 0 {
				actions := map[string]s4qlpb.DeleteAction{"no action": s4qlpb.DeleteAction_DELETE_ACTION_NO_ACTION, "cascade": s4qlpb.DeleteAction_DELETE_ACTION_CASCADE, "set null": s4qlpb.DeleteAction_DELETE_ACTION_SET_NULL}
				ct.ForeignKeys = append(ct.ForeignKeys, s4qlpb.ForeignKey_builder{Parent: new(s.ColumnText(0)), OnDelete: new(actions[s.ColumnText(3)])}.Build())
				if s.ColumnInt64(4) != 0 {
					ct.ForeignKeys[len(ct.ForeignKeys)-1].SetTableConstraint(true)
				}
				if s.ColumnText(5) == "cascade" {
					ct.ForeignKeys[len(ct.ForeignKeys)-1].SetOnUpdate(s4qlpb.UpdateAction_UPDATE_ACTION_CASCADE)
				}
			}
			k := ct.ForeignKeys[len(ct.ForeignKeys)-1]
			k.SetParentColumns(append(k.GetParentColumns(), s.ColumnText(1)))
			k.SetColumns(append(k.GetColumns(), uint32(s.ColumnInt64(6))))
		}); err != nil {
			return format.Name{}, nil, err
		}
		rows := []string{}
		if err := query("select * from "+quoted(name)+" order by "+strings.Join(order, ", "), func(s *sqlite.Stmt) {
			values := make([]*s4qlpb.Value, s.ColumnCount())
			for i := range values {
				values[i] = columnValue(s, i)
			}
			rows = append(rows, text(values))
		}); err != nil {
			return format.Name{}, nil, err
		}

		// A connection reads the schema in the order of its rows and puts each index before those that
		// it read earlier, so SQLite lists the indexes of a table from the newest to the oldest. This
		// is another way to their order than the rowids that the core reads.
		var indexNames []string
		unique, origins := map[string]bool{}, map[string]string{}
		if err := query("select name, \"unique\", origin from pragma_index_list("+literal(name)+")", func(s *sqlite.Stmt) {
			indexNames = append(indexNames, s.ColumnText(0))
			unique[s.ColumnText(0)] = s.ColumnInt64(1) != 0
			origins[s.ColumnText(0)] = s.ColumnText(2)
		}); err != nil {
			return format.Name{}, nil, err
		}
		slices.Reverse(indexNames)
		var indexes []*s4qlpb.CreateIndex
		for _, index := range indexNames {
			if origins[index] == "pk" {
				if len(ct.Unique) > 0 {
					ct.UniqueBeforePrimaryKey = new(uint32(len(ct.Unique)))
				}
				continue
			}
			ci := s4qlpb.CreateIndex_builder{Index: new(index), Table: new(name)}
			if err := query(`select cid, "desc" from pragma_index_xinfo(`+literal(index)+`) where key order by seqno`, func(s *sqlite.Stmt) {
				column := s4qlpb.IndexColumn_builder{Column: new(uint32(s.ColumnInt64(0)))}
				if s.ColumnInt64(1) != 0 {
					column.Descending = new(true)
				}
				ci.Columns = append(ci.Columns, column.Build())
			}); err != nil {
				return format.Name{}, nil, err
			}
			if origins[index] == "u" {
				var u s4qlpb.UniqueConstraint_builder
				for _, c := range ci.Columns {
					u.Columns = append(u.Columns, c.GetColumn())
				}
				ct.Unique = append(ct.Unique, u.Build())
				continue
			}
			if unique[index] {
				ci.Unique = new(true)
			}
			indexes = append(indexes, ci.Build())
		}
		state[describe(ct.Build())+describeIndexes(indexes)] = rows
	}
	return position, state, err
}

// types of a column, in the order of their values in the commit object.
var types = []s4qlpb.Type{s4qlpb.Type_TYPE_INT, s4qlpb.Type_TYPE_INTEGER, s4qlpb.Type_TYPE_REAL, s4qlpb.Type_TYPE_TEXT, s4qlpb.Type_TYPE_BLOB}

// edges are values of each type of column, in no order, that exercise the edges of SQLite's order
// and of the encodings: integers at the limits of 64 bits; reals that are negative, tiny, huge,
// below the smallest normal number, 0.0, and -0.0, which is the same key as 0.0; the empty text,
// text with multi-byte characters, text that differs from other text only in a later byte, and text
// that is a prefix of other text; and the empty blob, blobs with zero bytes, and blobs that are a
// prefix of other blobs.
var edges = map[s4qlpb.Type][]*s4qlpb.Value{
	s4qlpb.Type_TYPE_INT:     row(math.MinInt64, math.MinInt64+1, -1, 0, 1, 1<<53+1, math.MaxInt64-1, math.MaxInt64),
	s4qlpb.Type_TYPE_INTEGER: row(math.MaxInt64, -(1 << 31), 1<<31, 0, math.MinInt64, 255, 256),
	s4qlpb.Type_TYPE_REAL: row(-math.MaxFloat64, -1e300, -1.5, -math.SmallestNonzeroFloat64, 0.0, math.Copysign(0, -1),
		math.SmallestNonzeroFloat64, 2.2250738585072009e-308, 0.1, 1.0, 1.5, 1<<53+2.0, 1e300, math.MaxFloat64),
	s4qlpb.Type_TYPE_TEXT: row("", "a", "aa", "ab", "A", "Z", "~", "a\x01", "a\x7f", "é", "è", "é", "aé", "aè", "日本", "日本語",
		"🥪", "\U0010ffff", "ÿ", strings.Repeat("x", 300), strings.Repeat("x", 300)+"y"),
	s4qlpb.Type_TYPE_BLOB: row([]byte{}, []byte{0}, []byte{0, 0}, []byte{0, 1}, []byte{1}, []byte{0xff}, []byte{0xff, 0},
		[]byte("ab"), []byte("abc"), []byte("abd"), []byte{'a', 0, 'b'}, []byte{'a', 0, 'c'}),
}

// columnValue i of the current row of s.
func columnValue(s *sqlite.Stmt, i int) *s4qlpb.Value {
	switch s.ColumnType(i) {
	case sqlite.TypeInteger:
		return s4qlpb.Value_builder{Integer: new(s.ColumnInt64(i))}.Build()
	case sqlite.TypeFloat:
		return s4qlpb.Value_builder{Real: new(s.ColumnDouble(i))}.Build()
	case sqlite.TypeText:
		return s4qlpb.Value_builder{Text: new(s.ColumnText(i))}.Build()
	case sqlite.TypeBlob:
		return s4qlpb.Value_builder{Blob: s.ColumnBlob(i)}.Build()
	default:
		return s4qlpb.Value_builder{Null: &s4qlpb.Null{}}.Build()
	}
}

// bindValue v to the parameter i of s, as it is.
func bindValue(s *sqlite.Stmt, i int, v *s4qlpb.Value) error {
	switch v.WhichKind() {
	case s4qlpb.Value_Integer_case:
		return s.BindInt64(i, v.GetInteger())
	case s4qlpb.Value_Real_case:
		return s.BindDouble(i, v.GetReal())
	case s4qlpb.Value_Text_case:
		return s.BindText(i, v.GetText())
	case s4qlpb.Value_Blob_case:
		return s.BindBlob(i, v.GetBlob())
	default:
		return s.BindNull(i)
	}
}
