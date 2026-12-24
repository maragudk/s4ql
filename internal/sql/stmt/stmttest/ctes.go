package stmttest

import (
	"fmt"
	"slices"
	"strings"
)

// cteSequence draws the calls of [Profile.CTE]: selects over a common table expression or a subquery
// in FROM, up to three of them in each other, of the tables items and owners, writes to the two, and
// their setup again now and then. The columns hold few values and NULL, so that groups have several rows
// and conditions leave out some, and h holds zeros, so that a division fails on some rows.
type cteSequence struct {
	setup []string
	// indexes are the names of the indexes of the setup.
	indexes []string
	// queue holds the setup, and the calls that follow the advice of a refusal.
	queue []Call
	// joined counts the refusals of a body beside another table.
	joined int
}

// form of n that the next refusal of a body beside another table has: each in turn, from one that the
// number of the rows gives. It draws nothing, so that the other calls stay those of a sequence without it.
func (s *cteSequence) form(n int) int {
	s.joined++
	return (len(s.setup) + s.joined) % n
}

// newCTESequence draws the rows and the indexes of the tables.
func newCTESequence(r Rand) *cteSequence {
	pick := func(options ...string) string { return options[r.IntN(len(options))] }
	s := &cteSequence{setup: []string{
		"create table if not exists items (k int primary key, g int, h int not null, s text) strict, without rowid",
		"create table if not exists owners (k int primary key, g int, h int not null, s text) strict, without rowid",
	}}
	index := func(name, table, columns string) {
		s.setup = append(s.setup, fmt.Sprintf("create index if not exists %v on %v (%v)", name, table, columns))
		s.indexes = append(s.indexes, name)
	}
	index("items_g", "items", pick("g", "g, s", "g desc, h", "g, k desc"))
	if r.IntN(3) > 0 {
		index("items_h", "items", pick("h", "h, g", "h desc, s"))
	}
	index("owners_g", "owners", pick("g", "g desc"))
	for k := range 7 + r.IntN(6) {
		g, h, text := pick("1", "1", "2", "3", "null"), pick("1", "1", "2", "3", "-1", "4"), pick("'a'", "'a'", "'b'", "'B'", "null")
		switch n := r.IntN(24); {
		case n < 3:
			h = "9223372036854775807"
		case n < 5:
			h = "0"
		}
		s.setup = append(s.setup, fmt.Sprintf("insert into items values (%v, %v, %v, %v) on conflict (k) do nothing", k+1, g, h, text))
	}
	for k := range 3 + r.IntN(4) {
		s.setup = append(s.setup, fmt.Sprintf("insert into owners values (%v, %v, %v, %v) on conflict (k) do nothing", k+1, pick("1", "2", "4", "null"), pick("1", "5", "6"), pick("'a'", "'c'", "null")))
	}
	for _, src := range s.setup {
		s.queue = append(s.queue, Call{Src: src, Supported: true})
	}
	return s
}

// next call: one of the queue, a select over a body, a write, or the setup.
func (s *cteSequence) next(r Rand) Call {
	if len(s.queue) > 0 {
		c := s.queue[0]
		s.queue = s.queue[1:]
		return c
	}
	switch r.IntN(24) {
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
	}
	return newCTEDraw(r).call()
}

func (s *cteSequence) write(r Rand) Call {
	number := func(null bool) any {
		if null && r.IntN(3) == 0 {
			return nil
		}
		return int64(r.IntN(4))
	}
	text := []any{"a", "a", "b", nil}[r.IntN(4)]
	key := int64(1 + r.IntN(13))
	table := []string{"items", "items", "owners"}[r.IntN(3)]
	c := Call{Supported: true}
	switch r.IntN(4) {
	case 0, 1:
		c.Src, c.Args = "insert into "+table+" values (?, ?, ?, ?) on conflict (k) do nothing", []any{key, number(true), number(false), text}
	case 2:
		c.Src, c.Args = "update "+table+" set g = ?, s = ? where k = ?", []any{number(true), text, key}
	default:
		c.Src, c.Args = "delete from "+table+" where k = ?", []any{key}
	}
	return c
}

// cteColumn is a column that a select can name.
type cteColumn struct {
	name string
	// text and real report the type of its values, which are else integers.
	text, real bool
	// key reports whether it is one of the columns that tell the rows apart.
	key bool
	// divides reports whether a select below leaves out the rows where it is 0.
	divides bool
}

// cteFrom is what a select reads.
type cteFrom struct {
	joinTerm
	// qualifier is what can stand before a column, or "".
	qualifier string
	columns   []cteColumn
	// keyed reports whether the columns have the whole key, and one whether there is one row.
	keyed, one bool
	// limited reports whether it is a plain select with a LIMIT, whose order a select around it shows.
	limited bool
	// qualified reports whether each column has the name of its table before it.
	qualified bool
}

// cteDraw is a select over a body as it is drawn.
type cteDraw struct {
	r Rand
	// table is the one that the innermost select reads, and its subqueries too.
	table string
	names int
	with  []joinTerm
	last  joinTerm
}

func (d *cteDraw) pick(options ...string) string { return options[d.r.IntN(len(options))] }

func (d *cteDraw) one(n int) bool { return d.r.IntN(n) == 0 }

func (d *cteDraw) name(prefix string) string {
	d.names++
	return fmt.Sprint(prefix, d.names)
}

func newCTEDraw(r Rand) *cteDraw {
	d := &cteDraw{r: r, table: "items"}
	if d.one(5) {
		d.table = "owners"
	}
	from := cteFrom{joinTerm: joinTerm{text: d.table}, qualifier: d.table, keyed: true,
		columns: []cteColumn{{name: "k", key: true}, {name: "g"}, {name: "h"}, {name: "s", text: true}}}
	if d.one(6) {
		const inner, left, owners = "items as i join owners as o on o.k = i.g", "items as i left join owners as o on o.k = i.g", "owners as o left join items as i on i.g = o.k and i.h > 0"
		from.text = d.pick(inner, inner, left, left, owners, owners,
			inner+" join items as p on p.g = o.k", inner+" left join owners as p on p.g = i.g and 6 / p.h > 1", left+" join owners as p on p.k = i.h and p.h > i.h",
			left+" left join items as p on p.k = o.h", owners+" left join items as p on p.g = o.k and p.h > i.k", owners+" join items as p on p.k = i.k and p.g = o.k")
		from.columns, from.qualified = nil, true
		tables := []string{"i.", "o."}
		if strings.Contains(from.text, " as p ") {
			tables = append(tables, "p.")
		}
		for _, t := range tables {
			from.columns = append(from.columns, cteColumn{name: t + "k", key: true}, cteColumn{name: t + "g"}, cteColumn{name: t + "h"}, cteColumn{name: t + "s", text: true})
		}
	}
	levels := []int{2, 2, 2, 2, 3, 3, 3, 4}[r.IntN(8)]
	// A join reads both tables, so that no common table expression can have the name of one.
	shadowed := from.qualified
	for level := range levels {
		if level == 0 && !from.qualified && d.one(10) {
			d.last = joinTerm{text: "select 1 as a, " + d.pick("'q'", "'b'") + " as b, " + d.pick("6 / ?", "2", "?") + " as c"}.with(int64(d.r.IntN(4)))
			from.columns, from.keyed, from.one = []cteColumn{{name: "a"}, {name: "b", text: true}, {name: "c"}}, true, true
			continue
		}
		if level > 0 {
			from.qualified = false
			body := d.last
			if d.one(2) {
				name := d.name("x")
				if other := map[string]string{"items": "owners", "owners": "items"}[d.table]; !shadowed && level < levels-1 && d.one(2) {
					// A later select reads the name, which is that of a table too.
					name, shadowed = other, true
				}
				list := ""
				if d.one(3) {
					list = d.renamed(from.columns)
				}
				d.with = append(d.with, joinTerm{text: name + list + " as (" + body.text + ")", args: body.args})
				from.joinTerm, from.qualifier = joinTerm{text: name}, name
				if d.one(4) {
					from.qualifier = d.name("y")
					from.text += " as " + from.qualifier
				}
			} else {
				from.joinTerm, from.qualifier = joinTerm{text: "(" + body.text + ")", args: body.args}, ""
				if !d.one(5) {
					from.qualifier = d.name("q")
					from.text += " as " + from.qualifier
				}
			}
		}
		d.last, from = d.level(from, level < levels-1)
	}
	return d
}

// renamed gives the columns other names, and the list of them: names of their own, or those of each
// other one place on.
func (d *cteDraw) renamed(columns []cteColumn) string {
	var names []string
	for i := range columns {
		names = append(names, columns[(i+1)%len(columns)].name)
	}
	fresh := d.one(3)
	for i := range columns {
		if fresh {
			names[i] = d.name("n")
		}
		columns[i].name = names[i]
	}
	return "(" + strings.Join(names, ", ") + ")"
}

// cteLevel is one select as it is drawn: its list, each with the column that it gives.
type cteLevel struct {
	d    *cteDraw
	from cteFrom
	list []joinTerm
	// alias of each of the list, or "" for a column that keeps its name.
	columns []cteColumn
	aliases []string
}

// ref names the column c of what the select reads, by its table too where it must be, since an alias of the
// list has the name, or by chance.
func (l *cteLevel) ref(c cteColumn) string {
	if !l.from.qualified && l.from.qualifier != "" && (slices.Contains(l.aliases, c.name) || l.d.one(4)) {
		return l.from.qualifier + "." + c.name
	}
	return c.name
}

// add a value to the list, with an alias unless it is a column that keeps its name.
func (l *cteLevel) add(value joinTerm, c cteColumn, column bool) {
	d := l.d
	alias := d.name("n")
	taken := func(name string) bool {
		return slices.ContainsFunc(l.columns, func(o cteColumn) bool { return o.name == name })
	}
	if column && !l.from.qualified && !taken(c.name) && !d.one(4) {
		alias = ""
	} else if name := d.pick("k", "g", "h", "s"); l.from.qualifier != "" && !taken(name) && d.one(4) {
		// The name of another column of what the select reads.
		alias = name
	}
	if alias != "" {
		c.name = alias
		value.text += " as " + alias
	}
	l.list, l.columns, l.aliases = append(l.list, value), append(l.columns, c), append(l.aliases, alias)
}

func (l *cteLevel) column() cteColumn { return l.from.columns[l.d.r.IntN(len(l.from.columns))] }

// number draws an integer column, or false.
func (l *cteLevel) number() (cteColumn, bool) {
	for range 6 {
		if c := l.column(); !c.text && !c.real {
			return c, true
		}
	}
	return cteColumn{}, false
}

// expression over a column.
func (l *cteLevel) expression() (joinTerm, cteColumn) {
	d := l.d
	c := l.column()
	n := l.ref(c)
	c.key, c.divides = false, false
	if !c.real && d.one(4) {
		return l.choice(c, n), c
	}
	switch {
	case c.text:
		return joinTerm{text: d.pick("lower("+n+")", n+" || 'x'", "hex("+n+")", n+" || "+n)}, c
	case c.real:
		return joinTerm{text: n + d.pick(" + 1", " * 2")}, c
	}
	switch d.r.IntN(8) {
	case 0, 1:
		return joinTerm{text: "6 / " + n}, c
	case 2:
		return joinTerm{text: n + " * 3"}, c
	case 3:
		return joinTerm{text: n + " + ?", args: []any{int64(d.r.IntN(3))}}, c
	case 4:
		if o, ok := l.number(); ok {
			return joinTerm{text: n + d.pick(" + ", " - ") + l.ref(o)}, c
		}
	case 5:
		return joinTerm{text: "6 / (" + n + " - 2)"}, c
	}
	return joinTerm{text: n + d.pick(" + 1", " - 1", " + 2")}, c
}

// choice of one of several values of the type of the column c, which the text n names.
func (l *cteLevel) choice(c cteColumn, n string) joinTerm {
	d := l.d
	constant := d.pick("0", "1", "2")
	if c.text {
		constant = d.pick("'a'", "'q'")
	}
	other := constant
	if o := l.column(); o.text == c.text && !o.real {
		other = l.ref(o)
	}
	switch d.r.IntN(6) {
	case 0:
		return joinTerm{text: "coalesce(" + n + ", " + constant + ")"}
	case 1:
		return joinTerm{text: "coalesce(" + n + ", " + other + ", " + constant + ")"}
	case 2:
		return joinTerm{text: "nullif(" + n + ", " + constant + ")"}
	case 3:
		return joinTerm{text: "case " + n + " when " + constant + " then " + other + " end"}
	}
	t := l.test()
	if d.one(2) {
		t.text = "iif(" + t.text + ", " + constant + ", " + n + ")"
	} else {
		t.text = "case when " + t.text + " then " + n + " else " + other + " end"
	}
	return t
}

// test of a row: a comparison, a test for NULL, or IN.
func (l *cteLevel) test() joinTerm {
	d := l.d
	c := l.column()
	n := l.ref(c)
	if d.one(6) {
		return joinTerm{text: n + d.pick(" is null", " is not null", " is not null")}
	}
	switch {
	case c.text:
		return joinTerm{text: n + d.pick(" = 'a'", " <> 'a'", " in ('a', 'b')", " = 'b'")}
	case c.real:
		return joinTerm{text: n + d.pick(" > 1.0", " <= 2.0")}
	}
	switch d.r.IntN(6) {
	case 0:
		return joinTerm{text: n + d.pick(" = ", " >= ", " < ") + "?", args: []any{int64(1 + d.r.IntN(3))}}
	case 1:
		return joinTerm{text: n + d.pick(" in (1, 2)", " not in (1, 7)", " in (3, 1, 4)")}
	case 2:
		return joinTerm{text: d.pick("1", "2", "3") + d.pick(" < ", " = ", " <= ") + n}
	}
	return joinTerm{text: n + d.pick(" = ", " = ", " = ", " > ", " >= ", " < ", " <> ") + d.pick("1", "1", "2", "3")}
}

// condition of WHERE: one, or an OR of two or three sides.
func (l *cteLevel) condition() joinTerm {
	d := l.d
	if !d.one(5) {
		return l.single()
	}
	or := joinTerm{text: "("}
	add := func(between string) {
		c := l.single()
		or.text, or.args = or.text+between+c.text, append(or.args, c.args...)
	}
	add("")
	for range 1 + d.r.IntN(2) {
		if add(" or "); d.one(4) {
			add(" and ")
		}
	}
	or.text += ")"
	return or
}

// single condition, without an OR.
func (l *cteLevel) single() joinTerm {
	d := l.d
	switch n := d.r.IntN(16); {
	case n < 3:
		e, c := l.expression()
		if c.text || c.real {
			return l.test()
		}
		e.text += d.pick(" > 1", " < 7", " <> 2", " = 3")
		return e
	case n == 3:
		return joinTerm{text: d.pick("1 = 0", "1 = 1", "2 > 3")}
	case n == 4:
		return joinTerm{text: "exists (select * from " + d.table + " where h = " + d.pick("1", "1", "77") + ")"}
	case n == 5:
		if c, ok := l.number(); ok {
			return joinTerm{text: l.ref(c) + d.pick(" = ", " <= ", " > ") + "(select " + d.pick("max(k)", "min(h)", "count(*)") + " from " + d.table + " where g = 1)"}
		}
	case n == 6:
		if c, ok := l.number(); ok {
			if o, ok := l.number(); ok {
				return joinTerm{text: l.ref(c) + d.pick(" = ", " <= ", " <> ") + l.ref(o)}
			}
		}
	case n == 7:
		if c, ok := l.number(); ok {
			return joinTerm{text: l.ref(c) + " = " + d.pick("null", "?"), args: nil}.with(int64(1))
		}
	}
	return l.test()
}

// with the argument of the ? in the term, if it has one.
func (t joinTerm) with(arg any) joinTerm {
	if strings.Contains(t.text, "?") {
		t.args = []any{arg}
	}
	return t
}

// level draws a select of from, which is a body if inner. It gives its text, and what a select around it
// reads.
func (d *cteDraw) level(from cteFrom, inner bool) (joinTerm, cteFrom) {
	l := &cteLevel{d: d, from: from}
	r := d.r
	down := func() string { return d.pick("", "", " desc", " desc", " asc") }
	out := cteFrom{keyed: from.keyed, one: from.one}
	verb := "select "
	var where, group, having, by []joinTerm
	limit := ""
	for range []int{0, 1, 1, 1, 1, 2}[r.IntN(6)] {
		where = append(where, l.condition())
	}
	if i := slices.IndexFunc(from.columns, func(c cteColumn) bool { return c.divides }); i >= 0 && !d.one(3) {
		// It fails on no row if the condition below is tested first.
		where = append(where, joinTerm{text: "6 / " + l.ref(from.columns[i]) + d.pick(" < 7", " <> 2", " > 1")})
	} else if i := slices.IndexFunc(from.columns, func(c cteColumn) bool { return c.name == "h" || strings.HasSuffix(c.name, ".h") }); i >= 0 && !from.columns[i].text && !from.columns[i].real && inner && d.one(3) {
		where = append(where, joinTerm{text: l.ref(from.columns[i]) + " <> 0"})
		from.columns[i].divides = true
	}
	limits := func() { limit = d.pick("0", "1", "2", "2", "3", "3", "4", "50") }
	kind := r.IntN(16)
	switch {
	case kind < 9:
		// A plain select.
		if !from.qualified && d.one(6) {
			l.list, l.columns, l.aliases = []joinTerm{{text: "*"}}, slices.Clone(from.columns), []string{""}
		} else {
			key := !d.one(5)
			for _, c := range from.columns {
				if c.key && key {
					l.add(joinTerm{text: l.ref(c)}, c, true)
				} else if c.key {
					out.keyed = false
				}
			}
			for range 1 + r.IntN(3) {
				switch n := r.IntN(12); {
				case n < 4:
					l.add(l.expression2())
				case n == 4:
					t := l.test()
					l.add(t, cteColumn{}, false)
				case n == 5:
					text := d.pick("1", "'q'", "?", "2")
					l.add(joinTerm{text: text}.with(int64(7)), cteColumn{text: text == "'q'"}, false)
				default:
					c := l.column()
					text := l.ref(c)
					c.key = false
					l.add(joinTerm{text: text}, c, true)
				}
			}
		}
		first := ""
		total := func() {
			for _, c := range from.columns {
				if c.key {
					if len(by) == 0 || first != c.name {
						by = append(by, joinTerm{text: l.ref(c) + down()})
					}
				}
			}
		}
		switch n := r.IntN(6); {
		case n < 3 && from.keyed:
			if d.one(2) && !from.one {
				c := l.plain()
				first = c.name
				by = append(by, joinTerm{text: l.ref(c) + down()})
			}
			total()
			limits()
			out.limited = true
		case inner || n == 3 || from.limited:
		default:
			if d.one(3) && len(l.list) > 1 && l.aliases[len(l.aliases)-1] != "" {
				by = append(by, joinTerm{text: l.aliases[len(l.aliases)-1] + down()})
			} else {
				by = append(by, joinTerm{text: l.ref(l.plain()) + down()})
			}
		}
	case kind < 11:
		verb += "distinct "
		for range 1 + r.IntN(2) {
			if d.one(4) {
				e, c := l.expression()
				l.add(e, c, false)
			} else {
				c := l.column()
				l.add(joinTerm{text: l.ref(c)}, c, true)
			}
			l.columns[len(l.columns)-1].key = true
		}
		out.keyed = true
		if limited := d.one(2); limited || !inner && d.one(2) {
			for i, c := range l.columns {
				value := func(t joinTerm) string {
					text, _, _ := strings.Cut(t.text, " as ")
					if strings.Contains(text, " ") || strings.Contains(text, "(") {
						// Two spellings of an expression are two values.
						return text
					}
					return strings.TrimPrefix(text, from.qualifier+".")
				}
				if len(l.list[i].args) == 0 && slices.ContainsFunc(l.list[:i], func(t joinTerm) bool { return value(t) == value(l.list[i]) }) {
					// It is the value of a column before it. Two parameters are two values.
					continue
				}
				if l.aliases[i] == "" {
					c.name = l.ref(c)
				}
				by = append(by, joinTerm{text: c.name + down()})
			}
			if limited {
				limits()
			}
		}
	default:
		grouped := kind < 15
		out.keyed, out.one = true, !grouped
		if grouped {
			seen := []string{}
			for range 1 + r.IntN(2) {
				c := l.column()
				e := joinTerm{text: l.ref(c)}
				column := true
				if d.one(4) {
					e, c = l.expression()
					column = false
				}
				if slices.ContainsFunc(seen, func(s string) bool {
					return strings.ReplaceAll(s, from.qualifier+".", "") == strings.ReplaceAll(e.text, from.qualifier+".", "")
				}) || len(e.args) > 0 {
					continue
				}
				seen = append(seen, e.text)
				group = append(group, e)
				if c.key = true; !d.one(6) {
					l.add(e, c, column)
				} else {
					out.keyed = false
				}
			}
			if group == nil {
				c := l.column()
				e := joinTerm{text: l.ref(c)}
				group, c.key = append(group, e), true
				l.add(e, c, true)
			}
		}
		for range 1 + r.IntN(2) {
			l.add(l.aggregate())
		}
		if grouped && d.one(4) {
			having = append(having, joinTerm{text: d.pick("count(*) > 1", "count(*) = 1", group[0].text+" is not null")})
		}
		// ORDER BY takes the alias of another value that has the name of a term for the alias.
		hides := slices.ContainsFunc(group, func(g joinTerm) bool { return slices.Contains(l.aliases, g.text) })
		if grouped && !hides && !d.one(3) {
			limited := !d.one(3)
			if limited || !inner {
				if d.one(3) {
					by = append(by, joinTerm{text: "count(*)" + down()})
				}
				n := len(group)
				if !limited {
					n = 1 + r.IntN(n)
				}
				for _, g := range group[:n] {
					by = append(by, joinTerm{text: g.text + down()})
				}
				if limited {
					limits()
				}
			}
		}
	}
	if kind < 11 && from.one && limit == "" && !inner && d.one(3) {
		limits()
	}
	text := joinTerm{text: verb}
	join := func(word, between string, terms []joinTerm) {
		for i, t := range terms {
			text.text += []string{word, between}[min(i, 1)] + t.text
			text.args = append(text.args, t.args...)
		}
	}
	join("", ", ", l.list)
	join(" from ", "", []joinTerm{from.joinTerm})
	join(" where ", " and ", where)
	join(" group by ", ", ", group)
	join(" having ", " and ", having)
	join(" order by ", ", ", by)
	if limit != "" {
		text.text += " limit " + limit
	}
	out.columns = l.columns
	return text, out
}

// plain draws a column whose name no alias of the list has, where nothing can stand before it.
func (l *cteLevel) plain() cteColumn {
	for range 8 {
		if c := l.column(); l.from.qualifier != "" || !slices.Contains(l.aliases, c.name) {
			return c
		}
	}
	return l.from.columns[0]
}

func (l *cteLevel) expression2() (joinTerm, cteColumn, bool) {
	e, c := l.expression()
	return e, c, false
}

// aggregate draws a call.
func (l *cteLevel) aggregate() (joinTerm, cteColumn, bool) {
	d := l.d
	c := l.column()
	n := l.ref(c)
	c.key, c.divides = false, false
	switch d.r.IntN(8) {
	case 0, 1, 2:
		return joinTerm{text: "count(*)"}, cteColumn{}, false
	case 3:
		return joinTerm{text: d.pick("count(", "count(distinct ") + n + ")"}, cteColumn{}, false
	case 4, 5:
		if o, ok := l.number(); ok {
			f := d.pick("sum", "sum", "avg")
			return joinTerm{text: f + "(" + l.ref(o) + ")"}, cteColumn{real: f == "avg"}, false
		}
	case 6:
		if o, ok := l.number(); ok {
			return joinTerm{text: d.pick("max", "min") + "(6 / " + l.ref(o) + ")"}, cteColumn{}, false
		}
	}
	return joinTerm{text: d.pick("min", "max") + "(" + n + ")"}, c, false
}

func (d *cteDraw) call() Call {
	c := Call{Query: true, Supported: true}
	for i, t := range d.with {
		c.Src += []string{"with ", ", "}[min(i, 1)] + t.text
		c.Args = append(c.Args, t.args...)
	}
	if d.with != nil {
		c.Src += " "
	}
	c.Src += d.last.text
	c.Args = append(c.Args, d.last.args...)
	return c
}

// refused draws a statement that s4ql refuses with advice, and puts the one that the advice leads to in
// the queue.
func (s *cteSequence) refused(r Rand) Call {
	pick := func(options ...string) string { return options[r.IntN(len(options))] }
	where := pick("", "", " where h > 1", " where g = 1", " where s is not null")
	refuse := func(why, src, advice, follow string) Call {
		if follow != "" {
			s.queue = append(s.queue, Call{Src: follow, Query: true, Supported: true, Follows: why})
		}
		return Call{Src: src, Query: true, Refusal: why, Advice: advice}
	}
	// same is refuse for a statement that must give the rows of src in SQLite, in any order.
	same := func(why, src, advice, follow string) Call {
		c := refuse(why, src, advice, follow)
		s.queue[len(s.queue)-1].Rewrites = src
		return c
	}
	// Whether a statement is refused for a LIMIT depends on its table, so its text alone is supported.
	ties := func(why, src, advice, follow string) Call {
		c := refuse(why, src, advice, follow)
		c.Supported = true
		return c
	}
	a := pick("g", "s", "h")
	switch r.IntN(12) {
	case 0:
		return ties("order by the key of the body", fmt.Sprintf("select %v from (select %[1]v, k from items%v) as x order by %[1]v limit 3", a, where), "can tie in the ORDER BY; order by k too",
			fmt.Sprintf("select %v from (select %[1]v, k from items%v) as x order by %[1]v, k limit 3", a, where))
	case 1:
		return ties("show the key of the body", fmt.Sprintf("with x as (select %v from items%v) select %[1]v from x order by %[1]v limit 3", a, where), "add k to its list, and order by it too",
			fmt.Sprintf("with x as (select %v, k from items%v) select %[1]v from x order by %[1]v, k limit 3", a, where))
	case 2:
		return ties("order by the groups of the body", fmt.Sprintf("select n from (select %v, count(*) as n from items%v group by %[1]v) as x order by n desc limit 2", a, where), "order by "+a+" too",
			fmt.Sprintf("select n from (select %v, count(*) as n from items%v group by %[1]v) as x order by n desc, %[1]v limit 2", a, where))
	case 3:
		return refuse("move the order out of the body", fmt.Sprintf("with x as (select k, %v from items%v order by %[1]v desc, k) select * from x", a, where), "ORDER BY without LIMIT in a CTE or a subquery in FROM; move it to the SELECT that reads the rows",
			fmt.Sprintf("with x as (select k, %v from items%v) select * from x order by %[1]v desc, k", a, where))
	case 4:
		return refuse("leave out RECURSIVE", fmt.Sprintf("with recursive x as (select k, %v from items%v) select %[1]v from x", a, where), "leave out RECURSIVE where no CTE reads itself",
			fmt.Sprintf("with x as (select k, %v from items%v) select %[1]v from x", a, where))
	case 5:
		return refuse("leave out the hint", "with x as "+pick("materialized", "not materialized")+" (select k from items"+where+") select k from x", "MATERIALIZED; leave out the hint",
			"with x as (select k from items"+where+") select k from x")
	case 6:
		if s.form(2) == 0 {
			return same("write the table of the body beside another", "with x as (select k, g from items where h > 1) select * from x join owners as o on o.k = x.g", "with its conditions in WHERE; write what its list has for each of its columns, also those that * shows, in every clause, with AS and its name in the SELECT, and the value of an alias where anything but a lone term of ORDER BY names one that is no column of the FROM of its SELECT",
				"select x.k, x.g, o.* from items as x join owners as o on o.k = x.g where x.h > 1")
		}
		return same("write the table of the body beside another", "with x as (select k, g from items where h > 1) select x.k, o.s from x join owners as o on o.k = x.g", "write its table in its place, with its conditions in WHERE",
			"select x.k, o.s from items as x join owners as o on o.k = x.g where x.h > 1")
	case 7:
		value, qualified := "1", "1"
		switch s.form(6) {
		case 0:
			return same("write the table of the body in a left join", "select i.k, x.h from items as i left join (select k, h from owners where s = 'a') as x on x.k = i.g", "write its table in its place, with its conditions in ON",
				"select i.k, x.h from items as i left join owners as x on x.k = i.g and x.s = 'a'")
		case 1:
			return same("write the table of the body in a left join", "select i.k from items as i left join (select k, 1 as found from owners where s = 'a') as x on x.k = i.g where x.found is null", "and test k for NULL in its place",
				"select i.k from items as i left join owners as x on x.k = i.g and x.s = 'a' where x.k is null")
		case 2:
			return refuse("write the table of the body in a left join", "select i.k, x.e from items as i left join (select k, exists (select 1 from items where g = 1) as e from owners) as x on x.k = i.g", "no general rewrite as one SELECT gives these rows; run its SELECT and the rest as two statements",
				"select k, exists (select 1 from items where g = 1) as e from owners")
		case 3:
			value, qualified = "coalesce(g, 0)", "coalesce(x.g, 0)"
		case 4:
			value, qualified = "case when s is null then 'none' else s end", "case when x.s is null then 'none' else x.s end"
		}
		return same("write the table of the body in a left join", "select i.k, x.v from items as i left join (select k, "+value+" as v from owners where h > 1) as x on x.k = i.g", "and a value that it computes as CASE WHEN k IS NOT NULL THEN the value END",
			"select i.k, case when x.k is not null then "+qualified+" end as v from items as i left join owners as x on x.k = i.g and x.h > 1")
	case 8:
		switch s.form(3) {
		case 0:
			return same("join and group", "with x as (select g, count(*) as n from items group by g) select o.k, n from owners as o join x on x.g = o.k where n > 1", "with the conditions on an aggregate in HAVING",
				"select o.k, count(*) as n from items as i join owners as o on o.k = i.g group by o.k having count(*) > 1")
		case 1:
			return refuse("join and group", "with x as (select g, count(*) as n from items group by g) select x.g, o.k from x join owners as o on o.k = x.n", "no general rewrite as one SELECT gives these rows; run its SELECT and the rest as two statements",
				"select g, count(*) as n from items group by g")
		}
		return same("join and group", "with x as (select g, count(*) as n from items group by g) select o.k, n from owners as o join x on x.g = o.k", "join its table to the other, with its WHERE and HAVING, and GROUP BY the primary key of the other",
			"select o.k, count(*) as n from items as i join owners as o on o.k = i.g group by o.k")
	case 9:
		return refuse("leave out the CTE that nothing reads", "with x as (select k from owners order by k) select k, "+a+" from items"+where, "part of a CTE that nothing reads; leave out the CTE", "select k, "+a+" from items"+where)
	case 10:
		return refuse("run the parts of a compound alone", "select k from (select k from items"+where+" union all select k from owners) as x", "run each SELECT in a statement of its own", "")
	}
	return refuse("run the subquery alone", "with x as (select k, h from items"+where+") select k from owners where k = (select max(h) from x)", "CTE in a subquery; run the subquery in a statement of its own",
		"with x as (select k, h from items"+where+") select max(h) from x")
}
