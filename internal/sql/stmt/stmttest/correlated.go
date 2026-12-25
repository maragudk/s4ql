package stmttest

import (
	"fmt"
	"slices"
	"strings"
)

// correlatedSequence draws the calls of [Profile.Correlated]: selects of one table, of a join, and of a body in
// FROM, updates, and deletes with subqueries that name columns of the statement, on the tables of a
// [joinSequence], whose writes and setup run between them.
type correlatedSequence struct {
	tables *joinSequence
}

func newCorrelatedSequence(r Rand) *correlatedSequence {
	return &correlatedSequence{tables: newJoinSequence(r)}
}

// next call: one that follows advice, a statement with a correlated subquery, a write, or the setup.
func (s *correlatedSequence) next(r Rand) Call {
	if len(s.tables.queue) > 0 {
		return s.tables.next(r)
	}
	switch r.IntN(24) {
	case 0:
		return s.tables.again()
	case 1, 2, 3:
		return s.tables.write(r)
	}
	d := &correlatedDraw{orDraw: &orDraw{joinDraw: newJoinDraw(r, s.tables)}}
	d.calm = r.IntN(4) > 0
	switch r.IntN(24) {
	case 0, 1:
		return d.refused()
	case 2, 3, 4, 5:
		return d.join()
	case 6, 7, 8, 9, 10, 11:
		return d.change()
	case 12, 13:
		return d.body()
	}
	return d.one()
}

// correlatedDraw is a statement with a correlated subquery as it is drawn. It uses the tables and the
// conditions of an [orDraw].
type correlatedDraw struct {
	*orDraw
	// other is the table that every subquery reads, or "" for either.
	other string
}

// inner draws the table of a subquery of a row of s, called q or by its own name, which hides that of s.
func (d *correlatedDraw) inner(s joinSide) joinSide {
	table := d.other
	if table == "" {
		table = d.pick("authors", "posts", "posts")
	}
	if table != s.ref && !slices.ContainsFunc(d.refs, func(o joinSide) bool { return o.ref == table }) && d.r.IntN(3) == 0 {
		return joinSide{table, table}
	}
	return joinSide{table, "q"}
}

// column draws a column of s that holds integers.
func (d *correlatedDraw) column(s joinSide, names ...string) string {
	if s.table == "posts" && d.r.IntN(3) == 0 {
		return s.column("p")
	}
	return s.column(d.pick(names...))
}

// tie draws the condition that ties a row of the subquery q to one of s: most often an equality that a key or
// an index of q serves.
func (d *correlatedDraw) tie(q, s joinSide) joinTerm {
	outer := d.column(s, "k", "g", "h", "k", "g")
	if q.table == "authors" && s.table == "posts" && d.r.IntN(6) == 0 {
		// Only the table of the statement has a column of this name.
		return joinTerm{text: d.equal(q.column("k"), "p")}
	}
	switch d.r.IntN(12) {
	case 0:
		return joinTerm{text: q.column("k") + d.pick(" < ", " > ", " <> ", " <= ") + s.column("k")}
	case 1:
		return joinTerm{text: q.column("g") + d.pick(" <> ", " >= ", " < ") + outer}
	case 2:
		return joinTerm{text: d.equal(q.column("s"), s.column("s"))}
	case 3:
		return joinTerm{text: d.sum(q) + " + " + s.column("k") + d.pick(" > 4", " = 5", " < 3")}
	case 4:
		return joinTerm{text: "(" + d.equal(q.column("g"), outer) + " or " + q.column("k") + " = " + s.column("k") + ")"}
	case 5, 6:
		return joinTerm{text: d.equal(q.column("k"), outer)}
	case 7:
		return joinTerm{text: d.equal(q.column("h"), outer)}
	case 8:
		return joinTerm{text: d.equal(q.column("g"), s.column("g")) + " and " + d.pick(d.equal(q.column("k"), s.column("k")), q.column("h")+" >= "+s.column("h"), q.column("k")+" > "+s.column("k"))}
	}
	if q.table == "posts" && d.r.IntN(2) == 0 {
		return joinTerm{text: d.equal(q.column("p"), s.column(d.pick("k", "k", "g")))}
	}
	return joinTerm{text: d.equal(q.column("g"), outer)}
}

// sum gives the column of q that a tie adds to one of the statement, whose sum fails only where the statement can.
func (d *correlatedDraw) sum(q joinSide) string {
	if d.calm {
		return q.column("k")
	}
	return q.column("h")
}

// tied draws the conditions of the subquery q of a row of s, with the tie among them.
func (d *correlatedDraw) tied(q, s joinSide) joinTerm {
	terms := []joinTerm{d.tie(q, s)}
	switch d.r.IntN(12) {
	case 0, 1:
		terms = append(terms, joinTerm{text: d.pick(q.column("h")+" > 1", q.column("s")+" is not null", q.column("g")+" is not null", q.column("k")+" < 6", q.column("h")+" in (1, 2, 3)", q.column("s")+" like 'a%'", "1 = 1", "1 = 0")})
	case 2:
		terms = append(terms, joinTerm{text: q.column("k") + d.pick(" > ", " <> ", " <= ") + "?", args: []any{int64(1 + d.r.IntN(6))}})
	case 3:
		if len(d.refs) > 1 {
			o := d.refs[d.r.IntN(len(d.refs))]
			terms = append(terms, joinTerm{text: q.column("h") + d.pick(" >= ", " <> ") + o.column("h")})
		}
	case 4:
		if !d.calm {
			// It divides by zero for some rows.
			terms = append(terms, joinTerm{text: d.pick("6 / "+q.column("h")+" > 0", "6 / ("+q.column("k")+" - "+s.column("k")+") < 9", "6 / "+s.column("h")+" > 0")})
		}
	}
	shuffle(d.r, terms)
	t := joined("and", terms)
	t.text = " where " + t.text
	return t
}

// exists draws EXISTS or NOT EXISTS.
func (d *correlatedDraw) exists(s joinSide) joinTerm {
	q := d.inner(s)
	t := d.tied(q, s)
	t.text = d.pick("exists (select ", "not exists (select ") + d.pick("1", "*", q.column("k"), "1") + " from " + q.from() + t.text + ")"
	return t
}

// scalar draws a subquery of one value of integers.
func (d *correlatedDraw) scalar(s joinSide) joinTerm {
	q := d.inner(s)
	n, calm := d.r.IntN(16), d.calm
	// The groups after the first one are not computed, and the model computes them.
	d.calm = calm || n == 9
	t := d.tied(q, s)
	d.calm = calm
	c := func() string { return d.column(q, "k", "g", "h") }
	list, tail := "", ""
	switch n {
	case 0, 1, 2, 3:
		list = d.pick("count(*)", "count(*)", "count("+q.column("g")+")")
	case 4, 5, 6:
		list = d.pick("max(", "min(") + c() + ")"
	case 7:
		list = d.pick("max("+q.column("h")+" - "+s.column("k")+")", "sum("+q.column("k")+")", "max("+q.column("k")+") - min("+q.column("k")+")", "count(distinct "+q.column("g")+")", "coalesce(max("+q.column("h")+"), "+s.column("k")+")", s.column("k")+" - count(*)")
	case 8:
		list, tail = "max("+q.column("k")+")", " having count(*) > "+d.pick("1", s.column("g"))
	case 9:
		list, tail = d.pick("count(*)", "max("+q.column("h")+")", q.column("g")), " group by "+q.column("g")+" order by "+q.column("g")+d.down()+" limit 1"
	case 10:
		// The rows of the statement decide whether it has a value, which is one of theirs.
		list, tail = s.column(d.pick("k", "g")), " order by "+q.column("k")+" limit 1"
	case 11:
		if !d.calm {
			// Often two rows.
			list = c()
			break
		}
		fallthrough
	default:
		list, tail = c(), " order by "+d.pick("", "", q.column("h")+d.down()+", ", q.column("g")+d.down()+", ")+q.column("k")+d.down()+" limit 1"
	}
	if !d.calm && n != 9 && d.r.IntN(6) == 0 {
		list, tail = d.pick("max(6 / "+q.column("h")+")", "max("+q.column("h")+" * 3)", "sum("+q.column("h")+" + "+s.column("h")+")"), ""
	}
	t.text = "(select " + list + " from " + q.from() + t.text + tail + ")"
	return t
}

// text draws a subquery of one value of text.
func (d *correlatedDraw) text(s joinSide) joinTerm {
	q := d.inner(s)
	t := d.tied(q, s)
	list, tail := q.column("s"), " order by "+q.column("k")+d.down()+" limit 1"
	if d.r.IntN(3) == 0 {
		list, tail = d.pick("max(", "min(")+q.column("s")+")", ""
	}
	t.text = "(select " + list + " from " + q.from() + t.text + tail + ")"
	return t
}

// in draws IN or NOT IN.
func (d *correlatedDraw) in(s joinSide) joinTerm {
	q := d.inner(s)
	list, tail, from := d.column(q, "k", "g", "h", "g"), "", ""
	t := d.tied(q, s)
	switch d.r.IntN(12) {
	case 0:
		list, tail = "max("+q.column("k")+")"+d.pick("", " - "+s.column("k")), " group by "+q.column("g")
	case 1:
		list = "distinct " + list
	case 2:
		tail = " order by " + q.column("k") + d.down() + " limit " + d.pick("1", "2")
	case 3:
		from = d.pick(" join ", " left join ") + "authors as r on " + d.equal("r.k", q.column("g"))
	case 4:
		if !d.calm {
			list = "6 / " + q.column("h")
		}
	case 5:
		list = "count(*)"
	case 6:
		list = q.column("h") + " + " + s.column("h")
		if d.calm {
			list = q.column("k") + " - 1"
		}
	}
	left := d.column(s, "k", "g", "h", "g")
	if d.r.IntN(12) == 0 {
		left = d.pick("1", "null", s.column("k")+" + 1")
	}
	t.text = left + d.pick(" in (select ", " not in (select ") + list + " from " + q.from() + from + t.text + tail + ")"
	return t
}

// tested draws a condition with a correlated subquery of a row of one of the sides.
func (d *correlatedDraw) tested() joinTerm {
	s := d.refs[d.r.IntN(len(d.refs))]
	switch d.r.IntN(10) {
	case 0, 1, 2, 3:
		return d.exists(s)
	case 4, 5, 6:
		return d.in(s)
	case 7:
		if d.r.IntN(3) == 0 {
			t := d.text(s)
			t.text = s.column("s") + d.pick(" = ", " <> ") + t.text
			return t
		}
		t := d.scalar(s)
		t.text += d.pick(" is null", " is not null", " in (1, 2, 3)")
		return t
	}
	t := d.scalar(s)
	op := d.pick(" = ", " > ", " <= ", " <> ", " >= ")
	switch d.r.IntN(4) {
	case 0:
		t.text += op + d.pick("0", "1", "2", s.column("h"))
	case 1:
		t.text = d.pick("0", "1", "2") + op + t.text
	default:
		t.text = d.column(s, "k", "g", "h") + op + t.text
	}
	return t
}

// conditions draws a WHERE or a part of ON: a correlated subquery or two, alone or in an OR, and
// conditions beside them that can serve an access.
func (d *correlatedDraw) conditions(s joinSide, beside bool) []joinTerm {
	terms := []joinTerm{d.tested()}
	switch d.r.IntN(10) {
	case 0, 1:
		sides := []joinTerm{terms[0], d.leaf()}
		if d.r.IntN(3) == 0 {
			sides[1] = d.tested()
		}
		shuffle(d.r, sides)
		terms[0] = joined("or", sides).parenthesized()
	case 2:
		terms = append(terms, d.tested())
	case 3:
		terms = append(terms, d.leaf())
	}
	if beside {
		k, g := s.column("k"), s.column("g")
		for range []int{0, 0, 0, 1, 1, 2}[d.r.IntN(6)] {
			terms = append(terms, joinTerm{text: d.pick(g+" = 1", g+" = 2", g+" is null", g+" >= 1", k+" <= 6", k+" > 2", k+" = 3", s.column("h")+" >= 1", g+" in (1, 2)", s.column("s")+" = 'a'", "1 = 1", "1 = 0")})
		}
	}
	shuffle(d.r, terms)
	return terms
}

// alone makes the statement one of the table a, by an alias in half of the statements.
func (d *correlatedDraw) alone() {
	d.table()
	if d.r.IntN(2) == 0 {
		d.a.ref = "x"
	}
	d.refs = []joinSide{d.a}
	d.calm = d.r.IntN(4) > 0
}

// values draws a select list with one or two correlated subqueries, of which the last is v.
func (d *correlatedDraw) values(first string) joinTerm {
	t := joinTerm{text: first}
	for i := range 1 + d.r.IntN(4)/3 {
		v := d.scalar(d.refs[d.r.IntN(len(d.refs))])
		if d.r.IntN(5) == 0 {
			v = d.text(d.refs[0])
		}
		t.text += ", " + v.text + " as " + []string{"v", "w"}[i]
		t.args = append(t.args, v.args...)
	}
	return t
}

// one draws a select of one table.
func (d *correlatedDraw) one() Call {
	d.alone()
	k := d.a.column("k")
	list := joinTerm{text: d.pick("*", k, k, k+", "+d.a.column("s"), k+", "+d.a.column("g")+", "+d.a.column("h"), d.a.column("h")+" - 1 as n, "+k)}
	listed := d.r.IntN(5) < 2
	if listed {
		list = d.values(k)
	}
	c := Call{Src: "select " + list.text + " from " + d.a.from(), Args: list.args, Query: true, Supported: true}
	if !listed || d.r.IntN(3) == 0 {
		t := joined("and", d.conditions(d.a, true))
		c.Src, c.Args = c.Src+" where "+t.text, append(c.Args, t.args...)
	}
	tail := ""
	switch d.r.IntN(8) {
	case 0, 1:
		tail = " order by " + k + d.down()
	case 2:
		tail = " order by " + d.a.column("g") + d.down() + ", " + k + d.down()
	case 3:
		tail = " order by " + d.pick(d.a.column("h"), d.a.column("s")) + d.down() + ", " + k + d.down()
	case 4, 5:
		if listed {
			tail = " order by v" + d.down() + ", " + k + d.down()
		}
	}
	if tail != "" && d.r.IntN(3) == 0 {
		tail += fmt.Sprint(" limit ", []int{0, 1, 2, 2, 3, 20}[d.r.IntN(6)])
	}
	c.Src += tail
	return c
}

// join draws a join with a correlated subquery in ON, in WHERE, or in the select list.
func (d *correlatedDraw) join() Call {
	d.a.ref, d.b.ref = "x", "y"
	d.refs = []joinSide{d.a, d.b}
	d.on = []joinTerm{d.reached()}
	at := d.r.IntN(4)
	if at < 2 {
		d.on = append(d.on, d.conditions(d.b, false)...)
	}
	if at == 2 || d.r.IntN(4) == 0 {
		d.where = d.conditions(d.a, true)
	}
	shuffle(d.r, d.on)
	d.output()
	var args []any
	if at == 3 {
		list := d.values("x.k, y.k")
		d.list, d.tail, args = list.text, "", list.args
		if d.r.IntN(2) == 0 {
			d.tail = " order by " + d.pick("", "v"+d.down()+", ") + "x.k" + d.down() + ", y.k" + d.down() + d.pick("", " limit 3")
		}
	}
	if d.r.IntN(4) == 0 && !strings.Contains(d.tail, " limit ") {
		c := joinSide{table: d.pick("authors", "posts"), ref: "z"}
		d.refs = append(d.refs, c)
		last := &d.on[len(d.on)-1]
		last.text += " " + d.pick("join", "left join", "left join") + " " + c.from() + " on " + c.column("k") + " = " + d.pick("x.k", "y.k", "y.g", "x.g")
		if d.r.IntN(2) == 0 {
			t := d.tested()
			last.text, last.args = last.text+" and "+t.text, append(slices.Clone(last.args), t.args...)
		}
	}
	c := d.call()
	c.Args = append(args, c.Args...)
	return c
}

// change draws an update or a delete, also with RETURNING, with a correlated subquery in SET, which reads the other
// table, or in WHERE, which often reads the table that the statement changes.
func (d *correlatedDraw) change() Call {
	d.table()
	d.calm = d.r.IntN(4) > 0
	c := Call{Supported: true}
	others := map[string]string{"authors": "posts", "posts": "authors"}
	where := true
	if d.r.IntN(5) < 2 {
		c.Src = "delete from " + d.a.table
	} else {
		var set joinTerm
		if d.r.IntN(5) < 3 {
			d.other = others[d.a.table]
			set = d.scalar(d.a)
			set.text = "g = " + set.text
			if d.r.IntN(5) == 0 {
				set = d.text(d.a)
				set.text = "s = " + set.text
			}
			d.other = ""
			where = d.r.IntN(2) == 0
		} else {
			set = joinTerm{text: "g = ?", args: []any{[]any{nil, int64(1), int64(2), int64(3), int64(4)}[d.r.IntN(5)]}}
			if !d.calm && d.r.IntN(4) == 0 {
				set = joinTerm{text: "g = 6 / (h - ?)", args: []any{int64(1 + d.r.IntN(4))}}
			}
		}
		if d.r.IntN(4) == 0 {
			set.text += d.pick(", t = 'z'", ", h = h + 1", ", t = null")
		}
		c.Src, c.Args = "update "+d.a.table+" set "+set.text, set.args
	}
	terms := []joinTerm{{text: d.a.column("k") + d.pick(" > 5", " = 2", " <= 4", " >= 1", " <> 3")}}
	if where {
		terms = d.conditions(d.a, true)
		if d.r.IntN(3) == 0 {
			// A few rows, so that the tables keep some.
			terms = append(terms, joinTerm{text: d.a.column("k") + d.pick(" > 5", " = 2", " = 4")})
		}
	}
	t := joined("and", terms)
	c.Src, c.Args = unqualified(c.Src+" where "+t.text, d.a.table), append(c.Args, t.args...)
	if d.r.IntN(3) == 0 {
		c.Query = true
		c.Src += " returning " + d.pick("k", "k, s", "*")
	}
	return c
}

// body draws a select over a common table expression or a subquery in FROM, which has a correlated subquery or is
// what the subquery names a column of. Its ORDER BY gives the rows one order alone.
func (d *correlatedDraw) body() Call {
	d.a = joinSide{table: "posts", ref: "x"}
	d.refs, d.calm = []joinSide{d.a}, true
	inside := joinTerm{text: "select k, p, g, h, s from posts" + d.pick("", " where h > 1", " where g is not null", " order by k limit 6")}
	if d.r.IntN(3) == 0 {
		inside = joined("and", d.conditions(d.a, true))
		inside.text = "select k, p, g, h, s from posts as x where " + inside.text
	}
	list, where := joinTerm{text: "x.k, x.s"}, joinTerm{}
	if d.r.IntN(2) == 0 {
		list = d.values("x.k")
	} else {
		where = joined("and", d.conditions(d.a, true))
		where.text = " where " + where.text
	}
	tail := " order by x.k" + d.down() + d.pick("", "", " limit 3")
	c := Call{Query: true, Supported: true}
	if d.r.IntN(2) == 0 {
		c.Src = "with x as (" + inside.text + ") select " + list.text + " from x" + where.text + tail
		c.Args = slices.Concat(inside.args, list.args, where.args)
		return c
	}
	c.Src = "select " + list.text + " from (" + inside.text + ") as x" + where.text + tail
	c.Args = slices.Concat(list.args, inside.args, where.args)
	return c
}

// refused draws a statement that s4ql refuses with advice, and puts those that follow it in the queue.
func (d *correlatedDraw) refused() Call {
	refuse := func(why, advice, src string, instead ...string) Call {
		for _, src := range instead {
			d.s.queue = append(d.s.queue, Call{Src: src, Query: strings.HasPrefix(src, "select"), Supported: true, Follows: why})
		}
		return Call{Src: src, Query: strings.HasPrefix(src, "select"), Refusal: why, Advice: advice}
	}
	switch d.r.IntN(14) {
	case 0:
		return refuse("run the outer of two levels for each row", "subquery in a subquery, where s4ql runs one level; run the inner SELECT as a statement of its own first, and write what it gives as arguments, or, where it names a column outside it, read the rows of the statement first, without the subquery and any LIMIT, DISTINCT, GROUP BY, or aggregate, and run the SELECT around it for each of them in the same transaction, after any WITH of the statement, and with the columns of the row as arguments",
			"select k from authors x where exists (select 1 from posts q where q.p = x.k and exists (select 1 from authors r where r.k = q.g))", "select k from authors x", "select 1 from posts q where q.p = 1 and exists (select 1 from authors r where r.k = q.g)", "select 1 from posts q where q.p = 2 and exists (select 1 from authors r where r.k = q.g)")
	case 1:
		return refuse("write IN for EXISTS of a join", "join in a subquery that names a table outside it; write 1 IN (SELECT 1 FROM ...) in place of EXISTS",
			"select k from authors x where exists (select 1 from posts q join authors r on r.k = q.g where q.p = x.k)", "select k from authors x where 1 in (select 1 from posts q join authors r on r.k = q.g where q.p = x.k)")
	case 2:
		return refuse("write NOT IN for NOT EXISTS of a join", "and 1 NOT IN (SELECT 1 FROM ...) in place of NOT EXISTS",
			"select k from authors x where not exists (select 1 from posts q join authors r on r.k = q.g where q.p = x.g)", "select k from authors x where 1 not in (select 1 from posts q join authors r on r.k = q.g where q.p = x.g)")
	case 3:
		return refuse("compute with the alias of a subquery in FROM", "subquery in an expression; select it alone, with an alias, in a subquery in FROM, and compute with the alias in the SELECT around it, which also has any aggregate, GROUP BY, window function, DISTINCT, ORDER BY, and LIMIT, as in SELECT v + 1 FROM (SELECT (SELECT ...) AS v FROM ...) AS x",
			"select x.k, (select count(*) from posts q where q.p = x.k) + 1 from authors x", "select v.k, v.n + 1 from (select x.k as k, (select count(*) from posts q where q.p = x.k) as n from authors x) as v")
	case 4:
		return refuse("compute in the subquery of SET", "subquery in an expression; compute the value in the list of the subquery, as in (SELECT coalesce(max(c), 0) + 1 FROM ...), where max(c) is the c of its only row, or, if it has GROUP BY, HAVING, or LIMIT, select the primary keys and its value first, in the same transaction, compute in the application, and write the rows by their keys",
			"update authors set g = coalesce((select max(h) from posts q where q.p = authors.k), 0)", "update authors set g = (select coalesce(max(h), 0) from posts q where q.p = authors.k and q.h < 9)")
	case 5:
		return refuse("write HAVING as WHERE over a subquery in FROM", "correlated subquery in HAVING; write the SELECT with its GROUP BY, without this condition, any window function, DISTINCT, ORDER BY, and LIMIT, as a subquery in FROM, with those in the SELECT around it, as in SELECT * FROM (SELECT ... GROUP BY ...) AS x WHERE x.v IN (SELECT ...)",
			"select g, count(*) from posts group by g having g in (select q.k from authors q where q.h > posts.g)", "select * from (select g, count(*) as n from posts group by g) as x where x.g in (select q.k from authors q where q.h > x.g)")
	case 6:
		return refuse("write EXISTS in HAVING as WHERE over a subquery in FROM", "EXISTS in HAVING; write the SELECT with its GROUP BY, without this condition, any window function, DISTINCT, ORDER BY, and LIMIT, as a subquery in FROM, with those in the SELECT around it, as in SELECT * FROM (SELECT ... GROUP BY ...) AS x WHERE EXISTS (...)",
			"select g, count(*) from posts group by g having exists (select 1 from authors q where q.k = posts.g)", "select * from (select g, count(*) as n from posts group by g) as x where exists (select 1 from authors q where q.k = x.g)")
	case 7:
		return refuse("write the groups as a subquery in FROM", "correlated subquery in the select list beside an aggregate or a GROUP BY; write the SELECT without it, DISTINCT, ORDER BY, and LIMIT as a subquery in FROM, with those in the SELECT around it, as in SELECT x.g, x.n, (SELECT ... = x.g) FROM (SELECT g, count(*) AS n ... GROUP BY g) AS x",
			"select g, count(*) as n, (select max(h) from authors q where q.k = posts.g) from posts group by g", "select x.g, x.n, (select max(h) from authors q where q.k = x.g) from (select g, count(*) as n from posts group by g) as x")
	case 8:
		return refuse("write DISTINCT over a subquery in FROM", "correlated subquery in the select list of a SELECT DISTINCT; write the SELECT without DISTINCT, ORDER BY, and LIMIT as a subquery in FROM, with an alias for the subquery, and those clauses in the SELECT around it, as in SELECT DISTINCT * FROM (SELECT ..., (SELECT ...) AS v FROM ...) AS x",
			"select distinct g, (select count(*) from posts q where q.p = authors.g) from authors", "select distinct * from (select g, (select count(*) from posts q where q.p = authors.g) as v from authors) as x")
	case 9:
		return refuse("select the subquery with an alias and order by it", "subquery in ORDER BY; leave out the term, or, if the subquery names a column of the statement, select it with an alias, and order by the alias",
			"select k from authors x order by (select count(*) from posts q where q.p = x.k), k", "select k, (select count(*) from posts q where q.p = x.k) as n from authors x order by n, k")
	case 10:
		return refuse("write the expression of the alias", "alias of the select list in a subquery; write the column or the expression that it names in its place",
			"select k as n from authors x where exists (select 1 from posts q where q.p = n)", "select k as n from authors x where exists (select 1 from posts q where q.p = x.k)")
	case 11:
		return refuse("select the values first and write CASE", "correlated subquery in SET that reads the table of the update, where SQLite sees the rows that the update has changed so far, which no rewrite gives; to compute from the rows as they were before it, select the primary keys and the values first, and write SET c = CASE k WHEN ? THEN ? ... END WHERE k IN (?, ...)",
			"update posts set g = (select count(*) from posts q where q.p = posts.p) where k in (1, 2)", "select k, (select count(*) from posts q where q.p = posts.p) as n from posts where k in (1, 2)", "update posts set g = case k when 1 then 3 when 2 then 1 end where k in (1, 2)")
	case 12:
		return refuse("leave out a column of the statement in ORDER BY", "column outside a subquery in its ORDER BY; leave it out, as it orders nothing",
			"select k, (select q.h from posts q where q.p = x.k order by x.g, q.k limit 1) from authors x", "select k, (select q.h from posts q where q.p = x.k order by q.k limit 1) from authors x")
	}
	return refuse("write the first row for DISTINCT of a column of the statement", "DISTINCT of a column outside a subquery; leave DISTINCT out, and write ORDER BY with the primary key of the table of the subquery and LIMIT 1, or LIMIT 0 where it has that",
		"select k, (select distinct x.h from posts q where q.p = x.k) from authors x", "select k, (select x.h from posts q where q.p = x.k order by q.k limit 1) from authors x")
}

// unqualified leaves out the name of the table before the columns of the update or the delete src, which takes
// none outside its subqueries.
func unqualified(src, table string) string {
	var b strings.Builder
	depth, inside := 0, 0
	for len(src) > 0 {
		switch {
		case inside == 0 && strings.HasPrefix(src, table+"."):
			src = src[len(table)+1:]
			continue
		case src[0] == '(':
			if depth++; inside == 0 && strings.HasPrefix(src, "(select ") {
				inside = depth
			}
		case src[0] == ')':
			if depth == inside {
				inside = 0
			}
			depth--
		}
		b.WriteByte(src[0])
		src = src[1:]
	}
	return b.String()
}
