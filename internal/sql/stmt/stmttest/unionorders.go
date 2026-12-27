package stmttest

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// orderSequence draws the calls of [Profile.UnionOrders]: selects over the rows of a UNION and a UNION ALL whose order
// shows in a sum that overflows or in the sign of a zero, and over groups with a long text that a record has twice. A
// check judges each by its text alone. The tables of the first have no index, so that SQLite has one order for the rows
// of each.
type orderSequence struct {
	setup []string
	queue []Call
}

// newOrderSequence draws the rows of the tables. m has integers of which two overflow, zeros of both signs, and now and
// then a text of which two are longer than [LengthLimit]. p has several rows for a value of m. The groups of texts can
// come out of the index of the table texts, in an order that a sort is to change.
func newOrderSequence(r Rand) *orderSequence {
	d := &orderDraw{r: r}
	s := &orderSequence{setup: []string{
		"create table if not exists m (k int primary key, a int not null, z real not null, v int not null, s text not null) strict, without rowid",
		"create table if not exists p (k int primary key, a int not null) strict, without rowid",
		"create table if not exists texts (k int primary key, n int not null, s text not null) strict, without rowid",
		"create index if not exists texts_s on texts (s, n)",
	}}
	long := "'" + strings.Repeat("l", LengthLimit*6/10) + "'"
	var rows, others []string
	for k := range 5 + r.IntN(3) {
		// The first two rows have a zero of each sign, and the next two an integer of each sign.
		z := []string{"0.0", "-0.0"}[min(k, 1)]
		if k > 1 {
			z = d.pick("0.0", "-0.0", "1.0", "-1.0")
		}
		v := d.pick("1", "-1", "2", "9223372036854775807", "-9223372036854775807", "5000000000000000000", "-5000000000000000000")
		if k == 2 || k == 3 {
			v = map[int]string{2: "9223372036854775807", 3: "-9223372036854775807"}[k]
		}
		rows = append(rows, fmt.Sprintf("(%v, %v, %v, %v, %v)", k+1, d.pick("1", "1", "2"), z, v, d.pick("'a'", "'b'", long)))
	}
	for k := range 3 {
		others = append(others, fmt.Sprintf("(%v, %v)", k+1, d.pick("1", "1", "2")))
	}
	s.setup = append(s.setup, "insert into m values "+strings.Join(rows, ", ")+" on conflict (k) do nothing", "insert into p values "+strings.Join(others, ", ")+" on conflict (k) do nothing")
	texts := []string{fmt.Sprintf("(1, 1, 'a'), (2, %v, %v)", 2+d.r.IntN(2), long)}
	for k := range d.r.IntN(3) {
		texts = append(texts, fmt.Sprintf("(%v, %v, %v)", k+3, d.r.IntN(4), d.pick("'a'", "'b'", long)))
	}
	s.setup = append(s.setup, "insert into texts values "+strings.Join(texts, ", ")+" on conflict (k) do nothing")
	s.fill()
	return s
}

// fill puts the setup in the queue.
func (s *orderSequence) fill() {
	for _, src := range s.setup {
		s.queue = append(s.queue, Call{Src: src, Supported: true})
	}
}

// next call: one from the queue, the tables that come again, a write of a row, or a select.
func (s *orderSequence) next(r Rand) Call {
	if len(s.queue) > 0 {
		c := s.queue[0]
		s.queue = s.queue[1:]
		return c
	}
	d := &orderDraw{r: r}
	switch n := r.IntN(24); {
	case n == 0:
		s.fill()
		return Call{Src: "delete from m where k > 3", Supported: true}
	case n < 3:
		return Call{Src: fmt.Sprintf("update m set %v where k = %v", d.pick("z = -z", "v = -v", "a = 3 - a", "z = 0.0", "v = 1"), 1+r.IntN(7)), Supported: true}
	case n < 14:
		return Call{Src: d.mixed(), Query: true}
	case n < 20:
		return Call{Src: d.joined(), Query: true}
	}
	return Call{Src: d.repeated(), Query: true}
}

// orderDraw draws one statement.
type orderDraw struct{ r Rand }

func (d *orderDraw) pick(options ...string) string { return options[d.r.IntN(len(options))] }

// arm is a select of a, z, and v from some of the rows of m, or from none of its rows.
func (d *orderDraw) arm() string {
	where := d.pick("", " where k < 3", " where k > 2", " where k = 1", " where k = 2", " where k = 3", " where k = 4", " where k > 3")
	return d.pick("select a, z, v from m"+where, "select a, z, v from m"+where, "select a, z, v from m"+where, "select a, z, v from m"+where, "select a, -z, v from m"+where, "select a, -z, v from m"+where,
		"select 1, 0.0, 1", "select 1, -0.0, 1", "select 2, -0.0, 5", "select a, z * 0.0, max(k) from m"+where+" group by a, z * 0.0", "select a, z * 0.0, min(k) from m"+where+" group by a, z * 0.0")
}

// compound of the arms: with an arm after a UNION ALL that comes after a UNION if mixed, and else with no UNION.
func (d *orderDraw) compound(mixed bool) string {
	src := "select a, z, v from m" + d.pick("", " where k < 3", " where k > 2", " where k <> 3")
	if mixed {
		src += d.pick("", "", " union all "+d.arm()) + " union " + d.arm()
	}
	return src + " union all " + d.arm() + d.pick("", "", " union all "+d.arm())
}

// over puts the select src, which reads x, over the body.
func (d *orderDraw) over(src, body string) string {
	if d.r.IntN(2) == 0 {
		return "with x as (" + body + ") " + src
	}
	return strings.Replace(src, "from x", "from ("+body+") as x", 1)
}

// mixed selects from a compound of UNION and UNION ALL, whose rows SQLite sorts, or gives one as the statement.
func (d *orderDraw) mixed() string {
	if d.r.IntN(5) == 0 {
		return d.compound(true)
	}
	return d.over(d.pick("select distinct z from x", "select distinct a, z from x", "select min(z), count(*) from x", "select max(z) from x", "select a, min(z) from x group by a", "select z, count(*) from x group by z",
		"select sum(v) from x", "select sum(v) from x", "select sum(v), count(*) from x where a = 1", "select a, sum(v) from x group by a", "select a, sum(v) from x group by a", "select sum(v) from (select v, a from x) where v <> 1",
		"select a, z from x union select 3, 1.0", "select distinct z from (select z from x union all select 2.0)", "select * from x", "select a, z, v from x order by a, v"), d.compound(true))
}

// joined adds the integers of a join with a UNION ALL up, which SQLite writes once for each arm of it.
func (d *orderDraw) joined() string {
	body := "select y.a, y.z, y.v from " + d.pick("p", "p", "m") + " as q " + d.pick("join", "join", "cross join") + " (" + d.compound(false) + ") as y on y.a = q.a" + d.pick(" union all select 1, 1.0, 1", " union all select 1, 1.0, 1", "", " where y.v <> 2")
	return d.over(d.pick("select sum(v) from x", "select sum(v), count(*) from x", "select a, sum(v) from x group by a", "select a, sum(v) from x group by a order by a", "select sum(v) from x where v > 0", "select avg(v) from x",
		"select a, count(*) from x group by a having sum(v) <> 0", "select sum(v / 4) from x", "select sum(v) from (select v, count(*) over () as n from x)", "select sum(a), min(v) from x"), body)
}

// repeated groups by a text that has several names, or that the list repeats, and sorts the groups.
func (d *orderDraw) repeated() string {
	if d.r.IntN(2) == 0 {
		return "select " + d.pick("n, s, count(*), s", "s, max(k), s", "n, s", "count(*), s, n, s") + " from texts as t" + d.pick("", "", " where k < 4") + " group by " + d.pick("n, s", "s, n") + " order by " + d.pick("n, s", "n, s", "n desc, s", "s, n")
	}
	body := "(select k, a, s, s as r" + d.pick("", ", s as q") + " from m" + d.pick("", "", " where k > 1") + ")"
	by := d.pick("s, r", "a, s, r", "r, a, s", "s, r, k", "k, s, r")
	return "select " + d.pick("count(*)", "s, count(*)", "min(k), max(k)", "max(s)") + " from " + body + " group by " + by + d.pick("", " order by "+by, " order by "+by, " order by count(*), "+by)
}

// OrderForm names what the statement s of [Profile.UnionOrders] shows the order of, or is "" for a write.
func OrderForm(s stmt.Statement) string {
	sel, ok := s.(*stmt.Select)
	if !ok {
		return ""
	}
	var within func(s *stmt.Select) bool
	within = func(s *stmt.Select) bool {
		return mixes(s) || slices.ContainsFunc(s.Bodies(), func(b *stmt.Body) bool {
			return b != nil && (within(b.Select) || slices.ContainsFunc(b.Arms, func(a stmt.Arm) bool { return within(a.Select) }))
		})
	}
	form := "groups of a repeated term"
	switch {
	case mixes(sel):
		return "statement of a UNION and a UNION ALL"
	case joinsUnions(sel) || sel.Body != nil && joinsUnions(sel.Body.Select):
		form = "body of a join of a UNION ALL"
	case within(sel):
		form = "body of a UNION and a UNION ALL"
	}
	if sums := aggregatesOf(sel, func(a stmt.Aggregate) bool { return a == stmt.AggSum }); len(sums) > 0 {
		form += " with a sum"
	}
	return form
}

// orderTerm is the start of a term of the last ORDER BY of a text.
var orderTerm = regexp.MustCompile(`(?:order by|,) `)

// SortsApart gives the text src with an ORDER BY of columns so that SQLite sorts the groups by it apart from the GROUP
// BY, as it does where these come in another order.
func SortsApart(src string) string {
	at := strings.LastIndex(src, "order by ")
	if at < 0 {
		return src
	}
	return src[:at] + orderTerm.ReplaceAllString(src[at:], "$0+")
}

// Unordered gives the text src of a select with an ORDER BY without it, whose groups SQLite does not sort.
func Unordered(src string) string {
	if at := strings.LastIndex(src, " order by "); at >= 0 {
		return src[:at]
	}
	return src
}

// SumsJoined reports whether the statement s adds the rows of a body up that gives those of a join with a UNION ALL.
// SQLite writes such a join once for each arm, so s4ql fails where some order of them overflows an integer.
func SumsJoined(s stmt.Statement, columnsOf func(name string) (string, []TableColumn)) bool {
	sel, ok := s.(*stmt.Select)
	if !ok {
		return false
	}
	u := &unionJoins{columnsOf: columnsOf}
	u.read(sel)
	for i := range sel.Subqueries {
		u.read(&sel.Subqueries[i])
	}
	return u.sums
}

// summedCall is a call of sum, whose argument has no call in a call.
var summedCall = regexp.MustCompile(`\bsum\(((?:[^()]|\([^()]*\))*)\)`)

// SplitSums gives the text src with each sum as that of its values above 0 and that of those below. One of these
// overflows where the sum does in some order of its rows, and in no order else.
func SplitSums(src string) string {
	return summedCall.ReplaceAllString(src, "(coalesce(sum(max($1, 0)), 0) + coalesce(sum(min($1, 0)), 0))")
}
