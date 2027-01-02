package stmttest

import (
	"fmt"
	"strings"
)

// forwardSequence draws the calls of [Profile.Forward]: statements whose answer depends on the order of the rows
// that they read, of the tables ledger and rates, writes to the two, and their setup again now and then. The reals
// of a sequence add up to another sum in another order, by the last bits, by all of it, or by an infinity on
// the way, and so do its integers, by an overflow. The product of h and -0.0 is 0.0 for some rows and -0.0
// for others, and a division by h less a constant fails on some.
type forwardSequence struct {
	setup []string
	// indexes are the names of the indexes of the setup.
	indexes []string
	reals   []string
	// queue holds the setup.
	queue []Call
}

// newForwardSequence draws the rows and the indexes of the tables.
func newForwardSequence(r Rand) *forwardSequence {
	pick := func(options ...string) string { return options[r.IntN(len(options))] }
	s := &forwardSequence{setup: []string{
		"create table if not exists ledger (k int primary key, g int, r real, i int, h int not null) strict, without rowid",
		"create table if not exists rates (k int primary key, g int, r real, i int, h int not null) strict, without rowid",
	}}
	index := func(name, table, columns string) {
		s.setup = append(s.setup, fmt.Sprintf("create index if not exists %v on %v (%v)", name, table, columns))
		s.indexes = append(s.indexes, name)
	}
	index("ledger_g", "ledger", pick("g", "g, k desc", "g desc, h"))
	if r.IntN(2) == 0 {
		index("ledger_h", "ledger", pick("h", "h desc, g"))
	}
	index("rates_g", "rates", pick("g", "g desc", "g, k desc"))
	s.reals = [][]string{
		// The correction of the sum holds the small ones beside the large, and loses bits of them by the order.
		{"-1e100", "-2e10", "1.0", "0.3", "0.1", "1e100"},
		{"0.1", "0.2", "0.3", "0.7", "1e16", "-1e16"},
		{"19.99", "0.01", "-7.1", "1e15", "2.675", "1e-3"},
		// The first two overflow, unless the third comes between them.
		{"1e308", "1e308", "-1e308", "-1e308", "0.5"},
	}[r.IntN(8)%4]
	for k := range 5 + r.IntN(4) {
		s.setup = append(s.setup, s.row(r, "ledger", k+1))
	}
	for k := range 3 + r.IntN(4) {
		s.setup = append(s.setup, s.row(r, "rates", k))
	}
	for _, src := range s.setup {
		s.queue = append(s.queue, Call{Src: src, Supported: true})
	}
	return s
}

// row draws the insert of the row k of the table.
func (s *forwardSequence) row(r Rand, table string, k int) string {
	pick := func(options ...string) string { return options[r.IntN(len(options))] }
	return fmt.Sprintf("insert into %v values (%v, %v, %v, %v, %v) on conflict (k) do nothing", table, k, pick("1", "1", "1", "2", "null"), s.real(r), s.integer(r), pick("0", "1", "1", "2", "3", "-1"))
}

func (s *forwardSequence) real(r Rand) string {
	if r.IntN(12) == 0 {
		return "null"
	}
	return s.reals[r.IntN(len(s.reals))]
}

// integer draws one of a few of which some sums overflow in one order alone.
func (s *forwardSequence) integer(r Rand) string {
	return []string{"9223372036854775807", "-1", "-1", "1", "1", "0", "2", "null", "-9223372036854775807", "3"}[r.IntN(10)]
}

// next call: one of the queue, a select, a write, or the setup.
func (s *forwardSequence) next(r Rand) Call {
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
	case 1, 2, 3:
		return s.write(r)
	}
	d := &forwardDraw{r: r}
	return Call{Src: d.statement(), Query: true, Supported: true}
}

func (s *forwardSequence) write(r Rand) Call {
	table, k := []string{"ledger", "ledger", "rates"}[r.IntN(3)], r.IntN(10)
	c := Call{Supported: true}
	switch r.IntN(4) {
	case 0, 1:
		c.Src = s.row(r, table, k)
	case 2:
		c.Src = fmt.Sprintf("update %v set r = %v, i = %v where k = %v", table, s.real(r), s.integer(r), k)
	default:
		c.Src = fmt.Sprintf("delete from %v where k = %v", table, k)
	}
	return c
}

// forwardDraw is a select as it is drawn.
type forwardDraw struct {
	r     Rand
	names int
	// integers is whether the sums of the select that is drawn are of integers.
	integers bool
}

func (d *forwardDraw) pick(options ...string) string { return options[d.r.IntN(len(options))] }

func (d *forwardDraw) one(n int) bool { return d.r.IntN(n) == 0 }

func (d *forwardDraw) name() string {
	d.names++
	return fmt.Sprint("q", d.names)
}

// statement draws a select of each form that reads forward, and a few that do not.
func (d *forwardDraw) statement() string {
	switch n := d.r.IntN(24); {
	case n >= 22:
		// The two zeros are one row of the union.
		return d.zeros() + " union " + d.zeros() + " order by 1" + d.pick("", " desc") + " limit 1"
	case n < 3:
		return "select " + d.calls("") + " from " + d.from(2) + d.where("")
	case n < 7:
		return d.aimed()
	case n < 10:
		return d.grouped()
	case n < 11:
		return "select distinct " + d.pick("h * -0.0 as z", "h * -0.0 as z, g") + " from " + d.from(1) + d.where("")
	case n < 12:
		return d.zeros() + " union " + d.zeros() + d.pick("", "", " order by 1", " order by z desc")
	case n < 13:
		return d.zeros() + d.pick(" union ", " union ", " union ", " union all ") + d.zeros() + " order by 1" + d.pick("", " desc") + " limit " + d.pick("1", "2", "3")
	case n < 14:
		return "select z, row_number() over (order by z" + d.pick("", " desc") + ") as n from (" + d.zeros() + d.pick(" union ", " union ", " union ", " union all ") + d.zeros() + ")" + d.pick("", " order by n", " order by z")
	case n < 16:
		return d.limited()
	case n < 18:
		return d.joined()
	case n < 20:
		return d.correlated()
	}
	return d.aimed()
}

// aimed draws a sum over a whole body of each form that orders its rows, in groups and in all, of reals, whose last
// bits the order of the rows decides, or of integers, which overflow in some orders alone, and a few statements that a
// body with drawn clauses rarely gives.
func (d *forwardDraw) aimed() string {
	list, table := forwardList(""), d.pick("ledger", "ledger", "ledger", "rates")
	distinct, plain := "select distinct "+list+" from "+table, "select "+list+" from "+d.table()
	call := d.pick("sum(r"+d.order("", "r")+")", "avg(r"+d.order("", "r")+")", "total(r"+d.order("", "r")+")", "sum(i)", "sum(i"+d.order("", "i")+")")
	switch d.r.IntN(19) {
	case 0:
		// The key or an index serves the condition around the body.
		return "select " + d.pick("sum(r"+d.order("", "r")+")", "count(*), max(r)", "g, r") + " from (select " + list + " from " + table + d.pick("", " where g = 1", " where h >= 0") + ") as q where " + d.pick("k = 1", "k = 2", "k = 3", "k = 4", "k = 5", "g = 1", "g = 2")
	case 1:
		// The count is of the rows before the LIMIT.
		return "select k, h from (select k, count(*) over () as h from (" + distinct + ") as a) as b order by k" + d.pick("", " desc") + " limit " + d.pick("1", "2")
	case 2, 3:
		return "select " + call + " from (select k, h, g, r, i, row_number() over (order by " + d.pick("h desc, k", "k desc", "r, k") + ") as n from (" + distinct + ") as a) as b"
	case 4:
		// No index of rates begins with h, for which the join of the arm is refused.
		return "select k, r from ledger union " + d.pick("", "all ") + "select a.k, b.r from ledger as a left join rates as b on b.h = a.h" + d.where("a.")
	case 5:
		// The sum of the last arm fails for some rows.
		return "select g, k from " + table + " union select g, sum(i) from ledger group by g"
	case 6:
		// Which zero shows is that of the row that comes first.
		return "select distinct h * -0.0 as z from (" + plain + " union all " + plain + ") as b"
	case 7:
		// SQLite adds the rows of a table in the order of the window, or in that of an index.
		return "select sum(r order by " + d.pick("n", "n desc", "r") + ") from (select r, row_number() over (order by " + d.pick("h desc, k", "k desc", "r, k") + ") as n from " + table + ") as b"
	case 8, 9:
		// A body is computed before the select over it, and the sum of large reals of a group is not finite.
		return "select count(*), max(r) from (select g, sum(r" + d.order("", "r") + ") as r from " + table + " group by g) as b"
	}
	body := d.pick(distinct, distinct, distinct, plain+" union "+distinct, plain+" union "+distinct, plain+" union "+plain, plain+" union "+plain, plain+" union all "+plain, plain+" union all "+distinct,
		"select k, g, sum(r"+d.pick("", " order by r")+") as r, min(i) as i, h from "+table+" group by k, g, h", "select k, g, max(r) as r, sum(i) as i, h from "+table+" group by k, g, h", "select "+list+" from ("+distinct+") as a", plain)
	if d.one(4) {
		return "select " + call + " from (" + body + ") as b"
	}
	// A group of every row holds rows whose sum their order decides more often than one of g.
	by := d.pick("g", "k * 0", "k * 0", "k * 0")
	return "select " + by + ", " + call + " from (" + body + ") as b group by " + by + d.pick("", "", " order by "+by, " order by "+by+" limit 2", " order by "+by+" desc limit 1", " order by "+by+" limit 3")
}

// zeros draws an arm of 0.0 and -0.0.
func (d *forwardDraw) zeros() string {
	return "select h * -0.0 as z from " + d.table() + d.where("")
}

func (d *forwardDraw) table() string { return d.pick("ledger", "ledger", "rates") }

// where draws a condition on the columns, each with the qualifier, or none.
func (d *forwardDraw) where(qualifier string) string {
	c := func(text string) string { return " where " + qualifier + text }
	switch d.r.IntN(8) {
	case 0:
		return c("g = 1")
	case 1:
		return c("k > " + d.pick("1", "2", "3"))
	case 2:
		return c("h <> " + d.pick("1", "3"))
	case 3:
		return c("h >= " + d.pick("0", "1"))
	}
	return ""
}

// calls draws the list of an aggregate over columns with the qualifier. Its sums are all of reals or all of integers,
// since SQLite fails for the integers of a group before it gives an infinity for its reals, and s4ql fails for the first
// in the text.
func (d *forwardDraw) calls(qualifier string) string {
	d.integers = d.one(4)
	r, i, h := qualifier+"r", qualifier+"i", qualifier+"h"
	call := func() string {
		if d.one(3) {
			// The zero that stays shows the order of the rows, which no sum does.
			return d.pick("max("+h+" * -0.0)", "max("+h+" * -0.0)", "min("+h+" * -0.0)", "min("+h+" * -0.0)", "count("+r+")", "count(distinct "+r+")")
		}
		if d.integers {
			return "sum(" + i + d.pick("", d.order(qualifier, i)) + ")"
		}
		return d.pick("sum", "sum", "sum", "avg", "avg", "total") + "(" + d.pick(r+d.order(qualifier, r), r+d.order(qualifier, r), r+d.order(qualifier, r), r+" * 1.0"+d.order(qualifier, r+" * 1.0")) + ")"
	}
	list := call()
	if d.one(3) {
		if other := call(); other != list {
			list += ", " + other
		}
	}
	return list
}

// order draws the ORDER BY in the call of a sum of x, over columns with the qualifier. The key k tells the rows of few bodies
// apart, so the order mostly ends in x itself. Few leave the order open, since a statement has several calls.
func (d *forwardDraw) order(qualifier, x string) string {
	if x == qualifier+"i" || !d.one(4) {
		return settledOrder(d.pick, x, "", qualifier+"h", qualifier+"g")
	}
	key := ""
	if d.one(5) {
		key = qualifier + "k"
	}
	return callOrder(d.pick, x, key, qualifier+"k", qualifier+"h", qualifier+"g")
}

// from draws what a select reads: a body that gives every column of [forwardList], at the most so many of
// them in each other, or, now and then, a table.
func (d *forwardDraw) from(depth int) string {
	if d.one(12) {
		return d.table()
	}
	return "(" + d.body(depth) + ") as " + d.name()
}

// forwardList gives the columns of the two tables, and of every body that reads them, with the qualifier.
func forwardList(qualifier string) string {
	return qualifier + strings.Join([]string{"k", "g", "r", "i", "h"}, ", "+qualifier)
}

// body draws one that gives every column.
func (d *forwardDraw) body(depth int) string {
	switch n := d.r.IntN(16); {
	case n < 3:
		return "select distinct " + forwardList("") + " from " + d.table() + d.where("")
	case n < 5:
		return d.arm(depth) + " union " + d.arm(depth)
	case n < 7:
		return d.arm(depth) + " union all " + d.arm(depth) + d.pick("", " union "+d.arm(0), " union all "+d.arm(0))
	case n < 9:
		return d.groups()
	case n < 10:
		return "select k, g, r, i, " + d.pick("row_number() over (partition by g order by k desc)", "row_number() over (order by h, k)", "count(*) over ()") + " as h from " + d.table() + d.where("")
	case n < 11:
		return "select " + forwardList("") + " from " + d.table() + d.where("") + " order by " + d.pick("", "h desc, ", "g, ") + "k" + d.pick("", " desc") + " limit " + d.pick("3", "5", "50")
	case n < 13:
		return "select " + d.pick("distinct ", "distinct ", "") + "a.k, b.g, b.r, a.i, b.h from " + d.join() + d.where("a.")
	case depth > 0:
		return "select " + d.pick("", "", "distinct ") + forwardList("") + " from (" + d.body(depth-1) + ") as " + d.name() + d.where("")
	}
	return "select " + forwardList("") + " from " + d.table() + d.where("")
}

// groups draws a body of groups.
func (d *forwardDraw) groups() string {
	from := d.table() + d.where("")
	if d.one(2) {
		return "select k, g, sum(r" + d.order("", "r") + ") as r, min(i) as i, h from " + from + " group by k, g, h"
	}
	return "select g as k, g, " + d.pick("sum(r"+d.order("", "r")+") as r, min(i)", "avg(r"+d.order("", "r")+") as r, max(i)", "max(r) as r, sum(i)") + " as i, " + d.pick("h from "+from+" group by g, h", "max(h) as h from "+from+" group by g")
}

// arm draws one of a compound.
func (d *forwardDraw) arm(depth int) string {
	switch n := d.r.IntN(8); {
	case n == 0:
		return d.groups()
	case n == 1:
		return "select distinct " + forwardList("") + " from " + d.table() + d.where("")
	case n == 2:
		return "select a.k, b.g, b.r, a.i, b.h from " + d.join() + d.where("a.")
	case n == 3 && depth > 0:
		return "select " + forwardList("") + " from (" + d.arm(0) + " union " + d.pick("", "all ") + d.arm(0) + ") as " + d.name()
	case n < 6 && depth > 0:
		return "select " + forwardList("") + " from (select distinct " + forwardList("") + " from " + d.table() + d.where("") + ") as " + d.name()
	}
	return "select " + forwardList("") + " from " + d.table() + d.where("")
}

// join draws one of two tables, a and b, or of three, whose later tables have a row or several for one of a.
func (d *forwardDraw) join() string {
	text := "ledger as a " + d.pick("", "left ") + "join rates as b on b." + d.pick("k = a.h", "g = a.g")
	if d.one(3) {
		text += d.pick(" join ledger as c on c.k = b.k", " left join ledger as c on c.g = b.g")
	}
	return text
}

// grouped draws an aggregate with GROUP BY over a body, with HAVING and ORDER BY of an aggregate.
func (d *forwardDraw) grouped() string {
	if d.one(3) {
		return d.zeroGroups()
	}
	text := "select g, " + d.calls("") + " from " + d.from(1) + d.where("") + " group by g"
	if d.one(3) {
		text += " having " + map[bool]string{true: d.pick("sum(i) > 0", "count(*) > 1"), false: d.pick("sum(r"+d.order("", "r")+") > 0.0", "avg(r"+d.order("", "r")+") < 1.0", "count(*) > 1")}[d.integers]
	}
	if d.one(2) {
		text += " order by " + map[bool]string{true: d.pick("", "sum(i) desc, "), false: d.pick("", "sum(r"+d.order("", "r")+"), ")}[d.integers] + "g" + d.pick("", " desc", " limit 1", " limit 2")
	}
	return text
}

// zeroGroups draws groups by a column of a body with zeros of both signs, of which the row of the last min or max
// shows its own.
func (d *forwardDraw) zeroGroups() string {
	const columns = "k, g, h, h * -0.0 as z from "
	if d.one(5) {
		// SQLite sorts the rows of an arm of a UNION, and computes the term for that again.
		term := d.pick("z", "h * -0.0")
		return "select " + term + ", " + d.pick("max(k)", "min(k)", "max(h)", "min(h)") + " from (select " + columns + d.table() + ") as " + d.name() + " group by " + term + " union select 5.0, 1"
	}
	body := "select " + columns + d.table() + d.where("")
	switch d.r.IntN(8) {
	case 0, 6:
		body = "select distinct " + columns + d.table() + d.where("")
	case 1, 7:
		body += " order by k" + d.pick("", " desc") + " limit " + d.pick("4", "50")
	case 2:
		body += " union " + d.pick("", "all ") + "select " + columns + d.table() + d.where("")
	case 3:
		body = "select k, g, h, z from (" + body + " order by k limit 50) as " + d.name()
	case 4:
		// The constant keeps s4ql from merging the body, and not SQLite.
		body = "select 1 as one, " + columns + d.table() + d.where("")
	}
	call := func() string { return d.pick("max(k)", "min(k)", "max(k)", "min(k)", "max(h)", "min(h)", "count(*)") }
	calls := []string{call()}
	if other := call(); other != calls[0] && d.one(2) {
		calls = append(calls, other)
	}
	list, arm := "z, "+strings.Join(calls, ", "), "5.0"+strings.Repeat(", 1", len(calls))
	if d.one(2) {
		list, arm = strings.Join(calls, ", ")+", z", strings.Repeat("1, ", len(calls))+"5.0"
	}
	text := "select " + list + " from (" + body + ") as " + d.name()
	if key := d.pick("z", "g, z", "z, g"); key == "z" {
		text += " group by z" + d.pick("", " having min(h) > -5", " having max(k) > 2") + d.pick("", " order by max(h), z", " order by z desc")
	} else {
		text += " group by " + key + d.pick("", " having max(h) > 0", " having min(k) < 5") + d.pick("", " order by min(k), g, z", " order by g desc, z")
	}
	if !strings.Contains(text, " order by") && d.one(2) {
		// An arm with such a group. SQLite sorts the rows of one of a UNION.
		text += d.pick(" union ", " union ", " union all ") + "select " + arm
	}
	return text
}

// limited draws a select with a LIMIT, which computes a value that fails on some rows for those that it takes
// alone.
func (d *forwardDraw) limited() string {
	value := func(h string) string { return "6 / (" + h + " - " + d.pick("1", "2", "3") + ") as x" }
	end := " limit " + d.pick("1", "1", "2", "3")
	if d.one(2) {
		return "select a.k, " + value("b.h") + " from " + "ledger as a join rates as b on b." + d.pick("k = a.h", "g = a.g") + d.where("a.") + " order by " + d.pick("a.h desc, ", "b.h, ", "a.g, ") + "b.k, a.k" + end
	}
	return "select k, " + value("h") + " from (" + d.pick("select distinct "+forwardList("")+" from "+d.table(), d.arm(0)+" union "+d.arm(0)) + ") as " + d.name() + d.where("") +
		" order by " + d.pick("h desc, k, g, r, i", "g, h, k, r, i", "h, k desc, g, r, i", "k, g, r, i, h") + end
}

// joined draws an aggregate over a join of two tables or three.
func (d *forwardDraw) joined() string {
	text := "select " + d.calls("b.") + " from " + d.join() + d.where("a.")
	if d.one(3) {
		return "select a.g, " + strings.TrimPrefix(text, "select ") + " group by a.g"
	}
	return text
}

// correlated draws a select with a correlated subquery that aggregates.
func (d *forwardDraw) correlated() string {
	call, value := d.pick("sum(y.r"+d.order("y.", "y.r")+")", "sum(y.r"+d.order("y.", "y.r")+")", "avg(y.r"+d.order("y.", "y.r")+")", "avg(y.i)", "max(y.h * -0.0)"), d.pick("0.0", "1.0", "2.5")
	if d.one(5) {
		call, value = "sum(y.i)", d.pick("0", "1", "2")
	}
	subquery := "(select " + call + " from " + d.table() + " as y where " + d.pick("y.g = x.g", "y.g = x.g", "y.k >= x.k", "y.h <> x.h") + ")"
	switch d.r.IntN(3) {
	case 0:
		return "select k from " + d.table() + " as x where " + subquery + d.pick(" > ", " <= ") + value
	}
	return "select k, " + subquery + " as n from " + d.table() + " as x" + d.pick("", " order by k", " order by k limit 3")
}
