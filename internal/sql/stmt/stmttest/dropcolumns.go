package stmttest

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// dropSequence draws the calls of [Profile.DropColumns]: ALTER TABLE DROP COLUMN on two tables of its own,
// whose columns stand in any order and are held by keys, constraints, and indexes, or by nothing; ALTER TABLE
// ADD COLUMN, mostly of the name of a column that was dropped, with another type and another default; and
// every kind of statement that reads and writes the columns that are left. Some columns reference a third
// table, also with actions, so that the foreign keys of the columns that are left must stay with them.
//
// It follows which columns each table has as if every statement succeeded and no transaction was rolled back,
// so most statements name columns that are there, and some do not.
type dropSequence struct {
	tables [2]*droppedTable
	setup  []string
	// queue holds the setup, and then the calls that follow another.
	queue []Call
}

// droppedTable is a table of a [dropSequence].
type droppedTable struct {
	name string
	// key holds the names of the columns of the primary key, k and perhaps l.
	key []string
	// start are the columns that it is created with, and columns those that it has now.
	start, columns []droppedColumn
	// freed are the names of the columns that were dropped.
	freed []string
	// indexes are its indexes as they are now, by their names, and first those that it is created with.
	first, indexes map[string][]string
}

// droppedColumn is a column of a [droppedTable].
type droppedColumn struct {
	name string
	// class of its type, as [addDraw.class] gives them.
	class string
	// key, unique, and refers report that it is in the primary key, in a unique set of columns, and in a
	// foreign key to the hub, and held that a constraint after the columns holds it, or a UNIQUE of its own.
	key, unique, refers, held bool
	// up reports whether it references the key of its own table.
	up bool
}

// droppedNames are the names of the columns besides the key, whose types are drawn.
var droppedNames = []string{"a", "b", "c", "d", "e", `"f ""g"`, "H"}

// droppedHub is the table that the others reference.
const droppedHub = "create table if not exists hub (k int primary key, w text, u int unique) strict, without rowid"

// dropDraw draws the parts of one call.
type dropDraw struct {
	addDraw
	s *dropSequence
	t *droppedTable
}

// drawing a call on the table t, with arguments of its own.
func (s *dropSequence) drawing(r Rand, t *droppedTable) dropDraw {
	return dropDraw{addDraw{valuesDraw{&timeDraw{r: r}}}, s, t}
}

// newDropSequence draws the tables, their constraints, and their rows.
func newDropSequence(r Rand) *dropSequence {
	s := &dropSequence{setup: []string{droppedHub}}
	for i, name := range []string{"parts", "Crates"} {
		t := &droppedTable{name: name, key: []string{"k"}, first: map[string][]string{}}
		s.tables[i] = t
		s.create(s.drawing(r, t))
	}
	s.queue = append(s.queue, batch(s.setup))
	s.queue = append(s.queue, Call{Src: "insert into hub values (1, 'a', 1), (2, 'b', 2), (3, 'c', null), (4, null, 4), (5, '', 5), (6, 'f', null) on conflict (k) do nothing", Supported: true})
	for _, t := range s.tables {
		for range 3 {
			d := s.drawing(r, t)
			s.queue = append(s.queue, d.call(d.insert(true)))
		}
	}
	return s
}

// create draws the columns of the table, what holds each, and the statements that create it.
func (s *dropSequence) create(d dropDraw) {
	t, r := d.t, d.r
	if r.IntN(3) == 0 {
		t.key = append(t.key, "l")
	}
	names := slices.Clone(droppedNames)
	shuffle(r, names)
	for _, name := range names[:3+r.IntN(4)] {
		t.start = append(t.start, droppedColumn{name: name, class: d.pick("n", "n", "s", "r", "b")})
	}
	for _, name := range t.key {
		t.start = append(t.start, droppedColumn{name: name, class: map[string]string{"k": "n", "l": "s"}[name], key: true})
	}
	shuffle(r, t.start)
	var free []int
	for i, c := range t.start {
		if !c.key {
			free = append(free, i)
		}
	}
	own := map[string]string{}
	var after []string
	// take a column that nothing holds, now and then one that something does.
	take := func() *droppedColumn { return &t.start[free[r.IntN(len(free))]] }
	if r.IntN(3) == 0 {
		if c := take(); r.IntN(2) == 0 {
			own[c.name] += " unique"
			c.unique, c.held = true, true
		} else {
			other := take()
			columns := []string{c.name}
			if other != c {
				columns = append(columns, other.name)
				other.unique, other.held = true, true
			}
			c.unique, c.held = true, true
			after = append(after, "unique ("+strings.Join(columns, ", ")+")")
		}
	}
	for range 1 + r.IntN(3) {
		c := take()
		if c.refers || c.up || c.unique {
			continue
		}
		c.class, c.refers = "n", true
		switch n := r.IntN(8); {
		case n == 0:
			c.held = true
			after = append(after, "foreign key ("+c.name+") references hub (k)"+d.action())
		case n == 1 && len(t.key) == 1:
			c.refers, c.up = false, true
			own[c.name] += " references " + t.name + " (k)" + d.action()
		default:
			own[c.name] += " references hub (k)" + d.action()
		}
	}
	if len(t.key) == 1 && r.IntN(2) == 0 {
		own["k"] = " primary key"
	} else {
		after = append(after, "primary key ("+strings.Join(t.key, ", ")+")")
	}
	shuffle(r, after)
	var texts []string
	for _, c := range t.start {
		text := c.name + " " + d.typeOf(c.class)
		if !c.key && !c.refers && !c.up && !c.unique {
			text += d.pick("", "", " default "+d.constant(c.class), " not null default "+d.constant(c.class))
		}
		texts = append(texts, text+own[c.name])
	}
	s.setup = append(s.setup, "create table if not exists "+t.name+" ("+strings.Join(append(texts, after...), ", ")+") strict, without rowid")
	for i := range r.IntN(3) {
		name, columns := fmt.Sprint(t.name, "_", i), []string{take().name}
		if other := take().name; other != columns[0] && r.IntN(2) == 0 {
			columns = append(columns, other)
		}
		t.first[name] = columns
		s.setup = append(s.setup, "create index if not exists "+name+" on "+t.name+" ("+strings.Join(columns, d.pick(", ", " desc, "))+")")
	}
	t.again()
}

// again gives the table what it is created with.
func (t *droppedTable) again() {
	t.columns, t.freed, t.indexes = slices.Clone(t.start), nil, map[string][]string{}
	for name, columns := range t.first {
		t.indexes[name] = columns
	}
}

func (d dropDraw) typeOf(class string) string {
	return map[string]string{"n": "int", "r": "real", "s": "text", "b": "blob"}[class]
}

func (d dropDraw) action() string {
	return d.pick("", " on delete cascade", " on delete set null", " on delete set null")
}

// table is the name of the table, in one of its spellings.
func (d dropDraw) table() string {
	return d.pick(d.t.name, strings.ToLower(d.t.name), `"`+d.t.name+`"`)
}

// next call of the sequence.
func (s *dropSequence) next(r Rand) Call {
	if len(s.queue) > 0 {
		c := s.queue[0]
		s.queue = s.queue[1:]
		return c
	}
	d := s.drawing(r, s.tables[r.IntN(2)])
	switch n := r.IntN(52); {
	case n >= 48:
		return d.dropSeveral()
	case n < 11:
		return d.drop()
	case n < 15:
		return d.call(d.add())
	case n < 22:
		return d.call(d.insert(false))
	case n < 27:
		return d.call(d.update())
	case n < 30:
		return d.call(d.delete())
	case n < 32:
		return d.call("delete from hub where k = " + d.param(int64(1+r.IntN(6))))
	case n < 33:
		return d.call("insert into hub (k) values (" + d.param(int64(1+r.IntN(6))) + ") on conflict (k) do nothing")
	case n < 35:
		return d.index()
	case n < 36:
		d.t.again()
		s.queue = append(s.queue, batch(s.setup))
		return d.call("drop table if exists " + d.t.name)
	case n < 37:
		return batch(s.setup)
	}
	return d.call(d.read())
}

// drop a column: mostly one that nothing holds, now and then one of the key, one that is not there, or one
// that a constraint or an index holds. Half the time a column of the same name comes right after, and where an
// index holds the column the drop of the index and the drop again.
func (d dropDraw) drop() Call {
	t, r := d.t, d.r
	verb := "alter table " + d.table() + d.pick(" drop column ", " drop ", " DROP COLUMN ")
	switch n := r.IntN(24); {
	case n == 0:
		return d.call(verb + d.pick("nosuch", `"no ""such"""`, "rowid"))
	case n == 1:
		return d.call(verb + strings.ToUpper(d.pick(t.key...)))
	case n == 2 && len(t.freed) > 0:
		return d.call(verb + d.pick(t.freed...))
	case n == 3:
		// Of the table that the others reference.
		if r.IntN(4) == 0 {
			return d.call("alter table hub drop u")
		}
		d.s.queue = append(d.s.queue, Call{Src: "alter table hub add w " + d.pick("text default 'new'", "int not null default 7", "text"), Supported: true})
		return d.call("alter table hub drop column w")
	}
	var left []int
	for i, c := range t.columns {
		if !c.key && (!c.held || r.IntN(4) == 0) {
			left = append(left, i)
		}
	}
	if len(left) == 0 {
		// Only the key is left, or what its constraints hold.
		return d.call(d.add())
	}
	i := left[r.IntN(len(left))]
	c := t.columns[i]
	src := verb + d.spelled(c.name)
	if c.held {
		return d.call(src)
	}
	first := d.call(src)
	for _, name := range slices.Sorted(maps.Keys(t.indexes)) {
		if !slices.Contains(t.indexes[name], c.name) {
			continue
		}
		if len(d.s.queue) == 0 && r.IntN(4) == 0 {
			// The refusal alone.
			return first
		}
		delete(t.indexes, name)
		d.s.queue = append(d.s.queue, Call{Src: "drop index if exists " + name, Supported: true})
	}
	again := len(d.s.queue) > 0
	if again {
		d.s.queue = append(d.s.queue, Call{Src: src, Supported: true, Follows: "drop the indexes that hold the column"})
	}
	t.columns = slices.Delete(t.columns, i, i+1)
	t.freed = append(t.freed, c.name)
	if r.IntN(3) == 0 {
		// An index of the columns that are left, whose positions the drop moved.
		d.s.queue = append(d.s.queue, d.index())
	}
	if r.IntN(2) == 0 {
		add := d.add()
		if !again && r.IntN(3) == 0 {
			d.s.queue = append(d.s.queue, Call{Src: "select * from " + t.name, Query: true, Supported: true})
			return batch([]string{src, add})
		}
		d.s.queue = append(d.s.queue, Call{Src: add, Supported: true}, Call{Src: "select * from " + t.name, Query: true, Supported: true})
	}
	return first
}

// dropSeveral creates an index of the last but one of the columns that are left once it has dropped two others, which no index
// and no constraint holds, so that the drops mostly move its position, and then adds the second one again, of its type and without a default.
func (d dropDraw) dropSeveral() Call {
	t := d.t
	var left []droppedColumn
	for _, c := range t.columns {
		if !c.key && !c.held && !c.refers && !c.up && !slices.ContainsFunc(slices.Collect(maps.Values(t.indexes)), func(columns []string) bool { return slices.Contains(columns, c.name) }) {
			left = append(left, c)
		}
	}
	if len(left) < 2 {
		return d.call(d.add())
	}
	shuffle(d.r, left)
	var calls []Call
	index := t.name + "_3"
	if t.indexes[index] != nil {
		calls = append(calls, Call{Src: "drop index if exists " + index, Supported: true})
	}
	calls = append(calls, Call{Supported: true})
	created := len(calls) - 1
	for _, c := range left[:2] {
		calls = append(calls, Call{Src: "alter table " + t.name + " drop column " + c.name, Supported: true})
		t.columns = slices.DeleteFunc(t.columns, func(o droppedColumn) bool { return o.name == c.name })
	}
	t.freed = append(t.freed, left[0].name)
	// A column with another after it, if there is one.
	on := t.columns[max(len(t.columns)-2, 0)].name
	t.indexes[index] = []string{on}
	calls[created].Src = "create index if not exists " + index + " on " + t.name + " (" + on + ")"
	again := droppedColumn{name: left[1].name, class: left[1].class}
	t.columns = append(t.columns, again)
	calls = append(calls, Call{Src: "alter table " + t.name + " add column " + again.name + " " + d.typeOf(again.class), Supported: true}, Call{Src: "select * from " + t.name, Query: true, Supported: true})
	d.s.queue = append(d.s.queue, calls[1:]...)
	return calls[0]
}

// spelled is the name of a column in one of its spellings.
func (d dropDraw) spelled(name string) string {
	if strings.HasPrefix(name, `"`) {
		return name
	}
	return d.pick(name, name, strings.ToUpper(name), `"`+name+`"`)
}

// add a column, mostly with the name of one that was dropped, and of any type. It has no parameter.
func (d dropDraw) add() string {
	t, r := d.t, d.r
	name := ""
	for _, n := range droppedNames {
		if !slices.ContainsFunc(t.columns, func(c droppedColumn) bool { return c.name == n }) && (name == "" || r.IntN(3) == 0) {
			name = n
		}
	}
	if len(t.freed) > 0 && r.IntN(8) > 0 {
		name = t.freed[r.IntN(len(t.freed))]
	}
	if name == "" || r.IntN(24) == 0 {
		// A name that is there.
		return "alter table " + d.table() + " add column " + t.columns[r.IntN(len(t.columns))].name + " int"
	}
	c := droppedColumn{name: name, class: d.pick("n", "n", "s", "r", "b")}
	rest := ""
	switch n := r.IntN(16); {
	case n < 4:
	case n < 8:
		rest = " default " + d.constant(c.class)
	case n < 13:
		rest = " not null default " + d.constant(c.class)
	case n < 15:
		c.class, c.refers = "n", true
		rest = " references hub (k)" + d.action()
	default:
		// Only a table without rows takes it.
		rest = " not null"
	}
	t.freed = slices.DeleteFunc(t.freed, func(n string) bool { return n == name })
	t.columns = append(t.columns, c)
	return "alter table " + d.table() + d.pick(" add column ", " add ") + name + " " + d.typeOf(c.class) + rest
}

// index creates an index of columns that are there, or drops one.
func (d dropDraw) index() Call {
	t, r := d.t, d.r
	name := fmt.Sprint(t.name, "_", r.IntN(3))
	if t.indexes[name] != nil {
		delete(t.indexes, name)
		return d.call("drop index if exists " + name)
	}
	columns := []string{d.column().name}
	if other := d.column().name; other != columns[0] {
		columns = append(columns, other)
	}
	t.indexes[name] = columns
	return d.call("create index if not exists " + name + " on " + t.name + " (" + strings.Join(columns, d.pick(", ", " desc, ")) + ")")
}

// column that the table has, or now and then one that was dropped.
func (d dropDraw) column() droppedColumn {
	if len(d.t.freed) > 0 && d.r.IntN(16) == 0 {
		return droppedColumn{name: d.t.freed[d.r.IntN(len(d.t.freed))], class: "n"}
	}
	return d.t.columns[d.r.IntN(len(d.t.columns))]
}

// put a value for the column c: for a key and a foreign key one of the few keys, for a unique column one of
// many, and otherwise one of a few, those of a default among them.
func (d dropDraw) put(c droppedColumn) string {
	n := d.r.IntN(12)
	switch {
	case c.key && c.name == "l":
		return d.param(d.pick("x", "y"))
	case c.key:
		return d.param(int64(1 + n))
	case c.up && n < 6, n == 0:
		return "null"
	case c.refers, c.up:
		return d.param(int64(1 + d.r.IntN(6)))
	case c.unique && c.class == "n":
		return d.param(int64(d.r.IntN(200)))
	case n < 5:
		return strings.Trim(d.constant(c.class), "()")
	}
	switch c.class {
	case "n":
		return d.param(int64(d.r.IntN(9)))
	case "r":
		return d.param(float64(d.r.IntN(6)) / 2)
	case "b":
		return d.param([]byte{byte(d.r.IntN(3))})
	}
	return d.param(d.pick("dflt", "a", "B", ""))
}

// insert one to three rows: without a list, for every column, or with one that leaves some out, now and then
// with ON CONFLICT and with RETURNING. A row of the setup never fails for its key.
func (d dropDraw) insert(setup bool) string {
	t, r := d.t, d.r
	columns, list := t.columns, ""
	if r.IntN(3) > 0 {
		columns = slices.DeleteFunc(slices.Clone(columns), func(c droppedColumn) bool { return !c.key && r.IntN(3) == 0 })
		names := make([]string, len(columns))
		for i, c := range columns {
			names[i] = c.name
		}
		list = " (" + strings.Join(names, ", ") + ")"
	}
	rows := make([]string, []int{1, 1, 2, 3}[r.IntN(4)])
	for i := range rows {
		row := make([]string, len(columns))
		for j, c := range columns {
			row[j] = d.put(c)
		}
		rows[i] = "(" + strings.Join(row, ", ") + ")"
	}
	src := "insert into " + t.name + list + " values " + strings.Join(rows, ", ")
	key := " on conflict (" + strings.Join(t.key, ", ") + ") do "
	if setup {
		return src + key + "nothing"
	}
	switch c := d.column(); r.IntN(5) {
	case 0:
		src += key + "nothing"
	case 1, 2:
		if !c.key && !c.unique {
			src += key + "update set " + c.name + " = " + d.pick("excluded."+c.name, c.name)
		}
	}
	return src + d.returning()
}

// returning is a RETURNING clause, or nothing.
func (d dropDraw) returning() string {
	return d.pick("", "", "", " returning *", " returning "+d.t.key[0]+", "+d.column().name)
}

// where a column has a value, or a key is in a range.
func (d dropDraw) where() string {
	c := d.column()
	k := droppedColumn{name: "k", class: "n", key: true}
	switch d.r.IntN(6) {
	case 0:
		return " where " + c.name + d.pick(" is null", " is not null")
	case 1:
		return " where k" + d.pick(" = ", " > ", " <= ") + d.put(k)
	case 2:
		return " where k > " + d.put(k) + " and " + c.name + d.pick(" = ", " <> ") + d.put(c)
	}
	return " where " + c.name + d.pick(" = ", " = ", " <> ", " >= ") + d.put(c)
}

// delete rows. A table that references itself gives none of them, since the action of a row that the statement
// deleted sets the column of a later one to NULL before RETURNING gives it.
func (d dropDraw) delete() string {
	src := "delete from " + d.t.name + d.where()
	if slices.ContainsFunc(d.t.start, func(c droppedColumn) bool { return c.up }) {
		return src
	}
	return src + d.returning()
}

// update a column that is no key. One in a unique set changes in the rows of one key.
func (d dropDraw) update() string {
	c := d.column()
	if c.key {
		return d.delete()
	}
	src := "update " + d.t.name + " set " + c.name + " = "
	if c.class == "n" && !c.unique && !c.refers && !c.up && d.r.IntN(3) == 0 {
		src += c.name + " + " + d.param(int64(1))
	} else {
		src += d.put(c)
	}
	switch {
	case c.unique:
		src += " where k = " + d.put(droppedColumn{name: "k", key: true})
	case d.r.IntN(3) > 0:
		src += d.where()
	}
	return src + d.returning()
}

// read rows: every column, one, by it, in its order, and aggregates of it.
func (d dropDraw) read() string {
	t, c := d.t, d.column()
	key := strings.Join(t.key, ", ")
	switch d.r.IntN(7) {
	case 0, 1:
		return "select * from " + t.name
	case 2:
		return "select * from " + t.name + d.where()
	case 3:
		return "select " + c.name + ", k from " + t.name + d.where()
	case 4:
		by := c.name + d.pick("", " desc") + ", "
		if c.key {
			by = ""
		}
		return "select * from " + t.name + " order by " + by + key + d.pick("", " limit 3")
	case 5:
		return "select count(*), count(" + c.name + "), min(" + c.name + "), max(" + c.name + ") from " + t.name
	}
	return "select " + c.name + ", count(*) from " + t.name + " group by " + c.name + " order by " + c.name
}
