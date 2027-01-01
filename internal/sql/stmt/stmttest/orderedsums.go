package stmttest

import (
	"fmt"
	"math"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// orderedSumSequence draws the calls of [Profile.OrderedSums]: selects with a sum, an avg, or a total of reals, of integers, or of both, in
// each place that has one, mostly with an ORDER BY in the call that makes the order of its rows total, and at times with one that
// leaves rows tied or none, which s4ql refuses. The reals of the tables are far apart and cancel, and add up to another sum from
// the last row to the first. They have zeros of both signs and NULLs beside them. The text of each says what it must give: see
// [Profile.JudgedByText].
type orderedSumSequence struct {
	setup []string
	queue []Call
}

// newOrderedSumSequence draws the rows and the indexes of the tables.
func newOrderedSumSequence(r Rand) *orderedSumSequence {
	d := &orderedSumDraw{r: r}
	s := &orderedSumSequence{setup: []string{
		"create table if not exists prices (k int primary key, g int, h int not null, r real, i int) strict, without rowid",
		"create table if not exists parts (g int, k int, r real, i int, primary key (g, k)) strict, without rowid",
		"create table if not exists sums (k int primary key, r real) strict, without rowid",
		"create index if not exists prices_g on prices (" + d.pick("g", "g desc, k desc", "g, h desc") + ")",
	}}
	if d.one(2) {
		s.setup = append(s.setup, "create index if not exists prices_r on prices (r"+d.pick("", " desc")+")")
	}
	// The first six rows of prices are one group, and mostly those of parts.
	var prices, parts []string
	for k, v := range append(turningReals(r), unsignedZeros(d.real()), unsignedZeros(d.real())) {
		g := "1"
		if k >= 6 {
			g = d.pick("1", "2", "null")
		}
		prices = append(prices, fmt.Sprintf("(%v, %v, %v, %v, %v)", k+1, g, d.pick("0", "1", "2", "2"), v, d.integer()))
	}
	for k, v := range append(turningReals(r), unsignedZeros(d.real())) {
		parts = append(parts, fmt.Sprintf("(%v, %v, %v, %v)", d.pick("1", "1", "1", "1", "1", "2"), k+1, v, d.integer()))
	}
	// Once they come again, they undo the writes between.
	s.setup = append(s.setup, "insert into prices values "+strings.Join(prices, ", ")+" on conflict (k) do update set g = excluded.g, h = excluded.h, r = excluded.r, i = excluded.i",
		"insert into parts values "+strings.Join(parts, ", ")+" on conflict (g, k) do update set r = excluded.r, i = excluded.i")
	for _, src := range s.setup {
		s.queue = append(s.queue, Call{Src: src, Supported: true})
	}
	return s
}

// turningReals draws an order of six reals whose sum is another one from the last to the first. SQLite's sum carries the error of
// each step along, and so gives the same for most orders of fewer: only a value that the carried error is too large to hold is lost.
func turningReals(r Rand) []string {
	values := map[string]float64{"1e100": 1e100, "1.0": 1, "-1e100": -1e100, "1e60": 1e60, "3.0": 3, "-1e60": -1e60}
	reals := []string{"1e100", "1.0", "-1e100", "1e60", "3.0", "-1e60"}
	sum := func(reals []string) float64 {
		var total, lost float64
		for _, text := range reals {
			v := values[text]
			next := total + v
			if math.Abs(total) > math.Abs(v) {
				lost += total - next + v
			} else {
				lost += v - next + total
			}
			total = next
		}
		return total + lost
	}
	for {
		shuffle(r, reals)
		turned := slices.Clone(reals)
		slices.Reverse(turned)
		if sum(reals) != sum(turned) {
			return reals
		}
	}
}

// next call: one of the queue, a select, a write, or the setup.
func (s *orderedSumSequence) next(r Rand) Call {
	if len(s.queue) > 0 {
		c := s.queue[0]
		s.queue = s.queue[1:]
		return c
	}
	d := &orderedSumDraw{r: r}
	switch n := r.IntN(26); {
	case n == 0:
		return batch(s.setup)
	case n < 4:
		return Call{Src: d.write(), Supported: true}
	case n < 6:
		insert := Call{Src: d.insert()}
		if d.one(4) {
			// The second one meets the keys of the first.
			s.queue = append(s.queue, insert)
		}
		s.queue = append(s.queue, Call{Src: "select * from sums order by k", Query: true, Supported: true}, Call{Src: "delete from sums", Supported: true})
		return insert
	}
	return Call{Src: d.statement(), Query: true}
}

// orderedSumDraw draws one statement.
type orderedSumDraw struct {
	r Rand
	// ties is whether a sum of integers can have an ORDER BY that leaves rows tied, which the models of the selects of one table and
	// of the inserts take for one that settles them.
	ties bool
}

func (d *orderedSumDraw) pick(options ...string) string { return options[d.r.IntN(len(options))] }

func (d *orderedSumDraw) one(n int) bool { return d.r.IntN(n) == 0 }

// real draws a value of a column r.
func (d *orderedSumDraw) real() string {
	return d.pick("1e100", "-1e100", "1e60", "-1e60", "1.0", "3.0", "0.1", "0.0", "-0.0", "null")
}

// integer draws a value of a column i. Two of them overflow, and some are no real.
func (d *orderedSumDraw) integer() string {
	return d.pick("1", "2", "-3", "0", "null", "9007199254740993", "-9007199254740992", "9223372036854775807", "-9223372036854775807")
}

// write of a row of a table, which changes the sums.
func (d *orderedSumDraw) write() string {
	k := fmt.Sprint(1 + d.r.IntN(9))
	switch d.r.IntN(4) {
	case 0:
		return "delete from " + d.pick("prices", "prices", "parts") + " where k = " + k
	case 1:
		return "update prices set r = " + d.real() + " where k = " + k
	case 2:
		return "update prices set g = " + d.pick("1", "2") + ", h = h + 1 where k = " + k
	}
	return fmt.Sprintf("insert into prices values (%v, %v, %v, %v, %v) on conflict (k) do update set r = excluded.r", k, d.pick("1", "1", "2"), d.pick("0", "1", "2"), d.real(), d.integer())
}

// insert of sums into the table sums.
func (d *orderedSumDraw) insert() string {
	call := d.call("", "k", "h")
	if of := call[strings.Index(call, "("):]; strings.HasPrefix(call, "sum(") && (strings.HasPrefix(of, "(i") || strings.HasPrefix(of, "(case")) {
		// A sum that can be an integer is refused for a column of reals.
		call = "total" + of
	}
	return "insert into sums select " + d.pick("1, "+call+" from prices where true", "g, "+call+" from prices where g > 0 group by g", "h, "+call+" from prices where true group by h") + d.pick("", " on conflict (k) do nothing")
}

// call draws a sum, an avg, or a total over columns with the qualifier, whose rows the columns key tell apart, and tied does not.
func (d *orderedSumDraw) call(qualifier, key, tied string) string {
	r, i := qualifier+"r", qualifier+"i"
	x := d.pick(r, r, r, r, r, r+" * 1.0", "-"+r, "coalesce("+r+", 0.0)", i, "case when "+qualifier+"k > 4 then "+i+" else "+r+" end", "case when "+qualifier+"k < 3 then "+r+" else "+i+" end")
	mixed := strings.HasPrefix(x, "case")
	var order string
	switch n := d.r.IntN(16); {
	case n == 0 || n < 3 && mixed:
	case n < 3 && x == i && !d.ties:
		// None, which leaves the order open too.
	case n < 3:
		order = " order by " + tied + d.pick("", " desc")
	case n < 6 && !mixed:
		// Rows that tie add the same.
		order = " order by " + x + d.pick("", " desc")
	case n < 8:
		order = " order by " + tied + d.pick("", " desc") + ", " + key + d.pick("", " desc")
	case n < 9:
		order = " order by " + d.pick(qualifier+"k - "+qualifier+"k", "-"+qualifier+"k", r+" is null") + ", " + key
	default:
		order = " order by " + key + d.pick("", " desc")
	}
	return d.pick("sum", "sum", "sum", "avg", "total") + "(" + x + order + ")"
}

// statement draws a select with a sum in each of the places that can have one.
func (d *orderedSumDraw) statement() string {
	where := d.pick("", "", " where g = 1", " where h > 0", " where k < 7", " where r <> 3.0", " where i is not null", " where k = "+fmt.Sprint(1+d.r.IntN(6)))
	price := func() string { return d.call("", "k", d.pick("h", "g")) }
	switch d.r.IntN(17) {
	case 0, 1:
		return "select " + price() + d.pick("", ", "+price(), ", count(*), min(k)") + " from prices" + where
	case 2, 3:
		return "select g, " + price() + " as s from prices" + where + " group by g" + d.pick("", " order by g", " order by s desc, g", " order by g desc limit 1")
	case 4, 5:
		return "select g from prices" + where + " group by g having " + price() + d.pick(" > 0.0", " = 1.0", " is not null", " < 5.0") + d.pick("", " order by g")
	case 6, 7:
		return "select g, max(k) from prices" + where + " group by g order by " + price() + d.pick("", " desc") + ", g"
	case 8, 9:
		return "select g, " + price() + " as s, count(*) over () as n from prices" + where + " group by g"
	case 10, 11:
		d.ties = true
		join := " from prices as x " + d.pick("join", "join", "left join") + " parts as y on y.g = x." + d.pick("g", "g", "h")
		call := d.pick(d.call("x.", "x.k, y.g, y.k", "x.k"), d.call("y.", "x.k, y.g, y.k", "y.k"))
		return d.pick("select "+call+join, "select x.g, "+call+join+" group by x.g", "select "+call+join+" where x.k < 5")
	case 12:
		// The condition and the key of parts tell its rows apart.
		return "select k, (select " + d.call("y.", "y.k", "y.i") + " from parts as y where y.g = x.g) as s from prices as x" + d.pick("", " order by k")
	case 13:
		return d.pick("select k, (select "+price()+" from prices"+where+") as s from parts order by g, k", "select k from parts where r "+d.pick("<", ">=")+" (select "+price()+" from prices"+where+")")
	}
	return d.body(where)
}

// body draws a select over one, or over a compound.
func (d *orderedSumDraw) body(where string) string {
	const all = "k, g, h, r, i"
	key, body := "k", "select "+all+" from prices"+where
	d.ties = true
	switch d.r.IntN(7) {
	case 0:
		body = "select distinct k, g, h, i, r from prices" + where
	case 1:
		body += " order by " + d.pick("h desc, k", "k desc", "g, k") + " limit " + d.pick("9", "7", "6")
	case 2:
		// Rows of the two arms can tie on every column but the last.
		key, body = "k, g, h, i, r", "select "+all+" from prices"+where+" union all select k, g, 0, r, i from parts"
	case 3:
		key, body = "k, g, h, i, r", "select "+all+" from prices"+where+" union select k, g, 0, r, i from parts"
	case 4:
		key, body = "k, h", "select max(k) as k, h, max(g) as g, "+d.pick("max(r)", "min(r)", "sum(r order by k)")+" as r, max(i) as i from prices"+where+" group by h, k"
	case 5:
		body = "select " + all + ", count(*) over () as n from prices" + where
	}
	call := d.call("", key, d.pick("h", "g"))
	list, tail := d.pick(call, call+", count(*)"), ""
	if d.one(3) {
		list, tail = "g, "+call, " group by g"+d.pick("", " order by g")
	}
	if d.one(2) {
		return "with x as (" + body + ") select " + list + " from x" + tail
	}
	return "select " + list + " from (" + body + ") as x" + tail
}

// OrderedSumForm names where the statement s of [Profile.OrderedSums] has its sum, or is "" for one without.
func OrderedSumForm(s stmt.Statement) string {
	var sel *stmt.Select
	form := ""
	switch s := s.(type) {
	case *stmt.Select:
		sel = s
	case *stmt.Insert:
		sel, form = s.Select, "insert, "
	}
	if sel == nil {
		return ""
	}
	in := func(q *stmt.Select) string {
		listed := len(aggregatesOf(&stmt.Select{Results: q.Results}, stmt.Aggregate.Adds)) > 0
		switch {
		case len(aggregatesOf(q, stmt.Aggregate.Adds)) == 0:
			return ""
		case listed && HasWindow(q):
			return "beside a window function"
		case listed && q.GroupBy != nil:
			return "groups"
		case listed:
			return "all rows"
		case q.Having != nil:
			return "HAVING"
		}
		return "ORDER BY"
	}
	place := in(sel)
	for i := range sel.Subqueries {
		if in(&sel.Subqueries[i]) != "" {
			return form + "subquery"
		}
	}
	if place == "" {
		return ""
	}
	switch {
	case sel.Body != nil:
		place += " of a body"
	case sel.Joins != nil:
		place += " of a join"
	}
	return form + place
}
