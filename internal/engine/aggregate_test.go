package engine_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"maragu.dev/is"

	"maragu.dev/s4ql/internal/ctxtest"
	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/sql/sqlerr"
	"maragu.dev/s4ql/internal/sql/stmt"
)

func TestEngine_countStar(t *testing.T) {
	setUp := []string{
		"create table e (k int primary key, a int) strict, without rowid",
		"create table t (k int primary key, a int, s text, r real, b blob, n int not null) strict, without rowid",
		"create index t_a on t (a)",
		"create index t_s on t (s)",
		"create index t_na on t (n, a)",
		"insert into t values (1, 10, 'x', 1.5, x'01', 1)",
		"insert into t values (2, 20, null, -0.0, x'02', 1)",
		"insert into t values (3, null, null, null, null, 2)",
		"insert into t values (4, 10, 'y', 4.5, x'', 2)",
		"insert into t values (5, null, 'z', null, x'05', 3)",
		"create table u (k int primary key, a int) strict, without rowid",
		"insert into u values (1, 10)",
		"insert into u values (2, null)",
	}

	t.Run("should give SQLite's count and columns over an empty table, no passing rows, rows with NULL, and every WHERE", func(t *testing.T) {
		d := newDuo(t, 0, setUp...)
		for _, c := range []struct {
			src  string
			args []any
		}{
			// Empty table.
			{"select count(*) from e", nil},
			{"select count(*) as n from e", nil},
			{"select count(*) from e where k = 1", nil},
			{"select count(*) from e where a is null", nil},
			{"select count(*), count(*) as n from e", nil},
			// Full table, rows with NULLs (including a row where every nullable column is NULL).
			{"select count(*) from t", nil},
			{"select COUNT( * ), \"count\"(*) as c, count( /* c */ * ) /* d */ from t", nil},
			// No row passing WHERE.
			{"select count(*) from t where k = 999", nil},
			{"select count(*) from t where k > 100", nil},
			{"select count(*) from t where a = 999", nil},
			{"select count(*) from t where a = null", nil},
			{"select count(*) from t where k = 1 and k = 2", nil},
			{"select count(*) from t where k is null", nil},
			{"select count(*) from t where a in (999)", nil},
			{"select count(*) from t where exists (select k from e)", nil},
			// Filtering on NULLs, parameters, arithmetic, text functions, IN, and subqueries.
			{"select count(*) from t where a is null", nil},
			{"select count(*) from t where a is not null", nil},
			{"select count(*) from t where s is null and r is null and b is null", nil},
			{"select count(*) as n from t where a = ? and k >= ?", []any{int64(10), int64(2)}},
			{"select count(*) from t where a = ? and n = ?", []any{int64(10), int64(1)}},
			{"select count(*) from t where k = ?", []any{int64(5)}},
			{"select count(*) from t where k >= 2 and k <= 4", nil},
			{"select count(*) from t where k + n > 4", nil},
			{"select count(*) from t where lower(s) = 'y'", nil},
			{"select count(*) from t where a in (10, 20)", nil},
			{"select count(*) from t where a not in (10)", nil},
			{"select count(*) from t where a = (select a from u where k = 1)", nil},
			{"select count(*) from t where a = (select a from u where k = 2)", nil},
			{"select count(*) from t where exists (select k from u where a = 10)", nil},
			// Single-row table and alias with the same name as a column of the table.
			{"select count(*) as a from t where a = 10", nil},
			{"select count(*) from u where k = 1", nil},
		} {
			got := d.run(c.src, c.args...)
			is.Equal(t, "", got.got.err, fmt.Sprint(c.src, ": ", got.got.message))
		}
	})

	t.Run("should count over every kind of access, run forward without drawing a direction, and report telemetry", func(t *testing.T) {
		h := &events{}
		exp := tracetest.NewInMemoryExporter()
		tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp))
		t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })

		var opts engine.Options
		opts.Logger = slog.New(h)
		opts.Tracer = tp.Tracer("test")
		// Even with backward forced on the engine, an aggregate query reads forward without drawing a direction.
		opts.Path(engine.Path{Backward: true})
		i := newInstance(t, opts)
		for _, src := range setUp {
			is.Equal(t, "", i.exec(src).err, src)
		}
		for _, c := range []struct {
			src, wantAccess, wantIndex string
			wantRead, wantCount        string
		}{
			{"select count(*) from t", "full_scan", "", "5", "5"},
			{"select count(*) from e", "full_scan", "", "0", "0"},
			{"select count(*) from t where k = 3", "primary_key", "", "1", "1"},
			{"select count(*) from t where k = 99", "primary_key", "", "0", "0"},
			{"select count(*) from t where k >= 2 and k <= 4", "primary_key", "", "3", "3"},
			{"select count(*) from t where a = 10", "index", "t_a", "2", "2"},
			{"select count(*) from t where a is null", "index", "t_a", "2", "2"},
			{"select count(*) from t where n = 2 and a = 10", "index", "t_na", "1", "1"},
			{"select count(*) from t where n = 1 and r > 1.0", "index", "t_na", "2", "1"},
			{"select count(*) from t where k = 1 and k = 2", "primary_key", "", "1", "0"},
			{"select count(*) from t where k = null", "none", "", "0", "0"},
			{"select count(*) from t where k is null", "none", "", "0", "0"},
		} {
			exp.Reset()
			got := i.query(c.src)
			is.Equal(t, "", got.err, c.src)
			is.Equal(t, fmt.Sprint([]string{c.wantCount}), fmt.Sprint(got.rows), c.src)
			is.True(t, got.access != nil && !got.access.Backward, c.src)

			ev, _ := h.last(t)
			is.Equal(t, c.wantAccess, ev[engine.AttrAccess], c.src)
			is.Equal(t, c.wantIndex, ev[engine.AttrIndex], c.src)
			is.Equal(t, c.wantRead, ev[engine.AttrRowsRead], c.src)
			is.Equal(t, "1", ev[engine.AttrRows], c.src)
			is.Equal(t, "", ev[engine.AttrDirection], c.src)

			spans := exp.GetSpans()
			is.True(t, len(spans) > 0, c.src)
			attrs := map[string]string{}
			for _, a := range spans[len(spans)-1].Attributes {
				attrs[string(a.Key)] = a.Value.String()
			}
			is.Equal(t, c.wantAccess, attrs[engine.AttrAccess], c.src)
			is.Equal(t, c.wantRead, attrs[engine.AttrRowsRead], c.src)
			is.Equal(t, "1", attrs[engine.AttrRows], c.src)
			_, hasDir := attrs[engine.AttrDirection]
			is.True(t, !hasDir, c.src)
		}
	})

	t.Run("should count in a write transaction after own writes and rollback, and in a read-only transaction", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		o := newOracle(t)
		for _, src := range setUp {
			is.Equal(t, "", i.exec(src).err, src)
			is.Equal(t, "", o.run(t, src).err, src)
		}

		// Write transaction: insert, update, delete, count at each step, then rollback.
		is.NotError(t, i.c.Begin(t.Context()))
		is.Equal(t, "", o.run(t, "begin").err)
		for _, s := range []string{
			"insert into t values (6, 10, 'w', 6.5, x'06', 4)",
			"insert into t values (7, null, null, null, null, 4)",
		} {
			is.Equal(t, "", i.exec(s).err, s)
			is.Equal(t, "", o.run(t, s).err, s)
		}
		is.Equal(t, o.run(t, "select count(*) from t").String(), i.query("select count(*) from t").String())
		is.Equal(t, o.run(t, "select count(*) from t where a = 10").String(), i.query("select count(*) from t where a = 10").String())
		is.Equal(t, o.run(t, "select count(*) from t where a is null").String(), i.query("select count(*) from t where a is null").String())
		is.Equal(t, "", i.exec("delete from t where k = 1").err)
		is.Equal(t, "", o.run(t, "delete from t where k = 1").err)
		is.Equal(t, o.run(t, "select count(*) from t").String(), i.query("select count(*) from t").String())
		is.Equal(t, o.run(t, "select count(*) from t where a = 10").String(), i.query("select count(*) from t where a = 10").String())
		is.NotError(t, i.c.Rollback(t.Context()))
		is.Equal(t, "", o.run(t, "rollback").err)
		is.Equal(t, o.run(t, "select count(*) from t").String(), i.query("select count(*) from t").String())
		is.Equal(t, o.run(t, "select count(*) from t where a = 10").String(), i.query("select count(*) from t where a = 10").String())

		// Write transaction committed, while a read-only transaction holds the earlier snapshot.
		ro := i.e.Conn()
		t.Cleanup(func() { _ = ro.Close(context.Background()) })
		is.NotError(t, ro.BeginReadOnly(t.Context()))
		is.NotError(t, i.c.Begin(t.Context()))
		is.Equal(t, "", i.exec("insert into e values (1, 100)").err)
		is.Equal(t, "", i.exec("insert into t values (6, 10, 'w', 6.5, x'06', 4)").err)
		is.NotError(t, i.c.Commit(t.Context()))

		// Read-only tx still sees the snapshot before the commit.
		roRows, err := ro.Query(t.Context(), "select count(*) from e")
		is.NotError(t, err)
		var roCount []int64
		for row, err := range roRows.All() {
			is.NotError(t, err)
			roCount = append(roCount, row[0].GetInteger())
		}
		is.Equal(t, fmt.Sprint([]int64{0}), fmt.Sprint(roCount))
		roRows2, err := ro.Query(t.Context(), "select count(*) from t")
		is.NotError(t, err)
		var roCountT []int64
		for row, err := range roRows2.All() {
			is.NotError(t, err)
			roCountT = append(roCountT, row[0].GetInteger())
		}
		is.Equal(t, fmt.Sprint([]int64{5}), fmt.Sprint(roCountT))
		is.NotError(t, ro.Commit(t.Context()))

		// Outside the read-only tx, both committed inserts are visible.
		is.Equal(t, "[1]", fmt.Sprint(i.query("select count(*) from e").rows))
		is.Equal(t, "[6]", fmt.Sprint(i.query("select count(*) from t").rows))
	})

	t.Run("should give the same counts after a restart on the cache and after a replay into an empty cache", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		o := newOracle(t)
		for _, src := range setUp {
			is.Equal(t, "", i.exec(src).err, src)
			is.Equal(t, "", o.run(t, src).err, src)
		}
		queries := []string{
			"select count(*) from e",
			"select count(*) from t",
			"select count(*) as n from t where a = 10",
			"select count(*) from t where a is null",
			"select count(*) from t where k >= 2 and k <= 5",
		}
		var before []string
		for _, q := range queries {
			want := o.run(t, q).String()
			is.Equal(t, want, i.query(q).String(), q)
			before = append(before, want)
		}

		// Restart on the existing cache.
		i.restart(false, engine.Options{})
		for idx, q := range queries {
			is.Equal(t, before[idx], i.query(q).String(), "after restart: "+q)
		}

		// Replay the log into an empty cache.
		i.restart(true, engine.Options{})
		for idx, q := range queries {
			is.Equal(t, before[idx], i.query(q).String(), "after replay: "+q)
		}
	})

	t.Run("should report an evaluation error in WHERE in forward order and before the one row", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		for _, src := range []string{
			"create table t (k int primary key, a int, s text) strict, without rowid",
			"insert into t values (1, 10, 'ab')",
			"insert into t values (2, 0, 'cd')",
			"insert into t values (3, 0, 'ef')",
		} {
			is.Equal(t, "", i.exec(src).err, src)
		}

		// Row k=2 divides by zero first; k=3 overflows too, forward order hits k=2 (no row yielded).
		rows, err := i.c.Query(t.Context(), "select count(*) from t where 10 / a = 1")
		is.NotError(t, err)
		var count int
		var gotErr error
		for _, err := range rows.All() {
			if err != nil {
				gotErr = err
				break
			}
			count++
		}
		is.Equal(t, 0, count)
		is.True(t, errors.Is(gotErr, expr.ErrDivisionByZero), fmt.Sprint(gotErr))

		// Forward order chooses row k=2's error over row k=3's error even if the engine forces backward.
		var opts engine.Options
		opts.Path(engine.Path{Backward: true})
		ib := newInstance(t, opts)
		for _, src := range []string{
			"create table t (k int primary key, a int, b int) strict, without rowid",
			"insert into t values (1, 1, 1)",
			"insert into t values (2, 0, 1)",
			"insert into t values (3, 1, 9223372036854775807)",
		} {
			is.Equal(t, "", ib.exec(src).err, src)
		}
		rows, err = ib.c.Query(t.Context(), "select count(*) from t where 10 / a = 1 and b + 1 > 0")
		is.NotError(t, err)
		count, gotErr = 0, nil
		for _, err := range rows.All() {
			if err != nil {
				gotErr = err
				break
			}
			count++
		}
		is.Equal(t, 0, count)
		is.True(t, errors.Is(gotErr, expr.ErrDivisionByZero), fmt.Sprint(gotErr))

		// Scalar subquery with more than one row fails before yielding any row.
		_, err = i.c.Query(t.Context(), "select count(*) from t where a = (select a from t)")
		is.True(t, errors.Is(err, engine.ErrSubqueryRows), fmt.Sprint(err))
	})

	t.Run("should stop counting when the context is canceled", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		is.Equal(t, "", i.exec("create table t (k int primary key) strict, without rowid").err)
		is.NotError(t, i.c.Begin(t.Context()))
		for k := range 20 {
			is.Equal(t, "", i.exec(fmt.Sprintf("insert into t values (%v)", k)).err)
		}
		is.NotError(t, i.c.Commit(t.Context()))

		// Cancel at increasing call counts of ctx.Err: once Query succeeds, All must fail with
		// context.Canceled and yield no row before the full count completes.
		sawScanCancel := false
		for after := 1; after <= 40; after++ {
			ctx := ctxtest.EndAtErr(t.Context(), after)
			rows, err := i.c.Query(ctx, "select count(*) from t")
			if err != nil {
				is.True(t, errors.Is(err, context.Canceled), fmt.Sprint(err))
				continue
			}
			var yielded int
			var iterErr error
			for _, err := range rows.All() {
				if err != nil {
					iterErr = err
					break
				}
				yielded++
			}
			if iterErr != nil {
				is.True(t, errors.Is(iterErr, context.Canceled), fmt.Sprint(iterErr))
				is.Equal(t, 0, yielded)
				sawScanCancel = true
			} else {
				is.Equal(t, 1, yielded)
			}
		}
		is.True(t, sawScanCancel)
	})

	t.Run("should enforce column limits and column name length limits as SQLite does", func(t *testing.T) {
		cols := make([]string, 2001)
		for idx := range cols {
			cols[idx] = "count(*)"
		}
		pin(t, []string{"create table t (k int primary key) strict, without rowid"},
			"select "+strings.Join(cols, ", ")+" from t",
			"1/1: too many columns in result set")

		i := newInstanceLimited(t, engine.Options{}, nil, 1000)
		o := newOracle(t)
		o.lengthLimit(t, 1000)
		is.Equal(t, "", i.exec("create table t (k int primary key) strict, without rowid").err)
		is.Equal(t, "", o.run(t, "create table t (k int primary key) strict, without rowid").err)
		longName := "select count(*) as " + strings.Repeat("a", 1001) + " from t"
		is.Equal(t, o.run(t, longName).String(), i.query(longName).String())
		// Result column name length limit precedes misuse of aggregate in WHERE, as in SQLite.
		longMisuse := "select count(*) as " + strings.Repeat("a", 1001) + " from t where count(*) > 1"
		is.Equal(t, o.run(t, longMisuse).String(), i.query(longMisuse).String())
	})

	t.Run("should refuse every unsupported aggregate form", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		for _, src := range setUp {
			is.Equal(t, "", i.exec(src).err, src)
		}
		refusals := []struct {
			src, want string
		}{
			{"select count(*), a from t", "column beside an aggregate"},
			{"select a, count(*) from t", "column beside an aggregate"},
			{"select count(*), a + 1 from t", "column beside an aggregate"},
			{"select count(*), * from t", "* beside an aggregate"},
			{"select *, count(*) from t", "* beside an aggregate"},
			{"select count(*), 1 from t", "value beside an aggregate"},
			{"select 1, count(*) from t", "value beside an aggregate"},
			{"select count(*), ? from t", "value beside an aggregate"},
			{"select count(*), 1 + 2 from t", "value beside an aggregate"},
			{"select count() from t", "count without *"},
			{"select count(a) from t", "count with an argument"},
			{"select count(distinct a) from t", "DISTINCT or ALL"},
			{"select count(*) filter (where a > 0) from t", "FILTER clause"},
			{"select count(*) over () from t", "OVER clause"},
			{"select sum(a) from t", "aggregate other than count(*)"},
			{"select avg(a) from t", "aggregate other than count(*)"},
			{"select min(a) from t", "aggregate other than count(*)"},
			{"select max(a) from t", "aggregate other than count(*)"},
			{"select total(a) from t", "aggregate other than count(*)"},
			{"select group_concat(s) from t", "aggregate other than count(*)"},
			{"select string_agg(s, ',') from t", "aggregate other than count(*)"},
			{"select count(*) + 1 from t", "count(*) as an operand"},
			{"select count(*) = 1 from t", "count(*) as an operand"},
			{"select k from t where a = (select count(*) from u)", "result column other than a column or *"},
			{"select k from t where exists (select count(*) from u)", "aggregate in a subquery"},
			{"select count(*)", "aggregate without FROM"},
			{"select count(*) from t order by k", "ORDER BY with an aggregate"},
			{"select count(*) from t limit 1", "LIMIT with an aggregate"},
			{"insert into e values (1, count(*))", "function call"},
			{"delete from e returning count(*)", "result column other than a column or *"},
			{"create table w (k int primary key, v int default (count(*))) strict, without rowid", "function other than lower, hex, strftime, or randomblob"},
			{"select count(*) as n from e where n > 0", "alias in WHERE"},
		}
		for _, c := range refusals {
			var err error
			if strings.HasPrefix(c.src, "select") {
				_, err = i.c.Query(t.Context(), c.src)
			} else {
				_, err = i.c.Exec(t.Context(), c.src)
			}
			is.True(t, errors.Is(err, stmt.ErrNotSupported), fmt.Sprint(c.src, ": ", err))
			is.True(t, strings.Contains(err.Error(), c.want), fmt.Sprint(c.src, ": got ", err, ", want ", c.want))
		}
	})

	t.Run("should match SQLite's aggregate misuse errors in WHERE and SET, with exact codes and ordering", func(t *testing.T) {
		setup := []string{
			"create table t (k int primary key, a int) strict, without rowid",
			"create table u (k int primary key, b int) strict, without rowid",
		}
		cases := []struct {
			src, want string
		}{
			// Non-aggregate SELECT, UPDATE, DELETE, DO UPDATE: "misuse of aggregate function <Name>()".
			{"select k from t where count(*) > 1", "1/1: misuse of aggregate function count()"},
			{"select k from t where 1 < count(*)", "1/1: misuse of aggregate function count()"},
			{"select k from t where COUNT(*) > 1", "1/1: misuse of aggregate function COUNT()"},
			{`select k from t where "Count"(*) > 1`, "1/1: misuse of aggregate function Count()"},
			{"select k from t where count(*) is null", "1/1: misuse of aggregate function count()"},
			{"select k from t where count(*) in (1, 2)", "1/1: misuse of aggregate function count()"},
			{"select k from t where k in (count(*), 1)", "1/1: misuse of aggregate function count()"},
			{"select k from t where count(*) + 1 = 2", "1/1: misuse of aggregate function count()"},
			{"select k from t where -count(*) = 1", "1/1: misuse of aggregate function count()"},
			{"select k from t where count(*) = 1 and COUNT(*) = 2", "1/1: misuse of aggregate function count()"},
			{"select k from t where count(*) = COUNT(*)", "1/1: misuse of aggregate function COUNT()"},
			{"select k from t where count(*) = 1 and nope = 2", "1/1: misuse of aggregate function count()"},
			{"select k from t where count(*) is null and nope = 2", "1/1: misuse of aggregate function count()"},
			{"select k from t where nope is null and count(*) = 1", "1/1: no such column: nope"},
			{"select k from t where count(*) = nope", "1/1: no such column: nope"},
			{"select k from t where nope = count(*)", "1/1: no such column: nope"},
			{"select k from t where count(*) + nope = 1", "1/1: no such column: nope"},
			{"select k from t where k in (count(*), nope)", "1/1: no such column: nope"},
			{"select k from t where count(*) = (select nope from u)", "1/1: no such column: nope"},
			{"select k from t where count(*) = (select k from u)", "1/1: misuse of aggregate function count()"},
			{"select k from nosuch where count(*) > 1", "1/1: no such table: nosuch"},
			{"update t set a = count(*)", "1/1: misuse of aggregate function count()"},
			{"update t set a = COUNT(*) + 1", "1/1: misuse of aggregate function COUNT()"},
			{"update t set nope = count(*)", "1/1: misuse of aggregate function count()"},
			{"update t set a = count(*), nope = 1", "1/1: misuse of aggregate function count()"},
			{"update t set a = count(*) + nope", "1/1: no such column: nope"},
			{"update t set a = nope where count(*) > 1", "1/1: no such column: nope"},
			{"update t set a = 1 where count(*) > 0", "1/1: misuse of aggregate function count()"},
			{"delete from t where count(*) > 0", "1/1: misuse of aggregate function count()"},
			{"insert into t values (1, 1) on conflict (k) do update set a = count(*)", "1/1: misuse of aggregate function count()"},
			{"insert into t values (1, 1) on conflict (k) do update set nope = count(*)", "1/1: misuse of aggregate function count()"},
			{"insert into t values (1, 1) on conflict (k) do update set a = 2 where count(*) > 0", "1/1: misuse of aggregate function count()"},
			// Aggregate SELECT: "misuse of aggregate: <Name>()", after resolving all WHERE columns.
			{"select count(*) from t where count(*) > 1", "1/1: misuse of aggregate: count()"},
			{"select count(*) from t where COUNT(*) > 1", "1/1: misuse of aggregate: COUNT()"},
			{`select count(*) from t where "Count"(*) > 1`, "1/1: misuse of aggregate: Count()"},
			{"select count(*) from t where count(*) is null", "1/1: misuse of aggregate: count()"},
			{"select count(*) from t where count(*) in (1, 2)", "1/1: misuse of aggregate: count()"},
			{"select count(*) from t where count(*) > 1 and nope = 1", "1/1: no such column: nope"},
			{"select count(*) from t where count(*) = 1 and COUNT(*) = 2", "1/1: misuse of aggregate: COUNT()"},
			{"select count(*) from t where count(*) = COUNT(*)", "1/1: misuse of aggregate: COUNT()"},
			{"select count(*) from nosuch where count(*) > 1", "1/1: no such table: nosuch"},
		}
		for _, c := range cases {
			pin(t, setup, c.src, c.want)
			// Verify *sqlerr.Error carries exact Code=1, ExtendedCode=1.
			i := newInstance(t, engine.Options{})
			for _, s := range setup {
				is.Equal(t, "", i.exec(s).err)
			}
			var err error
			if strings.HasPrefix(c.src, "select") {
				_, err = i.c.Query(t.Context(), c.src)
			} else {
				_, err = i.c.Exec(t.Context(), c.src)
			}
			se, ok := errors.AsType[*sqlerr.Error](err)
			is.True(t, ok, fmt.Sprint(c.src, ": ", err))
			is.Equal(t, 1, se.Code, c.src)
			is.Equal(t, 1, se.ExtendedCode, c.src)
		}
	})
}
