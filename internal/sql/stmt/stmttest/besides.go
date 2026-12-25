package stmttest

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Besides is a join with a common table expression or a subquery in FROM beside another table, which s4ql
// refuses, as [DrawBesides] draws it, with what its advice says to do.
type Besides struct {
	Src  string
	Args []any
	// Apart names the first form in the statement for which no rewrite as one statement is known, or is "" for
	// a statement whose refusal must name one.
	Apart string
	// Bodies are the forms of its bodies and its joins, for counts.
	Bodies []string
	// Reads are the selects of the bodies and of the other tables, each a statement of its own.
	Reads []Call
	// Rest is the statement over tables that hold the rows of Reads, named read0, read1, and so on, with its
	// arguments: what an application does with them.
	Rest     string
	RestArgs []any
	// By says for some items of FROM after the first by which values of an earlier one their rows can be read.
	By []BesidesBy
	// Ordered reports whether the ORDER BY of the statement leaves no two rows tied.
	Ordered bool
}

// BesidesBy is an ON that has Column = Value, alone or beside AND, with a Column of the table that the Item of
// FROM is, and a column Value of the item Of before it.
type BesidesBy struct {
	Item, Of      int
	Column, Value string
}

// besidesRewrite is the part of the message of a refusal of a body beside another table that writes a statement.
const besidesRewrite = "beside another table; write this statement, which gives the same rows"

// FollowRewrite reads the message of a refusal of a body beside another table as an application does: the
// statement that it says to write in place of one with the arguments args, and its arguments. It gives false
// for a message that names no statement.
func FollowRewrite(message string, args []any) (string, []any, bool) {
	says, rest, ok := strings.Cut(message, ":\n")
	if !ok || !strings.Contains(says, besidesRewrite) {
		return "", nil, false
	}
	src := rest[:strings.LastIndexByte(rest, '\n')]
	_, order, ok := strings.Cut(says, ", with the arguments in the order ")
	if !ok {
		return src, args, true
	}
	order, _, _ = strings.Cut(order, ";")
	var ordered []any
	for n := range strings.SplitSeq(order, ", ") {
		i, err := strconv.Atoi(n)
		if err != nil || i < 1 || i > len(args) {
			return "", nil, false
		}
		ordered = append(ordered, args[i-1])
	}
	return src, ordered, true
}

// call of the statement, with the part of the message that says which of the two its advice is.
func (b Besides) call() Call {
	c := Call{Src: b.Src, Args: b.Args, Query: true, Refusal: "write the table of a body beside another", Advice: besidesRewrite, Besides: &b}
	if b.Apart != "" {
		c.Refusal, c.Advice = "run a body beside another table apart", "beside another table; no rewrite as one statement is known to give these rows"
	}
	return c
}

// besidesTables are the tables that [DrawBesides] reads, each with its columns, the key first, of which the
// first columns of a key or an index are integers.
var besidesTables = []struct {
	name    string
	columns []besidesColumn
}{
	{"items", []besidesColumn{{"k", false, true}, {"g", false, true}, {"h", false, false}, {"s", true, false}}},
	{"owners", []besidesColumn{{"k", false, true}, {"g", false, true}, {"h", false, false}, {"s", true, false}}},
	{"notes", []besidesColumn{{"n", false, true}, {"item", false, true}, {"mark", true, false}}},
}

type besidesColumn struct {
	name          string
	text, indexed bool
}

// besidesItem is an item of the FROM of the join.
type besidesItem struct {
	table int
	name  string
	// left reports whether it is after LEFT JOIN.
	left bool
	// guarded reports whether the WHERE of its body leaves out each row for which h + 1 has no value.
	guarded bool
	// body reports whether it is one, and listed whether its columns are a list and no *.
	body, listed bool
	// columns are those that the join can name.
	columns []besidesColumn
	// source stands in FROM, with its alias, and read is the select that gives the rows of the item alone.
	source, read joinTerm
}

func (i besidesItem) column(name string) (besidesColumn, bool) {
	at := slices.IndexFunc(i.columns, func(c besidesColumn) bool { return c.name == name })
	if at < 0 {
		return besidesColumn{}, false
	}
	return i.columns[at], true
}

type besidesDraw struct {
	r     Rand
	b     Besides
	items []besidesItem
	with  []joinTerm
	// unlisted holds the names without a table of columns of an item without a list.
	unlisted []string
}

func (d *besidesDraw) pick(options ...string) string { return options[d.r.IntN(len(options))] }
func (d *besidesDraw) one(n int) bool                { return d.r.IntN(n) == 0 }

// apart notes that the statement has a form for which no rewrite is known.
func (d *besidesDraw) apart(form string) {
	if d.b.Apart == "" {
		d.b.Apart = form
	}
}

func text(parts ...string) joinTerm { return joinTerm{text: strings.Join(parts, "")} }

// join the terms, with sep between them.
func joinAll(sep string, terms ...joinTerm) joinTerm {
	var all joinTerm
	for i, t := range terms {
		if i > 0 {
			all.text += sep
		}
		all.text += t.text
		all.args = append(all.args, t.args...)
	}
	return all
}

// DrawBesides draws a statement over the tables of [CTE]: of any form, or, if listed, of one whose refusal must
// name a rewrite as one statement. A join of such a rewrite needs at most an index on the column h of its table.
func DrawBesides(r Rand, listed bool) Besides {
	for {
		d := &besidesDraw{r: r}
		d.draw(listed)
		if !listed || d.b.Apart == "" {
			return d.b
		}
	}
}

func (d *besidesDraw) draw(listed bool) {
	count := 2
	if d.one(4) {
		count = 3
	}
	first := d.r.IntN(count)
	for i := range count {
		d.item(i, i == first || d.one(3), listed)
	}
	from := joinTerm{text: d.items[0].source.text, args: d.items[0].source.args}
	rest := text("read0 as ", d.items[0].name)
	for i := 1; i < count; i++ {
		op := d.pick(" join ", " join ", " inner join ", " cross join ")
		if d.items[i].left {
			op = d.pick(" left join ", " left join ", " left outer join ")
			if !listed && count == 2 && d.items[0].body && d.one(4) {
				// After a table, the refusal of the join itself would come first.
				op = " right join "
				d.apart("a right join")
			}
		}
		on := d.on(i, listed)
		if op == " right join " {
			// It keeps the rows of the table that match nothing, so all of them are read.
			d.b.By = nil
		}
		from = joinAll("", from, text(op), d.items[i].source, text(" on "), on)
		rest = joinAll("", rest, text(op, fmt.Sprintf("read%v as ", i), d.items[i].name, " on "), on)
	}
	list, after := d.around(listed)
	src := joinAll("", list, text(" from "), from, after)
	if d.with != nil {
		src = joinAll("", text("with "), joinAll(", ", d.with...), text(" "), src)
	}
	d.b.Src, d.b.Args = src.text, src.args
	alone := joinAll("", list, text(" from "), rest, after)
	d.b.Rest, d.b.RestArgs = alone.text, alone.args
	for _, i := range d.items {
		d.b.Reads = append(d.b.Reads, Call{Src: i.read.text, Args: i.read.args, Query: true, Supported: true})
	}
}

// item draws the i-th item of FROM, a body if body.
func (d *besidesDraw) item(i int, body, listed bool) {
	at := d.r.IntN(len(besidesTables))
	t := besidesTables[at]
	it := besidesItem{table: at, name: []string{"x", "y", "z"}[i], left: i > 0 && d.r.IntN(5) < 2, columns: t.columns}
	it.read = text("select * from ", t.name)
	if !body {
		it.source = text(t.name, " as ", it.name)
		if d.one(3) && !slices.ContainsFunc(d.items, func(b besidesItem) bool { return b.name == t.name }) {
			it.name, it.source = t.name, text(t.name)
		}
		d.items = append(d.items, it)
		return
	}
	it.body = true
	form := "a plain body"
	if it.left {
		form += " after LEFT JOIN"
	}
	var sel joinTerm
	if !listed && d.r.IntN(5) < 2 {
		sel, form = d.other(&it)
		d.apart(form)
	} else {
		sel = d.plain(&it)
	}
	d.b.Bodies = append(d.b.Bodies, form)
	it.read = sel
	switch d.r.IntN(5) {
	case 0, 1:
		it.source = joinAll("", text("("), sel, text(")", d.pick(" as ", " "), it.name))
	case 2:
		// An alias hides the name of the common table expression.
		name := "w" + it.name
		d.with = append(d.with, joinAll("", text(name, " as ("), sel, text(")")))
		it.source = text(name, " as ", it.name)
	default:
		d.with = append(d.with, joinAll("", text(it.name, " as ("), sel, text(")")))
		it.source = text(it.name)
	}
	d.items = append(d.items, it)
}

// plain draws a body of the forms that s4ql names a rewrite for, and the columns that it shows.
func (d *besidesDraw) plain(it *besidesItem) joinTerm {
	t := besidesTables[it.table]
	own, from := "", t.name
	switch d.r.IntN(4) {
	case 0:
		own = t.name + "."
	case 1:
		own, from = "q.", t.name+" as q"
	}
	list := "*"
	if !d.one(4) {
		it.listed, it.columns = true, nil
		var names []string
		for _, c := range t.columns {
			if !d.one(2) || c.indexed && it.columns == nil && d.one(2) {
				at := d.r.IntN(len(it.columns) + 1)
				it.columns = slices.Insert(it.columns, at, c)
				name := c.name
				if d.one(12) {
					name = strings.ToUpper(name)
				}
				names = slices.Insert(names, at, own+name)
			}
		}
		if !slices.ContainsFunc(it.columns, func(c besidesColumn) bool { return c.indexed }) {
			it.columns, names = append(it.columns, t.columns[1]), append(names, own+t.columns[1].name)
		}
		list = strings.Join(names, ", ")
	}
	sel := text("select ", list, " from ", from)
	_, hasH := it.column("h")
	switch it.guarded = hasH && d.one(3); {
	case it.guarded && d.one(2):
		sel = joinAll("", sel, text(" where "+own+"h < 100"))
	case it.guarded:
		sel = joinAll("", sel, text(" where "), d.condition(t.columns, own, 0), text(" and "+own+"h < 100"))
	case !d.one(4):
		sel = joinAll("", sel, text(" where "), d.condition(t.columns, own, 2))
	}
	return sel
}

// condition over the columns, each with own before it: one that no row makes fail.
func (d *besidesDraw) condition(columns []besidesColumn, own string, depth int) joinTerm {
	if depth > 0 && d.one(2) {
		op := d.pick(" and ", " or ")
		e := joinAll(op, d.condition(columns, own, depth-1), d.condition(columns, own, depth-1))
		if op == " or " && depth == 1 || op == " and " && strings.Contains(e.text, " or ") && !strings.Contains(e.text, "(") && depth == 1 {
			return joinAll("", text("("), e, text(")"))
		}
		return e
	}
	c := columns[d.r.IntN(len(columns))]
	name := own + c.name
	value := func() joinTerm {
		if c.text {
			if d.one(3) {
				return joinTerm{text: "?", args: []any{d.pick("a", "b", "c")}}
			}
			return text(d.pick("'a'", "'a'", "'B'", "'b'"))
		}
		if d.one(3) {
			return joinTerm{text: "?", args: []any{int64(d.r.IntN(5))}}
		}
		return text(d.pick("0", "1", "1", "2", "3", "5"))
	}
	op := d.pick(" = ", " = ", " <> ", " > ", " <= ", " < ", " >= ", " != ", " == ")
	switch d.r.IntN(8) {
	case 0:
		return text(name, d.pick(" is null", " is not null", " is not null"))
	case 1:
		return joinAll("", text(name, d.pick(" in (", " in (", " not in (")), joinAll(", ", value(), value()), text(")"))
	case 2:
		for _, o := range columns {
			if o.name != c.name && o.text == c.text {
				return text(name, op, own, o.name)
			}
		}
	case 3:
		return joinAll(op, value(), text(name))
	case 4:
		if d.one(3) {
			return text(name, " = null")
		}
	}
	return joinAll(op, text(name), value())
}

// other draws a body of a form that s4ql names no rewrite for, and gives the name of the form.
func (d *besidesDraw) other(it *besidesItem) (joinTerm, string) {
	t := besidesTables[it.table]
	key, by, word := t.columns[0], t.columns[1], t.columns[len(t.columns)-1]
	where := joinTerm{}
	if d.one(2) {
		where = joinAll("", text(" where "), d.condition(t.columns, "", 1))
	}
	it.listed = true
	show := func(columns ...besidesColumn) { it.columns = columns }
	column := func(name string, isText bool) besidesColumn { return besidesColumn{name: name, text: isText} }
	switch d.r.IntN(13) {
	case 0, 1:
		// A value under a name of its own, or under that of a column of the table.
		name, isText := d.pick("v", word.name), true
		value := d.pick("coalesce("+word.name+", '-')", "case when "+word.name+" is null then 'none' else "+word.name+" end", "'x'", "lower("+word.name+")", "ifnull("+word.name+", 'none')")
		if d.one(3) {
			name, isText, value = d.pick("v", "h"), false, d.pick("1", key.name+" + 1", "coalesce("+by.name+", 0)", by.name+" is null", "iif("+by.name+" = 1, 1, 0)")
		}
		show(key, by, column(name, isText))
		return joinAll("", text("select ", key.name, ", ", by.name, ", ", value, " as ", name, " from ", t.name), where), "a value in the list"
	case 2:
		show(key, column("p", false), column("t", true))
		return joinAll("", text("select ", key.name, ", ", by.name, " as p, ", word.name, " as t from ", t.name), where), "a column under another name"
	case 3:
		show(by, word)
		return joinAll("", text("select distinct ", by.name, ", ", word.name, " from ", t.name), where), "DISTINCT"
	case 4, 5:
		show(by, column("c", false), column("m", false))
		having := d.pick("", "", " having count(*) > 1")
		return joinAll("", text("select ", by.name, ", count(*) as c, max(", key.name, ") as m from ", t.name), where, text(" group by ", by.name, having)), "GROUP BY"
	case 6:
		show(column("m", false), column("c", false))
		return joinAll("", text("select ", d.pick("max", "min"), "(", key.name, ") as m, count(*) as c from ", t.name), where), "an aggregate"
	case 7:
		show(key, by)
		return joinAll("", text("select ", key.name, ", ", by.name, " from ", t.name), where, text(" order by ", key.name, d.pick(" desc", ""), " limit ", d.pick("1", "2", "3"))), "LIMIT"
	case 8:
		show(key, by, word)
		return text("select ", key.name, ", ", by.name, ", ", word.name, " from ", t.name, " where ",
			d.pick("coalesce("+word.name+", 'a') = 'a'", key.name+" + 1 > 2", "lower("+word.name+") = 'b'", word.name+" like 'A%'", by.name+" = (select max(k) from owners)", by.name+" in (select k from owners)")), "a computed condition"
	case 9:
		show(column("k", false), column("g", false), column("s", true))
		return text("select a.k, b.g, b.s from items as a ", d.pick("join", "left join"), " owners as b on b.k = a.g", d.pick("", " where a.h = 1")), "a join in the body"
	case 10:
		show(key, by)
		it.listed = true
		return joinAll("", text("select ", key.name, ", ", by.name, " from (select ", key.name, ", ", by.name, " from ", t.name), where, text(") as inside")), "a body in the body"
	}
	if d.one(2) {
		// Two rows can have one key, so it has another name.
		show(column("p", false), by)
		return joinAll("", text("select ", key.name, " as p, ", by.name, " from ", t.name), where, text(d.pick(" union all ", " union "), "select k, g from owners")), "a compound"
	}
	show(column("v", false), column("w", true))
	return text("select ", d.pick("1", "2"), " as v, 'a' as w"), "no table"
}

// ref names a column of the item i, and notes the form of a name whose table the text alone does not tell.
// inValue is that it stands in an expression of the select list without an alias.
func (d *besidesDraw) ref(i int, c besidesColumn, inValue bool) string {
	it := d.items[i]
	qualified := it.name + "." + c.name
	if !d.one(4) {
		return qualified
	}
	having := 0
	for _, o := range d.items {
		if _, ok := o.column(c.name); ok {
			having++
		}
	}
	if having > 1 {
		return qualified
	}
	// Only one item shows the column.
	var lists, others int
	for _, o := range d.items {
		if o.listed {
			lists++
		} else {
			others++
		}
	}
	switch {
	case it.listed && others == 0, !it.listed && others == 1 && lists > 0:
		if inValue {
			d.apart("a name without its table")
		}
		if !it.listed {
			d.unlisted = append(d.unlisted, c.name)
		}
	case lists == 0:
		d.unlisted = append(d.unlisted, c.name)
	default:
		d.apart("a name without its table")
	}
	return c.name
}

// on draws the ON of the i-th item.
func (d *besidesDraw) on(i int, listed bool) joinTerm {
	bare := func(name string) string {
		// With a * in each body, no list tells which item has the column.
		if !strings.Contains(name, ".") && !slices.ContainsFunc(d.items, func(o besidesItem) bool { return o.listed }) {
			d.apart("a name without its table")
		}
		return name
	}
	column := func(of int, indexed, isText bool) (string, bool) {
		var fits []besidesColumn
		for _, c := range d.items[of].columns {
			if c.text == isText && (c.indexed || !indexed) {
				fits = append(fits, c)
			}
		}
		if fits == nil {
			return "", false
		}
		return bare(d.ref(of, fits[d.r.IntN(len(fits))], false)), true
	}
	before := d.r.IntN(i)
	outer, ok := "", !d.one(12)
	if ok {
		outer, ok = column(before, false, false)
	}
	if !ok {
		outer = d.pick("1", "2")
	}
	var on joinTerm
	// A column that no key or index begins with needs an index first, as the message says.
	inner, ok := column(i, !d.one(10), false)
	if !ok {
		inner, ok = column(i, false, false)
	}
	switch op := d.pick(" = ", " = ", " == "); {
	case !listed && ok && d.one(12):
		d.apart("an ON without an equality")
		on = text(inner, d.pick(" > ", " <= ", " <> "), outer)
		inner = ""
	case !ok:
		on, inner = text("1 = 1"), ""
	case d.one(2):
		on = text(outer, op, inner)
	default:
		on = text(inner, op, outer)
	}
	bareName := func(name string) string { return name[strings.IndexByte(name, '.')+1:] }
	if outer != "1" && outer != "2" && inner != "" && !d.items[i].body {
		d.b.By = append(d.b.By, BesidesBy{Item: i, Of: before, Column: bareName(inner), Value: bareName(outer)})
	}
	// The condition could be the equality that an ON without one lacks.
	if d.b.Apart != "an ON without an equality" && d.one(3) {
		of := d.r.IntN(i + 1)
		more := d.condition(d.items[of].columns, d.items[of].name+".", 1)
		if strings.Contains(more.text, " or ") && !strings.HasPrefix(more.text, "(") {
			more = joinAll("", text("("), more, text(")"))
		}
		on = joinAll(" and ", on, more)
		if d.one(4) {
			on = joinAll("", text("("), on, text(")"))
		}
	}
	if !listed && d.one(6) {
		if value := d.guarded(i); value != "" {
			on = joinAll("", on, text(" and ", value))
			d.apart("a value in ON")
		}
	}
	return on
}

// guarded gives a condition that fails for a row that the body of one of the items up to the i-th leaves out,
// and for none that the body gives, or "" if none of them has one.
func (d *besidesDraw) guarded(i int) string {
	for _, it := range d.items[:i+1] {
		if it.guarded {
			return it.name + ".h + 1 " + d.pick("> 2", "<> 3", "<= 4")
		}
	}
	return ""
}

// around draws the select list, and the clauses after FROM.
func (d *besidesDraw) around(listed bool) (joinTerm, joinTerm) {
	grouped := d.one(5)
	distinct := !grouped && d.one(8)
	some := func() (int, besidesColumn) {
		i := d.r.IntN(len(d.items))
		return i, d.items[i].columns[d.r.IntN(len(d.items[i].columns))]
	}
	var list, order []string
	var group string
	groupOf := 0
	// The aliases that the clauses can name, and can be a column of a table that a body does not show.
	alias := ""
	switch {
	case grouped:
		i, c := some()
		group, groupOf = d.ref(i, c, false), i
		list = []string{d.pick(group, d.items[i].name+"."+c.name), d.pick("count(*)", "count(*) as total", "max("+d.items[i].name+"."+c.name+")")}
		order = []string{d.pick("1", group, "count(*)", "count(*) desc")}
	case d.one(3):
		star := "*"
		if d.one(2) {
			star = d.items[d.r.IntN(len(d.items))].name + ".*"
		}
		list = []string{star}
		if d.one(3) {
			i, c := some()
			list = append(list, d.ref(i, c, false))
		}
	default:
		for range 1 + d.r.IntN(4) {
			i, c := some()
			list = append(list, d.ref(i, c, false))
		}
	}
	if !grouped && d.one(3) {
		i, c := some()
		// An alias that is a column of a table, which a body may not show, or that is none.
		alias = d.pick("g", "h", "s", "mark", "v2", "v2")
		value := d.items[i].name + "." + c.name
		if d.one(2) || c.name == besidesTables[d.items[i].table].columns[0].name {
			value = "coalesce(" + value + ", " + map[bool]string{false: "0", true: "'-'"}[c.text] + ")"
		}
		list = append(list, value+" as "+alias)
	} else if !grouped && d.one(6) {
		i, c := some()
		list = append(list, "coalesce("+d.ref(i, c, true)+", "+map[bool]string{false: "0", true: "'-'"}[c.text]+")")
	}
	head := text("select ")
	if distinct {
		head = text("select distinct ")
	}
	if !distinct && !grouped && d.one(12) {
		// An argument in the list comes before those of the bodies in FROM.
		head = joinTerm{text: "select ? as given, ", args: []any{int64(7)}}
	}
	head = joinAll("", head, text(strings.Join(list, ", ")))

	var after joinTerm
	if d.one(2) {
		i := d.r.IntN(len(d.items))
		where := d.condition(d.items[i].columns, d.items[i].name+".", 2)
		if d.one(4) {
			j, c := some()
			where = joinAll(d.pick(" and ", " or "), where, text(d.ref(j, c, false), " is ", d.pick("null", "not null")))
		}
		if value := d.guarded(len(d.items) - 1); value != "" && !listed && d.one(2) {
			d.apart("a computed value in WHERE")
			if strings.Contains(where.text, " or ") {
				where = joinAll("", text("("), where, text(")"))
			}
			where = joinAll("", text(value, " and "), where)
		}
		after = joinAll("", after, text(" where "), where)
	}
	if slices.Contains(d.unlisted, alias) {
		// In a clause after the list, the name would be the alias if no table had the column.
		d.apart("a name without its table that is an alias")
	}
	if !listed && alias != "" && d.one(6) && !slices.ContainsFunc(d.items, func(i besidesItem) bool { _, ok := i.column(alias); return ok }) {
		// SQLite takes the alias, unless the table of a body has a column of the name.
		if strings.Contains(after.text, " where ") {
			after.text += " and " + alias + " is not null"
		} else {
			after.text += " where " + alias + " is not null"
		}
		d.apart("an alias in WHERE")
	}
	if !listed && d.one(12) {
		if strings.Contains(after.text, " where ") {
			after.text += " and "
		} else {
			after.text += " where "
		}
		after.text += d.items[0].name + "." + d.items[0].columns[0].name + d.pick(" in (select k from owners)", " <= (select max(k) from items)")
		d.apart("a subquery around the body")
	}
	if grouped {
		after = joinAll("", after, text(" group by ", group, d.pick("", "", " having count(*) > 1")))
		if !listed && d.one(8) {
			after.text = strings.Replace(after.text, " group by "+group, " group by "+group+", "+d.pick("1", d.items[groupOf].name+"."+group[strings.IndexByte(group, '.')+1:]), 1)
			d.apart("a term of GROUP BY twice")
		}
		if d.one(2) {
			after.text += " order by " + order[0]
			d.b.Ordered = !strings.HasPrefix(order[0], "count")
		}
		if !listed && d.one(6) && strings.Contains(after.text, " order by ") {
			after.text += ", " + group + " limit 2"
			d.b.Ordered = true
			d.apart("LIMIT over groups")
		}
		return head, after
	}
	if distinct {
		if !listed && d.one(3) {
			after.text += " order by 1"
			d.apart("ORDER BY with DISTINCT")
		}
		return head, after
	}
	if d.one(2) {
		return head, after
	}
	// The primary key of each table tells the rows apart, where every item shows it.
	keyed := !slices.ContainsFunc(d.items, func(i besidesItem) bool {
		_, ok := i.column(besidesTables[i.table].columns[0].name)
		return !ok
	})
	if alias != "" {
		order = append(order, alias)
		if strings.Contains(list[0], "*") {
			d.apart("a name alone in ORDER BY beside a *")
		}
	}
	// A position of a column that the ORDER BY names again would be refused.
	if first := list[0]; alias == "" && d.one(3) && strings.Contains(first, ".") && !strings.Contains(first, "*") && head.args == nil &&
		!slices.ContainsFunc(d.items, func(i besidesItem) bool { return strings.HasSuffix(first, "."+besidesTables[i.table].columns[0].name) }) {
		order = append(order, "1")
	}
	var keys []string
	for _, i := range d.items {
		keys = append(keys, i.name+"."+besidesTables[i.table].columns[0].name)
	}
	if !listed && d.one(8) {
		order = append(order, "coalesce("+keys[0]+", 0) + 1")
		d.apart("a computed ORDER BY")
	}
	if !keyed {
		if order != nil {
			after.text += " order by " + strings.Join(order, ", ")
		}
		return head, after
	}
	for _, k := range keys {
		order = append(order, k+d.pick("", "", " desc"))
	}
	if !listed && d.one(8) {
		// A repeated term changes nothing in SQLite.
		again := []string{keys[0]}
		if first := list[0]; slices.Contains(keys, first) && head.args == nil {
			again = append(again, "1")
		}
		order = append(order, d.pick(again...))
		d.apart("a term of ORDER BY twice")
	}
	after.text += " order by " + strings.Join(order, ", ")
	d.b.Ordered = true
	if d.one(2) {
		after = joinAll("", after, joinTerm{text: " limit ?", args: []any{int64(1 + d.r.IntN(4))}})
	}
	return head, after
}
