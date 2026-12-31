package engine_test

import (
	"cmp"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// openZero is the start of the message of [engine.ErrOpenZero], and the err of its [answer].
const openZero = "s4ql: 0.0 or -0.0 by the order of the rows"

// negativeZeroOf is the message of a negative zero up to the names of the table and the column.
const negativeZeroOf = "s4ql: negative zero for the REAL column "

// someOrders and everyOrder are the orders of the rows of a statement in which SQLite computes its zeros: a few, which rarely miss that the
// order decides one, and so many that none is missed.
const (
	someOrders = 4
	everyOrder = 20_000
)

// openZeroTables are a table whose expression r * s is 0.0 in the rows 1 and 4, -0.0 in 2 and 5, and 3.0 in 3, and one that a
// left join finds rows in.
var openZeroTables = []string{
	"create table t (k int primary key, r real not null, s int not null, g text not null) strict, without rowid",
	"create table u (k int primary key, v real, w real) strict, without rowid",
	"create index t_g on t (g, k)",
	"insert into t values (1, 0.0, 1, 'a'), (2, 0.0, -1, 'a'), (3, 1.5, 2, 'a'), (4, 0.0, 1, 'b'), (5, 0.0, -1, 'c')",
	"insert into u values (1, 0.5, 0.0), (2, 1.5, 0.0)",
}

func TestEngine_openZero(t *testing.T) {
	t.Run("should fail a statement that returns or stores a zero that the order of the rows would decide", func(t *testing.T) {
		tests := []struct{ src, where string }{
			{"select distinct r * s from t order by 1", "in the result column 1"},
			{"select distinct g, r * s as z from t where k < 3 order by g, z", "in the result column 2"},
			{"select r * s, count(*) from t group by r * s order by 1", "in the result column 1"},
			{"select max(k), z from (select k, r * s as z from t) group by z order by z", "in the result column 2"},
			{"select r * s + 1.5, r * s from t group by r * s order by 2", "in the result column 2"},
			{"select min(r * s) from t", "in the result column 1"},
			{"select g, max(r * s) from t where r = 0.0 group by g order by g", "in the result column 2"},
			{"select min(r * s) * 2 from t", "in the result column 1"},
			{"select r * s from t union select 7.5 order by 1", "in the result column 1"},
			{"select 0.0 union select -0.0 order by 1", "in the result column 1"},
			{"select 0.0 union all select -0.0 order by 1", "in the result column 1"},
			{"select r * s as z from t order by z", "in the result column 1"},
			{"select r * s as z, r * s from t order by z", "in the result column 1"},
			{"select r * s as z from t order by z limit 2", "in the result column 1"},
			{"select r * s as z from t order by z desc limit 2", "in the result column 1"},
			{"select z from (select r * s as z from t union all select 1.0 from t) order by z", "in the result column 1"},
			{"select z from (select r * s as z from t order by z limit 1)", "in the result column 1"},
			{"select z, n from (select z, row_number() over (order by z) as n from (select r * s as z from t where k = 1 union all select r * s from t where k = 2)) order by n", "in the result column 1"},
			{"select (select min(r * s) from t)", "in the result column 1"},
			// Groups that tie, and the values of a correlated subquery.
			{"select min(r * s) as z from t where r = 0.0 group by k order by z limit 1", "in the result column 1"},
			{"select min(r * s) as z from t group by k order by z desc", "in the result column 1"},
			{"select z from (select min(r * s) as z from t where r = 0.0 group by k order by z limit 1)", "in the result column 1"},
			// Groups that tie in the terms of the ORDER BY, and not in the others.
			{"select r * s as z from t where r = 0.0 group by r * s, k order by z", "in the result column 1"},
			{"select r * s as z from t where r = 0.0 group by k, r * s order by z desc limit 1", "in the result column 1"},
			{"select z from (select r * s as z from t where r = 0.0 group by r * s, k order by z limit 1)", "in the result column 1"},
			// A real of integers.
			{"select avg(s) * 0 as z from t where r = 0.0 group by k order by z limit 1", "in the result column 1"},
			{"select total(s) * 0 as z from t where r = 0.0 group by k order by z", "in the result column 1"},
			{"insert into u select 7, z, 1.0 from (select min(r * s) as z from t where r = 0.0 group by k order by z limit 1)", "in the REAL column u.v"},
			{"select (select min(i.r * i.s) from t as i where i.k = o.k) as z from t as o order by z limit 1", "in the result column 1"},
			// A value that is computed from the one that ties.
			{"select z * 2.0 from (select r * s as z from t) order by z limit 1", "in the result column 1"},
			{"select z * 2.0 as w, row_number() over (order by z) as n from (select r * s as z from t union all select 1.0) order by w, n", "in the result column 1"},
			{"select z * 2.0 as w, row_number() over (order by z) as n from (select r * s as z from t union all select 1.0) order by n", "in the result column 1"},
			{"insert into u select 7, min(r * s), 1.0 from t", "in the REAL column u.v"},
			{"insert into u select k + 10, 1.0, z from (select max(k) as k, r * s as z from t group by r * s)", "in the REAL column u.w"},
			{"update u set v = (select min(r * s) from t) where k = 1", "in the REAL column u.v"},
		}
		d := newDuo(t, 0, openZeroTables...)
		for _, index := range []string{"", "create index t_s on t (s, r)"} {
			if index != "" {
				d.run(index).ok()
			}
			for _, test := range tests {
				_, err := d.i.c.Exec(t.Context(), test.src)
				if err == nil || err.Error() != openZero+" "+test.where {
					t.Errorf("%v: %v", test.src, err)
				}
				if !d.o.openZeros(t, test.src, nil, everyOrder).Due {
					t.Errorf("%v: SQLite gives one zero in every order", test.src)
				}
			}
			d.same()
		}
	})

	t.Run("should run a statement in which nothing shows which zero a group has", func(t *testing.T) {
		d := newDuo(t, 0, openZeroTables...)
		for _, src := range []string{
			"select count(*) from (select distinct r * s as z from t)",
			"select count(distinct r * s) from t",
			"select count(*) from t group by r * s order by 1",
			"select r * s + 0.0 from t group by r * s order by r * s",
			"select abs(min(r * s)), cast(min(r * s) as text), min(r * s) = 0.0 from t",
			"select distinct r * s + 0.0 from t order by 1",
			"select r * s, count(*) from t group by r * s having r * s > 1.0 order by 1",
			"select distinct r * s from t where r > 0.0 order by 1",
			"select distinct r * s from t where s = 1 order by 1",
			"select min(r * s) from t where s = -1",
			"select r * s as z, k from t order by z, k",
			"select r * s as z from t order by z desc limit 1",
			"select r * s as z from t where s = -1 order by z",
			"select count(*) from (select r * s as z from t union select 0.0)",
			"select g from t where r * s in (0.0, -0.0) order by k",
			"select k from t where r * s in (select r * s from t) order by k",
			"select sum(z order by z), total(z order by z) from (select distinct r * s as z from t)",
			"select n from (select z, row_number() over (order by z) as n from (select r * s as z from t where k = 1 union all select r * s from t where k = 2)) order by n",
			"select count(z) from (select r * s as z from t order by z limit 1)",
			"select z + 0.0 from (select min(r * s) as z from t where r = 0.0 group by k order by z limit 1)",
			"select z * 2.0 + 0.0 from (select r * s as z from t) order by z limit 1",
			// Two values of a row that have one sign, whichever row it is.
			"select x * y from (select r * s as x, r * s * 2.0 as y from t order by x, y limit 1)",
			"select s * 1.0 as x, row_number() over (order by s) as n from (select s from t union all select s from t) order by x, n",
			// A row that the LIMIT leaves out computes no result.
			"select x, 6 / x, z from (select 1 as x, 1.0 * 1 as z union all select 2, 2.0 union all select 0, 3.0) order by x desc, z limit 1",
			"insert into u select 7, min(r * s) + 0.0, 1.0 from t",
			"update u set v = 2.5 where v > (select min(r * s) from t)",
		} {
			if got := d.run(src).got; got.err != "" {
				t.Errorf("%v: %v", src, got.message)
			}
		}
		d.same()
	})

	t.Run("should hold no more rows than the LIMIT takes, and fail for a zero that one that it leaves out turns", func(t *testing.T) {
		h := &events{}
		i := newInstance(t, engine.Options{})
		i.close()
		i.spoolLimit = 2000
		i.open(true, engine.Options{Logger: slog.New(h)})
		is.Equal(t, "", i.exec("create table t (k int primary key, r real not null, s int not null) strict, without rowid").err)
		// The zeros are 0.0 but for one, which neither the first rows nor the last ones have.
		var rows []string
		for k := range 400 {
			r, s := "0.0", 1
			switch {
			case k == 30:
				s = -1
			case k > 40 && k%40 == 0:
				r = "1.5"
			case k > 40 && k%40 == 1:
				r, s = "1.5", -1
			}
			rows = append(rows, fmt.Sprintf("(%v, %v, %v)", k, r, s))
		}
		is.Equal(t, "", i.exec("insert into t values "+strings.Join(rows, ", ")).err)
		for _, buffer := range sortBuffers {
			i.e.SetSortBuffer(buffer)
			for _, test := range []struct{ src, answer string }{
				{"select r * s as z from t where s = 1 order by z limit 3", "real 0,real 0,real 0"},
				{"select r * s as z from t where r = 0.0 order by z limit 3", openZero},
				{"select r * s as z from t where r = 0.0 order by z desc limit 3", openZero},
				// The boundary passes the zeros on its way, and ends at another value or at them.
				{"select r * s as z from t order by z desc limit 3", "real 1.5,real 1.5,real 1.5"},
				{"select r * s as z from t order by z limit 3", "real -1.5,real -1.5,real -1.5"},
				{"select r * s as z from t order by z desc limit 12", openZero},
				{"select r * s as z from t order by z limit 12", openZero},
				// The sort holds the other zero at first, and gives its place to a later row.
				{"select r * s as z from t where k > 22 order by z desc limit 12", openZero},
				{"select min(r * s) as z from t where k > 22 group by k order by z desc limit 12", openZero},
				{"select r * s as z, count(*) over () as n from t where r = 0.0 order by z limit 3", openZero},
				{"select min(r * s) as z from t where r = 0.0 group by k order by z limit 3", openZero},
				{"select min(r * s) as z from t where s = 1 group by k order by z limit 3", "real 0,real 0,real 0"},
				{"select x.r * x.s as z from t as x join t as y on y.k = x.k where x.r = 0.0 order by z limit 3", openZero},
				{"select z from (select r * s as z from t where r = 0.0) order by z limit 3", openZero},
				{"select count(z) from (select r * s as z from t order by z limit 3)", "3"},
			} {
				got := i.query(test.src)
				if test.answer == openZero {
					is.True(t, strings.HasPrefix(got.message, openZero), test.src, got.String()+got.message)
					continue
				}
				is.Equal(t, test.answer, strings.Join(got.rows, ","), test.src, got.message)
			}
			// Each row takes the place of the one before it, and ties with no other.
			got := i.query("select v.n, count(*) over () as c, (select x.r from t as x where x.k = v.n) as z from (select row_number() over (order by k) as n from t where k < 5) as v order by v.n desc limit 1")
			is.Equal(t, "", got.err, got.message)
			ev, _ := h.last(t)
			is.Equal(t, "1", fmt.Sprint(ev["statement.subqueries.runs"]))
		}
	})

	t.Run("should fail where two rows of a tie meet, which have different signs", func(t *testing.T) {
		d := newDuo(t, 0, openZeroTables...)
		_, err := d.i.c.Exec(t.Context(), "with c as (select z from (select r * s as z from t where r = 0.0 union all select 1.0) order by z limit 2) "+
			"select x.z * y.z from c as x join c as y on y.z = x.z order by 1")
		is.Equal(t, openZero+" in the result column 1", fmt.Sprint(err))
	})

	t.Run("should run what a stored REAL alone orders, groups, or limits", func(t *testing.T) {
		d := newDuo(t, 0, openZeroTables...)
		for _, src := range []string{
			"select r from t order by r",
			"select r from t order by r limit 2",
			"select r, r * 2.0 from t order by r desc limit 3",
			"select distinct r from t order by r limit 1",
			"select r, min(k) from t group by r order by r",
			"select r, max(r) from t group by r order by r limit 1",
			"select r from t union all select v from u order by 1",
			"select r from t union select w from u order by 1",
			"select r from (select r from t union all select v from u) order by r limit 3",
			"select r, row_number() over (order by r) from (select r from t where k = 1 union all select r from t where k = 2) order by 2",
		} {
			if got := d.run(src).got; got.err != "" {
				t.Errorf("%v: %v", src, got.message)
			}
		}
	})

	t.Run("should read an index from 0.0 where a condition compares its column with such a zero", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		i.exec("create table t (k int primary key, r real not null, sg int not null) strict, without rowid")
		i.exec("create index r on t (r)")
		i.exec("insert into t values (1, 0.0, 1), (2, 0.0, -1), (3, 1.0, 1)")
		for _, src := range []string{
			"select k from t where r >= (select min(r * sg) from t) order by k", "select k from t where r <= (select min(r * sg) from t) order by k",
		} {
			call := i.typed(src, nil)
			first, second := i.queryCall(src, call), i.queryCall(src, call)
			is.Equal(t, "", first.err, src)
			is.True(t, reflect.DeepEqual(first, second), src)
		}
	})
	t.Run("should give any row first in a random order beside a window", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		i.exec("create table t (k int primary key) strict, without rowid")
		i.exec("insert into t values (-1), (1)")
		given := map[string]bool{}
		for range 100 {
			given[i.query("select k * 0.0, row_number() over (order by k) from t order by random() limit 1").rows[0]] = true
		}
		is.Equal(t, 2, len(given))
	})
	t.Run("should give back what it held of a tie at the end of it", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		i.close()
		i.spoolLimit = 250_000
		i.open(true, engine.Options{})
		i.exec("create table t (k int primary key, s text) strict, without rowid")
		for k := range 100 {
			i.exec(fmt.Sprintf("insert into t values (%v, '%v')", k, strings.Repeat("x", 1000)))
		}
		// The rows and their keys fit once, and not the rows of every tie beside them.
		is.Equal(t, 100, len(i.query("select s, k / 2 as g, k * 0.0 as z from t order by s, g, z").rows))
	})
	t.Run("should give an error that is ErrOpenZero and an evaluation error, and no ErrNegativeZero", func(t *testing.T) {
		d := newDuo(t, 0, openZeroTables...)
		_, err := d.i.c.Exec(t.Context(), "insert into u select 7, min(r * s), 1.0 from t")
		is.Error(t, engine.ErrOpenZero, err)
		is.Error(t, expr.ErrEvaluation, err)
		is.True(t, !errors.Is(err, engine.ErrNegativeZero))
	})
}

// zeroFailure names what the statement src failed for if got is the error of a zero: a -0.0 that it writes, or one that the order
// of the rows decides. It gives "" for any other answer.
func zeroFailure(src string, got answer) string {
	if got.err == openZero {
		return "decided by the order of the rows"
	}
	if !strings.HasPrefix(got.err, negativeZeroOf) {
		return ""
	}
	s, _ := stmt.Check(src)
	switch s := s.(type) {
	case *stmt.Insert:
		switch {
		case s.Conflict.Present():
			return "-0.0 written by an upsert"
		case insertsSelect(s):
			return "-0.0 written by an insert of a select"
		}
		return "-0.0 written by an insert"
	case *stmt.Update:
		return "-0.0 written by an update"
	}
	return "-0.0 written by another statement"
}

// openZeros judges the zeros of the statement src with args, by the database of o, over as many orders of the rows: see
// [stmttest.OpenZeros.Judge]. The database and the count of changes are as they were.
func (o *oracle) openZeros(t testing.TB, src string, args []any, orders int) stmttest.ZeroOrder {
	t.Helper()
	args = oracleArgs(args)
	if slices.ContainsFunc(args, func(a any) bool {
		switch a.(type) {
		case nil, int64, float64, string, []byte:
			return false
		}
		return true
	}) {
		// s4ql refuses the call for the argument.
		return stmttest.ZeroOrder{}
	}
	z, ok := stmttest.OpenZerosOf(src, args, func(table string) []stmttest.TableColumn {
		_, columns := o.columns(t, table)
		return columns
	})
	if !ok || o.prepare(t, z.Text(0)) != nil {
		return stmttest.ZeroOrder{}
	}
	limit := o.limit
	is.NotError(t, o.c.SetLengthLimit(math.MaxInt32))
	o.limit = 0
	for _, src := range stmttest.OpenZeroPragmas(false) {
		is.Equal(t, "", o.step(t, src, nil).err)
	}
	defer func() {
		for _, src := range stmttest.OpenZeroPragmas(true) {
			is.Equal(t, "", o.step(t, src, nil).err)
		}
		o.limit = limit
		is.NotError(t, o.c.SetLengthLimit(cmp.Or(limit, math.MaxInt32)))
	}()
	return z.Judge(orders, "real 0", "real -0", func(text string, optional bool) ([][]string, bool) {
		a := o.step(t, text, args)
		if a.err != "" {
			if err := o.prepare(t, text); err != nil && !optional {
				t.Fatalf("%q: SQLite does not prepare it for other orders of the rows, as %q: %v", src, text, err)
			}
			return nil, false
		}
		rows := make([][]string, len(a.rows))
		for i, row := range a.rows {
			rows[i] = rowValue.FindAllString(row, -1)
		}
		return rows, true
	})
}

// opensZero reports whether s4ql fails for the zeros of the statement src with args. Of the statement that [pair.step] judges,
// the order of the rows decides none, unless the engine says so and more orders show it, or do not tell.
func (o *oracle) opensZero(t testing.TB, src string, args []any) bool {
	t.Helper()
	if o.zeroed == "" {
		return o.openZeros(t, src, args, 100).Due
	}
	if src != o.zeroed || o.engine.err != openZero {
		return false
	}
	z := o.openZeros(t, src, args, everyOrder)
	return z.Due || z.Unsure
}

// judgeZeros judges the call c alone where the order of the rows decides the sign of a zero that it returns or stores: both
// instances must fail with [engine.ErrOpenZero]. done is false for another call, and for one that the engine has another error for,
// which is judged as any other.
func (p *pair) judgeZeros(c stmttest.Call) (failure string, done bool) {
	p.t.Helper()
	run := func(i *instance) answer {
		if c.Query {
			return i.queryValues(c.Src, values(c.Args))
		}
		return i.execValues(c.Src, values(c.Args))
	}
	s, _ := stmt.Check(c.Src)
	orders := someOrders
	_, reads := s.(*stmt.Select)
	if !reads {
		// A write runs once, so its orders are judged before it fails for them.
		orders = 24
	}
	if reads && run(p.i).err == openZero {
		if z := p.o.openZeros(p.t, c.Src, c.Args, everyOrder); !z.Due && !z.Unsure {
			return fmt.Sprintf("%q with %#v: the engine gives %v, and no order of the rows shows two signs", c.Src, c.Args, p.i.last), true
		}
	} else if !p.o.openZeros(p.t, c.Src, c.Args, orders).Due {
		return "", false
	}
	for _, i := range []*instance{p.i, p.other} {
		if i == nil {
			continue
		}
		got := run(i)
		if i == p.i {
			p.last = got
		}
		if got.err == "" {
			return fmt.Sprintf("%q with %#v: the engine gives %v, and the order of the rows decides the sign of a zero", c.Src, c.Args, got), true
		}
		if got.err != openZero {
			return "", false
		}
	}
	p.y.add(c.Src, p.last)
	return "", true
}

// TestEngine_openZero_groups reads the groups of a body or an arm, whose order SQLite takes from a sort, from the loops over the
// tables, or from an ORDER BY in it or around it, with a min or a max that keeps a zero of them.
func TestEngine_openZero_groups(t *testing.T) {
	d := newDuo(t, 0,
		"create table t (k int primary key, v int not null, n int) strict, without rowid",
		"insert into t values (1, 9223372036854775807, null), (2, 1, 1), (3, -1, null)",
		"create table p (a int, b int, v int not null, primary key (a, b)) strict, without rowid",
		"insert into p values (1, 1, 9223372036854775807), (1, 2, 1), (1, 3, -1), (2, 0, -1), (2, 3, 1), (3, 3, -9223372036854775808)",
		"create table q (a int, b int, v int not null, primary key (a, b)) strict, without rowid",
		"insert into q values (1, 1, -1), (2, 1, 1), (3, 1, 9223372036854775807), (4, 1, -2)",
		"create table r (k int primary key, g int not null, x real not null) strict, without rowid",
		"insert into r values (1, 1, -1e100), (2, 1, 1e16), (3, 1, -1e16), (4, 1, 1.0), (5, 1, 1e100), (6, 2, 0.5)")
	var many strings.Builder
	for i := range 61 {
		fmt.Fprintf(&many, ", k + %v", i+1)
	}
	const best, kept = ") group by g order by s desc, g limit 1", "select g, min(x * 0.0) as s from (select "
	for _, src := range []string{
		// The ORDER BY of the first body of a join.
		kept + "max(b.g) as g, max(b.x) as x from (select k from r order by k desc limit 6) as a left join r as b on b.k = a.k group by a.k" + best,
		kept + "max(b.g) as g, max(b.x) as x from (select k from r order by k desc limit 6) as a join r as b on b.k = a.k group by a.k" + best,
		kept + "max(b.g) as g, max(b.x) as x from (select k from r order by k desc limit 6) as a join r as b on b.k = a.k group by a.k, b.g" + best,
		// A shared body, which a count reads first.
		"with d as (select distinct v from t) select count(*) * 1.0 from d join t on t.k = d.v union select min(v * 0.0) from d order by 1",
		"with d as (select distinct v from t) select d.v * 1.0 from d join t on t.k = d.v union select min(v * 0.0) from d order by 1",
		// Two names of one column.
		"select min(n * 0.0) from (select max(v) as n from (select k as a, k as b, v from t) group by v, a, b)",
		"select min(n * 0.0) from (select max(v) as n from (select a, a as c, b, v from p) group by v, b, a, c)",
		"select min(n * 0.0) from (select max(v) as n from (select a, b, b as c, v from p) group by b, c)",
		"select min(n * 0.0) from (select max(v) as n from (select b, b as c, v from p) group by c, b)",
		"select max(z) as z from (select max(v * 0.0) as z from (select k as a, k as b, v from t) group by a, b union select 5.0 order by 1 desc limit 9)",
		"select 1 as one, max(v * 0.0) as z from (select k as a, k as b, v from t) group by a, b union select 1, 5.0 order by 1, 2 desc",
		"select 1 as one, max(v * 0.0) as z from (select k as a, k as b, v from t) group by a, b union select 1, 5.0 order by 1 desc, 2",
		// A column with one value, before and after the first of the key.
		"select min(n * 0.0) from (select max(v) as n from p where b = 3 group by v, a)",
		"select min(n * 0.0) from (select max(v) as n from p where a = 1 group by v, b)",
		"select min(n * 0.0) from (select max(v) as n from p where a in (1) group by v, b)",
		"select min(n * 0.0) from (select max(v) as n from p where a in (1, 2) and b = 3 group by v, a)",
		"select min(n * 0.0) from (select max(v) as n from t where n is null group by v, k, n)",
		"select min(n * 0.0) from (select max(x.v) as n from p as x left join p as y on y.a = x.a and x.a = 1 group by x.b, x.a)",
		"select min(n * 0.0) from (select max(x.v) as n from p as x join p as y on y.a = x.a and x.a = 1 group by x.b, x.a)",
		// What SQLite knows of a column from other conditions than one of the statement's own with a value.
		"select min(n * 0.0) from (select max(v) as n from q where a in (a, 1) and b = 1 group by -v, a)",
		"select min(n * 0.0) from (select max(v) as n from (select a, b, b + 0 as c, v from q where a > 1 order by a desc, b desc limit 3) where c = 1 group by c, a)",
		"select min(n * 0.0) from (select max(y.v) as n from q as x left join q as y on y.a = x.a and y.b = x.b + 0 where x.a > 1 group by y.v, x.a, x.b)",
		"select min(n * 0.0) from (select max(v) as n, max(b) as b from (select a, b, v from q order by b desc, a desc limit 9) group by a, b union all select 1, 1) where b = 1",
		// A body after a table whose rows the terms tell apart.
		"select min(n * 0.0) from (select max(x.v) as n from t as x left join (select a, b from q order by a, b desc limit 9) as y on y.a = x.k group by y.a, -x.v, x.k)",
		"select min(n * 0.0) from (select max(x.v) as n from t as x left join (select a, b from q order by a, b desc limit 9) as y on y.a = x.k group by x.k, -x.v, y.a)",
		"select min(n * 0.0) from (select max(x.v) as n from t as x left join (select a, b from q where a <> 2 order by a, b desc limit 9) as y on y.a = x.k group by y.a, -x.v, x.k)",
		"select min(n * 0.0) from (select max(x.v) as n from t as x left join (select a, b from q where a <> 1 order by a, b desc limit 9) as y on y.a = x.k group by y.a, -x.v, x.k)",
		// 63 terms, and 64.
		kept + "max(g) as g, x from r group by x, k" + many.String() + best,
		kept + "max(g) as g, x from r group by x, k" + many.String() + ", k + 62" + best,
	} {
		t.Run("should give the answer of SQLite to "+src+", or fail where that hangs on the order", func(t *testing.T) { d.run(d.o.inOrder(t, src)) })
	}
}

// TestEngine_openZero_orderedBody does so over an ordered body, whose order SQLite keeps for the groups where it can tell that a term
// has one value.
func TestEngine_openZero_orderedBody(t *testing.T) {
	d := newDuo(t, 0,
		"create table t (k int primary key, v int not null, n int) strict, without rowid",
		"insert into t values (1, 9223372036854775807, null), (2, 1, 1), (3, -1, null)",
		"create table q (a int, b int, v int not null, primary key (a, b)) strict, without rowid",
		"insert into q values (1, 1, -1), (2, 1, 1), (3, 1, 9223372036854775807), (4, 1, -2)")
	for _, src := range []string{
		// What SQLite knows of a column from another condition than one with a constant.
		"select min(n * 0.0) from (select max(v) as n from (select a, b, b as c, v from q where a < 4 order by a desc, b desc limit 3) where b = c and c = 1 group by b, a)",
		"select min(n * 0.0) from (select max(v) as n from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) group by b, a having b = 1)",
		"select min(n * 0.0) from (select max(v) as n from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) group by b, a having b in (1) and max(v) is not null)",
		"select min(n * 0.0) from (select max(v) as n, b from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) group by b, a) where b = 1",
		"select min(n * 0.0) from (select max(v) as n from (select a, b, b + 0 as c, v from q where a > 1 order by a desc, b desc limit 3) where c = cast(1 as integer) group by c, a)",
		"select min(n * 0.0) from (select max(v) as n, b from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) group by b, a union all select 1, 1) where b = 1",
		"select min(n * 0.0) from (select max(y.v) as n from q as x left join (select a, b, v from q where a < 4 order by a desc, b desc limit 3) as y on y.b = x.a where x.a = 1 and x.b = 1 group by y.a)",
		// The HAVING of a grouped select around it, and a WHERE outside that.
		"select b, min(n * 0.0) from (select max(v) as n, b, a from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) group by b, a) group by b having b = 1",
		"select s from (select b, min(n * 0.0) as s from (select max(v) as n, b, a from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) group by b, a) group by b) where b = 1",
		"select b, min(z) as z from (select max(iif(a = 1, 0.0, -0.0)) as z, b, a from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) group by b, a) group by b having b = 1",
		// A named body that two places read.
		"with d as (select max(v) as n, b from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) group by b, a) select min(n * 0.0) from d where b = 1 union all select count(*) from d",
		// A value that is random, of another affinity, or of a subquery.
		"select min(n * 0.0) from (select max(v) as n, b from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) group by b, a) where b = length(randomblob(1))",
		"select min(n * 0.0) from (select max(v) as n from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) where b = cast(1 as integer) group by b, a)",
		"select min(n * 0.0) from (select max(v) as n from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) where b = (select k from t where k = 1) group by b, a)",
		"select min(n * 0.0) from (select max(v) as n from (select a, b, b as c, v from q where a < 4 order by a desc, b desc limit 3) where c in (cast(1 as integer)) group by c, a)",
		// Two conditions on one column, and one that takes its value from another.
		"select min(n * 0.0) from (select max(v) as n from (select a, b, b as c, v from q where a < 4 order by a desc, b desc limit 3) where c = cast(1 as integer) and c = 1 group by c, a)",
		"select min(n * 0.0) from (select max(v) as n from (select a, b, b as c, v from q where a < 4 order by a desc, b desc limit 3) where c = b + 0 and b = 1 group by c, a)",
		"select min(n * 0.0) from (select max(v) as n from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) where b = 1 or b = 1 group by b, a)",
		// The ON of a join, inside and around it.
		"select min(n * 0.0) from (select max(y.v) as n from t as x left join (select a, b, b as c, v from q where a < 4 order by a desc, b desc limit 3) as y on y.b = 1 where x.k = 1 group by y.c, y.b, y.a having y.c = y.b)",
		"select min(n * 0.0) from (select max(y.v) as n from t as x left join (select a, b, b as c, v from q where a < 4 order by a desc, b desc limit 3) as y on y.c = x.k where x.k = 1 group by x.k, y.b, y.a having y.b = x.k + 0)",
		"select min(y.n * 0.0) from t as x join (select max(v) as n, b from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) group by b, a) as y on y.b = x.k where x.k = 1",
		"select min(y.n * 0.0) from t as x left join (select max(v) as n, b from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) group by b, a) as y on y.b = 1 where x.k = 1",
		"select min(n * 0.0) from (select max(x.v) as n from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) as x left join t as y on x.b = 1 and y.k = 1 where y.k > 0 group by x.b, x.a)",
		// Two names of one column.
		"select min(n * 0.0) from (select max(v) as n from (select a, b, b as c, v from (select a, b, v from q where a < 4 order by a desc, b desc limit 3)) where b = 1 group by b, c, a)",
		// A body that only gives on the rows of another: SQLite writes it into the select, with its conditions, constants, and joins.
		"select min(n * 0.0) from (select max(y.v) as n from (select a, b, v from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) where b = 1) as y left join q as x on x.a = y.a and x.b = 9 group by y.b, y.a)",
		"select min(n * 0.0) from (select max(y.v) as n from (select a, 1 as c, v from (select a, b, v from q where a < 4 order by a desc, b desc limit 3)) as y left join q as x on x.a = y.a and x.b = 9 group by y.c, y.a)",
		"select min(n * 0.0) from (select max(y.v) as n from (select a, b, b as c, v from (select a, b, v from q where a < 4 order by a desc, b desc limit 3)) as y left join q as x on x.a = y.a and x.b = 9 where y.c = 1 group by y.b, y.a)",
		"select min(n * 0.0) from (select max(y.v) as n from (select s.a, s.v from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) as s left join q as r on r.a = s.a and r.b = 9) as y left join q as x on x.a = y.a and x.b = 9 group by y.a)",
		// An EXISTS, of which SQLite makes a join.
		"select min(n * 0.0) from (select max(v) as n from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) as y where exists (select 1 from t where t.k = y.b and t.k = 1) group by b, a)",
		"select min(n * 0.0) from (select max(v) as n from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) as y where exists (select 1 from t where t.k = 1 and y.b = 1) group by b, a)",
		"select min(n * 0.0) from (select max(v) as n, b from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) group by b, a) as y where exists (select 1 from t where t.k = y.b and t.k = 1)",
		"select min(n * 0.0) from (select max(v) as n from (select a, b, v from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) as s where exists (select 1 from t where t.k = 1 and s.b = 1)) group by b, a)",
		// A column around the groups that has one value itself.
		"select min(y.n * 0.0) from (select 1 as c, k from t) as x join (select max(v) as n, b from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) group by b, a) as y on y.b = x.c where x.k = 1",
		"select min(y.n * 0.0) from (select max(v) as n, b from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) group by b, a) as y join t as x on x.k = y.b where x.k = 1",
		// A computed column of a body that only gives on.
		"select min(n * 0.0) from (select max(y.v) as n from (select b + 0 as c, a, v from (select a, b, v from q where a < 4 order by a desc, b desc limit 3)) as y join t as x on x.k = y.a where y.c = 1 group by y.c, y.a)",
		// A column that the body gives twice.
		"select min(n * 0.0) from (select max(v) as n from (select a as d, a, b, v from q where a < 4 order by a desc, b desc limit 3) group by a)",
		"select min(n * 0.0) from (select max(v) as n from (select a as d, a, b, v from q where a < 4 order by a desc, b desc limit 3) group by d)",
		"select min(n * 0.0) from (select max(v) as n from (select a, a as d, b, v from q where a < 4 order by a desc, b desc limit 3) group by a)",
		"select min(n * 0.0) from (select max(v) as n from (select a, a as d, b, v from q where a < 4 order by a desc, b desc limit 3) group by d)",
		"select min(n * 0.0) from (select max(v) as n from (select a, a as d, b, v from q where a < 4 order by d desc, b desc limit 3) group by a)",
		"select min(n * 0.0) from (select max(v) as n from (select a, a as d, b, v from q where a < 4 order by d desc, b desc limit 3) group by d)",
		"select min(n * 0.0) from (select max(v) as n from (select a as a, a as d, b, v from q where a < 4 order by a desc, b desc limit 3) group by a)",
		"select min(n * 0.0) from (select max(v) as n from (select a as a, a as d, b, v from q where a < 4 order by a desc, b desc limit 3) group by d)",
		"select min(n * 0.0) from (select max(v) as n from (select a as a, a as d, b, v from q where a < 4 order by q.a desc, b desc limit 3) group by a)",
		"select min(n * 0.0) from (select max(v) as n from (select a as a, a as d, b, v from q where a < 4 order by q.a desc, b desc limit 3) group by d)",
		"select min(n * 0.0) from (select max(v) as n from (select a as c, a as d, b, v from q where a < 4 order by a desc, b desc limit 3) group by c)",
		"select min(n * 0.0) from (select max(v) as n from (select a as c, a as d, b, v from q where a < 4 order by a desc, b desc limit 3) group by d)",
		// A position, and a *, beside another column of the name.
		"select min(n * 0.0) from (select max(v) as n from (select a, a, b, v from q where a < 4 order by 1 desc, b desc limit 3) group by a)",
		"select min(n * 0.0) from (select max(v) as n from (select *, b as a from q where a < 4 order by a desc, b desc limit 3) group by a)",
		"select min(n * 0.0) from (select max(v) as n from (select q.*, a as c from q where a < 4 order by c desc, b desc limit 3) group by c)",
		// A body without an ORDER BY before the ordered one of a join.
		"select min(n * 0.0) from (select max(y.v) as n from (select k from t where k = 1) as x left join (select a, b, v from q where a < 4 order by a desc, b desc limit 3) as y on y.b = x.k group by x.k, y.b, y.a having y.b = x.k + 0)",
		// A key of the table before the body, after a column that has one value for each row of the table: SQLite gives the groups by the key alone.
		"select min(n * 0.0) from (select max(y.v) as n from t as x join (select a, b, v from q order by b desc, a desc limit 9) as y on y.a = x.n group by y.a, x.k)",
		"select min(n * 0.0) from (select max(y.v) as n from t as x left join (select a, b, v from q order by b desc, a desc limit 9) as y on y.a = x.n group by y.a, x.k)",
		// An equality that does not hold for every row: in the ON of a left join, and on one side of an OR.
		"select min(n * 0.0) from (select max(x.v) as n from t as x left join (select a, b from q order by b, a limit 3) as y on y.a = 1 and y.b = x.k group by y.a, x.k)",
		"select min(n * 0.0) from (select max(x.v) as n from t as x cross join (select k, v from t order by k limit 3) as y on y.v = x.v where x.v = 1 or x.n is null group by y.v, x.k)",
		// An EXISTS that SQLite reads before the body.
		"select min(n * 0.0) from (select max(v) as n from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) as y where exists (select 1 from t) group by a)",
		"select min(n * 0.0) from (select max(v) as n from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) as y where exists (select 1 from t where t.k > 0 and t.n >= y.b) group by a)",
		"select min(n * 0.0) from (select max(v) as n from (select a, v from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) as s where exists (select 1 from t where t.k > 0)) as y group by a)",
		// A held body that SQLite reads backward for the order of its groups.
		"select y.b, min(y.v * 0.0) from t as x left join (select b, a, v from q order by b desc, a desc limit 9) as y on y.b = x.k where x.k = 1 group by y.b order by y.b",
		"select y.b, min(y.v * 0.0) from t as x left join (select b, a, v from q order by 1, a limit 9) as y on y.b = x.k where x.k = 1 group by y.b order by y.b desc limit 3",
		"select y.b, min(y.v * 0.0) from t as x left join (select b, a, v from q order by b desc, a desc limit 9) as y on y.b = x.k where x.k < 3 group by y.b",
		"with w as (select a, b, v from q order by b desc, a desc limit 9) select b, s from (select b, min(v * 0.0) as s from w group by b order by b limit 5) union all select 0, count(*) from w",
		"with w as (select a, b, v from q order by b desc, a desc limit 9), u as (select b, min(v * 0.0) as s from w group by b order by b limit 5) select s from u union all select count(*) from u",
		"select x.k, 0 from t as x union select y.b, min(y.v * 0.0) from t as x left join (select b, a, v from q order by b desc, a desc limit 9) as y on y.b = x.k where x.k = 1 group by y.b order by 1",
		// A window function, for which SQLite can drop the ORDER BY.
		"select min(n * 0.0) from (select max(v) as n from (select a, b, v, row_number() over (order by a desc, b desc) as r from q where a < 4 order by a desc, b desc limit 3) group by a)",
		// A computed column and a column twice in a body that only gives on, which a constant keeps apart.
		"select min(n * 0.0) from (select max(v) as n from (select a, b + 0 as c, v, 1 as d from (select a, b, v from q where a < 4 order by a desc, b desc limit 3)) where c = 1 group by c, a)",
		"select min(n * 0.0) from (select max(v) as n from (select a, b, b as c, v, 1 as d from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) where b = 1) group by b, a)",
		"select min(n * 0.0) from (select max(v) as n from (select a, v, 1 as c from (select a, b, v from q where a < 4 order by a desc, b desc limit 3)) group by c, a)",
		// A constant, a parameter's place, and a term that the ORDER BY has first.
		"select min(n * 0.0) from (select max(v) as n from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) where b = 1 group by b, a)",
		"select min(n * 0.0) from (select max(v) as n from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) where b = 1 and a > 0 group by b, a)",
		"select min(n * 0.0) from (select max(v) as n from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) group by a, b having b = 1)",
		"select min(n * 0.0) from (select max(v) as n, a from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) group by a) where a = 1",
		// The two orders are one.
		"select min(n * 0.0) from (select max(v) as n from (select a, b, v from q order by a, b limit 3) group by b, a having b = 1)",
		"select min(n * 0.0) from (select max(v) as n, b from (select a, b, v from q order by b, a limit 3) group by b, a) where b = 1",
		// A join on the key around the groups.
		"select min(y.n * 0.0) from (select max(v) as n, b, a from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) group by b, a) as y join t as x on x.k = y.b",
		"select x.k, max(y.n) from t as x join (select max(v) as n, b, a from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) group by b, a) as y on y.b = x.k group by x.k order by x.k",
		// A list of more than one value, and a subquery.
		"select min(n * 0.0) from (select max(v) as n from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) where b in (1, 2) group by b, a)",
		"select min(n * 0.0) from (select max(v) as n from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) where b in (select k from t) group by b, a)",
		// A constant beside a left join of another table, and an EXISTS that says nothing of a term.
		"select min(n * 0.0) from (select max(r.v) as n from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) as r left join t as x on x.k = r.a where r.b = 1 group by r.b, r.a)",
		"select min(n * 0.0) from (select max(v) as n from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) as y where not exists (select 1 from t where t.k = 9 and y.b = 1) group by b, a)",
		// A term that stands twice under two names.
		"select b, min(n * 0.0) from (select max(v) as n, b from (select a, b, a as d, v from (select a, b, v from q where a < 4 order by a desc, b desc limit 3)) group by a, d, b) group by b having b = 1 order by b",
		// A position beside a computed column.
		"select min(n * 0.0) from (select max(v) as n from (select a, b, b + 0 as c, v from q where a < 4 order by 1 desc, b desc limit 3) group by a)",
		// An equality that says nothing of its column.
		"select b, min(n * 0.0) from (select max(v) as n, c as b from (select a, b + 0 as b, b as c, v from (select a, b, v from q where a < 4 order by a desc, b desc limit 3)) where b = c group by c, a) group by b order by b",
		// A body that shows one column twice below the ordered one.
		"select min(n * 0.0) from (select max(v) as n from (select a, c, b, v from (select a, a as c, b, v from q) where a < 4 order by a desc, b desc limit 3) group by a)",
		// Groups that an ORDER BY of their own puts in one order.
		"select min(n * 0.0) from (select max(v) as n from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) where b = 1 group by b, a order by a desc, b limit 9)",
		"select min(n * 0.0) from (select max(v) as n from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) where b = 1 group by b, a order by count(*), b, a limit 9)",
		"select min(n * 0.0) from (select a as c, max(v) as n from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) where b = 1 group by b, a order by c, b limit 9)",
		// A common table expression that is read once.
		"with w as (select b, a, v from q order by b desc, a desc limit 9) select b, min(v * 0.0) from w group by b order by b",
		// A body that SQLite cannot read backward, or whose rows the groups do not show.
		"select b, min(v * 0.0) from (select b, a, v from q order by b desc, a desc limit 9) group by b order by b",
		"select y.b, count(y.v), max(y.v) from t as x left join (select b, a, v from q order by b desc, a desc limit 9) as y on y.b = x.k where x.k = 1 group by y.b order by y.b",
		"select y.b, min(y.v * 0.0) from t as x left join (select b, a, v from q order by b desc, a desc limit 9) as y on y.b = x.k where x.k = 1 group by y.b order by y.b desc",
		"select y.b, min(y.v * 0.0) from t as x left join (select b, a, v from q order by a desc, b desc limit 9) as y on y.b = x.k where x.k = 1 group by y.b order by y.b",
		// The key of the table before the body, first of the terms or under an ORDER BY of their own.
		"select min(n * 0.0) from (select max(y.v) as n from t as x join (select a, b, v from q order by b desc, a desc limit 9) as y on y.a = x.n group by x.k, y.a)",
		"select min(n * 0.0) from (select max(y.v) as n from t as x join (select a, b, v from q order by b desc, a desc limit 9) as y on y.a = x.n group by y.a, x.k order by y.a, x.k limit 9)",
		// A term with the value of a column of the ordered body.
		"select min(n * 0.0) from (select max(y.v) as n from t as x join (select a, b, v from q order by a, b desc limit 4) as y on y.b = x.k group by x.k, x.n, y.a)",
		// The largest of integers.
		"select max(n), min(n) from (select max(v) as n, b from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) group by b, a) where b = 1",
		// A body that only gives on the rows of another.
		"select min(n * 0.0) from (select max(y.v) as n from (select a, b, v from (select a, b, v from q where a < 4 order by a desc, b desc limit 3)) as y left join q as x on x.a = y.a and x.b = 9 group by y.a)",
		"select min(n * 0.0) from (select max(y.v) as n from (select v, a from (select v, b, a from (select a, b, v from q where a < 4 order by a desc, b desc limit 3))) as y left join q as x on x.a = y.a and x.b = 9 group by y.a)",
		"select min(n * 0.0) from (select max(y.v) as n from (select a, b, v from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) where v <> 2) as y left join q as x on x.a = y.a and x.b = 9 group by y.a)",
		"select min(n * 0.0) from (select max(y.v) as n from (select a + 0 as c, a, v from (select a, b, v from q where a < 4 order by a desc, b desc limit 3)) as y left join q as x on x.a = y.a and x.b = 9 group by y.a)",
		"select min(n * 0.0) from (select max(y.v) as n from (select distinct a, v from (select a, b, v from q where a < 4 order by a desc, b desc limit 3)) as y left join q as x on x.a = y.a and x.b = 9 group by y.a)",
		"select min(n * 0.0) from (select max(y.v) as n from (select a, v from (select a, b, v from q where a < 4 order by a desc, b desc limit 3)) as y left join q as x on x.a = y.a and x.b = 9 where y.v <> 5 group by y.a)",
		// Nothing shows the order.
		"select count(*), count(distinct n) from (select max(v) as n, b from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) group by b, a) where b = 1",
		"select n from (select max(v) as n, b from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) group by b, a) where b = 1 order by n",
		// The condition says nothing of a term.
		"select min(n * 0.0) from (select max(v) as n from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) where v = 1 group by b, a)",
		"select min(y.n * 0.0) from (select max(v) as n, a from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) group by a) as y join t as x on x.k = y.a",
	} {
		t.Run("should give the answer of SQLite to "+src+", or fail where that hangs on the order", func(t *testing.T) { d.run(d.o.inOrder(t, src)) })
	}
}

// TestEngine_openZero_bodies reads a body with a DISTINCT, groups, or an ORDER BY beside a min or a max, which keeps a zero of it.
func TestEngine_openZero_bodies(t *testing.T) {
	setup := []string{
		"create table t (k int primary key, a int not null, z real not null, v int not null) strict, without rowid",
		"insert into t values (1, 3, 0.0, 9223372036854775807), (2, 1, 0.0, 2), (3, 2, 0.1, -9223372036854775807), (4, 2, 0.0, 3), (5, 1, 0.0, -3), (6, 3, 0.7, 5), (7, 2, -1e16, 8), (8, 1, 1e16, 1)",
		"create table u (k int primary key, r int not null) strict, without rowid",
		"insert into u values (1, 2), (2, 1), (3, 3)",
	}
	same := func(t *testing.T, srcs ...string) {
		t.Helper()
		d := newDuo(t, 0, setup...)
		for _, src := range srcs {
			d.run(d.o.inOrder(t, src))
		}
	}
	const both = "(select k, a, z from t where k > 3 union all select k, a, z from t where k < 4)"

	t.Run("should do so for a distinct over a body or a join", func(t *testing.T) {
		same(t,
			"select min(z), max(z) from (select distinct a, z from "+both+") where a < 3",
			"select min(z) from (select distinct z, a from "+both+")",
			"select max(z) from (select distinct z, a from "+both+")",
			"select min(z) from (select distinct a, z from "+both+")",
			"select a, max(z), min(z) from (select distinct a, z, k from "+both+") group by a order by a",
			"select distinct z from (select distinct z, a from "+both+") order by z",
			"select max(z) from (select distinct z, a from "+both+" union all select 0.3, 1)",
			"select min(z) from (select distinct z, a from "+both+" where a > 1 union all select z, a from t)",
			"select min(z), max(z) from (select distinct t.z, t.a from u join t on t.k = u.r)",
			"select max(z) from (select distinct z, a from (select z, a, k from t order by k desc limit 7))",
			"select max(x.z) from (select distinct z, a from "+both+") as x join u on u.k = x.a where x.z < 0.05",
			"select count(*), count(distinct z) from (select distinct z, a from "+both+")",
		)
	})

	t.Run("should do so for the groups of a body whose order by keeps them together", func(t *testing.T) {
		const body = "(select k, a, z from t order by a desc, k desc limit 7)"
		same(t,
			"select min(m) from (select a, min(z) as m from "+body+" group by a)",
			"select min(m) from (select k, min(z) as m from "+body+" group by k)",
			"select min(m) from (select min(z) as m from "+body+" group by a, k)",
			"select min(m) from (select min(z) as m from "+body+" group by k, a)",
			"select min(m) from (select min(z) as m from "+body+" where a = 2 group by a, k)",
			"select min(m) from (select min(z) as m from "+body+" where k > 1 group by a + 0)",
			"select min(m) from (select max(z) as m from (select a, z from t union select r, 0.0 from u order by 1 desc, 2 limit 9) group by a)",
			"select min(m) from (select max(z) as m from (select a, z from t union select r, 0.0 from u) group by a)",
			"select min(m) from (select q, min(z) as m from (select a + 0 as q, z, k from t order by q desc, k limit 7) group by q)",
			"select max(m) as m from (select k, a, z from t order by a desc, k desc limit 7) as x join (select 1 as one, -0.0 as m) as y on y.one = 1 group by a union select 5.0 order by 1 desc",
		)
	})

	t.Run("should do so for the groups of an arm of a compound with an order by", func(t *testing.T) {
		same(t,
			"select max(z) as z from "+both+" where z <= 0.0 group by a, k - a union select 5.0 order by 1 desc",
			"select max(z) as z from "+both+" where z <= 0.0 group by a union select 5.0 order by 1 desc",
			"select max(z) as z from t where z <= 0.0 group by a union select 5.0 order by 1 desc",
			"select max(z) as z from t where z <= 0.0 group by k union select 5.0 order by 1 desc",
			"select 1 as one, max(z) as z from "+both+" where z <= 0.0 group by a, k union select 1, 5.0 order by 2 desc",
			"select 1 as one, max(z) as z from "+both+" where z <= 0.0 group by a, k union select 1, 5.0 order by 1, 2 desc",
			"select 1 as one, max(z) as z from "+both+" where z <= 0.0 group by a, k union select 1, 5.0 order by 2 desc, 1 limit 2",
			"select max(z) as z from "+both+" where z <= 0.0 group by a union all select 5.0 union select 6.0 order by 1 desc",
			"select 1 as one, max(t.z) as z from t join u on u.k = t.a where t.z <= 0.0 group by t.a, u.r union select 1, 5.0 order by 2 desc, 1",
			"select 1 as one, max(t.z) as z from t join u on u.k = t.a where t.z <= 0.0 group by t.k, u.r union select 1, 5.0 order by 2 desc, 1",
			"select z from (select max(z) as z from "+both+" where z <= 0.0 group by a union select 5.0 order by 1 desc limit 3) order by z limit 9",
		)
	})
	t.Run("should do so for the groups of a table by the columns that it stores first", func(t *testing.T) {
		for _, by := range []string{"a, k", "k, a", "z, a, k", "v, k", "z, k", "a + 0, k", "a - k, k", "k + 0, k", "k + 0", "a", "a, z", "v, z, a, k"} {
			const from = "select max(z) as m from t where z <= 0.0 group by "
			same(t,
				from+by+" union select 5.0 order by 1",
				from+by+" union select 5.0 order by 1 desc",
				"select 1 as one, max(z) as z from t where z <= 0.0 group by "+by+" union select 1, 5.0 order by 1 desc, 2 desc",
				"select min(m), max(m) from ("+from+by+")",
				"select min(m), max(m) from (select max(z) as m from t where a = 2 group by "+by+")",
				"select min(m), max(m) from (select max(t.z) as m from t join u on u.k = t.a where t.z <= 0.0 group by t."+strings.ReplaceAll(strings.ReplaceAll(by, ", ", ", t."), "- k", "- t.k")+")",
			)
		}
	})
}

// TestEngine_openZero_arms reads groups over the rows of a UNION ALL, of which one arm has an order.
func TestEngine_openZero_arms(t *testing.T) {
	const (
		first  = "(select k, v, z from (select k, v, z from t order by k desc limit 9) union all select 5, 0, 2.0)"
		second = "(select 5 as k, 0 as v, 2.0 as z union all select k, v, z from (select k, v, z from t order by k desc limit 9))"
	)
	for _, src := range []string{
		"select min(n * 0.0) as s from (select k, max(v) as n from FROM group by k)",
		"select n, count(*) as c from (select k, max(z) as n from FROM group by k) group by n",
		"select distinct n from (select k, max(z) as n from FROM where k < 9 group by k)",
		"with x as (select k, max(v) as n from FROM group by k) select min(n * 0.0), count(*) from x",
		"select min(n * 0.0) from (select max(v) as n from FROM group by k, v)",
		"select max(z) from (select max(z) as z from FROM where z <= 0.0 group by k union select -1.0 order by 1 desc limit 9)",
		"select max(z) from (select z, count(*) over () as n from (select max(z) as z from FROM where z <= 0.0 group by k))",
		// A body that gives on the rows of the UNION ALL.
		"select min(n * 0.0) from (select k, max(v) as n from (select k, v from FROM where v <> 7) group by k)",
		// One arm of three, and an arm in an arm.
		"select min(n * 0.0) from (select k, max(v) as n from (select k, v, z from FROM union all select 6, 0, 1.0) group by k)",
		"select min(n * 0.0) from (select x.k, max(x.v) as n from FROM as x group by x.k)",
	} {
		for _, from := range []string{first, second} {
			src := strings.ReplaceAll(src, "FROM", from)
			t.Run("should give the answer of SQLite to "+src, func(t *testing.T) {
				d := newDuo(t, 0, "create table t (k int primary key, v int not null, z real not null) strict, without rowid",
					"insert into t values (1, 9223372036854775807, 0.0), (2, 1, 1.0), (3, -1, 0.0)",
					"create table d (k int primary key, v int, z real) strict, without rowid")
				d.paths(src)
			})
		}
	}

	t.Run("should store no row where the sum of such groups overflows in SQLite", func(t *testing.T) {
		d := newDuo(t, 0, "create table t (k int primary key, v int not null, z real not null) strict, without rowid",
			"insert into t values (1, 9223372036854775807, 0.0), (2, 1, 1.0), (3, -1, 0.0)",
			"create table d (k int primary key, v int) strict, without rowid")
		d.run("insert into d select 1, sum(n) from (select k, max(v) as n from " + first + " group by k)").is("1/1: integer overflow")
		d.same()
	})
}

// TestEngine_openZero_window reads groups beside a window function in an arm of a compound with an ORDER BY.
func TestEngine_openZero_window(t *testing.T) {
	d := newDuo(t, 0,
		"create table w (k int primary key, v int not null) strict, without rowid",
		"insert into w values (1, -1), (2, 1)")
	for _, from := range []string{"(select k, v from w order by k desc limit 9)", "(select k, v from w order by k limit 9)", "w"} {
		for _, over := range []string{", count(*) over () as n", ", 1 as n"} {
			for _, by := range []string{"1 desc, 2", "1, 2", "2 desc, 1 desc"} {
				for _, compound := range []string{"union", "union all"} {
					tail := " order by " + by + " limit 9"
					if compound == "union all" {
						// Its rows can be 0.0 and -0.0, which tie.
						tail = ""
					}
					src := fmt.Sprintf("select min(z) from (select v * 0.0 as z%v from %v group by v, k %v select 2.0, 1%v)", over, from, compound, tail)
					t.Run("should give the answer of SQLite to "+src, func(t *testing.T) {
						d.paths(src)
					})
				}
			}
		}
	}

	t.Run("should do so in a UNION itself", func(t *testing.T) {
		d.paths("select v * 0.0 as z, count(*) over () as n from w group by v, k union select 2.0, 1 order by 1 desc, 2")
	})
}
