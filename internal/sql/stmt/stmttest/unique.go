package stmttest

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// uniqueSequence draws the calls of [Profile.Uniques]: statements on two tables with one to three sets of
// unique columns each beside the primary key, of one column and of several, some of which share a column.
// A set is a constraint, declared before or after the key, or a unique index. The unique columns hold few
// values and some NULLs, so that many writes meet a row that has their values. The setup comes again now and
// then, since a transaction can roll back any part of it, and a unique index can be dropped.
type uniqueSequence struct {
	tables [2]uniqueTable
	setup  []string
	// indexes are the names of the indexes that the setup creates, and of those of the constraints.
	indexes []string
	// queue holds the calls that come next.
	queue []Call
}

// uniqueTable is a table of a [uniqueSequence]: the integers k, a, b, and n, the text c, and now and then
// the integer l, which is then in the key after k. The column n is in no unique set.
type uniqueTable struct {
	name    string
	columns []string
	key     []string
	// sets are the unique sets of columns beside the key, and made the unique indexes among them, by name.
	sets [][]string
	made map[string][]string
	// notNull are the columns outside the key that take no NULL.
	notNull []string
}

func (t uniqueTable) keyText() string { return strings.Join(t.key, ", ") }

func (t uniqueTable) isText(name string) bool { return name == "c" }

// newUniqueSequence draws the tables, their unique sets, indexes, and rows.
func newUniqueSequence(r Rand) *uniqueSequence {
	s := &uniqueSequence{}
	for i, name := range []string{"users", "seats"} {
		s.tables[i] = s.table(r, name)
	}
	for i, t := range s.tables {
		d := &uniqueDraw{r: r, s: s, t: t}
		for n := range []int{7, 5}[i] {
			var values []string
			for _, name := range t.columns {
				if name == "k" {
					// So that most of the rows stay, whatever their unique values.
					values = append(values, fmt.Sprint(n+1))
					continue
				}
				values = append(values, valueSQL(d.draw(name)))
			}
			s.setup = append(s.setup, "insert into "+t.name+" values ("+strings.Join(values, ", ")+") on conflict do nothing")
		}
	}
	for _, src := range s.setup {
		s.queue = append(s.queue, Call{Src: src, Supported: true})
	}
	return s
}

// table draws the table of the name, and writes the statements that create it and its indexes.
func (s *uniqueSequence) table(r Rand, name string) uniqueTable {
	t := uniqueTable{name: name, key: []string{"k"}, columns: []string{"k", "a", "b", "c", "n"}, made: map[string][]string{}}
	pool := [][]string{{"a"}, {"a"}, {"b"}, {"c"}, {"a", "b"}, {"b", "c"}, {"c", "a"}, {"b", "k"}, {"a", "b", "c"}}
	if r.IntN(3) == 0 {
		t.key, t.columns = []string{"k", "l"}, append(t.columns, "l")
		pool = append(pool, []string{"l", "a"})
	}
	shuffle(r, t.columns)
	shuffle(r, pool)
	sets := 1 + r.IntN(3)
	for _, set := range pool {
		if len(t.sets) < sets && !slices.ContainsFunc(t.sets, func(other []string) bool { return slices.Equal(other, set) }) {
			t.sets = append(t.sets, set)
		}
	}
	for _, name := range []string{"a", "b"} {
		if r.IntN(5) == 0 {
			t.notNull = append(t.notNull, name)
		}
	}
	// own are the constraints on a column, by its name, and after those after the columns.
	own := map[string]string{}
	var after []string
	if len(t.key) == 1 && r.IntN(2) == 0 {
		own["k"] = " primary key"
	} else {
		after = append(after, "primary key ("+t.keyText()+")")
	}
	var indexes []string
	constraints := 1
	for i, set := range t.sets {
		switch columns := strings.Join(set, ", "); {
		case r.IntN(5) < 2:
			index := fmt.Sprint(t.name, "_u", i)
			t.made[index] = set
			s.indexes = append(s.indexes, index)
			indexes = append(indexes, "create unique index if not exists "+index+" on "+t.name+" ("+columns+")")
		case len(set) == 1 && r.IntN(2) == 0:
			own[set[0]] = " unique"
			constraints++
		default:
			after = append(after, "unique ("+columns+")")
			constraints++
		}
	}
	for n := range constraints {
		s.indexes = append(s.indexes, fmt.Sprint("sqlite_autoindex_", t.name, "_", n+1))
	}
	// An index that is not unique, whose order an update can follow.
	if r.IntN(4) > 0 {
		index := t.name + "_n"
		s.indexes = append(s.indexes, index)
		indexes = append(indexes, "create index if not exists "+index+" on "+t.name+" ("+[]string{"n", "n desc", "n, c desc", "n, b"}[r.IntN(4)]+")")
	}
	shuffle(r, after)
	shuffle(r, indexes)
	// SQLite makes the index of a key of one INTEGER column last, and that of one INT column in its place.
	key := r.IntN(2) == 0
	var texts []string
	for _, name := range t.columns {
		text := name + map[bool]string{true: " text", false: " int"}[t.isText(name)]
		if name == "k" && key {
			text = "k integer"
		}
		if slices.Contains(t.notNull, name) {
			text += " not null"
		}
		texts = append(texts, text+own[name])
	}
	s.setup = append(s.setup, "create table if not exists "+t.name+" ("+strings.Join(append(texts, after...), ", ")+") strict, without rowid")
	s.setup = append(s.setup, indexes...)
	return t
}

// next call: one from the queue, the setup again, a write, a change of the unique indexes, or a query.
func (s *uniqueSequence) next(r Rand) Call {
	if len(s.queue) > 0 {
		c := s.queue[0]
		s.queue = s.queue[1:]
		return c
	}
	d := &uniqueDraw{r: r, s: s, t: s.tables[[]int{0, 0, 1}[r.IntN(3)]]}
	switch n := r.IntN(42); {
	case n == 0:
		return batch(s.setup)
	case n < 2:
		return d.refused()
	case n < 14:
		return d.insert()
	case n < 23:
		return d.update()
	case n < 25:
		return d.delete()
	case n < 27:
		return d.swap()
	case n < 30:
		return d.chain()
	case n < 33:
		return d.index()
	}
	return d.query()
}

// uniqueDraw is a call as it is drawn, on the table t.
type uniqueDraw struct {
	r Rand
	s *uniqueSequence
	t uniqueTable
	// args are the arguments of the parameters so far, in the order of the text.
	args []any
}

func (d *uniqueDraw) pick(options ...string) string { return options[d.r.IntN(len(options))] }

// draw a value of the column of the name: one of a few, and NULL now and then where the column takes it.
func (d *uniqueDraw) draw(name string) any {
	switch {
	case !slices.Contains(d.t.key, name) && !slices.Contains(d.t.notNull, name) && d.r.IntN(5) == 0:
		return nil
	case d.t.isText(name):
		return d.pick("a", "b", "B", "c", "d", "")
	case name == "k":
		return int64(1 + d.r.IntN(8))
	case name == "n", name == "l":
		return int64(d.r.IntN(3))
	}
	return int64(1 + d.r.IntN(6))
}

func (d *uniqueDraw) written(v any) string {
	if d.r.IntN(2) == 0 {
		return valueSQL(v)
	}
	d.args = append(d.args, v)
	return "?"
}

// value of the column of the name, as a literal or a parameter, and never NULL if some.
func (d *uniqueDraw) value(name string, some bool) string {
	v := d.draw(name)
	for v == nil && some {
		v = d.draw(name)
	}
	return d.written(v)
}

// set is one of the unique sets of the table, the key among them.
func (d *uniqueDraw) set() []string {
	return append(slices.Clone(d.t.sets), d.t.key)[d.r.IntN(len(d.t.sets)+1)]
}

// unique is a column of a unique set other than the key, or k.
func (d *uniqueDraw) unique() string {
	set := d.t.sets[d.r.IntN(len(d.t.sets))]
	return set[d.r.IntN(len(set))]
}

// integer is a unique column of integers, or k.
func (d *uniqueDraw) integer() string {
	if name := d.unique(); !d.t.isText(name) {
		return name
	}
	return "k"
}

func (d *uniqueDraw) call(src string) Call { return Call{Src: src, Args: d.args, Supported: true} }

// returning turns the write into one that gives rows, now and then.
func (d *uniqueDraw) returning(c Call) Call {
	if d.r.IntN(5) == 0 {
		c.Src += " returning " + d.pick("*", d.t.keyText()+", a", "b, c, "+d.t.keyText())
		c.Query = true
	}
	return c
}

// insert one row or several, some of which have the unique values of another, and most with ON CONFLICT.
func (d *uniqueDraw) insert() Call {
	if set := d.t.sets[d.r.IntN(len(d.t.sets))]; !slices.Contains(set, "k") && d.r.IntN(5) == 0 {
		// Two rows that meet each other, and seldom one of the table: their k differ, so not for a set with it.
		k := 40 + 2*d.r.IntN(5)
		src := "insert into " + d.t.name + " values " + d.apart(k, set, nil) + ", " + d.apart(k+1, set, nil)
		return d.returning(d.call(src + d.pick("", "", " on conflict do nothing", " on conflict ("+strings.Join(set, ", ")+") do update set n = n + 1")))
	}
	names := slices.Clone(d.t.columns)
	src := "insert into " + d.t.name
	if d.r.IntN(3) == 0 {
		shuffle(d.r, names)
		src += " (" + strings.Join(names, ", ") + ")"
	}
	for n := range []int{1, 1, 2, 3}[d.r.IntN(4)] {
		src += []string{" values ", ", "}[min(n, 1)] + "("
		for i, name := range names {
			src += []string{"", ", "}[min(i, 1)] + d.value(name, false)
		}
		src += ")"
	}
	if d.r.IntN(5) > 1 {
		src += d.conflict()
	}
	return d.returning(d.call(src))
}

// conflict draws ON CONFLICT without a target, or with the columns of a unique set in any order, now and
// then with a column more or less, which SQLite refuses where no set has just those.
func (d *uniqueDraw) conflict() string {
	if d.r.IntN(4) == 0 {
		return " on conflict do nothing"
	}
	target := slices.Clone(d.set())
	shuffle(d.r, target)
	switch d.r.IntN(16) {
	case 0:
		if len(target) > 1 {
			target = target[1:]
		}
	case 1:
		target = append(target, "n")
	}
	src := " on conflict (" + strings.Join(target, ", ") + ") do "
	if d.r.IntN(3) == 0 {
		return src + "nothing"
	}
	// The columns that DO UPDATE may set, a unique one that is not of the target among them.
	var others []string
	for _, name := range d.t.columns {
		if !slices.Contains(target, name) {
			others = append(others, name)
		}
	}
	shuffle(d.r, others)
	var sets []string
	for _, name := range others[:1+d.r.IntN(min(2, len(others)))] {
		value := "excluded." + name
		if !d.t.isText(name) {
			value = d.pick(value, name+" + 1", value)
		}
		sets = append(sets, name+" = "+value)
	}
	src += "update set " + strings.Join(sets, ", ")
	if d.r.IntN(4) == 0 {
		src += " where " + d.pick("n > 0", "k = excluded.k", "a is null")
	}
	return src
}

// update a unique column, shift the integers of one, set the key and a unique column together, or other
// columns.
func (d *uniqueDraw) update() Call {
	src := "update " + d.t.name + " set "
	where := d.r.IntN(4) > 0
	switch d.r.IntN(12) {
	case 0, 1, 2:
		name := d.unique()
		src += name + " = " + d.value(name, false)
	case 3, 4, 5, 6:
		name := d.integer()
		src += name + " = " + name + d.pick(" + 1", " - 1", " + 1", " * -1", " + 10")
	case 7:
		name := d.unique()
		for name == "k" {
			name = d.unique()
		}
		src += name + " = " + d.value(name, false) + ", k = k + " + d.pick("1", "8", "0")
	case 8:
		src += "a = b, b = a"
	case 9:
		src += "a = n"
	case 10:
		src += "k = " + d.value("k", false)
	default:
		src += "n = " + d.pick("n + 1", "k", "null")
	}
	if where {
		src += " where " + d.conditions()
	}
	return d.returning(d.call(src))
}

func (d *uniqueDraw) delete() Call {
	return d.returning(d.call("delete from " + d.t.name + " where " + d.conditions()))
}

// conditions of a WHERE: on every column of a unique set, on its first ones and a range of the next, on n, on
// a range of the key, or on NULL.
func (d *uniqueDraw) conditions() string {
	set := d.set()
	var cs []string
	switch d.r.IntN(8) {
	case 0, 1:
		for _, name := range set {
			cs = append(cs, name+" = "+d.value(name, true))
		}
	case 2:
		for _, name := range set[:len(set)-1] {
			cs = append(cs, name+" = "+d.value(name, true))
		}
		last := set[len(set)-1]
		cs = append(cs, last+d.pick(" > ", " >= ", " < ", " <= ")+d.value(last, true))
	case 3, 4:
		cs = append(cs, "n "+d.pick("= ", "= ", "> ", "< ")+d.value("n", true))
	case 5:
		cs = append(cs, "n = "+d.value("n", true), set[0]+d.pick(" > ", " < ")+d.value(set[0], true))
	case 6:
		cs = append(cs, "k "+d.pick("> ", "< ")+d.value("k", true))
	default:
		cs = append(cs, d.unique()+d.pick(" is null", " is not null"))
	}
	return strings.Join(cs, " and ")
}

// swap is a text of several statements that moves unique values between rows: two rows that change theirs
// through a value that no row has, a delete and an insert of its values, a shift in two updates, as the
// advice of an update that meets its own rows gives it, and an insert of values that a delete before it freed.
func (d *uniqueDraw) swap() Call {
	t := d.t
	var srcs []string
	name := d.unique()
	free := map[bool]string{true: "'free'", false: "-9"}[t.isText(name)]
	x, y := valueSQL(d.some(name)), valueSQL(d.some(name))
	row := func(name, value string) string {
		var values []string
		for _, column := range t.columns {
			if column == name {
				values = append(values, value)
				continue
			}
			values = append(values, valueSQL(d.draw(column)))
		}
		return "(" + strings.Join(values, ", ") + ")"
	}
	switch d.r.IntN(5) {
	case 0, 1:
		set := func(to, from string) string {
			return "update " + t.name + " set " + name + " = " + to + " where " + name + " = " + from
		}
		srcs = []string{set(free, x), set(x, y), set(y, free)}
	case 2:
		srcs = []string{"delete from " + t.name + " where " + name + " = " + x, "insert into " + t.name + " values " + row(name, x)}
	case 3:
		name := d.integer()
		srcs = []string{"update " + t.name + " set " + name + " = -1 - (" + name + " + 1)", "update " + t.name + " set " + name + " = -1 - " + name + " where " + name + " < 0"}
	default:
		srcs = []string{"insert into " + t.name + " values " + row(name, x) + " on conflict do nothing",
			"delete from " + t.name + " where " + name + " = " + x, "insert into " + t.name + " values " + row(name, x) + " on conflict do nothing"}
	}
	return batch(srcs)
}

// chain draws an update that gives each of two rows the unique values of the next, so that it fails in one
// order of the two and succeeds in the other. An index on n, if the table has one, gives them in an order that
// can be another than that of the key. The text inserts the rows before it, and deletes them after it and, for
// a text that ended at the update, before.
func (d *uniqueDraw) chain() Call {
	t := d.t
	// The set whose values collide, and its column that the update sets: without a column of the key, and
	// with no other set of the columns that both rows have the same values of, l among them.
	var set []string
	name := ""
	for _, s := range t.sets {
		for _, column := range s {
			inKey := slices.ContainsFunc(s, func(name string) bool { return slices.Contains(t.key, name) })
			same := slices.ContainsFunc(t.sets, func(other []string) bool {
				return !slices.ContainsFunc(other, func(name string) bool { return name == column || name != "l" && !slices.Contains(s, name) })
			})
			if !inKey && !same && !t.isText(column) {
				set, name = s, column
			}
		}
	}
	if name == "" {
		return d.swap()
	}
	n := d.r.IntN(2)
	var rows []string
	for i := range 2 {
		rows = append(rows, d.apart(31+i, set, map[string]string{name: fmt.Sprint(41 + i), "n": fmt.Sprint(7 + (i+n)%2)}))
	}
	src := "update " + t.name + " set " + name + " = " + name + d.pick(" + 1", " - 1") + " where n " + d.pick("> 6", ">= 7")
	insert := "insert into " + t.name + " values " + strings.Join(rows, ", ") + " on conflict do nothing"
	remove := "delete from " + t.name + " where n > 6"
	return batch([]string{remove, insert, src, remove})
}

// apart is a row under the key k that shares unique values only with others of the function: those of the
// columns of set, which are the same in each of them. The values of written stand as they are.
func (d *uniqueDraw) apart(k int, set []string, written map[string]string) string {
	var values []string
	for _, name := range d.t.columns {
		value, ok := written[name]
		switch {
		case ok:
		case name == "k":
			value = fmt.Sprint(k)
		case name == "l", name == "n":
			value = "0"
		case slices.Contains(set, name):
			value = map[bool]string{true: "'e'", false: "50"}[d.t.isText(name)]
		case slices.Contains(d.t.notNull, name):
			value = fmt.Sprint(20 + k)
		default:
			value = "null"
		}
		values = append(values, value)
	}
	return "(" + strings.Join(values, ", ") + ")"
}

// some value of the column of the name that is not NULL.
func (d *uniqueDraw) some(name string) any {
	v := d.draw(name)
	for v == nil {
		v = d.draw(name)
	}
	return v
}

// index drops a unique index, creates it again, which fails where two rows have its values, or creates
// one that is not in the setup and drops it; and now and then drops the index of a constraint, which SQLite
// refuses.
func (d *uniqueDraw) index() Call {
	name := d.pick(d.t.name+"_x", d.t.name+"_x", d.t.name+"_y")
	set := [][]string{{"n"}, {"a", "n"}, {"n", "c"}, {"b"}, {"c"}}[d.r.IntN(5)]
	if made := slices.Sorted(maps.Keys(d.t.made)); len(made) > 0 && d.r.IntN(2) == 0 {
		name = made[d.r.IntN(len(made))]
		set = d.t.made[name]
	}
	drop := func() Call { return d.call("drop index " + d.pick("if exists ", "if exists ", "") + name) }
	switch d.r.IntN(8) {
	case 0, 1:
		return drop()
	case 2:
		return d.call("drop index " + d.pick("", "if exists ") + "sqlite_autoindex_" + d.t.name + "_" + d.pick("1", "2", "9"))
	}
	c := d.call("create unique index " + d.pick("if not exists ", "if not exists ", "") + name + " on " + d.t.name + " (" + strings.Join(set, ", ") + ")")
	if name != d.t.name+"_x" || d.r.IntN(2) == 0 {
		return c
	}
	for _, draw := range []func() Call{d.insert, d.update, drop} {
		d.args = nil
		d.s.queue = append(d.s.queue, draw())
	}
	return c
}

// query of the table, or a join by a unique column.
func (d *uniqueDraw) query() Call {
	t := d.t
	ask := func(src string) Call {
		c := d.call(src)
		c.Query = true
		return c
	}
	set := d.set()
	columns := strings.Join(set, ", ")
	from := " from " + t.name
	where := func() string {
		if d.r.IntN(3) == 0 {
			return ""
		}
		return " where " + d.conditions()
	}
	switch d.r.IntN(8) {
	case 0:
		// The rows that share a unique value, of which there are none but those with a NULL.
		return ask("select " + columns + ", count(*)" + from + " group by " + columns + " having count(*) > 1 order by " + columns)
	case 1, 2:
		other := d.s.tables[0]
		if other.name == t.name {
			other = d.s.tables[1]
		}
		inner := other.sets[d.r.IntN(len(other.sets))]
		var on []string
		for i, name := range inner {
			if i > 0 && d.r.IntN(3) == 0 {
				break
			}
			column := d.pick("a", "b", "k", "n")
			if other.isText(name) {
				column = "c"
			}
			on = append(on, "q."+name+" = p."+column)
		}
		src := "select p.k, q.*" + from + " as p " + d.pick("join", "left join") + " " + other.name + " as q on " + strings.Join(on, " and ")
		order := "p." + strings.Join(t.key, ", p.") + ", q." + strings.Join(other.key, ", q.")
		return ask(src + d.pick("", " order by "+order))
	case 3:
		return ask("select " + d.pick("count(*)", "min("+set[0]+"), max("+set[0]+")", "count(distinct "+set[0]+")") + from + where())
	case 4:
		return ask("select distinct " + columns + from + where() + " order by " + columns)
	}
	src := "select " + d.pick("*", columns, t.keyText()+", c") + from + where()
	switch d.r.IntN(4) {
	case 0:
	case 1:
		src += " order by " + strings.Join(set, d.pick(", ", " desc, "))
	default:
		var rest []string
		for _, name := range t.key {
			if !slices.Contains(set, name) {
				rest = append(rest, name)
			}
		}
		src += " order by " + strings.Join(append(slices.Clone(set), rest...), ", ") + d.pick("", " desc") + d.pick("", " limit 3")
	}
	return ask(src)
}

// refused draws a statement that s4ql refuses with advice, and puts the calls that follow the advice in the
// queue.
func (d *uniqueDraw) refused() Call {
	t := d.t
	refuse := func(why, advice, src string) Call { return Call{Src: src, Refusal: why, Advice: advice} }
	then := func(why, src string) {
		d.s.queue = append(d.s.queue, Call{Src: src, Follows: why, Supported: true})
	}
	// create is a refused create table of others, whose statement in place of it is right.
	create := func(why, advice, wrong, right string) Call {
		const head, tail = "create table if not exists others (k int primary key, a int, b int", ") strict, without rowid"
		then(why, head+right+tail)
		d.s.queue = append(d.s.queue, Call{Src: "drop table if exists others", Supported: true})
		return refuse(why, advice, head+wrong+tail)
	}
	row := func() string {
		var values []string
		for _, name := range t.columns {
			values = append(values, valueSQL(d.draw(name)))
		}
		return "insert into " + t.name + " values (" + strings.Join(values, ", ") + ")"
	}
	switch d.r.IntN(7) {
	case 0:
		const why = "leave UNIQUE out on the key"
		return create(why, "leave it out, since the key is unique", ", unique (k)", "")
	case 1:
		const why = "leave a second UNIQUE out"
		return create(why, "leave it out, since it changes nothing", ", unique (a, b), unique (a, b)", ", unique (a, b)")
	case 2:
		const why = "leave DESC out of a UNIQUE"
		return create(why, "DESC in a UNIQUE; leave it out", ", unique (a desc, b)", ", unique (a, b)")
	case 3:
		const why = "leave the name of a UNIQUE out"
		return create(why, "leave it out, since a name changes nothing", ", constraint one unique (b)", ", unique (b)")
	case 4:
		const why = "name the target of DO UPDATE"
		src := row()
		then(why, src+" on conflict ("+t.keyText()+") do update set n = 1")
		return refuse(why, "name the columns of one key or constraint of uniqueness", src+" on conflict do update set n = 1")
	case 5:
		const why = "write one ON CONFLICT DO NOTHING"
		src := row()
		then(why, src+" on conflict do nothing")
		return refuse(why, "write one ON CONFLICT DO NOTHING if every clause does nothing", src+" on conflict ("+t.keyText()+") do nothing on conflict do nothing")
	}
	const why = "add the key to the ORDER BY of a unique column"
	d.s.queue = append(d.s.queue, Call{Src: "select * from " + t.name + " order by a, " + t.keyText() + " limit 2", Follows: why, Supported: true, Query: true})
	c := Call{Src: "select * from " + t.name + " order by a limit 2", Refusal: why, Advice: "such as its primary key " + t.keyText(), Supported: true, Query: true}
	if slices.Contains(t.notNull, "a") && slices.ContainsFunc(t.sets, func(set []string) bool { return slices.Equal(set, []string{"a"}) }) {
		// It runs, unless a is unique by an index that was dropped.
		c.Refusal, c.Advice = "", ""
	}
	return c
}

// UniqueSet is the columns of a table, by position, that no two of its rows have the same values in: those of
// its primary key, whose Index is "", of a constraint of uniqueness, or of a unique index.
type UniqueSet struct {
	Index   string
	Columns []int
}

// SetsUnique reports whether the update u of the table of the columns sets a column of one of the sets, so
// that the order in which its rows change can decide whether it fails.
func SetsUnique(u *stmt.Update, columns []TableColumn, sets []UniqueSet) bool {
	return slices.ContainsFunc(u.Set, func(a stmt.Assignment) bool {
		position := ColumnOf(columns, a.Column)
		return slices.ContainsFunc(sets, func(s UniqueSet) bool { return slices.Contains(s.Columns, position) })
	})
}

// UniqueWrite names what the write s of a table of the columns, whose unique sets are sets, does with those
// other than the key, or gives "" for another statement and for a table without one.
func UniqueWrite(s stmt.Statement, columns []TableColumn, sets []UniqueSet) string {
	var beside []UniqueSet
	for _, set := range sets {
		if set.Index != "" {
			beside = append(beside, set)
		}
	}
	if len(beside) == 0 {
		return ""
	}
	switch s := s.(type) {
	case *stmt.Insert:
		rows := map[bool]string{true: " of several rows"}[s.More != nil]
		if !s.Conflict.Present() {
			return "insert" + rows
		}
		if s.Conflict.Target == nil {
			return "do nothing without a target" + rows
		}
		on := "of no set"
		for _, set := range sets {
			if SameColumns(columns, s.Conflict.Target, set.Columns) {
				on = map[bool]string{true: "of the key", false: "of a unique set"}[set.Index == ""]
			}
		}
		return strings.ToLower(s.Conflict.Action.String()) + " on the columns " + on + rows
	case *stmt.Delete:
		return "delete"
	case *stmt.Update:
		what := "update of no unique column"
		key, other := SetsUnique(s, columns, sets[:1]), SetsUnique(s, columns, beside)
		switch {
		case key && other:
			what = "update of the key and of a unique column"
		case key:
			what = "update of the key"
		case other:
			what = "update of a unique column"
		}
		return what
	}
	return ""
}

// SameColumns reports whether the names are those of the columns at the positions, in any order.
func SameColumns(columns []TableColumn, names []stmt.Name, positions []int) bool {
	return len(names) == len(positions) && !slices.ContainsFunc(names, func(n stmt.Name) bool { return !slices.Contains(positions, ColumnOf(columns, n)) })
}
