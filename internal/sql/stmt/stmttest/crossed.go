package stmttest

import (
	"fmt"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// crossedSequence draws the calls of [Profile.Crossed]: statements of every form, whose conditions and lists cross
// the operators that fail with what stands before and behind them, on tables with columns of every type. No model of
// this package holds them: a check judges each by its text alone.
type crossedSequence struct {
	setup []string
	// queue holds the calls that come next.
	queue []Call
	// long is the length of a text of which two are longer than [LengthLimit].
	long int
}

// newCrossedSequence draws the rows of the tables, those of zeros from the stream joins. goods has a column of each type,
// whose integers are often 0 and whose nullable columns are often NULL. parts is smaller and shares its names. zeros has
// reals that are often 0.0, with a [signColumn].
func newCrossedSequence(r, joins Rand) *crossedSequence {
	pick := func(options ...string) string { return options[r.IntN(len(options))] }
	s := &crossedSequence{long: LengthLimit * 6 / 10, setup: []string{
		"create table if not exists goods (k int primary key, g int, h int not null, r real, s text, b blob) strict, without rowid",
		"create table if not exists parts (k int primary key, g int, h int not null, r real, s text) strict, without rowid",
	}}
	if r.IntN(2) == 0 {
		s.setup = append(s.setup, "create index if not exists goods_g on goods ("+pick("g", "g desc", "g, h", "s", "h desc, s")+")")
	}
	if r.IntN(2) == 0 {
		s.setup = append(s.setup, "create index if not exists parts_g on parts ("+pick("g", "s", "h, g")+")")
	}
	small := func() string { return pick("0", "1", "1", "2", "3", "null") }
	for k := range 4 + r.IntN(4) {
		text := pick("'a'", "'b'", "'A'", "''", "null")
		if r.IntN(8) == 0 {
			text = "'" + strings.Repeat("l", s.long) + "'"
		}
		s.setup = append(s.setup, fmt.Sprintf("insert into goods values (%v, %v, %v, %v, %v, %v) on conflict (k) do nothing", k+1, small(), pick("0", "1", "2", "3"),
			pick("0.0", "0.5", "1.0", "-1.5", "1e308", "null"), text, pick("x''", "x'00'", "x'61'", "null")))
	}
	for k := range 2 + r.IntN(4) {
		s.setup = append(s.setup, fmt.Sprintf("insert into parts values (%v, %v, %v, %v, %v) on conflict (k) do nothing", k+1, small(), pick("0", "1", "2"),
			pick("0.0", "0.5", "1.0", "null"), pick("'a'", "'b'", "null")))
	}
	d := &crossedDraw{r: joins}
	zeros := "insert into zeros values (1, 1, 0.0, 1), (2, 1, 0.0, -1)"
	for k := range 1 + joins.IntN(3) {
		a := d.pick("1", "1", "1", "2")
		z, sign := storedSign(d.pick("0.0", "-0.0", "0.0", "-0.0", "-0.0", "1.0", "null"))
		zeros += fmt.Sprintf(", (%v, %v, %v, %v)", k+3, a, z, sign)
	}
	s.setup = append(s.setup, "create table if not exists zeros (k int primary key, a int not null, z real, sg int not null) strict, without rowid", zeros+" on conflict (k) do nothing")
	for _, src := range s.setup {
		s.queue = append(s.queue, Call{Src: src, Supported: true})
	}
	return s
}

// next call: one from the queue, a table that comes again, a write of a row, or a crossed statement. Four in ten of the
// others are a statement of the stream joins in its place, so that the calls of r are the same with and without them.
func (s *crossedSequence) next(r, joins Rand) Call {
	if len(s.queue) > 0 {
		c := s.queue[0]
		s.queue = s.queue[1:]
		return c
	}
	d := &crossedDraw{r: r, s: s}
	switch n := r.IntN(24); {
	case n == 0:
		s.queue = append(s.queue, Call{Src: "delete from goods where k > 3", Supported: true})
		for _, src := range s.setup {
			s.queue = append(s.queue, Call{Src: src, Supported: true})
		}
		return s.next(r, joins)
	case joins.IntN(10) < 4:
		d.r = joins
		switch joins.IntN(14) {
		case 0, 1:
			return d.bodies()
		case 2, 3:
			return signedCall(joins, d.unions(), zerosTable)
		case 4, 5:
			return d.firsts(joins.IntN(15))
		case 11:
			return d.firsts([]int{1, 6}[joins.IntN(2)])
		case 12, 13:
			return d.twoCalls(d.pick(joinedBodies...))
		case 6:
			return d.records()
		case 7:
			return signedCall(joins, d.signs(), zerosTable)
		}
		return signedCall(joins, d.groups(), zerosTable)
	case n < 3:
		return Call{Src: fmt.Sprintf("update goods set g = %v where k = %v", d.pick("0", "1", "2", "null"), r.IntN(8)), Supported: true}
	case n < 8:
		return d.write()
	}
	return d.query()
}

// zerosTable is the table of [signedReads].
var zerosTable = map[string]string{"zeros": "z"}

// crossedDraw draws one statement.
type crossedDraw struct {
	r    Rand
	s    *crossedSequence
	args []any
}

func (d *crossedDraw) pick(options ...string) string { return options[d.r.IntN(len(options))] }

// arg takes v as the next argument, and gives its place in the text.
func (d *crossedDraw) arg(v any) string {
	d.args = append(d.args, v)
	return "?"
}

// call of the text src with the arguments drawn. The rules may refuse it.
func (d *crossedDraw) call(src string, query bool) Call {
	return Call{Src: src, Args: d.args, Query: query}
}

// text of the length that makes two of them too long, or a short one.
func (d *crossedDraw) text() string {
	if d.r.IntN(4) == 0 {
		return d.pick("", "a", "B")
	}
	return strings.Repeat("x", d.s.long)
}

// failing is a comparison that fails for some values, of the table t, or for all of them.
func (d *crossedDraw) failing(t string) string {
	switch d.r.IntN(15) {
	case 0, 1:
		return t + ".h / " + t + ".g " + d.pick("= 1", "> 0", "is null")
	case 2:
		return t + ".k + " + d.arg(int64(9223372036854775807-d.r.IntN(4))) + " > 0"
	case 3:
		return "1 / " + d.arg(int64(d.r.IntN(2))) + " = " + d.pick("1", t+".h")
	case 4:
		return t + ".r / " + t + ".g " + d.pick("> 0.25", "is not null")
	case 5:
		return t + ".r * 1e10 > 1.0"
	case 6, 7:
		return t + ".s || " + d.arg(d.text()) + " || " + t + ".s <> 'x'"
	case 8:
		return t + ".s || (" + d.arg(d.text()) + " || " + d.arg(d.text()) + ") " + d.pick("= 'x'", "<> 'x'", "is not null")
	case 9:
		return "lower(" + d.arg(d.text()) + " || " + d.arg(d.text()) + ") " + d.pick("<> 'x'", "<> "+t+".s")
	case 10:
		return t + ".s like " + d.arg(d.pick("%", "a", "_")) + " escape " + d.arg(d.pick("!", "!", "ab", ""))
	case 11:
		return t + ".g in (" + d.pick("6 / "+t+".h, 1", "1, 6 / "+t+".h", t+".g, 6 / "+t+".h") + ")"
	case 12:
		return "abs(" + t + ".k - " + d.arg(int64(9223372036854775807)) + ") > 1"
	case 13:
		return "case when " + t + ".g > 1 then 6 / (" + t + ".g - 2) else " + t + ".h end > 0"
	}
	return "coalesce(" + t + ".g, 6 / " + t + ".h) > 0"
}

// plain is a comparison that never fails: one that is true for most rows, some, or none.
func (d *crossedDraw) plain(t string) string {
	switch d.r.IntN(11) {
	case 0:
		return t + ".k = 99"
	case 1:
		return t + ".k < " + d.arg(int64(1+d.r.IntN(5)))
	case 2:
		return t + ".g is " + d.pick("null", "not null")
	case 3:
		return t + ".g <> 0"
	case 4:
		return t + ".h = " + d.arg(int64(d.r.IntN(3)))
	case 5:
		return t + ".s >= " + d.arg(d.pick("a", "b", ""))
	case 6:
		return t + ".r < 1.0"
	case 7:
		return d.arg(int64(d.r.IntN(2))) + " = " + d.arg(int64(1))
	case 8:
		return t + ".k in (1, 2, " + d.arg(int64(d.r.IntN(6))) + ")"
	case 9:
		return t + ".g > " + t + ".h"
	}
	return t + ".k >= 1"
}

// mistyped is a comparison that the rule of exact types refuses.
func (d *crossedDraw) mistyped(t string) string {
	return d.pick(t+".s = 1", t+".k = "+t+".r", t+".k = 'a'", t+".r > 1", t+".s || 'a' = "+t+".h", t+".h + "+t+".s = 1", "lower("+t+".h) = 'a'", t+".g in ('a', 1)")
}

// subquery is a condition with a subquery on parts, which names the table t of the row around it or not.
func (d *crossedDraw) subquery(t string) string {
	inside := d.pick("q.k = "+t+".k", "q.g = "+t+".g", "q.k > 0")
	if d.r.IntN(2) == 0 {
		inside += " and " + d.condition("q", 0)
	}
	switch d.r.IntN(4) {
	case 0:
		return d.pick("", "not ") + "exists (select 1 from parts as q where " + inside + ")"
	case 1:
		return t + ".k " + d.pick("in", "not in") + " (select q.k from parts as q where " + inside + ")"
	case 2:
		return t + ".h " + d.pick(">=", "=") + " (select count(*) from parts as q where " + inside + ")"
	}
	return t + ".h <= (select max(q.h) from parts as q where " + inside + ")"
}

// condition of the table t, in which conditions stand within one another to the depth. Its arguments come in the order
// of the text.
func (d *crossedDraw) condition(t string, depth int) string {
	switch n := d.r.IntN(20); {
	case depth > 0 && n < 5:
		return "(" + d.condition(t, depth-1) + " or " + d.condition(t, depth-1) + ")"
	case depth > 0 && n < 9:
		return "(" + d.condition(t, depth-1) + " and " + d.condition(t, depth-1) + ")"
	case depth > 0 && n < 11:
		return d.subquery(t)
	case n < 15:
		return d.failing(t)
	}
	return d.plain(t)
}

// where joins one to three conditions of the tables, and one in fourteen has one that the types refuse.
func (d *crossedDraw) where(tables ...string) string {
	var all []string
	for range 1 + d.r.IntN(3) {
		all = append(all, d.condition(tables[d.r.IntN(len(tables))], 2))
	}
	if d.r.IntN(14) == 0 {
		all = append(all, d.mistyped(tables[0]))
	}
	return strings.Join(all, " and ")
}

// query of one of the forms.
func (d *crossedDraw) query() Call {
	order := func(terms string) string {
		switch d.r.IntN(4) {
		case 0:
			return " order by " + terms
		case 1:
			return " order by " + terms + " limit " + fmt.Sprint(d.r.IntN(4))
		}
		return ""
	}
	switch d.r.IntN(9) {
	case 0:
		return d.call("select t.k, t.r, t.b from goods as t where "+d.where("t")+order("t.k"), true)
	case 1:
		return d.call("select t.k, "+d.pick("t.h / t.g", "t.r * 2.0", "t.s || t.s", "t.k + 1")+" as x from goods as t where "+d.where("t")+order("t.k"), true)
	case 2:
		on := "p.k = t." + d.pick("k", "g", "h")
		if d.r.IntN(3) == 0 {
			on += " and " + d.condition("p", 1)
		}
		return d.call("select t.k, p.k, p.r from goods as t "+d.pick("", "left ")+"join parts as p on "+on+" where "+d.where("t", "p")+order("t.k, p.k"), true)
	case 3:
		body := "select k, g, h, r, s from goods as t"
		if d.r.IntN(2) == 0 {
			body += " where " + d.where("t")
		}
		if d.r.IntN(2) == 0 {
			body += " order by k limit " + fmt.Sprint(1+d.r.IntN(4))
		}
		return d.call("select x.k, x.r from ("+body+") as x where "+d.where("x")+order("x.k"), true)
	case 4:
		return d.call("select distinct t.g, t.r from goods as t where "+d.where("t"), true)
	case 5:
		return d.call("select t.k, "+d.pick("row_number() over (order by t.k)", "count(*) over ()", "row_number() over (partition by t.g order by t.k)")+" as n, t.r from goods as t where "+d.where("t"), true)
	case 6:
		having := ""
		list := d.pick("count(*)", "max(t.r)", "sum(t.h)", "min(t.s)", "sum(6 / t.h)")
		where := d.where("t")
		if d.r.IntN(3) == 0 {
			having = " having count(*) > " + d.arg(int64(d.r.IntN(2)))
		}
		return d.call("select t.g, "+list+" as x from goods as t where "+where+" group by t.g"+having, true)
	case 7:
		return d.call("select count(*), "+d.pick("max(t.r)", "sum(t.h)", "sum(t.k + 9223372036854775800)", "min(t.b)")+" from goods as t where "+d.where("t"), true)
	}
	return d.call("select t.k from goods as t where "+d.subquery("t")+" and "+d.where("t")+order("t.k"), true)
}

// bodies joins two bodies, or a body and a table, beside a window function, which computes the columns of the bodies that
// the list names for every row, also where the expression around one does not read it.
func (d *crossedDraw) bodies() Call {
	// The parameters come in the order of the text.
	number := func() string {
		return d.pick("6 / h", "6 / h", "6 / g", "h + 1", "k * 2", "abs(k - 9223372036854775807 - 3)")
	}
	first, second := "goods", "parts"
	if d.r.IntN(2) == 0 {
		first, second = second, first
	}
	body := func(table, name string) string {
		return "(select k, g, h, r, s, " + number() + " as a, " + d.pick(number(), number(), "s || '"+strings.Repeat("z", d.s.long)+"'") + " as b from " + table + d.pick("", "", " where k > 1", " where h <> 0") + ") as " + name
	}
	x, y := body(first, "x"), body(second, "y")
	switch d.r.IntN(4) {
	case 0:
		x = first + " as x"
	case 1:
		y = second + " as y"
	}
	of := func(name, item string) string {
		if !strings.HasPrefix(item, "(") {
			return name + ".h"
		}
		return name + d.pick(".a", ".a", ".b")
	}
	a, b := of("x", x), of("y", y)
	list := d.pick("coalesce(x.k, "+a+")", "coalesce(x.k, "+b+")", "coalesce(y.k, "+b+", "+a+")", "coalesce(x.k, "+a+", "+b+")", a+", "+b, b, "x.g")
	window := d.pick("count(*) over ()", "count(*) over ()", "row_number() over (order by x.k, y.k)", "row_number() over (partition by coalesce(x.k, "+strings.Replace(a, ".b", ".a", 1)+") order by x.k, y.k), count(*) over ()")
	src := "select x.k, " + list + ", " + window + " from " + x + d.pick(" join ", " join ", " left join ") + y + " on y.k = x." + d.pick("k", "k", "g", "h")
	if d.r.IntN(4) == 0 {
		// Without a subquery, for which s4ql can run a body alone and compute columns that nothing names.
		src += " where " + d.condition("x", 0)
	}
	return d.call(src+d.pick("", " order by x.k, y.k", " order by x.k, y.k limit 2"), true)
}

// records draws a select that groups by two names of one value, the text of which can be so long that SQLite's record of
// a row has no room for it twice, or one whose condition fails for a later row or
// for every one.
func (d *crossedDraw) records() Call {
	if d.r.IntN(5) < 2 {
		end := d.pick("", " order by 1")
		large := int64(9223372036854775807 - d.r.IntN(4))
		switch d.r.IntN(3) {
		case 0:
			return d.call("select distinct "+d.pick("t.g, t.h", "t.r", "t.k + 1")+" from goods as t where t.k + "+d.arg(large)+" > 0"+end, true)
		case 1:
			return d.call("select x.k from (select k, k + "+d.arg(large)+" as a from goods) as x where x.a > 0"+end, true)
		}
		return d.call("select t.k, t.g from goods as t where t.s like "+d.arg("%")+" escape "+d.arg(d.pick("ab", "ab", ""))+end, true)
	}
	body := "(select k, g, h, s, " + d.pick("s as c", "s as c", "g as c") + ", s as d from goods" + d.pick("", "", "", " where k > 1", " where h <> 0") + ")"
	if d.r.IntN(4) == 0 {
		body = "(select k, g, s, c, c as d from " + body + ")"
	}
	return d.call("select "+d.pick("count(*)", "count(*), max(k)", "s, count(g)", "min(k), sum(g)")+" from "+body+" group by "+d.pick("s, d", "s, d", "d, s", "s, c, d", "s, g, d", "g, d, s"), true)
}

// groups groups the rows of a body, or of a join of two, beside calls of min and max, of which one decides on the row
// that a window function computes the columns of a body from.
func (d *crossedDraw) groups() Call {
	if d.r.IntN(5) < 2 {
		// SQLite takes the two calls of a subquery for two, and of one value under two names for one.
		calls := d.pick("min(s), max(k), min(s)", "min(s), max(k), min(s)", "min(s), max(k), max(s)", "max(p), min(k), max(q)", "max(a), min(k)", "min(z), max(k)")
		body := "(select k, a, k + 1 as p, k + 1 as q, (select max(k) from parts) as s, z - " + d.pick("0", "0", "0", "1", "1", "2", "0.0", "1.0") + " as z from zeros" + d.pick("", "", " where k > 1") + ") as b"
		switch d.r.IntN(11) {
		case 0:
		case 1, 2, 3:
			return d.call("select distinct z from "+body, true)
		case 4, 5:
			// The groups that the ORDER BY does not tell apart, and those of an average of integers.
			return d.call("select z from "+body+" group by "+d.pick("z, k", "k, z", "k, z, a")+" order by z"+d.pick("", " desc"), true)
		case 6:
			return d.call("select "+d.pick("avg", "total")+"(k - "+d.pick("0", "2", "3")+") * "+d.pick("0", "0.0", "-1")+" as z from zeros group by k order by z"+d.pick("", " limit 1", " limit 2"), true)
		default:
			// SQLite sorts the rows of an arm of a UNION, and computes the term of the group again for that.
			return d.call("select z, "+d.pick("max(k)", "min(k)")+" from "+body+" group by z union select 7.0, 1", true)
		}
		return d.call("select z, "+calls+", z from "+body+" group by z"+d.pick("", "", " order by z"), true)
	}
	return d.twoCalls(d.pick(append([]string{"(select k, h as a, h as b from parts) as y", "(select k, h + 1 as a, h + 1 as b from goods) as y"}, joinedBodies...)...))
}

// joinedBodies join tables and have one value under two names, for the right of a left join. SQLite keeps such a body apart there,
// and has two columns for the two names.
var joinedBodies = []string{
	"(select z.k, z.h as a, z.h as b from parts as z join goods as w on w.k = z.k) as y", "(select z.k, z.k as a, z.k as b from goods as z join goods as w on w.k = z.k) as y",
	"(select z.k, z.k as a, z.k as b from goods as z join goods as w on w.k = z.k) as y", "(select z.k, z.k + 1 as a, z.k + 1 as b from goods as z join parts as w on w.k = z.k) as y",
}

// twoCalls draws groups over a join with the body y, with a call of min or max of each of the two names of its value, beside another
// call or none.
func (d *crossedDraw) twoCalls(y string) Call {
	of := d.pick("min", "min", "min", "max")
	calls := []string{of + "(y.a)", of + "(y.b)"}
	if other := d.pick("", "min(x.k)", "max(x.k)", "max(x.k)", "max(x.k)", "max(x.k)"); other != "" {
		at := []int{0, 1, 1, 1, 1, 2}[d.r.IntN(6)]
		calls = append(calls[:at:at], append([]string{other}, calls[at:]...)...)
	}
	return d.call("select coalesce(x.g, x.bad) as c, "+strings.Join(calls, ", ")+", count(*) over () from (select k, "+d.pick("g", "k / 9 as g", "k / 9 as g")+", "+d.pick("abs(k - 9223372036854775807 - 2)", "abs(k - 9223372036854775807 - 2)", "abs(k - 9223372036854775807 - 2)", "abs(h - 9223372036854775807 - 1)")+" as bad from goods) as x"+
		d.pick(" left join ", " left join ", " left join ", " left join ", " join ")+y+" on y.k = x.k group by c", true)
}

// signs shows a zero of the rows of a body that has both, in a DISTINCT or as the first of those that tie under a LIMIT: as the table
// holds it, or after an operator that keeps its sign, or that leaves 0.0 alone.
func (d *crossedDraw) signs() Call {
	body := "(select k, a, " + d.pick("z - 0", "z - 0", "z - 0.0", "z * 1.0", "z + 0.0", "z") + " as z from zeros" + d.pick("", "", " where k > 1", " where a = 1") + ") as b"
	if d.r.IntN(2) == 0 {
		return d.call("select distinct z from "+body+d.pick("", " where z < 0.5")+" order by z"+d.pick("", " desc"), true)
	}
	return d.call("select z from "+body+" order by z"+d.pick("", " desc")+" limit "+d.pick("1", "1", "2", "3"), true)
}

// firsts groups the rows of a body by a term that a window function computes again from the row that stands for the group, whose abs can
// overflow. Without a min or a max that is the first row, so the order in which the body gives its rows shows. The table zeros has no
// index, so SQLite reads it in one order.
func (d *crossedDraw) firsts(form int) Call {
	bad, from := "abs(k - 9223372036854775807 - 2)", "(select k, a, sg from zeros"+d.pick("", "", " where k > 1")
	switch form {
	case 0:
	case 1, 2, 3:
		// The key would tell the rows apart.
		bad, from = "abs(sg - 9223372036854775807)", "(select distinct "+d.pick("sg, a", "sg, a, z", "z, sg, a")+" from zeros"
	case 4, 5:
		from = "(select k, a, sg, row_number() over (order by " + d.pick("k desc", "k desc", "sg, k desc") + ") as n from zeros"
	case 6, 7:
		from += " order by " + d.pick("k desc", "k desc", "sg desc, k desc") + " limit 9"
	case 8:
		from = "(select max(k) as k, max(a) as a, sg from (select k, a, sg from zeros order by sg desc, k limit 9) as j group by sg"
	case 9, 10:
		// SQLite merges the arms after the last UNION with those before, by every column.
		from = "(select k, a, sg from zeros where k > 2 union select k, a, sg from zeros where k = 2 union all select k, a, sg from zeros where k " + d.pick("= 1", "< 3")
	default:
		from = "zeros as p join (select k, a, sg from zeros where k > 2 union all select k, a, sg from zeros where k <= 2) as i on i.k = p.k"
		return d.call("select coalesce(x.g, x.bad) as c, count(*) over () from (select "+d.pick("i.a as g", "i.k / 9 as g")+", abs(i.k - 9223372036854775807 - 2) as bad from "+from+") as x group by c", true)
	}
	return d.call("select coalesce(x.g, x.bad) as c, count(*) over () from (select "+d.pick("a as g", "a / 9 as g", "a / 9 as g")+", "+bad+" as bad from "+from+") as i) as x group by c", true)
}

// unions joins the rows of a UNION ALL, whose equal rows differ in the sign of a zero, to those of a table or of another one,
// and has them show in an order that ties them, or show the first of those that are equal.
func (d *crossedDraw) unions() Call {
	if d.r.IntN(4) == 0 {
		return d.armsLate()
	}
	// No value of the first two kinds is -0.0.
	kind := d.r.IntN(8)
	arm := func() string {
		z := d.pick("z", "z", "z * 1.0 as z")
		switch kind {
		case 0:
			z = d.pick("z + 0.0 as z", "z + 1.0 as z")
		case 1:
			z = d.pick("a as z", "k as z")
		}
		return "select " + d.pick("a", "a", "a", "1 as a", "1 as a", "k as a") + ", " + z + " from zeros" + d.pick("", "", "", "", "", " where k = 1", " where k > 1", " where a = 1")
	}
	body := func() string { return "(" + arm() + " union all " + arm() + ")" }
	p, x, keys, at := body(), body(), "p.a, p.z, x.a, x.z", "x.a"
	with := ""
	switch d.r.IntN(6) {
	case 0, 1:
		p, keys = "zeros", "p.k, x.a, x.z"
	case 2:
		// A table to the right of a join needs a lookup.
		x, keys, at = "zeros", "p.a, p.z, x.k", "x.k"
	case 3:
		with, p, x = "with u as "+p+" ", "u", "u"
	}
	from := " from " + p + " as p" + d.pick(" cross join ", " cross join ", " join ", " left join ") + x + " as x on " + at + " = p.a"
	limit := " limit " + d.pick("1", "2", "3", "5")
	if d.r.IntN(5) == 0 {
		// A compound and a body around it leave out the columns of the first item that tell the rows of the second apart.
		whole := with + "select x.z" + from + " union all select " + map[bool]string{true: "1", false: "1.0"}[kind == 1 && x != "zeros"]
		return d.call(d.pick(whole+" order by 1"+limit, "select b.z, row_number() over (order by b.z) as n from ("+whole+") as b order by n"+limit, "select b.z from ("+whole+") as b order by b.z"+limit), true)
	}
	of := " from (select p.a, p.z, x.a as b, x.z as y, count(*) over () as n" + from + ") as q"
	switch d.r.IntN(10) {
	case 0, 1, 2, 3, 4:
		return d.call(with+"select p.z, x.z, row_number() over (order by "+keys+") as n"+from+" order by n"+d.pick("", "", limit), true)
	case 5:
		return d.call(with+"select p.z, x.z"+from+" order by "+keys+limit, true)
	case 6:
		return d.call(with+"select distinct "+d.pick("z", "y", "b, y")+of, true)
	case 7:
		return d.call(with+"select a, y, count(*)"+of+" group by a, y", true)
	case 8:
		return d.call(with+"select "+d.pick("min(z)", "max(y)", "sum(b), min(y)", "sum(z"+callOrder(d.pick, "z", "", "y", "b")+")", "min(a * 0.0)", "max(z + 0.0)", "count(distinct y)")+of, true)
	}
	z := "z"
	if kind == 1 && x != "zeros" {
		// Every arm of a UNION has integers in the column then.
		z = "a"
	}
	return d.call(with+"select p.a, x.z"+from+" union select k, "+z+" from zeros", true)
}

// armsLate shows one of the zeros of a UNION ALL that is joined in a body, where the first row before it finds its row in the second arm alone,
// so that the zero of the first arm comes first for SQLite, which runs the join once for each arm, and not for one loop within the other.
func (d *crossedDraw) armsLate() Call {
	n := d.pick("1", "1", "2")
	arms := "(select k as a, " + d.pick("z", "z * 1.0 as z") + " from zeros where k > " + n + " union all select k as a, " + d.pick("z", "z", "z + 0.0 as z") + " from zeros where k <= " + n + ")"
	of := " from (select p.a, x.z, count(*) over () as n from (select k as a from zeros) as p " + d.pick("join ", "cross join ") + arms + " as x on x.a = p.a) as q"
	return d.call(d.pick("select distinct z"+of+" order by 1", "select z, count(*)"+of+" group by z order by z", "select min(z)"+of, "select max(z)"+of+" where z < 0.5"), true)
}

// write is an update or a delete.
func (d *crossedDraw) write() Call {
	if d.r.IntN(3) == 0 {
		return d.call("delete from goods where k > 2 and "+d.where("goods"), false)
	}
	set := d.pick("h = h + 1", "g = h", "r = r * 2.0", "h = 6 / h", "s = s || 'a'", "b = x'01'", "k = k + 100")
	if d.r.IntN(3) == 0 {
		if d.r.IntN(2) == 0 {
			// The rows with the keys 1 and 2, where they are there, change before the one that fails, which leaves no long text behind.
			long := strings.Repeat("y", d.s.long)
			return d.call("update goods set s = case when k > 2 then coalesce(s, 'a') || "+d.arg(long)+" || "+d.arg(long)+" else s end, h = h + 1", false)
		}
		// The rows without a long text change before the one that fails.
		set = "s = s || " + d.arg(strings.Repeat("y", d.s.long)) + ", h = h + 1"
		if d.r.IntN(2) == 0 {
			return d.call("update goods set "+set, false)
		}
	}
	return d.call("update goods set "+set+" where "+d.where("goods"), false)
}

// joinsUnions reports whether the select s, or a body or an arm in it, joins the rows of a UNION ALL.
func joinsUnions(s *stmt.Select) bool {
	for _, b := range s.Bodies() {
		if b == nil {
			continue
		}
		if s.Joins != nil && b.Select.Compound || joinsUnions(b.Select) || slices.ContainsFunc(b.Arms, func(a stmt.Arm) bool { return joinsUnions(a.Select) }) {
			return true
		}
	}
	return false
}

// CrossedForm names the form of the statement s, a select, an update, or a delete, as [Profile.Crosses] draws them, or
// "" for another statement.
func CrossedForm(s stmt.Statement) string {
	switch s := s.(type) {
	case *stmt.Select:
		switch {
		case joinsUnions(s):
			return "join of a union all"
		case s.Joins != nil && slices.ContainsFunc(s.Bodies(), func(b *stmt.Body) bool { return b != nil }):
			return "join of bodies"
		case s.Body != nil:
			return "body"
		case s.Joins != nil && s.Joins[0].Left:
			return "left join"
		case s.Joins != nil:
			return "join"
		case s.Distinct:
			return "distinct"
		case HasWindow(s):
			return "window"
		case s.GroupBy != nil:
			return "groups"
		case s.HasAggregate():
			return "aggregate"
		case s.Subqueries != nil:
			return "subquery"
		}
		return "select"
	case *stmt.Update:
		return "update"
	case *stmt.Delete:
		return "delete"
	}
	return ""
}
