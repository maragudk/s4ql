package engine_test

import (
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

func TestEngine_joinedBody(t *testing.T) {
	d := distinctDuo(t, 0)
	each := func(t *testing.T, srcs ...string) {
		d.t = t
		for _, src := range srcs {
			d.draws(strings.LastIndex(src, "order by") > strings.LastIndex(src, ")"), src)
		}
	}

	t.Run("should give the rows of SQLite over a body that is merged into the join", func(t *testing.T) {
		each(t,
			"with x as (select k, a from p where a = 1) select x.k, c.v from x join c on c.p = x.k",
			"select p.k, x.v from p left join (select p, v from c where v = 'x' or v is null) as x on x.p = p.k",
			"with x as (select k, a from p where a = 1 and s = 'x') select x.k, c.v from x left join c on c.p = x.k where v is null or x.k > 1",
			"select * from p join (select v, p from c) as x on x.p = p.k",
			"with x as (select k, p from c where v = 'x') select x.k, y.k from x join x as y on y.p = x.p",
			"select p.k from p join (select p, v = 'x' as big from c) as x on x.p = p.k where x.big = 1",
			"with x as (select p, lower(v) as l from c) select x.l, max(p.k) from p join x on x.p = p.k group by x.l order by x.l",
			"with x as (select k, a from p), y as (select k as j, a as b from x where a > 0) select y.*, c.v from c join y on y.j = c.p",
			"with x(q, w) as (select k, p from c where v = 'x') select q, w, p.k from p join x on w = p.k",
			"with p as (select k, a from p) select p.k, c.k from p join c on c.p = p.k order by c.k desc, p.k limit 3",
			"select a.k, b.k from (select k, a from p) as a cross join (select k from c) as b on b.k = a.k",
		)
	})

	t.Run("should need no equality for a body that has one row, also one over another", func(t *testing.T) {
		each(t,
			"select p.k, n from p join (select n from (select max(k) as m, count(*) as n from c) as y) as x on 1 = 1",
			"select p.k, x.n from p left join (select n + 1 as n from (select count(*) as n from c) as y where n > 1) as x on x.n > p.k",
			"select p.k, x.k from p join (select k from (select k from c order by k limit 1) as y) as x on x.k <> p.k",
		)
	})

	t.Run("should give the rows of SQLite over a body that is computed once, on either side of a join", func(t *testing.T) {
		each(t,
			"with x as (select p, count(*) as n from c group by p) select p.k, p.a, n from p join x on x.p = p.k",
			"with x as (select p, count(*) as n from c group by p) select x.n, max(x.p) from x join p on p.k = x.p group by x.n having x.n > 1",
			"select p.k, x.n from p left join (select p, count(*) as n from c group by p) as x on x.p = p.k",
			"select p.k, x.n from (select p, count(*) as n from c group by p) as x left join p on p.k = x.p and x.n > 1",
			"select p.k, x.p from p join (select p from c union select k from c) as x on x.p = p.k",
			"with x as (select k, p from c union all select k, a from p) select p.k, x.p from p left join x on x.k = p.k",
			"with x as (select distinct p, v from c) select p.k, x.v from p join x on x.p = p.k order by p.k, x.p, x.v limit 3",
			"select p.k, x.k from p left join (select k, p from c order by k limit 2) as x on x.p = p.k",
			"with x as (select p, count(*) as n from c group by p), y as (select a, count(*) as m from p group by a) select x.p, x.n, y.m from x join y on y.a = x.p",
			"with x as (select a, count(*) as n from p group by a) select x.a, c.k, one.n from x join one on one.n = x.a left join c on c.p = x.n order by x.a, one.n, c.k limit 5",
			"select x.r, p.k from p join (select r, count(*) as n from p group by r) as x on x.r = p.r",
			"select x.b, p.k from p join (select b, count(*) as n from p group by b) as x on x.b = p.b",
			"select distinct x.n from p join (select p, count(*) as n from c group by p) as x on x.p = p.k order by x.n",
			"select row_number() over (order by p.k, x.p), p.k from p join (select p, count(*) as n from c group by p) as x on x.p = p.k",
			"with x as (select p, count(*) as n from c group by p) select n from x union all select k from p join x on x.p = p.k",
			"select x.k from p join (select k, p from c order by k desc limit 4) as x on x.p = p.k and x.p = 1",
			// Two equal rows of a UNION ALL give the rows of the tables after it twice.
			"with u as (select 1 as a union all select 1), x as (select a, row_number() over (order by a) as rn from u) select x.rn from p join x on x.a = p.k order by p.k, x.a, x.rn desc limit 1",
			// The first number tells the equal rows apart, so an order needs no other.
			"with u as (select 1 as a union all select 1), x as (select a, row_number() over (order by a) as rn from u), y as (select *, row_number() over (order by a, rn) as r2 from x) select p.k, y.a, y.rn, y.r2 from p join y on y.a = p.k order by p.k, y.a, y.rn limit 1",
			"with u as (select 1 as a union all select 1), x as (select a, row_number() over (order by a) as rn, row_number() over (order by a desc) as r2 from u) select p.k, x.a, x.rn from p join x on x.a = p.k order by p.k, x.a, x.rn limit 1",
			"select c.k from p join (select 1 as a union all select 1) as x on x.a = p.k join c on c.p = p.k order by p.k, x.a, c.k limit 3",
			"select c.k from p join (select a from (select 1 as a union all select 1) as y) as x on x.a = p.k join c on c.p = p.k order by p.k, x.a, c.k limit 3",
			"select c.k from p join (select 1 as a union all select 1 union select 1) as x on x.a = p.k join c on c.p = p.k order by p.k, x.a, c.k limit 3",
			// SQLite names the column by its number.
			"with y as (select k, coalesce(v, '-') as \"true\" from c where k > 100), x as (select k, column2 from y) select p.k, x.column2 from p left join x on x.k = p.k",
			"select x.k from p join (select k, p from c order by k desc limit 4) as x on x.p = p.k and x.p = p.a",
			"select p.k, x.g from p left join (select k, coalesce(v, '-') as g from c) as x on x.k = p.k",
			"select p.k, x.g from p left join (select k, 1 as g from c) as x on x.k = p.k",
			"with y as (select p, coalesce(v, '-') as g from c), x as (select p as q, g from y) select p.k, x.g from p left join x on x.q = p.k",
		)
	})

	t.Run("should join the first row of each partition to its parent, which numbers the rows before the join", func(t *testing.T) {
		each(t,
			"with x as (select k, p, row_number() over (partition by p order by k desc) as rn from c) select p.k, x.k from p join x on x.p = p.k where x.rn = 1",
			"with x as (select k, p, row_number() over (partition by p order by k desc) as rn from c) select p.k, x.k from p left join x on x.p = p.k and x.rn = 1 order by p.k",
			"with x as (select k, p, row_number() over (partition by p order by k desc) as rn from c), y as (select k, p from x where rn = 1) select p.k, y.k from p left join y on y.p = p.k",
			"with x as (select k, p, count(*) over () as n from c) select p.k, x.k, x.n from p join x on x.p = p.k where p.a = 1",
			"with x as (select k, a, row_number() over (partition by a order by k) as rn from p) select x.k, c.v from x join c on c.p = x.k where x.rn = 1",
		)
	})

	t.Run("should read a body that joins bodies, with the constants and the tests that they compute", func(t *testing.T) {
		each(t,
			"select z.k, z.n from (select p.k, x.n from p join (select p, count(*) as n from c group by p) as x on x.p = p.k) as z",
			"select z.k, z.n + 1 from (select p.k, x.n, x.p from p left join (select p, count(*) as n from c group by p) as x on x.p = p.k join (select 1 as o) as y on 1 = 1) as z where z.k > 1 order by z.n, z.k, z.p limit 2",
			"with y as (select p.k, x.o from p join (select p, 1 as o from c) as x on x.p = p.k) select y.k, y.o + 1 from y where y.o = 1",
			"with y as (select p.k, x.o from p join (select p, 1 as o from c) as x on x.p = p.k) select sum(y.o), count(*) from y",
			"with y as (select p.k, x.o from p join (select p, 1 as o from c) as x on x.p = p.k) select distinct y.o from y",
			"with y as (select * from p join (select p, 1 as o from c) as x on x.p = p.k) select k, o + 1 from y order by o, k",
			"with y as (select p.k, x.big from p join (select p, k > 3 as big from c) as x on x.p = p.k) select y.k from y where y.big = 1",
			"with y as (select x.k, x.big from (select k, k > 1 as big from p) as x join c on c.p = x.k) select y.k from y where y.big = 1",
			"with x as (select p, count(*) as n from c group by p), y as (select p.k, x.n from p join x on x.p = p.k) select y.k, x.n, y.n from y join x on x.p = y.k",
			"with z as (select p.k, x.m from p left join (select max(k) as m from c) as x on x.m > p.k) select distinct z.k, z.m from z order by z.k limit 2",
			"select distinct p.k, x.m from p left join (select max(k) as m from c) as x on x.m > p.k order by p.k limit 2",
			"with x as (select k, a + 1 as n from p), y as (select x.k, x.n from x join c on c.p = x.k) select a.k, a.n, b.n from y as a join y as b on b.k = a.k",
		)
	})

	t.Run("should join a body of one row without a condition that finds it", func(t *testing.T) {
		each(t,
			"with x as (select count(*) as n from p) select p.k, x.n from p join x on 1 = 1",
			"with x as (select count(*) as n from p) select p.k, x.n from p left join x on x.n > p.k",
			"select p.k, x.k from p join (select k, p from c order by k limit 1) as x on x.k < p.k order by p.k, x.k limit 2",
			"select p.k, x.o from p join (select 1 as o) as x on x.o < p.k",
		)
	})

	t.Run("should give the unmatched rows of a left join once, with NULL for each column of the body", func(t *testing.T) {
		each(t,
			"select p.k, x.* from p left join (select k, p, v from c where k > 100) as x on x.p = p.k order by p.k",
			"select p.k, x.* from p left join (select p, count(*) as n from c where k > 100 group by p) as x on x.p = p.k order by p.k",
			"select p.k, x.k from p left join (select k, p, v from c where v = 'x') as x on x.p = p.k where x.k is null order by p.k",
			"select p.k from p left join (select k, p, v from c order by k limit 3) as x on x.p = p.k and x.v = 'x' and p.a = 1 order by p.k",
			"select p.k, y.k, x.n from p left join c as y on y.p = p.k left join (select p, count(*) as n from c group by p) as x on x.p = y.k",
		)
	})

	t.Run("should run a correlated subquery for each row of the join, and one of a body for each row of the body", func(t *testing.T) {
		each(t,
			"select p.k, x.k from p join (select k, p from c where exists (select 1 from p as o where o.k = c.p)) as x on x.p = p.k",
			"with x as (select k, p, (select max(o.k) from p as o where o.k = c.p) as m from c) select p.k, x.m from p left join x on x.p = p.k",
			"select x.k, p.a from (select k, p from c where p in (select o.k from p as o where o.k = c.p)) as x join p on p.k = x.p where exists (select 1 from c as d where d.p = p.k and d.k > x.k)",
			"with x as (select k, p from c where exists (select 1 from p as o where o.k = c.p)) select a.k, b.p from x as a left join (select * from x where k > 1) as b on b.k = a.k",
			"select p.k, x.k from p join (select k, p from c) as x on x.p = p.k where not exists (select 1 from c as o where o.p = x.k)",
			// The subquery names a column by the name that the body gives it, or one that only the table of the body hides.
			"select p.k from p join (select k as i, p as j from c) as x on x.j = p.k where exists (select 1 from c as o where o.p = i)",
			"select p.k from p join (select p as j from c) as x on x.j = p.k where exists (select 1 from one where one.n = p.a and k > 1)",
			"select p.k, (select count(*) from c as o where o.p = x.p) from p left join (select k, p from c) as x on x.p = p.k",
			"with x as (select * from c) select p.k, x.k from p left join x on x.p = p.k and x.k in (select o.k from c as o where o.p = p.k)",
			"select p.k, x.n from p join (select p, count(*) as n from c group by p) as x on x.p = p.k where x.n > (select count(*) from c as d where d.p = p.k and d.k > 1)",
			"select p.a, count(*) from p join (select k, p from c) as x on x.p = p.k where exists (select 1 from c as d where d.p = x.p) group by p.a",
			"with x as (select k, (select max(v) from c) as m from p) select x.m, c.k from c join x on c.p = x.k where x.m > 'a' order by x.m, c.k",
			// A select without FROM has subqueries too, and no column that one could name.
			"select p.k, x.m from p join (select (select max(k) from c) as m) as x on x.m = p.k",
			"with x as (select (select max(k) from c) as m) select a.m, b.m from x as a left join x as b on b.m = a.m",
			"with x as (select exists (select 1 from c) as e) select e from x",
			"select exists (select 1 from c) union all select 0",
		)
	})

	t.Run("should keep the names of the text, and look them up as SQLite does", func(t *testing.T) {
		each(t,
			"with x as (select k, a from p), y as (select x.k, c.v from x join c on c.p = x.k) select * from y",
			"select * from (select k as \"a b\", p from c) as x join p on p.k = x.p where x.\"a b\" > 1",
			"select count(*) from p join (select v, count(*) as n from c group by v) on v = s",
			"select p.k, v from p left join (select k as q, p as w, v from c where v = 'x') on w = p.k where a = 1 order by q, p.k",
			"select q, i, one.* from (select k as q, a as w from p) join (select k as i, p as j from c where k > 1) on j = q join one on n = w where i > 1",
			"select k from (select b as q, count(*) as n from p group by b) join one on n = q",
			"select * from (select K, a + 1, a as \"true\" from p) as x join c on c.p = x.k",
			"with x as (select k, p from c), y as (select k as p, count(*) as k from x group by k) select x.k, y.* from x join y on y.p = x.k",
		)
		for _, src := range []string{
			"select p.k, nope.k from p join (select k from c) as x on x.k = p.k",
			"select p.k from p join (select nope from c) as x on x.k = p.k",
			"select p.k from p join (select k from nope) as x on x.k = p.k join nope2 on nope2.k = 1",
			"select k from p join (select k from c) as x on x.k = p.k",
			"select p.k from p join (select k from c where c.p = p.k) as x on x.k = p.k",
			"select p.k from p join (select k from c) as x on x.j = p.k",
			"with x as (select k from y), y as (select k from x) select p.k from p join x on x.k = p.k",
			"with x(a, b) as (select k from c) select p.k from p join x on x.a = p.k",
		} {
			got, want := d.i.query(src), d.o.run(t, src)
			is.True(t, want.err != "", src)
			is.Equal(t, want.String(), got.String(), src)
		}
	})
}

// joinedLines is a table of values that sort unlike their keys, and a parent that finds them.
func joinedLines(t *testing.T) *duo {
	d, _ := joinedEvents(t)
	return d
}

// joinedEvents is [joinedLines] with a function that runs a statement and gives the attributes of its event.
func joinedEvents(t *testing.T) (*duo, func(src string) map[string]string) {
	t.Helper()
	h := &events{}
	d := &duo{t: t, i: newInstance(t, engine.Options{Logger: slog.New(h)}), o: newOracle(t)}
	for _, src := range []string{
		"create table g (k int primary key, a int, s text) strict, without rowid",
		"create table l (k int primary key, g int, n int, s text) strict, without rowid",
		"create index l_g on l (g, n desc)",
		"insert into g values (1, 7, 'a'), (2, 8, 'b'), (3, 9, null)",
		"insert into l values (1, 2, 5, 'x'), (2, 1, 4, 'y'), (3, 2, 9, 'x'), (4, 1, 6, 'z'), (5, 2, 7, null)",
	} {
		d.run(src).ok()
	}
	return d, func(src string) map[string]string {
		t.Helper()
		got := d.i.query(src)
		is.Equal(t, "", got.err, src+": "+got.message)
		event, _ := h.last(t)
		return event
	}
}

func TestEngine_joinedBodyOrder(t *testing.T) {
	orders := func(d *duo, src string) []string {
		var all []string
		for _, draw := range joinDraws {
			d.i.e.SetSeed(draw.seed)
			got := d.i.query(src)
			is.Equal(d.t, "", got.err, src+": "+got.message)
			all = append(all, strings.Join(got.rows, " "))
		}
		slices.Sort(all)
		return slices.Compact(all)
	}

	t.Run("should keep the order of a body for each row of the table before it, which has a draw of its own", func(t *testing.T) {
		d := joinedLines(t)
		got := orders(d, "with x as (select k, g, n from l order by n desc, k limit 5) select g.k, x.n from g join x on x.g = g.k")
		is.EqualSlice(t, []string{"1,6 1,4 2,9 2,7 2,5", "2,9 2,7 2,5 1,6 1,4"}, got)
	})

	t.Run("should keep the order of a body that the join reads first", func(t *testing.T) {
		d := joinedLines(t)
		got := orders(d, "with x as (select k, g, n from l order by n desc, k limit 5) select x.n, g.k from x join g on g.k = x.g")
		is.EqualSlice(t, []string{"9,2 7,2 6,1 5,2 4,1"}, got)
	})

	t.Run("should keep the order of the loops for pairs that tie in the ORDER BY", func(t *testing.T) {
		d := joinedLines(t)
		got := orders(d, "with x as (select k, g, n from l order by n desc, k limit 5) select g.k, x.n, g.k > 5 as late from g join x on x.g = g.k order by late")
		is.EqualSlice(t, []string{"1,6,0 1,4,0 2,9,0 2,7,0 2,5,0", "2,9,0 2,7,0 2,5,0 1,6,0 1,4,0"}, got)
	})

	t.Run("should sort the rows of a table after the equal rows of a UNION ALL, unless a number tells those apart", func(t *testing.T) {
		d, run := joinedEvents(t)
		const u = "with u as (select 1 as a union all select 1), x as (select a, row_number() over (order by a) as rn from u) "
		for src, order := range map[string]string{
			"with u as (select 1 as a union all select 1) select l.k from g join u on u.a = g.k join l on l.k = g.k order by g.k, u.a, l.k": "sorted",
			u + "select l.k from g join x on x.a = g.k and x.rn = 1 join l on l.k = g.k order by g.k, x.a, x.rn, l.k":                       "delivered",
		} {
			d.draws(true, src)
			is.Equal(t, order, run(src)["statement.order"], src)
		}
	})

	t.Run("should limit the rows of the body before the join, and those of the join after it", func(t *testing.T) {
		d := joinedLines(t)
		d.draws(true, "with x as (select k, g from l order by k limit 2) select g.k, x.k from g join x on x.g = g.k order by g.k, x.k")
		d.draws(true, "with x as (select k, g from l order by k limit 3) select g.k, x.k from g join x on x.g = g.k order by g.k desc, x.k desc limit 2")
		d.draws(true, "with x as (select k, g from l where k > 1) select g.k, x.k from g join x on x.g = g.k order by g.k desc, x.k desc limit 2")
	})
}

func TestEngine_joinedBodyErrors(t *testing.T) {
	// fails runs src, which the engine must refuse to go on with after the rows given, with the error at the first at.
	fails := func(d *duo, src, what, at string, rows ...string) {
		d.t.Helper()
		got := d.i.query(src)
		is.Equal(d.t, fmt.Sprintf("s4ql: %v (at offset %v)", what, strings.Index(src, at)), got.message, src)
		is.EqualSlice(d.t, rows, got.before, src)
	}
	const big = "9223372036854775807"

	t.Run("should give the error of a body that is held before the first row, whatever the table before it holds", func(t *testing.T) {
		d := joinedLines(t)
		fails(d, "with x as (select k, g, n + "+big+" as m from l order by k limit 5) select g.k, x.m from g join x on x.g = g.k", "integer overflow in +", "n + ")
		fails(d, "with x as (select g, max(n + "+big+") as m from l group by g) select g.k from g join x on x.g = g.k where g.k > 100", "integer overflow in +", "n + ")
		fails(d, "with x as (select g, max(n / (n - n)) as m from l group by g) select g.k from g left join x on x.g = g.k and 1 = 0", "division by zero in /", "n / ")
	})

	t.Run("should give the error of a body that the join reads first after the rows before it", func(t *testing.T) {
		d := joinedLines(t)
		fails(d, "with x as (select k, g, 6 / (n - 6) as m from l order by k limit 5) select x.k, g.k from x join g on g.k = x.g", "division by zero in /", "6 / ", "1,2", "2,1", "3,2")
		fails(d, "with x as (select k, g, 6 / (n - 6) as m from l order by k limit 5) select x.k, g.k from x join g on g.k = x.g order by x.k desc", "division by zero in /", "6 / ")
	})

	t.Run("should compute a body only for a join that reads rows, but one that several places read always, as SQLite does", func(t *testing.T) {
		d := joinedLines(t)
		const x = "with x as (select g, sum(" + big + ") as m from l group by g) "
		for _, src := range []string{
			x + "select g.k from g join x on x.g = g.k where 1 = 0",
			x + "select g.k from g join x on x.g = g.k and 'a' = 'b'",
			x + "select g.k from g left join x on x.g = g.k order by g.k, x.g limit 0",
			x + "select x.m from x join g on g.k = x.g where 2 < 1",
		} {
			is.Equal(t, "", d.o.run(t, src).err, src)
			d.draws(false, src)
		}
		for _, src := range []string{
			x + "select y.m from x join x as y on x.g = y.g where 1 = 0",
			x + "select y.m from x join x as y on x.g = y.g order by x.g, y.g limit 0",
			x + "select y.g, count(*) from x join x as y on x.g = y.g group by y.g having 1 = 0",
			x + "select count(*) from x join x as y on x.g = y.g having 1 = 0",
			"with x as (select sum(" + big + ") as m from l) select g.k, x.m from g left join x on x.m = g.k and 2 < 1",
			x + "select x.m from x where 2 < 1 union all select y.m from g join x as y on y.g = g.k where 1 = 0",
		} {
			is.Equal(t, "1/1: integer overflow", d.o.run(t, src).err, src)
			d.draws(false, src)
		}
	})

	t.Run("should give the error of a body that several places read at the first of them, before the rows of a later arm", func(t *testing.T) {
		d := joinedLines(t)
		const src = "with x as (select g, sum(" + big + ") as m from l group by g) select x.m from x where 2 < 1 union all select k from g union all select y.m from g join x as y on y.g = g.k where 1 = 0"
		o := d.o.run(t, src)
		is.Equal(t, "1/1: integer overflow", o.err)
		is.Equal(t, 0, len(o.rows))
		got := d.i.query(src)
		is.Equal(t, "integer overflow", got.message)
		is.Equal(t, 0, len(got.before))
	})

	t.Run("should group by a zero of either sign beside max and min of a value that bodies without a left join double twelve times", func(t *testing.T) {
		d := newDuo(t, 0, "create table t (k int primary key, r real not null) strict, without rowid", "insert into t values (1, 0.0), (2, -0.0), (3, 1.0)",
			"create table u (k int primary key) strict, without rowid", "insert into u values (1), (2), (3)")
		x := "select k, r, k as v from t"
		for n := range 12 {
			x = fmt.Sprintf("select a.k as k, a.r as r, a.v + a.v as v from (%v) as a join u as w%v on w%v.k = a.k", x, n, n)
		}
		d.run("select x.r, max(x.v), min(x.v) from (" + x + ") as x join u on u.k = x.k group by x.r").ok()
	})

	t.Run("should give SQLite's error for a star over two bodies of one name, and refuse one over a table and a body", func(t *testing.T) {
		d := joinedLines(t)
		for _, src := range []string{
			"with x as (select g, count(*) as c from l group by g) select * from x join x on x.g = x.g",
			"select 1, x.* from (select g from l) as x join (select g from l) as x on 1 = 1",
			"select x.g from l as x join (select g from l) as x on 1 = 1",
			"select x.* from g as x join l as x on 1 = 1 join (select g from l) as y on 1 = 1",
		} {
			se := d.o.prepare(t, src)
			is.True(t, se != nil, src)
			got := d.i.query(src)
			is.Equal(t, sqliteAnswer(t, se).err, got.err, src)
			is.Equal(t, se.Offset, got.offset, src)
		}
		for _, src := range []string{
			"select * from g as x join (select k, n from l) as x on 1 = 1",
			"select g.k, x.* from g join (select k, n from l) as x on 1 = 1 join l as x on 1 = 1",
		} {
			is.True(t, d.o.prepare(t, src) == nil, src)
			fails(d, src, "not supported: * over a table and a CTE or a subquery in FROM that are both named x", "*")
		}
		d.draws(false, "select * from g as x join (select k, n from l) as y on y.k = x.k")
	})

	t.Run("should compute a value of a merged body only where the join names it, after the conditions of the body", func(t *testing.T) {
		d := joinedLines(t)
		d.draws(false, "with x as (select k, g, n + "+big+" as m from l) select g.k, x.k from g join x on x.g = g.k")
		fails(d, "with x as (select k, g, 6 / (n - 6) as m from l where n > 5) select g.k, x.m from g join x on x.g = g.k where g.k = 1", "division by zero in /", "6 / ")
		d.draws(false, "with x as (select k, g, 6 / (n - 6) as m from l where n <> 6) select g.k, x.m from g join x on x.g = g.k")
	})
}

func TestEngine_joinedBodyOnce(t *testing.T) {
	const twice = "with x as (select g, count(*) as c, max(n) as m from l group by g) select x.g, x.c, y.m, z.c from x join x as y on y.g = x.g left join x as z on z.g = y.c"

	t.Run("should read the table of a common table expression that a statement reads in several places once", func(t *testing.T) {
		d, record := joinedEvents(t)
		d.i.e.SetSortBuffer(sortBuffers[0])
		d.draws(false, twice)
		event := record(twice)
		is.Equal(t, "materialized", event["statement.bodies"])
		is.Equal(t, "2", event["statement.bodies.held_rows"])
		is.Equal(t, "false", event["statement.bodies.spilled"])
	})

	t.Run("should count the rows of a compound that two bodies read, and not those of its arms", func(t *testing.T) {
		d, record := joinedEvents(t)
		const src = "with x as (select k, g + 1 as h from l where k < 4 union all select k, a + 1 from g where k < 3) select y.k, z.h from (select k, h from x where h > 2) as y join (select k, h from x where k > 1) as z on z.k = y.k"
		d.draws(false, src)
		event := record(src)
		is.Equal(t, "materialized,streamed,materialized", event["statement.bodies"])
		// The five rows of the compound, once, and the three that the second body holds of them.
		is.Equal(t, "8", event["statement.bodies.held_rows"])
	})

	t.Run("should leave the name of a materialized subquery without an alias empty in the event", func(t *testing.T) {
		d, record := joinedEvents(t)
		const src = "select g.k, m from g join (select g as p, count(*) as m from l group by g) on p = g.k join (select 1 as one) on 1 = 1"
		d.draws(false, src)
		is.Equal(t, ",", record(src)["statement.join.table"])
	})

	t.Run("should not merge a common table expression that several places read and that computes", func(t *testing.T) {
		d, record := joinedEvents(t)
		for src, want := range map[string]string{
			"with x as (select k, g from l where n > 4) select x.k, y.k from x join x as y on y.g = x.g":                                                      "merged,merged",
			"with x as (select k, g from l where n + 1 > 5) select x.k, y.k from x join x as y on y.g = x.g":                                                  "materialized",
			"with x as (select k, g, n + 1 as m from l) select x.k, y.m from x join x as y on y.g = x.g":                                                      "materialized",
			"with x as (select k, g, n + 1 as m from l) select g.k, x.m from g join x on x.g = g.k":                                                           "merged",
			"with x as (select k, g, n + 1 as m from l) select g.k, x.m from g left join x on x.g = g.k":                                                      "materialized",
			"with x as (select k, g, n + 1 as m from l) select x.m, g.k from x join g on g.k = x.m":                                                           "streamed",
			"with x as (select g, count(*) as m from l group by g) select x.m, y.m from x join (select g, count(*) as m from l group by g) as y on y.g = x.g": "streamed,materialized",
			"with x as (select * from (select k, g, n + 1 as m from l) as y) select x.k, y.m from x join x as y on y.g = x.g":                                 "merged,materialized",
		} {
			d.draws(false, src)
			is.Equal(t, want, record(src)["statement.bodies"], src)
		}
	})
}

// TestEngine_joinedBodySettled pins that a common table expression that several places read runs forward for all of them where
// one of them settles it, and that [stmttest.BodyJoinModel] says so.
func TestEngine_joinedBodySettled(t *testing.T) {
	const (
		distinct = "with t as (select distinct g from l), "
		inner    = "with t as (select g + 0 as g from (select distinct g from l) as d), "
		union    = "with t as (select g from l where k < 3 union all select g + 0 from l where k > 2), "
		plain    = "with t as (select g from l where k < 3 union all select g from l where k > 2), "
	)
	for _, tc := range []struct {
		src string
		// settled is whether the rows of the statement have one order, whatever the engine draws.
		settled bool
	}{
		{distinct + "x as (select g from t order by g limit 1) select t.g from t left join x on x.g = t.g", true},
		{distinct + "x as (select g from t order by g limit 1) select t.g, x.g from t left join x on x.g = t.g join t as y on y.g = t.g", true},
		{distinct + "x as (select count(*) as g from t) select t.g from t left join x on x.g = t.g", true},
		{distinct + "x as (select g, row_number() over (order by g) as n from t) select t.g from t left join x on x.g = t.g", false},
		// The place that settles it is in a body in a body.
		{distinct + "x as (select g + 1 as h from (select g from t order by g limit 1) as y) select t.g from t left join x on x.h = t.g", true},
		// A place that only gives on the rows is another body.
		{distinct + "x as (select g from t order by g limit 1), y as (select g + 0 as h from t) select y.h from y left join x on x.g = y.h", true},
		// A place in an arm.
		{distinct + "x as (select g from t order by g limit 1), y as (select g + 0 as h from t union all select 9) select y.h from y left join x on x.g = y.h", true},
		// Two that share, one of which reads the other.
		{distinct + "u as (select g + 0 as h from t), x as (select count(*) as h from u) select u.h from u left join x on x.h = u.h left join t on t.g = u.h", true},
		// A body in the shared one.
		{inner + "x as (select count(*) as g from t) select t.g from t left join x on x.g = t.g", true},
		{union + "x as (select g from t order by g limit 1) select t.g from t left join x on x.g = t.g", true},
		{union + "x as (select g, row_number() over (order by g) as n from t) select t.g from t left join x on x.n = t.g", true},
		{"with t as (select g from l union select k from l union all select g from l), x as (select count(*) as g from t) select t.g from t left join x on x.g = t.g", true},
		{"with t as (select g from l union select k from l), x as (select count(*) as g from t) select t.g from t left join x on x.g = t.g", true},
		// The place that settles it merges it, and shares no rows.
		{plain + "x as (select count(*) as g from t) select t.g from t left join x on x.g = t.g", false},
		{plain + "x as (select g from t order by g limit 1) select t.g from t left join x on x.g = t.g", false},
		{plain + "x as (select g, count(*) as n from t group by g) select t.g from t left join x on x.n = t.g", false},
		{plain + "x as (select count(*) as g from t where g > 1) select t.g from t left join x on x.g = t.g", false},
		{plain + "x as (select count(*) as g from (select g from t where g > 1) as y) select t.g from t left join x on x.g = t.g", false},
		{"with t as (select distinct g from l union all select g from l), x as (select count(*) as g from t) select t.g from t left join x on x.g = t.g", false},
		{"with t as (select g from l group by g union all select g from l), x as (select count(*) as g from t) select t.g from t left join x on x.g = t.g", false},
		{plain + "x as (select distinct g from t) select t.g from t left join x on x.g = t.g", false},
		{plain + "x as (select g, row_number() over (order by g) as n from t) select t.g from t left join x on x.n = t.g", false},
		// No place settles it.
		{distinct + "x as (select g + 0 as h from t) select t.g from t left join x on x.h = t.g", false},
		{union + "x as (select g + 0 as h from t) select t.g from t left join x on x.h = t.g", false},
		// It is not shared.
		{"with x as (select g from l order by g, k limit 1) select t.g from (select distinct g from l) as t left join x on x.g = t.g", false},
	} {
		t.Run("should give the rows of "+tc.src, func(t *testing.T) {
			h := &events{}
			d := &duo{t: t, i: newInstance(t, engine.Options{Logger: slog.New(h)}), o: newOracle(t)}
			d.run("create table l (k int primary key, g int, s text) strict, without rowid").ok()
			d.run("insert into l values (1, 3, 'a'), (2, 1, 'b'), (3, 2, 'c'), (4, 1, 'b')").ok()
			s, err := stmt.Check(tc.src)
			is.NotError(t, err)
			orders := map[string]bool{}
			for seed := range uint64(16) {
				d.i.e.SetSeed(seed)
				got := d.i.query(tc.src)
				is.Equal(t, "", got.err, got.message)
				event, _ := h.last(t)
				if !strings.Contains(tc.src, " from t left") && !strings.Contains(tc.src, " join t ") {
					// The model does not count the rows held of a common table expression that only bodies read.
					event = nil
				}
				orders[strings.Join(got.rows, " ")] = true
				modelled := false
				count := func(kind string) { modelled = modelled || kind != rowsAlone }
				is.Equal(t, "", judgeBodyJoin(t, d.o, stmttest.Call{Src: tc.src, Query: true}, s.(*stmt.Select), got, event, nil, count))
				is.True(t, modelled, "the model holds the statement")
			}
			is.Equal(t, tc.settled, len(orders) == 1, fmt.Sprint(orders))
			if tc.settled {
				is.True(t, orders[strings.Join(d.o.runAsWritten(t, tc.src).rows, " ")], "the order is that of SQLite")
			}
		})
	}
}

// TestEngine_joinedGroupsSplit pins that the planted bug joinedGroupsSplit leaves the GROUP BY of a body one that the engine can have:
// no term stands twice in it, and what the plan says of the terms it says of each.
func TestEngine_joinedGroupsSplit(t *testing.T) {
	var options engine.Options
	options.Plant("joinedGroupsSplit")
	i := newInstance(t, options)
	for _, src := range []string{
		"create table l (k int primary key, g int not null, n int not null) strict, without rowid",
		"insert into l values (1, 2, 5), (2, 1, 4), (3, 2, 9)",
	} {
		is.Equal(t, "", i.exec(src).err, src)
	}
	for _, tc := range []struct{ body, want string }{
		{"select g, max(n) as m from l group by g", "3"},
		{"select g, max(n) as m from l group by k, g", "3"},
		{"select g, max(n) as m from l group by g, k", "3"},
		{"select k as g, max(n) as m from l group by k", "3"},
		{"select g, max(n) as m from (select k as p, k as q, g, n from l) as y group by p, q, g", "3"},
		{"select g, max(n) as m from (select g, g as h, n from l) as y group by g, h", "3"},
		{"select g, max(n) as m, count(*) over () as r from (select g, g as h, n from l) as y group by g, h", "3"},
	} {
		t.Run("should give each row a group of its own in "+tc.body, func(t *testing.T) {
			got := i.query("with x as (" + tc.body + ") select count(*), sum(x.m) from x join (select 1 as one) as y on y.one = 1")
			is.Equal(t, "", got.err, got.message)
			is.EqualSlice(t, []string{tc.want + ",18"}, got.rows)
		})
	}
}

func TestEngine_joinedBodyAccess(t *testing.T) {
	t.Run("should read a JSON document in a body and of a column of one, and compute it for the rows of the join alone", func(t *testing.T) {
		d, _ := joinedEvents(t)
		const documents = "with x as (select k, case when k < 3 then '{\"a\":1}' else '[1' end as d from l), y as (select k, cast(d ->> '$.a' as integer) as a from x) "
		for _, src := range []string{
			documents + "select g.k, y.a from g join y on y.k = g.k where g.k < 3",
			documents + "select g.k, cast(x.d ->> '$.a' as integer) as a from g left join x on x.k = g.k and g.k < 3",
			documents + "select g.k from g join y on y.k = g.k",
			documents + "select g.k, y.a from g join y on y.k = g.k",
			documents + "select y.a, count(*) as n from g join y on y.k = g.k where g.k < 3 group by y.a",
			"with j as (select k, case when k > 1 then '{\"a\":' || iif(k = 2, 'null', '5') || '}' end as d from l) select g.k, x.k from g left join (select k, d from j where d ->> '$.a' is null) as x on x.k = g.k",
			"with j as (select k, case when k > 1 then '{\"a\":' || iif(k = 2, 'null', '5') || '}' end as d from l) select g.k, x.k from g join j as x on x.k = g.k and x.d ->> '$.a' is not null",
			"with j as (select k, case when k > 1 then '{\"a\":' || iif(k = 2, 'null', '5') || '}' end as d from l) select x.v, count(*) as n from g join (select k, d -> '$.a' as v from j) as x on x.k = g.k group by x.v",
			"with j as (select k, case when k > 1 then '{\"a\":' || iif(k = 2, 'null', '5') || '}' end as d from l) select g.k, x.v from g join (select k, d -> '$.a' as v from j) as x on x.k = g.k where x.v is null",
			"select g.k, x.n from g join (select max(cast('{\"a\":3}' ->> '$.a' as integer)) as n from l) as x on x.n = g.k",
			"select g.k, x.n from g join (select distinct '{\"a\":3}' -> '$.a' as n from l) as x on x.n = '3'",
		} {
			d.draws(false, src)
		}
	})

	t.Run("should not merge a body with a constant where ORDER BY names a result column beside a star", func(t *testing.T) {
		d, record := joinedEvents(t)
		for _, src := range []string{
			"with z as (select * from g where k < 3) select *, coalesce(z.k, 0) as c from (select k, g, 'x' as v from l) as x join l as y on x.k = y.k left join z on z.k = 2 order by c, x.k, y.k, z.k limit 4",
			"select *, x.k + y.k as c from (select k, 'x' as v from l) as x join l as y on x.k = y.k order by c",
			"select *, x.k + y.k as c from (select k, 'x' as v from l) as x join l as y on x.k = y.k order by 1",
			"select *, k + 1 as c from (select k, 'x' as v from l) as x order by c",
			"select *, k + 1 as c from (select k, 'x' as v from l) as x order by 1",
		} {
			d.draws(false, src)
			event := record(src)
			is.True(t, strings.HasPrefix(event["statement.bodies"], "streamed"), src)
			s, err := stmt.Check(src)
			is.NotError(t, err)
			if joinsBodies(s) {
				is.Equal(t, "", judgeBodyJoin(t, d.o, stmttest.Call{Src: src, Query: true}, s.(*stmt.Select), d.i.query(src), event, nil, nil))
			}
		}
	})

	t.Run("should find the rows of the table of a merged body by a key and those of a held one by its rows", func(t *testing.T) {
		_, record := joinedEvents(t)
		event := record("with x as (select k, g, n from l where n > 4) select g.k, x.n from g join x on x.g = g.k")
		is.Equal(t, "index", event["statement.join.access"])
		is.Equal(t, "l_g", event["statement.join.index"])
		event = record("with x as (select g, count(*) as c from l group by g) select g.k, x.c from g join x on x.g = g.k join l on l.k = x.c")
		is.Equal(t, "materialized,primary_key", event["statement.join.access"])
		is.Equal(t, "2", event["statement.bodies.held_rows"])
	})

	t.Run("should say nothing of held rows for a join without them", func(t *testing.T) {
		_, record := joinedEvents(t)
		event := record("with x as (select g, count(*) as c from l group by g) select x.c, g.k from x join g on g.k = x.g")
		is.Equal(t, "streamed", event["statement.bodies"])
		_, held := event["statement.bodies.held_rows"]
		_, spilled := event["statement.bodies.spilled"]
		is.True(t, !held && !spilled)
	})
}

func TestEngine_joinedBodySpool(t *testing.T) {
	const src = "with x as (select k, g, n from l order by n desc, k limit 200) select g.k, x.n from g join x on x.g = g.k order by g.k, x.n desc, x.k limit 7"
	var values []string
	for k := range 200 {
		values = append(values, fmt.Sprintf("(%v, %v, %v, 'n')", k+10, k%3+1, k*7919%101))
	}

	t.Run("should give the same rows of a body with all of them in a file, and say so", func(t *testing.T) {
		d, record := joinedEvents(t)
		d.run("insert into l values " + strings.Join(values, ", ")).ok()
		for _, buffer := range sortBuffers {
			d.i.e.SetSortBuffer(buffer)
			event := record(src)
			is.Equal(t, fmt.Sprint(buffer == 0), event["statement.bodies.spilled"])
			is.Equal(t, "200", event["statement.bodies.held_rows"])
			d.draws(true, src)
			d.draws(false, "with x as (select g, max(n) as m, count(*) as c from l group by g) select g.k, x.m, y.c from g left join x on x.g = g.k left join x as y on y.m = x.m")
		}
	})

	t.Run("should give the error of the limit before the first row where the rows of a body pass it", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		i.close()
		i.spoolLimit = 3000
		i.open(true, engine.Options{})
		for _, src := range []string{"create table g (k int primary key) strict, without rowid", "create table l (k int primary key, g int, n int, s text) strict, without rowid",
			"insert into g values (1), (2), (3)", "insert into l values " + strings.Join(values, ", ")} {
			is.Equal(t, "", i.exec(src).err)
		}
		_, err := givenRows(t, i, "with x as (select k, g, n from l order by k limit 10) select g.k, x.n from g join x on x.g = g.k")
		is.NotError(t, err)
		rows, err := givenRows(t, i, "with x as (select k, g, n from l order by k limit 200) select g.k, x.n from g join x on x.g = g.k")
		is.Error(t, core.ErrSpoolLimit, err)
		is.Equal(t, 0, len(rows))
	})
}

func TestEngine_joinedBodyTransaction(t *testing.T) {
	t.Run("should read a body and the tables beside it from one state, with the writes of the transaction", func(t *testing.T) {
		d := joinedLines(t)
		const src = "with x as (select g, count(*) as c from l group by g) select g.k, x.c, y.c from g left join x on x.g = g.k left join x as y on y.g = g.k order by g.k"
		is.NotError(t, d.i.c.Begin(t.Context()))
		d.o.run(t, "begin")
		d.run("insert into l values (6, 3, 1, 'n'), (7, 3, 2, 'n')").ok()
		d.run("delete from l where k = 2").ok()
		d.draws(true, src)
		is.NotError(t, d.i.c.Rollback(t.Context()))
		d.o.run(t, "rollback")
		d.draws(true, src)
	})
}

func TestEngine_joinedBodySum(t *testing.T) {
	// SQLite writes the join into each arm of the UNION ALL, so it adds the one number twice before the other, and overflows.
	// s4ql gives the rows of the arms for each row of p, and no sum of them does.
	const join = "select x.a, x.v from p join (select 1 as a, 5000000000000000000 as v union all select 1, -5000000000000000000) as x on x.a = p.a"
	setup := []string{
		"create table p (k int primary key, a int not null) strict, without rowid", "insert into p values (1, 1), (2, 1)",
		"create table one (k int primary key) strict, without rowid", "insert into one values (1)",
	}

	t.Run("should fail for a sum of integers that overflows in the order of SQLite alone", func(t *testing.T) {
		for _, src := range []string{
			"select sum(v) from (JOIN union all select 1, 1)", "with x as (JOIN union all select 1, 1) select sum(v), count(*) from x", "select count(*) from (JOIN union all select 1, 1) having sum(v) <> 0",
			"select sum(v) from (select v, count(*) over () as n from (JOIN))", "select sum(v + 0) from (JOIN union all select 1, 1) where v <> 1", "select sum(coalesce(v, 1)) from (JOIN union all select 1, 1)",
			"select a, sum(v) from (JOIN union all select 2, 1) group by a", "select a, count(*) from (JOIN union all select 2, 1) group by a order by sum(v), a", "select sum(v) from (JOIN union all select 1, 1) union select 3",
			"with x as (JOIN union all select 1, 1), y as (select v from x where a = 1) select sum(v) from y",
		} {
			d := newDuo(t, 0, setup...)
			d.draws(false, strings.ReplaceAll(src, "JOIN", join))
			is.Equal(t, "1/1: integer overflow", d.i.query(strings.ReplaceAll(src, "JOIN", join)).err, src)
		}
		d := newDuo(t, 0, setup...)
		is.Equal(t, "1/1: integer overflow", d.i.exec("insert into one select sum(v) from ("+join+" union all select 1, 1)").err)
	})

	t.Run("should give a sum and an average that no order overflows", func(t *testing.T) {
		for _, src := range []string{
			"select sum(v / 4), sum(-v / 4), count(v) from (JOIN union all select 1, 1)", "select avg(v / 4), min(v), max(v) from (JOIN union all select 1, 1)", "select sum(a), sum(null) from (JOIN union all select 1, 1)",
			"select sum(v) from (JOIN union all select 1, 1) where v < 0 and v > 1",
		} {
			newDuo(t, 0, setup...).draws(false, strings.ReplaceAll(src, "JOIN", join))
		}
	})
}

// TestEngine_joinedBodyDistinct pins that the rows of a DISTINCT over a join with a UNION ALL come in the order of the join, which can be another in
// SQLite, so that what takes them up in order counts them as those of the join.
func TestEngine_joinedBodyDistinct(t *testing.T) {
	setup := []string{
		"create table t (k int primary key, v int not null, w int not null, r real not null, s real not null) strict, without rowid",
		"insert into t values (1, 9223372036854775807, -5, -1e100, 1e16), (2, 3, 1, 1e100, -1e16)",
		"create table one (k int primary key, v int) strict, without rowid",
	}
	const (
		reals = "select x.r from t as p join (select k, r from t union all select k, s from t) as x on x.k = p.k union all select 1.0"
		ints  = "select x.v from t as p join (select k, v from t union all select k, w from t) as x on x.k = p.k union all select 1"
	)

	t.Run("should fail for a sum of integers that overflows in the order of SQLite alone", func(t *testing.T) {
		for _, src := range []string{
			"select sum(v) as s from (select distinct v from (" + ints + "))",
			"with x as (select distinct v from (" + ints + ")) select sum(v), count(*) from x",
			"select sum(v) from (select v, count(*) over () as n from (select distinct v from (" + ints + ")))",
			"select sum(v) from (select distinct v, 1 as one from (select distinct v from (" + ints + ")))",
		} {
			d := newDuo(t, 0, setup...)
			d.draws(false, src)
			is.Equal(t, "1/1: integer overflow", d.i.query(src).err, src)
			is.Equal(t, "1/1: integer overflow", d.i.exec("insert into one select 1, a from (select max(s) as a from (select sum(v) as s from (select distinct v from ("+ints+"))))").err)
		}
	})

	t.Run("should refuse what shows the order of the rows of the DISTINCT, and nothing else", func(t *testing.T) {
		d := newDuo(t, 0, setup...)
		const of = " over a join of a UNION ALL whose order shows"
		for _, c := range []struct{ what, at, src string }{
			{"sum of a REAL without ORDER BY in the call", "sum(r)", "select sum(r) as s from (select distinct r + 0.0 as r from (" + reals + "))"},
			{"avg of a REAL without ORDER BY in the call", "avg(r)", "select avg(r) as s from (select distinct r + 0.0 as r from (" + reals + "))"},
			{"aggregate" + of, "min(r", "select min(r * 0.0) as z from (select distinct r + 0.0 as r from (" + reals + "))"},
			{"DISTINCT" + of, "distinct r * 0.0", "select distinct r * 0.0 as z from (select distinct r + 0.0 as r from (" + reals + "))"},
			{"UNION" + of, "union select 7.0", "select r * 0.0 as z from (select distinct r + 0.0 as r from (" + reals + ")) union select 7.0"},
			{"GROUP BY" + of, "r * 0.0", "select max(r) as r from (select distinct r + 0.0 as r from (" + reals + ")) group by r * 0.0"},
		} {
			d.refused(c.what, c.at, c.src)
		}
		for _, src := range []string{
			"select count(*), count(r) from (select distinct r + 0.0 as r from (" + reals + "))",
			"select min(v), max(v), avg(v / 4), sum(v / 4) from (select distinct v from (" + ints + "))",
			"select distinct v from (select distinct v from (" + ints + "))",
			// The groups of a DISTINCT come in an order of their own.
			"select sum(r order by r) from (select r, count(*) as n from (select distinct r + 0.0 as r from (" + reals + ")) group by r)",
			// The order of a sum is that of its call.
			"select sum(r order by r), avg(r order by r desc) from (select distinct r + 0.0 as r from (" + reals + "))",
			"select sum(r order by r desc), total(r * 0.0 order by r * 0.0) from (" + reals + ")",
		} {
			d.draws(false, src)
		}
	})
}

func TestEngine_joinedBodyRefusals(t *testing.T) {
	for _, tc := range []struct {
		src, what, at string
		// after is how many bytes after the last at the offset is.
		after int
	}{
		{src: "with x as (select g, count(*) as c from l group by g) select g.k, x.c from g join x on x.c > g.k", what: "join without a lookup on x", at: "x on"},
		{src: "with x as (select g, count(*) as c from l group by g) select g.k, x.c from g left join x on x.c > g.k",
			what: "left join without a lookup on x", at: "x on"},
		{src: "select g.k, c from g join (select g, count(*) as c from l group by g) on c > k", what: "join without a lookup on a subquery", at: "select g, count"},
		{src: "with x as (select g, max(k) as m from l group by g) select l.s, g.k from x join l on l.k = x.m join g on g.s = l.s", what: "join without a lookup on g", at: "g on"},
		{src: "with x as (select g, n from l) select g.k, x.n from g join x on x.g = g.k order by x.n, g.k limit 2", what: "LIMIT on a join of a CTE or a subquery in FROM whose rows can tie in the ORDER BY", at: "limit", after: 6},
		{src: "with x as (select g, count(*) as c from l group by g) select x.c, g.k from g join x on x.g = g.k order by g.k limit 1", what: "LIMIT on a join without ORDER BY on all primary keys", at: "limit", after: 6},
		{src: "with x as (select g, n from l) select g.k, x.n, row_number() over (order by x.n) from g join x on x.g = g.k",
			what: "row_number over a join of a CTE or a subquery in FROM whose rows can tie in the ORDER BY of its window", at: "row_number"},
		// A row without a match has a NULL that nothing else in the list decides.
		{src: "select distinct x.m from g left join (select max(k) as m from l) as x on x.m > g.k + 2 limit 2", what: "LIMIT on SELECT DISTINCT without ORDER BY", at: "limit", after: 6},
		// A group of NULL and a row without a match have the same key.
		{src: "select distinct x.g, x.c from g left join (select g, count(*) as c from l group by g) as x on x.c = g.k order by x.g limit 1", what: "LIMIT on SELECT DISTINCT under an ORDER BY that can tie", at: "limit", after: 6},
		// The equal rows of a UNION ALL have numbers that differ.
		{src: "with u as (select 1 as a union all select 1), x as (select a, row_number() over (order by a) as rn from u) select g.k, x.rn from g join x on x.a = g.k order by g.k, x.a limit 1",
			what: "LIMIT on a join without ORDER BY on all primary keys", at: "limit", after: 6},
		{src: "with u as (select 1 as a union all select 1), x as (select row_number() over (order by a) as rn from u) select g.k, x.rn from g join x on x.rn = g.k order by g.k limit 1",
			what: "LIMIT on a join of a CTE or a subquery in FROM whose rows can tie in the ORDER BY", at: "limit", after: 6},
		{src: "select distinct x.* from g left join (select distinct s from l) as x on x.s is null and g.k = 1", what: "left join without a lookup on x", at: "select distinct s"},
		// ORDER BY takes the first result column of a name, as those of a star are, and then a column of a table.
		{src: "select x.*, 0 - x.n as n from g join (select k, n from l order by k limit 2) as x on x.n > g.k order by n, g.k, x.k limit 1", what: "join without a lookup on x", at: "select k, n"},
		// A column one of another table would not be one of a kind.
		{src: "select one, x.n from (select distinct k as one from g) as g join (select distinct n from l) as x on x.n > one", what: "join without a lookup on x", at: "select dist"},
		// A column one of the body is none of the value 1.
		{src: "select g.k, x.one from g join (select distinct n as one from l) as x on x.one > g.k", what: "join without a lookup on x", at: "select dist"},
		// The alias of a CTE is the name of its columns.
		{src: "with y as (select g, count(*) as c from l group by g) select g.k, x.c from g join y as x on x.c > g.k", what: "join without a lookup on y", at: "y as x"},
		{src: "with x(a, c) as (select g, count(*) from l group by g) select g.k, x.c from g join x on x.c > g.k", what: "join without a lookup on x", at: "x on"},
		{src: "select g.k, x.k from g join (select k from l union all select n from l) as x on x.k > g.k", what: "join without a lookup on x", at: "select k"},
		{src: "select distinct a, x.n from (select k, a from g) join (select g, count(*) as n from l group by g) as x on x.g = k limit 3",
			what: "LIMIT on SELECT DISTINCT without ORDER BY", at: "limit", after: 6},
		{src: "with x as (select max(k) as m from l) select g.k, x.m from x join g", what: "join without ON", at: "join g", after: 6},
		{src: "select * from (select max(k) as m from l) as x join g order by 1 desc, 2 limit 1", what: "join without ON", at: "join g", after: 7},
		// An expression of the row before finds no rows, and its column alone would give others.
		{src: "select g.k, x.g from g join (select distinct g from l) as x on x.g = g.k + 1", what: "join without a lookup on x", at: "select distinct g"},
		// Another order of the tables of a left join would be another question.
		{src: "with x as (select max(k) as m from l) select x.m, g.k from x left join g", what: "join without ON", at: "join g", after: 6},
		{src: "with x as (select max(k) as m from l) select x.m, g.k from g left join x", what: "join without ON", at: "join x", after: 6},
		// The side of the OR that is IS NULL finds no row of a body.
		{src: "with x as (select distinct n as a from l) select g.k, x.a from g join x on x.a is null or x.a = g.k", what: "join without a lookup on x", at: "x on"},
		{src: "select g.k, b from g join (select k, n as b from l) on b = g.k", what: "join without a lookup on l", at: "l)"},
		{src: "with x as (select g, count(*) as c from l group by g) select g.k, x.c from x right join g on g.k = x.g", what: "RIGHT join", at: "right"},
		// A correlated subquery finds no row of the body, and the place of its row is a later table.
		{src: "select g.k, x.c from g join (select g, count(*) as c from l group by g) as x on x.g = (select max(o.k) from g as o where o.k = y.k) join g as y on y.k = g.k",
			what: "ON that names y, a table after its join", at: "select g, count"},
		{src: "select g.k, x.s from g join (select distinct s from l) as x on x.s is null and y.k > 0 join g as y on y.k = g.k",
			what: "ON that names y, a table after its join", at: "select distinct s"},
		{src: "select g.k as one, x.s from g join (select distinct s from l) as x on x.s is null and y.k > 0 join g as y on y.k = g.k",
			what: "ON that names y, a table after its join", at: "select distinct s"},
		// A body that is merged has the keys and the indexes of its table.
		{src: "select g.k, x.k from g join (select k, g from l) as x on x.g is null and y.k > 0 join g as y on y.k = g.k",
			what: "ON that names y, a table after its join", at: "select k, g"},
		{src: "select g.k, x.k from g join (select k, n from l) as x on x.n > y.k join g as y on y.k = g.k",
			what: "ON that names y, a table after its join", at: "select k, n"},
		{src: "select g.k, x.k from g join (select k, g from l) as x on x.k is null and y.k > 0 join g as y on y.k = g.k",
			what: "ON that names y, a table after its join", at: "select k, g"},
		{src: "select g.k from g join (select k, n, n + 0 as c from l) as x on x.n > 0 and y.k > 0 join g as y on y.k = g.k where x.c = 5",
			what: "ON that names y, a table after its join", at: "select k, n"},
		{src: "select g.k, x.k from g join l as t on t.k = g.k and x.n > 0 left join (select k, n from l) as x on x.k > g.k where x.n = 5",
			what: "ON that names x, a table after its join", at: "l as t"},
		{src: "select g.k, x.k from g join (select a as k, b as n from (select n as b, k as a from l) as q) as x on x.n = g.k and y.k > 0 join g as y on y.k = g.k",
			what: "ON that names y, a table after its join", at: "select a as k"},
		// A merged body has the names of its table then, and no star.
		{src: "select distinct x.* from (select k from g) as y left join (select distinct s from l) as x on x.s is null and y.k = 1", what: "left join without a lookup on x", at: "select distinct s"},
		{src: "select one, x.n from (select k as one from g) as y join (select distinct n from l) as x on x.n > one", what: "join without a lookup on x", at: "select dist"},
		// GROUP BY takes a column before an alias of the select list.
		{src: "select x.n > 6 as one, count(*) from g join (select distinct n from l) as x on x.n > g.k group by one", what: "join without a lookup on x", at: "select dist"},
		// ORDER BY takes an alias before a column of a table.
		{src: "select x.k from g join (select k from w order by one, k limit 2) as x on x.k > g.k", what: "join without a lookup on x", at: "select k from w"},
		// The other name of a common table expression shows the column too.
		{src: "with x as (select distinct k from g) select a.* from x as a join x as b on b.k > a.k", what: "join without a lookup on x", at: "x as b"},
		// A star is several columns before the number.
		{src: "with u as (select 1 as a, 2 as b union all select 1, 2), x as (select *, row_number() over (order by a, b) as rn from u) select distinct g.k, x.a, x.b, x.rn from g join x on x.a = g.k order by g.k, x.a, x.b limit 1",
			what: "LIMIT on SELECT DISTINCT under an ORDER BY that can tie", at: "limit", after: 6},
	} {
		t.Run(tc.src, func(t *testing.T) {
			d := joinedLines(t)
			d.run("create table w (k int primary key, one int) strict, without rowid").ok()
			d.run("insert into w values (1, 30), (2, 20), (3, 10)").ok()
			got, at := d.i.query(tc.src), strings.LastIndex(tc.src, tc.at)+tc.after
			is.Equal(t, fmt.Sprintf("s4ql: not supported: %v (at offset %v)", tc.what, at), got.message)
			is.Equal(t, "", d.o.run(t, tc.src).err)
		})
	}

	t.Run("should refuse an order that leaves out the number of equal rows of a body that joins a UNION ALL", func(t *testing.T) {
		const j = " from (select x.k, y.g, row_number() over (order by x.k, y.g) as n from l as x join (select g from l union all select g from l) as y on y.g = x.g) as j "
		for src, what := range map[string]string{
			"select k, n, row_number() over (order by k, g) as m" + j:                         "row_number over a CTE or a subquery in FROM whose rows can tie in the ORDER BY of its window",
			"select n" + j + "order by k, g limit 1":                                          "LIMIT over a CTE or a subquery in FROM whose rows can tie in the ORDER BY",
			"select distinct k, g, n" + j + "order by k, g limit 1":                           "LIMIT on SELECT DISTINCT under an ORDER BY that can tie",
			"select z.k, j.n" + j + "join g as z on z.k = j.g order by z.k, j.k, j.g limit 1": "LIMIT on a join ",
		} {
			d := joinedLines(t)
			got := d.i.query(src)
			is.True(t, strings.HasPrefix(got.message, "s4ql: not supported: "+what), src+": "+got.message)
		}
		for _, src := range []string{
			"select k, n, row_number() over (order by k, g, n) as m" + j + "order by k, g, n",
			"select n" + j + "order by k, g, n limit 3",
			"select distinct k, g, n" + j + "order by k, g, n limit 3",
			"select z.k, j.n" + j + "join g as z on z.k = j.g order by z.k, j.k, j.g, j.n limit 3",
		} {
			joinedLines(t).draws(true, src)
		}
	})

	t.Run("should not take the column of one table for a constant of the same name in another", func(t *testing.T) {
		d := joinedLines(t)
		for _, src := range []string{
			"with y as (select g.a, abs(-9223372036854775799 - x.n) as m from g join (select g, n, 1 as a from l) as x on x.g = g.k) select y.m from y where y.a = 7",
			"with x as (select g, abs(-9223372036854775799 - n) as m, 1 as a from l) select x.m from g join x on x.g = g.k where g.a = 7",
		} {
			d.draws(false, src)
			is.True(t, len(d.i.query(src).rows) > 0)
		}
	})

	t.Run("should compute a common table expression once that several places read, for a value in the ON of its join or in a body of it", func(t *testing.T) {
		for _, y := range []string{
			"select g.k from g join l as x on x.g = g.k and abs(-9223372036854775799 - x.n) > 0",
			"select g.k from g join l as x on x.g = g.k where abs(-9223372036854775799 - x.n) > 0",
		} {
			got := joinedLines(t).i.query("with y as (" + y + ") select a.k from (select k from y where k = 1) as a join (select k from y where k = 1) as b on b.k = a.k")
			is.Equal(t, "integer overflow", got.message, y)
		}
		for _, y := range []string{"group by g having sum(n) > 0", "group by g, n + 1", "group by g order by sum(n), g limit 9"} {
			_, run := joinedEvents(t)
			event := run("with y as (select k from (select g as k from l " + y + ") where k > 0) select a.k from (select k from y where k = 1) as a join (select k from y where k = 1) as b on b.k = a.k")
			is.Equal(t, "5", event["statement.rows_read"], y)
		}
	})

	// alikeTables has zeros of both signs, a table of the same key for one row of a UNION ALL each, and u, which is alike.
	alikeTables := func(t *testing.T) *duo {
		return newDuo(t, 0, "create table zeros (k int primary key, a int not null, z real) strict, without rowid",
			"insert into zeros values (1, 1, 0.0), (2, 1, -0.0), (3, 2, -0.0), (4, 2, 1.5)")
	}
	const (
		u     = "(select 1 as a, z from zeros union all select 1, z from zeros)"
		sound = "(select 1 as a, z + 0.0 as z from zeros union all select 1, z + 0.0 from zeros)"
		whole = "(select a, k as z from zeros union all select a, k from zeros)"
	)

	t.Run("should refuse what decides by the order of a join with a UNION ALL which of two zeros it shows", func(t *testing.T) {
		const name = " over a join of a UNION ALL whose order shows"
		body := func(first, second string) string {
			return " from (select p.a, p.z, x.a as b, x.z as y, count(*) over () as n from " + first + " as p join " + second + " as x on x.a = p.a) as q"
		}
		two := " from " + u + " as p cross join " + u + " as x on x.a = p.a"
		for _, tc := range []struct{ what, at, src string }{
			{"LIMIT", "3", "select p.z, x.z" + two + " order by p.a, p.z, x.a, x.z limit 3"},
			{"row_number", "row_number", "select p.z, row_number() over (order by p.a, p.z, x.a, x.z) as n" + two + " order by n"},
			{"row_number", "row_number", "with u as " + u + " select p.z, row_number() over (order by p.a, p.z, x.a, x.z) as n from u as p join u as x on x.a = p.a"},
			{"row_number", "row_number", "select z, row_number() over (order by a, z, b, y) as m from (select p.a, p.z, x.a as b, x.z as y" + two + ") as q"},
			{"LIMIT", "3", "select p.z, x.z, y.k from " + u + " as p join " + u + " as x on x.a = p.a join zeros as y on y.k = x.a order by p.a, p.z, x.a, x.z, y.k limit 3"},
			// One UNION ALL after the first item is enough where a body with the join runs first.
			{"DISTINCT", "distinct", "select distinct y" + body("zeros", u)},
			{"GROUP BY", "a, y", "select a, y, count(*)" + body("zeros", u) + " group by a, y"},
			{"aggregate", "min", "select min(y)" + body("zeros", u)},
			{"UNION", "union select", "select p.a, x.z from zeros as p join " + u + " as x on x.a = p.a union select k, z from zeros"},
		} {
			at := tc.at
			if tc.what == "GROUP BY" {
				at = "y"
			}
			d := alikeTables(t)
			d.refused(tc.what+name, at, tc.src)
			is.Equal(t, "", d.o.run(t, tc.src).err)
		}
	})

	t.Run("should refuse what another order of a join with a UNION ALL changes further out", func(t *testing.T) {
		const (
			name  = " over a join of a UNION ALL whose order shows"
			arms  = "(select a, z from t where k = 2 union all select a, z from t where k = 1)"
			join  = "select x.z from p join " + arms + " as x on x.a = p.a union all select 1.0"
			three = "(select k from o where k = 1 union all select k from o where k > 1 union all select k from o where k < 0)"
			q     = "(select o.k, o.v, o.x - 1 as z, count(*) over () as n from o cross join " + three + " as r on r.k = o.k)"
		)
		for _, tc := range []struct{ what, at, src string }{
			// A compound and a body leave out the key of the first item.
			{"LIMIT", "2", join + " order by 1 limit 2"},
			{"LIMIT", "2", "select b.z from (" + join + ") as b order by b.z limit 2"},
			{"row_number", "row_number", "select b.z, row_number() over (order by b.z) as n from (" + join + ") as b order by n limit 2"},
			{"LIMIT", "1", "select k * 0.0 as a from " + q + " as q union all select 2.0 order by 1 limit 1"},
			// An expression over integers gives either zero.
			{"aggregate", "min", "select count(*) from " + q + " as q having min(z * 0.0) > 0.0"},
			{"aggregate", "min", "select min(k * 0.0) from " + q + " as q"},
			{"DISTINCT", "distinct", "select distinct k * 0.0 from " + q + " as q"},
			{"GROUP BY", "k * 0.0", "select max(k) from " + q + " as q group by k * 0.0"},
			// A subquery gives the zero, and a function without a column a real.
			{"LIMIT", "1", "select (select b.z from o where k = 1) as a from (select k * 0.0 as z from " + q + " as q union all select 2.0) as b order by b.z limit 1"},
			{"aggregate", "max", "select max(v * julianday()) from " + q + " as q"},
			// The rows of the next item come in the order of the body.
			{"aggregate", "min", "select min(b.a) from " + q + " as q cross join (select k, a from s union select k, a from s) as b on b.k = q.k"},
			// The row that stands for a group computes a column.
			{"GROUP BY", "c", "select coalesce(q.n, q.bad) as c, min(y.a), count(*) over () from (select k, n, abs(v) as bad from " + q + " as i) as q left join (select k, 1 as a from o) as y on y.k = q.k group by c"},
		} {
			d := newDuo(t, 0, "create table t (k int primary key, a int not null, z real) strict, without rowid", "insert into t values (1, 1, 0.0), (2, 1, -0.0)",
				"create table p (k int primary key, a int not null) strict, without rowid", "insert into p values (1, 1), (2, 1)",
				"create table o (k int primary key, v int not null, x real not null) strict, without rowid",
				"insert into o values (-2, 1, -1e100), (-1, 1, 1e16), (1, -9223372036854775807 - 1, -1e16), (2, 1, 2.0), (3, 1, 1e100)",
				"create table s (k int primary key, a real not null) strict, without rowid", "insert into s values (-1, -0.0), (1, 0.0)")
			d.refused(tc.what+name, tc.at, tc.src)
		}
	})

	t.Run("should give the rows of SQLite over a join with a UNION ALL where its order decides no zero", func(t *testing.T) {
		d := alikeTables(t)
		for _, src := range []string{
			// No zero is -0.0, or no column is a real.
			"select p.z, x.z from " + sound + " as p cross join " + sound + " as x on x.a = p.a order by p.a, p.z, x.a, x.z limit 9",
			"select p.z, x.z, row_number() over (order by p.a, p.z, x.a, x.z) as n from " + whole + " as p join " + whole + " as x on x.a = p.a order by n limit 9",
			// One of the two alone is alike.
			"select p.k, x.z from zeros as p cross join " + u + " as x on x.a = p.a order by p.k, x.a, x.z limit 9",
			"select p.z, x.k, row_number() over (order by p.a, p.z, x.k) as n from " + u + " as p cross join zeros as x on x.k = p.a order by n",
		} {
			d.draws(true, src)
		}
		for _, src := range []string{
			"select p.z, x.z from " + u + " as p join " + u + " as x on x.a = p.a",
			"select count(distinct z), count(z) from (select p.a, x.z, count(*) over () as n from zeros as p join " + u + " as x on x.a = p.a) as q",
			"select a, count(*) from (select p.a, x.z, count(*) over () as n from zeros as p join " + u + " as x on x.a = p.a) as q group by a",
			"select distinct a from (select p.a, x.z, count(*) over () as n from zeros as p join " + u + " as x on x.a = p.a) as q",
			"select max(z + 0.0), min(abs(z)) from (select p.a, x.z, count(*) over () as n from zeros as p join " + u + " as x on x.a = p.a) as q",
			"select z + 0.0, count(*) from (select p.a, x.z, count(*) over () as n from zeros as p join " + u + " as x on x.a = p.a) as q group by z + 0.0",
			"select p.a from " + u + " as p join " + u + " as x on x.a = p.a order by p.a, p.z, x.a, x.z limit 3",
			"select x.* from " + u + " as p join (select a, k from zeros union all select a, k from zeros) as x on x.a = p.a order by p.a, p.z, x.a, x.k limit 3",
			"select sum(case when z > 0.5 then 1 else 0 end), sum(coalesce(a, 1)) from (select p.a, x.z, count(*) over () as n from zeros as p join " + u + " as x on x.a = p.a) as q",
			"select distinct p.z, x.z from " + sound + " as p cross join " + sound + " as x on x.a = p.a",
		} {
			d.draws(false, src)
		}
	})

	t.Run("should find the rows of a merged body by a key", func(t *testing.T) {
		d := joinedLines(t)
		d.draws(false, "select g.k, x.k from g join (select k, n from l) as x on x.k = g.k join g as y on y.k = g.k where x.n > y.k")
	})

	t.Run("should take a unique set of a table for its key in an order, also through a merged body, and not for that of a CTE of the table's name", func(t *testing.T) {
		d := newDuo(t, 0, "create table u (k int primary key, a int not null, b int, unique (a)) strict, without rowid",
			"create table v (k int primary key, x int not null, y int not null, z int, unique (x, y)) strict, without rowid",
			"create index v_z on v (z)",
			"insert into u values (1, 10, 1), (2, 9, 2), (3, 8, null), (4, 7, 2)",
			"insert into v values (1, 1, 1, 10), (2, 1, 2, 10), (3, 2, 1, 9), (4, 2, 2, 7), (5, 3, 1, null)")
		for _, src := range []string{
			"select x.a, v.k from (select a, b from u) as x join v on v.z = x.a order by x.a, v.x, v.y limit 4",
			"select x.a, v.k from (select a, b + 1 as c from u) as x join v on v.z = x.a order by x.a, v.x, v.y limit 4",
			"select x.b, v.k from v left join (select b, count(*) as n from u group by b) as x on x.b = v.x order by v.x, v.y, x.b limit 4",
			"with x as (select a, 'p' as s from u union select x, 'q' from v) select x.a, x.s, v.k from x join v on v.x = x.a order by x.a, x.s, v.x, v.y limit 4",
			"with u as (select x as a, y as b, k from v) select u.a, v.k from u join v on v.x = u.a order by u.a, u.b, v.x, v.y limit 4",
		} {
			d.draws(true, src)
		}
		for _, src := range []string{
			"with u as (select x as a, y as b, k from v) select u.a, v.k from u join v on v.x = u.a order by u.a, v.k limit 4",
			"select x.b, v.k from v join (select b, count(*) as n from u group by b) as x on x.b = v.x order by v.x, v.y limit 4",
			"with x as (select distinct b from u) select x.b, v.k from x join v on v.x = x.b order by v.x, v.y limit 4",
			"select x.a, v.k from v join (select a, b + 1 as c from u) as x on v.z = x.a order by v.x, v.y limit 4",
		} {
			got := d.i.query(src)
			is.Equal(t, "not supported", got.err, src)
			is.True(t, strings.HasPrefix(got.message, "s4ql: not supported: LIMIT on a join without ORDER BY on all primary keys (at"), got.message)
		}
	})

	t.Run("should show the zeros of SQLite for a group of a join of bodies beside min and max, or refuse it", func(t *testing.T) {
		d := newDuo(t, 0, "create table t (k int primary key, r real, w int) strict, without rowid", "create table u (k int primary key, r real, w int) strict, without rowid",
			"insert into t values (1, 0.0, 1), (2, -0.0, 5), (3, 0.0, 3), (4, -0.0, 4)", "insert into u values (1, -0.0, 3), (2, 0.0, 1), (3, -0.0, 5), (4, 0.0, 2)")
		for _, src := range []string{
			"select u.r, x.g, max(u.w) from u cross join (select k, r * 1.0 as g from t) as x on x.k = u.k group by u.r, x.g",
			"select x.g, max(u.w), x.g from u cross join (select k, r * 1.0 as g from t) as x on x.k = u.k group by x.g",
			"select x.g, max(u.w), x.g from u cross join (select distinct k, r * 1.0 as g from t) as x on x.k = u.k group by x.g",
			// SQLite takes a value of the right table of a left join for a column.
			"select x.g, max(u.w), x.g from u left join (select k, r * 1.0 as g from t) as x on x.k = u.k group by x.g",
			"select q.g, max(q.w), q.g from (select x.g, u.w from u left join (select k, r * 1.0 as g from t) as x on x.k = u.k) as q group by q.g",
			"select q.g, max(q.w), q.g from (select x.g, u.w from u cross join (select k, r * 1.0 as g from t) as x on x.k = u.k) as q group by q.g",
			"select x.g + 0.0, max(u.w), count(*) over () from u cross join (select k, r * 1.0 as g from t) as x on x.k = u.k group by x.g + 0.0",
		} {
			want := d.o.run(t, src)
			for range 4 {
				got := d.i.query(src)
				is.Equal(t, want.String(), got.String(), src, got.message)
			}
		}
		for _, src := range []string{
			"select x.g, max(u.w), count(*) over () from u cross join (select k, r * 1.0 as g from t) as x on x.k = u.k group by x.g",
			"select x.r, max(x.w), max(x.k), max(x.v) from u cross join (select k, r, w, w as v from t) as x on x.k = u.k group by x.r",
		} {
			got := d.i.query(src)
			is.True(t, strings.Contains(got.message, "not supported: GROUP BY of a real that can be both 0.0 and -0.0 beside MIN or MAX"), src, got.message)
		}
	})

	t.Run("should refuse to show a zero from the right of a left join that SQLite may run as an inner one", func(t *testing.T) {
		d := newDuo(t, 0, "create table t (k int primary key, r real) strict, without rowid", "insert into t values (1, 0.0), (2, -0.0)")
		const x = "left join (select k, r * 1.0 as g, 1 as a, 1 as b from t) as x on x.k = p.k "
		for src, refused := range map[string]bool{
			"select x.g, max(p.k) from t as p " + x + "where x.k > 0 group by x.g":                                                                         true,
			"select x.g, max(p.k) from t as p " + x + "join t as z on z.k = x.k group by x.g":                                                              true,
			"select q.g, max(q.k) from (select x.g, p.k from t as p " + x + ") as q where q.g > -1.0 group by q.g":                                         true,
			"select x.g, max(p.k) from t as p " + x + "group by x.g":                                                                                       false,
			"select x.g + 0.0, max(p.k) from t as p " + x + "where x.k > 0 group by x.g + 0.0":                                                             false,
			"select x.g, max(p.k) from t as p " + x + "left join t as z on z.k = x.k group by x.g":                                                         false,
			"select p.r, min(x.a), min(p.k), min(x.b) from t as p " + x + "group by p.r":                                                                   true,
			"select p.r, min(x.a), min(y.c), min(x.b) from t as p " + x + "left join (select k, 1 as c from t) as y on y.k = p.k and p.k = 2 group by p.r": true,
			// A 1 from the right of a left join is another value than the 1 from the left, and the second call decides.
			"select p.r, min(y.c), min(p.a) from (select k, r, 1 as a from t) as p left join (select k, 1 as c from t) as y on y.k = p.k and p.k = 1 group by p.r":           false,
			"select p.r, max(p.k), min(y.c), min(p.a) from (select k, r, 1 as a from t) as p left join (select k, 1 as c from t) as y on y.k = p.k and p.k = 3 group by p.r": false,
			"select p.r, min(x.a), min(y.c), min(p.k) from t as p " + x + "left join (select k, 1 as c from t) as y on y.k = p.k and p.k = 2 group by p.r":                   false,
		} {
			got := d.i.query(src)
			is.Equal(t, refused, strings.Contains(got.message, "not supported: GROUP BY of a real that can be both 0.0 and -0.0 beside MIN or MAX"), src+": "+got.message)
			if !refused {
				is.Equal(t, d.o.run(t, src).String(), got.String(), src)
			}
		}
	})

	t.Run("should number the equal rows of a UNION ALL that a body joins as SQLite does, whatever the draw", func(t *testing.T) {
		d := newDuo(t, 0, "create table t (k int primary key) strict, without rowid", "insert into t values (1), (2)")
		src := "with u as (select 1 as a, 0.0 as z union all select 1, -0.0), j as (select u.a, u.z, p.k, count(*) over () as c from u join t as p on p.k = u.a) select z, row_number() over (order by a, z, k) as n from j order by n"
		for seed := range uint64(16) {
			d.i.e.SetSeed(seed)
			is.Equal(t, d.o.run(t, src).String(), d.i.query(src).String())
		}
		// The place that numbers the rows and one that only reads them share the rows.
		src = "with u as (select 1 as a, 0.0 as z union all select 1, -0.0), j as (select u.a, u.z, p.k, count(*) over () as c from u join t as p on p.k = u.a), n as (select z, row_number() over (order by a, z, k) as rn from j) select n.z from j as o join n on n.rn = o.a"
		for seed := range uint64(16) {
			d.i.e.SetSeed(seed)
			is.Equal(t, d.o.run(t, src).String(), d.i.query(src).String())
		}
	})

	t.Run("should tell the columns of two tables apart that a body joins, for the call that decides on the zero of a group", func(t *testing.T) {
		d := newDuo(t, 0, "create table t (k int primary key, p int, r real) strict, without rowid", "insert into t values (1, 2, -0.0), (2, 1, 0.0), (3, 3, -0.0)")
		d.draws(false, "select x.r, min(x.a), max(x.a), min(x.b) from (select p.k as a, q.k as b, p.r from t as p join t as q on q.k = p.p) as x join t as z on z.k = x.a group by x.r")
		// The body that joins them can be in another.
		d.draws(false, "select x.r, min(x.a), max(x.a), min(x.b) from (select a, b, r from (select p.k as a, q.k as b, p.r from t as p join t as q on q.k = p.p)) as x join t as z on z.k = x.a group by x.r")
	})

	t.Run("should take the calls of one value of two bodies for one where a left join has nothing to do with it", func(t *testing.T) {
		d := newDuo(t, 0, "create table t (k int primary key, g int, v int) strict, without rowid", "insert into t values (1, 1, 7), (2, 1, -9223372036854775808)")
		src := "select coalesce(d.g, d.bad) as c, min(x.a), max(d.k), min(y.b), count(*) over () from (select k, g, abs(v) as bad from t) as d join (select k, abs(abs(1)) as a from t) as x on x.k = d.k join (select p.k, abs(abs(1)) as b from t as p left join (select k from t) as q on q.k = p.k) as y on y.k = d.k group by c"
		is.True(t, d.run(src).got.err != "", "SQLite computes the value of the second row of the group")
	})

	t.Run("should refuse calls of one value that SQLite takes for two by the left join that it comes from, or for one, where the group is computed for a window", func(t *testing.T) {
		d := newDuo(t, 0, "create table t (k int primary key, g int, v int) strict, without rowid", "insert into t values (1, 1, -9223372036854775808), (2, 1, 7)")
		for _, src := range []string{
			"select coalesce(d.g, d.bad) as c, min(y.a + d.k), max(d.k), min(y.b + d.k), count(*) over () from (select k, g, abs(v) as bad from t) as d left join (select z.k, abs(abs(1)) as a, z.b from (select k, abs(abs(1)) as b from t) as z left join t as q on q.k = z.k) as y on y.k = d.k group by c",
			"select coalesce(d.g, d.bad) as c, max(x.a + d.k), min(d.k), max(y.b + d.k), count(*) over () from (select k, g, abs(v) as bad from t) as d join (select k, abs(abs(1)) as a from t) as x on x.k = d.k left join (select k, abs(abs(1)) as b from t) as y on y.k = d.k where y.k > 0 group by c",
			"select coalesce(d.g, d.bad) as c, min(x.a + d.k), max(d.k), min(x.b + d.k), count(*) over () from (select k, g, abs(v) as bad from t) as d left join (select z.k, z.b as a, z.b from (select k, k as b from t) as z join t as q on q.k = z.k) as x on x.k = d.k group by c",
			"select coalesce(d.g, d.bad) as c, max(x.a + d.k), min(x.a + d.k), max(x.a + d.k), count(*) over () from (select k, g, abs(v) as bad from t) as d left join (select z.k, (select count(*) from t) as a from t as z join t as q on q.k = z.k) as x on x.k = d.k group by c",
		} {
			is.Equal(t, "1/1: integer overflow", d.o.run(t, src).err, src)
			is.True(t, strings.HasPrefix(d.i.query(src).message, "s4ql: not supported: min or max of two values that differ only in the join that they come from, with an expression in GROUP BY and a window function (at offset "), src)
		}
	})

	t.Run("should give SQLite's answer for two names of one column of a body on the right of a left join, with no call of another value between them", func(t *testing.T) {
		d := newDuo(t, 0, "create table t (k int primary key, g int, v int) strict, without rowid", "insert into t values (1, null, 5), (2, 1, 7), (3, 1, 6)")
		const from = ", count(*) over () from (select k, g, abs(v) as bad from t) as d left join (select z.k, z.v as a, z.v as b from t as z join t as q on q.k = z.k) as y on y.k = d.k group by c"
		for _, calls := range []string{"min(y.a), min(y.b)", "max(y.a), max(y.b)", "max(d.k), min(y.a), min(y.b)", "min(y.a), min(y.b), min(y.a)"} {
			d.draws(false, "select coalesce(d.g, d.bad) as c, "+calls+from)
		}
		d.refused("min or max of two values that differ only in the join that they come from, with an expression in GROUP BY and a window function",
			"min(y.b)", "select coalesce(d.g, d.bad) as c, min(y.a), max(d.k), min(y.b)"+from)
	})

	t.Run("should plan a group over a chain of bodies that each name the one before twice", func(t *testing.T) {
		d := newDuo(t, 0, "create table t (k int primary key, r real) strict, without rowid", "insert into t values (1, 0.0), (2, -0.0)")
		src := "with x0 as (select k as a, r from t)"
		for i := range 40 {
			src += fmt.Sprintf(", x%v as (select coalesce(a, a) as a, r from x%v)", i+1, i)
		}
		is.EqualSlice(t, []string{"real -0,2"}, d.i.query(src+" select r, max(a) from x40 group by r").rows)
		is.Equal(t, "not supported", d.i.query(src+" select r, max(a), min(a), max(a) from x40 group by r").err)
	})

	t.Run("should log the unique index that an order over a join of a body needs", func(t *testing.T) {
		d, run := joinedEvents(t)
		d.run("create table o (k int primary key, u int not null) strict, without rowid").ok()
		d.run("create unique index o_u on o (u)").ok()
		is.Equal(t, "o_u", run("select x.u, g.k from (select u, count(*) over () as c from o) as x join g on g.k = x.u order by x.u, g.k limit 1")["statement.order.unique"])
		is.Equal(t, "o_u", run("select g.k, o.k from g join o on o.k = g.k order by g.k, o.u limit 1")["statement.order.unique"])
		is.Equal(t, "", run("select g.k from g join o on o.k = g.k order by g.k, o.u limit 1")["statement.order.unique"])
		is.Equal(t, "", run("select g.k from g join o on o.k = g.k order by g.k, o.k limit 1")["statement.order.unique"])
	})

	t.Run("should find the rows of a table after a body by an index", func(t *testing.T) {
		d := joinedLines(t)
		d.run("create index g_s on g (s)").ok()
		d.draws(false, "with x as (select g, max(k) as m from l group by g) select l.s, g.k from x join l on l.k = x.m join g on g.s = l.s")
		d.run("create index l_n on l (n)").ok()
		d.draws(false, "select g.k, x.k from g join (select a as k, b as n from (select n as b, k as a from l) as q) as x on x.n = g.k join g as y on y.k = g.k where y.k > 0")
	})
}

// joinsBodies reports whether s is a select that joins a common table expression or a subquery in FROM, or over one that
// does.
func joinsBodies(s stmt.Statement) bool {
	sel, ok := s.(*stmt.Select)
	return ok && stmttest.JoinsBodies(sel)
}

// rowsAlone is the kind of a join of a body that no model holds.
const rowsAlone = "compared with SQLite's rows alone"

// judgeBodyJoin compares the answer got of the engine to the call c of the join of a body s, and the event of the
// statement, or nil, with [stmttest.BodyJoinModel] on the database of o, as [judgeJoin] does, and its rows with those
// that SQLite gives for the text. An error of the names is SQLite's own, with its offset. A statement that the model does not
// hold is compared with SQLite's rows alone.
func judgeBodyJoin(t testing.TB, o *oracle, c stmttest.Call, s *stmt.Select, got answer, event map[string]string, forced *stmttest.Access, count func(string)) string {
	t.Helper()
	if count == nil {
		count = func(string) {}
	}
	fail := func(format string, args ...any) string {
		return fmt.Sprintf("%q with %#v: %v", c.Src, c.Args, fmt.Sprintf(format, args...))
	}
	if se := o.prepare(t, c.Src); se != nil {
		want := sqliteAnswer(t, se)
		if got.err != want.err || got.offset != se.Offset {
			return fail("the engine gives %v at the offset %v, and SQLite %v at %v", got, got.offset, want, se.Offset)
		}
		count("SQLite's error of a join of a body")
		return ""
	}
	if failure := judgeForm(c, got, count); failure != "" {
		return fail("%v", failure)
	}
	args := oracleArgs(c.Args)
	table := func(n stmt.Name) stmttest.JoinTable {
		if _, columns := o.columns(t, n.Value); columns == nil {
			return stmttest.JoinTable{}
		}
		return o.joinTable(t, n)
	}
	m, err := stmttest.PlanBodyJoin(s, args, table, forced, o.joinRows(t))
	failure := ""
	if err == nil {
		if failure, err = m.Judge(joinOutcome(got, event), count); failure != "" {
			return fail("%v", failure)
		}
	}
	modelled := err == nil
	text := o.run(t, c.Src, args...)
	switch {
	case !modelled:
		count(rowsAlone)
		if got.eval != nil {
			ok, err := stmttest.CanFail(s, got.eval, args, o.joinRows(t))
			is.NotError(t, err)
			if !ok {
				return fail("the engine gives %v %v, which no row of its operator does", got, got.message)
			}
		}
		switch {
		case got.err == "not supported", got.eval != nil:
		case got.err != text.err, got.err == "" && c.Query && got.String() != text.String():
			return fail("the engine gives %v, and SQLite %v", got, text)
		case c.Query && s.Distinct && s.Limited() && len(got.rows) > 1:
			// The order is total, so it is SQLite's.
			count("DISTINCT over a join of a body under a LIMIT, with several rows")
			if !slices.Equal(got.rows, text.rows) {
				return fail("the engine gives the rows in the order %q, and SQLite %q", got.rows, text.rows)
			}
		}
	case got.err == "" && c.Query && (text.err != "" || text.String() != got.String()):
		return fail("%v", againstText(got, text))
	}
	if got.err != "not supported" && c.Follows != "" {
		count("follows a refusal: " + c.Follows)
	}
	return ""
}

// checkBodyJoin runs the call c of the join of a body s on both instances of the pair and compares each with SQLite, as
// [judgeBodyJoin] says: the other instance reads every row of the first table.
func (p *pair) checkBodyJoin(c stmttest.Call, s *stmt.Select) string {
	p.t.Helper()
	return p.checkModel(c, p.refusalKindOf(c), "join of a body", func(got answer, event map[string]string, forced *stmttest.Access, count func(string)) string {
		if !p.bodyJoins {
			// The kinds of the model are those of its own profile.
			count = nil
		}
		return judgeBodyJoin(p.t, p.o, c, s, got, event, forced, count)
	})
}
