package stmttest

import (
	"fmt"
	"slices"
	"strings"
)

// unionSequence draws the calls of [Profile.Union]: selects joined by UNION ALL and UNION, of the tables
// notes and tags, writes to the two, and their setup again now and then. The columns hold few values and
// NULL, so that a row is there twice in one arm and in two, and h holds zeros, so that a division fails
// on some rows.
type unionSequence struct {
	setup []string
	// indexes are the names of the indexes of the setup.
	indexes []string
	// queue holds the setup, and the calls that follow a refusal.
	queue []Call
}

// newUnionSequence draws the rows and the indexes of the tables.
func newUnionSequence(r Rand) *unionSequence {
	pick := func(options ...string) string { return options[r.IntN(len(options))] }
	s := &unionSequence{setup: []string{
		"create table if not exists notes (k int primary key, g int, h int not null, s text) strict, without rowid",
		"create table if not exists tags (k int primary key, g int, h int not null, s text) strict, without rowid",
	}}
	index := func(name, table, columns string) {
		s.setup = append(s.setup, fmt.Sprintf("create index if not exists %v on %v (%v)", name, table, columns))
		s.indexes = append(s.indexes, name)
	}
	index("notes_g", "notes", pick("g", "g, s", "g desc, h", "g, k desc"))
	if r.IntN(3) > 0 {
		index("notes_h", "notes", pick("h", "h, g", "h desc, s"))
	}
	index("tags_g", "tags", pick("g", "g desc"))
	row := func(table string, k int) {
		h := pick("1", "1", "2", "3", "-1")
		if r.IntN(9) == 0 {
			h = "0"
		}
		s.setup = append(s.setup, fmt.Sprintf("insert into %v values (%v, %v, %v, %v) on conflict (k) do nothing", table, k+1,
			pick("1", "1", "2", "3", "null"), h, pick("'a'", "'a'", "'b'", "'B'", "null")))
	}
	for k := range 4 + r.IntN(4) {
		row("notes", k)
	}
	for k := range 3 + r.IntN(4) {
		row("tags", k)
	}
	for _, src := range s.setup {
		s.queue = append(s.queue, Call{Src: src, Supported: true})
	}
	return s
}

// next call: one of the queue, a compound, a write, or the setup.
func (s *unionSequence) next(r Rand) Call {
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
	case 5:
		return s.failed(r)
	case 6, 7:
		return s.divided(r)
	case 8:
		return s.mixed(r)
	}
	return (&unionDraw{r: r}).statement()
}

func (s *unionSequence) write(r Rand) Call {
	number := func(null bool) any {
		if null && r.IntN(3) == 0 {
			return nil
		}
		return int64(r.IntN(4))
	}
	text := []any{"a", "a", "b", nil}[r.IntN(4)]
	key := int64(1 + r.IntN(9))
	table := []string{"notes", "tags"}[r.IntN(2)]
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

// unionType is the type of the values of a column: an integer, a text, or a real.
type unionType string

const (
	unionInteger unionType = "integer"
	unionText    unionType = "text"
	unionReal    unionType = "real"
)

// unionColumn is a column that a select can name.
type unionColumn struct {
	name string
	of   unionType
	// value is the text of a column of a result, and of the others "".
	value string
	// source is the column of a table that a column of a result is, with the name of the table, or "".
	source string
}

// unionFrom is what a select reads.
type unionFrom struct {
	joinTerm
	columns []unionColumn
	// joined is whether it is a join, or a body with one.
	joined bool
}

// unionDraw is a statement as it is drawn.
type unionDraw struct {
	r     Rand
	names int
	with  []joinTerm
	// shared is a common table expression that several arms can read, or nil.
	shared *unionFrom
	// deep is whether an arm is a compound already.
	deep bool
}

func (d *unionDraw) pick(options ...string) string { return options[d.r.IntN(len(options))] }

func (d *unionDraw) one(n int) bool { return d.r.IntN(n) == 0 }

// typed are the columns that are not NULL in every arm, which have a type.
func typed(columns []unionColumn) []unionColumn {
	return slices.DeleteFunc(slices.Clone(columns), func(c unionColumn) bool { return c.value == "null" })
}

func (d *unionDraw) name(prefix string) string {
	d.names++
	return fmt.Sprint(prefix, d.names)
}

// table draws a table, or a join of two or of three.
func (d *unionDraw) table(joined bool) unionFrom {
	unionColumns := []unionColumn{{name: "k", of: unionInteger}, {name: "g", of: unionInteger}, {name: "h", of: unionInteger}, {name: "s", of: unionText}}
	if !joined {
		return unionFrom{joinTerm: joinTerm{text: d.pick("notes", "notes", "tags")}, columns: unionColumns}
	}
	const inner, left = "notes as i join tags as o on o.k = i.g", "notes as i left join tags as o on o.k = i.g"
	from := unionFrom{joined: true, joinTerm: joinTerm{text: d.pick(inner, inner, left, left, "tags as o left join notes as i on i.g = o.k and i.h > 0",
		inner+" join notes as p on p.g = o.k", inner+" left join tags as p on p.g = i.g", left+" join tags as p on p.k = i.h")}}
	tables := []string{"i.", "o."}
	if strings.Contains(from.text, " as p ") {
		tables = append(tables, "p.")
	}
	for _, t := range tables {
		for _, c := range unionColumns {
			from.columns = append(from.columns, unionColumn{name: t + c.name, of: c.of})
		}
	}
	return from
}

// column of the type of, or "" where there is none.
func (d *unionDraw) column(from unionFrom, of unionType) string {
	var names []string
	for _, c := range from.columns {
		if c.of == of {
			names = append(names, c.name)
		}
	}
	if names == nil {
		return ""
	}
	return d.pick(names...)
}

// value of the type of over the columns of from. It is a column alone if plain says so. No column of the tables is
// a real, so one of that type is an integer times a real.
func (d *unionDraw) value(from unionFrom, of unionType, plain bool) joinTerm {
	literal := map[unionType][]string{unionInteger: {"1", "2", "3", "null"}, unionText: {"'a'", "'b'", "'p'", "null"}, unionReal: {"1.0", "2.5", "0.0", "-0.0", "0.0 * -1", "null"}}[of]
	c := d.column(from, of)
	if of == unionReal && (plain || from.joined) {
		// The models of a join and of a DISTINCT hold no real.
		return joinTerm{text: "null"}
	}
	if n := d.column(from, unionInteger); c == "" && of == unionReal && n != "" && !d.one(5) {
		return joinTerm{text: n + d.pick(" * 1.0", " * 0.5", " * 0.0", " * 0.0", " * -0.0")}
	}
	if c == "" {
		return joinTerm{text: d.pick(literal...)}
	}
	if plain || !d.one(3) {
		return joinTerm{text: c}
	}
	switch of {
	case unionText:
		return joinTerm{text: d.pick("lower("+c+")", c+" || 'x'", "coalesce("+c+", 'a')", "case when "+c+" = 'b' then 'a' else "+c+" end", d.pick(literal...))}
	case unionReal:
		return joinTerm{text: d.pick(c+" * 2.0", c+" + 1.5", d.pick(literal...))}
	}
	switch d.r.IntN(7) {
	case 0:
		return joinTerm{text: "6 / " + c}
	case 1:
		return joinTerm{text: c + " + ?", args: []any{int64(d.r.IntN(3))}}
	case 2:
		return joinTerm{text: d.pick("coalesce("+c+", 0)", "nullif("+c+", 1)", "case "+c+" when 1 then 2 else "+c+" end")}
	case 3:
		return joinTerm{text: d.pick(literal...)}
	}
	return joinTerm{text: c + d.pick(" + 1", " - 1", " * 2")}
}

// condition over the columns of from.
func (d *unionDraw) condition(from unionFrom) joinTerm {
	n, s := d.column(from, unionInteger), d.column(from, unionText)
	switch k := d.r.IntN(12); {
	case k < 2 && s != "":
		return joinTerm{text: s + d.pick(" = 'a'", " <> 'a'", " in ('a', 'b')", " like 'B'", " is null", " is not null")}
	case n == "":
		return joinTerm{text: d.pick("1 = 1", "1 = 0")}
	case k == 2:
		return joinTerm{text: "6 / " + n + d.pick(" > 1", " < 7", " <> 2")}
	case k == 3:
		return joinTerm{text: "(" + n + " = 1 or " + n + d.pick(" is null", " > 2", " in (2, 3)") + ")"}
	case k == 4:
		return joinTerm{text: n + d.pick(" in (1, 2)", " not in (1, 7)", " in (null, 3)", " is null", " is not null")}
	case k == 5:
		return joinTerm{text: n + d.pick(" = ", " >= ", " < ") + "?", args: []any{int64(1 + d.r.IntN(3))}}
	case k == 6:
		return joinTerm{text: d.pick("1 = 0", n+" = (select max(g) from tags)", "exists (select * from tags where h = 1)")}
	}
	return joinTerm{text: n + d.pick(" = ", " = ", " > ", " >= ", " < ", " <> ") + d.pick("1", "1", "2", "3")}
}

// add the terms, with word before the first and between before each other one.
func (t *joinTerm) add(word, between string, terms ...joinTerm) {
	for i, o := range terms {
		t.text += []string{word, between}[min(i, 1)] + o.text
		t.args = append(t.args, o.args...)
	}
}

// arm draws a select with result columns of the types. It gives the name of each, all of them different
// where named says so.
func (d *unionDraw) arm(types []unionType, named bool) (joinTerm, []unionColumn) {
	r := d.r
	var out []unionColumn
	var list, where, group, having []joinTerm
	table := ""
	verb := "select "
	add := func(v joinTerm, of unionType) {
		name := v.text
		if at := strings.LastIndex(name, "."); at >= 0 && !strings.ContainsAny(name, " (") {
			name = name[at+1:]
		}
		plain := name != "null" && !strings.ContainsAny(name, " ('?") && (name[0] < '0' || name[0] > '9')
		taken := slices.ContainsFunc(out, func(c unionColumn) bool { return c.name == name })
		if named && (!plain || taken) || d.one(6) {
			name = d.name("n")
			v.text += " as " + name
		} else if !plain {
			name = ""
		}
		value, _, _ := strings.Cut(v.text, " as ")
		source := ""
		if plain {
			if source = value; !strings.Contains(source, ".") {
				source = table + "." + source
			}
		}
		list, out = append(list, v), append(out, unionColumn{name, of, value, source})
	}
	kind := r.IntN(20)
	if kind == 19 && !d.deep {
		// A compound of its own, which only a subquery in FROM can hold.
		d.deep = true
		inner, columns := d.compound(types, true)
		d.deep = false
		inner.text = "select * from (" + inner.text + ")"
		for i := range columns {
			columns[i].source = ""
		}
		return inner, columns
	}
	if kind == 18 {
		// No FROM.
		for _, of := range types {
			v := joinTerm{text: map[unionType]string{unionInteger: d.pick("1", "2", "null", "6 / 3"), unionText: d.pick("'a'", "'b'", "null"), unionReal: d.pick("1.0", "0.0", "-0.0", "0.0 * -1", "null")}[of]}
			if of == unionInteger && d.one(4) {
				v = joinTerm{text: "?", args: []any{int64(1 + r.IntN(2))}}
			}
			add(v, of)
		}
		text := joinTerm{text: "select "}
		text.add("", ", ", list...)
		return text, out
	}
	from := d.table(kind >= 14 && kind < 17)
	switch {
	case kind == 17:
		// Over a body.
		inner := joinTerm{text: "select * from " + from.text}
		if d.one(2) {
			inner = joinTerm{text: "select k, g, h, s from " + from.text + " order by k" + d.pick("", " desc") + " limit " + d.pick("2", "3", "9")}
		} else {
			inner.add(" where ", " and ", d.condition(from))
		}
		from.joinTerm = joinTerm{text: "(" + inner.text + ") as q", args: inner.args}
	case d.shared != nil && !d.one(4):
		from = *d.shared
	}
	if table = from.text; strings.HasSuffix(table, " as q") {
		table = "q"
	}
	for range r.IntN(3) {
		where = append(where, d.condition(from))
	}
	switch {
	case kind < 8 || kind >= 14:
		for _, of := range types {
			add(d.value(from, of, false), of)
		}
	case kind < 10:
		verb = "select distinct "
		for _, of := range types {
			add(d.value(from, of, true), of)
		}
	default:
		grouped := kind < 13
		for i, of := range types {
			c := d.column(from, of)
			if c != "" && grouped && (i == 0 || d.one(3)) {
				if v := (joinTerm{text: c}); !slices.ContainsFunc(group, func(g joinTerm) bool { return g.text == c }) {
					group = append(group, v)
				}
				add(joinTerm{text: c}, of)
				continue
			}
			n := d.column(from, unionInteger)
			switch {
			case of == unionInteger && n != "":
				add(joinTerm{text: d.pick("count(*)", "count(*)", "sum("+n+")", "max(6 / "+n+")", "count(distinct "+n+")", "min("+n+")")}, of)
			case of == unionInteger:
				add(joinTerm{text: "count(*)"}, of)
			case c != "":
				add(joinTerm{text: d.pick("min(", "max(") + c + ")"}, of)
			case of == unionReal && n != "" && !from.joined:
				add(joinTerm{text: d.pick("avg("+n+")", "sum("+n+" * 1.0"+callOrder(d.pick, n, "", n)+")")}, of)
			default:
				add(joinTerm{text: "null"}, of)
			}
		}
		if group != nil && d.one(3) {
			having = append(having, joinTerm{text: d.pick("count(*) > 1", "count(*) = 1", group[0].text+" is not null")})
		}
		if group == nil && !slices.ContainsFunc(list, func(v joinTerm) bool { return strings.Contains(v.text, "(") }) {
			list[0], out[0] = joinTerm{text: "null as z0"}, unionColumn{name: "z0", of: types[0], value: "null"}
		}
	}
	text := joinTerm{text: verb}
	text.add("", ", ", list...)
	text.add(" from ", "", from.joinTerm)
	text.add(" where ", " and ", where...)
	text.add(" group by ", ", ", group...)
	text.add(" having ", " and ", having...)
	return text, out
}

// compound draws two to four arms with result columns of the types.
func (d *unionDraw) compound(types []unionType, named bool) (joinTerm, []unionColumn) {
	arms := []int{2, 2, 2, 2, 3, 3, 4}[d.r.IntN(7)]
	if d.deep {
		arms = 2
	}
	operators := []string{" union all "}
	if d.r.IntN(2) == 0 {
		if operators = []string{" union "}; d.one(3) {
			operators = []string{" union ", " union all "}
		}
	}
	text, columns := d.arm(types, named)
	for range arms - 1 {
		arm, others := d.arm(types, false)
		text.text += d.pick(operators...) + arm.text
		text.args = append(text.args, arm.args...)
		for i, c := range others {
			// An alias of a later arm is a name for ORDER BY too.
			if columns[i].value == "null" {
				columns[i].value = c.value
			}
			if columns[i].name == "" && strings.HasPrefix(c.name, "n") && c.name != c.value {
				columns[i].name = c.name
			}
		}
	}
	return text, columns
}

func (d *unionDraw) types() []unionType {
	var types []unionType
	for range []int{1, 2, 2, 2, 3}[d.r.IntN(5)] {
		types = append(types, []unionType{unionInteger, unionInteger, unionInteger, unionText, unionText, unionReal}[d.r.IntN(6)])
	}
	return types
}

// ordered adds an ORDER BY of the columns to the text, of all of them with a LIMIT, by position or by name.
func (d *unionDraw) ordered(text *joinTerm, columns []unionColumn, limited bool) {
	var by []joinTerm
	for _, i := range d.permutation(len(columns)) {
		term := fmt.Sprint(i + 1)
		name := columns[i].name
		// SQLite takes the name of a column of a table for the first result column that is it, whatever its alias. In a
		// join the name alone is one of several tables, and no name in that arm.
		if name != "" && (!strings.Contains(columns[i].value, ".") || name[0] == 'n') && !slices.ContainsFunc(columns[:i], func(c unionColumn) bool {
			return c.name == name || strings.TrimPrefix(c.value, "i.") == name || c.value == columns[i].value
		}) && !d.one(3) {
			term = name
		}
		// So it takes the column of the table, with its table or without.
		if source := columns[i].source; source != "" && d.one(4) && !slices.ContainsFunc(columns[:i], func(c unionColumn) bool { return c.source == source }) {
			if term = source; !strings.Contains(columns[i].value, ".") && d.one(2) {
				term = columns[i].value
			}
		}
		by = append(by, joinTerm{text: term + d.pick("", "", " desc", " desc", " asc")})
		if !limited && d.one(3) {
			break
		}
	}
	text.add(" order by ", ", ", by...)
	if limited {
		text.text += " limit " + d.pick("0", "1", "2", "2", "3", "4", "50")
	}
}

func (d *unionDraw) permutation(n int) []int {
	all := make([]int, n)
	for i := range all {
		j := d.r.IntN(i + 1)
		all[i], all[j] = all[j], i
	}
	return all
}

// statement draws a compound as a statement, or one in a body with a select over it.
func (d *unionDraw) statement() Call {
	types := d.types()
	if d.one(4) {
		// A common table expression that the arms read.
		shared, columns := d.arm([]unionType{unionInteger, unionInteger, unionText, unionReal}, true)
		name := d.name("x")
		d.with = append(d.with, joinTerm{text: name + " as (" + shared.text + ")", args: shared.args})
		if columns = typed(columns); columns != nil {
			d.shared = &unionFrom{joinTerm: joinTerm{text: name}, columns: columns, joined: strings.Contains(shared.text, " join ")}
		}
	}
	body := d.one(2)
	text, columns := d.compound(types, body)
	switch {
	case !body && d.one(3):
		d.ordered(&text, columns, true)
	case !body && d.one(2):
		d.ordered(&text, columns, false)
	case body:
		if d.one(4) {
			d.ordered(&text, columns, true)
		}
		text = d.over(text, columns)
	}
	c := Call{Query: true, Supported: true}
	for i, t := range d.with {
		c.Src += []string{"with ", ", "}[min(i, 1)] + t.text
		c.Args = append(c.Args, t.args...)
	}
	if d.with != nil {
		c.Src += " "
	}
	c.Src += text.text
	c.Args = append(c.Args, text.args...)
	return c
}

// over draws a select of the compound body with the columns.
func (d *unionDraw) over(body joinTerm, columns []unionColumn) joinTerm {
	columns = slices.Clone(columns)
	var from unionFrom
	if d.one(2) {
		name, list := d.name("x"), ""
		if d.one(3) {
			var names []string
			for i := range columns {
				columns[i].name = d.name("m")
				names = append(names, columns[i].name)
			}
			list = "(" + strings.Join(names, ", ") + ")"
		}
		d.with = append(d.with, joinTerm{text: name + list + " as (" + body.text + ")", args: body.args})
		from.joinTerm = joinTerm{text: name}
	} else {
		from.joinTerm = joinTerm{text: "(" + body.text + ")", args: body.args}
		if !d.one(3) {
			from.text += " as " + d.name("q")
		}
	}
	from.columns = typed(columns)
	if len(from.columns) == 0 {
		return joinTerm{text: "select * from " + from.text, args: from.args}
	}
	var where, by []joinTerm
	for range []int{0, 0, 1, 1, 2}[d.r.IntN(5)] {
		where = append(where, d.condition(from))
	}
	first := from.columns[d.r.IntN(len(from.columns))]
	list, group, limit := "*", "", ""
	switch d.r.IntN(10) {
	case 0, 1:
		if d.one(2) {
			for _, i := range d.permutation(len(columns)) {
				by = append(by, joinTerm{text: columns[i].name + d.pick("", " desc")})
			}
			limit = d.pick("1", "2", "3", "0")
		}
	case 2:
		list = first.name
	case 3:
		list = "distinct " + first.name
		if d.one(2) {
			by = append(by, joinTerm{text: first.name + d.pick("", " desc")})
			limit = d.pick("", "2")
		}
	case 4, 5:
		list, group = first.name+", count(*) as n", " group by "+first.name
		if d.one(3) {
			group += " having count(*) > 1"
		}
		if d.one(2) {
			by = append(by, joinTerm{text: first.name + d.pick("", " desc")})
		}
	case 6:
		list = "count(*), min(" + first.name + "), max(" + first.name + ")"
	case 8, 9:
		return d.alike(from, where)
	default:
		v := d.value(from, first.of, false)
		text := joinTerm{text: "select " + v.text + " as v", args: v.args}
		text.add(" from ", "", from.joinTerm)
		text.add(" where ", " and ", where...)
		return text
	}
	text := joinTerm{text: "select " + list}
	text.add(" from ", "", from.joinTerm)
	text.add(" where ", " and ", where...)
	text.text += group
	text.add(" order by ", ", ", by...)
	if limit != "" {
		text.text += " limit " + limit
	}
	return text
}

// alike draws a select over the compound from whose rows all show the same, as a column that the WHERE pins does. So it needs no
// ORDER BY, and a UNION ALL gives its rows to the statement as the arms give them, where an ORDER BY sorts them first. where are
// other conditions.
func (d *unionDraw) alike(from unionFrom, where []joinTerm) joinTerm {
	list := d.pick("5 as n", "'a' as t, 1 as n", "null as n")
	// A zero of a real column can have either sign, which = does not tell apart.
	if pinned := slices.DeleteFunc(slices.Clone(from.columns), func(c unionColumn) bool { return c.of == unionReal }); len(pinned) > 0 && !d.one(3) {
		c := pinned[d.r.IntN(len(pinned))]
		value := d.pick("1", "1", "2")
		list = d.pick(c.name, c.name, c.name+" + 1 as n", c.name+", 5 as n")
		if c.of == unionText {
			value = d.pick("'a'", "'a'", "'b'")
			list = d.pick(c.name, c.name, c.name+" || 'x' as n", c.name+", 5 as n")
		}
		// Before the other conditions or after them, one of which can fail.
		at := d.r.IntN(len(where) + 1)
		where = slices.Insert(where, at, joinTerm{text: c.name + " = " + value})
	}
	text := joinTerm{text: "select " + list}
	text.add(" from ", "", from.joinTerm)
	text.add(" where ", " and ", where...)
	return text
}

// failed draws a compound that SQLite refuses for its columns, its ORDER BY, or a name.
func (s *unionSequence) failed(r Rand) Call {
	pick := func(options ...string) string { return options[r.IntN(len(options))] }
	op := pick("union all", "union")
	body := func(src string) string {
		return pick(src, "select * from ("+src+")", "with x as ("+src+") select * from x")
	}
	src := ""
	switch r.IntN(6) {
	case 0:
		src = body("select k, g from notes " + op + " select k from tags")
	case 1:
		src = body("select k from notes " + op + " select k from tags " + pick("union", "union all") + " select k, s from notes")
	case 2:
		src = "select k, g from notes " + op + " select k, h from tags order by " + pick("3", "1, 4", "0", "g, 3")
	case 3:
		src = "select k, g from notes " + op + " select k, h from tags order by " + pick("s", "1, s", "nosuch", "k, s")
	case 4:
		src = body("select k from notes order by k " + op + " select k from tags")
	default:
		src = body("select k from " + pick("notes", "nosuch") + " " + op + " select nosuch from " + pick("tags", "nosuch2"))
	}
	return Call{Src: src, Query: true, Supported: true}
}

// divided draws a compound whose last select can divide by zero at a row, after the rows of those before it.
func (s *unionSequence) divided(r Rand) Call {
	pick := func(options ...string) string { return options[r.IntN(len(options))] }
	src := "select k, g from notes" + pick("", " where h > 1", " where g is not null") + pick(" union all ", " union all ", " union all ", " union ")
	if r.IntN(3) == 0 {
		src += pick("select h, g from notes where k > 2", "select 7, null", "select h, k from tags") + pick(" union all ", " union all ", " union ")
	}
	src += fmt.Sprintf("select 6 / (k - %v), g from tags", 1+r.IntN(6)) + pick("", "", " where h > 0")
	return Call{Src: pick(src, src, "select * from ("+src+")", "with x as ("+src+") select k from x where k > 0"), Query: true, Supported: true}
}

// mixed draws a compound with integers and reals in one column of a select, or of two.
func (s *unionSequence) mixed(r Rand) Call {
	pick := func(options ...string) string { return options[r.IntN(len(options))] }
	arms := []string{
		"select k, case when h > 1 then g else 1.5 end as v from notes" + pick("", " where g is not null"),
		pick("select k, g as v from tags", "select h as k, case when k > 2 then 2.0 else 1 end as v from tags", "select 7 as k, null as v", "select g as k, coalesce(g, 2.5) as v from notes"),
	}
	first := r.IntN(2)
	src := arms[first] + " union all " + arms[1-first]
	return Call{Src: pick(src, "select * from ("+src+")", "with x as ("+src+") select v, k from x where k > 1", "select count(v), count(*) from ("+src+") as x where k < 7"), Query: true, Supported: true}
}

// refused draws a statement that s4ql refuses, and puts one that it runs in the queue.
func (s *unionSequence) refused(r Rand) Call {
	pick := func(options ...string) string { return options[r.IntN(len(options))] }
	where := pick("", "", " where h > 1", " where g = 1", " where s is not null")
	op := pick("union all", "union")
	refuse := func(why, src, form, follow string) Call {
		s.queue = append(s.queue, Call{Src: follow, Query: true, Supported: true, Follows: why})
		return Call{Src: src, Query: true, Refusal: why, Form: form}
	}
	// Whether a statement is refused for its types or its LIMIT depends on its tables, so its text alone is
	// supported.
	late := func(why, src, form, follow string) Call {
		c := refuse(why, src, form, follow)
		c.Supported = true
		return c
	}
	a := pick("g", "s", "h")
	switch r.IntN(12) {
	case 0:
		return refuse("group for INTERSECT", fmt.Sprintf("select %v from notes%v intersect select %[1]v from tags", a, where), "INTERSECT",
			fmt.Sprintf("select %v from (select %[1]v, 1 as select_no from notes%v union select %[1]v, 2 from tags) group by %[1]v having count(*) = 2", a, where))
	case 1:
		return refuse("group for EXCEPT", fmt.Sprintf("select %v from notes%v except select %[1]v from tags", a, where), "EXCEPT",
			fmt.Sprintf("select %v from (select %[1]v, 1 as select_no from notes%v union select %[1]v, 2 from tags) group by %[1]v having max(select_no) = 1", a, where))
	case 2:
		return refuse("write IN for INTERSECT", "select h from notes"+where+" intersect select h from tags", "INTERSECT",
			"select distinct h from notes"+strings.Replace(where+" and h in (select h from tags)", " and", map[bool]string{true: " where", false: " and"}[where == ""], 1))
	case 3:
		return refuse("write NOT IN for EXCEPT", "select h from notes"+where+" except select h from tags", "EXCEPT",
			"select distinct h from notes"+strings.Replace(where+" and h not in (select h from tags)", " and", map[bool]string{true: " where", false: " and"}[where == ""], 1))
	case 4:
		return late("order the compound for a LIMIT", fmt.Sprintf("select k, %v from notes%v %v select k, %[1]v from tags limit 3", a, where, op), "LIMIT on a compound SELECT without ORDER BY",
			fmt.Sprintf("select k, %v from notes%v %v select k, %[1]v from tags order by 1, 2 limit 3", a, where, op))
	case 5:
		return late("order by every column for a LIMIT", fmt.Sprintf("select k, %v from notes%v %v select k, %[1]v from tags order by 2 desc limit 3", a, where, op), "LIMIT on a compound SELECT whose rows can tie in the ORDER BY",
			fmt.Sprintf("select k, %v from notes%v %v select k, %[1]v from tags order by 2 desc, 1 limit 3", a, where, op))
	case 6:
		return late("write one type for UNION", "select g from notes"+where+" union select h + 0.5 from tags order by 1", "values of several types in …",
			"select cast(g as real) as g from notes"+where+" union select h + 0.5 from tags order by 1")
	case 7:
		return late("write one type for ORDER BY", "select k, g from notes"+where+" union all select k, h + 0.5 from tags order by 2, 1", "values of several types in …",
			"select k, cast(g as real) + 0.5 as g from notes"+where+" union all select k, h + 0.5 from tags order by 2, 1")
	case 8:
		if r.IntN(2) == 0 {
			const mixed, reals = "select case when h > 1 then g else 1.5 end as g from notes", "select case when h > 1 then cast(g as real) else 1.5 end as g from notes"
			return late("write one type in an arm of a body", "select count(*) from ("+mixed+where+" union all select h * 1.0 from tags) as x where g > 1", "integers and reals in …",
				"select count(*) from ("+reals+where+" union all select h * 1.0 from tags) as x where g > 1.0")
		}
		return late("write one type in a body", "select count(*) from (select g from notes"+where+" union all select h * 1.0 from tags) as x where g > 1", "integers and reals in …",
			"select count(*) from (select cast(g as real) as g from notes"+where+" union all select h * 1.0 from tags) as x where g > 1.0")
	case 9:
		return refuse("move the order out of the compound", fmt.Sprintf("select * from (select k, %v from notes%v %v select k, %[1]v from tags order by 2, 1)", a, where, op), "ORDER BY without LIMIT in a CTE or a subquery in FROM",
			fmt.Sprintf("select * from (select k, %v from notes%v %v select k, %[1]v from tags) order by %[1]v, k", a, where, op))
	case 10:
		return refuse("write an EXISTS for each select", "select k from tags where exists (select * from notes"+where+" "+op+" select * from tags where h = 77)", "compound SELECT in EXISTS",
			"select k from tags where (exists (select * from notes"+where+") or exists (select * from tags where h = 77))")
	}
	return refuse("write a select for the row of VALUES", "select k, h from notes"+where+" "+op+" values (1, 1)", "VALUES in a compound SELECT", "select k, h from notes"+where+" "+op+" select 1, 1")
}
