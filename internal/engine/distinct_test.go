package engine_test

import (
	"fmt"
	"log/slog"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// distinctDuo of two tables with rows that repeat: p with an index on two columns, and one that
// holds a real descending, and c with an index on the column that joins it to p.
func distinctDuo(t *testing.T, limit int) *duo {
	t.Helper()
	return newDuo(t, limit,
		"create table p (k int primary key, a int, r real, s text, b blob) strict, without rowid",
		"create index pas on p (a, s)",
		"create index pr on p (r desc)",
		"create table c (k int primary key, p int, v text) strict, without rowid",
		"create index cp on c (p)",
		"create table one (n int primary key) strict, without rowid",
		"create table e (k int primary key, a int) strict, without rowid",
		"insert into p values (1, 1, 1.5, 'x', x'00')",
		"insert into p values (2, 1, 0.0, 'x', x'00')",
		"insert into p values (3, null, 0.0, null, null)",
		"insert into p values (4, 2, 1.5, 'X', x'')",
		"insert into p values (5, null, null, null, null)",
		"insert into p values (6, 1, 1.5, 'y', x'00')",
		"insert into p values (7, 2, 1.5, 'X', x'0000')",
		"insert into c values (1, 1, 'x')",
		"insert into c values (2, 1, 'x')",
		"insert into c values (3, 6, null)",
		"insert into c values (4, 4, 'z')",
		"insert into c values (5, null, 'x')",
		"insert into one values (1)",
	)
}

func TestEngine_distinct(t *testing.T) {
	// Each list has the rows of SQLite in its order.
	t.Run("should give the rows of SQLite once each, over a table and over a join", func(t *testing.T) {
		d := distinctDuo(t, 0)
		for _, src := range []string{
			"select distinct a from p order by 1", "select distinct a, s from p order by 1, 2", "select distinct s, a from p order by 1, 2", "select distinct r from p order by 1",
			"select distinct b from p order by 1", "select distinct * from p order by k", "select distinct k from p order by k", "select distinct a, a from p",
			"select distinct a, k from p", "select distinct *, a from p", "select distinct a, * from p", "select distinct 1 from p",
			"select distinct 1, a from p", "select distinct 1, 'a', null from p", "select distinct 1 from e", "select distinct a from e",
			"select distinct a + 1 from p", "select distinct a + 1, a from p", "select distinct a + 1, a + 1 from p", "select distinct a * 0 from p",
			"select distinct a * -1.0 from p", "select distinct lower(s) from p", "select distinct lower(s) as s from p", "select distinct s as a, a as s from p",
			"select distinct a is null from p", "select distinct a = 1, s from p", "select distinct hex(b), a from p", "select distinct 1 + 1 from p",
			"select distinct exists (select * from c) from p", "select distinct exists (select * from e), a from p",
			"select distinct a from p where a = 1", "select distinct a, s from p where a = 1", "select distinct a, s, r from p where a is null",
			"select distinct a from p where k = 1", "select distinct a from p where k = 9", "select distinct a from p where a = null",
			"select distinct s from p where a = 1", "select distinct s from p where k > 2", "select distinct r from p where r > 0.0",
			"select distinct a from p where k > 1 and k < 7", "select distinct a from p where a in (1, 2)", "select distinct a from p where a = (select n from one)",
			"select all a from p", "select distinct 1", "select distinct 1, 1, null", "select distinct exists (select * from p)",
			"select distinct a from p join c on c.p = p.k", "select distinct a, v from p join c on c.p = p.k", "select distinct v from p left join c on c.p = p.k",
			"select distinct v, a from p left join c on c.p = p.k", "select distinct p.* from p join c on c.p = p.k", "select distinct p.*, v from p left join c on c.p = p.k",
			"select distinct * from p join c on c.p = p.k", "select distinct c.* from p left join c on c.p = p.k", "select distinct a + c.k * 0, v from p join c on c.p = p.k",
			"select distinct 1 from p join c on c.p = p.k", "select distinct a from p left join c on c.p = p.k where v is null",
			"select distinct x.a from p x", "select distinct p.a, p.s from p",
		} {
			src := d.o.inOrder(t, src)
			r := d.run(src)
			r.ok()
			is.EqualSlice(t, d.o.run(t, src).rows, r.got.rows, src)
		}
	})

	t.Run("should give the rows in the order of an ORDER BY of terms of the list", func(t *testing.T) {
		d := distinctDuo(t, 0)
		for _, src := range []string{
			"select distinct a from p order by a", "select distinct a from p order by a desc", "select distinct a, s from p order by a, s",
			"select distinct a, s from p order by a desc, s desc", "select distinct a, s from p order by a, s desc", "select distinct s, a from p order by a, s",
			"select distinct s, a from p order by s, a desc", "select distinct r from p order by r", "select distinct r from p order by r desc", "select distinct b from p order by b desc",
			"select distinct * from p order by k desc", "select distinct * from p order by a, k desc", "select distinct lower(s) as x from p order by x desc",
			"select distinct lower(s) from p order by lower(s)", "select distinct a + 1, s from p order by a + 1 desc, s", "select distinct a as s, s as a from p order by a, s",
			"select distinct a, 1 as x from p order by x, a", "select distinct a, 1 + 1 as x from p order by x desc, a", "select distinct a, ? as x from p order by x, a",
			"select distinct a from p where a = 1 order by a", "select distinct s from p where a = 1 order by s desc", "select distinct s, k from p where a = 1 order by k desc",
			"select distinct a, v from p left join c on c.p = p.k order by a desc, v", "select distinct p.* from p join c on c.p = p.k order by p.k desc",
			"select distinct * from p join c on c.p = p.k order by c.k desc, p.k", "select distinct a + 1 as x, v from p join c on c.p = p.k order by x, v desc",
			"select distinct a + 1, s, a + 1 from p order by a + 1, s", "select distinct a + 1 as x, a + 1 as y from p order by x", "select distinct a + 1 as x, a + 1 from p order by a + 1 desc",
		} {
			for _, limit := range []string{"", " limit 0", " limit 1", " limit 2", " limit 3", " limit 100"} {
				var args []any
				if strings.Contains(src, "?") {
					args = []any{int64(7)}
				}
				for range 2 {
					got := d.i.queryValues(src+limit, values(args))
					want := d.o.run(t, src+limit, args...)
					is.Equal(t, want.String(), got.String(), src+limit+" "+got.message)
					is.EqualSlice(t, want.rows, got.rows, src+limit)
				}
			}
		}
	})

	t.Run("should drop the duplicates of a scalar subquery, and leave those of EXISTS out of account", func(t *testing.T) {
		d := distinctDuo(t, 0)
		for _, src := range []string{
			"select k from p where a = (select distinct a from p where a = 1) order by k", "select k from p where a = (select distinct a from p where k < 3) order by k",
			"select k from p where a = (select distinct a from p where a is null) order by k", "select k from p where a = (select distinct a from p where k > 9) order by k",
			"select k from p where a = (select distinct a from p order by a desc limit 1) order by k", "select k from p where a = (select distinct a from p order by a limit 1) order by k",
			"select k from p where a = (select distinct a from p order by a limit 0) order by k", "select k from p where s = (select distinct v from c where p = 1) order by k",
			"select k from p where a = (select distinct * from one) order by k", "select k from p where k = (select distinct k from c where k = 2)",
			"select k from p where a = (select distinct a from p where s = 'x' order by a) order by k", "select k from p where a = (select all n from one) order by k",
			"select k from p where exists (select distinct a from p where a = 1) order by k", "select k from p where exists (select distinct 7 / (a - 1) from p) order by k",
			"select k from p where exists (select distinct a from p order by k limit 1) order by k", "select k from p where exists (select distinct a from p order by a limit 0) order by k",
			"select k from p where exists (select distinct a from p limit 1) order by k", "select k from p where exists (select distinct 1 from e limit 1)",
			"select k from p where exists (select distinct * from e)", "delete from p where a = (select distinct a from p where s = 'y')",
			"update c set v = 'q' where p = (select distinct k from p where k = 1)",
		} {
			d.run(d.o.inOrder(t, src)).ok()
		}
		d.same()
		// SQLite takes the first row of several.
		got := d.i.query("select k from p where a = (select distinct a from p) order by k")
		is.Error(t, stmttest.ErrSubqueryRows, got.eval)
	})

	t.Run("should fail for a group with both zeros, unless nothing shows which it has", func(t *testing.T) {
		d := newDuo(t, 0, "create table t (k int primary key, x real) strict, without rowid", "insert into t values (1, -1.0)", "insert into t values (2, 1.0)", "insert into t values (3, 0.0)")
		for _, q := range []string{"select distinct x * 0.0 from t order by 1", "select distinct -x * 0.0 from t order by 1", "select distinct x * 0.0, 1 from t order by x * 0.0", "select distinct x * 0.0 = 0.0 from t order by 1"} {
			d.run(q)
		}
	})

	t.Run("should compute the list for a duplicate too, and give the rows before its error only where nothing sorts", func(t *testing.T) {
		d := newDuo(t, 0, "create table t (k int primary key, a int, z int) strict, without rowid", "create index ta on t (a)",
			"insert into t values (1, 1, 1)", "insert into t values (2, 2, 1)", "insert into t values (3, 2, 0)")
		for _, q := range []string{"select distinct a, 1 / z from t order by 1, 2", "select distinct a, 1 / z from t order by a, 2", "select distinct k, 1 / z from t order by a, k", "select distinct 1 / z is null from t order by 1"} {
			got := d.i.query(q)
			if strings.Contains(q, "order by a, k") {
				is.Equal(t, "not supported", got.err, q)
				continue
			}
			is.Error(t, expr.ErrDivisionByZero, got.eval, q)
			is.Equal(t, 0, len(got.before), q)
		}
		got := d.i.query("select distinct k, 1 / z from t order by k")
		is.Error(t, expr.ErrDivisionByZero, got.eval)
		is.EqualSlice(t, []string{"1,1", "2,1"}, got.before)
		// A LIMIT that the rows before the error fill stops there.
		is.EqualSlice(t, []string{"1,1", "2,1"}, d.i.query("select distinct k, 1 / z from t order by k limit 2").rows)
	})

	t.Run("should give the errors of names of the plain select", func(t *testing.T) {
		d := distinctDuo(t, 0)
		for _, q := range []string{
			"select %v q from p", "select %v a, q from p order by z", "select %v a from q", "select %v a from p order by q", "select %v a from p where q = 1",
			"select %v p.q from p", "select %v a, q.* from p", "select %v k from p join c on c.p = p.k", "select %v p.a from p join c on c.p = p.k order by k",
			"select %v k from p where a = (select %[1]v q from c)", "select %v k from p where a = (select %[1]v k from p order by q)",
		} {
			src := fmt.Sprintf(q, "distinct")
			got, want := d.i.query(src), d.o.runAsWritten(t, src)
			is.True(t, want.err != "", src)
			is.Equal(t, want.err, got.err, src+" "+got.message)
			is.Equal(t, want.offset, got.offset, src)
			is.Equal(t, d.i.query(fmt.Sprintf(q, "")).err, got.err, src)
		}
		// A term outside the list is refused once every name is found.
		is.True(t, strings.Contains(d.i.query("select distinct a from p order by k, q").err, "no such column: q"))
	})

	t.Run("should give the error of SQLite for a row that some plan of it finds longer than the length limit", func(t *testing.T) {
		d := distinctDuo(t, 1000)
		long, longer := strings.Repeat("a", 400), strings.Repeat("a", 600)
		for _, tc := range []struct {
			src    string
			args   []any
			tooBig bool
		}{
			{"select distinct ?, ? from p", []any{long, long}, false},
			{"select distinct ?, ? from p", []any{long, longer}, true},
			{"select distinct ? as x, a from p order by a", []any{longer}, false},
			{"select distinct ? as x, a from p order by a, x", []any{longer}, true},
			{"select distinct ?, ?", []any{longer, longer}, false},
			{"select distinct ? || s from p where s = 'x'", []any{long}, false},
		} {
			a := d.run(tc.src, tc.args...)
			if tc.tooBig {
				a.is("18/18: string or blob too big")
				continue
			}
			a.ok()
		}
		// SQLite's sort has the value of each term beside the row: here that of the first column of the table, the second of the list.
		d.run("create table two (a text not null, k int primary key, v text not null) strict, without rowid").ok()
		d.run("insert into two values (?, 1, 'y'), ('b', 2, 'z')", longer).ok()
		d.run("select distinct v, a from two order by a, v").is("18/18: string or blob too big")
		d.run("update two set a = 'a', v = ? where k = 1", long).ok()
		d.run("select distinct v, a from two order by a, v").ok()
		// SQLite keeps the columns that an expression reads beside its value only where it groups.
		d.run("insert into p values (8, 1, 1.5, ?, null)", longer).ok()
		d.run("insert into c values (8, 8, ?)", longer).ok()
		d.run("select distinct p.s = c.v from p join c on c.p = p.k where p.k < 8 order by 1").ok()
		d.run("select distinct p.s = c.v, p.k from p join c on c.p = p.k order by p.k, 1").ok()
		d.run("select distinct p.a as x, p.s = c.v as y from p join c on c.p = p.k order by y, x").ok()
		for _, tc := range []string{"p.a as x, p.s = c.v as y", "7 as x, p.s = c.v as y", "p.s = c.v as y, s = v as x", "p.s = c.v as z, 7 as y, 7 as x", "p.s = c.v as z, 0 as y, 1 is null as x"} {
			src := "select distinct " + tc + " from p join c on c.p = p.k order by " + map[bool]string{true: "z, "}[strings.Contains(tc, " z")] + "x, y"
			d.run(src).is("18/18: string or blob too big")
		}
	})

	t.Run("should give the error of SQLite for a long row after the rows before it, and no refusal, also in a later arm", func(t *testing.T) {
		d := newDuo(t, 1000,
			"create table w (k int primary key, s text not null) strict, without rowid",
			"insert into w values (1, 'a'), (2, '"+strings.Repeat("b", 600)+"')")
		for _, src := range []string{"select distinct k, s, s || '' as q from w", "select 0 as k, '' as s, '' as q union all select distinct k, s, s || '' as q from w"} {
			got := d.i.query(withOrder(src, "2, 1, 3"))
			is.Equal(t, "18/18: string or blob too big", got.err, src+" "+got.message)
			is.Equal(t, "18/18: string or blob too big", d.o.runAsWritten(t, withOrder(src, "2, 1, 3")).err, src)
		}
	})

	t.Run("should refuse more columns than a spool sorts by", func(t *testing.T) {
		d := distinctDuo(t, 0)
		list := func(n int) string {
			var terms []string
			for i := range n {
				terms = append(terms, fmt.Sprint("a + ", i))
			}
			return "select distinct " + strings.Join(terms, ", ") + ", a, a, 1, 2 from p"
		}
		d.run(list(998) + " order by a").ok()
		is.Equal(t, "s4ql: not supported: SELECT DISTINCT of more than 999 columns (at offset 7)", d.i.query(list(999)+" order by a").message)
	})
}

func TestEngine_distinctKeys(t *testing.T) {
	d := newDuo(t, 0,
		"create table a (ak int primary key, v int) strict, without rowid", "create table b (bk int primary key, w int) strict, without rowid",
		"create index bw on b (w)", "insert into a values (1, 2), (2, 3), (3, 2)", "insert into b values (1, 2), (2, 3), (4, 2)")
	for _, src := range []string{
		// The key of the first table says which v there is, also where the second has its alias.
		"select distinct x.ak, x.v from a x left join b x on x.bk = x.ak order by x.ak limit 1",
		"select distinct x.v, x.ak from a x join b x on x.bk = x.ak order by x.ak desc limit 1",
		"select distinct x.bk, x.w, x.ak, x.v from a x join b x on x.w = x.v order by x.bk, x.ak limit 3",
		// One expression in two spellings is one key.
		"select distinct a.v + 1, v + 1 from a order by a.v + 1 limit 1",
		"select distinct v + 1, a.v + 1 from a order by v + 1 desc limit 1",
		"select distinct coalesce(a.v, 0) from a order by coalesce(v, 0) limit 2",
		"select distinct coalesce(x.v, 0), x.v + w from a x join b on b.bk = x.ak order by coalesce(v, 0), v + b.w limit 2",
	} {
		t.Run("should give SQLite's rows in its order for "+src, func(t *testing.T) { d.paths(src) })
	}
	t.Run("should ask for more than the key of the first table", func(t *testing.T) {
		got := d.i.query("select distinct x.ak, x.bk from a x join b x on x.w = x.v order by x.ak limit 1")
		is.True(t, strings.Contains(got.message, "LIMIT on SELECT DISTINCT under an ORDER BY that can tie"), got.message)
	})
}

// TestEngine_distinctRefusals has each refusal of a DISTINCT.
func TestEngine_distinctRefusals(t *testing.T) {
	d := distinctDuo(t, 0)
	for _, tc := range []struct {
		refused, what, at string
	}{
		{"select distinct a, s from p order by k", "ORDER BY outside the list of SELECT DISTINCT", "k"},
		{"select distinct 7, 8 from p order by k", "ORDER BY outside the list of SELECT DISTINCT", "k"},
		{"select distinct lower(s) as s, s from p where s is not null order by k", "ORDER BY outside the list of SELECT DISTINCT", "k"},
		{"select distinct a, 7 from p order by k limit 9", "ORDER BY outside the list of SELECT DISTINCT", "k limit"},
		{"select k from p where a = (select distinct a from p order by a + 1 limit 1) order by k", "ORDER BY outside the list of SELECT DISTINCT", "a + 1"},
		{"select distinct p.a from p join c on c.p = p.k order by c.k", "ORDER BY outside the list of SELECT DISTINCT", "c.k"},
		{"select distinct a + 1, s from p order by k", "ORDER BY outside the list of SELECT DISTINCT", "k"},
		{"select distinct p.* from p where p.k > 5 order by p.a + 1", "ORDER BY outside the list of SELECT DISTINCT", "p.a + 1"},
		{"select distinct a from p order by a + 1", "ORDER BY outside the list of SELECT DISTINCT", "a + 1"},
		{"select distinct *, a + 1 from p order by a + 1, k", "ORDER BY an expression after * in the list of SELECT DISTINCT", "a + 1, k"},
		{"select distinct a from p order by min(k)", "ORDER BY an aggregate with DISTINCT", "min(k)"},
		{"select distinct a, s from p limit 2", "LIMIT on SELECT DISTINCT without ORDER BY", "2"},
		{"select distinct a, s from p order by s limit 2", "LIMIT on SELECT DISTINCT under an ORDER BY that can tie", "2"},
		{"select distinct * from p order by a limit 2", "LIMIT on SELECT DISTINCT under an ORDER BY that can tie", "2"},
		{"select distinct a + 1, s from p order by s limit 2", "LIMIT on SELECT DISTINCT under an ORDER BY that can tie", "2"},
		{"select distinct a + 1 as n, s from p order by s limit 2", "LIMIT on SELECT DISTINCT under an ORDER BY that can tie", "2"},
		{"select distinct p.*, v from p join c on c.p = p.k order by p.k limit 2", "LIMIT on SELECT DISTINCT under an ORDER BY that can tie", "2"},
		{"select distinct p.*, c.* from p join c on c.p = p.k order by p.a limit 3", "LIMIT on SELECT DISTINCT under an ORDER BY that can tie", "3"},
		{"select k from p where a = (select distinct a from p limit 1)", "LIMIT on SELECT DISTINCT without ORDER BY", "1"},
		{"select distinct count(*) from p", "DISTINCT with an aggregate", "distinct"},
		{"select distinct a, s from p group by a, s", "DISTINCT with GROUP BY", "distinct"},
		{"select distinct a from p group by a, s order by a", "DISTINCT with GROUP BY that the select list does not repeat", "distinct"},
		{"select distinct a from p group by a, s having count(*) > 0", "DISTINCT with GROUP BY that the select list does not repeat", "distinct"},
		{"select distinct a, randomblob(4) from p where k = 1", "DISTINCT with randomblob", "distinct"},
		{"select distinct a, 7 as a from p limit 9", "LIMIT on SELECT DISTINCT without ORDER BY", "9"},
		{"select distinct 7 as x, a from p order by x limit 9", "LIMIT on SELECT DISTINCT under an ORDER BY that can tie", "9"},
		{"select distinct a as k, k from p order by k limit 9", "LIMIT on SELECT DISTINCT under an ORDER BY that can tie", "9"},
		{"select distinct a + 1 as x, a * 2 as x from p limit 9", "LIMIT on SELECT DISTINCT without ORDER BY", "9"},
		{"select distinct a from p order by s, a limit 9", "ORDER BY outside the list of SELECT DISTINCT", "s, a limit"},
		{"select distinct k, a from p order by s, a desc limit 9", "ORDER BY outside the list of SELECT DISTINCT", "s, a desc"},
		{"select distinct a from p order by s, k desc limit 9", "ORDER BY outside the list of SELECT DISTINCT", "s, k desc"},
		{"select distinct a + 1 as x, a + 1 as y from p order by x, y, k limit 9", "ORDER BY outside the list of SELECT DISTINCT", "k limit"},
		{"select distinct a + 1 as x from p order by x, a + 1, k limit 9", "ORDER BY outside the list of SELECT DISTINCT", "k limit"},
		{"select distinct a as x from p order by x + 1", "ORDER BY outside the list of SELECT DISTINCT", "x + 1"},
		{"select distinct a, p.a from p where a is not null order by k", "ORDER BY outside the list of SELECT DISTINCT", "k"},
		{"select distinct a from p order by p.k limit 9", "ORDER BY outside the list of SELECT DISTINCT", "p.k limit"},
		{"select distinct a from p order by s limit 9", "ORDER BY outside the list of SELECT DISTINCT", "s limit"},
		{"select k from p where a = (select distinct a from p where k < 3 order by s)", "ORDER BY outside the list of SELECT DISTINCT", "s)"},
		{"select k from p where k in (select distinct a from p order by k)", "ORDER BY outside the list of SELECT DISTINCT", "k)"},
		{"select k from p where k not in (select distinct p.a from p join c on c.p = p.k order by p.a, c.v)", "ORDER BY outside the list of SELECT DISTINCT", "c.v)"},
		{"select distinct a + 1, p.a + 1 from p order by k", "ORDER BY outside the list of SELECT DISTINCT", "k"},
		{"select k from p where a = (select distinct p from c order by v, s limit 1) order by k", "ORDER BY outside the list of SELECT DISTINCT", "v, s"},
		{"select k from p where a = (select distinct a from p group by a, s order by count(*) desc, a, s limit 1) order by k", "DISTINCT with GROUP BY that the select list does not repeat", "distinct"},
		{"select k from p where a = (select distinct a from p order by s, r limit 1) order by k", "ORDER BY outside the list of SELECT DISTINCT", "s, r"},
		{"select k from p where a = (select distinct a from p order by s desc limit 1) order by k", "ORDER BY outside the list of SELECT DISTINCT", "s desc"},
		{"select distinct c.*, p.a + 1 as x from p join c on c.p = p.k limit 9", "LIMIT on SELECT DISTINCT without ORDER BY", "9"},
		{"select max(all a) from p", "ALL in a call", "all"},
	} {
		t.Run(tc.refused, func(t *testing.T) {
			is.Equal(t, fmt.Sprintf("s4ql: not supported: %v (at offset %v)", tc.what, strings.LastIndex(tc.refused, tc.at)), d.i.query(tc.refused).message)
			misused := strings.Contains(tc.refused, "order by min(")
			is.Equal(t, map[bool]string{true: "1/1: misuse of aggregate: min()"}[misused], d.o.runAsWritten(t, tc.refused).err)
		})
	}
}

func TestEngine_distinctSpool(t *testing.T) {
	// The input is many times larger than the limit, and its distinct rows are few.
	const rows, limit = 600, 6000
	fill := func(t *testing.T, i *instance) {
		t.Helper()
		is.Equal(t, "", i.exec("create table t (k int primary key, a int, s text) strict, without rowid").err)
		for k := range rows {
			is.Equal(t, "", i.exec(fmt.Sprintf("insert into t values (%v, %v, '%v')", k, (k*7)%5, strings.Repeat("x", 20+k%2))).err)
		}
	}

	t.Run("should keep the first row of each group alone, so that many rows with few values fit a small limit", func(t *testing.T) {
		h := &events{}
		i := newInstance(t, engine.Options{})
		i.close()
		i.spoolLimit = limit
		i.open(true, engine.Options{Logger: slog.New(h)})
		fill(t, i)
		for _, tc := range []struct{ q, given, spooled string }{
			{"select distinct a, s from t order by 1, 2", "10", "10"},
			{"select distinct s, a from t order by a, 1", "10", "10"},
			{"select distinct a, s from t order by a, s limit 3", "3", ""},
			{"select distinct a + 1 from t order by 1", "5", "5"},
			{"select distinct t.a from t join t as u on u.k = t.k order by 1", "5", "5"},
		} {
			got := i.query(tc.q)
			is.Equal(t, "", got.err, tc.q+got.message)
			ev, _ := h.last(t)
			is.Equal(t, tc.given, ev[engine.AttrRows], tc.q)
			is.Equal(t, fmt.Sprint(rows), ev["statement.distinct.rows"], tc.q)
			if tc.spooled != "" {
				is.Equal(t, tc.spooled, ev["statement.spool_rows"], tc.q)
			}
		}
		// Every row is a group of its own here, so the statement passes its limit.
		_, err := givenRows(t, i, "select distinct k + 1 from t order by 1")
		is.Error(t, core.ErrSpoolLimit, err)
	})
}

// TestEngine_distinctBuffer runs the same statements with every row of their spools in Go, with none, and with the first few.
func TestEngine_distinctBuffer(t *testing.T) {
	d := newDuo(t, 0, "create table t (k int primary key, a int, r real, s text, b blob) strict, without rowid")
	h := &events{}
	d.i.close()
	d.i.open(true, engine.Options{Logger: slog.New(h)})
	d.run("insert into t values (100, null, null, null, null)").ok()
	rng := rand.New(rand.NewPCG(3, 4))
	d.begin()
	for k := range 60 {
		d.run("insert into t values (?, ?, ?, ?, ?)", int64(k), int64(rng.IntN(4)), float64(rng.IntN(5)-2)/2, strings.Repeat("s", rng.IntN(4))+"\n", []byte(strings.Repeat("s", 60+rng.IntN(8)))).ok()
	}
	d.end(true)
	for _, src := range []string{
		"select distinct a from t order by a",
		"select distinct s, b from t order by b desc, s",
		"select distinct a, r, s from t order by s desc, r, a desc",
		"select distinct a, r, s from t order by s desc, r, a desc limit 5",
		"select distinct r + 0.5 as x from t order by x",
		"select distinct -a as x, a from t order by x, a limit 2",
		"select a from t union select length(s) from t order by 1",
		"select r, s from t union select r * 2.0, s from t order by r, s",
		"select count(*), sum(x order by x) from (select distinct r as x from t)",
		"select length(s), count(*), max(s) from t where a in (select distinct a from t) group by length(s) order by length(s)",
		"with x as (select distinct a, s from t) select a, count(*), min(s) from x group by a order by a",
		"select distinct r * r as z, b from t where k < 30 order by z, b",
	} {
		var events []string
		for _, buffer := range append(sortBuffers, 60, 300) {
			d.i.e.SetSortBuffer(buffer)
			r := d.run(src)
			is.Equal(t, "", r.got.message, src)
			r.ok()
			ev, _ := h.last(t)
			events = append(events, ev["statement.spool_rows"]+" "+ev["statement.spool_bytes"])
		}
		is.Equal(t, 1, len(slices.Compact(events)), fmt.Sprint(src, ": ", events))
	}
}

func TestEngine_distinctEvent(t *testing.T) {
	h := &events{}
	i := newInstance(t, engine.Options{Logger: slog.New(h)})
	for _, q := range []string{"create table t (k int primary key, a int, b int) strict, without rowid", "create index ta on t (a)",
		"insert into t values (1, 1, 1)", "insert into t values (2, 1, 1)", "insert into t values (3, 2, 1)", "insert into t values (4, 2, null)"} {
		is.Equal(t, "", i.exec(q).err, q)
	}
	for _, tc := range []struct {
		q, compared, given, order, spooled string
	}{
		{"select distinct b from t order by b", "4", "2", "sorted", "2"},
		{"select distinct a from t order by a", "4", "2", "delivered", ""},
		{"select distinct a from t where a = 2 order by a desc", "2", "1", "delivered", ""},
		{"select distinct k, b from t order by k", "4", "4", "delivered", ""},
		{"select distinct a, b from t order by b, a", "4", "3", "sorted", "3"},
		{"select distinct a from t order by a limit 1", "1", "1", "delivered", ""},
		{"select distinct 1 from t order by 1", "4", "1", "delivered", ""},
		{"select distinct b from t where k = 1 order by b", "1", "1", "delivered", ""},
		{"select distinct t.b from t join t as u on u.a = t.a order by 1", "8", "2", "sorted", "2"},
		{"select a from t order by k", "", "4", "delivered", ""},
		{"select distinct 1", "", "1", "", ""},
		{"select k from t where a = (select distinct a from t where a = 1) order by k", "", "2", "delivered", ""},
	} {
		is.Equal(t, "", i.query(tc.q).err, tc.q)
		ev, _ := h.last(t)
		is.Equal(t, tc.compared, ev["statement.distinct.rows"], tc.q)
		is.Equal(t, tc.given, ev[engine.AttrRows], tc.q)
		is.Equal(t, tc.order, ev["statement.order"], tc.q)
		is.Equal(t, tc.spooled, ev["statement.spool_rows"], tc.q)
	}
	// Equal rows without a REAL are the same, so the first of a group is given before the others are read.
	i.e.SetPath(engine.Path{Backward: true})
	rows, err := i.c.Query(t.Context(), "select distinct a from t order by 1")
	is.NotError(t, err)
	for _, err := range rows.All() {
		is.NotError(t, err)
		break
	}
	is.NotError(t, rows.Close())
	ev, _ := h.last(t)
	is.Equal(t, "1", ev["statement.distinct.rows"])
}

// distincts reports whether s is a SELECT DISTINCT.
func distincts(s stmt.Statement) bool {
	sel, ok := s.(*stmt.Select)
	return ok && sel.Distinct
}

// judgeDistinct compares the answer got of the engine to the call c of the SELECT DISTINCT s, and the
// event of the statement, or nil, with [stmttest.DistinctModel] on the database of o, as [judgeJoin]
// does, and its rows with those that SQLite gives for the text.
func judgeDistinct(t testing.TB, o *oracle, c stmttest.Call, s *stmt.Select, got answer, event map[string]string, forced *stmttest.Access, count func(string)) string {
	t.Helper()
	fail := func(format string, args ...any) string {
		return fmt.Sprintf("%q with %#v: %v", c.Src, c.Args, fmt.Sprintf(format, args...))
	}
	args := oracleArgs(c.Args)
	text := textAnswer(t, o, c.Src, args, got)
	if strings.Contains(text.err, "no such ") {
		if got.err != text.err {
			return fail("the engine gives %v, and SQLite %v", got, text)
		}
		return ""
	}
	tables := o.joinTables(t, s)
	if forced != nil && forced.Index != "" && !slices.ContainsFunc(tables[0].Indexes, func(ix stmttest.TableIndex) bool { return ix.Name == forced.Index }) {
		forced = nil
	}
	m, err := stmttest.PlanDistinct(s, args, tables, forced, o.joinRows(t))
	if err != nil {
		return fail("the model of DISTINCT does not hold the statement: %v", err)
	}
	outcome := o.outcome(t, s, args, got, event)
	if outcome.Refused != "" && m.Refusal() == "" {
		return fail("the engine refuses it with %v, and the rules do not", got.message)
	}
	failure, err := m.Judge(outcome, count)
	switch {
	case err != nil:
		return fail("the model of DISTINCT fails: %v", err)
	case failure != "":
		return fail("%v", failure)
	case got.err == "" && c.Query && text.String() != got.String():
		return fail("%v", againstText(got, text))
	}
	if failure := judgeForm(c, got, count); failure != "" {
		return fail("%v", failure)
	}
	countNeeds("a DISTINCT", got, event, count)
	if got.err != "not supported" && c.Follows != "" && count != nil {
		count("follows a refusal: " + c.Follows)
	}
	return ""
}

// checkDistinctModel runs the call c of the SELECT DISTINCT s on both instances of the pair and compares
// each with SQLite, as [judgeDistinct] says: the other instance reads every row of the table.
func (p *pair) checkDistinctModel(c stmttest.Call, s *stmt.Select) string {
	p.t.Helper()
	return p.checkModel(c, "distinct: ", "DISTINCT", func(got answer, event map[string]string, forced *stmttest.Access, count func(string)) string {
		return judgeDistinct(p.t, p.o, c, s, got, event, forced, count)
	})
}

// columnsAlone reports whether the select s gives columns of one table, and tests and computes nothing.
func columnsAlone(s *stmt.Select) bool {
	return !joins(s) && s.Where == nil && !s.Limited() && !slices.ContainsFunc(s.Results, func(r stmt.ResultColumn) bool { return !r.Star && r.Column.Raw == "" }) && !slices.ContainsFunc(s.OrderBy, func(o stmt.OrderColumn) bool { return o.Expression.Present() })
}

// checkDistinct runs the call c of the SELECT DISTINCT s, which no profile wrote for the model. The model
// judges it if it holds it, and [pair.unmodelled] otherwise.
func (p *pair) checkDistinct(c stmttest.Call, s *stmt.Select) string {
	t := p.t
	t.Helper()
	got := p.i.execValues
	if c.Query {
		got = p.i.queryValues
	}
	a := got(c.Src, values(c.Args))
	p.last = a
	args := oracleArgs(c.Args)
	kind, failure := checkArguments(c, a)
	_, tableColumns := p.o.columns(t, s.Table.Value)
	if kind == "" && c.Query && (a.err != "not supported" || stmttest.DistinctRefusal(a.message) || stmttest.JoinRefusal(a.message) && !strings.Contains(a.message, ": column named twice in ") || columnsAlone(s) && !strings.Contains(a.message, "over the length limit") && !strings.Contains(a.message, "more than 999 columns") && a.message != stmttest.TwiceRule(tableColumns, s)) {
		// The model has no refusal of a type, which a statement of columns alone does not get either.
		if want := p.o.run(t, c.Src, args...); want.err == "" || a.err != want.err {
			if _, err := stmttest.PlanDistinct(s, args, p.o.joinTables(t, s), nil, p.o.joinRows(t)); err == nil {
				return p.checkDistinctModel(c, s)
			}
		}
	}
	p.y.add(c.Src, a)
	if kind != "" {
		if failure == "" {
			p.y.excused(kind)
		}
		return failure
	}
	p.y.compared()
	p.prev, _ = p.o.changes(t)
	return p.unmodelled(c, a)
}

func TestPair_checkDistinct(t *testing.T) {
	t.Run("should refuse a column that an ORDER BY names twice, and hold the order of two columns to the model", func(t *testing.T) {
		y := tally{}
		p := newPair(t, newInstance(t, engine.Options{}), y)
		is.Equal(t, "", p.step(stmttest.Call{Src: "create table w (k integer primary key, a integer, s text) strict, without rowid"}))
		is.Equal(t, "", p.step(stmttest.Call{Src: "insert into w values (1, 2, 'a'), (2, 2, 'b')"}))
		for _, src := range []string{"select distinct a from w order by a, w.a", "select distinct a as x from w order by x, w.a", "select distinct * from w order by w.a, a", "select distinct a, s from w order by a, s"} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Query: true}), src)
		}
		is.Equal(t, 1, y["reached: distinct: DISTINCT over a table"])
	})
}
