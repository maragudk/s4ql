package engine_test

import (
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"regexp"
	"slices"
	"strconv"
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
		"insert into p values (3, null, -0.0, null, null)",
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
	// Each list has the rows of SQLite in any order, and with ORDER BY in the order of SQLite.
	t.Run("should give the rows of SQLite once each, over a table and over a join", func(t *testing.T) {
		d := distinctDuo(t, 0)
		for _, src := range []string{
			"select distinct a from p", "select distinct a, s from p", "select distinct s, a from p", "select distinct r from p",
			"select distinct b from p", "select distinct * from p", "select distinct k from p", "select distinct a, a from p",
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
			d.run(src).ok()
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

	t.Run("should order rows that tie under the ORDER BY in either direction, and give the rows of SQLite", func(t *testing.T) {
		d := distinctDuo(t, 0)
		orders := map[string]bool{}
		for seed := range uint64(8) {
			d.i.e.SetSeed(seed)
			got := d.i.query("select distinct a, b from p order by a")
			is.Equal(t, d.o.run(t, "select distinct a, b from p order by a").String(), got.String())
			var as []string
			for _, row := range got.rows {
				a, _, _ := strings.Cut(row, ",")
				as = append(as, a)
			}
			is.EqualSlice(t, []string{"null", "1", "2", "2"}, as)
			orders[fmt.Sprint(got.rows)] = true
		}
		is.Equal(t, 2, len(orders))
	})

	t.Run("should drop the duplicates of a scalar subquery, and leave those of EXISTS out of account", func(t *testing.T) {
		d := distinctDuo(t, 0)
		for _, src := range []string{
			"select k from p where a = (select distinct a from p where a = 1)", "select k from p where a = (select distinct a from p where k < 3)",
			"select k from p where a = (select distinct a from p where a is null)", "select k from p where a = (select distinct a from p where k > 9)",
			"select k from p where a = (select distinct a from p order by a desc limit 1)", "select k from p where a = (select distinct a from p order by a limit 1)",
			"select k from p where a = (select distinct a from p order by a limit 0)", "select k from p where s = (select distinct v from c where p = 1)",
			"select k from p where a = (select distinct * from one)", "select k from p where k = (select distinct k from c where k = 2)",
			"select k from p where a = (select distinct a from p where s = 'x' order by a)", "select k from p where a = (select all n from one)",
			"select k from p where exists (select distinct a from p where a = 1)", "select k from p where exists (select distinct 7 / (a - 1) from p)",
			"select k from p where exists (select distinct a from p order by k limit 1)", "select k from p where exists (select distinct a from p order by a limit 0)",
			"select k from p where exists (select distinct a from p limit 1)", "select k from p where exists (select distinct 1 from e limit 1)",
			"select k from p where exists (select distinct * from e)", "delete from p where a = (select distinct a from p where s = 'y')",
			"update c set v = 'q' where p = (select distinct k from p where k = 1)",
		} {
			d.run(src).ok()
		}
		d.same()
		// SQLite takes the first row of several.
		got := d.i.query("select k from p where a = (select distinct a from p)")
		is.Error(t, stmttest.ErrSubqueryRows, got.eval)
	})

	t.Run("should show the first row of a group, whose zero decides the sign", func(t *testing.T) {
		d := newDuo(t, 0, "create table t (k int primary key, x real) strict, without rowid", "insert into t values (1, -1.0)", "insert into t values (2, 1.0)", "insert into t values (3, 0.0)")
		for _, q := range []string{"select distinct x * 0.0 from t", "select distinct -x * 0.0 from t", "select distinct x * 0.0, 1 from t order by x * 0.0", "select distinct x * 0.0 = 0.0 from t"} {
			d.run(q).ok()
		}
	})

	t.Run("should compute the list for a duplicate too, and give the rows before its error only where nothing sorts", func(t *testing.T) {
		d := newDuo(t, 0, "create table t (k int primary key, a int, z int) strict, without rowid", "create index ta on t (a)",
			"insert into t values (1, 1, 1)", "insert into t values (2, 2, 1)", "insert into t values (3, 2, 0)")
		for _, q := range []string{"select distinct a, 1 / z from t", "select distinct a, 1 / z from t order by a", "select distinct k, 1 / z from t order by a, k", "select distinct 1 / z is null from t"} {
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

	t.Run("should refuse a row that some plan of SQLite finds longer than the length limit", func(t *testing.T) {
		d := distinctDuo(t, 1000)
		long, longer := strings.Repeat("a", 400), strings.Repeat("a", 600)
		for _, tc := range []struct {
			src     string
			args    []any
			refused bool
		}{
			{"select distinct ?, ? from p", []any{long, long}, false},
			{"select distinct ?, ? from p", []any{long, longer}, true},
			{"select distinct ? as x, a from p order by a", []any{longer}, false},
			{"select distinct ? as x, a from p order by a, x", []any{longer}, true},
			{"select distinct ?, ?", []any{longer, longer}, false},
			{"select distinct ? || s from p where s = 'x'", []any{long}, false},
		} {
			if tc.refused {
				is.Equal(t, "18/18: string or blob too big", d.o.runAsWritten(t, tc.src, tc.args...).err, tc.src)
				got := d.i.queryValues(tc.src, values(tc.args))
				is.Equal(t, "s4ql: not supported: SELECT DISTINCT of a row over the length limit; leave out a long column (at offset 7)", got.message, tc.src)
				continue
			}
			d.run(tc.src, tc.args...).ok()
		}
		// SQLite keeps the columns that an expression reads beside its value only where it groups.
		d.run("insert into p values (8, 1, 1.5, ?, null)", longer).ok()
		d.run("insert into c values (8, 8, ?)", longer).ok()
		d.run("select distinct p.s = c.v from p join c on c.p = p.k").ok()
		d.run("select distinct p.s = c.v, p.k from p join c on c.p = p.k order by p.k").ok()
		d.run("select distinct p.a as x, p.s = c.v as y from p join c on c.p = p.k order by y, x").ok()
		for _, tc := range []string{"p.a as x, p.s = c.v as y", "7 as x, p.s = c.v as y", "p.s = c.v as y, s = v as x", "p.s = c.v as z, 7 as y, 7 as x", "p.s = c.v as z, 0 as y, 1 is null as x"} {
			src := "select distinct " + tc + " from p join c on c.p = p.k order by " + map[bool]string{true: "z, "}[strings.Contains(tc, " z")] + "x, y"
			is.Equal(t, "18/18: string or blob too big", d.o.runAsWritten(t, src).err, src)
			is.True(t, strings.Contains(d.i.query(src).message, "over the length limit"), src)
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
		d.run(list(998)).ok()
		is.Equal(t, "s4ql: not supported: SELECT DISTINCT of more than 999 columns; leave out columns that the others decide (at offset 7)", d.i.query(list(999)).message)
	})
}

func TestEngine_distinctZeros(t *testing.T) {
	t.Run("should give the zero of the first row in the order of the key, whatever direction the engine draws, as SQLite does by the same index", func(t *testing.T) {
		d := newDuo(t, 0, "create table t (k int primary key, r real, s text) strict, without rowid", "create index tr on t (r)", "create index trs on t (s, r)",
			"insert into t values (1, -0.0, 'a'), (2, 0.0, 'a'), (3, 0.0, 'b'), (4, -0.0, 'b'), (5, 1.5, 'b')")
		for _, src := range []string{"select distinct r from t", "select distinct s, r from t", "select distinct r from t where s = 'b'", "select r from t group by r", "select distinct r from t order by r", "select distinct s, r from t order by s", "select distinct s, r from t order by s desc"} {
			want := d.o.run(t, src)
			if slices.Sort(want.rows); strings.HasSuffix(src, "desc") {
				slices.Reverse(want.rows)
			}
			forward, backward := 0, 0
			for range 40 {
				got := d.i.query(src)
				is.Equal(t, "", got.err, src+got.message)
				if slices.Equal(want.rows, got.rows) {
					forward++
					continue
				}
				backward++
				slices.Reverse(got.rows)
				is.EqualSlice(t, want.rows, got.rows, src)
			}
			// Each of 40 queries draws the direction of its groups, unless the ORDER BY decides it.
			is.True(t, forward > 0, src)
			is.Equal(t, !strings.Contains(src, "order by"), backward > 0, src)
		}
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
		t.Run("should give SQLite's rows in its order for "+src, func(t *testing.T) { d.draws(true, src) })
	}
	t.Run("should ask for the key of the second table where the ORDER BY has that of the first alone", func(t *testing.T) {
		got := d.i.query("select distinct x.ak, x.w from a x join b x on x.w = x.v order by x.ak limit 1")
		is.True(t, strings.Contains(got.message, "LIMIT on SELECT DISTINCT under an ORDER BY that can tie; add x.w to the ORDER BY"), got.message)
	})
}

// TestEngine_distinctAdvice follows the message of each refusal of a DISTINCT: the statement that it
// tells to write runs, and gives the rows that SQLite gives for the refused one, or for the one that
// the reader means.
func TestEngine_distinctAdvice(t *testing.T) {
	d := distinctDuo(t, 0)
	for _, tc := range []struct {
		refused, what, at, rewrite string
		// apply is what the message leaves to the application.
		apply func(rows []string) []string
	}{
		{"select distinct a, s from p order by k", "ORDER BY k outside the list of SELECT DISTINCT; add k to the list, and drop the duplicates in the application, or write GROUP BY in place of DISTINCT and ORDER BY min(k)", "k", "select a, s from p group by a, s order by min(k)", nil},
		{"select distinct 7, 8 from p order by k", "ORDER BY k outside the list of SELECT DISTINCT; leave out ORDER BY, which decides nothing for one row", "k", "select distinct 7, 8 from p", nil},
		{"select distinct lower(s) as s, s from p where s is not null order by k", "ORDER BY k outside the list of SELECT DISTINCT; add k to the list, and drop the duplicates in the application", "k", "select distinct lower(s) as s, s, k from p where s is not null order by k", withoutLast},
		{"select distinct a, 7 from p order by k limit 9", "ORDER BY k outside the list of SELECT DISTINCT; add k to the list, leave out LIMIT, and drop the duplicates and limit the rows in the application", "k limit", "select distinct a, 7, k from p order by k", withoutLast},
		{"select k from p where a = (select distinct a from p order by a + 1 limit 1) order by k", "ORDER BY outside the list of SELECT DISTINCT; write GROUP BY in place of DISTINCT and ORDER BY min() of the term and then the column of the list", "a + 1", "select k from p where a = (select a from p group by a order by min(a + 1), a limit 1) order by k", nil},
		{"select distinct p.a from p join c on c.p = p.k order by c.k", "ORDER BY c.k outside the list of SELECT DISTINCT; add c.k to the list, and drop the duplicates in the application, or write GROUP BY in place of DISTINCT and ORDER BY min(c.k)", "c.k", "select p.a from p join c on c.p = p.k group by p.a order by min(c.k)", nil},
		{"select distinct a + 1, s from p order by k", "ORDER BY k outside the list of SELECT DISTINCT; add k to the list, and drop the duplicates in the application, or write GROUP BY in place of DISTINCT and ORDER BY min(k)", "k", "select a + 1, s from p group by a + 1, s order by min(k)", nil},
		{"select distinct p.* from p where p.k > 5 order by p.a + 1", "ORDER BY outside the list of SELECT DISTINCT; add the term to the list, before any *, with an alias to order by, and drop the duplicates in the application", "p.a + 1", "select distinct p.a + 1, p.* from p where p.k > 5 order by p.a + 1", withoutFirst},
		{"select distinct a from p order by a + 1", "ORDER BY outside the list of SELECT DISTINCT; add the term to the list, before any *, with an alias to order by, and drop the duplicates in the application", "a + 1", "select distinct a + 1 as n, a from p order by n", withoutFirst},
		{"select distinct *, a + 1 from p order by a + 1, k", "ORDER BY an expression after * in the list of SELECT DISTINCT; write the expression before the *", "a + 1, k", "select distinct a + 1, * from p order by a + 1, k", lastFirst},
		{"select distinct a from p order by min(k)", "ORDER BY an aggregate with DISTINCT; write GROUP BY in place of DISTINCT", "min(k)", "select a from p group by a order by min(k)", nil},
		{"select distinct a, s from p limit 2", "LIMIT on SELECT DISTINCT without ORDER BY; add ORDER BY a, s", "2", "select distinct a, s from p order by a, s limit 2", nil},
		{"select distinct a, s from p order by s limit 2", "LIMIT on SELECT DISTINCT under an ORDER BY that can tie; add a to the ORDER BY", "2", "select distinct a, s from p order by s, a limit 2", nil},
		{"select distinct * from p order by a limit 2", "LIMIT on SELECT DISTINCT under an ORDER BY that can tie; add k to the ORDER BY", "2", "select distinct * from p order by a, k limit 2", nil},
		{"select distinct a + 1, s from p order by s limit 2", "LIMIT on SELECT DISTINCT under an ORDER BY that can tie; add a + 1 to the ORDER BY", "2", "select distinct a + 1, s from p order by s, a + 1 limit 2", nil},
		{"select distinct a + 1 as n, s from p order by s limit 2", "LIMIT on SELECT DISTINCT under an ORDER BY that can tie; add n to the ORDER BY", "2", "select distinct a + 1 as n, s from p order by s, n limit 2", nil},
		{"select distinct p.*, v from p join c on c.p = p.k order by p.k limit 2", "LIMIT on SELECT DISTINCT under an ORDER BY that can tie; add c.v to the ORDER BY", "2", "select distinct p.*, v from p join c on c.p = p.k order by p.k, c.v limit 2", nil},
		{"select distinct p.*, c.* from p join c on c.p = p.k order by p.a limit 3", "LIMIT on SELECT DISTINCT under an ORDER BY that can tie; add p.k, c.k to the ORDER BY", "3", "select distinct p.*, c.* from p join c on c.p = p.k order by p.a, p.k, c.k limit 3", nil},
		{"select k from p where a = (select distinct a from p limit 1)", "LIMIT on SELECT DISTINCT without ORDER BY; add ORDER BY a", "1", "select k from p where a = (select distinct a from p order by a limit 1)", nil},
		{"select distinct count(*) from p", "DISTINCT with an aggregate; leave out DISTINCT", "distinct", "select count(*) from p", nil},
		{"select distinct a, s from p group by a, s", "DISTINCT with GROUP BY; leave out DISTINCT", "distinct", "select a, s from p group by a, s", nil},
		{"select distinct a from p group by a, s order by a", "DISTINCT with GROUP BY; leave out GROUP BY", "distinct", "select distinct a from p order by a", nil},
		{"select distinct a from p group by a, s having count(*) > 0", "DISTINCT with GROUP BY that the select list does not repeat; leave out DISTINCT, and drop the duplicates in the application", "distinct", "select a from p group by a, s having count(*) > 0", dropDuplicates},
		{"select distinct a, randomblob(4) from p where k = 1", "DISTINCT with randomblob; leave out DISTINCT, and drop the duplicates in the application", "distinct", "select a, randomblob(4) from p where k = 1", nil},
		{"select distinct a, 7 as a from p limit 9", "LIMIT on SELECT DISTINCT without ORDER BY; add ORDER BY p.a", "9", "select distinct a, 7 as a from p order by p.a limit 9", nil},
		{"select distinct 7 as x, a from p order by x limit 9", "LIMIT on SELECT DISTINCT under an ORDER BY that can tie; add a to the ORDER BY", "9", "select distinct 7 as x, a from p order by x, a limit 9", nil},
		{"select distinct a as k, k from p order by k limit 9", "LIMIT on SELECT DISTINCT under an ORDER BY that can tie; add p.k to the ORDER BY", "9", "select distinct a as k, k from p order by k, p.k limit 9", nil},
		{"select distinct a + 1 as x, a * 2 as x from p limit 9", "LIMIT on SELECT DISTINCT without ORDER BY; add ORDER BY x, a new alias of result column 2", "9", "select distinct a + 1 as x, a * 2 as y from p order by x, y limit 9", nil},
		{"select distinct a from p order by s, a limit 9", "ORDER BY s outside the list of SELECT DISTINCT; add s to the list, leave out LIMIT, and drop the duplicates and limit the rows in the application, or write GROUP BY in place of DISTINCT and ORDER BY min(s), a", "s, a limit", "select a from p group by a order by min(s), a limit 9", nil},
		{"select distinct k, a from p order by s, a desc limit 9", "ORDER BY s outside the list of SELECT DISTINCT; add s to the list, leave out LIMIT, and drop the duplicates and limit the rows in the application, or write GROUP BY in place of DISTINCT and ORDER BY min(s), a desc, k", "s, a desc", "select k, a from p group by k, a order by min(s), a desc, k limit 9", nil},
		{"select distinct a from p order by s, k desc limit 9", "ORDER BY s outside the list of SELECT DISTINCT; add s to the list, leave out LIMIT, and drop the duplicates and limit the rows in the application", "s, k desc", "select distinct a, s, k from p order by s, k desc", dropOutside},
		{"select distinct a + 1 as x, a + 1 as y from p order by x, y, k limit 9", "ORDER BY k outside the list of SELECT DISTINCT; add k to the list, leave out LIMIT, and drop the duplicates and limit the rows in the application", "k limit", "select distinct a + 1 as x, a + 1 as y, k from p order by x, y, k", withoutLast},
		{"select distinct a + 1 as x from p order by x, a + 1, k limit 9", "ORDER BY k outside the list of SELECT DISTINCT; add k to the list, leave out LIMIT, and drop the duplicates and limit the rows in the application, or write GROUP BY in place of DISTINCT and ORDER BY x, min(k)", "k limit", "select a + 1 as x from p group by a + 1 order by x, min(k) limit 9", nil},
		{"select distinct a as x from p order by x + 1", "ORDER BY outside the list of SELECT DISTINCT; add the term, with the expression in place of each alias that is no column, to the list, before any *, with an alias to order by, and drop the duplicates in the application", "x + 1", "select distinct a + 1 as n, a as x from p order by n", withoutFirst},
		{"select distinct a, p.a from p where a is not null order by k", "ORDER BY p.k outside the list of SELECT DISTINCT; add p.k to the list, and drop the duplicates in the application", "k", "select distinct a, p.a, p.k from p where a is not null order by p.k", withoutLast},
		{"select distinct a from p order by p.k limit 9", "ORDER BY p.k outside the list of SELECT DISTINCT; add p.k to the list, leave out LIMIT, and drop the duplicates and limit the rows in the application, or write GROUP BY in place of DISTINCT and ORDER BY min(p.k), a", "p.k limit", "select a from p group by a order by min(p.k), a limit 9", nil},
		{"select distinct a from p order by s limit 9", "ORDER BY s outside the list of SELECT DISTINCT; add s to the list, leave out LIMIT, and drop the duplicates and limit the rows in the application, or write GROUP BY in place of DISTINCT and ORDER BY min(s), a", "s limit", "select a from p group by a order by min(s), a limit 9", nil},
		{"select k from p where a = (select distinct a from p where k < 3 order by s)", "ORDER BY s outside the list of SELECT DISTINCT; leave out ORDER BY, which decides nothing in a subquery without LIMIT", "s)", "select k from p where a = (select distinct a from p where k < 3)", nil},
		{"select k from p where k in (select distinct a from p order by k)", "ORDER BY k outside the list of SELECT DISTINCT; leave out ORDER BY, which decides nothing in a subquery without LIMIT", "k)", "select k from p where k in (select distinct a from p)", nil},
		{"select k from p where k not in (select distinct p.a from p join c on c.p = p.k order by p.a, c.v)", "ORDER BY c.v outside the list of SELECT DISTINCT; leave out ORDER BY, which decides nothing in a subquery without LIMIT", "c.v)", "select k from p where k not in (select distinct p.a from p join c on c.p = p.k)", nil},
		{"select distinct a + 1, p.a + 1 from p order by k", "ORDER BY p.k outside the list of SELECT DISTINCT; add p.k to the list, and drop the duplicates in the application", "k", "select distinct a + 1, p.a + 1, p.k from p order by p.k", withoutLast},
		{"select k from p where a = (select distinct p from c order by v, s limit 1) order by k", "ORDER BY v outside the list of SELECT DISTINCT; read the value in a statement of its own, and bind it, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments", "v, s", "", nil},
		{"select k from p where a = (select distinct a from p group by a, s order by count(*) desc, a, s limit 1) order by k", "DISTINCT with GROUP BY that the select list does not repeat; read the value in a statement of its own, and bind it, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments", "distinct", "", nil},
		{"select k from p where a = (select distinct a from p order by s, r limit 1) order by k", "ORDER BY s outside the list of SELECT DISTINCT; read the value in a statement of its own, and bind it, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments", "s, r", "", nil},
		{"select k from p where a = (select distinct a from p order by s desc limit 1) order by k", "ORDER BY s outside the list of SELECT DISTINCT; write GROUP BY in place of DISTINCT and ORDER BY min(s) desc, a", "s desc", "select k from p where a = (select a from p group by a order by min(s) desc, a limit 1) order by k", nil},
		{"select distinct c.*, p.a + 1 as x from p join c on c.p = p.k limit 9", "LIMIT on SELECT DISTINCT without ORDER BY; write result column 4 before the *, and add ORDER BY c.k, x", "9", "select distinct p.a + 1 as x, c.* from p join c on c.p = p.k order by c.k, x limit 9", lastFirst},
		{"select max(all a) from p", "ALL in a call; leave out ALL", "all", "select max(a) from p", nil},
	} {
		t.Run(tc.refused, func(t *testing.T) {
			got := d.i.query(tc.refused)
			is.Equal(t, fmt.Sprintf("s4ql: not supported: %v (at offset %v)", tc.what, strings.LastIndex(tc.refused, tc.at)), got.message)
			want := d.o.runAsWritten(t, tc.refused)
			misused := strings.Contains(tc.refused, "order by min(")
			is.Equal(t, map[bool]string{true: "1/1: misuse of aggregate: min()"}[misused], want.err)
			if tc.rewrite == "" {
				return
			}
			for range 4 {
				rewritten := d.i.query(tc.rewrite)
				is.Equal(t, "", rewritten.err, rewritten.message)
				is.Equal(t, d.o.runAsWritten(t, tc.rewrite).String(), rewritten.String())
				if misused {
					// SQLite gives no rows to compare with.
					continue
				}
				rows := rewritten.rows
				if tc.apply != nil {
					rows = tc.apply(rows)
				}
				if strings.Contains(tc.rewrite, "order by") {
					is.EqualSlice(t, want.rows, rows)
				} else {
					is.EqualSlice(t, slices.Sorted(slices.Values(want.rows)), slices.Sorted(slices.Values(rows)))
				}
			}
		})
	}
}

func TestEngine_distinctAdvice_value(t *testing.T) {
	d := distinctDuo(t, 0)
	for _, tc := range []struct {
		// second is what the message for the subquery by itself says, and rewrite what to run then, whose
		// first row has the value in its first column.
		refused, second, rewrite string
	}{
		{"select distinct a from p group by a, s having count(*) > 0 order by a desc, s limit 1", "leave out DISTINCT and LIMIT", "select a from p group by a, s having count(*) > 0 order by a desc, s"},
		{"select distinct a from p where k > 1 order by s desc, r limit 1", "add s to the list, leave out LIMIT", "select distinct a, s, r from p where k > 1 order by s desc, r"},
		{"select distinct a from p order by k + 1, s limit 1", "add the term to the list, before any *, with an alias to order by, leave out LIMIT", "select distinct a, k + 1 as n, s from p order by n, s"},
		{"select distinct a + 1 from p where k = 1 group by a, s limit 1", "leave out GROUP BY", "select distinct a + 1 from p where k = 1"},
		{"select distinct count(randomblob(1)) from p where k = 1 group by a limit 1", "leave out DISTINCT and LIMIT", "select count(randomblob(1)) from p where k = 1 group by a"},
	} {
		t.Run("should read the value in a statement of its own: "+tc.refused, func(t *testing.T) {
			src := "select k from p where a = (" + tc.refused + ") order by k"
			is.True(t, strings.Contains(d.i.query(src).message, "; read the value in a statement of its own, and bind it, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments"), src)
			is.True(t, strings.Contains(d.i.query(tc.refused).message, tc.second), tc.refused)
			row, _, _ := strings.Cut(d.i.query(tc.rewrite).rows[0], ",")
			value, err := strconv.ParseInt(row, 10, 64)
			is.NotError(t, err)
			got := d.i.queryValues("select k from p where a = ? order by k", values([]any{value}))
			is.Equal(t, "", got.err)
			want := d.o.run(t, src)
			is.Equal(t, "", want.err)
			is.True(t, len(want.rows) > 0, "the value of "+tc.refused+" finds no row")
			is.EqualSlice(t, want.rows, got.rows)
		})
	}
}

// Each refusal of a generated statement leads to one that runs, in at most four steps, and that gives the
// rows of SQLite, also those for the first statement where it has no LIMIT. The aliases take the names of
// columns, so that a name of ORDER BY can mean either.
func TestEngine_distinctAdvice_generated(t *testing.T) {
	d := distinctDuo(t, 0)
	limit := regexp.MustCompile(`; (?:write (.+) before the \*, and )?add (?:ORDER BY )?(.+?)(?: to the ORDER BY)?$`)
	groups := func(list []string) string {
		var terms []string
		for _, item := range list {
			if term, _, _ := strings.Cut(item, " as "); !slices.Contains(terms, term) {
				terms = append(terms, term)
			}
		}
		return strings.Join(terms, ", ")
	}
	steps := map[string]int{}
	for seed := range uint64(4000) {
		r := rand.New(rand.NewPCG(seed, 2))
		pick := func(options ...string) string { return options[r.IntN(len(options))] }
		from, columns := "p", []string{"a", "s", "k", "r"}
		if r.IntN(3) == 0 {
			from, columns = "p "+pick("", "left ")+"join c on c.p = p.k", []string{"p.a", "p.s", "p.k", "c.k", "c.v", "c.p"}
		}
		var list, by []string
		for range 1 + r.IntN(3) {
			item := pick(columns...)
			switch r.IntN(8) {
			case 0, 1:
				item = pick(columns[0], columns[2]) + " " + pick("+ 1", "* 2", "+ ?", "is null", "> 1")
			case 2:
				item = pick("*", "*", pick(columns[0], columns[2])+" + 1")
				if from != "p" {
					item = pick("p.*", "c.*", "*")
				}
			case 3:
				item = "7"
			}
			if !strings.Contains(item, "*") && r.IntN(2) == 0 {
				item += " as " + pick("a", "s", "k", "n")
			}
			list = append(list, item)
		}
		for range r.IntN(3) {
			term := pick(columns...)
			if r.IntN(4) == 0 {
				term = columns[0] + pick(" * 2", " * ?", " is not null", " < 2")
			}
			if item := pick(list...); r.IntN(4) == 0 && strings.Contains(item, " ") && !strings.ContainsAny(item, "?7") {
				value, alias, _ := strings.Cut(item, " as ")
				if term = value; alias != "" && r.IntN(2) == 0 {
					term = alias
				}
			}
			if !slices.ContainsFunc(by, func(other string) bool { return strings.TrimSuffix(other, " desc") == term }) {
				by = append(by, term+pick("", " desc"))
			}
		}
		tail := pick("", " limit 2", " limit 3")
		grouped, moved, dropped, front, listed := false, false, 0, 0, len(list)
		write := func() string {
			src := "select distinct " + strings.Join(list, ", ") + " from " + from
			if grouped {
				src = "select " + strings.Join(list, ", ") + " from " + from + " group by " + groups(list)
			}
			if by != nil {
				src += " order by " + strings.Join(by, ", ")
			}
			return src + tail
		}
		args := func(src string) (engine, sqlite []any) {
			for range strings.Count(src, "?") {
				engine, sqlite = append(engine, int64(1)), append(sqlite, int64(1))
			}
			return engine, sqlite
		}
		first := write()
		src, trace := first, []string{first}
		for step := 0; ; step++ {
			of, bound := args(src)
			got := d.i.queryValues(src, values(of))
			message, _, _ := strings.Cut(strings.TrimPrefix(got.message, "s4ql: not supported: "), " (at offset")
			if got.err != "not supported" {
				if step > 0 {
					steps[fmt.Sprint(step, " steps")]++
				}
				want := d.o.run(t, src, bound...)
				is.Equal(t, "", want.err, src)
				is.True(t, want.String() == got.String() || otherZero(t, d.o, src, bound, stmtOf(src).(*stmt.Select), got, want), fmt.Sprintf("%v gives %v, and SQLite %v", strings.Join(append(trace, src), "\n"), got, want))
				if (grouped || dropped == len(list)-listed || by == nil) && !moved && !strings.Contains(first, "limit") {
					// The rows are those of the first statement, once the added columns are left out.
					var rows, wanted []string
					for _, row := range got.rows {
						for range front {
							_, row, _ = strings.Cut(row, ",")
						}
						for range len(list) - listed - front {
							row = row[:strings.LastIndex(row, ",")]
						}
						rows = append(rows, strings.ReplaceAll(row, "-0", "0"))
					}
					steps["compared with the first"]++
					_, bound := args(first)
					for _, row := range d.o.run(t, first, bound...).rows {
						wanted = append(wanted, strings.ReplaceAll(row, "-0", "0"))
					}
					is.EqualSlice(t, dropDuplicates(wanted), dropDuplicates(rows), strings.Join(append(trace, src), "\n"))
				}
				break
			}
			if !strings.Contains(message, "SELECT DISTINCT") && step == 0 {
				// A form that the plain select has refused too.
				steps["other refusals"]++
				break
			}
			trace = append(trace, message, src)
			is.True(t, step < 4, strings.Join(trace, "\n"))
			named := func(of string) int {
				if number, ok := strings.CutPrefix(of, "result column "); ok {
					n, err := strconv.Atoi(number)
					is.NotError(t, err)
					for i, item := range list {
						width := map[string]int{"p.*": 5, "c.*": 3, "*": map[bool]int{true: 5, false: 8}[from == "p"]}[item]
						if n -= max(width, 1); n <= 0 {
							return i
						}
					}
				}
				return slices.IndexFunc(list, func(item string) bool { return item == of })
			}
			// terms gives those that the advice lists, with the aliases that it asks for.
			terms := func(advised string) []string {
				var terms []string
				for _, term := range strings.Split(advised, ", ") {
					term, descending := strings.CutSuffix(term, " desc")
					if of, ok := strings.CutPrefix(term, "a new alias of "); ok {
						steps["new alias"]++
						at := named(of)
						list[at], _, _ = strings.Cut(list[at], " as ")
						term = fmt.Sprintf("z%v_%v", len(list), at)
						list[at] += " as " + term
					} else if of, ok := strings.CutPrefix(term, "an alias of "); ok {
						at := named(of)
						term = fmt.Sprintf("z%v_%v", len(list), at)
						list[at] = of + " as " + term
					}
					terms = append(terms, term+map[bool]string{true: " desc"}[descending])
				}
				return terms
			}
			if strings.HasSuffix(message, "; write the expression before the *") {
				steps["expression before the *"]++
				star := slices.IndexFunc(list, func(item string) bool { return strings.HasSuffix(item, "*") })
				at := star + slices.IndexFunc(list[star:], func(item string) bool {
					return slices.ContainsFunc(by, func(term string) bool {
						return strings.Contains(term, " ") && strings.HasPrefix(item, strings.TrimSuffix(term, " desc"))
					})
				})
				list, moved = slices.Concat(list[at:at+1], list[:at], list[at+1:]), true
				src = write()
				continue
			}
			if what, advice, ok := strings.Cut(message, " outside the list of SELECT DISTINCT; "); ok {
				column := strings.TrimPrefix(what, "ORDER BY ")
				at := slices.IndexFunc(by, func(term string) bool {
					term = strings.TrimSuffix(term, " desc")
					return term == column || what == "ORDER BY" && strings.Contains(term, " ") && !slices.ContainsFunc(list, func(item string) bool { return strings.HasPrefix(item, term) })
				})
				is.True(t, at >= 0, strings.Join(trace, "\n"))
				direction := map[bool]string{true: " desc"}[strings.HasSuffix(by[at], " desc")]
				column = strings.TrimSuffix(by[at], " desc")
				_, groups, _ := strings.Cut(advice, "write GROUP BY in place of DISTINCT and ORDER BY ")
				switch {
				case strings.HasPrefix(advice, "leave out ORDER BY"):
					steps["leave out ORDER BY"]++
					by = nil
				case groups != "" && r.IntN(2) == 0:
					steps["GROUP BY"]++
					grouped = true
					by = terms(groups)
				default:
					steps["add to the list"]++
					if what == "ORDER BY" {
						alias := fmt.Sprintf("z%v", len(list))
						list, by[at] = append([]string{column + " as " + alias}, list...), alias+direction
						front++
					} else {
						list = append(list, column)
					}
					if strings.Contains(advice, "drop the duplicates") {
						steps["drop the duplicates"]++
						dropped++
					}
					if strings.Contains(advice, "leave out LIMIT") {
						tail = ""
					}
				}
			} else {
				m := limit.FindStringSubmatch(message)
				is.True(t, m != nil, strings.Join(trace, "\n"))
				steps["LIMIT"]++
				var moved []string
				if m[1] != "" {
					steps["before the *"]++
					moved = strings.Split(m[1], ", ")
				}
				at := map[string]int{}
				for _, of := range moved {
					at[of] = named(of)
				}
				by = append(by, terms(m[2])...)
				var before, after []string
				for i, item := range list {
					if slices.Contains(slices.Collect(maps.Values(at)), i) {
						before = append(before, item)
					} else {
						after = append(after, item)
					}
				}
				list = append(before, after...)
			}
			src = write()
		}
	}
	t.Log(steps)
	for _, kind := range []string{"1 steps", "2 steps", "LIMIT", "before the *", "new alias", "leave out ORDER BY", "GROUP BY", "drop the duplicates", "expression before the *", "compared with the first"} {
		is.True(t, steps[kind] > 0, kind)
	}
}

// lastFirst moves the first column of each row to its end.
func lastFirst(rows []string) []string {
	var moved []string
	for _, row := range rows {
		first, rest, _ := strings.Cut(row, ",")
		moved = append(moved, rest+","+first)
	}
	return moved
}

// withoutLast leaves out the last column of each row, and then each row that is there already.
func withoutLast(rows []string) []string {
	var first []string
	for _, row := range rows {
		if row = row[:strings.LastIndex(row, ",")]; !slices.Contains(first, row) {
			first = append(first, row)
		}
	}
	return first
}

// dropOutside leaves out the last two columns, as withoutLast does the last.
func dropOutside(rows []string) []string {
	for i, row := range rows {
		rows[i] = row[:strings.LastIndex(row, ",")]
	}
	return withoutLast(rows)
}

func withoutFirst(rows []string) []string { return withoutLast(lastFirst(rows)) }

func dropDuplicates(rows []string) []string {
	return slices.Compact(slices.Sorted(slices.Values(rows)))
}

func sumOf(rows []string) []string {
	var sum int
	for _, row := range rows {
		n, _ := strconv.Atoi(row)
		sum += n
	}
	return []string{fmt.Sprint(sum)}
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
			{"select distinct a, s from t", "10", "10"},
			{"select distinct s, a from t order by a", "10", "10"},
			{"select distinct a, s from t order by a, s limit 3", "3", ""},
			{"select distinct a + 1 from t", "5", "5"},
			{"select distinct t.a from t join t as u on u.k = t.k", "5", "5"},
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
		_, err := givenRows(t, i, "select distinct k + 1 from t")
		is.Error(t, core.ErrSpoolLimit, err)
	})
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
		// drawn is whether the event has the direction that the engine drew.
		drawn bool
	}{
		{"select distinct a from t", "4", "2", "delivered", "", true},
		{"select distinct b from t", "4", "2", "sorted", "2", true},
		{"select distinct a from t order by a", "4", "2", "delivered", "", false},
		{"select distinct a from t where a = 2", "2", "1", "delivered", "", true},
		{"select distinct k, b from t", "4", "4", "delivered", "", true},
		{"select distinct a, b from t order by b", "4", "3", "sorted", "3", true},
		{"select distinct a, b from t order by b, a", "4", "3", "sorted", "3", false},
		{"select distinct a from t order by a limit 1", "1", "1", "delivered", "", false},
		{"select distinct 1 from t", "4", "1", "delivered", "", true},
		{"select distinct b from t where k = 1", "1", "1", "delivered", "", false},
		{"select distinct t.b from t join t as u on u.a = t.a", "8", "2", "sorted", "2", true},
		{"select a from t", "", "4", "", "", true},
		{"select distinct 1", "", "1", "", "", false},
		{"select k from t where a = (select distinct a from t where a = 1)", "", "2", "", "", true},
	} {
		is.Equal(t, "", i.query(tc.q).err, tc.q)
		ev, _ := h.last(t)
		is.Equal(t, tc.compared, ev["statement.distinct.rows"], tc.q)
		is.Equal(t, tc.given, ev[engine.AttrRows], tc.q)
		is.Equal(t, tc.order, ev["statement.order"], tc.q)
		is.Equal(t, tc.spooled, ev["statement.spool_rows"], tc.q)
		is.Equal(t, tc.drawn, ev[engine.AttrDirection] != "", tc.q)
	}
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
	text := o.run(t, c.Src, args...)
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
	outcome := o.outcome(t, s, got, event)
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
		if !otherZero(t, o, c.Src, args, s, got, text) {
			return fail("the engine gives %v, and SQLite for the text %v", got, text)
		}
		if count != nil {
			count(otherZeroKind)
		}
	}
	if failure := judgeAdvice(c, got, count); failure != "" {
		return fail("%v", failure)
	}
	countNeeds("a DISTINCT", got, event, count)
	if got.err != "not supported" && c.Follows != "" && count != nil {
		count("advice followed: " + c.Follows)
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
// judges it if it holds it. Otherwise its rows are compared with SQLite's as a multiset, and an error that
// s4ql has alone with what the text can fail by.
func (p *pair) checkDistinct(c stmttest.Call, s *stmt.Select) string {
	t := p.t
	t.Helper()
	fail := func(format string, args ...any) string {
		return fmt.Sprintf("%q with %#v: %v", c.Src, c.Args, fmt.Sprintf(format, args...))
	}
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
	want := p.o.run(t, c.Src, args...)
	p.prev, _ = p.o.changes(t)
	evaluated := func(err string) bool { return err == tooBig || err == "1/1: integer overflow" }
	switch {
	case a.err == "not supported":
		p.y.excused("a refusal of a DISTINCT that the model does not hold")
	case a.err == want.err && a.err != "":
	case a.err == tooBig:
		p.y.excused("a DISTINCT over the length limit")
	case a.err == evaluationError, a.err == "1/1: integer overflow" && (want.err == "" || evaluated(want.err)):
		return p.unmodelled(c, a, false)
	case a.err != "" || want.err != "" && !evaluated(want.err):
		return fail("the engine gives %v (%v), and SQLite %v", a, a.message, want)
	case want.err != "":
		// SQLite tests the conditions in another order.
		if conditionsOf(s) < 2 {
			return fail("the engine gives %v, and SQLite %v", a, want)
		}
		p.y.excused("SQLite's error in a DISTINCT with several conditions")
	case c.Query && a.String() != want.String():
		if !otherZero(t, p.o, c.Src, args, s, a, want) {
			return fail("the engine gives %v, and SQLite %v", a, want)
		}
		p.y.excused(otherZeroKind)
	}
	return ""
}

func TestPair_checkDistinct(t *testing.T) {
	t.Run("should excuse a column that an ORDER BY names twice, and hold the order of two columns to the model", func(t *testing.T) {
		y := tally{}
		p := newPair(t, newInstance(t, engine.Options{}), y)
		is.Equal(t, "", p.step(stmttest.Call{Src: "create table w (k integer primary key, a integer, s text) strict, without rowid"}))
		is.Equal(t, "", p.step(stmttest.Call{Src: "insert into w values (1, 2, 'a'), (2, 2, 'b')"}))
		for _, src := range []string{"select distinct a from w order by a, w.a", "select distinct a as x from w order by x, w.a", "select distinct * from w order by w.a, a", "select distinct a, s from w order by a, s"} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Query: true}), src)
		}
		is.Equal(t, 3, y["excused: a refusal of a DISTINCT that the model does not hold"])
		is.Equal(t, 1, y["reached: distinct: DISTINCT over a table"])
	})
}
