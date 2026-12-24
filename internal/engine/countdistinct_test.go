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
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

func TestEngine_countDistinct(t *testing.T) {
	// everywhere runs each statement on SQLite and on the engine, in both directions and with the values
	// in Go, in a database from the first, and moved to one after a few.
	everywhere := func(t *testing.T, d *duo, srcs ...string) {
		t.Helper()
		for _, buffer := range append(sortBuffers, 60) {
			d.i.e.SetSortBuffer(buffer)
			for _, backward := range []bool{false, true} {
				d.i.e.SetPath(engine.Path{Forward: !backward, Backward: backward})
				for _, src := range srcs {
					d.run(src).ok()
				}
			}
		}
	}

	t.Run("should count the different values that are not NULL, alone and beside other aggregates", func(t *testing.T) {
		d := distinctDuo(t, 0)
		everywhere(t, d,
			"select count(distinct a) from p", "select count(distinct r) from p", "select count(distinct s) from p", "select count(distinct b) from p",
			"select count(distinct k) from p", "select count(distinct a) as n from p", "select COUNT(DISTINCT a) from p", "select count(distinct a) from e",
			"select count(distinct p.a) from p", "select count(distinct x.a) from p x", "select count(distinct a), count(distinct a) from p",
			"select count(distinct a), count(a), count(*), min(a), max(a), sum(a), avg(a) from p", "select sum(r), count(distinct r), avg(r) from p",
			"select count(distinct a), count(distinct s), count(distinct b), count(distinct r) from p", "select count(distinct a) + count(distinct s) * 2 from p",
			"select count(distinct a), 1, 'x', null from p", "select 6 / count(distinct a) from p",
			"select count(distinct a) from p where a = 1", "select count(distinct s) from p where k > 2", "select count(distinct a) from p where k = 9",
			"select count(distinct a) from p where k = 1", "select count(distinct s) from p where a is null", "select count(distinct a) from p where 1 = 0",
			"select count(distinct a), count(distinct s) from p where a in (1, 2)", "select count(distinct a) from p where a = (select n from one)",
			"select count(distinct a), exists (select * from c) from p",
		)
	})

	t.Run("should count the values of an expression", func(t *testing.T) {
		d := distinctDuo(t, 0)
		everywhere(t, d,
			"select count(distinct a + 1) from p", "select count(distinct a * 0) from p", "select count(distinct r * 0.0) from p", "select count(distinct r * -1.0) from p",
			"select count(distinct lower(s)) from p", "select count(distinct s || 'x'), count(distinct s) from p", "select count(distinct hex(b)) from p", "select count(distinct a + k) from p",
			"select count(distinct 1) from p", "select count(distinct 'x') from p", "select count(distinct null) from p", "select count(distinct 1.5) from e", "select count(distinct 1 + 1) from p",
			"select count(distinct a * 1.5) from p", "select count(distinct 1), count(distinct 1.0), count(distinct '1'), count(distinct x'31') from p",
			// Every row of a statement has one time.
			"select count(distinct current_timestamp), count(distinct unixepoch()) from p", "select a, count(distinct date()) from p group by a order by a", "select count(distinct current_time || s) from p",
		)
		for _, v := range []any{int64(1), 1.0, "1", []byte("1"), nil} {
			d.run("select count(distinct ?), count(distinct s) from p", v).ok()
		}
	})

	t.Run("should count in each group, in the list, in HAVING, and in ORDER BY", func(t *testing.T) {
		d := distinctDuo(t, 0)
		everywhere(t, d,
			"select a, count(distinct s) from p group by a order by a", "select a, count(distinct k) from p group by a order by a desc", "select s, count(distinct a), count(*) from p group by s order by s",
			"select a, count(distinct a) from p group by a order by a", "select r, count(distinct a), count(distinct b) from p group by r order by r", "select b, sum(r), count(distinct r) from p group by b order by b",
			"select a from p group by a having count(distinct s) > 1 order by a", "select a, count(distinct s) from p group by a having count(distinct s) = 1 order by a",
			"select a, count(*) from p group by a having count(distinct s) < count(s) order by a", "select a from p group by a having count(distinct r) = 2 and count(distinct s) = 2 order by a",
			"select a from p group by a order by count(distinct s), a", "select a, count(distinct s) as n from p group by a order by n desc, a", "select a, count(distinct k) from p group by a order by count(distinct k) desc, a limit 1",
			"select a, count(distinct s) from p group by a order by a limit 2", "select a, count(distinct s) from p group by a order by a limit 0", "select a, s, count(distinct b) from p group by a, s order by a, s",
			"select a + 1, count(distinct a) from p group by a + 1 order by a + 1", "select a, count(distinct lower(s)) from p where k < 7 group by a order by a", "select a, count(distinct k) from e as p group by a order by a",
			"select a, max(k), count(distinct s) from p group by a order by a", "select a, count(distinct 1) from p group by a order by a",
		)
		d.run("create index pa on p (a, k)").ok()
		everywhere(t, d, "select a, count(distinct s), count(distinct k) from p group by a order by a", "select a, count(distinct s) from p group by a order by a desc limit 2")
	})

	t.Run("should count over an inner and a left join", func(t *testing.T) {
		d := distinctDuo(t, 0)
		everywhere(t, d,
			"select count(distinct p.a) from p join c on c.p = p.k", "select count(distinct c.v), count(distinct p.k), count(*) from p join c on c.p = p.k", "select count(distinct c.k) from p left join c on c.p = p.k",
			"select count(distinct c.v), count(distinct p.k), count(*) from p left join c on c.p = p.k", "select p.a, count(distinct c.v) from p left join c on c.p = p.k group by p.a order by p.a",
			"select p.k, count(distinct c.v), count(c.k) from p left join c on c.p = p.k group by p.k order by p.k", "select p.k from p join c on c.p = p.k group by p.k having count(distinct c.v) < count(*) order by p.k",
			"select c.v, count(distinct p.a + c.k) from p join c on c.p = p.k group by c.v order by c.v", "select count(distinct c.v) from p left join c on c.p = p.k where c.k is null",
		)
	})

	t.Run("should count in a scalar subquery of a select and of a write", func(t *testing.T) {
		d := distinctDuo(t, 0)
		everywhere(t, d,
			"select k from p where a = (select count(distinct p) from c where p < 4) order by k", "select k from p where k > (select count(distinct a) from p) order by k",
			"select k from p where k = (select count(distinct a) from e) order by k", "select k from p where a = (select count(distinct v) from c group by p order by p desc limit 1) order by k",
			"select count(distinct a) from p where k > (select count(distinct a) from p)",
		)
		d.run("update c set v = 'q' where k = (select count(distinct a) from p)").ok()
		d.run("delete from p where k > (select count(distinct s) from p)").ok()
		d.same()
	})

	t.Run("should take both zeros for one value, and count each row's NULL as none", func(t *testing.T) {
		d := newDuo(t, 0, "create table t (k int primary key, g int, x real, i int) strict, without rowid", "create index tx on t (x)")
		for k, v := range []string{"0.0, 9007199254740993", "-0.0, 9007199254740992", "null, null", "1.0, 0", "null, null", "1e300, -9223372036854775808", "-0.0, 9223372036854775807", "9007199254740992.0, 0"} {
			d.run(fmt.Sprintf("insert into t values (%v, %v, %v)", k, k%2, v)).ok()
		}
		everywhere(t, d, "select count(distinct x), count(distinct i), count(distinct i * 1.0) from t", "select g, count(distinct x), count(distinct i) from t group by g order by g", "select count(distinct x * 0.0) from t", "select count(distinct -x * 0.0) from t")
	})

	t.Run("should count what the transaction wrote", func(t *testing.T) {
		d := distinctDuo(t, 0)
		is.NotError(t, d.i.c.Begin(t.Context()))
		is.Equal(t, "", d.o.run(t, "begin").err)
		d.run("insert into p values (8, 5, 1.5, 'x', null)").ok()
		d.run("select count(distinct a) from p").ok()
		d.run("delete from p where a = 5").ok()
		d.run("select count(distinct a) from p").ok()
		is.NotError(t, d.i.c.Rollback(t.Context()))
		is.Equal(t, "", d.o.run(t, "rollback").err)
		d.run("select count(distinct a) from p").ok()
	})

	t.Run("should compute the argument for a duplicate too, and give its error in the order of the text", func(t *testing.T) {
		d := newDuo(t, 0, "create table t (k int primary key, a int, z int) strict, without rowid", "create index ta on t (a)",
			"insert into t values (1, 1, 1)", "insert into t values (2, 1, 1)", "insert into t values (3, 2, 0)", "insert into t values (4, 2, 9223372036854775807)")
		for _, tc := range []struct {
			src string
			err error
		}{
			{"select count(distinct 1 / z) from t where k < 4", expr.ErrDivisionByZero},
			{"select count(distinct a), count(distinct 1 / z) from t where k < 4", expr.ErrDivisionByZero},
			{"select count(distinct z + 1) from t", expr.ErrOverflow},
			{"select count(distinct 1 / z), count(distinct z + 1) from t where k <> 4", expr.ErrDivisionByZero},
			{"select a, count(distinct 1 / z) from t where k < 4 group by a order by a desc", expr.ErrDivisionByZero},
			{"select 1 / (count(distinct a) - 2) from t", expr.ErrDivisionByZero},
			{"select a from t group by a having 1 / (count(distinct z) - 2) = 1 order by a", expr.ErrDivisionByZero},
		} {
			for _, backward := range []bool{false, true} {
				d.i.e.SetPath(engine.Path{Forward: !backward, Backward: backward})
				is.Error(t, tc.err, d.i.query(tc.src).eval, tc.src)
			}
		}
	})

	t.Run("should give the errors of SQLite", func(t *testing.T) {
		d := distinctDuo(t, 0)
		for _, src := range []string{
			"select count(distinct q) from p", "select count(distinct a) from q", "select count(distinct k) from p join c on c.p = p.k", "select count(distinct a) as n from p where n = 1 and q = 1",
			"select k from p where count(distinct a) = 1", "select a from p group by a having count(distinct q) = 1", "select count(distinct a) from p where k = (select count(distinct q) from c)",
		} {
			got, want := d.i.query(src), d.o.runAsWritten(t, src)
			is.True(t, want.err != "", src)
			is.Equal(t, want.err, got.err, src+" "+got.message)
			is.Equal(t, want.offset, got.offset, src)
		}
	})

	t.Run("should refuse a value whose record is over the length limit, which SQLite takes by some plans", func(t *testing.T) {
		d := newDuo(t, 2000, "create table t (k int primary key, s text) strict, without rowid")
		for n, refused := range map[int]bool{1997: false, 1998: true, 2000: true} {
			d.run("insert into t values (1, ?) on conflict (k) do update set s = excluded.s", strings.Repeat("a", n-10)).ok()
			got := d.i.query("select count(distinct s || 'aaaaaaaaaa') from t")
			want := d.o.runAsWritten(t, "select count(distinct s || 'aaaaaaaaaa') from t")
			if !refused {
				is.Equal(t, want.String(), got.String())
				continue
			}
			is.Equal(t, "18/18: string or blob too big", want.err, fmt.Sprint(n))
			is.Equal(t, "s4ql: not supported: count(DISTINCT) of a value over the length limit; leave the value out with WHERE, and count it in the application (at offset 7)", got.message, fmt.Sprint(n))
		}
		// A key that leaves one row spares SQLite the record.
		long := strings.Repeat("a", 2000)
		is.EqualSlice(t, []string{"1"}, d.o.runAsWritten(t, "select count(distinct ?) from t where k = 1", long).rows)
		is.Equal(t, "not supported", d.i.queryValues("select count(distinct ?) from t where k = 1", values([]any{long})).err)
		d.run("select count(distinct s) from t where s <> ?", long).ok()
	})
}

// TestEngine_countDistinctAdvice follows the message of each refusal of DISTINCT in a call: the
// statement that it tells to write gives what SQLite gives for the refused one.
func TestEngine_countDistinctAdvice(t *testing.T) {
	d := distinctDuo(t, 0)
	d.run("insert into c values (6, 4, 'zz')").ok()
	perGroup := func(apply func([]string) []string) func([]string) []string {
		return func(rows []string) []string {
			var keys []string
			values := map[string][]string{}
			for _, row := range rows {
				key, value, _ := strings.Cut(row, ",")
				if _, ok := values[key]; !ok {
					keys, values[key] = append(keys, key), nil
				}
				values[key] = append(values[key], value)
			}
			var out []string
			for _, key := range keys {
				out = append(out, key+","+apply(values[key])[0])
			}
			return out
		}
	}
	given := func(rows []string) []string {
		return slices.DeleteFunc(slices.Clone(rows), func(row string) bool { return row == "null" })
	}
	sum := func(rows []string) []string {
		if rows = given(rows); len(rows) == 0 {
			return []string{"null"}
		}
		return sumOf(rows)
	}
	// total is a real, also of no value.
	total := func(rows []string) []string { return []string{"real " + sumOf(given(rows))[0]} }
	for _, tc := range []struct {
		refused, what, at, rewrite string
		apply                      func(rows []string) []string
	}{
		{"select sum(distinct a) from p", "DISTINCT in sum or avg; select the values with SELECT DISTINCT, beside any GROUP BY terms, and add or average those that are not NULL in the application", "distinct", "select distinct a from p", sum},
		{"select a, sum(distinct k * 0 + 2) from p group by a", "DISTINCT in sum or avg; select the values with SELECT DISTINCT, beside any GROUP BY terms, and add or average those that are not NULL in the application", "distinct", "select distinct a, k * 0 + 2 from p", perGroup(sum)},
		{"select avg(distinct a) from p", "DISTINCT in sum or avg; select the values with SELECT DISTINCT, beside any GROUP BY terms, and add or average those that are not NULL in the application", "distinct", "select distinct a from p", func(rows []string) []string {
			var n int
			_, err := fmt.Sscan(sum(rows)[0], &n)
			is.NotError(t, err)
			return []string{fmt.Sprintf("real %g", float64(n)/float64(len(given(rows))))}
		}},
		{"select total(distinct a) from p", "DISTINCT in total; select the values with SELECT DISTINCT, beside any GROUP BY terms, and add those that are not NULL in the application", "total", "select distinct a from p", total},
		{"select total(distinct a) from e", "DISTINCT in total; select the values with SELECT DISTINCT, beside any GROUP BY terms, and add those that are not NULL in the application", "total", "select distinct a from e", total},
		{"select p, group_concat(distinct v) from c group by p", "DISTINCT in group_concat or string_agg; select the values with SELECT DISTINCT, beside any GROUP BY terms, and join those that are not NULL in the application", "group_concat", "select distinct p, v from c", perGroup(func(rows []string) []string {
			if rows = given(rows); len(rows) == 0 {
				return []string{"null"}
			}
			var texts []string
			for _, row := range rows {
				texts = append(texts, strings.Trim(row, `"`))
			}
			slices.Sort(texts)
			return []string{fmt.Sprintf("%q", strings.Join(texts, ","))}
		})},
		{"select min(distinct a), max(a) from p", "DISTINCT in a call; leave out DISTINCT", "distinct", "select min(a), max(a) from p", nil},
		{"select max(distinct s) from p", "DISTINCT in a call; leave out DISTINCT", "distinct", "select max(s) from p", nil},
		{"select a, min(distinct s) from p group by a", "DISTINCT in a call; leave out DISTINCT", "distinct", "select a, min(s) from p group by a", nil},
		{"select distinct count(distinct a) from p", "DISTINCT with an aggregate; leave out DISTINCT", "distinct count", "select count(distinct a) from p", nil},
		{"select distinct a, count(distinct s) from p group by a", "DISTINCT with GROUP BY; leave out DISTINCT", "distinct a", "select a, count(distinct s) from p group by a", nil},
	} {
		t.Run(tc.refused, func(t *testing.T) {
			is.Equal(t, fmt.Sprintf("s4ql: not supported: %v (at offset %v)", tc.what, strings.Index(tc.refused, tc.at)), d.i.query(tc.refused).message)
			want := d.o.runAsWritten(t, tc.refused)
			is.Equal(t, "", want.err)
			got := d.i.query(tc.rewrite)
			is.Equal(t, d.o.runAsWritten(t, tc.rewrite).String(), got.String())
			rows := got.rows
			if tc.apply != nil {
				rows = tc.apply(rows)
			}
			is.EqualSlice(t, slices.Sorted(slices.Values(want.rows)), slices.Sorted(slices.Values(rows)))
		})
	}

	t.Run("should refuse what SQLite refuses", func(t *testing.T) {
		is.Equal(t, `near "*": syntax error`, d.i.query("select count(distinct *) from p").message)
		is.Equal(t, `1/1: near "*": syntax error`, d.o.runAsWritten(t, "select count(distinct *) from p").err)
		for _, q := range []string{
			"select count(distinct a, s) from p",
			"select 1 + COUNT(distinct a, s, a) from p group by s",
			"select count(distinct a, s), count(nosuch) from p",
			"select count(nosuch), count(distinct a, s) from p",
			"select count(distinct nosuch, s) from p",
			"select count(distinct a, nosuch) from p",
			"select count(distinct lower(nosuch), nosuch2) from p",
			"select count(distinct count(distinct a, s)) from p",
			"select count(distinct count(*), s) from p",
			"select count(distinct a, s) from nosuch",
			"select count(distinct a, s) from p where nosuch = 1",
			"select a from p group by a having count(distinct a, s) > 1 and count(nosuch) = 1",
			"select a from p group by a order by count(distinct a, s)",
			"select k from p where count(distinct a, s) = 1",
			"select k from p where nosuch = 1 and count(distinct a, s) = 1",
			"select k from p where k = (select count(distinct a, s) from p)",
			"update p set a = 1 where k = count(distinct a, s)",
			"delete from p where count(distinct a, s) = 1",
			"select 1 from p having COUNT(distinct a, s) > 0",
			"select count(distinct x.a, x.s) from p as x join p as y on y.k = x.a",
		} {
			got, want := d.i.query(q), d.o.runAsWritten(t, q)
			is.True(t, want.err != "", q)
			is.Equal(t, want.err, got.err, q+" "+got.message)
			is.Equal(t, want.offset, got.offset, q)
		}
	})
}

func TestEngine_countDistinctSpool(t *testing.T) {
	// Each of the values takes 26 bytes of the limit, or 18 and those of its text.
	const limit = 1000
	h := &events{}
	i := newInstance(t, engine.Options{})
	i.close()
	i.spoolLimit = limit
	i.open(true, engine.Options{Logger: slog.New(h)})
	is.Equal(t, "", i.exec("create table t (k int primary key, g int, a int, s text) strict, without rowid").err)
	for k := range 300 {
		is.Equal(t, "", i.exec(fmt.Sprintf("insert into t values (%v, %v, %v, '%v')", k, k/30, (k*7)%5, strings.Repeat("x", 20+k%2))).err)
	}
	for _, buffer := range append(sortBuffers, 100) {
		i.e.SetSortBuffer(buffer)
		t.Run(fmt.Sprintf("should count many rows with few values under a small limit, and release each group, with %v bytes in Go", buffer), func(t *testing.T) {
			for _, tc := range []struct {
				q, want, rows, bytes string
			}{
				{"select count(distinct a) from t", "5", "5", "130"},
				{"select count(distinct s) from t", "2", "2", "77"},
				{"select count(distinct a), count(distinct s), count(distinct a + 1) from t", "5,2,5", "12", "337"},
				{"select count(distinct k) from t where k < 38", "38", "38", "988"},
				{"select count(distinct k) from t where k < 0", "0", "0", "0"},
			} {
				got := i.query(tc.q)
				is.Equal(t, "", got.err, tc.q+got.message)
				is.EqualSlice(t, []string{tc.want}, got.rows)
				ev, _ := h.last(t)
				is.Equal(t, tc.rows, ev["statement.spool_rows"], tc.q)
				is.Equal(t, tc.bytes, ev["statement.spool_bytes"], tc.q)
			}
			_, err := givenRows(t, i, "select count(distinct k) from t where k < 39")
			is.Error(t, core.ErrSpoolLimit, err)
			_, err = givenRows(t, i, "select count(distinct a), count(distinct k * 2) from t")
			is.Error(t, core.ErrSpoolLimit, err)
			// The statement goes on as if nothing had happened.
			is.EqualSlice(t, []string{"5"}, i.query("select count(distinct a) from t").rows)
		})
	}
	t.Run("should hold the values of one group at a time", func(t *testing.T) {
		is.Equal(t, "", i.exec("create index tg on t (g, k, a, s)").err)
		for _, buffer := range append(sortBuffers, 100) {
			i.e.SetSortBuffer(buffer)
			got := i.query("select g, count(distinct k) from t group by g order by g")
			is.Equal(t, "", got.err, got.message)
			is.Equal(t, 10, len(got.rows))
			ev, _ := h.last(t)
			is.Equal(t, "delivered", ev["statement.order"])
			is.Equal(t, "30", ev["statement.spool_rows"])
			is.Equal(t, "780", ev["statement.spool_bytes"])
		}
	})
	t.Run("should log no values where the statement ends before it reads a row", func(t *testing.T) {
		i.e.SetSortBuffer(sortBuffers[0])
		for _, tc := range []struct{ q, rows string }{
			{"select g, count(distinct k) from t group by g having 1 = 0", ""},
			{"select a, count(distinct k) from t group by a having 1 = 0 order by a", ""},
			{"select g, count(distinct k) from t group by g having 1 = 0 order by count(distinct k), g", "0"},
			{"select count(distinct a) from t having 1 = 0", "5"},
			{"select a, count(distinct k) from t group by a order by a limit 0", ""},
			{"select a, count(distinct k) from t group by a order by count(distinct k), a limit 0", ""},
		} {
			got := i.query(tc.q)
			is.Equal(t, "", got.err, tc.q+got.message)
			is.Equal(t, 0, len(got.rows))
			ev, _ := h.last(t)
			is.Equal(t, tc.rows, ev["statement.spool_rows"], tc.q)
		}
	})
	t.Run("should give the bytes of a group back before the statement sorts its row", func(t *testing.T) {
		for _, buffer := range sortBuffers {
			i.e.SetSortBuffer(buffer)
			// The values take 987 bytes, and the row of the group fits only without them.
			got := i.query("select count(distinct k), count(distinct a), count(distinct s) from t where g = 1 group by g order by count(distinct k), g")
			is.Equal(t, "", got.err, got.message)
			is.EqualSlice(t, []string{"30,5,2"}, got.rows)
		}
	})
}

// countsDistinct reports whether s is a select with a count(distinct x) of its own, and not one of a
// subquery alone.
func countsDistinct(s stmt.Statement) bool {
	sel, ok := s.(*stmt.Select)
	return ok && !sel.Distinct && stmttest.CountsDistinct(sel)
}

// judgeCountDistinct compares the answer got of the engine to the call c of the select s with a
// count(distinct x), and the event of the statement, or nil, with [stmttest.CountDistinctModel] on the
// database of o, as [judgeDistinct] does, and its rows with those that SQLite gives for the text.
func judgeCountDistinct(t testing.TB, o *oracle, c stmttest.Call, s *stmt.Select, got answer, event map[string]string, forced *stmttest.Access, count func(string)) string {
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
	outer := o.joinTable(t, s.Table)
	var inner *stmttest.JoinTable
	if joins(s) {
		inner = new(o.joinTable(t, s.Join.Table))
	}
	if forced != nil && forced.Index != "" && !slices.ContainsFunc(outer.Indexes, func(ix stmttest.TableIndex) bool { return ix.Name == forced.Index }) {
		forced = nil
	}
	m, err := stmttest.PlanCountDistinct(s, args, outer, inner, forced, o.joinRows(t))
	if err != nil {
		return fail("the model of count(distinct x) does not hold the statement: %v", err)
	}
	outcome := joinOutcome(got, event)
	if outcome.Refused != "" && m.Refusal() == "" {
		return fail("the engine refuses it with %v, and the rules do not", got.message)
	}
	failure, err := m.Judge(outcome, count)
	switch {
	case err != nil:
		return fail("the model of count(distinct x) fails: %v", err)
	case failure != "":
		return fail("%v", failure)
	case got.err == "" && c.Query && (text.err != "" || text.String() != got.String()):
		return fail("the engine gives %v, and SQLite for the text %v", got, text)
	}
	if failure := judgeAdvice(c, got, count); failure != "" {
		return fail("%v", failure)
	}
	if got.err != "not supported" && c.Follows != "" && count != nil {
		count("advice followed: " + c.Follows)
	}
	return ""
}

// checkCountDistinctModel runs the call c of the select s with a count(distinct x) on both instances of
// the pair and compares each with SQLite, as [judgeCountDistinct] says: the other instance reads every row
// of the table.
func (p *pair) checkCountDistinctModel(c stmttest.Call, s *stmt.Select) string {
	p.t.Helper()
	return p.checkModel(c, "countdistinct: ", "count(distinct x)", func(got answer, event map[string]string, forced *stmttest.Access, count func(string)) string {
		return judgeCountDistinct(p.t, p.o, c, s, got, event, forced, count)
	})
}
