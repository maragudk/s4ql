package stmttest

import (
	"fmt"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// keySequence draws the calls of [Profile.KeyColumns]: statements on two tables with a primary key of
// several columns, in an order that need not be that of the table, and on one with a key of one column that
// joins them. The columns of the keys hold few values, so that most rows share a part of their key with
// others, and the setup comes again now and then, since a transaction can roll back any part of it.
type keySequence struct {
	tables [3]keyTable
	setup  []string
	// indexes are the names of the indexes of the setup.
	indexes []string
	// indexed are the columns of the indexes of each table, by its name, as their statements write them.
	indexed map[string][]string
	// queue holds the calls that come next.
	queue []Call
	// lookups is set for a sequence of [Profile.Lookups], as [newLookupSequence] draws it.
	lookups bool
	// accesses is set for a sequence of [Profile.Accesses], as [newAccessSequence] draws it, which has lookups too.
	accesses bool
}

// keyTable is a table of a [keySequence].
type keyTable struct {
	name string
	// columns in the order of the table, and key the names of those of the key, in its order.
	columns []keyColumn
	key     []string
	// other is a column of integers outside the key that takes NULL, and text one of texts.
	other, text string
}

// part is the second column of the key, or the only one.
func (t keyTable) part() string { return t.key[min(1, len(t.key)-1)] }

type keyColumn struct {
	name string
	text bool
}

func (t keyTable) isText(name string) bool {
	return slices.ContainsFunc(t.columns, func(c keyColumn) bool { return c.name == name && c.text })
}

// create is the statement that creates the table: its key as a table constraint, or on its column.
func (t keyTable) create(key string) string {
	var columns []string
	for _, c := range t.columns {
		text := c.name + map[bool]string{true: " text", false: " int"}[c.text]
		if len(t.key) == 1 && t.key[0] == c.name {
			text += " primary key"
		}
		columns = append(columns, text)
	}
	if len(t.key) > 1 {
		columns = append(columns, "primary key ("+key+")")
	}
	return "create table if not exists " + t.name + " (" + strings.Join(columns, ", ") + ") strict, without rowid"
}

// newKeySequence draws the tables: the columns of each key and their order, the order of the columns of
// each table, its rows, and its indexes.
func newKeySequence(r Rand) *keySequence {
	s := &keySequence{indexed: map[string][]string{}}
	lines := keyTable{name: "lines", key: []string{"a", "b"}, other: "v", text: "w",
		columns: []keyColumn{{"a", false}, {"b", r.IntN(2) == 0}, {"v", false}, {"w", true}}}
	if r.IntN(3) > 0 {
		lines.key = append(lines.key, "c")
		lines.columns = append(lines.columns, keyColumn{"c", r.IntN(3) == 0})
	}
	links := keyTable{name: "links", key: []string{"x", "y"}, other: "v", text: "w",
		columns: []keyColumn{{"x", false}, {"y", r.IntN(3) == 0}, {"v", false}, {"w", true}}}
	owners := keyTable{name: "owners", key: []string{"k"}, other: "v", text: "w", columns: []keyColumn{{"k", false}, {"v", false}, {"w", true}}}
	s.tables = [3]keyTable{lines, links, owners}
	for i := range s.tables {
		t := &s.tables[i]
		shuffle(r, t.columns)
		shuffle(r, t.key)
		s.setup = append(s.setup, t.create(strings.Join(t.key, ", ")))
	}
	for _, t := range s.tables[:2] {
		if r.IntN(2) == 0 {
			columns := []string{t.other, t.other + " desc", t.other + ", " + t.key[1], t.other + ", " + t.key[1] + " desc", t.key[1]}
			s.index(t.name+"_v", t.name, columns[r.IntN(len(columns))])
		}
	}
	if r.IntN(3) == 0 {
		s.index("lines_w", "lines", "w, v")
	}
	for _, t := range s.tables {
		d := &keyDraw{r: r, s: s, t: t}
		for range []int{12, 9, 5}[slices.Index([]string{"lines", "links", "owners"}, t.name)] {
			var values []string
			for _, c := range t.columns {
				values = append(values, d.literal(c.name))
			}
			s.setup = append(s.setup, "insert into "+t.name+" values ("+strings.Join(values, ", ")+") on conflict ("+strings.Join(t.key, ", ")+") do nothing")
		}
	}
	for _, src := range s.setup {
		s.queue = append(s.queue, Call{Src: src, Supported: true})
	}
	return s
}

func (s *keySequence) index(name, table, columns string) {
	s.indexes = append(s.indexes, name)
	s.indexed[table] = append(s.indexed[table], columns)
	s.setup = append(s.setup, "create index if not exists "+name+" on "+table+" ("+columns+")")
}

// next call: one from the queue, the setup again, a write, or a query.
func (s *keySequence) next(r Rand) Call {
	if len(s.queue) > 0 {
		c := s.queue[0]
		s.queue = s.queue[1:]
		return c
	}
	if s.accesses {
		return s.access(r)
	}
	if s.lookups {
		return s.lookup(r)
	}
	d := &keyDraw{r: r, s: s, t: s.tables[[]int{0, 0, 0, 1, 1}[r.IntN(5)]]}
	switch n := r.IntN(40); {
	case n == 0:
		return batch(s.setup)
	case n < 3:
		return d.refused()
	case n < 10:
		return d.insert()
	case n < 15:
		return d.update()
	case n < 17:
		return d.delete()
	case n < 26:
		return d.join()
	}
	return d.query()
}

// gathered gives the statements with the rows of the inserts that follow each other into one table, each an insert of one row that
// ends in ON CONFLICT, in one insert, so that the setup of a sequence takes few of the calls of a run.
func gathered(srcs []string) []string {
	var together []string
	parts := func(src string) (head, row, tail string, ok bool) {
		head, row, ok = strings.Cut(src, " values (")
		at := strings.LastIndex(row, ") on conflict ")
		if !ok || at < 0 || !strings.HasPrefix(head, "insert into ") {
			return "", "", "", false
		}
		return head, row[:at], row[at:], true
	}
	before, end := "", ""
	for _, src := range srcs {
		head, row, tail, ok := parts(src)
		if last := len(together) - 1; ok && head == before && tail == end {
			together[last] = strings.TrimSuffix(together[last], tail) + "), (" + row + tail
		} else {
			together = append(together, src)
		}
		before, end = head, tail
	}
	return together
}

// opening gives the calls that run the setup of a sequence, whose statements change nothing when they run again. Callers that start
// together take the first calls of a sequence before the first of them is done, and a call can fail for want of the lease, pass its
// time limit, or be one of a transaction that only reads or is rolled back. So each call has the whole setup, and there are several.
func opening(setup []string) []Call {
	return slices.Repeat([]Call{batch(setup)}, 5)
}

// batch runs the statements in one text.
func batch(srcs []string) Call {
	c := Call{Src: strings.Join(srcs, "; "), Statements: len(srcs), Each: true}
	for range srcs {
		c.Supports = append(c.Supports, true)
	}
	return c
}

// keyDraw is a call as it is drawn, on the table t.
type keyDraw struct {
	r Rand
	s *keySequence
	t keyTable
	// args are the arguments of the parameters so far, in the order of the text.
	args []any
	// where draws the conditions of a WHERE, on the table t with the prefix ref, in place of
	// [keyDraw.conditions], and of every join, where it is not nil.
	where func(ref string) string
}

func (d *keyDraw) pick(options ...string) string { return options[d.r.IntN(len(options))] }

// draw a value of the column of the name: one of a few, and NULL now and then outside the key.
func (d *keyDraw) draw(name string) any {
	inKey := slices.Contains(d.t.key, name)
	switch {
	case !inKey && d.r.IntN(5) == 0:
		return nil
	case d.t.isText(name):
		return d.pick("a", "a", "b", "B", "c", "")
	case !inKey:
		return int64(d.r.IntN(4))
	}
	return int64(1 + d.r.IntN(4))
}

func (d *keyDraw) literal(name string) string { return valueSQL(d.draw(name)) }

// value of the column of the name, as a literal or a parameter.
func (d *keyDraw) value(name string) string { return d.written(d.draw(name)) }

func (d *keyDraw) written(v any) string {
	if d.r.IntN(2) == 0 {
		return valueSQL(v)
	}
	d.args = append(d.args, v)
	return "?"
}

func (d *keyDraw) call(src string) Call { return Call{Src: src, Args: d.args, Supported: true} }

// returning turns the write into one that gives rows, now and then.
func (d *keyDraw) returning(c Call) Call {
	if d.r.IntN(4) == 0 {
		c.Src += " returning " + d.pick("*", d.t.part()+", "+d.t.key[0], d.t.other+", "+strings.Join(d.t.key, ", "))
		c.Query = true
	}
	return c
}

// insert one row or several, some with a key that a row has, and most with ON CONFLICT.
func (d *keyDraw) insert() Call {
	names := make([]string, len(d.t.columns))
	for i, c := range d.t.columns {
		names[i] = c.name
	}
	src := "insert into " + d.t.name
	if d.r.IntN(2) == 0 {
		shuffle(d.r, names)
		if d.r.IntN(8) == 0 {
			// Any column, one of the key too.
			names = names[1:]
		}
		src += " (" + strings.Join(names, ", ") + ")"
	}
	rows, null := []int{1, 1, 2, 3}[d.r.IntN(4)], -1
	if d.r.IntN(6) == 0 {
		// One value of a row, of a column of the key more often than not.
		if null = d.r.IntN(rows * len(names)); d.r.IntN(2) == 0 {
			part := d.t.key[d.r.IntN(len(d.t.key))]
			null = max(slices.Index(names, part), 0) + null/len(names)*len(names)
		}
	}
	for n := range rows {
		src += []string{" values ", ", "}[min(n, 1)] + "("
		for i, name := range names {
			src += []string{"", ", "}[min(i, 1)]
			if n*len(names)+i == null {
				src += d.written(nil)
				continue
			}
			src += d.value(name)
		}
		src += ")"
	}
	if d.r.IntN(4) > 0 {
		src += d.conflict()
	}
	return d.returning(d.call(src))
}

// conflict draws ON CONFLICT with the columns of the key in any order or, now and then, with others.
func (d *keyDraw) conflict() string {
	target := slices.Clone(d.t.key)
	shuffle(d.r, target)
	switch d.r.IntN(14) {
	case 0:
		target = target[1:]
	case 1:
		target[0] = d.t.other
	case 2:
		target = append(target, d.t.text)
	}
	src := " on conflict (" + strings.Join(target, ", ") + ") do "
	if d.r.IntN(3) == 0 {
		return src + "nothing"
	}
	if slices.Contains(target, d.t.other) {
		return src + "update set " + d.t.text + " = 'u'"
	}
	src += "update set " + d.t.other + " = " + d.pick("excluded."+d.t.other, d.t.other+" + 1", "excluded."+d.integer())
	if d.r.IntN(3) == 0 && !slices.Contains(target, d.t.text) {
		src += ", " + d.t.text + " = excluded." + d.t.text
	}
	if d.r.IntN(3) == 0 {
		src += " where " + d.pick(d.t.other+" > 1", d.t.key[1]+" = excluded."+d.t.key[1], d.t.other+" is null")
	}
	return src
}

// integer is a column of the key that holds integers.
func (d *keyDraw) integer() string {
	return map[string]string{"lines": "a", "links": "x", "owners": "k"}[d.t.name]
}

// update other columns, one column of the key, or all of them.
func (d *keyDraw) update() Call {
	src := "update " + d.t.name + " set "
	part := d.t.key[d.r.IntN(len(d.t.key))]
	switch d.r.IntN(8) {
	case 0, 1, 2:
		src += d.t.other + " = " + d.pick(d.t.other+" + 1", d.integer(), "null", "7")
	case 3:
		src += part + " = " + d.value(part)
	case 4:
		if d.r.IntN(3) == 0 {
			src += part + " = null"
			break
		}
		src += part + " = " + d.value(part)
	case 5:
		src += d.integer() + " = " + d.integer() + d.pick(" + 1", " - 1", " + 10", " * -1")
	case 6:
		var sets []string
		for _, name := range d.t.key {
			sets = append(sets, name+" = "+d.value(name))
		}
		src += strings.Join(sets, ", ")
	default:
		src += part + " = " + d.value(part) + ", " + d.t.other + " = " + d.integer()
	}
	if d.r.IntN(6) > 0 {
		src += " where " + d.conditions("")
	}
	return d.returning(d.call(src))
}

func (d *keyDraw) delete() Call {
	return d.returning(d.call("delete from " + d.t.name + " where " + d.conditions("")))
}

// conditions of a WHERE on the table t, whose columns have the prefix ref: on every column of the key, on a
// leading part of it, on such a part and a range of the next column, on others, and between.
func (d *keyDraw) conditions(ref string) string {
	if d.where != nil {
		return d.where(ref)
	}
	key := d.t.key
	equal := func(name string) string {
		if d.r.IntN(4) == 0 {
			return d.value0(name) + " = " + ref + name
		}
		return ref + name + " = " + d.value0(name)
	}
	bound := func(name string) string {
		return ref + name + d.pick(" > ", " >= ", " < ", " <= ") + d.value0(name)
	}
	var cs []string
	switch d.r.IntN(12) {
	case 0, 1, 2:
		for _, name := range key {
			cs = append(cs, equal(name))
		}
	case 3, 4:
		for _, name := range key[:1+d.r.IntN(len(key)-1)] {
			cs = append(cs, equal(name))
		}
	case 5, 6, 7:
		n := 1 + d.r.IntN(len(key)-1)
		for _, name := range key[:n] {
			cs = append(cs, equal(name))
		}
		for range 1 + d.r.IntN(2) {
			cs = append(cs, bound(key[n]))
		}
	case 8:
		cs = append(cs, bound(key[0]))
		if d.r.IntN(2) == 0 {
			cs = append(cs, equal(key[1]))
		}
	case 9:
		cs = append(cs, equal(key[len(key)-1]))
	case 10:
		cs = append(cs, ref+key[0]+" in ("+d.value0(key[0])+", "+d.value0(key[0])+")")
		if d.r.IntN(2) == 0 {
			cs = append(cs, equal(key[1]))
		}
	default:
		cs = append(cs, equal(d.t.other))
		if d.r.IntN(2) == 0 {
			cs = append(cs, equal(key[1]))
		}
	}
	if d.r.IntN(5) == 0 {
		cs = append(cs, ref+d.t.other+d.pick(" > 1", " is null", " is not null", " <> 2"))
	}
	return strings.Join(cs, " and ")
}

// value0 is [keyDraw.value], but never NULL, as a value of a condition.
func (d *keyDraw) value0(name string) string {
	v := d.draw(name)
	for v == nil {
		v = d.draw(name)
	}
	return d.written(v)
}

// down is a direction.
func (d *keyDraw) down() string { return d.pick("", "", " desc") }

// order of the rows of the key with the prefix ref: the key forward or backward, or with columns that go
// other ways, and now and then in another order.
func (d *keyDraw) order(ref string) []string {
	var terms []string
	way := d.down()
	key := slices.Clone(d.t.key)
	mixed := d.r.IntN(3) == 0
	if d.r.IntN(4) == 0 {
		shuffle(d.r, key)
	}
	for _, name := range key {
		if mixed {
			way = d.down()
		}
		terms = append(terms, ref+name+way)
	}
	return terms
}

// query of the table t.
func (d *keyDraw) query() Call {
	t := d.t
	where := func() string {
		if d.r.IntN(4) == 0 {
			return ""
		}
		return " where " + d.conditions("")
	}
	ask := func(src string) Call {
		c := d.call(src)
		c.Query = true
		return c
	}
	key := strings.Join(t.key, ", ")
	from := " from " + t.name
	limit := func() string {
		if d.r.IntN(3) > 0 {
			return ""
		}
		return fmt.Sprint(" limit ", d.r.IntN(5))
	}
	switch d.r.IntN(13) {
	case 0:
		// The rows of a group are side by side where the key holds them so.
		terms := slices.Clone(t.key[:1+d.r.IntN(len(t.key))])
		if d.r.IntN(3) == 0 {
			terms = []string{t.part()}
		}
		by := slices.Clone(terms)
		if d.r.IntN(2) == 0 {
			by[0] += " desc"
		}
		src := "select " + strings.Join(terms, ", ") + ", count(*), sum(" + t.other + ")" + from + where() + " group by " + strings.Join(terms, ", ")
		if d.r.IntN(3) == 0 {
			src += " having count(*) > 1"
		}
		if d.r.IntN(2) == 0 {
			src += " order by " + strings.Join(by, ", ") + limit()
		}
		return ask(src)
	case 1:
		return ask("select " + d.pick("count(*), min("+t.key[0]+"), max("+t.part()+")", "count("+t.other+"), sum("+d.integer()+")", "max("+t.key[0]+")") + from + where())
	case 2, 6:
		if d.r.IntN(3) == 0 {
			// Every row, of which several share the first column of the key.
			return ask("select distinct " + t.key[0] + from + " order by " + t.key[0] + d.down())
		}
		terms := t.key[:1+d.r.IntN(len(t.key))]
		if d.r.IntN(3) == 0 {
			terms = []string{t.key[0], t.other}
		}
		src := "select distinct " + strings.Join(terms, ", ") + from + where()
		return ask(src + " order by " + strings.Join(terms, d.pick(", ", " desc, ")) + limit())
	case 3:
		return ask("select count(distinct " + d.pick(t.key[0], t.part(), t.other) + ")" + from + where())
	case 4:
		// The highest row of a leading part of the key.
		return ask("select " + key + from + " where " + t.key[0] + " = (select max(" + t.key[0] + ") from " + t.name + d.pick("", " where "+t.other+" > 1") + ") order by " + strings.Join(d.order(""), ", ") + limit())
	case 5:
		// Rows before the row that fails.
		return ask("select " + key + ", 6 / " + t.other + " as n" + from + where() + " order by " + strings.Join(d.order(""), ", "))
	}
	src := "select " + d.pick("*", key, t.other+", "+key, t.text+", "+t.part()) + from + where()
	switch d.r.IntN(6) {
	case 0:
	case 1:
		src += " order by " + d.pick(t.other, t.text, t.part()) + d.down()
	case 2:
		src += " order by " + d.pick(t.other, t.text) + d.down() + ", " + strings.Join(d.order(""), ", ") + limit()
	default:
		src += " order by " + strings.Join(d.order(""), ", ") + limit()
	}
	return ask(src)
}

// join of two or three of the tables, of which each after the first is looked up by every column of its key or
// by a leading part, with values and columns of the tables before it.
func (d *keyDraw) join() Call {
	if d.where == nil && d.r.IntN(8) == 0 {
		return d.twins()
	}
	draws := [][]int{{0, 1}, {1, 0}, {2, 0}, {2, 1}, {0, 2}, {0, 0}, {1, 1}}
	if d.r.IntN(3) == 0 {
		draws = [][]int{{0, 1, 0}, {1, 0, 1}, {2, 0, 1}, {2, 1, 0}, {0, 2, 1}, {0, 1, 2}, {1, 1, 0}}
	}
	var tables []keyTable
	for _, i := range draws[d.r.IntN(len(draws))] {
		tables = append(tables, d.s.tables[i])
	}
	refs := []string{"p.", "q.", "r."}
	src := " from " + tables[0].name + " as p"
	for i, inner := range tables[1:] {
		q := refs[i+1]
		// supply gives a column of a table before it, or a value, for the column.
		supply := func(name string) string {
			if d.r.IntN(4) == 0 {
				i := *d
				i.t, i.args = inner, d.args
				v := i.value0(name)
				d.args = i.args
				return v
			}
			by := i
			if i > 0 && d.r.IntN(2) == 0 {
				by = 0
			}
			outer, p := tables[by], refs[by]
			if inner.isText(name) {
				for _, c := range outer.columns {
					if c.text && (slices.Contains(outer.key, c.name) || d.r.IntN(2) == 0) {
						return p + c.name
					}
				}
				return p + "w"
			}
			var options []string
			for _, c := range outer.columns {
				if !c.text {
					options = append(options, p+c.name)
				}
			}
			return d.pick(options...)
		}
		pins := len(inner.key)
		ranged := false
		if pins > 1 && d.r.IntN(5) < 3 {
			pins = 1 + d.r.IntN(pins-1)
			ranged = d.r.IntN(2) == 0
		}
		var on []string
		for _, name := range inner.key[:pins] {
			on = append(on, q+name+" = "+supply(name))
		}
		if ranged {
			on = append(on, q+inner.key[pins]+d.pick(" > ", " >= ", " < ", " <= ")+supply(inner.key[pins]))
		}
		if d.r.IntN(5) == 0 {
			on = append(on, d.pick(q+inner.other+" > 0", refs[i]+tables[i].other+" is not null"))
		}
		src += " " + d.pick("join", "join", "left join") + " " + inner.name + " as " + q[:1] + " on " + strings.Join(on, " and ")
	}
	outer, inner, q := tables[0], tables[len(tables)-1], refs[len(tables)-1]
	if d.where != nil {
		d.t = outer
		src += " where " + d.where("p.")
	} else if d.r.IntN(4) == 0 {
		src += " where " + d.pick("p."+outer.other+" > 0", "p."+outer.key[0]+" = "+valueSQL(d.keyed(outer, outer.key[0])), q+inner.key[0]+" is null", q+inner.key[0]+" is not null")
	}
	var list, order []string
	// ends are the places in order after the terms of each table but the last.
	var ends []int
	for i, t := range tables {
		o := *d
		o.t = t
		order = append(order, o.order(refs[i])...)
		if i < len(tables)-1 {
			ends = append(ends, len(order))
		}
		for _, name := range t.key {
			list = append(list, refs[i]+name)
		}
	}
	what := "select " + d.pick(strings.Join(list, ", "), strings.Join(list, ", ")+", "+q+inner.other, "*")
	switch d.r.IntN(8) {
	case 0:
		what = "select count(*), count(" + q + inner.key[0] + ")"
	case 1:
		what = "select p." + outer.key[0] + ", count(" + q + inner.key[0] + ")"
		src += " group by p." + outer.key[0] + " order by p." + outer.key[0] + d.down()
	case 2:
	case 3:
		src += " order by " + strings.Join(order[:ends[d.r.IntN(len(ends))]], ", ")
	default:
		src += " order by " + strings.Join(order, ", ")
		if d.r.IntN(3) == 0 {
			src += fmt.Sprint(" limit ", d.r.IntN(6))
		}
	}
	c := d.call(what + src)
	c.Query = true
	return c
}

// twins draws an inner join of a table with itself by the columns of its key, in the order of the key: a third by every column, so that
// each row finds itself alone, also where another row shares the first column of its key, and the others by the first column, so that
// each row finds every row that shares it.
func (d *keyDraw) twins() Call {
	t := d.s.tables[d.r.IntN(2)]
	var list, on, order, rest []string
	down, whole := d.pick("", " desc"), d.r.IntN(3) == 0
	for i, name := range t.key {
		list = append(list, "p."+name)
		order = append(order, "p."+name+down)
		if whole || i == 0 {
			on = append(on, "q."+name+" = p."+name)
			continue
		}
		rest = append(rest, "q."+name+down)
	}
	c := d.call("select " + strings.Join(list, ", ") + ", q." + d.pick(t.other, t.text, t.part()) + " from " + t.name + " as p join " + t.name + " as q on " + strings.Join(on, " and ") + " order by " + strings.Join(append(order, rest...), ", "))
	c.Query = true
	return c
}

// keyed draws a value of the column of the name of the table t.
func (d *keyDraw) keyed(t keyTable, name string) any {
	o := *d
	o.t = t
	return o.draw(name)
}

// refused draws a statement that s4ql refuses, and puts the calls that follow it in the queue.
func (d *keyDraw) refused() Call {
	t := d.t
	key := strings.Join(t.key, ", ")
	refuse := func(why, form, src string, supported, query bool) Call {
		return Call{Src: src, Refusal: why, Form: form, Supported: supported, Query: query}
	}
	then := func(why string, query bool, src string) {
		d.s.queue = append(d.s.queue, Call{Src: src, Follows: why, Supported: true, Query: query})
	}
	// other is the table of the statements that create one, which the next calls drop.
	other := t
	other.name = "others"
	create := func(why, form, wrong string) Call {
		then(why, false, other.create(key))
		d.s.queue = append(d.s.queue, Call{Src: "drop table if exists others", Supported: true})
		return refuse(why, form, wrong, false, false)
	}
	switch d.r.IntN(9) {
	case 0:
		const why = "leave DESC out of a PRIMARY KEY"
		return create(why, "DESC in a …", other.create(t.key[0]+" desc, "+strings.Join(t.key[1:], ", ")))
	case 1:
		const why = "leave ASC out of a PRIMARY KEY"
		return create(why, "ASC in a …", other.create(key+" asc"))
	case 2:
		const why = "name a column of a PRIMARY KEY once"
		return create(why, "column named twice in a PRIMARY KEY", other.create(key+", "+t.key[0]))
	case 3:
		const why = "leave a PRIMARY KEY unnamed"
		wrong := strings.Replace(other.create(key), "primary key (", "constraint pk primary key (", 1)
		return create(why, "CONSTRAINT name of a PRIMARY KEY", wrong)
	case 4:
		const why = "write ON CONFLICT in the INSERT"
		return create(why, "ON CONFLICT … in a …", strings.Replace(other.create(key), ")) strict", ") on conflict ignore) strict", 1))
	case 5:
		const why = "order by the whole key"
		then(why, true, "select * from "+t.name+" order by "+key+" limit 2")
		return refuse(why, "LIMIT without ORDER BY", "select * from "+t.name+" limit 2", true, true)
	case 6:
		const why = "add the rest of the key to the ORDER BY"
		rest := strings.Join(t.key[1:], ", ")
		then(why, true, "select * from "+t.name+" order by "+t.key[0]+", "+rest+" limit 2")
		return refuse(why, "LIMIT under an ORDER BY that can tie", "select * from "+t.name+" order by "+t.key[0]+" limit 2", true, true)
	}
	last := t.key[1]
	value := map[bool]string{true: "w", false: "k"}[t.isText(last)]
	src := "select k, " + key + " from owners as p join " + t.name + " as q on q." + last + " = p." + value + " order by k, " + key
	if d.r.IntN(2) == 0 || t.isText(last) {
		const why = followsIndex
		name := t.name + "_last"
		d.s.queue = append(d.s.queue, Call{Src: "create index if not exists " + name + " on " + t.name + " (" + last + ")", Supported: true})
		then(why, true, src)
		d.s.queue = append(d.s.queue, Call{Src: "drop index if exists " + name, Supported: true})
		return refuse(why, withoutLookup("join"), src, true, true)
	}
	// The key of owners, of one column, serves the lookup.
	const why = "write the tables in the other order"
	then(why, true, strings.Replace(src, "owners as p join "+t.name+" as q", t.name+" as q join owners as p", 1))
	return refuse(why, "join without a lookup on …", src, true, true)
}

// KeyWrite names what the write s of a table of the columns does with its primary key of several columns, or
// gives "" for another statement and for a key of one column.
func KeyWrite(s stmt.Statement, columns []TableColumn) string {
	key := KeyOf(columns)
	if len(key) < 2 {
		return ""
	}
	switch s := s.(type) {
	case *stmt.Insert:
		if s.Conflict.Present() {
			return "upsert"
		}
		return "insert"
	case *stmt.Delete:
		return "delete"
	case *stmt.Update:
		set := 0
		for _, position := range key {
			if slices.ContainsFunc(s.Set, func(a stmt.Assignment) bool { return ColumnOf(columns, a.Column) == position }) {
				set++
			}
		}
		if set == 0 {
			return "update of other columns than those of the key"
		}
		return fmt.Sprint("update of ", set, " of ", len(key), " columns of the key")
	}
	return ""
}

// Keyed reports whether s is a select of the profile [Keys] that [JoinModel] judges: every one of a table but
// those with DISTINCT, which [DistinctModel] and [CountDistinctModel] judge.
func Keyed(s stmt.Statement) bool {
	sel, ok := s.(*stmt.Select)
	return ok && sel.HasTable() && !sel.Distinct && !CountsDistinct(sel)
}

// keyed reports whether the model is of a select of one table without an OR or a LIKE, or of a join in which a
// primary key holds several columns.
func (m *JoinModel) keyed() bool {
	if m.one {
		return !HasFilter(m.q)
	}
	return slices.ContainsFunc(m.tables, func(t JoinTable) bool { return len(KeyOf(t.Columns)) > 1 })
}

// reads names how the access a to the table side reads its rows by the columns of a key, or "" for one that
// no key serves or that reads by an index.
func (m *JoinModel) reads(side int, a Access) string {
	key := KeyOf(m.tables[side].Columns)
	bounds := map[bool]string{true: " and a range"}[a.Lower != nil || a.Upper != nil]
	switch {
	case a.None:
		return "no row"
	case a.Index != "" && !a.Get:
		return "an index" + bounds
	case len(key) == 1:
		return "a key of one column"
	case a.Get:
		return "every column of the key"
	case len(a.Pins) > 0:
		return fmt.Sprint(len(a.Pins), " of ", len(key), " columns of the key", bounds)
	case bounds != "":
		return "a range of the first column of the key"
	}
	return "every row"
}

// keyKinds counts what the statement, which SQLite answered with the outcome o, reached of keys of several
// columns.
func (m *JoinModel) keyKinds(o JoinOutcome, count func(string)) error {
	what := map[bool]string{true: "left join", false: "inner join"}[m.matches()]
	switch {
	case m.one:
		what = "select"
	case len(m.tables) > 2:
		what = fmt.Sprint("join of ", len(m.tables), " tables")
	}
	if o.Err != "" {
		failure, _, _ := strings.Cut(o.Err, " in ")
		count(what + " that fails: " + failure)
		if len(o.Rows) > 0 {
			count(what + " with rows before its error")
		}
		return nil
	}
	if m.Empty || m.limit == 0 {
		count(what + " that is empty before it reads")
		return nil
	}
	if m.one {
		count(what + " by " + m.reads(0, m.Outer))
	}
	for i, l := range m.loops {
		count(what + " that looks up by " + m.reads(i+1, l.access))
	}
	rows := map[bool]string{true: "with rows", false: "without a row"}[len(o.Rows) > 0]
	switch {
	case m.grouped():
		order := map[bool]string{true: "a key gives", false: "are sorted"}
		if m.one && m.Outer.Index == "" && len(o.Rows) > 1 {
			count("groups that " + order[m.Outer.Delivered])
		} else {
			count(what + " with GROUP BY")
		}
	case m.aggregated():
		count(what + " with an aggregate")
	case m.Order == "" || len(o.Rows) < 2:
		count(what + " " + rows)
	default:
		order := m.Order + " order"
		if m.Order == "delivered" && m.directions(make([]bool, len(m.tables)))[0] {
			order += " backward"
		}
		if m.limit > 0 {
			order += " with LIMIT"
		}
		count(what + " in " + order)
	}
	if m.one || m.limit > 0 {
		return nil
	}
	if len(m.loops) > 1 {
		for i, l := range m.loops {
			if !l.Left {
				continue
			}
			n, err := m.unmatched(i + 1)
			if err != nil {
				return err
			}
			if n > 0 {
				count(what + ": earlier rows without a match")
			}
		}
		return nil
	}
	on := m.on()[0]
	// A lookup by a part of the key finds several rows for one, which a lookup by the whole key does not.
	var key []string
	for _, position := range KeyOf(m.tables[0].Columns) {
		key = append(key, "quote("+m.column(0, position)+")")
	}
	matched := append(m.read(), m.column(1, m.key(1))+" is not null")
	if !m.matches() {
		matched = m.texts((*joinCondition).inWhere)
	}
	n, err := m.number("count(*) - count(distinct "+strings.Join(key, " || ',' || ")+")", on, matched)
	if err != nil {
		return err
	}
	if n > 0 {
		count(what + ": several matches of one row by " + m.reads(1, m.loops[0].access))
	}
	if m.matches() {
		n, err := m.number("count(*)", on, append(m.read(), m.column(1, m.key(1))+" is null"))
		if err != nil {
			return err
		}
		if n > 0 {
			count("left row without a match")
		}
	}
	return nil
}
