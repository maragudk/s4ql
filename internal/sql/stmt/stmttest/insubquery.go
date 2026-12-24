package stmttest

import (
	"fmt"
	"slices"
	"strings"
)

// setSequence draws the calls of [Profile.Sets]: selects of one table and of a join, updates, and deletes
// with IN or NOT IN of a subquery in WHERE, in ON, or in HAVING, on the tables of a [joinSequence], whose
// writes and setup run between them.
type setSequence struct {
	tables *joinSequence
}

func newSetSequence(r Rand) *setSequence { return &setSequence{tables: newJoinSequence(r)} }

// next call: one that follows advice, a statement with IN of a subquery, a write, or the setup.
func (s *setSequence) next(r Rand) Call {
	if len(s.tables.queue) > 0 {
		return s.tables.next(r)
	}
	switch r.IntN(24) {
	case 0:
		return s.tables.again()
	case 1, 2, 3:
		return s.tables.write(r)
	}
	d := &setDraw{orDraw: &orDraw{joinDraw: newJoinDraw(r, s.tables)}}
	d.calm = r.IntN(4) > 0
	switch r.IntN(24) {
	case 0, 1:
		return d.refused()
	case 2, 3, 4, 5:
		return d.join()
	case 6, 7, 8, 9, 10, 11:
		return d.change()
	case 12, 13, 14:
		return d.grouped()
	}
	return d.one()
}

// setDraw is a statement with IN of a subquery as it is drawn. It uses the tables, the conditions, and the
// lists of an [orDraw].
type setDraw struct {
	*orDraw
	// wide is set once a subquery has several columns, which SQLite refuses.
	wide bool
}

// integers draws a subquery of one column of integers.
func (d *setDraw) integers() joinTerm {
	text := func(options ...string) joinTerm { return joinTerm{text: d.pick(options...)} }
	if !d.calm && d.r.IntN(4) == 0 {
		// One that often fails.
		if d.r.IntN(5) == 0 {
			return joinTerm{text: "select k from posts where 6 / ? > g", args: []any{int64(d.r.IntN(2))}}
		}
		return text("select 6 / h from posts", "select h * 3 from authors", "select k from posts where 6 / h > 1", "select 6 / (k - 2) from authors", "select max(h) * 3 from posts", "select k + 9223372036854775807 from posts")
	}
	switch d.r.IntN(23) {
	case 0, 1, 2:
		return text("select g from posts", "select g from authors", "select p from posts", "select p from posts where p is not null", "select g from posts where g is not null")
	case 3, 4:
		return text("select k from posts", "select k from authors", "select h from authors", "select h from posts where h < 5", "select authors.k from authors where authors.g = 1")
	case 5, 6:
		return joinTerm{text: "select " + d.pick("k", "g", "h", "g") + " from " + d.pick("posts", "authors") + " where " + d.pick("k <= ?", "h = ?", "g = ?", "k <> ?"), args: []any{int64(1 + d.r.IntN(6))}}
	case 7, 8:
		return text("select k from posts where k > 99", "select g from authors where h = 77", "select k from authors where 1 = 0", "select k from posts order by k limit 0", "select k from authors where g = null")
	case 9:
		return text("select g from posts where g is null", "select max(g) from posts where k > 99", "select p from posts where p is null and g is null")
	case 10, 11:
		return text("select max(k) from posts", "select min(g) from authors", "select count(*) from authors", "select max(h) + 1 from posts where h < 9", "select sum(k) from authors where k < 3")
	case 12, 13:
		return text("select g from posts group by g having count(*) > 1", "select count(*) from posts group by g", "select max(k) from posts group by p", "select p from posts where h > 1 group by p", "select g from authors group by g having g > 1 or count(*) > 1")
	case 14:
		return text("select distinct g from posts", "select distinct p from posts where p is not null", "select distinct h from authors order by h limit 2")
	case 15, 16:
		return joinTerm{text: "select " + d.pick("k", "g", "h") + " from " + d.pick("posts", "authors") + d.pick("", " where g is not null") +
			" order by " + d.pick("k", "k desc", "h desc, k", "g, k desc", "g desc, k") + fmt.Sprint(" limit ", 1+d.r.IntN(4))}
	case 17:
		return text("select k from posts order by h", "select g from authors order by g desc", "select h from posts order by k desc", "select k + 1 as x from posts order by x", "select h - 1 as x from authors order by x desc, k", "select distinct k * 2 as x from authors order by x")
	case 18:
		return text("select m.k from authors m join posts n on n.p = m.k", "select n.g from posts n join authors m on m.k = n.p where m.h < 5", "select n.k from authors m left join posts n on n.p = m.k",
			"select m.k from authors m left join posts n on n.p = m.k where n.k is null", "select count(*) from authors m join posts n on n.p = m.k group by m.k", "select n.p from posts n join posts m on m.k = n.h order by n.k, m.k limit 2",
			"select n.k from authors m join posts n on n.p = m.k left join posts o on o.k = n.h where o.k is null", "select o.g from authors m join posts n on n.p = m.k join posts o on o.k = n.k and o.h > m.h")
	case 19:
		return text("select h - 1 from posts", "select k + 1 from authors", "select k from posts where g = 1 or h > 2", "select k from posts where lower(s) = 'b'", "select -k from posts where k < 4", "select k * 2 from authors")
	case 20, 21:
		return text("select coalesce(g, 2) from posts", "select case when h > 2 then g else k end from authors", "select nullif(g, 2) from posts", "select max(iif(g = 1, k, h)) from posts group by p", "select g from posts where case when h > 1 then g else 1 end = 1")
	}
	return text("select h from posts as q where q.g in (1, 2)", "select q.k from authors q where q.k >= 2 and q.h < 4")
}

// texts draws a subquery of one column of text.
func (d *setDraw) texts() joinTerm {
	return joinTerm{text: d.pick("select s from posts", "select s from authors", "select s from posts where s is not null", "select s from authors where g = 1", "select lower(s) from posts", "select min(s) from posts",
		"select s from posts group by s having count(*) > 1", "select distinct s from authors", "select t from authors where k < 3", "select s from posts where k > 99", "select max(s) from posts group by g",
		"select n.s from authors m join posts n on n.p = m.k", "select s from posts order by k desc limit 2", "select hex(s) from authors")}
}

// set draws IN or NOT IN of a subquery, of a column of one of the sides.
func (d *setDraw) set() joinTerm {
	s := d.refs[d.r.IntN(len(d.refs))]
	in := d.pick(" in (", " in (", " in (", " not in (", " not in (")
	if d.r.IntN(5) == 0 {
		q := d.texts()
		return joinTerm{text: d.pick(s.column("s"), s.column("s"), "lower("+s.column("s")+")", s.column("t")) + in + q.text + ")"}
	}
	q := d.integers()
	if !d.wide && d.r.IntN(60) == 0 {
		d.wide = true
		q = joinTerm{text: d.pick("select k, g from posts", "select * from authors", "select distinct g, h from posts", "select g, count(*) from posts group by g")}
	}
	left := joinTerm{text: d.pick("g", "g", "h", "k", "k")}
	left.text = s.column(left.text)
	if s.table == "posts" && d.r.IntN(3) == 0 {
		left.text = s.column("p")
	}
	switch d.r.IntN(16) {
	case 0:
		left.text = s.column("k") + d.pick(" + 1", " - 1", " * 2")
	case 1:
		left = joinTerm{text: "?", args: []any{[]any{int64(1), int64(2), int64(77), nil}[d.r.IntN(4)]}}
	case 2:
		left.text = d.pick("1", "2", "null", "77")
	case 3:
		left.text = "(select " + d.pick("max(k)", "min(g)", "count(*)") + " from authors" + d.pick("", " where k > 99") + ")"
	case 4:
		if !d.calm {
			left.text = "6 / " + s.column("h")
		}
	case 5:
		left.text = d.pick("coalesce("+s.column("g")+", 2)", "case when "+s.column("h")+" > 2 then "+s.column("k")+" else "+s.column("g")+" end")
	}
	return joinTerm{text: left.text + in + q.text + ")", args: append(left.args, q.args...)}
}

// tested draws a set alone, or in an OR with other conditions, before or after them.
func (d *setDraw) tested() joinTerm {
	if !d.calm && d.r.IntN(8) == 0 {
		// A subquery that fails where a row reaches it, which none does in two of three statements.
		s := d.refs[0]
		return joinTerm{text: s.column("k") + d.pick(" > 99", " > 99", " > 1") + " and (" + s.column("g") + d.pick(" in (", " not in (") + d.pick("select 6 / (k - 2) from authors", "select k + 9223372036854775807 from posts") + ") or " + s.column("h") + " = 1)"}
	}
	if d.r.IntN(4) > 0 {
		return d.set()
	}
	other := d.leaf
	if d.r.IntN(3) == 0 {
		other = d.set
	}
	sides := []joinTerm{d.set(), other()}
	if !d.calm && d.r.IntN(3) == 0 {
		// A text that is too long, by one byte, in half of the statements: a constant, or that of a row.
		n, s := LengthLimit-1+d.r.IntN(2), d.refs[0].column("s")
		if d.r.IntN(2) == 0 {
			sides[1] = joinTerm{text: s + " = ? || ?", args: []any{strings.Repeat("y", n-10), strings.Repeat("y", 11)}}
		} else {
			sides[1] = joinTerm{text: s + " || ? = 'y'", args: []any{strings.Repeat("y", n)}}
		}
	}
	switch d.r.IntN(4) {
	case 0:
		sides[0] = joined("and", []joinTerm{sides[0], d.leaf()})
	case 1:
		sides[0] = joined("and", []joinTerm{d.leaf(), sides[0]})
	}
	shuffle(d.r, sides)
	return joined("or", sides)
}

// conditions draws a WHERE or a part of ON: a set or two, and conditions beside them that can serve an
// access.
func (d *setDraw) conditions(s joinSide, beside bool) []joinTerm {
	terms := []joinTerm{d.tested()}
	switch d.r.IntN(8) {
	case 0, 1:
		terms = append(terms, d.set())
	case 2:
		terms = append(terms, d.leaf())
	}
	if beside {
		k, g := s.column("k"), s.column("g")
		for range []int{0, 0, 0, 1, 1, 2}[d.r.IntN(6)] {
			terms = append(terms, joinTerm{text: d.pick(g+" = 1", g+" = 2", g+" is null", g+" >= 1", k+" <= 6", k+" > 2", k+" = 3", s.column("h")+" >= 1", g+" in (1, 2)", s.column("s")+" = 'a'", "1 = 1", "1 = 0")})
		}
	}
	return d.together(terms)
}

// together writes the terms to be joined by AND, with an OR in parentheses, in any order.
func (d *setDraw) together(terms []joinTerm) []joinTerm {
	for i, t := range terms {
		if len(terms) > 1 && strings.Contains(t.text, " or ") && !strings.HasPrefix(t.text, "(") {
			terms[i] = t.parenthesized()
		}
	}
	shuffle(d.r, terms)
	return terms
}

// one draws a select of one table.
func (d *setDraw) one() Call {
	d.table()
	k := d.a.column("k")
	t := joined("and", d.conditions(d.a, true))
	list := d.pick("*", k, k, k+", "+d.a.column("s"), k+", "+d.a.column("g")+", "+d.a.column("h"), d.a.column("h")+" - 1 as n, "+k, d.a.column("g"))
	tail := ""
	switch d.r.IntN(8) {
	case 0, 1:
		tail = " order by " + k + d.down()
	case 2:
		tail = " order by " + d.a.column("g") + d.down() + ", " + k + d.down()
	case 3:
		tail = " order by " + d.pick(d.a.column("h"), d.a.column("s")) + d.down() + ", " + k + d.down()
	}
	if d.r.IntN(10) == 0 {
		c := d.pick(d.a.column("g"), d.a.column("h"), d.a.column("s"))
		list, tail = "distinct "+c, d.pick("", " order by "+c+d.down())
	}
	if tail != "" && d.r.IntN(3) == 0 {
		tail += fmt.Sprint(" limit ", []int{0, 1, 2, 2, 3, 20}[d.r.IntN(6)])
	}
	return d.plain(Call{Src: "select " + list + " from " + d.a.table + " where " + t.text + tail, Args: t.args, Query: true, Supported: true})
}

// grouped draws a select with aggregates of one table, with sets in WHERE, in HAVING, or in both.
func (d *setDraw) grouped() Call {
	d.table()
	d.calm = true
	h, k := d.a.column("h"), d.a.column("k")
	c := Call{Query: true, Supported: true}
	group := d.pick(d.a.column("g"), d.a.column("g"), d.a.column("s"), "")
	list := d.pick("count(*)", "count(*), max("+k+")", "min("+d.a.column("s")+"), sum("+k+")")
	over := d.r.IntN(5) == 0
	if over {
		// It overflows for a group of two such values, also one that HAVING leaves out.
		list, group = "sum("+h+" - "+h+" + 9223372036854775807)", d.a.column("g")
	}
	if group != "" {
		list = group + ", " + list
	}
	c.Src = "select " + list + " from " + d.a.table
	having := over || d.r.IntN(3) > 0
	if !having || !over && d.r.IntN(3) == 0 {
		t := joined("and", d.conditions(d.a, true))
		c.Src, c.Args = c.Src+" where "+t.text, t.args
	}
	if group != "" {
		c.Src += " group by " + group
	}
	if having {
		set := func() joinTerm {
			in := d.pick(" in (", " in (", " not in (")
			if group == d.a.column("s") && d.r.IntN(2) == 0 {
				return joinTerm{text: d.pick(group, "min("+group+")") + in + d.texts().text + ")"}
			}
			left := []string{"count(*)", "max(" + k + ")", "max(" + h + ")", "count(*) + 1"}
			if group == d.a.column("g") {
				left = append(left, group, group, group, "min("+group+")")
			}
			q := d.integers()
			if over {
				left = left[4:7]
			}
			return joinTerm{text: d.pick(left...) + in + q.text + ")", args: q.args}
		}
		leaf := func() joinTerm {
			return joinTerm{text: d.pick("count(*) > 1", "count(*) = 1", "max("+h+") > 3", "min("+k+") <= 2", "count("+k+") in (1, 3)")}
		}
		t := set()
		beside := d.r.IntN(8)
		if over {
			beside = 8
		}
		switch beside {
		case 0:
			t = joined("and", []joinTerm{t, leaf()})
		case 1:
			t = joined("and", []joinTerm{leaf(), t})
		case 2:
			t = joined("or", []joinTerm{leaf(), t})
		case 3:
			t = joined("or", []joinTerm{t, leaf()})
		case 4:
			t = joined("and", []joinTerm{t, set()})
		}
		c.Src, c.Args = c.Src+" having "+t.text, append(c.Args, t.args...)
	}
	if group != "" && d.r.IntN(2) == 0 {
		c.Src += " order by " + group + d.down() + d.pick("", " limit 2")
	}
	return d.plain(c)
}

// join draws a join with a set in ON, in WHERE, or in both.
func (d *setDraw) join() Call {
	d.refs = []joinSide{d.a, d.b}
	d.on = []joinTerm{d.reached()}
	on := d.r.IntN(3) > 0
	if on {
		d.on = append(d.on, d.conditions(d.b, false)...)
	}
	if !on || d.r.IntN(3) == 0 {
		d.where = d.conditions(d.a, true)
	}
	d.on, d.where = d.together(d.on), d.together(d.where)
	d.output()
	if d.r.IntN(3) == 0 {
		d.third()
	}
	return d.call()
}

// third joins a third table after the two, and writes its ON, with a set two times in three, after theirs.
func (d *setDraw) third() {
	c := joinSide{table: d.pick("authors", "posts"), ref: "v"}
	on := []joinTerm{{text: c.column("k") + " = " + d.pick(d.a.column("k"), d.b.column("k"), d.b.column("g"), d.a.column("g"))}}
	if d.r.IntN(3) > 0 {
		d.refs = append(d.refs, c)
		on = append(on, d.tested())
	}
	last := &d.on[len(d.on)-1]
	then := joined("and", d.together(on))
	last.text += " " + d.pick("join", "left join", "left join") + " " + c.from() + " on " + then.text
	last.args = append(slices.Clone(last.args), then.args...)
	if i := strings.Index(d.tail, " limit "); i >= 0 && !strings.Contains(d.tail, "group by") {
		d.tail = d.tail[:i] + ", v.k" + d.tail[i:]
	}
}

// change draws an update or a delete, also with RETURNING, whose subquery often reads the table that it
// changes and a column that it sets.
func (d *setDraw) change() Call {
	d.table()
	var terms []joinTerm
	if d.r.IntN(16) == 0 {
		// A join in the subquery that most often has no lookup, which the rules then refuse.
		terms = []joinTerm{{text: "k" + d.pick(" in (", " not in (") + d.pick("select m.k from authors m join posts n on n.h = m.k", "select n.k from authors m left join posts n on n.h = m.k where n.k > 2") + ")"}}
	} else if d.r.IntN(3) == 0 {
		// Each changes what its own subquery finds, if that read the table again for each row.
		in := d.pick(" in (", " in (", " not in (")
		terms = []joinTerm{{text: d.pick("g"+in+"select max(g) from "+d.a.table+")", "g"+in+"select g from "+d.a.table+" group by g having count(*) > 1)", "k"+in+"select max(k) from "+d.a.table+")",
			"k"+in+"select min(k) from "+d.a.table+" group by g)", "k + 1"+in+"select k from "+d.a.table+")", "g"+in+"select g from "+d.a.table+" where k > 2)", "h"+in+"select min(h) from "+d.a.table+" where g is not null)")}}
	} else {
		terms = d.conditions(d.a, true)
	}
	c := Call{Supported: true}
	if d.r.IntN(3) == 0 {
		if d.r.IntN(2) == 0 {
			// A few rows, so that the tables keep some.
			terms = d.together(append(terms, joinTerm{text: d.a.column("k") + d.pick(" > 5", " = 2", " = 4")}))
		}
		c.Src = "delete from " + d.a.table
	} else {
		value := []any{nil, int64(1), int64(2), int64(3), int64(4)}[d.r.IntN(5)]
		c.Src, c.Args = "update "+d.a.table+" set g = ?", []any{value}
		if value != nil && d.r.IntN(4) == 0 {
			// A row that the condition finds can fail.
			c.Src = "update " + d.a.table + " set g = 6 / (h - ?)"
		}
		if d.r.IntN(3) == 0 {
			c.Src += ", s = " + d.pick("'a'", "'b'", "null")
		}
	}
	t := joined("and", terms)
	c.Src, c.Args = c.Src+" where "+t.text, append(c.Args, t.args...)
	if d.r.IntN(3) == 0 {
		c.Query = true
		c.Src += " returning " + d.pick("k", "k, s", "*")
	}
	return d.bare(c)
}

// refused draws a statement that s4ql refuses with advice, and puts one that follows it in the queue.
func (d *setDraw) refused() Call {
	refuse := func(why, advice, src string, instead ...string) Call {
		for _, src := range instead {
			d.s.queue = append(d.s.queue, Call{Src: src, Query: true, Supported: true, Follows: why})
		}
		return Call{Src: src, Query: true, Refusal: why, Advice: advice}
	}
	switch d.r.IntN(8) {
	case 0:
		return refuse("join the table of a correlated IN", "correlated subquery in IN; join its table with the conditions of the subquery and the equality in ON, and write SELECT DISTINCT with the primary key in the list",
			"select k from authors where g in (select g from posts where posts.k = authors.h)", "select distinct authors.k from authors join posts on posts.k = authors.h and posts.g = authors.g")
	case 1:
		return refuse("write a left join for a correlated NOT IN", "correlated subquery in NOT IN; write a LEFT JOIN of its table with the conditions of the subquery and (x = c OR x IS NULL OR c IS NULL) in ON, for x NOT IN (SELECT c ...), and test the primary key of that table for NULL, and with LIMIT end ORDER BY with the primary keys of both tables",
			"select k from authors where h not in (select h from posts where posts.k = authors.g)", "select authors.k from authors left join posts on posts.k = authors.g and (authors.h = posts.h or authors.h is null or posts.h is null) where posts.k is null")
	case 2:
		return refuse("write one IN for each SELECT", "compound SELECT in a subquery of IN; write one IN for each SELECT, joined by OR",
			"select k from posts where g in (select g from authors union select h from authors)", "select k from posts where g in (select g from authors) or g in (select h from authors)")
	case 3:
		return refuse("write one NOT IN for each SELECT", "compound SELECT in a subquery of NOT IN; write one NOT IN for each SELECT, joined by AND",
			"select k from posts where k not in (select k from authors union all select h from authors)", "select k from posts where k not in (select k from authors) and k not in (select h from authors)")
	case 4:
		return refuse("write the values of VALUES in the list", "IN of VALUES; write the values in the list, as in x IN (1, 2)",
			"select k from posts where g in (values (1), (2))", "select k from posts where g in (1, 2) or k in (select k from posts where 1 = 0)")
	case 5:
		return refuse("write the value in the list", "IN of a SELECT without FROM; write the value in the list, as in x IN (1)",
			"select k from posts where g in (select 2)", "select k from posts where g in (2) or k in (select k from posts where 1 = 0)")
	case 6:
		return refuse("name the column of the table", "IN of a table; write IN (SELECT ... FROM ...) with the column of the table",
			"select k from posts where g in authors", "select k from posts where g in (select k from authors)")
	}
	return refuse("leave out an ORDER BY that decides nothing", "ORDER BY an aggregate in a subquery of IN without LIMIT; leave out ORDER BY, which decides nothing there",
		"select k from posts where g in (select g from posts group by g order by count(*))", "select k from posts where g in (select g from posts group by g)")
}
