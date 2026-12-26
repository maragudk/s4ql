package stmttest

import (
	"fmt"
	"slices"
	"strings"
)

// bodyJoinSequence draws the calls of [Profile.BodyJoins]: joins of common table expressions and subqueries in FROM with
// each other and with the tables teams and lines, writes to the two, and their setup again now and then. The columns hold few
// values and NULL, so that a row of one side has no match, one, and several, and h holds zeros, so that a division fails on
// some rows.
type bodyJoinSequence struct {
	setup []string
	// indexes are the names of the indexes of the setup.
	indexes []string
	// queue holds the setup, and the calls that follow the advice of a refusal.
	queue []Call
}

// newBodyJoinSequence draws the rows and the indexes of the tables.
func newBodyJoinSequence(r Rand) *bodyJoinSequence {
	pick := func(options ...string) string { return options[r.IntN(len(options))] }
	s := &bodyJoinSequence{setup: []string{
		"create table if not exists teams (k int primary key, g int, h int not null, s text) strict, without rowid",
		"create table if not exists lines (k int primary key, p int, g int, h int not null, s text) strict, without rowid",
	}}
	index := func(name, table, columns string) {
		s.setup = append(s.setup, fmt.Sprintf("create index if not exists %v on %v (%v)", name, table, columns))
		s.indexes = append(s.indexes, name)
	}
	index("teams_g", "teams", pick("g", "g, s", "g desc"))
	index("lines_p", "lines", pick("p", "p, h", "p desc, k desc"))
	index("lines_g", "lines", pick("g", "g desc, h", "g, k desc"))
	number := func() string { return pick("1", "1", "2", "2", "3", "4", "null") }
	text := func() string { return pick("'a'", "'a'", "'b'", "'B'", "null") }
	h := func() string { return pick("1", "1", "2", "3", "4", "-1", "2", "1", "3", "0") }
	for k := range 3 + r.IntN(4) {
		s.setup = append(s.setup, fmt.Sprintf("insert into teams values (%v, %v, %v, %v) on conflict (k) do nothing", k+1, number(), h(), text()))
	}
	for k := range 5 + r.IntN(6) {
		s.setup = append(s.setup, fmt.Sprintf("insert into lines values (%v, %v, %v, %v, %v) on conflict (k) do nothing", k+1, number(), number(), h(), text()))
	}
	for _, src := range s.setup {
		s.queue = append(s.queue, Call{Src: src, Supported: true})
	}
	return s
}

// next call: one of the queue, a join of a body, of which some join the children of a row, a write, or the setup.
func (s *bodyJoinSequence) next(r Rand) Call {
	if len(s.queue) > 0 {
		c := s.queue[0]
		s.queue = s.queue[1:]
		return c
	}
	switch r.IntN(25) {
	case 0:
		batch := Call{Src: strings.Join(s.setup, "; "), Statements: len(s.setup), Each: true}
		for range s.setup {
			batch.Supports = append(batch.Supports, true)
		}
		return batch
	case 1, 2:
		return s.write(r)
	case 3, 4:
		return s.refused(r)
	case 5, 6, 7:
		return children(r)
	case 8:
		return unread(r)
	}
	return (&bodyJoinDraw{r: r}).statement()
}

// children joins the rows of lines that a body gives to those of teams, several to one, in an order that leaves those of one
// row of teams to the body: the numbered, the last, some, or the different ones.
func children(r Rand) Call {
	pick := func(options ...string) string { return options[r.IntN(len(options))] }
	by := pick("p", "p", "g")
	where := pick("", "", " where h > 0", " where k > 2", " where s is not null")
	number, on, body := "", "", ""
	switch r.IntN(7) {
	case 0, 1, 2:
		number = pick("row_number() over (partition by "+by+" order by h desc, k)", "row_number() over (partition by "+by+" order by k desc)", "row_number() over (order by h, k)", "row_number() over (order by k desc)")
		body = "select k, " + by + ", " + number + " as n from lines" + where
		on = pick("", "", " and x.n = 1", " and x.n = 2", " and x.n <= 2", " and 1 = x.n")
	case 3:
		body = "select k, " + by + ", h as n from lines" + where + " order by " + pick("h, k desc", "h desc, k", "k desc", "k") + " limit " + pick("4", "6", "20")
		on = pick("", "", " and x.n > 1")
	case 4, 5:
		// A plain body, whose conditions leave out the only match of some rows.
		body = "select k, " + by + ", h as n from lines where " + pick("h > 1", "h < 3", "k > 3", "s = 'a'")
		on = pick("", "", " and x.n <> 2")
	default:
		body = "select distinct " + by + ", h as n from lines" + where
		on = pick("", "", " and x.n <> teams.h")
	}
	join, order := " join x on ", pick("", "", " order by teams.k", " order by teams.k desc")
	if r.IntN(2) == 0 {
		join = " left join x on "
	}
	list := pick("teams.k, x.n", "x.*, teams.k", "teams.g, x.n, x."+by, "*")
	return Call{Src: "with x as (" + body + ") select " + list + " from teams" + join + "x." + by + " = teams." + pick("k", "k", "g") + on + order, Query: true, Supported: true}
}

// unread joins a body whose value fails where lines has an h of 0 in a statement that reads nothing, or that reads it whatever its
// conditions say: a common table expression that is read twice, or one on the right of a left join.
func unread(r Rand) Call {
	pick := func(options ...string) string { return options[r.IntN(len(options))] }
	by := pick("p", "g")
	src := "with x as (select " + by + " as c, " + pick("max(6 / h)", "sum(6 / h)", "count(*)") + " as n from lines group by " + by + ") select "
	src += pick(
		"teams.k, x.n from teams join x on x.c = teams.k where 1 = 0",
		"teams.k, x.n from teams join x on x.c = teams.k and 'a' = 'b'",
		"count(*), max(x.n) from teams join x on x.c = teams.k where 2 < 1",
		"teams.k, x.n from teams left join x on x.c = teams.k order by teams.k, x.c limit 0",
		"teams.k, x.n from x join teams on teams.k = x.c where 1 = 0",
		"teams.k, x.n from teams left join x on x.c = teams.k and 1 = 0",
		"y.c, x.n from x join x as y on y.c = x.c where 1 = 0",
		"teams.k, x.n from teams join x on x.c = teams.k join x as y on y.c = teams.g order by teams.k, x.c, y.c limit 0",
	)
	return Call{Src: src, Query: true, Supported: true}
}

// write to one of the tables.
func (s *bodyJoinSequence) write(r Rand) Call {
	number := func(null bool) any {
		if null && r.IntN(4) == 0 {
			return nil
		}
		return int64(r.IntN(5))
	}
	text := []any{"a", "a", "b", nil}[r.IntN(4)]
	key := int64(1 + r.IntN(12))
	c := Call{Supported: true}
	switch r.IntN(6) {
	case 0:
		c.Src, c.Args = "insert into teams values (?, ?, ?, ?) on conflict (k) do nothing", []any{key, number(true), number(false), text}
	case 1, 2:
		c.Src, c.Args = "insert into lines values (?, ?, ?, ?, ?) on conflict (k) do nothing", []any{key, number(true), number(true), number(false), text}
	case 3:
		c.Src, c.Args = "update lines set p = ?, h = ? where k = ?", []any{number(true), number(false), key}
	case 4:
		c.Src, c.Args = "update teams set g = ?, s = ? where k = ?", []any{number(true), text, key}
	default:
		c.Src, c.Args = "delete from "+[]string{"teams", "lines"}[r.IntN(2)]+" where k = ?", []any{key}
	}
	return c
}

// bodyJoinColumn is a column that a select can name.
type bodyJoinColumn struct {
	name string
	text bool
	// key is whether it is one of the columns that tell the rows apart, indexed whether an index finds the rows by it, and
	// computed whether it is a value that the body computes.
	key, indexed, computed bool
}

// bodyJoinItem is what a select reads.
type bodyJoinItem struct {
	joinTerm
	name    string
	columns []bodyJoinColumn
	// body is whether it is one, held whether it cannot be merged into the join, one whether it has one row, and hidden whether
	// it does not show the columns that tell its rows apart.
	body, held, one, hidden bool
}

// bodyJoinDraw is a statement as it is drawn.
type bodyJoinDraw struct {
	r     Rand
	names int
	with  []joinTerm
	items []bodyJoinItem
	// shadow is the common table expression that has the name of a table, which no select reads then, or nil.
	shadow *bodyJoinItem
}

func (d *bodyJoinDraw) pick(options ...string) string { return options[d.r.IntN(len(options))] }

func (d *bodyJoinDraw) one(n int) bool { return d.r.IntN(n) == 0 }

func (d *bodyJoinDraw) name(prefix string) string {
	d.names++
	return fmt.Sprint(prefix, d.names)
}

func (d *bodyJoinDraw) table() bodyJoinItem {
	name := d.pick("teams", "lines", "lines")
	if d.shadow != nil && d.shadow.name == name {
		of := *d.shadow
		of.columns = slices.Clone(of.columns)
		return of
	}
	columns := map[string][]bodyJoinColumn{
		"teams": {{name: "k", key: true, indexed: true}, {name: "g", indexed: true}, {name: "h"}, {name: "s", text: true}},
		"lines": {{name: "k", key: true, indexed: true}, {name: "p", indexed: true}, {name: "g", indexed: true}, {name: "h"}, {name: "s", text: true}},
	}[name]
	return bodyJoinItem{joinTerm: joinTerm{text: name}, name: name, columns: columns}
}

// column of the item for which fits is true, or false.
func (d *bodyJoinDraw) column(of bodyJoinItem, fits func(c bodyJoinColumn) bool) (bodyJoinColumn, bool) {
	var all []bodyJoinColumn
	for _, c := range of.columns {
		if fits(c) {
			all = append(all, c)
		}
	}
	if all == nil {
		return bodyJoinColumn{}, false
	}
	return all[d.r.IntN(len(all))], true
}

func isNumber(c bodyJoinColumn) bool { return !c.text }

// condition on a column of the item, each name with before in front.
func (d *bodyJoinDraw) condition(of bodyJoinItem, before string) joinTerm {
	c := of.columns[d.r.IntN(len(of.columns))]
	n := before + c.name
	if c.text {
		switch d.r.IntN(5) {
		case 0:
			return joinTerm{text: n + d.pick(" is null", " is not null")}
		case 1:
			return joinTerm{text: n + " = ?", args: []any{d.pick("a", "b")}}
		case 2:
			return joinTerm{text: "lower(" + n + ") = " + d.pick("'a'", "'b'")}
		case 3:
			return joinTerm{text: n + " in ('a', 'B')"}
		}
		return joinTerm{text: n + d.pick(" = 'a'", " <> 'a'", " > 'a'")}
	}
	kinds := 12
	if d.shadow != nil {
		// A subquery would read the common table expression.
		kinds = 7
	}
	switch d.r.IntN(kinds) {
	case 0:
		return joinTerm{text: n + d.pick(" is null", " is not null")}
	case 1:
		return joinTerm{text: n + d.pick(" = ?", " >= ?"), args: []any{int64(1 + d.r.IntN(3))}}
	case 2:
		return joinTerm{text: n + d.pick(" in (1, 2)", " in (1, 3, null)", " not in (2, 3)")}
	case 3:
		return joinTerm{text: "6 / " + n + d.pick(" > 1", " <= 6", " <> 2")}
	case 4:
		if o, ok := d.column(of, isNumber); ok && o.name != c.name {
			return joinTerm{text: n + d.pick(" <= ", " <> ", " >= ") + before + o.name}
		}
	case 5:
		return joinTerm{text: "(" + n + " = 1 or " + n + d.pick(" > 2", " is null", " = 2") + ")"}
	case 6:
		return joinTerm{text: n + d.pick(" + 1 > 2", " * 2 <= 6", " - 1 <> 1")}
	case 7:
		return joinTerm{text: n + d.pick(" <= (select max(k) from teams)", " >= (select min(p) from lines)", " in (select k from teams)")}
	}
	return joinTerm{text: n + d.pick(" > ", " >= ", " <= ", " <> ", " < ") + d.pick("1", "2", "3", "4")}
}

// where adds up to two conditions on the item to the text, and leaves out the rows where h is 0 now and then.
func (d *bodyJoinDraw) where(text *joinTerm, of bodyJoinItem) {
	var all []joinTerm
	if d.one(4) && slices.ContainsFunc(of.columns, func(c bodyJoinColumn) bool { return c.name == "h" }) {
		all = append(all, joinTerm{text: "h <> 0"})
	}
	for range []int{0, 0, 1, 1, 2}[d.r.IntN(5)] {
		all = append(all, d.condition(of, ""))
	}
	text.add(" where ", " and ", all...)
}

// value computed of the column c, which n names.
func (d *bodyJoinDraw) value(c bodyJoinColumn, n string) string {
	if c.text {
		return d.pick("lower("+n+")", n+" || 'x'", "coalesce("+n+", 'none')")
	}
	return d.pick(n+" + 1", n+" * 2", "6 / "+n, "coalesce("+n+", 0)", "case when "+n+" > 1 then 1 else 2 end", n+" - 1", n+" > 1", "2")
}

// plain gives a select of some columns of the item, with values that it computes if computes, and what it gives.
func (d *bodyJoinDraw) plain(of bodyJoinItem, computes bool) (joinTerm, bodyJoinItem) {
	out := bodyJoinItem{body: true, one: of.one, held: of.held, hidden: of.hidden}
	if d.one(5) {
		out.columns = slices.Clone(of.columns)
		text := joinTerm{text: "select * from " + of.text, args: of.args}
		return text, out
	}
	var list []string
	for _, c := range of.columns {
		if !c.key && d.one(3) || c.key && d.one(9) {
			out.hidden = out.hidden || c.key
			continue
		}
		term := c.name
		if d.one(4) {
			c.name = d.name("c")
			term += " as " + c.name
		}
		list, out.columns = append(list, term), append(out.columns, c)
	}
	if computes || list == nil {
		c := of.columns[d.r.IntN(len(of.columns))]
		value := d.value(c, c.name)
		c = bodyJoinColumn{name: d.name("v"), text: c.text, computed: true}
		list, out.columns = append(list, value+" as "+c.name), append(out.columns, c)
	}
	return joinTerm{text: "select " + strings.Join(list, ", ") + " from " + of.text, args: of.args}, out
}

// body draws a select, and what it gives.
func (d *bodyJoinDraw) body(depth int) (joinTerm, bodyJoinItem) {
	of := d.table()
	if depth < 1 && d.one(7) {
		text, inner := d.body(depth + 1)
		inner.joinTerm = joinTerm{text: "(" + text.text + ") as " + d.name("b"), args: text.args}
		of = inner
	}
	number, _ := d.column(of, isNumber)
	if number.name == "" {
		number = bodyJoinColumn{name: "1"}
	}
	keys := func() string {
		var terms []string
		for _, c := range of.columns {
			if c.key {
				terms = append(terms, c.name+d.pick("", "", " desc"))
			}
		}
		return strings.Join(terms, ", ")
	}
	total := keys() != "" && !of.hidden
	kind := d.r.IntN(24)
	switch {
	case kind < 6:
		text, out := d.plain(of, false)
		d.where(&text, of)
		return text, out
	case kind < 8:
		text, out := d.plain(of, true)
		d.where(&text, of)
		return text, out
	case kind < 13:
		by := of.columns[d.r.IntN(len(of.columns))]
		term := by.name
		if by.name == "n" || by.name == "m" {
			by.name = d.name("c")
			term += " as " + by.name
		}
		text := joinTerm{text: "select " + term + ", count(*) as n, ", args: of.args}
		aggregate := d.pick("max("+number.name+")", "min("+number.name+")", "sum("+number.name+")", "max(6 / "+number.name+")", "count(distinct "+number.name+")")
		text.text += aggregate + " as m from " + of.text
		d.where(&text, of)
		text.text += " group by " + strings.TrimSuffix(term, " as "+by.name) + d.pick("", "", "", " having count(*) > 1", " having min("+number.name+") > 0")
		by.key = true
		return text, bodyJoinItem{body: true, held: true, columns: []bodyJoinColumn{by, {name: "n", computed: true}, {name: "m", computed: true}}}
	case kind < 15:
		text := joinTerm{text: "select " + d.pick("max(", "min(") + number.name + ") as m, count(*) as n from " + of.text, args: of.args}
		d.where(&text, of)
		return text, bodyJoinItem{body: true, held: true, one: true, columns: []bodyJoinColumn{{name: "m", computed: true}, {name: "n", computed: true}}}
	case kind < 17:
		a, b := of.columns[d.r.IntN(len(of.columns))], of.columns[d.r.IntN(len(of.columns))]
		a.key, b.key = true, true
		text, columns := joinTerm{text: "select distinct " + a.name, args: of.args}, []bodyJoinColumn{a}
		if b.name != a.name && d.one(2) {
			text.text, columns = text.text+", "+b.name, append(columns, b)
		}
		text.text += " from " + of.text
		d.where(&text, of)
		return text, bodyJoinItem{body: true, held: true, columns: columns}
	case kind < 19 && total:
		text, out := d.plain(of, d.one(3))
		d.where(&text, of)
		order := keys()
		if !number.key && number.name != "1" {
			order = d.pick("", number.name+", ", number.name+" desc, ") + order
		}
		text.text += " order by " + order + " limit " + d.pick("1", "2", "3", "3", "0", "20")
		out.held = true
		return text, out
	case kind < 21:
		other := d.table()
		a, ok := d.column(of, isNumber)
		if !ok {
			break
		}
		b, ok := d.column(other, isNumber)
		if !ok {
			break
		}
		a.key, a.computed = true, true
		op := d.pick(" union all ", " union ")
		text := joinTerm{text: "select " + a.name + " from " + of.text, args: of.args}
		d.where(&text, of)
		second := joinTerm{text: "select " + b.name + " from " + other.text}
		d.where(&second, other)
		text = joinAll("", text, joinTerm{text: op}, second)
		return text, bodyJoinItem{body: true, held: true, columns: []bodyJoinColumn{a}}
	case kind < 23 && total:
		by, _ := d.column(of, func(bodyJoinColumn) bool { return true })
		order := number.name + d.pick("", " desc") + ", " + keys()
		if number.key || number.name == "1" {
			order = keys()
		}
		text, out := d.plain(of, false)
		text.text = "select " + d.pick("row_number() over (partition by "+by.name+" order by "+order+")", "row_number() over (partition by "+by.name+" order by "+order+")", "row_number() over (order by "+order+")", "count(*) over ()") + " as rn, " + strings.TrimPrefix(text.text, "select ")
		d.where(&text, of)
		out.columns = append([]bodyJoinColumn{{name: "rn", computed: true}}, out.columns...)
		out.held = true
		return text, out
	case kind < 24 && d.one(2):
		return joinTerm{text: "select ? as a, 'a' as b", args: []any{int64(1 + d.r.IntN(3))}},
			bodyJoinItem{body: true, held: true, one: true, columns: []bodyJoinColumn{{name: "a", computed: true}, {name: "b", text: true, computed: true}}}
	}
	text, out := d.plain(of, true)
	return text, out
}

// item draws an item of FROM, a body if body.
func (d *bodyJoinDraw) item(body bool) bodyJoinItem {
	if !body {
		it := d.table()
		it.name = d.name("t")
		it.text += " as " + it.name
		return it
	}
	text, it := d.body(0)
	it.name = d.name("x")
	switch d.r.IntN(5) {
	case 0, 1:
		it.joinTerm = joinTerm{text: "(" + text.text + ") as " + it.name, args: text.args}
		return it
	case 2:
		name := d.pick("teams", "lines")
		if d.with == nil && !strings.Contains(text.text, name) && !slices.ContainsFunc(d.items, func(o bodyJoinItem) bool { return strings.Contains(o.text, name) }) {
			d.with = append(d.with, joinTerm{text: name + " as (" + text.text + ")", args: text.args})
			shadow := it
			shadow.joinTerm, shadow.name = joinTerm{text: name}, name
			d.shadow = &shadow
			it.joinTerm = joinTerm{text: name + " as " + it.name}
			return it
		}
	}
	list := ""
	if d.one(5) {
		var names []string
		for i := range it.columns {
			it.columns[i].name = d.name("l")
			names = append(names, it.columns[i].name)
		}
		list = "(" + strings.Join(names, ", ") + ")"
	}
	d.with = append(d.with, joinTerm{text: it.name + list + " as (" + text.text + ")", args: text.args})
	it.joinTerm = joinTerm{text: it.name}
	return it
}

// drawItems draws two to four items, one of them a body at the least. A common table expression is read twice now and then.
func (d *bodyJoinDraw) drawItems() {
	count := []int{2, 2, 2, 2, 3, 3, 4}[d.r.IntN(7)]
	first := d.r.IntN(count)
	for i := range count {
		if i > 0 && d.one(5) {
			if of := d.items[d.r.IntN(i)]; of.body && !strings.HasPrefix(of.text, "(") {
				name, _, _ := strings.Cut(of.text, " as ")
				of.name = d.name("y")
				of.text, of.columns = name+" as "+of.name, slices.Clone(of.columns)
				d.items = append(d.items, of)
				continue
			}
		}
		d.items = append(d.items, d.item(i == first || d.one(3)))
	}
}

// from joins the items.
func (d *bodyJoinDraw) from() joinTerm {
	from := joinTerm{text: " from " + d.items[0].text, args: d.items[0].args}
	for i := 1; i < len(d.items); i++ {
		it := d.items[i]
		op := d.pick(" join ", " join ", " left join ", " left join ", " left join ", " inner join ", " cross join ")
		left := strings.Contains(op, "left")
		from = joinAll("", from, joinTerm{text: op}, it.joinTerm, joinTerm{text: " on "})
		var on []joinTerm
		before := d.items[d.r.IntN(i)]
		inner, ok := d.column(it, func(c bodyJoinColumn) bool { return it.held || c.indexed || c.computed || d.one(12) })
		outer, fits := d.column(before, func(c bodyJoinColumn) bool { return c.text == inner.text })
		switch {
		case it.one && d.one(3):
			on = append(on, joinTerm{text: "1 = 1"})
			if ok && fits && d.one(3) {
				on[0].text = it.name + "." + inner.name + " > " + before.name + "." + outer.name
			}
		case ok && fits:
			on = append(on, joinTerm{text: it.name + "." + inner.name + " = " + before.name + "." + outer.name})
			if d.one(3) {
				on[0].text = before.name + "." + outer.name + " = " + it.name + "." + inner.name
			}
			if d.one(5) && it.held {
				if c, ok := d.column(it, func(c bodyJoinColumn) bool { return c.name != inner.name }); ok {
					if o, ok := d.column(before, func(o bodyJoinColumn) bool { return o.text == c.text }); ok {
						on = append(on, joinTerm{text: it.name + "." + c.name + " = " + before.name + "." + o.name})
					}
				}
			}
		case ok && inner.text:
			on = append(on, joinTerm{text: it.name + "." + inner.name + " = 'a'"})
		case ok:
			on = append(on, joinTerm{text: it.name + "." + inner.name + " = ?", args: []any{int64(1 + d.r.IntN(3))}})
		default:
			on = append(on, joinTerm{text: "1 = 1"})
		}
		if d.one(3) {
			of := d.items[d.r.IntN(i+1)]
			c := d.condition(of, of.name+".")
			if d.one(4) {
				on = append([]joinTerm{c}, on...)
			} else {
				on = append(on, c)
			}
		}
		if !left && d.one(60) {
			on = append(on, joinTerm{text: "1 = 0"})
		}
		from = joinAll("", from, joinAll(" and ", on...))
	}
	return from
}

// ref names the column c of the item, without its table where it is the only one of the name, by chance.
func (d *bodyJoinDraw) ref(of bodyJoinItem, c bodyJoinColumn) string {
	having := 0
	for _, it := range d.items {
		if slices.ContainsFunc(it.columns, func(o bodyJoinColumn) bool { return o.name == c.name }) {
			having++
		}
	}
	if having == 1 && d.one(3) {
		return c.name
	}
	return of.name + "." + c.name
}

func (d *bodyJoinDraw) some() (bodyJoinItem, bodyJoinColumn) {
	it := d.items[d.r.IntN(len(d.items))]
	return it, it.columns[d.r.IntN(len(it.columns))]
}

// keys gives the terms of a total order of the rows of the join, or false.
func (d *bodyJoinDraw) keys() ([]string, bool) {
	var terms []string
	for _, it := range d.items {
		if it.hidden {
			return nil, false
		}
		for _, c := range it.columns {
			if c.key {
				terms = append(terms, it.name+"."+c.name)
			}
		}
	}
	return terms, true
}

// conditions draws up to two for the WHERE of the join.
func (d *bodyJoinDraw) conditions() []joinTerm {
	var where []joinTerm
	for range []int{0, 0, 0, 1, 1, 2}[d.r.IntN(6)] {
		of := d.items[d.r.IntN(len(d.items))]
		where = append(where, d.condition(of, of.name+"."))
	}
	return where
}

// nest puts the join of the items into a body, which a select reads alone, or joins with another item.
func (d *bodyJoinDraw) nest() {
	text := d.from()
	text.add(" where ", " and ", d.conditions()...)
	it := bodyJoinItem{body: true, held: true, one: true}
	var list []string
	for _, of := range d.items {
		it.one, it.hidden = it.one && of.one, it.hidden || of.hidden
		for _, c := range of.columns {
			if !c.key && d.one(2) || c.key && d.one(6) {
				it.hidden = it.hidden || c.key
				continue
			}
			term := of.name + "." + c.name
			if d.one(6) {
				term, c.computed = d.value(c, term), true
				it.hidden, c.key = it.hidden || c.key, false
			}
			c.name, c.indexed = d.name("n"), false
			list, it.columns = append(list, term+" as "+c.name), append(it.columns, c)
		}
	}
	if list == nil {
		list, it.columns = []string{"2 as n"}, []bodyJoinColumn{{name: "n", computed: true}}
	}
	text = joinAll("", joinTerm{text: "select " + strings.Join(list, ", ")}, text)
	it.name = d.name("x")
	if d.one(2) {
		it.joinTerm = joinTerm{text: "(" + text.text + ") as " + it.name, args: text.args}
	} else {
		d.with = append(d.with, joinTerm{text: it.name + " as (" + text.text + ")", args: text.args})
		it.joinTerm = joinTerm{text: it.name}
	}
	d.items = []bodyJoinItem{it}
	if d.one(2) {
		return
	}
	other := d.item(d.one(2))
	if !strings.HasPrefix(it.text, "(") && d.one(3) {
		other, other.name = it, d.name("y")
		other.text, other.columns = it.name+" as "+other.name, slices.Clone(it.columns)
	}
	d.items = append(d.items, other)
	if d.one(2) {
		slices.Reverse(d.items)
	}
}

// statement draws a select over a join of a body.
func (d *bodyJoinDraw) statement() Call {
	d.drawItems()
	if d.one(8) {
		d.nest()
	}
	from := d.from()
	where := d.conditions()
	if d.one(25) {
		where = append(where, joinTerm{text: d.pick("1 = 0", "2 < 1", "1 = 1")})
	}
	from.add(" where ", " and ", where...)
	var head string
	kind := d.r.IntN(20)
	switch {
	case kind < 5:
		head = d.grouped(&from)
	default:
		head = d.rows(&from, kind)
	}
	text := joinAll("", joinTerm{text: "select " + head}, from)
	if d.with != nil {
		text = joinAll("", joinTerm{text: "with "}, joinAll(", ", d.with...), joinTerm{text: " "}, text)
	}
	return Call{Src: text.text, Args: text.args, Query: true, Supported: true}
}

// grouped draws aggregates over the join, and gives their list.
func (d *bodyJoinDraw) grouped(from *joinTerm) string {
	it, c := d.some()
	n := d.ref(it, c)
	aggregate := d.pick("count(*)", "count("+n+")", "max("+n+")", "min("+n+")")
	if !c.text && d.one(2) {
		aggregate = d.pick("sum("+n+")", "count(distinct "+n+")", "max(6 / "+n+")")
	}
	if d.one(3) {
		return aggregate + ", count(*)"
	}
	of, by := d.some()
	g := d.ref(of, by)
	from.text += " group by " + g + d.pick("", "", "", " having count(*) > 1")
	if d.one(2) {
		from.text += " order by " + g + d.pick("", " desc")
		if d.one(3) {
			from.text += " limit " + d.pick("1", "2", "3")
		}
	}
	return g + ", " + aggregate
}

// rows draws the list and the order of a select of the rows of the join.
func (d *bodyJoinDraw) rows(from *joinTerm, kind int) string {
	var list, named []string
	switch {
	case d.one(6):
		list = []string{"*"}
	case d.one(6):
		list = []string{d.items[d.r.IntN(len(d.items))].name + ".*"}
	}
	for len(list) == 0 || d.r.IntN(5) > 1 {
		it, c := d.some()
		n := d.ref(it, c)
		if d.one(7) {
			n = d.value(c, n)
		} else if !slices.Contains(named, n) {
			named = append(named, n)
		}
		list = append(list, n)
	}
	head := strings.Join(list, ", ")
	keys, total := d.keys()
	switch {
	case kind == 5:
		// What the model of joins does not hold. The keys of some items, or all that is listed, make a total order.
		if named != nil && !d.one(3) {
			from.text += " order by " + strings.Join(named, d.pick(", ", " desc, ")) + " limit " + d.pick("2", "3", "4")
			return "distinct " + strings.Join(named, ", ")
		}
		if named != nil && !d.one(4) {
			from.text += " order by " + strings.Join(named[:1+d.r.IntN(len(named))], ", ")
			if !d.one(3) {
				from.text += " limit " + d.pick("1", "2", "3")
			}
		}
		return "distinct " + head
	case kind == 6 && total && keys != nil && d.one(2):
		return head + ", row_number() over (order by " + strings.Join(keys, ", ") + ")"
	}
	var order []string
	if d.one(2) {
		it, c := d.some()
		if n := it.name + "." + c.name; !slices.Contains(keys, n) {
			order = append(order, n+d.pick("", " desc"))
		} else {
			keys = slices.DeleteFunc(keys, func(k string) bool { return k == n })
			order = append(order, n+d.pick("", " desc"))
		}
	}
	limited := false
	if (total || d.one(8)) && d.r.IntN(5) < 3 {
		if d.one(5) {
			slices.Reverse(keys)
		}
		for _, k := range keys {
			order = append(order, k+d.pick("", "", " desc"))
		}
		limited = order != nil || total
	}
	if order != nil {
		from.text += " order by " + strings.Join(order, ", ")
	}
	if limited && d.r.IntN(3) > 0 {
		from.text += " limit " + d.pick("1", "2", "3", "4", "4", "0")
	}
	return head
}

// refused draws a statement that s4ql refuses with advice, and puts the one that the advice leads to in the queue.
func (s *bodyJoinSequence) refused(r Rand) Call {
	pick := func(options ...string) string { return options[r.IntN(len(options))] }
	where := pick("", "", " where h > 1", " where g = 1", " where s is not null")
	g := pick("g", "p", "s")
	refuse := func(why, src, advice, follow string, supported bool) Call {
		if follow != "" {
			s.queue = append(s.queue, Call{Src: follow, Query: true, Supported: true, Follows: why})
		}
		return Call{Src: src, Query: true, Refusal: why, Advice: advice, Supported: supported}
	}
	grouped := "select " + g + ", count(*) as n%v from lines" + where + " group by " + g
	const constant = ", and where none holds for every pair, a result column one of the value 1, and x.one = 1 in the ON"
	left, needs := pick("", "left "), "needs an equality of one of its columns with a column of the outer table or a constant"+constant
	if left != "" {
		needs = "needs an equality in ON of one of its columns with a column of the left table or a constant" + constant
	}
	switch r.IntN(8) {
	case 0:
		const q = "with x as (select p, h%v from lines%v) select teams.k, x.h from x join teams on teams.k = x.p order by x.h, teams.k%v limit 2"
		return refuse("show the key of the body and order by it", fmt.Sprintf(q, "", where, ""), "; add k to the list of x, under a name of its own, and order by it too", fmt.Sprintf(q, ", k as k2", where, ", x.k2"), true)
	case 1:
		const q = "with x as (%v) select teams.k, x.n from teams join x on x.%v = teams.%v order by teams.k%v limit 2"
		body, to := fmt.Sprintf(grouped, ""), map[string]string{"g": "g", "p": "k", "s": "s"}[g]
		return refuse("order by the groups of the body too", fmt.Sprintf(q, body, g, to, ""), "; include teams.k, x."+g, fmt.Sprintf(q, body, g, to, ", x."+g), true)
	case 2:
		const q = "with x as (%v) select teams.k, x.n from teams %vjoin x on %vx.n > teams.k"
		return refuse("join a body by a constant", fmt.Sprintf(q, fmt.Sprintf(grouped, ""), left, ""), needs, fmt.Sprintf(q, fmt.Sprintf(grouped, ", 1 as one"), left, "x.one = 1 and "), true)
	case 3:
		const q = "select teams.k, n from teams %vjoin (%v)%v on %vn > teams.k"
		return refuse("name the subquery and join it by a constant", fmt.Sprintf(q, left, fmt.Sprintf(grouped, ""), "", ""), needs+", with x as the alias of the subquery", fmt.Sprintf(q, left, fmt.Sprintf(grouped, ", 1 as one"), " as x", "x.one = 1 and "), true)
	case 4:
		return refuse("write a body of one row last, with ON", "with x as (select max("+g+") as m, count(*) as n from lines"+where+") select teams.k, x.m, x.n from x join teams",
			"join without ON; where a CTE or a subquery in FROM gives at most one row, such as an aggregate without GROUP BY, write it last, with ON 1 = 1",
			"with x as (select max("+g+") as m, count(*) as n from lines"+where+") select teams.k, x.m, x.n from teams join x on 1 = 1", false)
	case 5:
		const q = "with x as (%v) select t.k, x.n from %v"
		body, on := fmt.Sprintf(grouped, ""), "on x."+g+" = t."+map[string]string{"g": "g", "p": "k", "s": "s"}[g]
		return refuse("swap the tables of a RIGHT join", fmt.Sprintf(q, body, "x right join teams as t "+on), "RIGHT join; swap the tables and write LEFT JOIN", fmt.Sprintf(q, body, "teams as t left join x "+on), false)
	case 6:
		const q = "with x as (select p, h%v from lines%v) select teams.k, row_number() over (order by x.h%v) from x join teams on teams.k = x.p"
		return refuse("number the rows by the keys of both", fmt.Sprintf(q, "", where, ""), "; add k to the list of x, under a name of its own, and order its window by it and teams.k too", fmt.Sprintf(q, ", k as k2", where, ", x.k2, teams.k"), true)
	}
	// The body names a table of the join, which it does not have in SQLite either.
	return Call{Src: "select teams.k, x.n from teams join (select p, k as n from lines where lines.p = teams.k) as x on x.p = teams.k", Query: true, Supported: true}
}
