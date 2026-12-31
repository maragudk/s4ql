package stmttest

import (
	"fmt"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// bodyChainSequence draws the calls of [Profile.BodyChains]: selects over chains of mostly two to five bodies, each of which reads the one
// before it, and inserts of the rows of such a chain, each before a read of its table. The order of the rows of each body shows in the
// sign of a zero, in the last bits of a sum, or in its overflow. The tables have no index, so that SQLite has one order for the rows of
// most of them. The text of each says what it must give: see [Profile.JudgedByText].
type bodyChainSequence struct {
	setup []string
	// keys write the rows of the parents and the children again.
	keys  []string
	queue []Call
}

// newBodyChainSequence draws the rows of the tables. They share the values of g, and have zeros, reals whose sum follows their
// order, a [signColumn], and integers of which two overflow.
func newBodyChainSequence(r Rand) *bodyChainSequence {
	d := &orderDraw{r: r}
	s := &bodyChainSequence{setup: []string{
		"create table if not exists m (k int primary key, g int not null, v int not null, z real not null, sg int not null) strict, without rowid",
		"create table if not exists p (g int, k int, v int not null, z real not null, sg int not null, primary key (g, k)) strict, without rowid",
		"create table if not exists d (k int primary key, v int, z real) strict, without rowid",
		"create table if not exists parents (k int primary key, u int unique, z real) strict, without rowid",
		"create table if not exists children (k int primary key, u int references parents (u) on update cascade, z real) strict, without rowid",
	}}
	rows := func(n int) string {
		var all []string
		for k := range n {
			// The first two rows have a zero with each sign, and one value of g, and the next two an integer of each sign.
			z := []string{"0.0", "-0.0"}[min(k, 1)]
			if k > 1 {
				z = d.pick("0.0", "-0.0", "0.0", "-0.0", "1.0", "0.1", "1e16", "-1e16")
			}
			v := d.pick("1", "2", "-1", "3", "9223372036854775807", "-9223372036854775807", "5000000000000000000")
			if k == 2 || k == 3 {
				v = map[int]string{2: "9223372036854775807", 3: "-9223372036854775807"}[k]
			}
			g := d.pick("1", "1", "2", "3")
			if k < 2 {
				g = "1"
			}
			stored, sign := storedSign(z)
			all = append(all, fmt.Sprintf("(%v, %v, %v, %v, %v)", k+1, g, v, stored, sign))
		}
		return strings.Join(all, ", ")
	}
	s.setup = append(s.setup, "insert into m values "+rows(5+r.IntN(3))+" on conflict (k) do nothing",
		"insert into p (k, g, v, z, sg) values "+rows(4+r.IntN(2))+" on conflict do nothing", "insert into d values (2, 0, 0.5) on conflict (k) do nothing")
	s.keys = []string{"delete from children", "delete from parents", "insert into parents values (1, 1, 0.5), (2, 2, 0.0), (3, 3, 0.0)", "insert into children values (1, 1, 0.0), (2, " + d.pick("1", "2", "3") + ", 0.0), (3, " + d.pick("1", "2") + ", 1.0)"}
	s.setup = append(s.setup, s.keys...)
	s.fill()
	return s
}

// fill puts the setup in the queue.
func (s *bodyChainSequence) fill() {
	s.queue = append(s.queue, batch(s.setup))
}

// next call: one from the queue, the setup again, a write of a row, an insert, or a select.
func (s *bodyChainSequence) next(r Rand) Call {
	if len(s.queue) > 0 {
		c := s.queue[0]
		s.queue = s.queue[1:]
		return c
	}
	return signedCall(r, s.draw(r), map[string]string{"m": "z", "p": "z"})
}

// draw a call that is not one of the queue.
func (s *bodyChainSequence) draw(r Rand) Call {
	d := &bodyChainDraw{orderDraw: orderDraw{r: r}}
	switch n := r.IntN(27); {
	case n == 0:
		s.fill()
		return Call{Src: "delete from m where k > 3", Supported: true}
	case n < 3:
		return Call{Src: fmt.Sprintf("update %v set %v where k = %v", d.pick("m", "m", "p"), d.pick("v = -v", "z = -z", "z = 0.0", "v = 1"), 1+r.IntN(7)), Supported: true}
	case n == 3:
		for _, src := range []string{"select * from parents order by k", "select * from children order by k"} {
			s.queue = append(s.queue, Call{Src: src, Query: true})
		}
		s.queue = append(s.queue, batch(s.keys))
		return Call{Src: d.with(d.cascading())}
	case n < 9:
		s.queue = append(s.queue, Call{Src: "select * from d order by k", Query: true}, Call{Src: "delete from d", Supported: true})
		return Call{Src: d.with(d.insert())}
	}
	if r.IntN(5) < 2 {
		return Call{Src: d.with(d.known()), Query: true}
	}
	return Call{Src: d.with(d.top()), Query: true}
}

// bodyChainDraw draws one statement over a chain of bodies. Each body has the columns k, g, v, and z.
type bodyChainDraw struct {
	orderDraw
	// n is how many items a FROM of the statement has so far, and ctes are its common table expressions.
	n    int
	ctes []string
}

// with puts the common table expressions before the statement.
func (d *bodyChainDraw) with(src string) string {
	if d.ctes == nil {
		return src
	}
	return "with " + strings.Join(d.ctes, ", ") + " " + src
}

// alias of the next item.
func (d *bodyChainDraw) alias() string {
	d.n++
	return fmt.Sprintf("q%v", d.n)
}

// item of a FROM: its text, and the alias as with a dot, which stands before the names in the conditions and the GROUP BY of the select, where
// they would else be those of its result columns.
type item struct{ text, as string }

// from gives an item over the rows of the body: a subquery in FROM, or a common table expression.
func (d *bodyChainDraw) from(body string) item {
	source := "(" + body + ")"
	if d.r.IntN(5) == 0 {
		source = fmt.Sprintf("c%v", len(d.ctes)+1)
		d.ctes = append(d.ctes, source+" as ("+body+")")
	}
	as := d.alias()
	return item{source + " as " + as, as + "."}
}

// directed gives each of the terms a direction.
func (d *bodyChainDraw) directed(terms ...string) string {
	for i := range terms {
		terms[i] += d.pick("", " desc")
	}
	return strings.Join(terms, ", ")
}

// where is a condition on the columns of the item, or none.
func (d *bodyChainDraw) where(i item) string {
	return i.names(d.pick("", "", "", " where %vk <> 3", " where %vz <= 0.0", " where %vg = 1", " where %vg in (1, 2)", " where %vv > 0", " where %vk < 5"))
}

// chain is a body over a chain of as many bodies as links.
func (d *bodyChainDraw) chain(links int) string {
	if links <= 0 {
		return d.over(d.table())
	}
	switch n := d.r.IntN(10); {
	case n < 3:
		return d.grouped(d.chain(links-1), d.r.IntN(8))
	case n == 3:
		return d.joined(links - 1)
	case n < 6:
		return d.arms(links - 1)
	}
	return d.over(d.from(d.chain(links - 1)))
}

// table is an item over a table.
func (d *bodyChainDraw) table() item {
	as := d.alias()
	return item{d.pick("m", "m", "m", "p") + " as " + as, as + "."}
}

// over is a body over the item: one that gives its rows on, one with a DISTINCT, an ORDER BY and a LIMIT, a window function, or
// groups.
func (d *bodyChainDraw) over(i item) string {
	from := " from " + i.text + d.where(i)
	switch d.r.IntN(12) {
	case 0:
		return "select k, g, v, " + d.pick("z + 0.0 as z", "v * 0.0 as z", "z") + from
	case 1, 2:
		return "select distinct " + d.pick("k, g, v, z", "k - k as k, g, v, z", "g as k, g, 1 as v, z", "k, g, v, z + 0.0 as z") + from
	case 3, 4, 5:
		return "select k, g, v, z" + from + " order by " + d.pick("k desc, g, v, z", "g desc, k desc, v, z", "v desc, k, g, z", "z desc, v, k desc, g", d.directed("k", "g", "v", "z"), d.directed("g", "z", "v", "k")) + " limit " + d.pick("9", "9", "3")
	case 6:
		number := "count(*) over () as n"
		if !strings.Contains(i.text, "(") && i.text[0] != 'c' && d.r.IntN(2) == 0 {
			// Over a table no two rows tie.
			number = "row_number() over (order by " + d.directed("g", "k") + ") as n"
		}
		return "select k, g, v, z from (select k, g, v, z, " + number + from + ") as " + d.alias()
	}
	return d.groups(from, i)
}

// groups is a body with groups of the rows of from, which has the item, beside a window function at times.
func (d *bodyChainDraw) groups(from string, i item) string {
	by := d.pick("%vk", "%vg", "%vv, %vk", "%vg, %vk", "%vk, %vg", "%vg, %vv", "%vg + 0, %vk", "%vk + 0", "%vv, %vg, %vk")
	src := "max(k) as k, " + d.pick("min(g) as g", "max(g) as g") + ", " + d.pick("max(v) as v", "min(v) as v", "sum(v) as v") + ", " + d.pick("max(z) as z", "min(z) as z", "max(z) as z", "max(v) * 0.0 as z")
	if d.r.IntN(4) == 0 {
		return "select k, g, v, z from (select " + src + ", count(*) over () as n" + from + " group by " + i.names(by) + ") as " + d.alias()
	}
	return "select " + src + from + " group by " + i.names(by)
}

// names writes the alias of the item before each name after a %v.
func (i item) names(src string) string { return strings.ReplaceAll(src, "%v", i.as) }

// grouped is a body with groups over an ordered one, of the rows of the body in, whose order SQLite keeps where it knows that it groups them: by
// what a condition says of a column, for the other body of a join, and through a body that gives the rows on.
// form is one of eight.
func (d *bodyChainDraw) grouped(in string, form int) string {
	if d.r.IntN(2) == 0 || form == 4 {
		// No model holds an EXISTS that names a column of a body, so its body is one without a refusal of its own.
		in = "select k, g, v, z from m" + d.pick("", " where z <= 0.0", " where z <= 0.0")
	}
	order := d.pick("k", "k", "v")
	by := map[string]string{"k": "k desc, g, v, z", "v": "v desc, k" + d.pick("", " desc") + ", g, z"}[order]
	ordered := func(by string) item {
		return d.from("select k, g, v, z from " + d.from(in).text + " order by " + by + " limit 9")
	}
	const settled = "max(k) as k, max(g) as g, max(v) as v, max(z) as z"
	switch form {
	case 0, 1:
		// A term that has one value by the condition, before the one that the body has its order by.
		i := ordered(by)
		return "select " + settled + " from " + i.text + i.names(d.pick(" where %vg = 1", " where %vg = 1", " where %vg = 1 and %vg = 1", " where %vg in (1)")+" group by %vg, %v"+order)
	case 2:
		// The condition stands around the groups.
		i := ordered(by)
		return "select k, g, v, z from (select max(k) as k, " + i.names("%vg as g, max(v) as v, max(z) as z from "+i.text+" group by %vg, %v"+order) + ") as " + d.alias() + " where g = 1"
	case 3:
		// A body that gives the rows on.
		i := ordered(by)
		on := d.from("select k, g, v, " + d.pick("z", "z + 0.0 as z") + " from " + i.text + d.pick("", " where v > -5"))
		return "select " + settled + " from " + on.text + on.names(" group by %v"+order)
	case 4:
		// An EXISTS that SQLite can read before the body.
		i := ordered(by)
		return "select " + settled + " from " + i.text + " where exists (select 1 from m as e where e.k " + d.pick("= "+i.as+"g", "> 0") + ")" + i.names(" group by %v"+order)
	case 5:
		// The key of the table before the body, after a column that has one value for each row of the table.
		a, i := d.alias(), ordered("g desc, k desc, v, z")
		return "select max(" + a + ".k) as k, " + i.names("%vk as g, max("+a+".v) as v, max(iif("+a+".k = 1, -0.0, 0.0)) as z from m as "+a+d.pick(" left", " left", "")+" join "+i.text+" on %vk = "+a+".g group by %vk, "+a+".k")
	case 6:
		// A held body, which SQLite can read from its last row.
		a, i := d.alias(), d.from("select k, g, v, z, 1 as one from "+d.from(in).text+" order by g desc, k"+d.pick("", " desc")+", v, z limit 9")
		return "select max(" + a + ".k) as k, " + i.names("%vg as g, sum(%vv) as v, "+d.pick("max(", "min(")+"%vz) as z from m as "+a+" left join "+i.text+" on %vone = "+a+".k group by %vg")
	}
	i := ordered(d.directed("g", order, map[string]string{"k": "v", "v": "k"}[order], "z"))
	return "select " + settled + " from " + i.text + i.names(" group by "+d.pick("%vg", "%vg, %v"+order, "%v"+order))
}

// joined is a body over a join by a key: of a chain and m, or of m and a UNION ALL, whose rows come in an order that nothing decides.
func (d *bodyChainDraw) joined(links int) string {
	a := d.alias()
	if d.r.IntN(3) > 0 {
		i := d.from("select k, g, v, z from m" + d.pick("", " where z <= 0.0", " where k < 5") + d.pick(" union all select k, g, -v, -z from m", " union all select k, g, v, z from p", " union all select 1, 1, 9223372036854775807, -0.0"))
		return "select " + a + ".k as k, " + a + ".g as g, " + i.names("%vv as v, %vz as z from m as "+a+" join "+i.text+" on %v"+d.pick("k", "g")) + " = " + a + "." + d.pick("k", "g")
	}
	i := d.from(d.chain(links))
	return "select " + i.names("%vk as k, "+a+".g as g, %vv as v, "+d.pick("%v", a+".")+"z as z from "+i.text+d.pick(" left", "")+" join m as "+a+" on "+a+".k = %v"+d.pick("k", "g"))
}

// arms is a compound of which the first arm has the chain, and at times each other one.
func (d *bodyChainDraw) arms(links int) string {
	arm := func(body string) string {
		i := d.from(body)
		return "select k, g, v, z from " + i.text + d.where(i)
	}
	src := ""
	if d.r.IntN(3) == 0 {
		// Groups that can take the directions of the ORDER BY.
		i := d.from(d.chain(links - 1))
		src = d.groups(" from "+i.text, i)
	} else {
		src = arm(d.chain(links))
	}
	for range 1 + d.r.IntN(2) {
		last := d.pick("select 1, 1, 1, 1.0", "select 5, 2, 9223372036854775807, -0.0", "select 5, 1, -1, 0.0", "select k, g, v, z from m"+d.pick("", " where z <= 0.0", " where g = 1"))
		if d.r.IntN(4) == 0 {
			last = arm(d.chain(0))
		}
		src += d.pick(" union all ", " union all ", " union ") + last
	}
	// Rows of a UNION ALL that are 0.0 and -0.0 tie in every order, and a LIMIT can take one of them.
	if d.r.IntN(3) == 0 {
		src += " order by " + d.pick("4 desc, 3 desc, 2, 1", "1 desc, 2 desc, 3, 4", d.directed("1", "2", "3", "4"), d.directed("2", "4", "1", "3")) + " limit 9"
	}
	return src
}

// known is a select over groups whose order SQLite takes from what stands around or in them, or cannot: over an ordered body behind another
// or behind a join, beside a condition or an EXISTS, one that it can read from its last row, the arms of a UNION ALL, and a window function in an arm.
func (d *bodyChainDraw) known() string {
	in := "select k, g, v, z from m where z <= 0.0"
	if d.r.IntN(3) == 0 {
		in = d.chain(d.r.IntN(2))
	}
	const settled = "select max(k) as k, max(g) as g, max(v) as v, max(z) as z from "
	zeros := func(body string) string { return "select min(z) as a, max(z) as b from " + d.from(body).text }
	order := d.pick("k", "k", "v")
	ordered := "select k, g, v, z from " + d.from(in).text + " order by " + map[string]string{"k": "k desc, g, v, z", "v": "v desc, k, g, z"}[order] + " limit 9"
	switch d.r.IntN(21) {
	case 7, 8:
		return zeros(d.grouped(in, 0))
	case 10, 11:
		return zeros(d.grouped(in, 4))
	case 9, 12, 13, 14, 19:
		return zeros(d.grouped(in, 5))
	case 0, 1:
		i, as := d.from("select k, g, v, z from "+d.from(ordered).text+d.pick("", "", " where v > -5")), d.alias()
		return zeros("select max(" + as + ".k) as k, " + i.names("max(%vg) as g, max(%vv) as v, max(%vz) as z from "+i.text+" left join m as "+as+" on "+as+".k = %vg group by %v"+order))
	case 2, 3:
		// One row reads the body, whose first zero tells which of two orders it is read in.
		as, i := d.alias(), d.from("select k, g, 1 as one, iif(k in (1, 3), 0.0, -0.0) as v from "+d.from(d.pick("select k, g, v, z from m", in)).text+" order by g desc, k"+d.pick("", " desc")+", v limit 9")
		return "select min(v) as a, max(v) as b, count(*) as n from " + d.from(i.names("select %vg as g, "+d.pick("max", "min")+"(%vv) as v from m as "+as+" left join "+i.text+" on %vone = "+as+".k where "+as+".k = 1 group by %vg order by %vg limit "+d.pick("1", "9"))).text
	case 4, 5:
		i := d.from("select k, g, v, z from " + d.from(ordered).text + " union all " + d.pick("select 1, 1, 1, -0.0", "select 7, 2, 1, 0.0", "select k, g, v, z from m"))
		return zeros(settled + i.text + " group by " + i.names(d.pick("%v"+order, "%v"+order, "%v"+order+", %vg")))
	case 6, 15:
		// The first row of m can be in the second arm alone, so that a zero shows whether the arms come one after the other.
		a, i := d.alias(), d.from("select k, g, v, z from m"+d.pick("", " where k < 5", " where k > 2", " where k > 2")+d.pick(" union all select k, g, -v, -z from m", " union all select k, g, v, z from p", " union all select 1, 1, 9223372036854775807, -0.0"))
		body := "select distinct " + i.names(d.pick("%vz as z, %vv as v", "%vv as v, %vz as z", a+".g as g, %vv as v, %vz as z")+" from m as "+a+" join "+i.text+" on %vk = "+a+".k")
		return d.pick("select sum(v) as s from ", "select max(v * 0.0) as a from ", "select min(v * -0.0) as a, max(v * -0.0) as b from ", "select min(z) as a, max(z) as b from ") + d.from(body).text
	}
	i := d.from(in)
	return zeros("select max(z) as z, " + d.pick("count(*) over () as n", "count(*) over () as n", "count(*) over () as n", "max(g) as n") + " from " + i.text + i.names(" group by "+d.pick("%vg, %vk", "%vv, %vk", "%vk, %vv")) + d.pick(" union ", " union ", " union ", " union all ") + "select 5.0, 1 order by " + d.pick("1 desc, 2", "2 desc, 1", "1, 2 desc", "1 desc, 2 desc") + " limit 9")
}

// top is a select over a chain that shows the order of its rows.
func (d *bodyChainDraw) top() string {
	i := d.from(d.chain(1 + d.r.IntN(3)))
	from := " from " + i.text
	switch d.r.IntN(6) {
	case 0:
		// The groups of an arm of the statement itself, with as many terms as its ORDER BY.
		return "select max(z) as z, " + d.pick("1 as n", "count(*) over () as n", "max(g) as n") + from + i.names(" group by "+d.pick("%vg, %vk", "%vv, %vk", "%vk, %vv")) + d.pick(" union ", " union ", " union ", " union all ") + "select 5.0, 1 order by 1" + d.pick(" desc", "") + ", 2" + d.pick("", " desc")
	case 1:
		return "select g, " + d.pick("sum(v) as s", "min(z) as a, max(z) as b") + from + " group by g"
	case 2:
		return d.pick("select distinct z"+from, "select z, count(*) as n"+from+" group by z", "select z"+from+" union select 2.0")
	}
	return "select " + d.pick("sum(v) as s", "sum(v) as s, count(*) as n", "min(z) as a, max(z) as b", "min(z) as a, max(z) as b", "sum(z"+callOrder(d.pick, "z", "k", "g", "v")+") as s, avg(z"+callOrder(d.pick, "z", "k", "g", "v")+") as a", "sum(z"+callOrder(d.pick, "z", "k", "g", "v")+") as s") + from
}

// insert of the rows of a chain into d.
func (d *bodyChainDraw) insert() string {
	from := " from " + d.from(d.chain(1+d.r.IntN(2))).text
	switch d.r.IntN(7) {
	case 4, 5, 6:
		// Rows with one key, which a zero alone can tell apart.
		i := d.from("select 1 as k, " + d.pick("1", "1", "v") + " as v, z from " + d.from(d.pick("select k, g, v, z from m", "select k, g, v, z from m where z <= 0.0", d.chain(0))).text + " union all select 8, 1, 1.0")
		return "insert into d select k, v, z from " + i.text + " where true order by k, v, z on conflict (k) do " + d.pick("nothing", "nothing", "update set z = excluded.z")
	case 0:
		return "insert into d select 1, sum(v), max(z)" + from
	case 1:
		return "insert into d select k, v, z" + from + " order by k, v, z, g" + d.pick("", " on conflict (k) do nothing", " on conflict (k) do update set z = excluded.z")
	case 2:
		return "insert into d select g, max(v), min(z)" + from + " where true group by g on conflict (k) do update set z = excluded.z, v = excluded.v"
	}
	return "insert into d select k, v, z" + from + " union select 9, 1, 0.0" + d.pick(" order by 1, 2, 3", " order by 1, 2, 3", " order by 2 desc, 3, 1", "") + d.pick("", " on conflict (k) do nothing", " on conflict (k) do update set z = excluded.z")
}

// cascading is an upsert of the parents, most of them in an order that decides which of two rows that meet comes last, whose DO UPDATE changes the children at times, of the rows of a select that can read them.
func (d *bodyChainDraw) cascading() string {
	table := d.pick("children", "children", "children", "parents", "m")
	u := map[string]string{"m": "g"}[table]
	if u == "" {
		u = "u"
	}
	from := " from " + d.pick(table, d.from("select k, "+u+", z from "+table).text)
	last := "select max(k), max(" + u + ") + 20, max(z)" + from
	if d.r.IntN(3) == 0 {
		last = "select 2, count(*) + 40, min(z)" + from + " where " + u + d.pick(" > 9", " < 9", " = 1")
	}
	switch d.r.IntN(6) {
	case 0:
		last = "select max(k), max(g) + 20, max(z) from m where " + d.pick("k in (select k from "+table+")", "exists (select 1 from "+table+" as e where e.k = m.k)")
	case 1:
		as := d.alias()
		last = "select max(m.k), max(m.g) + 20, max(m.z) from m join " + table + " as " + as + " on " + as + ".k = m.k"
	}
	return "insert into parents select 1, " + d.pick("11", "12") + ", " + d.pick("0.0", "0.0", "0.0", "0.0", "0.0", "-0.0") + d.pick(" union ", " union ", " union all ") + last + map[bool]string{true: "", false: " where true"}[strings.Contains(last, " where ")] +
		d.pick(" order by 1, 2, 3", " order by 1, 2, 3", " order by 1, 2, 3", "") + " on conflict (k) do update set " + d.pick("u = excluded.u", "u = excluded.u", "u = excluded.u, z = excluded.z", "z = excluded.z")
}

// BodyChainForm names what the statement s of [Profile.BodyChains] is, with the number of the bodies in one another, or is "" for another write.
func BodyChainForm(s stmt.Statement) string {
	form, sel := "select", (*stmt.Select)(nil)
	switch s := s.(type) {
	case *stmt.Select:
		sel = s
	case *stmt.Insert:
		if form, sel = "insert", s.Select; s.Table.Value == "parents" && sel != nil {
			return "insert of the parents"
		}
	}
	if sel == nil {
		return ""
	}
	depth := bodiesIn(sel)
	if depth == 0 {
		return "read"
	}
	if depth > 5 {
		return form + " over more bodies"
	}
	return fmt.Sprintf("%v over %v bodies", form, depth)
}

// bodiesIn gives how many bodies of s stand in one another at most, where the arms of a compound are no body.
func bodiesIn(s *stmt.Select) int {
	most := 0
	for _, b := range s.Bodies() {
		if b == nil {
			continue
		}
		n := bodiesIn(b.Select)
		for _, a := range b.Arms {
			n = max(n, bodiesIn(a.Select))
		}
		if !s.Compound {
			n++
		}
		most = max(most, n)
	}
	return most
}

// BodiesTied is the name of a refusal of [BodiesTiedRefusals].
const BodiesTied = "LIMIT over a CTE or a subquery in FROM whose rows can tie in the ORDER BY"

// BodiesTiedRefusals gives each message with which s4ql may refuse the statement s since the ORDER BY of a LIMIT over the rows of a body
// does not tell them apart. These are all that a refusal can be, and not all of them are due: [PlanBody] knows which are, for
// a select that it holds.
func BodiesTiedRefusals(s stmt.Statement) []string {
	var refusals []string
	seen := map[*stmt.Body]bool{}
	var read func(q *stmt.Select)
	read = func(q *stmt.Select) {
		for _, b := range q.Bodies() {
			if b == nil {
				continue
			}
			if q.Limited() && !q.Compound {
				refusals = append(refusals, fmt.Sprintf("s4ql: not supported: %v (at offset %v)", BodiesTied, q.Limit.Span.Start))
			}
			if seen[b] {
				continue
			}
			seen[b] = true
			read(b.Select)
			for _, a := range b.Arms {
				read(a.Select)
			}
		}
	}
	for _, q := range selectsOf(s) {
		read(q)
	}
	return refusals
}
