package stmttest

import (
	"fmt"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// rowOrderSequence draws the calls of [Profile.RowOrders]: selects whose rows come in one order for a reason of s4ql's rule, and beside each
// reason the select that lacks a part of it, whose rows can tie. The rows of the tables tie in every column that is no key, and
// their reals are mostly zeros, with a [signColumn]. The text of each says what it must give: see [Profile.JudgedByText].
type rowOrderSequence struct {
	setup []string
	queue []Call
}

// newRowOrderSequence draws the rows and the indexes of the tables.
func newRowOrderSequence(r Rand) *rowOrderSequence {
	d := &rowOrderDraw{r: r}
	s := &rowOrderSequence{setup: []string{
		"create table if not exists cards (k int primary key, g int, h int not null, s text not null, r real not null, u int unique, sg int not null) strict, without rowid",
		"create table if not exists marks (g int, k int, h int not null, r real not null, sg int not null, primary key (" + d.pick("g, k", "k, g") + ")) strict, without rowid",
	}}
	if d.one(2) {
		s.setup = append(s.setup, "create index if not exists cards_g on cards ("+d.pick("g", "g desc", "g, h desc", "h, g")+")")
	}
	if d.one(2) {
		s.setup = append(s.setup, "create index if not exists marks_h on marks (h"+d.pick("", " desc")+")")
	}
	for k := range 9 {
		s.setup = append(s.setup, fmt.Sprintf("insert into cards values (%v) on conflict (k) do nothing", d.card(k+1)))
	}
	for range 8 {
		s.setup = append(s.setup, "insert into marks values ("+d.mark()+") on conflict do nothing")
	}
	for _, src := range s.setup {
		s.queue = append(s.queue, Call{Src: src, Supported: true})
	}
	return s
}

// next call: one of the queue, a select, a write, or the setup.
func (s *rowOrderSequence) next(r Rand) Call {
	if len(s.queue) > 0 {
		c := s.queue[0]
		s.queue = s.queue[1:]
		return c
	}
	return signedCall(r, s.draw(r), map[string]string{"cards": "r", "marks": "r"})
}

// draw a call that is not one of the queue.
func (s *rowOrderSequence) draw(r Rand) Call {
	d := &rowOrderDraw{r: r}
	switch n := r.IntN(26); {
	case n == 0:
		return batch(s.setup)
	case n < 4:
		return Call{Src: d.write(), Supported: true}
	}
	return Call{Src: d.statement(), Query: true}
}

// rowOrderDraw draws one statement.
type rowOrderDraw struct {
	r Rand
}

func (d *rowOrderDraw) pick(options ...string) string { return options[d.r.IntN(len(options))] }

func (d *rowOrderDraw) one(n int) bool { return d.r.IntN(n) == 0 }

// card draws the values of the row of the table cards with the key k. Its column u is NULL in many rows, and else tells them apart.
func (d *rowOrderDraw) card(k int) string {
	u := "null"
	if d.one(2) {
		u = fmt.Sprint(20 - k)
	}
	keys := fmt.Sprintf("%v, %v, %v, %v", k, d.pick("1", "1", "2", "3", "null"), d.pick("1", "1", "2"), d.pick("'a'", "'a'", "'A'", "'b'"))
	stored, sign := storedSign(d.real())
	return fmt.Sprintf("%v, %v, %v, %v", keys, stored, u, sign)
}

func (d *rowOrderDraw) mark() string {
	keys := fmt.Sprintf("%v, %v, %v", 1+d.r.IntN(4), 1+d.r.IntN(4), d.pick("1", "1", "2"))
	stored, sign := storedSign(d.real())
	return fmt.Sprintf("%v, %v, %v", keys, stored, sign)
}

func (d *rowOrderDraw) real() string { return d.pick("0.0", "-0.0", "0.0", "-0.0", "1.0") }

// write of a row of a table.
func (d *rowOrderDraw) write() string {
	k := 1 + d.r.IntN(9)
	switch d.r.IntN(4) {
	case 0:
		return "delete from " + d.pick("cards", "marks") + fmt.Sprintf(" where k = %v and h = 2", k)
	case 1:
		return "update cards set r = " + d.real() + fmt.Sprintf(", g = %v where k = %v", d.pick("1", "2", "null"), k)
	case 2:
		return "insert into marks values (" + d.mark() + ") on conflict do nothing"
	}
	return fmt.Sprintf("insert into cards values (%v) on conflict (k) do update set r = excluded.r, h = excluded.h", d.card(k))
}

// ordered gives the text of a select with an ORDER BY of one of the lists of terms total, or with one of those of tied, which can leave
// two of its rows tied, or with none, and at times with a LIMIT.
func (d *rowOrderDraw) ordered(src string, total, tied []string) string {
	order := ""
	switch n := d.r.IntN(16); {
	case n == 0:
		// None, which leaves the order open.
	case n < 8 && len(tied) > 0, len(total) == 0:
		order = d.pick(tied...)
	default:
		order = d.pick(total...)
	}
	if order != "" {
		src += " order by " + order
		if !strings.HasSuffix(order, " desc") {
			src += d.pick("", "", " desc")
		}
	}
	return src + d.pick("", "", "", " limit 3")
}

// statement draws a select of one of the forms.
func (d *rowOrderDraw) statement() string {
	switch d.r.IntN(15) {
	case 12, 13:
		return d.zeroTies()
	case 14:
		return d.drawnTies()
	case 0, 1:
		return d.table()
	case 2, 3:
		return d.join()
	case 4:
		return d.leftJoin()
	case 5:
		return d.groups()
	case 6:
		return d.distinct()
	case 7:
		return d.compound()
	case 8, 9:
		return d.numbered()
	}
	return d.body()
}

// table draws a select of one table: with its key, with a unique column that takes NULL and at times a condition that leaves none, with a
// pinned column, and in a random order.
func (d *rowOrderDraw) table() string {
	list := "select " + d.pick("k, g", "g, h", "s, k", "h, r", "*") + " from cards"
	switch d.r.IntN(7) {
	case 0:
		return "select " + d.pick("k", "k, r", "*") + " from cards" + d.pick("", " where h > 0") + " order by random()" + d.pick("", "", "", " limit 7")
	case 1:
		// Two rows can have NULL in u.
		return d.ordered(list, []string{"u, k", "k"}, []string{"u", "u desc, h"})
	case 2, 6:
		where := " where u " + d.pick("> 0", "is not null", "<> 12", "in (12, 13, 14, 15, 16)", "not in (12)", "not in (13, k)", "> 14 or u < 13", "> 14 or g = 1 and u < 15")
		if d.one(3) {
			// The condition is around the body.
			return d.around(where)
		}
		if d.one(2) {
			// NULL passes by one of the sides.
			return d.ordered(list+where+d.pick(" or g = 1", " or u is null", " or h = 1 and k > 2"), []string{"u, k", "k"}, []string{"u", "u, h"})
		}
		return d.ordered(list+where, []string{"u", "h, u"}, []string{"h", "g, h"})
	case 3:
		return d.ordered(list+" where g = 1", []string{"k", "h desc, k"}, []string{"h", "g, h"})
	case 4:
		return d.ordered("select "+d.pick("g, h", "h, s, g", "h * 2 as p, g, h", "h, g, null as p")+" from cards", []string{"g, h, s"}, []string{"h", "h, s"})
	}
	return d.ordered(list, []string{"k", "g, k", "s desc, k", "r, k"}, []string{"g", "g, h", "h desc, s", "r"})
}

// around draws a select with the condition over a body that shows a unique column which takes NULL and no other key: over the rows of a
// table, of a DISTINCT, or of a UNION ALL that has each twice, with their numbers, through up to two bodies more.
func (d *rowOrderDraw) around(where string) string {
	columns, where := "u, h, s, g", strings.ReplaceAll(where, "(13, k)", "(13, h)")
	body := d.pick("select ", "select distinct ") + columns + " from cards"
	total := []string{"x.u", "x.h, x.u"}
	if d.one(4) {
		body = "select y.u, y.h, z.k as s, row_number() over (order by z.k, y.k) as g from (select k from marks union all select k from marks) as z join cards as y on y.k = z.k"
		total = []string{"x.u, x.g", "x.g"}
	}
	for range d.r.IntN(3) {
		body = "select " + columns + " from (" + body + ") as y"
	}
	if d.one(4) {
		where, total = "", []string{"x.u, x.h, x.s, x.g"}
	}
	return d.ordered("select x."+d.pick("u", "u, x.h", "u, x.g", "u, x.h * 2 as p")+" from ("+body+") as x"+where, total, []string{"x.h", "x.u, x.s"})
}

// join draws one whose second table is looked up by its whole key, by a part of it, or by no key.
func (d *rowOrderDraw) join() string {
	list := "select " + d.pick("x.k, y.k", "x.s, y.h", "x.k, y.r, y.g") + " from "
	switch d.r.IntN(4) {
	case 0:
		// Each row of marks leads to one of cards.
		return d.ordered(list+"marks as x join cards as y on y.k = x.g", []string{"x.g, x.k", "x.k, y.k", "x.h, y.k, x.k"}, []string{"y.k", "x.k", "x.h, y.k"})
	case 1:
		// A row of cards leads to several of marks, whose columns k are all on one side of its column h.
		return d.ordered(list+"cards as x join marks as y on y.g = x.k and y.k "+d.pick(">", ">=", "<>", "<=")+" x.h", []string{"x.k, y.k", "y.g, y.k"}, []string{"x.k", "x.k, x.h", "x.k, y.g"})
	case 2:
		return d.ordered(list+"cards as x join marks as y on y.g = x.k", []string{"x.k, y.k", "y.g, y.k", "y.k, x.k"}, []string{"x.k", "y.k", "x.k, y.h"})
	}
	return d.ordered(list+"cards as x join marks as y on y.g = x.h and y.k = x.g", []string{"x.k", "x.h, x.k"}, []string{"y.g, y.k", "x.h, x.g"})
}

// leftJoin draws one or two, of which the last looks its table up by its key in a table before it.
func (d *rowOrderDraw) leftJoin() string {
	list := "select " + d.pick("x.k, y.k", "x.k, y.h, y.r", "x.s, y.k") + " from "
	switch d.r.IntN(3) {
	case 0:
		return d.ordered(list+"marks as x left join cards as y on y.k = x.g", []string{"x.g, x.k"}, []string{"x.k", "y.k", "y.k, x.h"})
	case 1:
		return d.ordered(list+"cards as x left join marks as z on z.g = x.k left join cards as y on y.k = z.k", []string{"x.k, z.k"}, []string{"x.k", "x.k, z.h", "z.g, z.k"})
	}
	return d.ordered(list+"cards as x left join marks as z on z.g = x.k and z.k = x.g left join cards as y on y.k = z.h", []string{"x.k"}, []string{"z.k", "x.g, z.g"})
}

// groups draws a select with GROUP BY, with every term of it in the ORDER BY or with a part of them.
func (d *rowOrderDraw) groups() string {
	if d.one(3) {
		// One of the two terms follows from the other.
		return d.ordered("select y.k, y.g, count(*) as n from marks as x join cards as y on y.k = x.g group by y.k, y.g", []string{"y.k", "y.k, y.g"}, []string{"y.g", "n", "n, y.g"})
	}
	return d.ordered("select g, h, count(*) as n from cards"+d.pick("", " where h > 0", " where s = 'a'")+" group by g, h"+d.pick("", " having count(*) > 0"),
		[]string{"g, h", "h, g", "n, h desc, g"}, []string{"g", "h", "n", "n, g"})
}

// distinct draws a select with DISTINCT, with every result column in the ORDER BY or with a part of them.
func (d *rowOrderDraw) distinct() string {
	switch d.r.IntN(3) {
	case 0:
		return d.ordered("select distinct k, g, h from cards", []string{"k", "h, k"}, []string{"g", "h", "g, h"})
	case 1:
		return d.ordered("select distinct x.h, y.k, y.g from marks as x join cards as y on y.k = x.g", []string{"x.h, y.k", "1, 2, 3"}, []string{"x.h", "y.k", "y.g, x.h"})
	}
	return d.ordered("select distinct g, h, s from cards", []string{"g, h, s", "h, s, g"}, []string{"g", "g, h", "s"})
}

// compound draws one, which needs every result column in the ORDER BY. The rows of a UNION ALL can tie with the two zeros in every order.
func (d *rowOrderDraw) compound() string {
	switch d.r.IntN(3) {
	case 0:
		return d.ordered("select g, h, r from cards union all select g, h, "+d.pick("r", "r * 1.0", "-r")+" from marks", []string{"1, 2, 3", "3, 1, 2"}, []string{"1, 2", "3"})
	case 1:
		return d.ordered("select k, h from cards union all select k, h from marks", []string{"1, 2", "2, 1"}, []string{"1", "2"})
	}
	return d.ordered("select g, h from cards union select g, h from marks", []string{"1, 2", "2 desc, 1"}, []string{"1", "2"})
}

// numbered draws a select over the rows of a body with the number of a row_number(), which tells them apart with its partition.
func (d *rowOrderDraw) numbered() string {
	body := "select k, g, h, r, row_number() over (partition by " + d.pick("g", "h") + " order by k) as n from cards"
	total, tied := []string{"n, k", "k"}, []string{"n", "n desc, r"}
	list := "select k, n"
	switch {
	case d.one(4):
		// The rows do not show the column that has a first row for each of its values.
		body = "select k, r, row_number() over (partition by h order by k) as n from cards"
		tied = []string{"n", "n, r"}
	case d.one(3):
		body, list = "select g, h, r, row_number() over (partition by g order by h, k) as n from cards", "select g, h, n"
		total, tied = []string{"g, n", "n, g"}, []string{"n", "n, h", "g, h"}
	case d.one(2):
		body, list = "select h, r, row_number() over (order by k) as n from cards", "select h, r, n"
		total, tied = []string{"n", "h, n"}, []string{"h", "h, r"}
	}
	return d.over(list, body, total, tied)
}

// body draws a select over the rows of one that ties them, or shows what tells them apart.
func (d *rowOrderDraw) body() string {
	both := "select k, h, r from cards union all select k, h, " + d.pick("r", "r * -1.0") + " from marks"
	switch d.r.IntN(11) {
	case 9, 10:
		return d.redrawn()
	case 0:
		// The two rows that are equal can have two zeros.
		return d.over("select k, h, r", both, []string{"k, h, r", "k, r, h"}, []string{"k, h", "r"})
	case 1:
		return d.over("select k, h", both, []string{"k, h", "h, k"}, []string{"k", "h"})
	case 2:
		// The two rows that are equal have two numbers.
		return d.over("select k, h, row_number() over (order by k, h) as n", "select k, h from cards union all select k, h from cards", []string{"n"}, []string{"k, h", "h, k"})
	case 7, 8:
		return d.numberedZeros()
	case 3:
		return d.over("select g, h, n", "select g, h, count(*) as n from cards group by g, h", []string{"g, h"}, []string{"g", "n, h"})
	case 4:
		return d.over("select g, h", "select distinct g, h from cards", []string{"g, h", "h, g"}, []string{"g", "h"})
	case 5:
		return d.over("select g, k", "select g, k, h from cards order by h, k limit 6", []string{"k", "g, k"}, []string{"g", "h"})
	}
	return d.ordered("select x.k, y.h from marks as x join (select "+d.pick("g, h, max(k) as m from cards group by g, h", "g, h, row_number() over (partition by g order by k) as m from cards")+") as y on y.g = x.g",
		[]string{"x.k, x.g, y.h, y.m"}, []string{"x.k, x.g", "x.k, y.h", "x.k, x.g, y.m"})
}

// redrawn draws a select that calls randomblob for the rows of a UNION ALL, of which some are equal: in a condition, which leaves those that pass the
// same, and in what a row shows or in the ON of a left join, which can tell them apart.
func (d *rowOrderDraw) redrawn() string {
	both := " from (select k, h from cards union all select k, h from marks) as x"
	condition := d.pick("length(randomblob(x.k)) > 2", "x.h >= length(randomblob(1))", "instr(hex(randomblob(x.k)), 'A') > 0", "exists (select 1 from marks as z where z.g = x.k and z.h >= length(randomblob(1)))")
	switch d.r.IntN(5) {
	case 0:
		return d.ordered("select x.k, x.h, "+d.pick("length(randomblob(x.k)) as p", "hex(randomblob(1)) as p")+both, []string{"1, 2, 3"}, []string{"x.k, x.h"})
	case 1:
		if d.r.IntN(2) == 0 {
			if d.r.IntN(3) == 0 {
				// A draw in the list leaves both of two equal rows of x with a match, or without.
				return d.ordered("select x.k, y.n, y.v, length(randomblob(1)) as r"+both+" left join (select n, 1 as v from (select distinct u as n from cards) as z) as y on y.v = x.k and y.n is null", []string{"x.k, x.h, y.n, r"}, []string{"x.k, x.h", "x.k, r"})
			}
			// The row of y whose n is NULL looks like none.
			return d.ordered("select x.k, y.n, y.v"+both+" left join (select n, 1 as v from (select distinct u as n from cards) as z) as y on y.v = x.k and y.n is null and hex(randomblob(1)) < '80'", []string{"x.k, x.h, y.n"}, []string{"x.k, x.h"})
		}
		return d.ordered("select x.k, y.s"+both+" left join cards as y on y.k = x.k and y.h >= length(randomblob(1))", []string{"x.k, y.k", "x.k, x.h, y.k"}, []string{"x.k, x.h"})
	case 2:
		return d.ordered("select x.k, x.h * 2 as p, y.s"+both+d.pick(" ", " left ")+"join cards as y on y.k = x.k where "+condition, []string{"x.k, x.h", "x.h, x.k"}, []string{"x.k", "x.h"})
	case 3:
		return d.ordered("select x.k, x.h * 2 as p, y.s"+both+" join cards as y on y.k = x.k and "+condition, []string{"x.k, x.h", "x.h, x.k"}, []string{"x.k", "x.h"})
	}
	return d.ordered("select x.k, x.h * 2 as p"+both+" where "+condition, []string{"x.k, x.h", "x.h, x.k"}, []string{"x.k", "x.h"})
}

// drawnTies draws a select whose ORDER BY leaves the equal rows of a UNION ALL tied, which a randomblob alone tells apart: in what
// a row shows, or in the ON of a left join.
func (d *rowOrderDraw) drawnTies() string {
	both := " from (select k, h from cards union all select k, h from " + d.pick("cards", "marks") + ") as x"
	order := " order by x.k" + d.pick("", " desc") + ", x.h"
	if d.one(3) {
		return "select x.k, y.s" + both + " left join cards as y on y.k = x.k and hex(randomblob(1)) < '80'" + order
	}
	return "select x.k, x.h, hex(randomblob(" + d.pick("1", "2") + ")) as p" + both + d.pick("", " where x.h > 0") + order
}

// numberedZeros draws a select with a row_number() over the rows of a UNION ALL, of which some are equal but for the sign of a zero: with the
// real beside the number, or with what is the same for both.
func (d *rowOrderDraw) numberedZeros() string {
	both := "select h, r from cards union all select h, " + d.pick("r", "r * -1.0") + " from marks"
	number := "row_number() over (" + d.pick("order by h, r", "partition by h order by r", "order by r desc, h") + ") as n"
	shown := d.pick("r", "cast(r as real) as r", "r * 2 as r", "r + 0.0 as r", "abs(r) as r", "h > 1 as r")
	total, tied := []string{"n, h", "h, n", "r, n"}, []string{"h", "r"}
	switch d.r.IntN(4) {
	case 0:
		return d.over("select h, r, n", "select h, "+shown+", "+number+" from ("+both+") as z", total, tied)
	case 1:
		return d.ordered("select x.r, y.k, row_number() over (order by x.h, x.r, y.g, y.k) as n from ("+both+") as x join marks as y on y.g = x.h", []string{"n"}, []string{"y.k"})
	}
	return d.over("select h, "+shown+", "+number, both, total, tied)
}

// zeroTies draws a select whose rows tie in one term that is all they show, a zero in most: that of a group, of a subquery for each row, or
// of a body, with what is computed from it.
func (d *rowOrderDraw) zeroTies() string {
	shown := d.pick("z", "z", "z * 2.0 as w", "z + 0.0 as w")
	switch d.r.IntN(4) {
	case 0:
		return d.ordered("select "+d.pick("min", "max")+"(r) as z from cards"+d.pick("", " where h = 1")+" group by k", []string{"z"}, nil)
	case 1:
		return d.ordered("select "+shown+" from (select "+d.pick("min", "max")+"(r) as z from cards group by k order by z limit "+d.pick("1", "2", "4")+") as x", []string{"z"}, nil)
	case 2:
		return d.ordered("select (select "+d.pick("min", "max")+"(y.r) from marks as y where y.g = x.k) as z from cards as x", []string{"z"}, nil)
	}
	return d.ordered("select "+shown+" from (select r as z from cards) as x", []string{"z"}, nil)
}

// over draws the select with the list over the body, in a common table expression or in FROM.
func (d *rowOrderDraw) over(list, body string, total, tied []string) string {
	if d.one(2) {
		return d.ordered("with x as ("+body+") "+list+" from x", total, tied)
	}
	return d.ordered(list+" from ("+body+") as x", total, tied)
}

// RowOrderForm names the form of the select s of [Profile.RowOrders], or is "" for any other statement.
func RowOrderForm(s stmt.Statement) string {
	sel, ok := s.(*stmt.Select)
	if !ok {
		return ""
	}
	form := "table"
	switch {
	case sel.Random:
		form = "random order"
	case sel.Compound:
		form = "compound"
	case sel.Distinct:
		form = "DISTINCT"
	case sel.GroupBy != nil:
		form = "groups"
	case sel.Body != nil:
		form = "body"
	case sel.Joins != nil:
		form = "join"
	}
	if sel.Limited() {
		form += " with LIMIT"
	}
	return form
}
