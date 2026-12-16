package engine_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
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
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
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

		// Unforced instance: ordinary queries draw a direction, while aggregate queries draw none
		// and always read forward, both outside and inside a transaction.
		var opts engine.Options
		opts.Logger = slog.New(h)
		opts.Tracer = tp.Tracer("test")
		i := newInstance(t, opts)
		for _, src := range setUp {
			is.Equal(t, "", i.exec(src).err, src)
		}

		// Confirm the unforced instance draws a direction for a non-aggregate query.
		is.Equal(t, "", i.query("select k from t").err)
		plainEv, _ := h.last(t)
		is.True(t, plainEv[engine.AttrDirection] == "forward" || plainEv[engine.AttrDirection] == "backward",
			"non-aggregate query should draw a direction, got %q", plainEv[engine.AttrDirection])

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

		// Inside a transaction on the same unforced instance, an aggregate query also draws no direction.
		is.NotError(t, i.c.BeginReadOnly(t.Context()))
		exp.Reset()
		txGot := i.query("select count(*) from t")
		is.Equal(t, "", txGot.err)
		is.True(t, txGot.access != nil && !txGot.access.Backward)
		txEv, _ := h.last(t)
		is.Equal(t, "", txEv[engine.AttrDirection], "in-tx aggregate query should draw no direction")
		txSpans := exp.GetSpans()
		is.True(t, len(txSpans) > 0)
		for _, a := range txSpans[len(txSpans)-1].Attributes {
			is.True(t, string(a.Key) != engine.AttrDirection, "in-tx span should have no direction")
		}
		is.NotError(t, i.c.Commit(t.Context()))

		// Even with backward forced on the engine, an aggregate query still reads forward, outside and inside a transaction.
		var forcedOpts engine.Options
		forcedOpts.Path(engine.Path{Backward: true})
		ib := newInstance(t, forcedOpts)
		for _, src := range setUp {
			is.Equal(t, "", ib.exec(src).err, src)
		}
		got := ib.query("select count(*) from t")
		is.Equal(t, "", got.err)
		is.True(t, got.access != nil && !got.access.Backward)
		is.NotError(t, ib.c.BeginReadOnly(t.Context()))
		got = ib.query("select count(*) from t")
		is.Equal(t, "", got.err)
		is.True(t, got.access != nil && !got.access.Backward)
		is.NotError(t, ib.c.Commit(t.Context()))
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
		is.Equal(t, "", i.exec("update t set a = 10 where k = 3").err)
		is.Equal(t, "", o.run(t, "update t set a = 10 where k = 3").err)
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

		// Row k=2 divides by zero; the error stops the count before yielding any row.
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
			"insert into t values (3, 10, 9223372036854775807)",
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
			{`update t set a = count(*) where "missing" = 1 and k = (select k from t)`, "1/1: misuse of aggregate function count()"},
			{"delete from t where count(*) > 0", "1/1: misuse of aggregate function count()"},
			{"delete from t where count(*) > 0 returning nope", "1/1: misuse of aggregate function count()"},
			{`delete from t where count(*) > 0 returning "nope"`, "1/1: misuse of aggregate function count()"},
			{"insert into t values (1, 1) on conflict (k) do update set a = count(*)", "1/1: misuse of aggregate function count()"},
			{"insert into t values (1, 1) on conflict (k) do update set nope = count(*)", "1/1: misuse of aggregate function count()"},
			{`insert into t values (1, 1) on conflict (k) do update set nope = count(*) returning "missing"`, "1/1: misuse of aggregate function count()"},
			{"insert into t values (1, 1) on conflict (k) do update set a = 2 where count(*) > 0", "1/1: misuse of aggregate function count()"},
			{`insert into t values (1, 1) on conflict (k) do update set a = 2 where count(*) > 0 returning "missing"`, "1/1: misuse of aggregate function count()"},
			// Aggregate SELECT: "misuse of aggregate: <Name>()", after resolving all WHERE columns.
			{"select count(*) from t where count(*) > 1", "1/1: misuse of aggregate: count()"},
			{"select count(*) from t where COUNT(*) > 1", "1/1: misuse of aggregate: COUNT()"},
			{`select count(*) from t where "Count"(*) > 1`, "1/1: misuse of aggregate: Count()"},
			{"select count(*) from t where count(*) is null", "1/1: misuse of aggregate: count()"},
			{"select count(*) from t where count(*) in (1, 2)", "1/1: misuse of aggregate: count()"},
			{"select count(*) from t where count(*) > 1 and nope = 1", "1/1: no such column: nope"},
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

		// Multiple aggregates in WHERE of an aggregate SELECT whose names are written the same byte
		// for byte still give SQLite's exact misuse message regardless of SQLite's plan.
		i := newInstance(t, engine.Options{})
		o := newOracle(t)
		for _, s := range setup {
			is.Equal(t, "", i.exec(s).err)
			is.Equal(t, "", o.run(t, s).err)
		}
		for _, src := range []string{
			"select count(*) from t where a = count(*) and k = count(*)",
			`select count(*) from t where a = "count"(*) and k = count(*)`,
			"select count(*) from t where a = COUNT(*) and k = COUNT(*)",
		} {
			is.Equal(t, o.run(t, src).String(), i.query(src).String(), src)
		}

		// Multiple aggregates in WHERE of an aggregate SELECT whose names differ byte for byte are
		// refused as not supported at the first differing aggregate, after SQLite's errors of names,
		// aliases/correlated names, and result-column name length limits, and before argument length
		// limits.
		for _, c := range []struct {
			src, at string
		}{
			{"select count(*) from t where a = count(*) and k = COUNT(*)", "COUNT"},
			{"select count(*) from t where k = count(*) and a = COUNT(*)", "COUNT"},
			{"select count(*) from t where count(*) = 1 and COUNT(*) = 2", "COUNT"},
			{"select count(*) from t where count(*) = COUNT(*)", "COUNT"},
			{"select count(*) from t where k in (count(*), COUNT(*))", "COUNT"},
			{"select count(*) from t where count(*) + COUNT(*) = 1", "COUNT"},
			{`select count(*) from t where "Count"(*) = 1 and count(*) = 2`, "count(*) = 2"},
		} {
			_, err := i.c.Query(t.Context(), c.src)
			want := fmt.Sprintf("s4ql: not supported: second aggregate with a different name in WHERE (at offset %v)", strings.Index(c.src, c.at))
			is.True(t, errors.Is(err, stmt.ErrNotSupported), fmt.Sprint(c.src, ": ", err))
			is.Equal(t, want, err.Error(), c.src)
		}

		// Precedence with other errors when two differently-named aggregates are in WHERE.
		for _, src := range []string{
			"select count(*) from nosuch where a = count(*) and k = COUNT(*)",
			"select count(*) from t where a = count(*) and k = COUNT(*) and nope = 1",
			"select count(*) from t where nope = 1 and a = count(*) and k = COUNT(*)",
			"select count(*) from t where a = count(*) and k = COUNT(*) and k = (select * from u)",
		} {
			is.Equal(t, o.run(t, src).String(), i.query(src).String(), src)
		}
		_, err := i.c.Query(t.Context(), "select count(*) as n from t where a = count(*) and k = COUNT(*) and n = 1")
		is.True(t, errors.Is(err, stmt.ErrNotSupported), fmt.Sprint(err))
		is.True(t, strings.Contains(err.Error(), "alias in WHERE"), fmt.Sprint(err))

		// Length limits: result-column alias length precedes the refusal (matching SQLite); bound
		// argument length comes after (matching SQLite).
		il := newInstanceLimited(t, engine.Options{}, nil, 1000)
		ol := newOracle(t)
		ol.lengthLimit(t, 1000)
		for _, s := range []string{
			"create table t (k int primary key, a int, s text) strict, without rowid",
		} {
			is.Equal(t, "", il.exec(s).err)
			is.Equal(t, "", ol.run(t, s).err)
		}
		longAlias := "select count(*) as " + strings.Repeat("a", 1001) + " from t where a = count(*) and k = COUNT(*)"
		is.Equal(t, ol.run(t, longAlias).String(), il.query(longAlias).String())
		longArgSrc := "select count(*) from t where a = count(*) and k = COUNT(*) and s = ?"
		_, err = il.c.Query(t.Context(), longArgSrc, values([]any{strings.Repeat("x", 1001)})...)
		is.True(t, errors.Is(err, stmt.ErrNotSupported), fmt.Sprint(err))
		is.True(t, strings.Contains(err.Error(), "second aggregate with a different name in WHERE"), fmt.Sprint(err))
	})

	t.Run("should judge aggregate prepare errors and refusals in the differential and simulation helpers", func(t *testing.T) {
		p := newPair(t, newInstanceLimited(t, engine.Options{}, nil, 1000), tally{})
		for _, src := range setUp {
			is.Equal(t, "", p.step(stmttest.Call{Src: src}), src)
		}
		for _, src := range []string{
			"select count(*) as " + strings.Repeat("a", 1001) + " from t where count(*) > 1",
			"select count(*) as " + strings.Repeat("a", 1001) + " from t where a = count(*) and k = COUNT(*)",
			"select count(*) as n from e where n > 0",
			"select count(*) from t where a = count(*) and k = COUNT(*)",
			"select count(*) from t where a = count(*) and k = count(*)",
			"select count(*) from t where count(*) > 0 and exists (select k from u where a = 1)",
			"select count(*) from t where count(*) > 0 and k = (select k from u where a = 1)",
		} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Query: true}), src)
		}

		// Simulation helper run.listed accepts the deliberate refusal and rejects a regression that
		// returns SQLite's prepare error instead.
		r := &run{
			t:       t,
			engines: map[string]*engine.Engine{"/0": p.i.e},
			events:  map[string]int{},
		}
		aliasSrc := "select count(*) as n from e where n > 0"
		aliasStmt, err := stmt.Check(aliasSrc)
		is.NotError(t, err)
		gotAlias := p.i.query(aliasSrc)
		is.Equal(t, "", r.listed(p.o, &attempt{src: aliasSrc, query: true, state: failed, answer: gotAlias}, aliasStmt, false))
		regressed := answer{err: "1/1: misuse of aggregate: count()", message: "sqlite: misuse of aggregate: count() (code 1)"}
		is.True(t, r.listed(p.o, &attempt{src: aliasSrc, query: true, state: failed, answer: regressed}, aliasStmt, false) != "",
			"run.listed must reject a regression that drops alias in WHERE")

		diffSrc := "select count(*) from t where a = count(*) and k = COUNT(*)"
		diffStmt, err := stmt.Check(diffSrc)
		is.NotError(t, err)
		gotDiff := p.i.query(diffSrc)
		is.Equal(t, "", r.listed(p.o, &attempt{src: diffSrc, query: true, state: failed, answer: gotDiff}, diffStmt, false))
		is.True(t, r.listed(p.o, &attempt{src: diffSrc, query: true, state: failed, answer: regressed}, diffStmt, false) != "",
			"run.listed must reject a regression that drops second aggregate refusal")

		// Simulation counting: txChangedRowsBefore excludes DDL, zero-row changes, and zero-row
		// upserts, and run.listed does not count partial or Exec aggregate queries.
		countSrc := "select count(*) from t"
		countStmt, err := stmt.Check(countSrc)
		is.NotError(t, err)
		countGot := p.i.query(countSrc)
		noChangeTx := &txRecord{stmts: []*attempt{
			{src: "create table z (k int primary key) strict, without rowid", write: true, state: succeeded},
			{src: "update t set a = 1 where k = 999", write: true, state: succeeded, unchanged: true},
			{src: "delete from t where k = 999", write: true, state: succeeded, unchanged: true},
			{src: "insert into t values (1, 1) on conflict (k) do nothing", write: true, state: succeeded, unchanged: true},
		}}
		afterNoChange := &attempt{src: countSrc, query: true, state: succeeded, answer: countGot, tx: noChangeTx}
		noChangeTx.stmts = append(noChangeTx.stmts, afterNoChange)
		is.True(t, !txChangedRowsBefore(noChangeTx, afterNoChange))
		is.Equal(t, "", r.listed(p.o, afterNoChange, countStmt, false))
		is.Equal(t, 0, r.events["count(*) selects in a write transaction after its own writes"])

		changedTx := &txRecord{stmts: []*attempt{
			{src: "insert into t values (1, 1)", write: true, state: succeeded},
		}}
		partial := &attempt{src: countSrc, query: true, partial: true, state: succeeded, answer: countGot, tx: changedTx}
		execOnly := &attempt{src: countSrc, query: false, state: succeeded, answer: answer{}, tx: changedTx}
		fullRead := &attempt{src: countSrc, query: true, state: succeeded, answer: countGot, tx: changedTx}
		changedTx.stmts = append(changedTx.stmts, partial, execOnly, fullRead)
		is.True(t, txChangedRowsBefore(changedTx, fullRead))
		is.Equal(t, "", r.listed(p.o, partial, countStmt, false))
		is.Equal(t, "", r.listed(p.o, execOnly, countStmt, false))
		is.Equal(t, 0, r.events["count(*) selects in a write transaction after its own writes"])
		is.Equal(t, "", r.listed(p.o, fullRead, countStmt, false))
		is.Equal(t, 1, r.events["count(*) selects in a write transaction after its own writes"])
	})
}

// reachAggregate counts in the tally what the call c of the statement s, whose answer of the engine
// is got, reaches of count(*) selects, aggregate misuse, and refused aggregate texts.
func (p *pair) reachAggregate(c stmttest.Call, s stmt.Statement, got answer) {
	if p.y == nil {
		return
	}
	p.t.Helper()
	if s == nil {
		if got.err == "not supported" && stmttest.IsAggregateRefused(c.Src) {
			p.count("text with aggregate that s4ql does not support")
		}
		return
	}
	sel, isSelect := s.(*stmt.Select)
	if !isSelect || !sel.HasAggregate() {
		if stmttest.HasAggregateIn(s) && strings.Contains(got.err, "misuse of aggregate function") {
			p.count("aggregate misuse in non-aggregate statement: misuse of aggregate function")
		}
		return
	}
	switch {
	case got.err == "":
		if c.Query {
			if len(got.rows) == 1 {
				first, _, _ := strings.Cut(got.rows[0], ",")
				n, err := strconv.ParseInt(first, 10, 64)
				if err == nil {
					table, _ := p.o.columns(p.t, sel.Table.Value)
					totalAns := p.o.unlimited(p.t, "select count(*) from "+stmttest.Quote(table))
					if totalAns.err == "" && len(totalAns.rows) == 1 {
						if total, err := strconv.ParseInt(totalAns.rows[0], 10, 64); err == nil {
							p.count("count(*): ok, " + stmttest.AggregateCountBucket(n, total, sel.Where != nil))
						}
					}
				}
				if p.inTx {
					switch {
					case p.readOnly:
						p.count("count(*): ok in a read-only transaction")
					case p.wrote:
						p.count("count(*): ok in a write transaction after its own writes")
					default:
						p.count("count(*): ok in a write transaction before writes")
					}
				}
			}
			if got.access != nil {
				p.count("count(*): by " + stmttest.AggregateAccessKind(accessOf(*got.access)))
			}
		} else {
			p.count("count(*): ok through Exec")
		}
		if len(sel.Results) > 1 {
			p.count("count(*): ok with multiple count(*) columns")
		}
		if slices.ContainsFunc(sel.Results, func(r stmt.ResultColumn) bool { return r.Alias.Raw != "" }) {
			p.count("count(*): ok with alias")
		}
		if slices.ContainsFunc(sel.Results, func(r stmt.ResultColumn) bool { return r.Alias.Raw == "" }) {
			p.count("count(*): ok without alias")
		}
		if hasExists(sel) {
			p.count("count(*): ok with EXISTS in WHERE")
		}
		if slices.ContainsFunc(sel.Where, func(w stmt.Condition) bool { return w.Value.Subquery > 0 && w.Operator != stmt.OpExists }) {
			p.count("count(*): ok with scalar subquery in WHERE")
		}
	case got.eval != nil:
		p.count("count(*): evaluation error")
		p.count("count(*): evaluation error: " + strings.TrimPrefix(got.eval.Kind.Error(), "s4ql: "))
	case got.err == tooBig:
		p.count("count(*): string or blob too big")
	case got.err == "not supported":
		switch {
		case strings.Contains(got.message, ": second aggregate with a different name in WHERE"):
			p.count("count(*): refused for second aggregate with a different name in WHERE")
		case strings.Contains(got.message, ": alias in WHERE "):
			p.count("count(*): refused for alias in WHERE")
		}
	case strings.Contains(got.err, "misuse of aggregate:"):
		p.count("count(*): SQLite misuse of aggregate in WHERE")
	}
}
