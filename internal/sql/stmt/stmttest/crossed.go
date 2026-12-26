package stmttest

import (
	"fmt"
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

// newCrossedSequence draws the rows of the tables. goods has a column of each type, whose integers are often 0 and
// whose nullable columns are often NULL, and parts, which is smaller, shares its names.
func newCrossedSequence(r Rand) *crossedSequence {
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
	for _, src := range s.setup {
		s.queue = append(s.queue, Call{Src: src, Supported: true})
	}
	return s
}

// next call: one from the queue, a table that comes again, a write of a row, or a crossed statement.
func (s *crossedSequence) next(r Rand) Call {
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
		return s.next(r)
	case n < 3:
		return Call{Src: fmt.Sprintf("update goods set g = %v where k = %v", d.pick("0", "1", "2", "null"), r.IntN(8)), Supported: true}
	case n < 8:
		return d.write()
	}
	return d.query()
}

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

// write is an update or a delete.
func (d *crossedDraw) write() Call {
	if d.r.IntN(3) == 0 {
		return d.call("delete from goods where k > 2 and "+d.where("goods"), false)
	}
	set := d.pick("h = h + 1", "g = h", "r = r * 2.0", "h = 6 / h", "s = s || 'a'", "b = x'01'", "k = k + 100")
	if d.r.IntN(3) == 0 {
		// The rows without a long text change before the one that fails.
		set = "s = s || " + d.arg(strings.Repeat("y", d.s.long)) + ", h = h + 1"
		if d.r.IntN(2) == 0 {
			return d.call("update goods set "+set, false)
		}
	}
	return d.call("update goods set "+set+" where "+d.where("goods"), false)
}

// CrossedForm names the form of the statement s, a select, an update, or a delete, as [Profile.Crosses] draws them, or
// "" for another statement.
func CrossedForm(s stmt.Statement) string {
	switch s := s.(type) {
	case *stmt.Select:
		switch {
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
