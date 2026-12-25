package stmttest

import (
	"fmt"
	"slices"
	"strings"
)

// nestedSequence draws the calls of [Profile.Nested]: statements whose subqueries, RETURNING, and DISTINCT
// have names that SQLite finds in one table, in several, in the statement around, or nowhere, on the tables
// of a [joinSequence], whose writes and setup run between them, and on the table tags, whose columns have
// names of their own.
//
// No statement of them fails for a row: each gives SQLite's answer, or SQLite's error of a name, or has a
// [Call.Refusal]. The terms of an ORDER BY of a statement give its rows one order alone, but for rows that are equal.
type nestedSequence struct {
	tables *joinSequence
}

func newNestedSequence(r Rand) *nestedSequence {
	s := &nestedSequence{tables: newJoinSequence(r)}
	tags := []string{
		"create table if not exists tags (n int primary key, w int, l text) strict, without rowid",
		"create index if not exists tags_w on tags (w" + []string{")", ", n)", " desc)"}[r.IntN(3)],
	}
	for n := range 5 {
		tags = append(tags, fmt.Sprintf("insert into tags values (%v, %v, %v) on conflict (n) do nothing", n+1, []string{"1", "2", "2", "3", "null"}[r.IntN(5)], []string{"'a'", "'b'", "null"}[r.IntN(3)]))
	}
	s.tables.setup = append(s.tables.setup, tags...)
	s.tables.indexes = append(s.tables.indexes, "tags_w")
	for _, src := range tags {
		s.tables.queue = append(s.tables.queue, Call{Src: src, Supported: true})
	}
	return s
}

// next call: one that follows advice, a statement of one of the forms, a write, or the setup.
func (s *nestedSequence) next(r Rand) Call {
	if len(s.tables.queue) > 0 {
		return s.tables.next(r)
	}
	d := &nestedDraw{&orDraw{joinDraw: newJoinDraw(r, s.tables)}}
	switch n := r.IntN(48); {
	case n < 2:
		return s.tables.again()
	case n < 6:
		return s.tables.write(r)
	case n < 9:
		return d.refused()
	case n < 23:
		return d.named()
	case n < 31:
		return d.pending()
	case n < 36:
		return d.grouped()
	case n < 42:
		return d.returned()
	}
	return d.distinct()
}

// NestedKind names what the call c of [Profile.Nested] reached: its form, and SQLite's error err, as
// "code/extended: message", without the name in it, or whether the statement gave rows or changed any, which
// some says.
func (c Call) NestedKind(err string, some bool) string {
	form := c.Nested
	if form == "" {
		form = "write"
	}
	switch {
	case err != "":
		_, message, _ := strings.Cut(err, ": ")
		message, _, _ = strings.Cut(message, ": ")
		return form + ": " + message
	case some:
		return form + ": rows"
	}
	return form + ": no rows"
}

// nestedDraw is a statement of a [nestedSequence] as it is drawn.
type nestedDraw struct{ *orDraw }

// around draws the statement whose WHERE is the condition cond of the row of o: a select, a delete, or an update.
// A select has an alias in half of them, so cond gets the name of the table.
func (d *nestedDraw) around(form string, table string, cond func(o joinSide) string) Call {
	o := joinSide{table, table}
	c := Call{Supported: true, Nested: form}
	few := func(where string) string {
		// Most writes find few rows, so that the tables keep some.
		if d.r.IntN(3) > 0 {
			where += " and k " + d.pick("> 5", "= 2", "= 4", "= 1")
		}
		return where
	}
	beside := func(where string) string {
		switch d.r.IntN(6) {
		case 0:
			return "(" + where + " or " + o.column("k") + " = 1)"
		case 1:
			return o.column("k") + " > 1 and " + where
		}
		return where
	}
	switch d.r.IntN(5) {
	case 0:
		c.Src = "delete from " + table + " where " + few(unqualified(beside(cond(o)), table))
	case 1:
		c.Src = "update " + table + " set " + d.pick("g = 3", "g = null", "s = 'n'") + " where " + few(unqualified(beside(cond(o)), table))
	case 2:
		o.ref = "x"
		// A join, whose tables have the names of the subquery too.
		c.Query = true
		c.Src = "select x.k, z.n from " + o.from() + d.pick(" join ", " left join ") + "tags as z on z.n = " + o.column("g") + d.pick(" where ", " and ") + beside(cond(o))
	default:
		if d.r.IntN(2) == 0 {
			o.ref = "x"
		}
		c.Query = true
		c.Src = "select " + d.pick(o.column("k"), o.column("k")+", "+o.column("g"), "*") + " from " + o.from() + " where " + beside(cond(o)) + d.pick("", "", " order by "+o.column("k")+d.down())
	}
	if !c.Query && d.r.IntN(3) == 0 {
		c.Query = true
		c.Src += " returning k, g"
	}
	return c
}

// name draws the name of a column in a subquery over the join of q and r, and says where SQLite finds it: in
// both tables, in one, in the statement around alone, which has the table o, or nowhere.
func (d *nestedDraw) name(o string, q, r joinSide) (name, where string) {
	bare := func(name string) string {
		if d.r.IntN(5) == 0 {
			return `"` + name + `"`
		}
		return name
	}
	both := q.table == "posts" && r.table == "posts"
	none := q.table == "authors" && r.table == "authors"
	switch d.r.IntN(8) {
	case 0, 1, 2:
		return bare(d.pick("k", "g", "h")), "in two tables"
	case 3, 4:
		switch {
		case both:
			return bare("p"), "in two tables"
		case !none:
			return bare("p"), "in one table"
		case o == "posts":
			return bare("p"), "outside"
		}
		return "p", "missing"
	case 5:
		return d.pick("nope", "q.nope", "z9.k", o+".nope"), "missing"
	}
	return []joinSide{q, r}[d.r.IntN(2)].column(d.pick("k", "g")), "in one table"
}

// named draws a statement with IN or NOT IN of a subquery over a join, which most often names a column of the
// statement with its table, and has one more name in one of its clauses.
func (d *nestedDraw) named() Call {
	outer := []string{"authors", "posts", "posts"}[d.r.IntN(3)]
	q := joinSide{[]string{"authors", "posts"}[d.r.IntN(2)], "q"}
	r := joinSide{"authors", "r"}
	if q.table == "posts" && d.r.IntN(3) == 0 {
		r.table = "posts"
	}
	name, where := d.name(outer, q, r)
	at := d.r.IntN(8)
	if where == "outside" && at > 3 {
		// s4ql refuses a column of the statement there: see [nestedDraw.refused].
		at -= 4
	}
	places := []string{"the list", "WHERE", "ON", "an expression of the list", "ORDER BY", "GROUP BY", "HAVING", "WHERE"}
	return d.around("a name "+where+" in "+places[at]+" of a subquery", outer, func(o joinSide) string {
		list, on, cond, tail := q.column("k"), "r.k = "+q.column("g"), []string{}, ""
		if d.r.IntN(5) < 3 {
			cond = append(cond, d.pick(q.column("h")+" >= ", q.column("k")+" <> ", q.column("g")+" = ")+o.column(d.pick("k", "g")))
		}
		switch at {
		case 0:
			list = name
		case 1, 7:
			cond = append(cond, d.pick(name+" = 1", name+" is null", name+" is not null", "2 > "+name, name+" in (1, 2)", "("+name+" = 1 or "+q.column("k")+" = 2)"))
		case 2:
			on += " and " + d.pick(name+" = 1", name+" is null", name+" in (1, 2)")
		case 3:
			list = d.pick("coalesce("+name+", 1)", "case when "+name+" is null then 1 else 2 end", "abs("+name+")")
		case 4:
			tail = " order by " + strings.Replace(name, ".k", ".g", 1) + d.down() + ", q.k, r.k limit " + d.pick("1", "2")
		case 5:
			list, tail = "max(q.k)", " group by "+name
		case 6:
			tail = " group by q.k having " + d.pick("max("+name+") > 1", "count("+name+") = 1")
		}
		if (where == "missing" || where == "in two tables") && at < 4 && d.r.IntN(3) == 0 {
			// s4ql refuses a column of the statement there, after SQLite's error of the name.
			tail = " order by " + d.pick(o.column("h"), o.column("k")) + ", q.k, r.k limit 2"
			if at > 0 && at < 3 && d.r.IntN(2) == 0 {
				list, tail = "count(*)", " group by "+o.column("h")
			}
		}
		if d.r.IntN(2) == 0 {
			slices.Reverse(cond)
		}
		w := ""
		if len(cond) > 0 {
			w = " where " + strings.Join(cond, " and ")
		}
		return o.column(d.pick("k", "g")) + d.pick(" in ", " in ", " not in ") + "(select " + list + " from " + q.from() + d.pick(" join ", " left join ") + r.from() + " on " + on + w + tail + ")"
	})
}

// pending draws a statement with a missing name in a test for NULL, after which SQLite goes on to some of
// the names after it and gives the error of the last one that it looks up.
func (d *nestedDraw) pending() Call {
	outer := d.pick("authors", "posts")
	form := d.r.IntN(5)
	what := []string{"NOT EXISTS", "EXISTS", "IN", "a value", "a subquery that names a column outside it"}[form]
	return d.around("a missing name in a test for NULL before "+what, outer, func(o joinSide) string {
		first, second := d.pick("nope is null", "nope is not null", outer+".nope is null"), d.pick("nada", "nada", "nada", "q.k")
		q := joinSide{d.pick("authors", "posts"), "q"}
		join := func() string { return d.pick(" and ", " and ", " or ") }
		in := func(cond string) string { return "(" + first + join() + cond + ")" }
		switch form {
		case 0, 1:
			not := []string{"not ", ""}[form]
			return in(not + "exists (select " + d.pick(second+" from "+q.from(), "1 from "+q.from()+" where "+second+" = 1", "1 from "+q.from()+" where q.k = "+o.column("k")+" and "+second+" is null") + ")")
		case 2:
			return in(o.column("k") + d.pick(" in (select "+second+" from "+q.from()+")", " not in (select q.k from "+q.from()+" where "+second+" = 1)", " in (1, nada)", " in (select "+d.pick("k", "g")+" from "+q.from()+" join authors as r on r.k = q.g)", " in (select r.k from "+q.from()+" join authors as r on r.k = q.g where "+d.pick("g", "nope")+" is null and "+second+" = 1)"))
		case 3:
			return in(d.pick("nada = 1", o.column("k")+" = nada", "1 = 1 and nada = 1", "nada is null and "+o.column("k")+" = 1", "coalesce("+o.column("g")+", nada) = 1"))
		}
		return o.column("g") + d.pick(" in ", " not in ") + "(select " + d.pick(
			"case when nope is null then "+o.column("k")+" else "+second+" end from "+q.from(),
			"case when nope is null then 1 else "+second+" end from "+q.from(),
			"q.k from "+q.from()+" where abs(nope) = "+o.column("g")+" and "+second+" is null",
			"q.k from "+q.from()+" where abs(nope) = 1 and "+second+" is null",
			"q.k from "+q.from()+" where abs(nope) in ("+o.column("k")+", "+second+")",
			"q.k from "+q.from()+" where abs(nope) in ("+d.pick("abs(", "coalesce(1, ")+o.column("k")+")) and "+second+" is null",
			"q.k from "+q.from()+" where nope is null and "+second+" like "+d.pick(o.column("k"), "'1%'"),
			"max(q.k) from "+q.from()+" group by coalesce(abs(nope), "+d.pick(o.column("k"), "1")+", "+second+")",
		) + ")"
	})
}

// scalarGroup draws a subquery used as a value with GROUP BY and ORDER BY. Without a LIMIT it has one group.
func (d *nestedDraw) scalarGroup() string {
	q := joinSide{d.pick("authors", "posts"), "q"}
	g := d.pick("g", "k")
	list := d.pick("q."+g, "max(q.k)", "count(*)", "min(q.h)")
	if d.r.IntN(2) == 0 {
		return "(select " + list + " from " + q.from() + " where q." + g + " = " + d.pick("1", "2", "3", "77") + " group by q." + g + d.pick("", " having count(*) > 1", " having max(q.k) > 1") + " order by q." + g + d.down() + ")"
	}
	return "(select " + list + " from " + q.from() + d.pick("", " where q.g is not null", " where q.k > 2") + " group by q." + g + " order by " + d.pick("", "count(*) desc, ", "max(q.k)"+d.down()+", ") + "q." + g + d.down() + " limit " + d.pick("1", "1", "0") + ")"
}

// grouped draws a statement with such a subquery, most often one without a table around it.
func (d *nestedDraw) grouped() Call {
	c := Call{Supported: true, Query: true}
	g := d.scalarGroup
	o := d.pick("authors", "posts")
	switch d.r.IntN(8) {
	case 0, 1:
		c.Nested, c.Src = "a group as a value without FROM", "select "+g()+d.pick("", " as v")
	case 2:
		c.Nested, c.Src = "a group as a value without FROM", "select "+g()+", "+g()
	case 3:
		c.Nested, c.Src = "a group as a value in a compound", "select k from "+o+" union all select "+g()
	case 4:
		c.Nested, c.Src = "a group as a value in the list", "select k, "+g()+" from "+o
	case 5:
		c.Nested, c.Src = "a group as a value in WHERE", "select k from "+o+" where g "+d.pick("=", "<", ">=")+" "+g()
	default:
		c.Nested, c.Src, c.Query = "a group as a value in SET", "update "+o+" set g = "+g()+" where k "+d.pick("= 1", "= 2", "> 5"), false
	}
	return c
}

// returned draws a write whose RETURNING has a value that divides by zero, and that no row computes.
func (d *nestedDraw) returned() Call {
	fails := d.pick("1 / (1 - 1)", "1 / (2 - 2)", "k / (3 - 3)")
	value := func() string {
		return d.pick("case when 1 = 1 then 1 else "+fails+" end", "coalesce(1, "+fails+")", "coalesce(k, "+fails+")", "ifnull(2, "+fails+")", "iif(1 = 0, "+fails+", 2)",
			"case 1 when 1 then 2 when "+fails+" then 3 end", "case when k is null then "+fails+" else k end", "case when 1 = 0 then "+fails+" when 1 = 1 then 3 end")
	}
	list, form := "", "IN of a list"
	switch d.r.IntN(6) {
	case 0:
		list, form = value(), "a value"
	case 1, 2:
		list = d.pick("k", "g", "coalesce(g, 0)") + d.pick(" in (7, ", " not in (", " in (g, ") + value() + d.pick("", ", 3") + ")"
	default:
		// SQLite keeps the values of such a list in a table, some of which it computes before the change.
		list = d.pick("k", "g", "coalesce(g, 0)") + d.pick(" in (7, ", " not in (7, ") + d.pick("case when 1 = 1 then 1 else 1 / (1 - 1) end", "case 1 when 1 then 2 when 1 / (2 - 2) then 3 end", "case when 1 = 0 then 1 / (1 - 1) when 1 = 1 then 3 end") + ", 3)"
	}
	o := d.pick("authors", "posts")
	c := Call{Supported: true, Query: true, Nested: form + " with a branch that is not taken in RETURNING of "}
	switch d.r.IntN(4) {
	case 0:
		c.Nested, c.Src = c.Nested+"a delete", "delete from "+o+" where k "+d.pick("> 6", "= 3", "= 2")
	case 1:
		k := fmt.Sprint(1 + d.r.IntN(12))
		row := map[string]string{"authors": "(" + k + ", 1, 2, 'r', null)", "posts": "(" + k + ", 1, 2, 3, 'r', null)"}[o]
		c.Nested, c.Src = c.Nested+"an insert", "insert into "+o+" values "+row+" on conflict (k) do "+d.pick("nothing", "update set g = excluded.g")
	default:
		c.Nested, c.Src = c.Nested+"an update", "update "+o+" set g = "+d.pick("2", "null", "h")+" where k "+d.pick("> 4", "= 1", "<= 2")
	}
	c.Src += " returning k, " + list
	return c
}

// distinct draws a SELECT DISTINCT of a join of two tables with one alias, or of one expression in two spellings.
func (d *nestedDraw) distinct() Call {
	c := Call{Supported: true, Query: true}
	limit := d.pick("", " limit 1", " limit 2", " limit 3")
	if d.r.IntN(4) == 0 {
		c.Nested = "DISTINCT of an expression with a column outside the subquery"
		o, q := d.pick("authors", "posts"), joinSide{d.pick("authors", "posts"), "q"}
		x, y := "q.k", "k"
		if d.r.IntN(2) == 0 {
			x, y = y, x
		}
		e := d.pick("2 * "+o+".k - ", "abs("+o+".k - 3) + ", "coalesce("+o+".g, 0) - ")
		c.Src = "select k from " + o + " where " + d.pick("k in ", "g in ", "k not in ") + "(select distinct " + e + x + " from " + q.from() + " order by " + e + y + d.down() + limit + ")"
		return c
	}
	if d.r.IntN(2) == 0 {
		c.Nested = "DISTINCT over two tables with one alias"
		join := d.pick(" join ", " left join ")
		if d.r.IntN(2) == 0 {
			// The key of posts decides its other columns, and that of tags its own.
			list, order := d.pick("x.k, x.h", "x.h, x.k", "x.k, x.g, x.p"), "x.k"+d.down()
			if d.r.IntN(2) == 0 {
				list, order = d.pick("x.k, x.n, x.w", "x.w, x.n, x.k, x.h"), order+", x.n"+d.down()
			}
			c.Src = "select distinct " + list + " from posts as x" + join + "tags as x on x.n = x.p order by " + order + limit
			return c
		}
		list, order := d.pick("x.n, x.w", "x.w, x.n, x.l"), "x.n"+d.down()
		if d.r.IntN(2) == 0 {
			list, order = d.pick("x.n, x.w, x.p", "x.p, x.n"), order+", x.p"+d.down()
		}
		c.Src = "select distinct " + list + " from tags as x" + join + "posts as x on x.k = x.w order by " + order + limit
		return c
	}
	c.Nested = "DISTINCT of one expression in two spellings"
	o := d.pick("authors", "posts")
	ref := d.pick(o, "x")
	from := joinSide{o, ref}.from()
	x, y := ref+".g", "g"
	if d.r.IntN(2) == 0 {
		x, y = y, x
	}
	e := func(c string) string { return c + " + 1" }
	if d.r.IntN(2) == 0 {
		e = func(c string) string { return "coalesce(" + c + ", 0)" }
	}
	switch d.r.IntN(3) {
	case 0:
		c.Src = "select distinct " + e(x) + ", " + e(y) + " from " + from + " order by " + e(x) + d.down()
	case 1:
		c.Src = "select distinct " + e(x) + " from " + from + " order by " + e(y) + d.down()
	default:
		c.Src = "select distinct " + e(x) + ", s from " + from + " order by " + ref + ".s, " + e(y) + d.down()
	}
	c.Src += limit
	return c
}

// refused draws a statement that s4ql refuses with advice, and puts the one that follows it in the queue.
func (d *nestedDraw) refused() Call {
	refuse := func(why, advice, src, instead string) Call {
		query := func(src string) bool { return strings.HasPrefix(src, "select") }
		d.s.queue = append(d.s.queue, Call{Src: instead, Query: query(instead), Supported: true, Follows: why, Nested: "advice followed"})
		return Call{Src: src, Query: query(src), Refusal: why, Advice: advice}
	}
	o, not := d.pick("authors", "posts"), d.pick("", "not ")
	switch d.r.IntN(9) {
	case 0:
		return refuse("write 1 = 0 for a test for NULL of a literal", "literal before IS in HAVING; write 1 = 1 if it is true, or, if it is false, 1 = 0 in place of it and of each condition that AND joins with it",
			"select g, count(*) from "+o+" group by g having "+d.pick("1 is null", "count(*) > 1 and 'a' is null", "-1 is null and max(k) > 2"), "select g, count(*) from "+o+" group by g having 1 = 0")
	case 1:
		return refuse("write 1 = 1 for a test for NULL of a literal", "literal before IS in HAVING; write 1 = 1 if it is true, or, if it is false, 1 = 0 in place of it and of each condition that AND joins with it",
			"select g, count(*) from "+o+" group by g having "+d.pick("null is null", "2 is not null")+" and count(*) > 1", "select g, count(*) from "+o+" group by g having 1 = 1 and count(*) > 1")
	case 2:
		return refuse("leave out the ORDER BY of DISTINCT in IN", "outside the list of SELECT DISTINCT; leave out ORDER BY, which decides nothing in a subquery without LIMIT",
			"select k from "+o+" where k "+not+"in (select distinct g from posts where g is not null order by "+d.pick("k", "g, h", "h desc")+")", "select k from "+o+" where k "+not+"in (select distinct g from posts where g is not null)")
	case 3:
		return refuse("leave out the ORDER BY of DISTINCT of a join in IN", "outside the list of SELECT DISTINCT; leave out ORDER BY, which decides nothing in a subquery without LIMIT",
			"delete from "+o+" where k > 5 and k "+not+"in (select distinct q.g from posts as q join authors as r on r.k = q.p order by q.g, "+d.pick("r.k", "r.h", "q.k")+")", "delete from "+o+" where k > 5 and k "+not+"in (select distinct q.g from posts as q join authors as r on r.k = q.p)")
	case 4:
		return refuse("leave out a column of the statement in ORDER BY of a join in IN", "column outside a subquery in its ORDER BY; leave it out, as it orders nothing",
			"select k from "+o+" as x where g "+not+"in (select r.k from posts as q join authors as r on r.k = q.p order by x.h, q.k, r.k limit 2)", "select k from "+o+" as x where g "+not+"in (select r.k from posts as q join authors as r on r.k = q.p order by q.k, r.k limit 2)")
	case 5:
		// tags has no k, so the two terms are one, and SQLite takes them.
		x, y, down := o+".k", "k", d.down()
		if d.r.IntN(2) == 0 {
			x, y = y, x
		}
		in := func(x, y string) string {
			return "select k from " + o + " where k " + not + "in (select distinct 2 * " + x + " - tags.n from tags order by 2 * " + y + " - tags.n" + down + " limit 1)"
		}
		return refuse("write the table of a column outside the subquery in both terms", "ORDER BY outside the list of SELECT DISTINCT; if the two terms name the same columns, write each in both with its table before it, as in t.c; if not, ", in(x, y), in(o+".k", o+".k"))
	case 6:
		// The two terms are two, which differ in the table of k. No advice makes them one.
		x, y := o+".k", "k"
		if d.r.IntN(2) == 0 {
			x, y = y, x
		}
		return Call{Src: "select k from " + o + " where k " + not + "in (select distinct 2 * " + x + " - " + o + ".k + k from posts as q order by 2 * " + y + " - " + o + ".k + k" + d.down() + " limit 1)", Query: true,
			Refusal: "two terms that differ in the table of a column", Advice: "ORDER BY outside the list of SELECT DISTINCT; if the two terms name the same columns, write each in both with its table before it, as in t.c; if not, read the values in a statement of its own, and write them in the list, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments"}
	case 7:
		// The refusal comes before the errors of the missing names in and after the subquery.
		in := " " + not + "in (select " + d.pick("max", "count") + "(" + o + ".k) from tags as q" + d.pick("", " where nada = 1", " having count(q.n) > 0", " having count(nada) > 0", " group by q.n having count(nada) > 1") + ")" + d.pick("", " and nope = 1")
		return refuse("select an aggregate of the statement in a statement of its own", "aggregate of columns outside a subquery alone, which SQLite computes over the rows of the statement around it; no rewrite as one statement is known, so select the aggregate in a statement of its own, and compute the rest in the application",
			d.pick("select k from "+o+" where g"+in, "delete from "+o+" where g"+in), "select max(k), count(k) from "+o)
	}
	return refuse("group by a condition for a column of the statement", "column outside a subquery in its GROUP BY; leave it out there and in its ORDER BY, or, in place of a GROUP BY of nothing else, write GROUP BY c = c with a column c of the primary key of the first table of the subquery",
		"select k from "+o+" as x where g "+not+"in (select count(*) from posts as q join authors as r on r.k = q.p group by x.h)", "select k from "+o+" as x where g "+not+"in (select count(*) from posts as q join authors as r on r.k = q.p group by q.k = q.k)")
}
