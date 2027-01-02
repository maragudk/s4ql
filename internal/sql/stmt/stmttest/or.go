package stmttest

import (
	"fmt"
	"strings"
)

// orSequence draws the calls of [Profile.Ors]: selects of one table and of a join, updates, and deletes
// with an OR in WHERE, in ON, in HAVING, or in a subquery, on the tables of a [joinSequence], whose
// writes and setup run between them.
type orSequence struct {
	tables *joinSequence
}

func newOrSequence(r Rand) *orSequence { return &orSequence{tables: newJoinSequence(r)} }

// next call: one that follows a refusal, a statement with an OR, a write, or the setup.
func (s *orSequence) next(r Rand) Call {
	if len(s.tables.queue) > 0 {
		return s.tables.next(r)
	}
	switch r.IntN(24) {
	case 0:
		return s.tables.again()
	case 1, 2, 3:
		return s.tables.write(r)
	}
	d := &orDraw{joinDraw: newJoinDraw(r, s.tables)}
	switch r.IntN(26) {
	case 24:
		return d.failingSide()
	case 25:
		return d.outerSide()
	case 0:
		return d.refused()
	case 1, 2, 3, 4, 5, 6:
		return d.join()
	case 7, 8, 9, 10, 11:
		return d.change()
	case 12, 13, 14:
		return d.grouped()
	}
	return d.one()
}

// orDraw is a statement with an OR as it is drawn. Its table a is the one that the statement reads or
// changes, and b the other one of a join.
type orDraw struct {
	*joinDraw
	// refs are the sides whose columns a condition can name.
	refs []joinSide
	// calm reports whether no condition can fail but by a guarded one.
	calm bool
}

func joined(word string, terms []joinTerm) joinTerm {
	var all joinTerm
	for i, t := range terms {
		all.text += []string{"", " " + word + " "}[min(i, 1)] + t.text
		all.args = append(all.args, t.args...)
	}
	return all
}

func (t joinTerm) parenthesized() joinTerm { return joinTerm{text: "(" + t.text + ")", args: t.args} }

// leaf draws a condition that is no OR.
func (d *orDraw) leaf() joinTerm {
	s := d.refs[d.r.IntN(len(d.refs))]
	text := func(options ...string) joinTerm { return joinTerm{text: d.pick(options...)} }
	h, g, k := s.column("h"), s.column("g"), s.column("k")
	n := d.r.IntN(26)
	if d.calm && n >= 22 {
		n = 0
	}
	switch n {
	case 0, 1, 2:
		return text(h+" > 2", h+" = 1", h+" <> 3", g+" = 1", g+" = 2", g+" >= 2", g+" < 2", s.column("s")+" = 'a'", s.column("s")+" <> 'b'", s.column("s")+" > 'a'", "2 < "+h, "'b' = "+s.column("s"))
	case 3, 4, 5:
		return joinTerm{text: k + d.pick(" = ", " = ", " <> ", " < ", " >= ") + "?", args: []any{int64(1 + d.r.IntN(9))}}
	case 6, 7:
		return joinTerm{text: d.pick(g, h, k) + " = ?", args: []any{[]any{int64(1), int64(2), int64(3), nil}[d.r.IntN(4)]}}
	case 8, 9:
		return text(g+" is null", g+" is not null", s.column("s")+" is null", s.column("s")+" is not null", h+" is null", g+" = null", s.column("t")+" is null")
	case 10, 11, 12:
		return text(g+" in (1, 3)", k+" in (1, 2, 5)", h+" not in (1, 2)", g+" not in (1, null)", g+" in (2, null)", h+" in ("+g+", 4)", s.column("s")+" in ('a', 'c')")
	case 13:
		return text("1 = 0", "null = 1", "1 = 1", "2 in (1, 3)", "1 = 1")
	case 14:
		return joinTerm{text: "? = ?", args: []any{int64(1), []any{int64(1), int64(2), int64(2), nil}[d.r.IntN(4)]}}
	case 15, 16:
		return text("exists (select * from posts where h = "+d.pick("1", "2", "77")+")", "exists (select * from authors where g = 9 or k = "+d.pick("1", "99")+")")
	case 17, 18:
		return text(k+d.pick(" = ", " > ")+"(select "+d.pick("max(k)", "min(k)", "count(*)")+" from authors where "+d.pick("k < 4", "k = 2 or h > 2", "g = 1 and (h = 1 or s is null)")+")",
			"(select count(*) from posts) > "+d.pick("0", "3", "30"), g+" = (select h from authors where k = 77)", "(select max(k) from posts where g = 1 or p = 2) > "+d.pick("2", "50"))
	case 19:
		o := d.refs[d.r.IntN(len(d.refs))]
		return text(h+" > "+o.column("k"), g+" = "+o.column("h"), o.column("k")+" <> "+g, s.column("s")+" = "+o.column("s"))
	case 20, 21:
		return text("lower("+s.column("s")+") = 'b'", h+" - 1 > 1", g+" + "+k+" > 4", "hex("+s.column("s")+") = '61'")
	case 22, 23:
		return text("6 / "+h+" > 1", h+" + 2 > 4", h+" * 3 = 3", "hex("+s.column("t")+") = 'q'", "6 / ("+k+" - 3) > 0")
	case 24:
		// A constant that can fail, and a subquery that often gives two rows.
		return joinTerm{text: d.pick("6 / ? > 7", h+" = 6 / ?", h+" in (6 / ?, 1)"), args: []any{int64(d.r.IntN(2))}}
	}
	if d.r.IntN(3) == 0 {
		return joinTerm{text: s.column("s") + " = ? || ?", args: []any{strings.Repeat("y", LengthLimit/2+d.r.IntN(2)), strings.Repeat("y", LengthLimit/2)}}
	}
	return text(k + " = (select k from posts where h = " + d.pick("1", "2", "3") + ")")
}

// or draws conditions joined by OR, without parentheses around them.
func (d *orDraw) or(depth int) joinTerm {
	if d.r.IntN(5) == 0 {
		return d.guarded()
	}
	var sides []joinTerm
	for range []int{2, 2, 2, 3}[d.r.IntN(4)] {
		side := []joinTerm{d.leaf()}
		if d.r.IntN(3) == 0 {
			side = append(side, d.leaf())
		}
		if depth < 2 && d.r.IntN(5) == 0 {
			side = append(side, d.or(depth+1).parenthesized())
			shuffle(d.r, side)
		}
		t := joined("and", side)
		if d.r.IntN(6) == 0 {
			t = t.parenthesized()
		}
		sides = append(sides, t)
	}
	return joined("or", sides)
}

// failingSide draws a select in a sorted order whose OR has a side that fails for one row, or for each, before one that is true for every row.
func (d *orDraw) failingSide() Call {
	fails := "6 / (k - " + d.pick("1", "2", "3", "4") + ") > 0"
	if d.r.IntN(4) == 0 {
		fails = "k = (select k from posts)"
	}
	return Call{Src: "select k, " + d.pick("h", "s") + " from posts where " + fails + " or k " + d.pick("> 0", ">= 1", "<> 77") + " order by h" + d.down() + ", k", Query: true, Supported: true}
}

// outerSide draws a left join in a sorted order whose WHERE has an OR of a condition on the outer table and one that a row of the
// inner table passes, and no row of NULLs.
func (d *orDraw) outerSide() Call {
	where := "x." + d.pick("g = 2", "g is null", "h > 3", "k < 3") + " or y." + d.pick("k > 2", "h > 1", "k <> 4", "h >= 1")
	return Call{Src: "select x.k, y.k from " + d.pick("posts", "authors") + " as x left join posts as y on y.p = x.k where " + where + " order by y.h" + d.down() + ", x.k, y.k", Query: true, Supported: true}
}

// guarded draws an OR of which a side fails on the rows of which another is true: with that first, no
// row fails, and with it second, one does.
func (d *orDraw) guarded() joinTerm {
	s := d.refs[d.r.IntN(len(d.refs))]
	h := s.column("h")
	pair := [][2]string{
		{h + " = 0", "6 / " + h + " > 2"},
		{h + " > 9", h + " + 2 > 4"},
		{h + " > 9", h + " * 3 = 3"},
		{s.column("t") + " <> 'y'", "hex(" + s.column("t") + ") = '7'"},
		{s.column("k") + " > 0", "6 / (" + s.column("k") + " - " + s.column("k") + ") = 1"},
		{s.column("k") + " > 0", s.column("k") + " = (select k from posts)"},
	}[d.r.IntN(6)]
	if d.r.IntN(5) == 0 && !d.calm {
		pair[0], pair[1] = pair[1], pair[0]
	}
	sides := []joinTerm{{text: pair[0]}, {text: pair[1]}}
	if d.r.IntN(3) == 0 {
		calm := d.calm
		d.calm = true
		sides = append(sides, d.leaf())
		d.calm = calm
	}
	return joined("or", sides)
}

// constant draws an OR between values, which holds for every row or for none.
func (d *orDraw) constant() joinTerm {
	leaf := func() joinTerm {
		if !d.calm && d.r.IntN(6) == 0 {
			return joinTerm{text: "6 / ? > 7", args: []any{int64(0)}}
		}
		if d.r.IntN(3) == 0 {
			return joinTerm{text: "? = ?", args: []any{int64(1), []any{int64(1), int64(2), nil}[d.r.IntN(3)]}}
		}
		return joinTerm{text: d.pick("1 = 0", "2 = 1", "null = 1", "2 in (1, 3)", "? = 3", "exists (select * from posts where h = "+d.pick("1", "77")+")", "(select count(*) from posts) > "+d.pick("3", "30"))}
	}
	var sides []joinTerm
	for range 2 + d.r.IntN(2) {
		t := leaf()
		if t.text == "? = 3" {
			t.args = []any{int64(1 + d.r.IntN(3))}
		}
		sides = append(sides, t)
	}
	return joined("or", sides)
}

// reached draws the condition of a join that finds the rows of the table b.
func (d *orDraw) reached() joinTerm {
	k := d.b.column("k")
	if d.b.table == "posts" {
		return joinTerm{text: d.pick(d.equal(d.b.column("p"), d.a.column("k")), d.equal(d.b.column("g"), d.a.column("g")), d.equal(d.b.column("g"), "1"), d.equal(k, d.a.column("h")))}
	}
	return joinTerm{text: d.equal(k, d.a.column(d.pick("k", "g", "h")))}
}

// conditions draws a WHERE or a part of ON: one OR or two, and conditions beside them that can serve an
// access.
func (d *orDraw) conditions(s joinSide, beside bool) []joinTerm {
	terms := []joinTerm{d.or(0)}
	switch d.r.IntN(12) {
	case 0:
		terms = append(terms, d.or(1))
	case 1:
		terms = append(terms, d.constant())
	case 2:
		terms[0] = d.constant()
	}
	if beside {
		k, g := s.column("k"), s.column("g")
		for range []int{0, 1, 1, 1, 2}[d.r.IntN(5)] {
			terms = append(terms, joinTerm{text: d.pick(g+" = 1", g+" = 1", g+" = 2", g+" is null", g+" >= 1", k+" <= 6", k+" > 2", k+" = 3", s.column("h")+" >= 1", g+" in (1, 2)", s.column("s")+" = 'a'", "1 = 1")})
		}
	}
	if len(terms) == 1 {
		return terms
	}
	for i := range terms {
		if strings.Contains(terms[i].text, " or ") {
			terms[i] = terms[i].parenthesized()
		}
	}
	shuffle(d.r, terms)
	return terms
}

// table makes the statement one of the table a alone, which it names by itself.
func (d *orDraw) table() {
	if d.r.IntN(3) > 0 {
		d.a.table = "posts"
	}
	d.a.ref = d.a.table
	d.refs = []joinSide{d.a}
	d.calm = d.r.IntN(2) > 0
}

// bare leaves the name of the table out before every column.
func (d *orDraw) bare(c Call) Call {
	c.Src = strings.ReplaceAll(c.Src, d.a.table+".", "")
	return c
}

// plain leaves the name of the table out before each column, as most statements write them.
func (d *orDraw) plain(c Call) Call {
	if d.r.IntN(8) > 0 {
		return d.bare(c)
	}
	return c
}

func (d *orDraw) down() string { return d.pick("", "", " asc", " desc", " desc") }

// one draws a select of one table.
func (d *orDraw) one() Call {
	d.table()
	k := d.a.column("k")
	t := joined("and", d.conditions(d.a, true))
	list := d.pick("*", k, k, k+", "+d.a.column("s"), k+", "+d.a.column("g")+", "+d.a.column("h"), d.a.column("h")+" + 1 as n, "+k, d.a.column("g"))
	tail := ""
	switch d.r.IntN(8) {
	case 0, 1:
		tail = " order by " + k + d.down()
	case 2:
		tail = " order by " + d.a.column("g") + d.down() + ", " + k + d.down()
	case 3:
		tail = " order by " + d.pick(d.a.column("h"), d.a.column("s")) + d.down() + ", " + k + d.down()
	case 4:
		tail = " order by " + d.pick(d.a.column("g"), d.a.column("s"))
	}
	if strings.Contains(tail, k) && d.r.IntN(3) == 0 {
		tail += fmt.Sprint(" limit ", []int{0, 1, 1, 2, 3, 20}[d.r.IntN(6)])
	}
	return d.plain(Call{Src: "select " + list + " from " + d.a.table + " where " + t.text + tail, Args: t.args, Query: true, Supported: true})
}

// grouped draws a select with aggregates of one table or of a join, with an OR in WHERE, in HAVING, or
// in both.
func (d *orDraw) grouped() Call {
	d.table()
	d.calm = true
	g, h, k := d.a.column("g"), d.a.column("h"), d.a.column("k")
	c := Call{Query: true, Supported: true}
	group := d.pick(g, d.a.column("s"), "")
	list := d.pick("count(*)", "count(*), max("+k+")", "min("+d.a.column("s")+"), sum("+k+")")
	if group != "" {
		list = group + ", " + list
	}
	c.Src = "select " + list + " from " + d.a.table
	having := d.r.IntN(3) > 0
	if !having || d.r.IntN(2) == 0 {
		t := joined("and", d.conditions(d.a, true))
		c.Src, c.Args = c.Src+" where "+t.text, t.args
	}
	if group != "" {
		c.Src += " group by " + group
	}
	if having {
		leaf := func() string {
			options := []string{"count(*) > 1", "count(*) = 1", "max(" + h + ") > 3", "min(" + k + ") <= 2", "min(" + d.a.column("s") + ") = 'a'", "sum(" + k + ") + 1 > 9", "max(" + g + ") is null", "count(" + g + ") in (1, 3)", "1 = 0"}
			if group != "" {
				options = append(options, group+" is null", group+" is not null")
			}
			return d.pick(options...)
		}
		or := func() string { return leaf() + d.pick(" or ", " or ", " and "+leaf()+" or ") + leaf() }
		text := or()
		switch d.r.IntN(5) {
		case 0:
			text = "(" + text + ") and " + leaf()
		case 1:
			text = leaf() + " and (" + text + ") or 6 / max(" + h + ") > 2"
		case 2:
			text += " or " + leaf()
		}
		c.Src += " having " + text
	}
	if group != "" && d.r.IntN(2) == 0 {
		c.Src += " order by " + group + d.down() + d.pick("", " limit 2")
	}
	return d.plain(c)
}

// join draws a join with an OR in ON, in WHERE, or in both.
func (d *orDraw) join() Call {
	d.refs = []joinSide{d.a, d.b}
	d.calm = d.r.IntN(2) > 0
	d.on = []joinTerm{d.reached()}
	on := d.r.IntN(3) > 0
	if on {
		d.on = append(d.on, d.conditions(d.b, false)...)
	}
	if !on || d.r.IntN(2) == 0 {
		d.where = d.conditions(d.a, true)
	}
	for _, terms := range [][]joinTerm{d.on, d.where} {
		for i, t := range terms {
			if len(terms) > 1 && strings.Contains(t.text, " or ") && !strings.HasPrefix(t.text, "(") {
				terms[i] = t.parenthesized()
			}
		}
	}
	shuffle(d.r, d.on)
	d.output()
	return d.call()
}

// change draws an update or a delete, also with RETURNING.
func (d *orDraw) change() Call {
	d.table()
	terms := d.conditions(d.a, true)
	c := Call{Supported: true}
	if d.r.IntN(3) == 0 {
		// A few rows, so that the tables keep some.
		terms = append(terms, joinTerm{text: d.a.column("k") + d.pick(" > 5", " = 2", " = 4")})
		for i := range terms {
			if strings.Contains(terms[i].text, " or ") && !strings.HasPrefix(terms[i].text, "(") {
				terms[i] = terms[i].parenthesized()
			}
		}
		c.Src = "delete from " + d.a.table
	} else {
		value := []any{nil, int64(1), int64(2), int64(3)}[d.r.IntN(4)]
		c.Src, c.Args = "update "+d.a.table+" set g = ?", []any{value}
		if value != nil && d.r.IntN(3) == 0 {
			// A row that the condition finds can fail.
			c.Src = "update " + d.a.table + " set g = 6 / (h - ?)"
		}
		if d.r.IntN(2) == 0 {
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

// refused draws a statement that s4ql refuses, and puts one that follows it in the queue, or a NOT EXISTS, which it
// runs, and puts a count of the same rows there.
func (d *orDraw) refused() Call {
	d.table()
	where := func(why, form, text, instead string) Call {
		src := "select k, g from " + d.a.table + " where "
		d.s.queue = append(d.s.queue, Call{Src: src + instead, Query: true, Supported: true, Follows: why})
		return Call{Src: src + text, Query: true, Refusal: why, Form: form}
	}
	switch d.r.IntN(5) {
	case 0:
		return where("write the opposite operator", "NOT operator", "g = 1 or not h > 2", "g = 1 or h <= 2")
	case 1:
		return where("write the opposite of each condition", "NOT operator", "not (g = 1 or h > 2)", "g <> 1 and h <= 2")
	case 2:
		// NOT EXISTS runs, beside a count of the same rows.
		return where("", "", "g = 1 or not exists (select * from authors where k = 77)", "g = 1 or (select count(*) from authors where k = 77) = 0")
	case 3:
		return where("write OR as a condition of its own", "OR as an operand", "(g = 1 or h > 2) = 1", "g = 1 or h > 2")
	}
	const why = "write one join for each side of the OR"
	d.b = joinSide{map[bool]string{true: "authors", false: "posts"}[d.a.table == "posts"], ""}
	d.b.ref = d.b.table
	key, h := d.b.column("k"), d.a.column("h")
	src := "select " + d.a.column("k") + ", " + key + " from " + d.a.table + " join " + d.b.table + " on "
	d.s.queue = append(d.s.queue,
		Call{Src: src + key + " = " + h, Query: true, Supported: true, Follows: why},
		Call{Src: src + key + " = " + d.a.column("k") + " and " + key + " <> " + h, Query: true, Supported: true, Follows: why})
	return Call{Src: src + "(" + key + " = " + h + " or " + key + " = " + d.a.column("k") + ")", Query: true, Supported: true, Refusal: why, Form: withoutLookup("join")}
}
