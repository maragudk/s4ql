package engine_test

import (
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/s4qlpb"
)

func TestEngine_kept(t *testing.T) {
	const table = "create table t1 (v1 int primary key, v2 int not null, v3 text not null) strict, without rowid"

	t.Run("should resolve and plan a statement once for its schema, at its second run", func(t *testing.T) {
		for _, test := range []struct {
			sql  string
			args []any
			// resolved is how often the runs resolve it.
			resolved uint64
		}{
			{"select v2, v3 from t1 where v1 = ?", []any{1}, 1},
			{"select * from t1 where v2 >= ? order by v2, v1 limit ?", []any{1, 2}, 1},
			{"select v1, v2 + ? as v4 from t1 order by v4, v1", []any{1}, 1},
			{"select v1 from t1 where v3 like ? order by v1", []any{"a%"}, 1},
			{"select v1 from t1 where v1 = ? or v2 in (1, ?) order by v1", []any{1, 2}, 1},
			{"select v2, sum(v1) from t1 where v1 > ? group by v2 having count(*) > 0 order by v2", []any{1}, 1},
			{"select v2 + 1 from t1 where v1 > ? group by v2 + 1 order by count(*), v2 + 1", []any{0}, 1},
			{"select a.v2, b.v3 from t1 as a join t1 as b on b.v1 = a.v2 where a.v1 = ? order by a.v1, b.v1", []any{1}, 1},
			{"insert into t1 (v3, v1, v2) values (?, 7, 1) on conflict (v1) do update set v2 = v2 + excluded.v2 where v2 < 100 returning v2 + 1", []any{"a"}, 1},
			{"insert into t1 values (?, 7, 'a') on conflict do nothing", []any{1}, 1},
			{"update t1 set v2 = v2 + ? where v1 = 1 returning *", []any{1}, 1},
			{"delete from t1 where v1 = ? returning v1", []any{1}, 1},
			{"select v1, (select max(v2) from t1 where v1 > ?) from t1 order by v1", []any{1}, 1},
			{"select v1, (select max(t2.v2) from t1 as t2 where t2.v1 = t1.v2 and t2.v2 >= ?) from t1 order by v1", []any{1}, 1},
			{"select v1 from t1 where exists (select v2 from t1 where v2 = ?) order by v1", []any{1}, 1},
			{"select v1 from (select v1 from t1 where v2 >= ?) as t2 order by v1", []any{1}, 1},
			{"select v1 from t1 where v1 > ? union select v2 from t1 order by 1", []any{1}, 1},
			{"select v1, row_number() over (order by v2, v1) from t1 where v1 > ? order by v1", []any{1}, 1},
			{"insert into t1 select v1, v2, v3 from t1 where v1 < ? order by v1", []any{1}, 1},
			{"select v1 from t1 where v1 in (select v2 from t1 where v1 = ?) order by v1", []any{1}, 1},
			{"with t2 as (select v1 from t1) select v1 from t2 where v1 = ? order by v1", []any{1}, 1},
			{"select distinct v2 from t1 where v1 > ? order by v2", []any{1}, 1},
		} {
			i := newInstance(t, engine.Options{})
			is.Equal(t, "", i.exec(table).err)
			is.Equal(t, "", i.exec("insert into t1 values (1, 2, 'a'), (2, 3, 'ab'), (3, 1, 'b')").err)
			before := i.e.TextsResolved()
			for run := range 5 {
				_, err := runText(t, i.c, test.sql, test.args...)
				is.NotError(t, err, test.sql)
				is.NotError(t, i.e.CheckTexts())
				if run == 0 {
					is.Equal(t, before, i.e.TextsResolved(), "a text that runs once is not worth it")
				}
			}
			is.Equal(t, test.resolved, i.e.TextsResolved()-before, test.sql)
			is.Equal(t, test.resolved > 0, i.e.TextsHaveResolution(test.sql), test.sql)
			kept, bytes := i.e.TextsKept()
			is.True(t, i.e.TextsSize() <= bytes+kept*1000, fmt.Sprint(test.sql, ": ", i.e.TextsSize(), " bytes, counted as ", bytes))
		}
	})

	t.Run("should answer for the arguments of each run, of whatever types those before it had", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		run := func(sql string, args ...any) ([]string, error) { return runText(t, i.c, sql, args...) }
		for _, sql := range []string{
			"create table t1 (v1 int primary key, v2 int, v3 text) strict, without rowid", "create index i1 on t1 (v2)", "create index i2 on t1 (v3, v2 desc)",
			"insert into t1 values (1, 10, 'a'), (2, null, 'ab'), (3, 10, null), (4, 30, 'b'), (5, 2, 'a')",
		} {
			_, err := run(sql)
			is.NotError(t, err, sql)
		}
		values := []any{1, nil, 10, 2.5, "a", 10.0, nil, 3, "ab", 2, "", 1e300}
		answered := 0
		for _, sql := range []string{
			"select v1 from t1 where v1 = ?1",
			"select v1 from t1 where v1 = nullif(?1, 1)",
			"select v1, v3 from t1 where v2 = ?1 order by v3, v1",
			"select v1 from t1 where v2 > ?1 order by v2, v1",
			"select v1 from t1 where v2 >= ?1 and v2 < ?2 order by v1 limit 2",
			"select v1 from t1 where v1 in (?1, ?2) order by v1 desc",
			"select v1 from t1 where v3 = ?2 and v2 in (?1, 30) order by v2, v1",
			"select v1 from t1 where ?1 = 1 or v1 = ?2 order by v1",
			"select v1 from t1 where ?1 is null and v2 = 10 order by v1",
			"select v1 from t1 where v3 like ?1 order by v1",
			"select v1 from t1 where v2 is ?1 order by v1",
			"select a.v1, b.v1 from t1 as a join t1 as b on b.v1 = a.v2 where a.v1 > ?1 and b.v2 <> ?2 order by a.v1, b.v1",
			"select v2, count(*) from t1 where v1 >= ?1 group by v2 order by v2",
			"select v1 + ?1 from t1 where v1 <= ?2 order by v1",
		} {
			for n := range values {
				args := []any{values[n], values[(n*5+3)%len(values)]}
				if !strings.Contains(sql, "?2") {
					args = args[:1]
				}
				got, err := run(sql, args...)
				// The same text read anew keeps nothing of the runs before.
				anew, errAnew := run(fmt.Sprint(sql, " -- ", n), args...)
				is.Equal(t, fmt.Sprint(anew, errAnew), fmt.Sprint(got, err), fmt.Sprint(sql, args))
				is.NotError(t, i.e.CheckTexts(), fmt.Sprint(sql, args))
				if err == nil {
					answered++
				}
			}
		}
		is.True(t, answered > 60, fmt.Sprint(answered))
	})

	t.Run("should decide by the values of each run where a -0.0 is stored, or meets a 0.0", func(t *testing.T) {
		const row, column = "s4ql: 0.0 or -0.0 by the order of the rows in the result column 1", "s4ql: negative zero for the REAL column t1.v2"
		for _, test := range []struct {
			sql string
			// failure is that of the run with -0.0.
			failure string
			kept    bool
		}{
			{"select iif(v1 = 1, 0.0, ?) as v4 from t1 order by v4", row, true},
			{"select iif(v1 = 1, 0.0, ?) as v4 from t1 order by v4 limit 1", row, true},
			{"select iif(v1 = 1, 0.0, ?1) as v4 from t1 group by iif(v1 = 1, 0.0, ?1) order by v4", row, true},
			{"select min(iif(v1 = 1, 0.0, ?)) from t1", row, true},
			{"select min(iif(v1 < 3, 0.0, ?)) as v4 from t1 group by v1 order by v4 limit 1", row, true},
			{"select distinct iif(v1 = 1, 0.0, ?) as v4 from t1 order by v4", row, true},
			{"update t1 set v2 = ? where v1 = 1", column, true},
			{"insert into t1 values (1, ?) on conflict (v1) do update set v2 = excluded.v2", column, true},
			{"insert into t1 values (1, 0.5) on conflict (v1) do update set v2 = ?", column, true},
		} {
			i := newInstance(t, engine.Options{})
			for _, sql := range []string{"create table t1 (v1 int primary key, v2 real not null) strict, without rowid", "insert into t1 values (1, 0.5), (2, 1.5), (3, 2.5)"} {
				is.Equal(t, "", i.exec(sql).err)
			}
			// The arguments of all runs have one type. The first run keeps nothing, and the second what the others take.
			for n, arg := range []float64{0, 0, 0, math.Copysign(0, -1), math.Copysign(0, -1), 0, 0} {
				got, err := runText(t, i.c, test.sql, arg)
				if math.Signbit(arg) {
					is.Equal(t, test.failure, fmt.Sprint(err), test.sql)
				} else {
					is.NotError(t, err, fmt.Sprint(test.sql, " in run ", n))
					is.True(t, !strings.Contains(fmt.Sprint(got), "-0"), fmt.Sprint(test.sql, got))
				}
				is.NotError(t, i.e.CheckTexts(), test.sql)
			}
			is.Equal(t, test.kept, i.e.TextsHaveResolution(test.sql), test.sql)

			// So does one that ran first with -0.0.
			i = newInstance(t, engine.Options{})
			is.Equal(t, "", i.exec("create table t1 (v1 int primary key, v2 real not null) strict, without rowid").err)
			is.Equal(t, "", i.exec("insert into t1 values (1, 0.5), (2, 1.5), (3, 2.5)").err)
			for _, arg := range []float64{math.Copysign(0, -1), math.Copysign(0, -1), 0, 0, math.Copysign(0, -1)} {
				_, err := runText(t, i.c, test.sql, arg)
				is.Equal(t, math.Signbit(arg), err != nil, fmt.Sprint(test.sql, err))
			}
		}
	})

	t.Run("should hold for the schema of each run, also in a transaction and after its rollback, and after a change by another connection", func(t *testing.T) {
		const (
			byIndex = "select v1, v2 from t1 where v2 > ? order by v2, v1"
			total   = "select v1, v2 from t1 where v2 > ? order by v2"
			all     = "select * from t1 where v1 = ?"
			write   = "insert into t1 (v1, v2) values (?, 5) on conflict (v2) do nothing"
			tie     = "s4ql: not supported: SELECT with an ORDER BY that can tie"
		)
		for _, test := range []struct {
			name, sql, change, before, after string
		}{
			{"an index that serves is dropped", byIndex, "drop index i1", "[1,2 2,5]", "[1,2 2,5]"},
			{"a unique index that makes the order total is dropped", total, "drop index i1", "[1,2 2,5]", tie},
			{"a unique index that makes the order total is created", total, "create unique index i1 on t1 (v2)", tie, "[1,2 2,5]"},
			{"the index of the conflict is dropped", write, "drop index i1", "[]", "ON CONFLICT clause does not match"},
			{"a column is added", all, "alter table t1 add column v3 text not null default 'a'", "[1,2]", `[1,2,"a"]`},
			{"a column is renamed", all, "alter table t1 rename column v1 to v3", "[1,2]", "no such column: v1"},
			{"the table is dropped", all, "drop table t1", "[1,2]", "no such table: t1"},
		} {
			for _, how := range []string{"on its own", "by another connection", "in a transaction"} {
				i := newInstance(t, engine.Options{})
				_, err := runText(t, i.c, "create table t1 (v1 int primary key, v2 int not null) strict, without rowid")
				is.NotError(t, err)
				_, err = runText(t, i.c, "insert into t1 values (1, 2), (2, 5)")
				is.NotError(t, err)
				if !strings.HasPrefix(test.change, "create ") {
					_, err = runText(t, i.c, "create unique index i1 on t1 (v2)")
					is.NotError(t, err)
				}
				expect := func(expected string) {
					t.Helper()
					for range 2 {
						got, err := runText(t, i.c, test.sql, 1)
						if strings.HasPrefix(expected, "[") {
							is.NotError(t, err, test.name, how)
							is.Equal(t, expected, fmt.Sprint(got), test.name, how)
							continue
						}
						is.True(t, err != nil && strings.Contains(err.Error(), expected), fmt.Sprint(test.name, " ", how, ": ", got, err))
					}
				}
				expect(test.before)
				switch how {
				case "on its own":
					_, err = runText(t, i.c, test.change)
				case "by another connection":
					c := i.e.Conn()
					_, err = runText(t, c, test.change)
					is.NotError(t, c.Close(t.Context()))
				case "in a transaction":
					is.NotError(t, i.c.Begin(t.Context()))
					expect(test.before)
					_, err = runText(t, i.c, test.change)
					is.NotError(t, err)
					expect(test.after)
					is.NotError(t, i.c.Rollback(t.Context()))
					expect(test.before)
					_, err = runText(t, i.c, test.change)
				}
				is.NotError(t, err, test.name, how)
				expect(test.after)
			}
		}
	})

	t.Run("should keep nothing of a statement whose tables have too many bytes, and count the bytes of the others", func(t *testing.T) {
		wide := func(columns int) string {
			var b strings.Builder
			b.WriteString("create table t1 (v1 int primary key")
			for n := range columns {
				fmt.Fprintf(&b, ", a_column_with_a_long_name_%v text not null default 'a'", n)
			}
			b.WriteString(") strict, without rowid")
			return b.String()
		}
		for _, test := range []struct {
			columns int
			kept    bool
		}{{1500, false}, {150, true}} {
			i := newInstance(t, engine.Options{})
			is.Equal(t, "", i.exec(wide(test.columns)).err)
			sql := func(n int) string { return fmt.Sprint("select v1 from t1 where v1 = ? + ", n) }
			for n := range 200 {
				for range 2 {
					_, err := runText(t, i.c, sql(n), 1)
					is.NotError(t, err)
				}
			}
			kept, bytes := i.e.TextsKept()
			is.True(t, kept > 0)
			size := i.e.TextsSize()
			is.True(t, bytes <= engine.MaxTextsBytes && size <= engine.MaxTextsBytes, fmt.Sprintf("%v bytes, counted as %v", size, bytes))
			before := i.e.TextsResolved()
			_, err := runText(t, i.c, sql(199), 1)
			is.NotError(t, err)
			is.Equal(t, before, i.e.TextsResolved(), "neither resolves again")
			is.Equal(t, test.kept, i.e.TextsHaveResolution(sql(199)))
		}
	})

	t.Run("should give each of several connections its own answer while the schema changes, also for the race detector", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		is.Equal(t, "", i.exec("create table t1 (v1 int primary key, v2 int not null) strict, without rowid").err)
		is.Equal(t, "", i.exec("insert into t1 (v1, v2) values (1, 10), (2, 20), (3, 30), (4, 40), (5, 50)").err)
		queries := []string{
			"select v1 from t1 where v2 = ? order by v1",
			"select v1 from t1 where v1 in (select v1 from t1 where v2 = ?) order by v1",
			"select v1 from t1 where v1 = (select max(v1) from t1 where v2 = ?) order by v1",
			"with q as (select v1, v2 + 0 as n from t1) select v1 from q where n = ? order by v1",
			"select distinct v1 from t1 where v2 = ? order by v1",
			"select v1, row_number() over (order by v1) from t1 where v2 = ? order by v1",
			"select v1 from t1 where v2 = ? union select v1 from t1 where v1 = 0 order by 1",
		}
		var wg sync.WaitGroup
		for g := range 6 {
			c := i.e.Conn()
			wg.Go(func() {
				defer func() {
					if err := c.Close(t.Context()); err != nil {
						t.Error(err)
					}
				}()
				for n := range 60 {
					v1 := int64((g+n)%5 + 1)
					expected, arg := fmt.Sprint("[", v1, "]"), s4qlpb.Value_builder{Integer: new(10 * v1)}.Build()
					if (g+n)%4 == 0 {
						expected, arg = "[]", s4qlpb.Value_builder{Null: &s4qlpb.Null{}}.Build()
					}
					rows, err := c.Query(t.Context(), queries[(g+n)%len(queries)], arg)
					if err != nil {
						t.Error(err)
						return
					}
					got := []int64{}
					for row, err := range rows.All() {
						if err != nil {
							t.Error(err)
							return
						}
						got = append(got, row[0].GetInteger())
					}
					if fmt.Sprint(got) != expected {
						t.Errorf("got %v for %v", got, arg)
					}
				}
			})
		}
		for range 10 {
			is.Equal(t, "", i.exec("create index i1 on t1 (v2)").err)
			is.Equal(t, "", i.exec("drop index i1").err)
		}
		wg.Wait()
		is.NotError(t, i.e.CheckTexts())
	})
}

// runText runs the statement sql with the arguments, and gives its rows as text.
func runText(t *testing.T, c *engine.Conn, sql string, args ...any) ([]string, error) {
	t.Helper()
	var values []*s4qlpb.Value
	for _, a := range args {
		switch a := a.(type) {
		case nil:
			values = append(values, s4qlpb.Value_builder{Null: &s4qlpb.Null{}}.Build())
		case int:
			values = append(values, s4qlpb.Value_builder{Integer: new(int64(a))}.Build())
		case float64:
			values = append(values, s4qlpb.Value_builder{Real: new(a)}.Build())
		case string:
			values = append(values, s4qlpb.Value_builder{Text: new(a)}.Build())
		}
	}
	rows, err := c.Query(t.Context(), sql, values...)
	if err != nil {
		return nil, err
	}
	var all []string
	for row, err := range rows.All() {
		if err != nil {
			return all, err
		}
		var texts []string
		for _, v := range row {
			texts = append(texts, valueText(t, v))
		}
		all = append(all, strings.Join(texts, ","))
	}
	return all, nil
}

func TestEngine_keptCorrelatedSets(t *testing.T) {
	i := newInstance(t, engine.Options{})
	is.Equal(t, "", i.exec("create table a (k int primary key) strict, without rowid").err)
	is.Equal(t, "", i.exec("create table b (j int primary key) strict, without rowid").err)
	is.Equal(t, "", i.exec("insert into a values (1),(2),(3)").err)
	is.Equal(t, "", i.exec("insert into b values (1),(2),(3)").err)
	const sql = "select k from a where k in (select j from b where j = a.k) order by k"
	for run := range 4 {
		rows, err := i.c.Query(t.Context(), sql)
		is.NotError(t, err)
		n := 0
		for _, err := range rows.All() {
			is.NotError(t, err)
			n++
			is.Equal(t, 0, rows.StatementSets(), fmt.Sprint("after row ", n, " of run ", run+1))
		}
		is.Equal(t, 3, n)
	}
	is.True(t, i.e.TextsHaveResolution(sql))
}
