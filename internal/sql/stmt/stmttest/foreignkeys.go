package stmttest

import (
	"fmt"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// foreignSequence draws the calls of [Profile.ForeignKeys]: statements on three tables whose foreign keys
// reference each other, themselves, and now and then in a circle, by one column and by several, to the
// primary key and to other unique columns, with each action of ON DELETE. The columns hold few values and some
// NULLs, so that many writes find the row that they reference, and many do not. The setup comes again now and
// then, since a transaction can roll back any part of it, and a table can be dropped.
type foreignSequence struct {
	tables [3]*foreignTable
	setup  []string
	// queue holds the calls that come next.
	queue []Call
}

// foreignTable is a table of a [foreignSequence]: the integers k, a, b, d, and n, the text c, and now and then
// the integer l, which is then in the key after k. The column n is in no key.
type foreignTable struct {
	name    string
	columns []string
	key     []string
	// sets are the unique sets of columns beside the key, each of which a foreign key references, and
	// indexed those of them that are a unique index, by its name.
	sets    [][]string
	indexed map[string][]string
	keys    []foreignKey
	notNull []string
}

// foreignKey of a [foreignTable], to the columns to of the parent.
type foreignKey struct {
	columns []string
	parent  *foreignTable
	to      []string
	action  stmt.DeleteAction
	// added is set for the key of a column that an ALTER TABLE adds.
	added bool
}

func (t *foreignTable) isText(name string) bool { return name == "c" }

// nulls reports whether the action of a key of the table sets the column of the name to NULL.
func (t *foreignTable) nulls(name string) bool {
	return slices.ContainsFunc(t.keys, func(k foreignKey) bool {
		return k.action == stmt.SetNull && slices.Contains(k.columns, name)
	})
}

// childKey is a foreign key with the table that has it.
type childKey struct {
	child *foreignTable
	foreignKey
}

// keysTo the table, of every table.
func (s *foreignSequence) keysTo(t *foreignTable) []childKey {
	var keys []childKey
	for _, child := range s.tables {
		if child == nil {
			continue
		}
		for _, k := range child.keys {
			if k.parent == t {
				keys = append(keys, childKey{child, k})
			}
		}
	}
	return keys
}

// foreignRows is the number of rows that the setup inserts into each table.
const foreignRows = 6

// newForeignSequence draws the tables, their keys, and their rows.
func newForeignSequence(r Rand) *foreignSequence {
	s := &foreignSequence{}
	for i, name := range []string{"firms", "units", "staff"} {
		t := &foreignTable{name: name, key: []string{"k"}, columns: []string{"k", "a", "b", "c", "d", "n"}, indexed: map[string][]string{}}
		if r.IntN(3) == 0 {
			t.key, t.columns = []string{"k", "l"}, append(t.columns, "l")
		}
		shuffle(r, t.columns)
		s.tables[i] = t
	}
	for i, t := range s.tables {
		for range []int{r.IntN(2), 1 + r.IntN(2), 1 + r.IntN(3)}[i] {
			parent := t
			if i > 0 && r.IntN(4) > 0 {
				parent = s.tables[r.IntN(i)]
			}
			s.reference(r, t, parent)
		}
		if i > 0 && len(t.keys) == 0 {
			firms := s.tables[0]
			t.keys = append(t.keys, foreignKey{columns: []string{"d", "b"}[:len(firms.key)], parent: firms, to: firms.key, action: stmt.Cascade})
		}
	}
	if r.IntN(3) == 0 {
		// A circle of two tables, whose first key an ALTER TABLE adds once the second table is there.
		firms, units := s.tables[0], s.tables[1]
		if len(units.key) == 1 {
			firms.keys = append(firms.keys, foreignKey{columns: []string{"z"}, parent: units, to: []string{"k"}, action: s.action(r), added: true})
		}
	}
	for _, t := range s.tables {
		for _, name := range []string{"a", "b", "d"} {
			if !t.nulls(name) && r.IntN(6) == 0 {
				t.notNull = append(t.notNull, name)
			}
		}
	}
	for _, t := range s.tables {
		s.create(r, t)
	}
	for _, t := range s.tables {
		for _, k := range t.keys {
			if k.added {
				// Its own call, since it fails once the column is there.
				s.queue = append(s.queue, Call{Src: "alter table " + t.name + " add column z int" + k.reference(), Supported: true})
			}
		}
	}
	rows := make([]string, 0, len(s.tables))
	for _, t := range s.tables {
		rows = append(rows, s.rows(r, t))
	}
	s.queue = slices.Insert(s.queue, 0, batch(s.setup))
	for _, src := range rows {
		s.queue = append(s.queue, Call{Src: src, Supported: true})
	}
	s.setup = append(s.setup, rows...)
	return s
}

func (s *foreignSequence) action(r Rand) stmt.DeleteAction {
	return []stmt.DeleteAction{stmt.NoAction, stmt.Cascade, stmt.Cascade, stmt.SetNull, stmt.SetNull}[r.IntN(5)]
}

// reference adds a key of the table to the parent, to its key or to a unique set, unless the columns drawn
// for it have no action that s4ql takes together with those of the other keys.
func (s *foreignSequence) reference(r Rand, t, parent *foreignTable) {
	to := parent.key
	if r.IntN(2) == 0 {
		to = [][]string{{"a"}, {"b"}, {"c"}, {"a", "b"}, {"b", "c"}, {"d", "a"}}[r.IntN(6)]
		if slices.ContainsFunc(to, parent.nulls) {
			return
		}
	}
	k := foreignKey{parent: parent, to: slices.Clone(to), action: s.action(r)}
	shuffle(r, k.to)
	for _, name := range k.to {
		pool := []string{"a", "b", "d", "d"}
		if r.IntN(5) == 0 {
			pool = append(pool, "k")
		}
		if parent.isText(name) {
			pool = []string{"c"}
		}
		pool = slices.DeleteFunc(pool, func(name string) bool { return slices.Contains(k.columns, name) })
		k.columns = append(k.columns, pool[r.IntN(len(pool))])
	}
	if t == parent && slices.Equal(k.columns, k.to) {
		return
	}
	shares := func(others []string) bool {
		return slices.ContainsFunc(others, func(name string) bool { return slices.Contains(k.columns, name) })
	}
	for _, other := range t.keys {
		if shares(other.columns) && (k.action == stmt.SetNull && other.action != stmt.NoAction || k.action != stmt.NoAction && other.action == stmt.SetNull) {
			k.action = stmt.NoAction
		}
	}
	if k.action == stmt.SetNull && (shares(t.key) || slices.ContainsFunc(t.sets, shares) || t == parent && shares(k.to)) {
		k.action = stmt.NoAction
	}
	if !slices.Equal(to, parent.key) && !slices.ContainsFunc(parent.sets, func(set []string) bool { return slices.Equal(set, to) }) {
		parent.sets = append(parent.sets, to)
		if t != parent && r.IntN(3) == 0 && !slices.ContainsFunc(parent.keys, func(k foreignKey) bool {
			return k.parent == parent && slices.Equal(slices.Sorted(slices.Values(k.to)), slices.Sorted(slices.Values(to)))
		}) {
			parent.indexed[fmt.Sprint(parent.name, "_u", len(parent.sets))] = to
		}
	}
	t.keys = append(t.keys, k)
}

// reference is REFERENCES of the key, with its action.
func (k foreignKey) reference() string {
	return " references " + k.parent.name + " (" + strings.Join(k.to, ", ") + ")" + map[stmt.DeleteAction]string{stmt.Cascade: " on delete cascade", stmt.SetNull: " on delete set null"}[k.action]
}

// create writes the statements that create the table and its unique indexes.
func (s *foreignSequence) create(r Rand, t *foreignTable) {
	own := map[string]string{}
	var after, indexes []string
	if len(t.key) == 1 && r.IntN(2) == 0 {
		own["k"] = " primary key"
	} else {
		after = append(after, "primary key ("+strings.Join(t.key, ", ")+")")
	}
	for i, set := range t.sets {
		name := fmt.Sprint(t.name, "_u", i+1)
		columns := strings.Join(set, ", ")
		switch {
		case t.indexed[name] != nil:
			indexes = append(indexes, "create unique index if not exists "+name+" on "+t.name+" ("+columns+")")
		case len(set) == 1 && r.IntN(2) == 0:
			own[set[0]] += " unique"
		default:
			after = append(after, "unique ("+columns+")")
		}
	}
	for _, k := range t.keys {
		switch {
		case k.added:
		case len(k.columns) == 1 && r.IntN(2) == 0:
			own[k.columns[0]] += k.reference()
		default:
			after = append(after, "foreign key ("+strings.Join(k.columns, ", ")+")"+k.reference())
		}
		// An index of the child columns, by which the children of a row are found.
		if !k.added && r.IntN(3) == 0 {
			indexes = append(indexes, fmt.Sprint("create index if not exists ", t.name, "_n", len(indexes), " on ", t.name, " (", strings.Join(k.columns, ", "), []string{"", " desc"}[r.IntN(2)], ")"))
		}
	}
	shuffle(r, after)
	var texts []string
	for _, name := range t.columns {
		text := name + map[bool]string{true: " text", false: " int"}[t.isText(name)]
		if slices.Contains(t.notNull, name) {
			text += " not null"
		}
		texts = append(texts, text+own[name])
	}
	s.setup = append(s.setup, "create table if not exists "+t.name+" ("+strings.Join(append(texts, after...), ", ")+") strict, without rowid")
	s.setup = append(s.setup, indexes...)
}

// rows writes the insert of the first rows of the table. Row m has the value m in every column, so each key
// finds the row m of its parent, but where the columns of a key are in no other and in no unique set, they
// have the values of another row, or NULL.
func (s *foreignSequence) rows(r Rand, t *foreignTable) string {
	var rows []string
	for m := range foreignRows {
		at := map[string]int{}
		for i, k := range t.keys {
			free := !k.added
			for _, name := range k.columns {
				free = free && !slices.Contains(t.key, name) && !slices.ContainsFunc(t.sets, func(set []string) bool { return slices.Contains(set, name) })
				for j, other := range t.keys {
					free = free && (i == j || !slices.Contains(other.columns, name))
				}
			}
			if !free {
				continue
			}
			other := 1 + r.IntN(foreignRows)
			if r.IntN(4) == 0 && !slices.ContainsFunc(k.columns, func(name string) bool { return slices.Contains(t.notNull, name) }) {
				other = 0
			}
			for _, name := range k.columns {
				at[name] = other
			}
		}
		var values []string
		for _, name := range t.columns {
			n, ok := at[name]
			switch {
			case !ok:
				n = m + 1
			case n == 0:
				values = append(values, "null")
				continue
			}
			values = append(values, valueSQL(t.value(name, n)))
		}
		rows = append(rows, "("+strings.Join(values, ", ")+")")
	}
	return "insert into " + t.name + " (" + strings.Join(t.columns, ", ") + ") values " + strings.Join(rows, ", ") + " on conflict do nothing"
}

// value number n, from 1, of the column of the name.
func (t *foreignTable) value(name string, n int) any {
	if t.isText(name) {
		return string(rune('a' + n - 1))
	}
	return int64(n)
}

// next call: one from the queue, the setup again, a write, a change of the schema, or a query.
func (s *foreignSequence) next(r Rand) Call {
	if len(s.queue) > 0 {
		c := s.queue[0]
		s.queue = s.queue[1:]
		return c
	}
	d := &foreignDraw{r: r, s: s, t: s.tables[r.IntN(3)]}
	switch n := r.IntN(46); {
	case n < 3:
		return batch(s.setup)
	case n < 5:
		return d.refused()
	case n < 8:
		return d.schema()
	case n < 18:
		return d.insert()
	case n < 25:
		return d.update()
	case n < 33:
		return d.delete()
	case n < 38:
		return d.several()
	}
	return d.query()
}

// foreignDraw is a call as it is drawn, on the table t.
type foreignDraw struct {
	r Rand
	s *foreignSequence
	t *foreignTable
	// args are the arguments of the parameters so far, in the order of the text.
	args []any
}

func (d *foreignDraw) pick(options ...string) string { return options[d.r.IntN(len(options))] }

func (d *foreignDraw) call(src string) Call { return Call{Src: src, Args: d.args, Supported: true} }

func (d *foreignDraw) written(v any) string {
	if d.r.IntN(2) == 0 {
		return valueSQL(v)
	}
	d.args = append(d.args, v)
	return "?"
}

// number of a row, of which those up to [foreignRows] are the ones of the setup.
func (d *foreignDraw) number() int { return 1 + d.r.IntN(foreignRows+2) }

// takesNull reports whether every column of the names takes NULL.
func (d *foreignDraw) takesNull(names []string) bool {
	return !slices.ContainsFunc(names, func(name string) bool { return slices.Contains(d.t.key, name) || slices.Contains(d.t.notNull, name) })
}

// returning turns the write into one that gives rows, now and then.
func (d *foreignDraw) returning(c Call) Call {
	if d.r.IntN(4) == 0 {
		c.Src += " returning " + d.pick("*", strings.Join(d.t.key, ", ")+", a", "b, c, "+strings.Join(d.t.key, ", "))
		c.Query = true
	}
	return c
}

// insert one row or several, each of whose keys finds its row more often than not, also in a row of the same
// statement, and some with ON CONFLICT.
func (d *foreignDraw) insert() Call {
	t := d.t
	var rows []string
	base := d.number()
	count := []int{1, 1, 1, 2, 3}[d.r.IntN(5)]
	for i := range count {
		at := map[string]int{}
		for _, name := range t.columns {
			at[name] = base + i
			if d.r.IntN(3) == 0 {
				at[name] = d.number()
			}
			if name == "k" || slices.ContainsFunc(t.sets, func(set []string) bool { return slices.Contains(set, name) }) {
				// Mostly a row that is not there yet.
				at[name] = []int{base + i, 8 + d.r.IntN(12)}[min(1, d.r.IntN(4))]
			}
		}
		for _, k := range t.keys {
			n := 1 + d.r.IntN(foreignRows)
			switch d.r.IntN(5) {
			case 0:
				n = 0
			case 1:
				n = base + d.r.IntN(count+1)
			}
			for _, name := range k.columns {
				at[name] = n
			}
		}
		var values []string
		for _, name := range t.columns {
			var v any
			if n := at[name]; n > 0 {
				v = t.value(name, n)
			} else if !d.takesNull([]string{name}) {
				v = t.value(name, 1)
			}
			values = append(values, d.written(v))
		}
		rows = append(rows, "("+strings.Join(values, ", ")+")")
	}
	src := "insert into " + t.name + " (" + strings.Join(t.columns, ", ") + ") values " + strings.Join(rows, ", ")
	if d.r.IntN(3) == 0 {
		src += d.conflict()
	}
	return d.returning(d.call(src))
}

// conflict draws ON CONFLICT without a target, or with a unique set, whose DO UPDATE sets the columns of a
// key, or a column that a key references, or n.
func (d *foreignDraw) conflict() string {
	if d.r.IntN(4) == 0 {
		return " on conflict do nothing"
	}
	target := append(slices.Clone(d.t.sets), d.t.key)[d.r.IntN(len(d.t.sets)+1)]
	src := " on conflict (" + strings.Join(target, ", ") + ") do "
	if d.r.IntN(5) == 0 {
		return src + "nothing"
	}
	var names []string
	for _, k := range d.t.keys {
		if !k.added {
			names = append(names, k.columns...)
		}
	}
	names = append(names, "a", "n")
	var sets []string
	for _, name := range names {
		if !slices.Contains(target, name) && d.r.IntN(2) == 0 && !slices.Contains(sets, name+" = excluded."+name) {
			sets = append(sets, name+" = excluded."+name)
		}
	}
	if sets == nil {
		sets = []string{"n = n + 1"}
	}
	return src + "update set " + strings.Join(sets, ", ")
}

// referenced is a column of integers of the table that a key references, or k.
func (d *foreignDraw) referenced() string {
	keys := d.s.keysTo(d.t)
	if len(keys) == 0 {
		return "k"
	}
	k := keys[d.r.IntN(len(keys))]
	if name := k.to[d.r.IntN(len(k.to))]; !d.t.isText(name) {
		return name
	}
	return "k"
}

// update the columns of a key, a column that a key references, or n.
func (d *foreignDraw) update() Call {
	src := "update " + d.t.name + " set "
	switch n := d.r.IntN(10); {
	case n < 4 && len(d.t.keys) > 0:
		k := d.t.keys[d.r.IntN(len(d.t.keys))]
		m := d.number()
		null := d.takesNull(k.columns) && d.r.IntN(5) == 0
		for i, name := range k.columns {
			var v any
			if !null {
				v = d.t.value(name, m)
			}
			src += []string{"", ", "}[min(i, 1)] + name + " = " + d.written(v)
		}
	case n < 8:
		name := d.referenced()
		src += name + " = " + d.pick(name+" + 1", name+" - 1", name+" + 10", name, "7 - "+name, fmt.Sprint(d.number()), fmt.Sprint(d.number()))
	case n == 8:
		src += "a = b, b = a"
	default:
		src += "n = n + 1"
	}
	src += d.where()
	return d.returning(d.call(src))
}

// where of an update or a delete: a row of the table by its key, a range of the key, the rows that reference
// a row, or none.
func (d *foreignDraw) where() string {
	switch n := d.r.IntN(12); {
	case n == 0:
		return ""
	case n < 7:
		return " where k = " + d.written(int64(d.number()))
	case n < 9:
		return " where k " + d.pick("<", ">", ">=") + " " + d.written(int64(d.number()))
	case n < 11 && len(d.t.keys) > 0:
		k := d.t.keys[d.r.IntN(len(d.t.keys))]
		m := d.number()
		var cs []string
		for _, name := range k.columns {
			cs = append(cs, name+" = "+d.written(d.t.value(name, m)))
		}
		return " where " + strings.Join(cs, " and ")
	}
	return " where a " + d.pick("is null", "is not null", "> 3")
}

func (d *foreignDraw) delete() Call {
	if d.r.IntN(2) == 0 {
		d.t = d.s.tables[d.r.IntN(2)]
	}
	return d.returning(d.call("delete from " + d.t.name + d.where()))
}

// row of the table with the value n in each column but those of the names in at.
func (t *foreignTable) row(n int, at map[string]int) string {
	var values []string
	for _, name := range t.columns {
		m, ok := at[name]
		if !ok {
			m = n
		}
		if m == 0 {
			values = append(values, "null")
			continue
		}
		values = append(values, valueSQL(t.value(name, m)))
	}
	return "(" + strings.Join(values, ", ") + ")"
}

// several is a text of several statements that belong together: a parent with its children, in the order that
// the keys ask for and in the other, a chain of rows of one table and the delete of its first, two rows that
// reference each other, and the steps that move the children of a row to another.
func (d *foreignDraw) several() Call {
	t := d.t
	if len(t.keys) == 0 {
		t = d.s.tables[2]
	}
	k := t.keys[d.r.IntN(len(t.keys))]
	p := k.parent
	insert := func(t *foreignTable, rows ...string) string {
		return "insert into " + t.name + " (" + strings.Join(t.columns, ", ") + ") values " + strings.Join(rows, ", ") + " on conflict do nothing"
	}
	// alone has NULL or the value of row 1 in the columns of every key of the table.
	alone := func(t *foreignTable, at map[string]int) map[string]int {
		all := map[string]int{}
		for _, k := range t.keys {
			for _, name := range k.columns {
				all[name] = 1
				if (&foreignDraw{t: t}).takesNull([]string{name}) {
					all[name] = 0
				}
				if slices.Contains(t.key, name) {
					delete(all, name)
				}
			}
		}
		for name, n := range at {
			all[name] = n
		}
		return all
	}
	n := 21 + d.r.IntN(3)
	at := func(m int) map[string]int {
		values := map[string]int{}
		for _, name := range k.columns {
			values[name] = m
		}
		return values
	}
	parent := map[string]int{}
	for _, name := range k.to {
		parent[name] = n
	}
	if p == t {
		// A chain, whose rows come in any order in one statement, and the last of which can close a circle.
		var rows []string
		length := 3 + d.r.IntN(4)
		for i := range length {
			before := n + i - 1
			if i == 0 {
				before = []int{0, n, n + length - 1}[d.r.IntN(3)]
				if !d.takesNullOf(t, k.columns) {
					before = n
				}
			}
			values := alone(t, at(before))
			for _, name := range k.to {
				if _, ok := at(0)[name]; !ok {
					values[name] = n + i
				}
			}
			rows = append(rows, t.row(n+i, values))
		}
		shuffle(d.r, rows)
		srcs := []string{insert(t, rows...)}
		if d.r.IntN(2) == 0 {
			srcs = append(srcs, fmt.Sprint("update ", t.name, " set n = 0 where k > 20"))
		}
		return batch(append(srcs, fmt.Sprint("delete from ", t.name, " where k = ", n+d.r.IntN(2))))
	}
	create, child := insert(p, p.row(n, alone(p, parent))), insert(t, t.row(n, alone(t, at(n))), t.row(n+1, alone(t, at(n))))
	remove, orphan := fmt.Sprint("delete from ", p.name, " where k = ", n), fmt.Sprint("delete from ", t.name, " where k in (", n, ", ", n+1, ")")
	switch d.r.IntN(5) {
	case 0:
		return batch([]string{create, child, orphan, remove})
	case 1:
		return batch([]string{child, create, remove, orphan})
	case 2:
		return batch([]string{create, child, remove, create})
	case 3:
		// The steps of the advice of ON UPDATE CASCADE.
		var sets, where []string
		for i, name := range k.columns {
			sets = append(sets, name+" = "+valueSQL(t.value(name, n+2)))
			where = append(where, name+" = "+valueSQL(p.value(k.to[i], n)))
		}
		next := map[string]int{}
		for _, name := range k.to {
			next[name] = n + 2
		}
		return batch([]string{create, child, insert(p, p.row(n+2, alone(p, next))), "update " + t.name + " set " + strings.Join(sets, ", ") + " where " + strings.Join(where, " and "), remove})
	}
	return batch([]string{create, child, remove})
}

// takesNullOf reports whether every column of the names of the table takes NULL.
func (d *foreignDraw) takesNullOf(t *foreignTable, names []string) bool {
	return (&foreignDraw{t: t}).takesNull(names)
}

// schema draws a statement whose outcome the keys that are there decide: the drop of a table that others
// reference or not, and of the unique index of a parent, a table whose parent is not there or whose columns
// do not match, and a column with a key.
func (d *foreignDraw) schema() Call {
	switch d.r.IntN(8) {
	case 0, 1:
		d.s.queue = append(d.s.queue, batch(d.s.setup))
		return d.call("drop table " + d.pick("", "if exists ") + d.t.name)
	case 2, 3:
		for _, t := range d.s.tables {
			for i := range t.sets {
				if name := fmt.Sprint(t.name, "_u", i+1); t.indexed[name] != nil {
					return d.call("drop index " + d.pick("", "if exists ") + name)
				}
			}
		}
	case 4:
		d.s.queue = append(d.s.queue, d.call("insert into extras values (1, 1), (2, 7)"), d.call("delete from extras"), d.call("drop table if exists extras"))
		return d.call("create table if not exists extras (k int primary key, y int references " + d.t.name + " (" + d.referenced() + ")" + d.pick("", " on delete cascade", " on delete set null") + ") strict, without rowid")
	case 5:
		// SQLite takes the column with a default other than NULL only on a table without rows.
		d.s.queue = append(d.s.queue, d.call("create table if not exists extras (k int primary key, y int) strict, without rowid"))
		if d.r.IntN(2) == 0 {
			d.s.queue = append(d.s.queue, d.call("insert into extras values (1, 1)"))
		}
		d.s.queue = append(d.s.queue, d.call("alter table extras add column x int"+d.pick("", "", " default 1", " default null")+" references firms ("+d.pick("k", "k", "n")+")"+d.pick("", " on delete cascade", " on delete set null")),
			d.call("insert into extras values (2, 1, 3)"), d.call("delete from firms where k = 3"), d.call("drop table if exists extras"))
		return d.call("drop table if exists extras")
	}
	d.s.queue = append(d.s.queue, d.call("drop table if exists extras"))
	return d.call("create table if not exists extras (k int primary key, a int, c text, foreign key (" + d.pick("a", "a", "c") + ") references " + d.pick("firms", "firms", "units", "nobody") + " (" + d.pick("k", "a", "n", "c", "zz") + ")) strict, without rowid")
}

// refused draws a CREATE TABLE that s4ql refuses with advice, and puts the calls that follow the advice in the
// queue.
func (d *foreignDraw) refused() Call {
	type refusal struct{ why, advice, wrong, right string }
	refusals := []refusal{
		{"write NO ACTION for RESTRICT", "write ON DELETE NO ACTION", "y int references others (k) on delete restrict", "y int references others (k) on delete no action"},
		{"leave ON DELETE SET DEFAULT out", "ON DELETE SET DEFAULT; leave it out", "y int default 1 references others (k) on delete set default", "y int default 1 references others (k)"},
		{"leave ON UPDATE CASCADE out", "ON UPDATE CASCADE; leave it out", "y int references others (k) on update cascade", "y int references others (k)"},
		{"leave ON UPDATE NO ACTION out", "leave it out, since it changes nothing", "y int references others (k) on delete cascade on update no action", "y int references others (k) on delete cascade"},
		{"leave DEFERRABLE INITIALLY DEFERRED out", "DEFERRABLE INITIALLY DEFERRED; leave it out", "y int references others (k) deferrable initially deferred", "y int references others (k)"},
		{"leave MATCH out", "MATCH; leave it out", "y int references others (k) match full", "y int references others (k)"},
		{"leave the name of a FOREIGN KEY out", "leave it out, since a name changes nothing", "y int, constraint one foreign key (y) references others (k)", "y int, foreign key (y) references others (k)"},
		{"name the columns of the parent", "name them, as in REFERENCES p (id)", "y int references others", "y int references others (k)"},
		{"leave SET NULL out for a NOT NULL column", "leave it out, since a row that others reference then stays too", "y int not null references others (k) on delete set null", "y int not null references others (k)"},
		{"leave one of two actions on a column out", "leave one action out", "y int references others (k) on delete set null references others (k) on delete cascade", "y int references others (k) on delete set null references others (k)"},
	}
	f := refusals[d.r.IntN(len(refusals))]
	const head, tail = "create table if not exists others (k int primary key, ", ") strict, without rowid"
	d.s.queue = append(d.s.queue, Call{Src: head + f.right + tail, Follows: f.why, Supported: true},
		d.call("insert into others values (1, 1), (2, 1), (3, 2)"), d.call("delete from others where k = 1"), d.call("delete from others"), d.call("drop table if exists others"))
	return Call{Src: head + f.wrong + tail, Refusal: f.why, Advice: f.advice}
}

// query of the table, of the rows that reference a row, or a join of a child and its parent, of which one gives
// the rows without the row that they reference, which are none.
func (d *foreignDraw) query() Call {
	t := d.t
	ask := func(src string) Call {
		c := d.call(src)
		c.Query = true
		return c
	}
	key := strings.Join(t.key, ", ")
	if len(t.keys) > 0 && d.r.IntN(2) == 0 {
		k := t.keys[d.r.IntN(len(t.keys))]
		var on, there []string
		for i, name := range k.columns {
			on = append(on, "p."+k.to[i]+" = x."+name)
			there = append(there, "x."+name+" is not null")
		}
		from := " from " + t.name + " as x "
		if d.r.IntN(2) == 0 {
			return ask("select x.k, p.k" + from + "left join " + k.parent.name + " as p on " + strings.Join(on, " and ") + " where p.k is null and " + strings.Join(there, " and "))
		}
		return ask("select x.k, p.k" + from + d.pick("join ", "left join ") + k.parent.name + " as p on " + strings.Join(on, " and ") + " order by x." + strings.Join(t.key, ", x.") + ", p." + strings.Join(k.parent.key, ", p."))
	}
	switch d.r.IntN(3) {
	case 0:
		return ask("select count(*), " + d.pick("min(a)", "max(k)", "count(d)") + " from " + t.name + d.where())
	case 1:
		return ask("select * from " + t.name + d.where() + " order by " + key + d.pick("", " desc"))
	}
	return ask("select " + key + ", a, b from " + t.name + d.where())
}

// TableKey is a foreign key of the table Child, with the positions of its columns in the two tables.
type TableKey struct {
	Child         string
	Columns       []int
	Parent        string
	ParentColumns []int
	OnDelete      stmt.DeleteAction
	// id is SQLite's number of the key in its table.
	id int
}

// ForeignKeyWrite names what the write s of the table of the name and the columns does with the foreign keys
// of all tables, keys, or gives "" for another statement and for a table without any.
func ForeignKeyWrite(s stmt.Statement, table string, columns []TableColumn, keys []TableKey) string {
	var child, parent []TableKey
	for _, k := range keys {
		if sameName(k.Child, table) {
			child = append(child, k)
		}
		if sameName(k.Parent, table) {
			parent = append(parent, k)
		}
	}
	if len(child)+len(parent) == 0 {
		return ""
	}
	sets := func(assignments []stmt.Assignment) string {
		of := func(keys []TableKey, positions func(TableKey) []int) bool {
			return slices.ContainsFunc(assignments, func(a stmt.Assignment) bool {
				return slices.ContainsFunc(keys, func(k TableKey) bool { return slices.Contains(positions(k), ColumnOf(columns, a.Column)) })
			})
		}
		references := of(child, func(k TableKey) []int { return k.Columns })
		referenced := of(parent, func(k TableKey) []int { return k.ParentColumns })
		switch {
		case references && referenced:
			return "of columns that reference and are referenced"
		case references:
			return "of columns that reference"
		case referenced:
			return "of columns that are referenced"
		}
		return "of no column of a key"
	}
	role := map[[2]bool]string{{true, true}: "a child and parent", {true, false}: "a child", {false, true}: "a parent"}[[2]bool{len(child) > 0, len(parent) > 0}]
	switch s := s.(type) {
	case *stmt.Insert:
		rows := map[bool]string{true: " of several rows"}[s.More != nil]
		switch {
		case !s.Conflict.Present():
			return "insert into " + role + rows
		case s.Conflict.Action == stmt.DoUpdate:
			return "upsert " + sets(s.Conflict.Set) + rows
		}
		return "do nothing into " + role + rows
	case *stmt.Update:
		return "update " + sets(s.Set)
	case *stmt.Delete:
		cascades, nulls := false, false
		for _, k := range parent {
			cascades, nulls = cascades || k.OnDelete == stmt.Cascade, nulls || k.OnDelete == stmt.SetNull
		}
		if len(parent) == 0 {
			return "delete from a child"
		}
		return "delete from a parent, with " + map[[2]bool]string{{false, false}: "no action", {true, false}: "cascade", {false, true}: "set null", {true, true}: "cascade and set null"}[[2]bool{cascades, nulls}]
	}
	return ""
}

// ForeignSchema is a database of SQLite as the rules of foreign keys read it.
type ForeignSchema interface {
	// Columns of the table of the name, however it is cased, and its name as it is stored, or "" for none.
	Columns(name string) (table string, columns []TableColumn)
	// UniqueSets of the table with the columns, its primary key first.
	UniqueSets(table string, columns []TableColumn) []UniqueSet
	// Keys are the foreign keys of every table, as [KeysQuery] gives them.
	Keys() []TableKey
	// IndexTable is the table of the index of the name, or "" for none.
	IndexTable(name string) string
}

// KeysQuery gives a row for each column of each foreign key of the database, for [AddKeyColumn]: the names of
// the two tables, the number of the key in its table, the positions of the column and of the one that it
// references, and the action of a delete.
const KeysQuery = `select m.name, f."table", f.id, c.cid, p.cid, f.on_delete
	from sqlite_schema m, pragma_foreign_key_list(m.name) f, pragma_table_info(m.name) c, pragma_table_info(f."table") p
	where m.type = 'table' and c.name = f."from" collate nocase and p.name = f."to" collate nocase order by m.name, f.id, f.seq`

// AddKeyColumn adds a row of [KeysQuery] to the keys of the rows before it.
func AddKeyColumn(keys []TableKey, child, parent string, id, column, references int, onDelete string) []TableKey {
	if last := len(keys) - 1; last < 0 || keys[last].Child != child || keys[last].id != id {
		k := TableKey{Child: child, Parent: parent, id: id}
		switch onDelete {
		case "CASCADE":
			k.OnDelete = stmt.Cascade
		case "SET NULL":
			k.OnDelete = stmt.SetNull
		}
		keys = append(keys, k)
	}
	k := &keys[len(keys)-1]
	k.Columns, k.ParentColumns = append(k.Columns, column), append(k.ParentColumns, references)
	return keys
}

// sameName reports whether a and b are one name to SQLite, which ignores the case of ASCII letters alone.
func sameName(a, b string) bool { return stmt.Name{Value: a}.Fold() == stmt.Name{Value: b}.Fold() }

// KeyRefusal is s4ql's rule for a statement on the schema, on SQLite's database before it, db: a part of the message
// that refuses it, which names the rule, and the whole message, or "" for one that s4ql takes, as far as foreign keys
// decide.
func KeyRefusal(s stmt.Statement, db ForeignSchema) (rule, message string) {
	refuse := func(at stmt.Name, rule, what string, args ...any) (string, string) {
		return rule, (&stmt.NotSupportedError{Offset: at.Offset, What: fmt.Sprintf(what, args...)}).Error()
	}
	// declared are the keys that the statement gives the table of the columns.
	declared := func(table stmt.Name, columns []TableColumn, sets [][]string, keys []stmt.ForeignKey, key []string) (string, string) {
		if slices.ContainsFunc(keys, func(k stmt.ForeignKey) bool {
			return len(k.Columns) != len(k.ParentColumns) || slices.ContainsFunc(k.Columns, func(n stmt.Name) bool { return ColumnOf(columns, n) < 0 })
		}) {
			// SQLite's error for the columns comes before every look at a parent.
			return "", ""
		}
		for _, k := range keys {
			parent, of := db.Columns(k.Parent.Value)
			own := sameName(k.Parent.Value, table.Value)
			named := parent
			if own && parent == "" {
				named = table.Value
			}
			var uniques [][]string
			if own {
				of, uniques = columns, slices.Clone(sets)
			}
			if of == nil {
				advice := "create both without this key and then add its column with ALTER TABLE ADD COLUMN"
				if len(k.Columns) > 1 || slices.Contains(key, k.Columns[0].Fold()) {
					advice = "one of the two keys must have one column that is not in the PRIMARY KEY, since only such a key can be added later, with ALTER TABLE ADD COLUMN"
				}
				return refuse(k.Parent, "which does not exist; create it first",
					"FOREIGN KEY to the table %v, which does not exist; create it first, and where the two reference each other, "+advice, k.Parent.Value)
			}
			if parent != "" {
				for _, set := range db.UniqueSets(parent, of) {
					var names []string
					for _, position := range set.Columns {
						names = append(names, stmt.Name{Value: of[position].Name}.Fold())
					}
					uniques = append(uniques, names)
				}
			}
			var names []string
			for i, n := range k.ParentColumns {
				position := ColumnOf(of, n)
				if position < 0 {
					rule := "which the table " + named + " does not have"
					return refuse(n, rule, "FOREIGN KEY to the column %v, %v; name columns of its PRIMARY KEY or of a UNIQUE", n.Value, rule)
				}
				child := columns[ColumnOf(columns, k.Columns[i])]
				typeOf := func(c TableColumn) string { return strings.Replace(strings.ToUpper(c.Type), "INTEGER", "INT", 1) }
				if typeOf(child) != typeOf(of[position]) {
					return refuse(n, "give the two the same type", "FOREIGN KEY from the column %v of the type %v to %v of the type %v; give the two the same type",
						child.Name, strings.ToUpper(child.Type), of[position].Name, strings.ToUpper(of[position].Type))
				}
				names = append(names, n.Fold())
			}
			slices.Sort(names)
			if !slices.ContainsFunc(uniques, func(set []string) bool { return slices.Equal(names, slices.Sorted(slices.Values(set))) }) {
				return refuse(k.Parent, "that are not unique together",
					"FOREIGN KEY to columns of the table %v that are not unique together; reference its PRIMARY KEY or all columns of a UNIQUE, or first write CREATE UNIQUE INDEX on them", named)
			}
			for _, n := range k.ParentColumns {
				if own && slices.ContainsFunc(keys, func(other stmt.ForeignKey) bool {
					return other.OnDelete == stmt.SetNull && slices.ContainsFunc(other.Columns, func(c stmt.Name) bool { return c.Fold() == n.Fold() })
				}) || slices.ContainsFunc(db.Keys(), func(other TableKey) bool {
					return sameName(other.Child, k.Parent.Value) && other.OnDelete == stmt.SetNull && slices.Contains(other.Columns, ColumnOf(of, n))
				}) {
					return refuse(k.Parent, "sets to NULL",
						"FOREIGN KEY to the column %v, which ON DELETE SET NULL of another FOREIGN KEY sets to NULL; leave that action out, and before the DELETE, in the same transaction, set the column to NULL with an UPDATE", of[ColumnOf(of, n)].Name)
				}
			}
		}
		return "", ""
	}
	switch s := s.(type) {
	case *stmt.CreateTable:
		if table, _ := db.Columns(s.Table.Value); table != "" {
			return "", ""
		}
		var columns []TableColumn
		for _, c := range s.Columns {
			columns = append(columns, TableColumn{Name: c.Name.Value, Type: c.Type.String()})
		}
		folded := func(names []stmt.Name) (set []string) {
			for _, n := range names {
				set = append(set, n.Fold())
			}
			return set
		}
		var key []string
		for _, position := range s.Key() {
			key = append(key, s.Columns[position].Name.Fold())
		}
		sets := [][]string{key}
		for _, u := range s.Unique {
			sets = append(sets, folded(u.Columns))
		}
		return declared(s.Table, columns, sets, s.ForeignKeys, key)
	case *stmt.AddColumn:
		table, columns := db.Columns(s.Table.Value)
		if table == "" || ColumnOf(columns, s.Column.Name) >= 0 {
			return "", ""
		}
		columns = append(columns, TableColumn{Name: s.Column.Name.Value, Type: s.Column.Type.String()})
		return declared(s.Table, columns, nil, s.ForeignKeys, nil)
	case *stmt.DropTable:
		const rule = "DROP TABLE of a table that a FOREIGN KEY references"
		var children []string
		for _, k := range byChild(db.Keys()) {
			if sameName(k.Parent, s.Table.Value) && !sameName(k.Child, k.Parent) && !slices.Contains(children, k.Child) {
				children = append(children, k.Child)
			}
		}
		if children == nil {
			return "", ""
		}
		of := strings.Join(children, " and ")
		if leads(db.Keys(), s.Table.Value, children) {
			return refuse(s.Table, rule, rule+", as %v does, while this table references that one too; tables that reference each other cannot be dropped", of)
		}
		return refuse(s.Table, rule, rule+"; drop %[1]v first, and to make this table again and keep the rows, in one transaction read those of both, drop %[1]v and then this table, create this table with its indexes and then %[1]v, and insert the rows in that order", of)
	case *stmt.DropIndex:
		on := db.IndexTable(s.Index.Value)
		if on == "" || strings.HasPrefix(s.Index.Fold(), "sqlite_autoindex_") {
			// SQLite's error for the name comes first.
			return "", ""
		}
		parent, columns := db.Columns(on)
		sets := db.UniqueSets(parent, columns)
		for _, k := range byChild(db.Keys()) {
			holds := func(set UniqueSet) bool {
				return slices.Equal(slices.Sorted(slices.Values(set.Columns)), slices.Sorted(slices.Values(k.ParentColumns)))
			}
			if sameName(k.Parent, parent) && slices.ContainsFunc(sets, func(set UniqueSet) bool { return sameName(set.Index, s.Index.Value) && holds(set) }) &&
				!slices.ContainsFunc(sets, func(set UniqueSet) bool { return !sameName(set.Index, s.Index.Value) && holds(set) }) {
				return refuse(s.Index, "DROP INDEX of the unique index of the columns that a FOREIGN KEY",
					"DROP INDEX of the unique index of the columns that a FOREIGN KEY of %v references; first write another CREATE UNIQUE INDEX on them, or drop %v", k.Child, k.Child)
			}
		}
	}
	return "", ""
}

// byChild gives the keys in the order of the names of their tables, without regard to the case of ASCII letters, in
// which a refusal names them.
func byChild(keys []TableKey) []TableKey {
	return slices.SortedStableFunc(slices.Values(keys), func(a, b TableKey) int {
		return strings.Compare(stmt.Name{Value: a.Child}.Fold(), stmt.Name{Value: b.Child}.Fold())
	})
}

// leads reports whether the keys lead from the table of the name to one of the others, over any number of tables.
func leads(keys []TableKey, from string, others []string) bool {
	seen := []string{from}
	for i := 0; i < len(seen); i++ {
		for _, k := range keys {
			same := func(n string) bool { return sameName(n, k.Parent) }
			if !sameName(k.Child, seen[i]) || slices.ContainsFunc(seen, same) {
				continue
			}
			if slices.ContainsFunc(others, same) {
				return true
			}
			seen = append(seen, k.Parent)
		}
	}
	return false
}

// CountedRight is the text src of s with an assignment more, of a column of a foreign key of the table to
// itself, if s is an update, also of an upsert, of a table that references itself and sets no such column, and
// "" otherwise.
func CountedRight(s stmt.Statement, src string, db ForeignSchema) string {
	var table stmt.Name
	var set []stmt.Assignment
	switch s := s.(type) {
	case *stmt.Update:
		table, set = s.Table, s.Set
	case *stmt.Insert:
		table, set = s.Table, s.Conflict.Set
	}
	if len(set) == 0 {
		return ""
	}
	name, columns := db.Columns(table.Value)
	var own string
	for _, k := range db.Keys() {
		if !sameName(k.Child, name) || !sameName(k.Parent, name) {
			continue
		}
		for _, c := range k.Columns {
			own = columns[c].Name
			if slices.ContainsFunc(set, func(a stmt.Assignment) bool { return sameName(a.Column.Value, own) }) {
				return ""
			}
		}
	}
	if own == "" {
		return ""
	}
	return fmt.Sprint(src[:set[0].Column.Offset], Quote(own), " = ", Quote(own), ", ", src[set[0].Column.Offset:])
}
