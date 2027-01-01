package engine_test

import (
	"fmt"
	"log/slog"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// addingDuo has tables whose reals cancel in part, so that the order in which they are added shows: t with a
// group g, a unique set (h, n), a unique column u that takes NULL, and w, whose rows join those of t.
func addingDuo(t *testing.T) *duo {
	t.Helper()
	d := newDuo(t, 0,
		"create table t (k int primary key, g int, h int not null, n int not null, u int, r real, i int not null, s text) strict, without rowid",
		"create unique index t_hn on t (h, n)",
		"create unique index t_u on t (u)",
		"create index t_r on t (r desc)",
		"create table w (id int primary key, t int not null, f real not null) strict, without rowid",
		"create index w_t on w (t, f)",
	)
	reals := []any{3.0, 1e60, -1e60, -1e60, 0.1, -1e100, 1e60, 1e100, 0.0, 0.0, nil, 1.0}
	for k, r := range reals {
		var u, g any = int64((k*7)%12) + 1, int64(k % 2)
		if k%5 == 4 {
			u = nil
		}
		if k > 9 {
			g = nil
		}
		d.run("insert into t values (?, ?, ?, ?, ?, ?, ?, ?)", int64(k), g, int64(k%2), int64((k*5)%12), u, r, int64(k%3), fmt.Sprint("s", (k*11)%12)).ok()
		d.run("insert into w values (?, ?, ?)", int64(k), int64((k*5)%12), reals[(k*5+1)%8]).ok()
		d.run("insert into w values (?, ?, ?)", int64(k+20), int64(k/2), reals[(k*3+2)%8]).ok()
	}
	return d
}

func TestEngine_callOrder(t *testing.T) {
	t.Run("should add the values in the order of the call, whatever way the rows are read", func(t *testing.T) {
		d := addingDuo(t)
		// The two directions differ, so that the order shows.
		is.True(t, !slices.Equal(d.run("select sum(r order by k) from t").got.rows, d.run("select sum(r order by k desc) from t").got.rows))
		for _, src := range []string{
			"select sum(r order by k), avg(r order by k), total(r order by k) from t",
			"select sum(r order by n, h), sum(r order by h desc, n desc), sum(r order by k), sum(r), count(r), min(r), max(k) from t where k = 3",
			"select sum(r order by k), sum(r order by k desc), sum(r order by i, k), sum(r order by i desc, k desc), min(k), count(*) from t",
			"select g, sum(r order by k desc) from t group by g order by g",
			"select h, sum(r order by n), avg(r order by n desc) from t group by h order by h desc",
			"select sum(r order by n) from t where h = 1",
			"select sum(r order by n desc) from t where h = 0",
			"select sum(r order by s, k), total(r * 3.0 order by -k, k) from t",
			"select sum(r + i order by length(s), i * k, k) from t",
			"select sum(case when i = 1 then r else i end order by k desc) from t",
			"select sum(coalesce(r, i) order by i, k desc) from t",
			"select sum(r order by k desc) from t where r is not null and k > 2",
			"select i from t group by i having sum(r order by k desc) > 0.5 order by sum(r order by k), i",
			"select k from t where r < (select sum(r order by k desc) from t) order by k",
			"select (select sum(r order by n) from t where h = 1) as a, (select avg(r order by k desc) from t) as b",
			"select sum(t.r order by w.id, t.k), sum(w.f + t.r order by t.k desc, w.id desc) from t join w on w.t = t.k",
			"select t.g, sum(w.f order by t.k, w.id) from t left join w on w.t = t.k group by t.g order by t.g",
			"select t.k, sum(w.f order by w.id desc) from t left join w on w.t = t.k group by t.k order by t.k",
			"select sum(r order by k desc) from (select k, r from t where k > 1)",
			"select sum(r order by k desc) from (select k, r from t order by r, k limit 9)",
			"select sum(z order by g) from (select g, sum(r order by k) as z from t where g is not null group by g)",
			"with x as (select k, r from t) select sum(r order by k desc) from x",
			"select count(*) over () as n, i, sum(r order by k desc) from t group by i order by i",
			"select sum(r order by k) from t where k < 0",
			"select total(r order by k), sum(r order by k), avg(r order by k) from t where r is null",
			"select total(i), total(k), sum(i), avg(i) from t",
			"select sum(i order by k), avg(i order by r), total(i order by r desc) from t",
			"select sum(r order by k) as v from t order by v",
			// The columns of the second table, and those of a body.
			"select sum(w.t order by w.f) from t join w on w.t = t.k",
			"select avg(w.t order by w.f, t.r) from t join w on w.t = t.k",
			"select total(1.5 order by w.f) from t join w on w.t = t.k",
			"select sum(w.f order by w.f) from t join w on w.t = t.k",
			"select sum(w.f order by w.f desc, t.k), sum(t.r order by t.s, t.r) from t left join w on w.t = t.k",
			"select sum(f order by f), avg(t order by t, f) from (select f, t from w)",
		} {
			d.paths(src)
			d.i.e.SetPath(engine.Path{})
		}
		for _, src := range []string{"select sum(r + ? order by k + ?, k) from t", "select sum(r + ? order by k * ?, k desc) from t"} {
			d.run(src, 0.5, int64(-1)).ok()
			d.run(src, 1e99, int64(2)).ok()
		}
	})

	t.Run("should hold no value where the rows come in the order of the call, and those that are not NULL elsewhere", func(t *testing.T) {
		h := &events{}
		d := addingDuo(t)
		d.i.close()
		d.i.open(true, engine.Options{Logger: slog.New(h)})
		d.run("create index t_gr on t (g, r desc, k)").ok()
		for _, c := range []struct{ src, held string }{
			{"select sum(r order by k), avg(r order by k) from t", ""},
			{"select sum(r order by k desc), avg(r order by k) from t", "11"},
			{"select sum(r order by k desc), avg(r order by k desc) from t", "22"},
			{"select sum(r order by k) from t where k > 3 and k < 9", ""},
			{"select sum(r order by k) from t where k in (7, 2, 5)", ""},
			{"select sum(r order by k desc) from t where k in (7, 2, 5)", "3"},
			{"select sum(r order by k) from t where k < 3 or k > 8 and k < 11", ""},
			{"select sum(r order by k) from t where k = 3", ""},
			{"select sum(r order by k desc) from t where k = 3", ""},
			// The rows of an index come in its order, and those of a sort in that of the primary key.
			{"select sum(r order by n) from t where h = 1", ""},
			{"select sum(r order by n desc) from t where h = 1", "6"},
			{"select sum(r order by k) from t where h = 1", "6"},
			{"select h, sum(r order by n) from t group by h order by h", ""},
			{"select h, sum(r order by k) from t group by h order by h", "6"},
			{"select sum(r order by r desc) from t where g = 1", ""},
			{"select sum(r order by r) from t where g = 1", "5"},
			{"select sum(r order by r desc) from t where r > 0.5", ""},
			{"select i, sum(r order by k) from t group by i order by i", ""},
			{"select i, sum(r order by k desc) from t group by i order by i", "4"},
			{"select i, sum(r order by i, k) from t group by i order by i desc", ""},
			{"select i + 1, sum(r order by k) from t group by i + 1 order by i + 1", "12"},
			{"select i + 1, sum(r order by k desc) from t group by i + 1 order by i + 1", "16"},
			// A term that is no column, and the rows of a join. A body can be merged with its table.
			{"select sum(r order by -k, k) from t", "11"},
			{"select sum(r order by k) from (select k, r from t where k > 2)", ""},
			{"select sum(t.r order by t.k, w.id) from t join w on w.t = t.k", "23"},
			{"select (select sum(r order by k) from t) as a, (select sum(r order by k desc) from t) as b", "11"},
		} {
			d.run(c.src).ok()
			ev, _ := h.last(t)
			is.Equal(t, c.held, ev["statement.spool_rows"], c.src)
		}
	})

	t.Run("should give a sum in the order of the rows where the held values of all of them pass the limit", func(t *testing.T) {
		d := newDuo(t, 0, "create table t (k int primary key, r real not null) strict, without rowid")
		d.i.close()
		d.i.spoolLimit = 200
		d.i.open(true, engine.Options{})
		for k := range 20 {
			d.run("insert into t values (?, ?)", int64(k), []float64{1e60, 1, -1e60, 0.1}[k%4]).ok()
		}
		d.run("select sum(r order by k) from t").ok()
		_, err := givenRows(t, d.i, "select sum(r order by k desc) from t")
		is.Error(t, core.ErrSpoolLimit, err)
	})

	t.Run("should give the bytes of the values back before it computes the rest of the group", func(t *testing.T) {
		for _, buffer := range sortBuffers {
			d := newDuo(t, 0, "create table t (k int primary key, r real not null) strict, without rowid", "insert into t values (1, 0.5), (2, 1.5)")
			d.i.close()
			// The values of the sum take 42 bytes, and those of the subquery 52.
			d.i.spoolLimit = 60
			d.i.open(true, engine.Options{})
			d.i.e.SetSortBuffer(buffer)
			for _, x := range []string{"k", "r"} {
				_, err := givenRows(t, d.i, "select sum("+x+" order by k desc) from t having count(*) = 0 or count(*) in (select k from t)")
				is.NotError(t, err, fmt.Sprint(x, " with ", buffer))
				d.run("select sum(" + x + " order by k desc) from t having count(*) = 0 or count(*) in (select k from t)").ok()
			}
		}
	})

	t.Run("should add the values of a write in the order of the call", func(t *testing.T) {
		d := addingDuo(t)
		for _, src := range []string{
			"delete from t where r > (select sum(r order by k) from t)",
			"update t set i = 7 where r < (select avg(r order by k desc) from t)",
			"insert into w select k + 100, k, total(r order by n) from t where k < 5 group by k",
			"insert into w select h + 200, h, sum(r order by n desc) from t group by h",
			"insert into w select 300, 1, sum(r order by k desc) from t",
		} {
			d.run(src).ok()
			d.same()
		}
	})

	t.Run("should follow the order of the call in a correlated subquery", func(t *testing.T) {
		d := newDuo(t, 0, "create table a (k int primary key, g int) strict, without rowid", "create table b (g int, k int, r real, i int, primary key (g, k)) strict, without rowid",
			"insert into a values (1, 1), (2, 1), (3, 2)",
			"insert into b values (1, 1, 1e100, 1), (1, 2, -1e100, 9223372036854775807), (1, 3, 1e60, -1), (1, 4, -1e60, 1), (1, 5, 1.0, null), (2, 1, 1.0, 9223372036854775807), (2, 2, 3.0, 5)")
		for _, src := range []string{
			"select k, (select sum(y.r order by y.k desc) from b as y where y.g = x.g) as s from a as x order by k",
			"select k, (select sum(y.r order by y.k) from b as y where y.g = x.g) as s, (select sum(y.r order by y.k desc) from b as y where y.g = x.g) as u from a as x order by k",
			"select k, (select avg(y.i order by y.k desc) from b as y where y.g = x.g) as s from a as x order by k",
			"select k from a as x where 1.0 in (select sum(y.r order by y.k desc) from b as y where y.g = x.g group by y.g) order by k",
			"update a set g = 3 where (select avg(y.i order by y.k desc) from b as y where y.g = a.g) > 1.0",
		} {
			d.run(src).ok()
		}
		d.same()
	})

	t.Run("should give the error of a write in a read-only transaction before a refusal of a sum in SET", func(t *testing.T) {
		d := newDuo(t, 0, "create table a (k int primary key, r real) strict, without rowid", "insert into a values (1, 1.0)")
		is.NotError(t, d.i.c.BeginReadOnly(t.Context()))
		is.Equal(t, "8/8: attempt to write a readonly database", d.i.exec("update a set r = (select sum(b.r) from a as b)").err)
	})

	t.Run("should take a sum of reals whose rows can be added in one way only", func(t *testing.T) {
		d := addingDuo(t)
		for _, src := range []string{
			// Every row adds the same.
			"select sum(1.5), avg(1.5), total(0.1) from t",
			"select g, sum(0.1) from t group by g order by g",
			// One row.
			"select sum(r), avg(r) from t where k = 4",
			"select k, sum(r) from t group by k order by k",
			"select sum(r) from t where h = 1 and n = 5",
			// One value in a group.
			"select r, sum(r) from t group by r order by r desc",
			"select i * 0.5, sum(i * 0.5) from t group by i * 0.5 order by i * 0.5",
			"select sum(r) from t where r = 1e100",
			// The value itself decides, also among the zeros and the NULLs.
			"select sum(r order by r), avg(r order by r desc), total(r order by r) from t",
			"select sum(r * 2.0 order by i, r * 2.0) from t",
			"select g, sum(r order by r desc) from t group by g",
			// So does an argument whose columns are in a term that is no real, also where the term comes out of a body.
			"select sum((i + 1) * 0.5 order by i + 1), sum(length(s || 'x') * 0.5 order by s || 'x') from t",
			"select sum(v * 1.0 order by v), avg(v order by v) from (select i + 1 as v from t)",
			"select i + 1, sum((i + 1) * 0.5) from t group by i + 1",
			// The columns that it reads have one value where the rows tie.
			"select sum(i * 0.1 order by i) from t",
			"select sum(r order by n) from t where h = 1",
			"select sum(t.r order by t.k desc) from t join w on w.t = t.k where w.f > t.r",
		} {
			d.paths(src)
			d.i.e.SetPath(engine.Path{})
		}
		d.run("select sum(?), avg(?) from t", 0.1, 0.1).ok()
	})

	t.Run("should refuse a sum of reals whose rows can be added in several ways", func(t *testing.T) {
		d := addingDuo(t)
		const without, tied = " of a REAL without ORDER BY in the call", " of a REAL under an ORDER BY in the call that can tie"
		for _, c := range []struct{ what, at, src string }{
			{"sum" + without, "sum", "select sum(r) from t"},
			{"avg" + without, "avg", "select avg(r) from t"},
			{"total" + without, "total", "select total(r) from t"},
			{"sum" + without, "sum", "select k + 1, sum(r) from t group by k + 1"},
			{"sum" + without, "sum", "select sum(i * 0.5) from t"},
			{"sum" + without, "sum", "select sum(cast(i as real)) from t"},
			{"sum" + without, "sum", "select sum(case when i = 1 then r else i end) from t"},
			{"sum" + without, "sum", "select sum(case when i = 1 then 0.5 else 1 end) from t"},
			{"sum" + without, "sum", "select sum(r) from (select r from t order by k limit 5)"},
			{"sum" + without, "sum", "select sum(r) from (select k, r from t)"},
			{"sum" + without, "sum", "select k from t where r < (select sum(r) from t)"},
			{"sum" + without, "sum", "select (select sum(r) from t) as v"},
			{"sum" + without, "sum", "select t.k from t where t.r < (select sum(f) from w where w.t = t.k)"},
			{"sum" + without, "sum", "select k from t where r in (select sum(f) from w group by t)"},
			{"sum" + without, "sum", "select sum(w.f) from t join w on w.t = t.k"},
			{"sum" + without, "sum", "select sum(w.f) from t left join w on w.t = t.k"},
			{"sum" + without, "sum", "select g from t group by g having sum(r) > 0.5"},
			{"sum" + without, "sum", "select g from t group by g order by sum(r), g"},
			{"sum" + without, "sum", "select g, count(*) over () as n, sum(r) from t group by g"},
			{"sum" + without, "sum", "select 1.5 as v union all select sum(r) from t"},
			{"sum" + without, "sum", "select sum(v) from (select 1.5 as v union all select r from t)"},
			{"sum" + without, "sum", "insert into w select g, g, sum(r) from t where g is not null group by g"},
			{"sum" + without, "sum", "delete from t where r > (select sum(r) from t)"},
			{"sum" + without, "sum", "update t set r = (select sum(f) from w)"},
			{"sum" + without, "sum", "select sum(r) from t where r = 0.0 or k = 1"},
			{"sum" + tied, "sum", "select sum(r order by i) from t"},
			{"avg" + tied, "avg", "select avg(r order by g) from t"},
			{"total" + tied, "total", "select g, total(r order by i desc) from t group by g"},
			{"sum" + tied, "sum", "select sum(r order by n) from t"},
			// g and u take NULL.
			{"sum" + tied, "sum", "select g, sum(r order by u) from t group by g"},
			{"sum" + tied, "sum", "select sum(r order by u) from t"},
			{"sum" + tied, "sum", "select sum(w.f order by t.k) from t join w on w.t = t.k"},
			{"sum" + tied, "sum", "select sum(r order by k + 1) from t"},
			// 1 and 1.0 are equal, and SQLite adds them in two ways.
			{"values of several types in GROUP BY", "coalesce", "select sum(coalesce(r, i)) from t group by coalesce(r, i)"},
			{"values of several types in ORDER BY", "coalesce", "select sum(coalesce(r, i) order by coalesce(r, i)) from t"},
		} {
			d.i.e.SetPath(engine.Path{})
			d.refused(c.what, c.at, c.src)
		}
	})

	t.Run("should give a sum of integers exactly, and an integer overflow where some order of its rows overflows", func(t *testing.T) {
		d := newDuo(t, 0, "create table t (k int primary key, g int not null, i integer not null) strict, without rowid")
		for k, i := range []int64{-4, math.MaxInt64, -1, 5} {
			d.run("insert into t values (?, ?, ?)", int64(k), int64(k%2), i).ok()
		}
		for _, call := range []string{"sum(i)", "avg(i)", "total(i)", "sum(i order by g)", "avg(i order by g desc)"} {
			for _, from := range []string{" from t", " from (select i, g from t)", " from (select i, g from t order by k limit 4)", " from t join t as u on u.k = t.k"} {
				src := "select " + strings.ReplaceAll(call, "(i", "(t.i") + from
				if !strings.Contains(from, "join") {
					src = "select " + call + from
				} else {
					src = strings.ReplaceAll(src, "by g", "by t.g")
				}
				is.Equal(t, "1/1: integer overflow", d.i.query(src).err, src)
			}
		}
		// Also where the rows can come in one order only, or all add the same.
		for _, src := range []string{"select avg(9223372036854775807) from t", "select g, total(i + 9223372036854775807 - i) from t where i < 0 group by g order by g"} {
			is.Equal(t, "1/1: integer overflow", d.i.query(src).err, src)
		}
		// An order in the call that settles the rows decides alone.
		d.run("select sum(i order by k) from t").ok()
		d.run("select avg(i order by k), total(i order by k) from t").ok()
		d.run("select sum(i order by i) from t").ok()
		d.run("select sum(i order by i desc) from t").is("1/1: integer overflow")
		d.run("select avg(i order by i desc), total(i order by i desc) from t").ok()
		d.run("select g, sum(i), avg(i), total(i) from t where k < 3 group by g order by g").ok()
	})

	t.Run("should give the errors of SQLite for the names in the order of the call", func(t *testing.T) {
		d := addingDuo(t)
		for _, c := range []struct{ src, err string }{
			{"select sum(nope order by k) from t", "no such column: nope"},
			{"select sum(r order by nope) from t", "no such column: nope"},
			{"select sum(nope order by nope2, nope3) from t", "no such column: nope2"},
			{"select sum(max(r) order by k) from t", "misuse of aggregate function max()"},
			{"select sum(r order by max(k)) from t", "misuse of aggregate function max()"},
			{"select k from t where sum(r order by nope) > 1", "misuse of aggregate function sum()"},
			{"select sum(r) as v from t order by sum(r order by v)", "misuse of aliased aggregate v"},
			{"select sum(r order by v) as v from t", "no such column: v"},
		} {
			got := d.run(c.src).got
			is.True(t, strings.Contains(got.err, c.err), fmt.Sprintf("%v: %v", c.src, got.err))
		}
	})

	t.Run("should give string or blob too big for a row that SQLite cannot sort, with the terms computed before the argument", func(t *testing.T) {
		d := newDuo(t, 1000, "create table t (k int primary key, r real not null, s text not null) strict, without rowid")
		for k, n := range []int{900, 980, 990, 970} {
			d.run("insert into t values (?, 1.0, ?)", int64(k), strings.Repeat("x", n)).ok()
		}
		for n := range 30 {
			for _, src := range []string{"select sum(r order by s || ?, k) from t where k = 1", "select sum(k order by s || ?) from t where k = 1"} {
				is.True(t, d.run(src, strings.Repeat("y", n)).got.err != "not supported", src)
			}
		}
		d.run("select sum(1 / (k - 3) order by s || '0123456789') from t where k = 2")
	})

	t.Run("should add the values of many rows in the order of the call where they do not fit in memory, for each group", func(t *testing.T) {
		d := newDuo(t, 0, "create table t (k int primary key, g int not null, r real not null, s text not null) strict, without rowid")
		rng := rand.New(rand.NewPCG(7, 8))
		d.begin()
		for k := range 3000 {
			r := []float64{1e100, -1e100, 1e60, -1e60, 1, 3, 0.1}[rng.IntN(7)]
			d.run("insert into t values (?, ?, ?, ?)", int64(k), int64(k%3), r, strings.Repeat("x", 20+rng.IntN(50))).ok()
		}
		d.end(true)
		for _, spool := range []int64{0, 1 << 10, 1 << 30} {
			d.i.e.SetSortBuffer(spool)
			for _, src := range []string{
				"select sum(r order by s, k), avg(r order by k desc) from t",
				"select g, sum(r order by s desc, k), total(r order by k) from t group by g order by g",
			} {
				d.run(src).ok()
			}
		}
	})
}

// sumRules are what the rules say of the sums, averages, and totals of a statement.
type sumRules struct {
	// due are the refusals of those that can add a real in several orders, any of which s4ql can give, and unsure those of
	// calls that no model judges.
	due, unsure []string
	// tied are the offsets of those with an ORDER BY that can tie, and ordered those of all with one.
	tied, ordered map[int]bool
	// strict are the offsets of those of integers over a join or a body where rows can tie that differ in a column and add the same, by
	// more than the key of a table. The engine takes their order for one that can tie, and the rules do not.
	strict []int
}

// answered has the oracle take the calls of integers that are strict as tied where the engine gives got, an overflow: it fails where any
// order of the rows overflows.
func (r sumRules) answered(got answer) {
	if got.err == "1/1: integer overflow" {
		for _, at := range r.strict {
			r.tied[at] = true
		}
	}
}

// judge gives what is wrong with the answer got of the engine to the text src, in what the rules say of its sums: one of
// the refusals must come before a row, where there is one. done is whether got is such a refusal.
func (r sumRules) judge(src string, args []any, got answer) (failure string, done bool) {
	switch {
	case stmttest.RefusesOrder(got.message):
		if !slices.Contains(slices.Concat(r.due, r.unsure), got.message) {
			return fmt.Sprintf("%q with %#v: the engine refuses it with %q, and the rules with one of %q", src, args, got.message, r.due), true
		}
		if len(got.before) > 0 {
			return fmt.Sprintf("%q with %#v: the engine refuses it after the rows %q", src, args, got.before), true
		}
		return "", true
	case got.err == "" && len(r.due) > 0:
		return fmt.Sprintf("%q with %#v: the engine gives %v, and the rules refuse it with one of %q", src, args, got, r.due), true
	}
	return "", false
}

// sumsOf gives [oracle.sumRules] of the text src with the arguments args of a call, where it can have a sum and its arguments are
// those that s4ql binds. It has the oracle follow the ORDER BY of the calls that tie until the next text.
func (o *oracle) sumsOf(t testing.TB, src string, args []any) (rules sumRules, ok bool) {
	t.Helper()
	o.tied, o.tiedIn = nil, src
	s, err := stmt.Check(src)
	if err != nil || s == nil || !stmttest.Adds(src) || len(unnamed(args)) != s.Parameters() || slices.ContainsFunc(unnamed(args), func(a any) bool { return refusal(a) != "" }) || o.prepare(t, src) != nil {
		return sumRules{}, false
	}
	rules = o.sumRules(t, src, s, oracleArgs(args))
	o.tied = rules.tied
	return rules, true
}

// sumRules of the statement s of the text src with the arguments args, as SQLite binds them. The order of a call settles its rows as
// that of a LIMIT does, by the rules and the models of these.
func (o *oracle) sumRules(t testing.TB, src string, s stmt.Statement, args []any) sumRules {
	t.Helper()
	rules := sumRules{tied: map[int]bool{}, ordered: map[int]bool{}}
	for _, c := range stmttest.AddingCalls(src, s, args, func(name string) (string, []stmttest.TableColumn) { return o.columns(t, name) }) {
		if c.Ordered {
			rules.ordered[c.Offset] = true
		}
		if c.Settled || !c.Real && !c.Ordered {
			continue
		}
		open, sure := o.ties(t, c, args)
		switch {
		case !open:
			if q, _ := stmt.Check(c.Limit); c.Ordered && (q.(*stmt.Select).Body != nil || q.(*stmt.Select).Joins != nil) {
				// The engine asks more of the order of a call over a join or a body than of a LIMIT.
				whole := c
				whole.Limit = c.Rows
				if c.Real {
					rules.unsure = append(rules.unsure, c.Refusal())
				} else if open, _ := o.ties(t, whole, args); open && !c.Keyed {
					rules.strict = append(rules.strict, c.Offset)
				}
			}
		case c.Real && sure:
			rules.due = append(rules.due, c.Refusal())
		case c.Real:
			rules.unsure = append(rules.unsure, c.Refusal())
		}
		// The engine gives a value for one that can be a real only where it holds that the order settles its rows.
		if open && c.Ordered && (sure || !c.Real) {
			rules.tied[c.Offset] = true
		}
	}
	return rules
}

// ties reports whether the order of the call c can tie rows that do not add the same, and whether that is sure: it is not where no
// model holds the select of its LIMIT.
func (o *oracle) ties(t testing.TB, c stmttest.AddingCall, args []any) (open, sure bool) {
	t.Helper()
	s, err := stmt.Check(c.Limit)
	if err != nil || s == nil || o.prepare(t, c.Limit) != nil {
		return true, false
	}
	sel := s.(*stmt.Select)
	args = stmttest.Used(c.Limit, args)
	o.asked = true
	defer func() { o.asked = false }()
	unknown := false
	// The refusals of a LIMIT for its order on a select without DISTINCT and GROUP BY.
	for _, what := range []string{
		"LIMIT without ORDER BY", "LIMIT under an ORDER BY that can tie", "LIMIT on a join without ORDER BY on all primary keys",
		"LIMIT over a CTE or a subquery in FROM whose rows can tie in the ORDER BY",
		"LIMIT on a join of a CTE or a subquery in FROM whose rows can tie in the ORDER BY",
	} {
		message := fmt.Sprintf("s4ql: not supported: %v (at offset %v)", what, sel.Limit.Span.Start)
		if slices.Contains(ruledRefusals(t, o, s, args, false), message) {
			return true, true
		}
		if sel.Body == nil && sel.Joins == nil && sel.Subqueries == nil && !stmttest.HasFilter(s) {
			continue
		}
		switch model, held := modelSays(t, o, stmttest.Call{Src: c.Limit, Args: args, Query: true}, answer{err: "not supported", message: message}); {
		case !held:
			unknown = true
		case model == "":
			return true, true
		case strings.Contains(model, "hold") || strings.Contains(model, ": the model of ") || strings.Contains(model, "without a lookup"):
			// A join that is refused hides whether its rows can tie.
			unknown = true
		}
	}
	return unknown, false
}

// checkSums runs the call c on the engine if the rules refuse one of its sums, or no model says that they do not. It
// gives what is wrong, and whether that is all there is to check: the engine must refuse what the rules do, before a row.
func (p *pair) checkSums(c stmttest.Call, rules sumRules) (failure string, done bool) {
	t := p.t
	t.Helper()
	s, _ := stmt.Check(c.Src)
	if _, reads := s.(*stmt.Select); len(rules.due) == 0 && (len(rules.unsure) == 0 || !reads) || p.readOnly && !reads {
		// SQLite refuses the write of a read-only transaction first.
		return "", false
	}
	for n, i := range []*instance{p.i, p.other} {
		if i == nil {
			continue
		}
		var got answer
		if c.Query {
			got = i.queryValues(c.Src, values(c.Args))
		} else {
			got = i.execValues(c.Src, values(c.Args))
		}
		if failure, done := rules.judge(c.Src, c.Args, got); failure != "" || !done {
			return failure, done
		}
		if n > 0 {
			break
		}
		p.last = got
		p.y.add(c.Src, got)
		how := "refused"
		if len(rules.due) == 0 {
			how = "refused, where no model says whether the order can tie"
		}
		p.count("adding: " + how)
		if failure := judgeForm(c, got, func(kind string) { p.count(c.RefusalKind(p.refusalKindOf(c), kind)) }); failure != "" {
			return fmt.Sprintf("%q: %v", c.Src, failure), true
		}
	}
	return "", true
}

// tiedSums gives what is wrong with the answer got of the engine to the select s of the text src: rows, where a sum of integers whose
// ORDER BY ties, at the offsets of tied, overflows in some order. Under a LIMIT the engine need not come to that sum.
func (o *oracle) tiedSums(t testing.TB, src string, s stmt.Statement, args []any, tied map[int]bool, got answer) string {
	t.Helper()
	if sel, ok := s.(*stmt.Select); !ok || sel.Limited() || len(tied) == 0 || got.err != "" {
		return ""
	}
	if want := o.trial(t, stmttest.AnyOrder(src, tied), args, false); want.err == "1/1: integer overflow" {
		return fmt.Sprintf("%q with %#v: the engine gives %v, and a sum whose ORDER BY can tie overflows in some order", src, args, got)
	}
	return ""
}

// bySums counts whether the answer got to the select of the text src hangs on the order in which its sums of integers add: each is a
// value that another order would not give, or an error that SQLite does not give in its order.
func (o *oracle) bySums(t testing.TB, src string, args []any, rules sumRules, got answer, count func(kind string)) {
	t.Helper()
	const overflow = "1/1: integer overflow"
	switch {
	case got.err == "" && len(rules.ordered) > 0 && o.trial(t, stmttest.AnyOrder(src, rules.ordered), args, false).err == overflow:
		count("adding: fits in the order of the call, and overflows in another")
	case got.err == overflow:
		o.planned = true
		if o.trial(t, src, args, false).err == "" {
			count("adding: overflows in another order than SQLite's")
		}
		o.planned = false
	}
}

// sumsMove gives what is wrong with the answer got of the engine to the select of the text src: another sum for the values of rows
// that no ORDER BY tells apart from the smallest to the largest than the other way round.
func (o *oracle) sumsMove(t testing.TB, src string, args []any, got answer) string {
	t.Helper()
	if got.err != "" || !stmttest.Adds(src) {
		return ""
	}
	up, down := o.trial(t, stmttest.Reordered(src, false), args, false), o.trial(t, stmttest.Reordered(src, true), args, false)
	if up.err != "" || down.err != "" || slices.Equal(slices.Sorted(slices.Values(up.rows)), slices.Sorted(slices.Values(down.rows))) {
		return ""
	}
	return fmt.Sprintf("%q with %#v: the engine gives %v, and SQLite %v or %v by the order in which it adds rows that tie", src, args, got, up, down)
}

func TestOracle_sumRules(t *testing.T) {
	d := addingDuo(t)
	const without, tied = "sum of a REAL without ORDER BY in the call", "sum of a REAL under an ORDER BY in the call that can tie"
	for _, c := range []struct{ name, src, due string }{
		{"should refuse a sum without an order", "select sum(r) from t", without},
		{"should refuse one behind an OR", "select sum(r) from t where k > 2 or g = 1", without},
		{"should refuse one whose order ties behind an OR", "select sum(r order by g) from t where k > 2 or g = 1", tied},
		{"should let one with an order run behind an OR", "select sum(r order by k) from t where k > 2 or g = 1", ""},
		{"should refuse one behind an OR in an arm of a body", "select * from (select 1.0 as a union select sum(k * 1.0) from t where k >= 2 and (k = 1 or k is null)) as x", without},
	} {
		t.Run(c.name, func(t *testing.T) {
			rules, ok := d.o.sumsOf(t, c.src, nil)
			is.True(t, ok)
			is.Equal(t, 0, len(rules.unsure), c.src)
			var due []string
			if c.due != "" {
				call := strings.Index(c.src, "sum(")
				due = []string{fmt.Sprintf("s4ql: not supported: %v (at offset %v)", c.due, call)}
			}
			is.EqualSlice(t, due, rules.due, c.src)
			is.Equal(t, c.due != "", strings.Contains(d.i.query(c.src).message, "of a REAL"), c.src)
		})
	}
}

func TestSumRules_answered(t *testing.T) {
	o := newOracle(t)
	for _, src := range []string{
		"create table x (k int primary key, g int not null) strict, without rowid", "create table y (g int, k int, i int not null, primary key (g, k)) strict, without rowid",
		"insert into x values (1, 1), (2, 1)", "insert into y values (1, 1, -9223372036854775807), (1, 2, 9223372036854775807), (1, 3, -5)",
	} {
		is.Equal(t, "", o.run(t, src).err)
	}
	const overflow = "1/1: integer overflow"
	for _, c := range []struct {
		name, src string
		got       answer
		judged    bool
	}{
		{"should take an overflow in another order than SQLite's over a join whose rows add alike where they tie", "select x.g, avg(y.i order by y.k desc) from x join y on y.g = x.g group by x.g order by 1", answer{err: overflow, message: overflow, offset: -1}, true},
		{"should not where no order overflows", "select x.g, avg(y.i order by y.k desc) from x join y on y.g = x.g where y.k > 2 group by x.g order by 1", answer{err: overflow, message: overflow, offset: -1}, false},
		{"should not where the order settles the rows of a body", "select avg(i order by k, g) from (select g, k, i from y) as q", answer{err: overflow, message: overflow, offset: -1}, false},
		{"should not where the order settles the rows of a join", "select avg(y.i order by y.k, y.g) from y join x on x.k = y.k", answer{err: overflow, message: overflow, offset: -1}, false},
		{"should not where the order has the key of the table of the argument, whose rows come several times", "select avg(y.i order by y.g, y.k) from x join y on y.g = x.g where y.k > 1", answer{err: overflow, message: overflow, offset: -1}, false},
		{"should not where the order settles the rows of one table", "select avg(y.i order by y.k) from y where g = 1", answer{err: overflow, message: overflow, offset: -1}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, err := stmt.Check(c.src)
			is.NotError(t, err)
			is.Equal(t, "", o.trial(t, c.src, nil, false).err)
			failure := judgeText(t, o, stmttest.Call{Src: c.src, Query: true, Supported: true}, s, c.got)
			is.Equal(t, c.judged, failure == "", failure)
		})
	}
}

func TestOracle_strays_totals(t *testing.T) {
	t.Run("should find the row of a group whose sum has integers and a real before another group overflows", func(t *testing.T) {
		d := newDuo(t, 0, "create table t (k int primary key, g int not null, r real, i int) strict, without rowid",
			"insert into t values (1, 1, 3.0, 1), (2, 1, 1.0, 9007199254740993), (3, 2, 1.0, 9223372036854775807), (4, 2, 1.0, 1)")
		src := "select g, sum(case when k < 2 then r else i end order by k) from t group by g order by g"
		got := d.i.query(src)
		is.EqualSlice(t, []string{"1,real 9.007199254740996e+15"}, got.before)
		r, err := stmttest.Raise(src, 0)
		is.NotError(t, err)
		is.Equal(t, "", d.o.strays(t, r, nil, got.before))
	})

	t.Run("should find the row of a sum over no row, whose name is quoted and whose argument would fail", func(t *testing.T) {
		d := newDuo(t, 0, "create table t (k int primary key) strict, without rowid")
		const src = `select "TOTAL"(1e308 * 10.0 order by k), "sum"(1e308 * 10.0 order by k) from t`
		got := d.i.query(src)
		is.EqualSlice(t, []string{"real 0,null"}, got.rows)
		r, err := stmttest.Raise(src, 0)
		is.NotError(t, err)
		is.Equal(t, "", d.o.strays(t, r, nil, got.rows))
	})
}

func TestOracle_tiedSums(t *testing.T) {
	o := newOracle(t)
	for _, src := range []string{"create table t (k int primary key, h int not null, i int not null) strict, without rowid", "insert into t values (1, 1, 9223372036854775807), (2, 1, 1)"} {
		is.Equal(t, "", o.run(t, src).err)
	}
	const tied, settled = "select avg(i order by h) from t", "select avg(i order by k) from t"
	for _, c := range []struct {
		name, src string
		wrong     bool
	}{
		{"should refuse a value where the order ties and another overflows", tied, true},
		{"should take one of an order that settles the rows", settled, false},
		{"should take one behind a LIMIT", "select h, avg(i order by h) from t group by h order by h limit 1", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			rules, ok := o.sumsOf(t, c.src, nil)
			is.True(t, ok)
			s, err := stmt.Check(c.src)
			is.NotError(t, err)
			is.Equal(t, c.wrong, o.tiedSums(t, c.src, s, nil, rules.tied, answer{rows: []string{"real 4.611686018427388e+18"}}) != "")
		})
	}
}
