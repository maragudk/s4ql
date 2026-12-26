package engine_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"maragu.dev/is"

	"maragu.dev/s4ql/internal/ctxtest"
	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/sqlerr"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
	"maragu.dev/s4ql/internal/sqlite"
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
		cols[0] = "count(*)"
		for idx := 1; idx < len(cols); idx++ {
			cols[idx] = "1"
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
			{"select min(a), k from t", "column beside an aggregate"},
			{"select min(a) + k from t", "column beside an aggregate"},
			{"select k + min(a) from t", "column beside an aggregate"},
			{"select count(*), * from t", "* beside an aggregate"},
			{"select *, count(*) from t", "* beside an aggregate"},
			{"select count() from t", "count without *"},
			{"select count(a, k) from t", "wrong number of arguments"},
			{"select min(distinct a) from t", "DISTINCT in a call; leave out DISTINCT"},
			{"select max(all a) from t", "ALL in a call; leave out ALL"},
			{"select min(a order by k) from t", "ORDER BY clause"},
			{"select count(*) filter (where a > 0) from t", "FILTER clause"},
			{"select min(a) filter (where a > 0) from t", "FILTER clause"},
			{"select max(a) over () from t", "aggregate over a window"},
			{"select total(a) from t", "aggregate other than count, min, max, sum, or avg"},
			{"select group_concat(s) from t", "aggregate other than count, min, max, sum, or avg"},
			{"select string_agg(s, ',') from t", "aggregate other than count, min, max, sum, or avg"},
			{"select min(randomblob(4)), min(randomblob(4)) from t", "duplicate aggregate with randomblob"},
			{"select k from t where exists (select count(*) from u)", "aggregate in a subquery"},
			{"select k from t where exists (select min(a) from u)", "aggregate in a subquery"},
			{"select count(*)", "aggregate without FROM"},
			{"select min(1)", "aggregate without FROM"},
			{"select count(*) from t order by k", "ORDER BY with an aggregate"},
			{"select min(a) from t order by k", "ORDER BY with an aggregate"},
			{"select count(*) from t limit 1", "LIMIT with an aggregate"},
			{"select max(a) from t limit 1", "LIMIT with an aggregate"},
			{"insert into e values (1, count(*))", "aggregate in VALUES; select it from its table in a statement of its own, in the same transaction, and pass the value as a ?"},
			{"create table w (k int primary key, v int default (count(*))) strict, without rowid", "aggregate in a DEFAULT"},
			{"create table w (k int primary key, v int default (min(1))) strict, without rowid", "aggregate in a DEFAULT"},
			{"select count(*) as n from e where n > 0", "alias in WHERE"},
			{"select min(a) as m from e where m > 0", "alias in WHERE"},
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

		// Any second outermost aggregate in WHERE of an aggregate SELECT, whatever its name, is
		// refused in the statement pass as `second aggregate in WHERE` at the second aggregate.
		i := newInstance(t, engine.Options{})
		for _, s := range setup {
			is.Equal(t, "", i.exec(s).err)
		}
		for _, c := range []struct {
			src, at string
		}{
			{"select count(*) from t where a = count(*) and k = count(*)", "k = count"},
			{`select count(*) from t where a = "count"(*) and k = count(*)`, "k = count"},
			{"select count(*) from t where a = COUNT(*) and k = COUNT(*)", "k = COUNT"},
			{"select count(*) from t where a = count(*) and k = COUNT(*)", "COUNT"},
			{"select count(*) from t where k = count(*) and a = COUNT(*)", "COUNT"},
			{"select count(*) from t where count(*) = 1 and COUNT(*) = 2", "COUNT"},
			{"select count(*) from t where count(*) = COUNT(*)", "COUNT"},
			{"select count(*) from t where k in (count(*), COUNT(*))", "COUNT"},
			{"select count(*) from t where count(*) + COUNT(*) = 1", "COUNT"},
			{`select count(*) from t where "Count"(*) = 1 and count(*) = 2`, "count(*) = 2"},
		} {
			_, err := i.c.Query(t.Context(), c.src)
			off := strings.Index(c.src, c.at)
			if strings.HasPrefix(c.at, "k = ") {
				off += len("k = ")
			}
			want := fmt.Sprintf("s4ql: not supported: second aggregate in WHERE (at offset %v)", off)
			is.True(t, errors.Is(err, stmt.ErrNotSupported), fmt.Sprint(c.src, ": ", err))
			is.Equal(t, want, err.Error(), c.src)
		}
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

// rawRows runs src with args on o under SQLite's unlimited length limit and returns each row's raw
// Go values (int64, float64, string, []byte, or nil), failing the test on any SQLite error.
func (o *oracle) rawRows(t testing.TB, src string, args ...any) [][]any {
	t.Helper()
	if o.limit > 0 {
		is.NotError(t, o.c.SetLengthLimit(math.MaxInt32))
		defer func() { is.NotError(t, o.c.SetLengthLimit(o.limit)) }()
	}
	s, _, err := o.c.PrepareFirst(src)
	is.NotError(t, err, src)
	if s == nil {
		return nil
	}
	defer func() { _ = s.Finalize() }()
	for j, a := range args {
		var berr error
		switch a := a.(type) {
		case int64:
			berr = s.BindInt64(j+1, a)
		case float64:
			berr = s.BindDouble(j+1, a)
		case string:
			berr = s.BindText(j+1, a)
		case []byte:
			berr = s.BindBlob(j+1, a)
		case nil:
			berr = s.BindNull(j + 1)
		default:
			t.Fatalf("%q: an argument of type %T for SQLite", src, a)
		}
		is.NotError(t, berr, src)
	}
	var rows [][]any
	for {
		ok, err := s.Step()
		is.NotError(t, err, src)
		if !ok {
			return rows
		}
		vals := make([]any, s.ColumnCount())
		for i := range vals {
			switch s.ColumnType(i) {
			case sqlite.TypeInteger:
				vals[i] = s.ColumnInt64(i)
			case sqlite.TypeFloat:
				vals[i] = s.ColumnDouble(i)
			case sqlite.TypeText:
				vals[i] = s.ColumnText(i)
			case sqlite.TypeBlob:
				vals[i] = slices.Clone(s.ColumnBlob(i))
			case sqlite.TypeNull:
				vals[i] = nil
			}
		}
		rows = append(rows, vals)
	}
}

// reachAggregateSubqueryWrite counts coverage kinds for a compared UPDATE or DELETE with an
// aggregate scalar subquery, after its changes and any RETURNING rows have been compared with
// SQLite.
func (p *pair) reachAggregateSubqueryWrite(s stmt.Statement, empty, usedIndex bool) {
	if p.y == nil || !hasAggregateSubquery(s) {
		return
	}
	switch s.(type) {
	case *stmt.Update:
		p.count("aggregates: subquery in UPDATE")
	case *stmt.Delete:
		p.count("aggregates: subquery in DELETE")
	default:
		return
	}
	if !empty {
		stmttest.GroupScalarKinds(s, false, p.inTx && !p.readOnly && p.wrote, p.count)
	}
	for _, k := range stmttest.NumericSubqueryKinds(s, p.inTx && !p.readOnly && p.wrote) {
		p.count(k)
	}
	if empty {
		p.count("aggregates: subquery with empty inner result")
	}
	if usedIndex {
		p.count("aggregates: subquery with index used by outer access")
	}
	if p.inTx && !p.readOnly && p.wrote {
		p.count("aggregates: subquery in a write transaction after its own writes")
	}
}

// reachAggregate counts in the tally what the call c of the statement s, whose answer of the engine
// is got, reaches of count(*) selects, aggregate misuse, and refused aggregate texts.
func (p *pair) reachAggregate(c stmttest.Call, s stmt.Statement, got answer) {
	if p.y == nil {
		return
	}
	p.t.Helper()
	if s == nil {
		if got.err == "not supported" {
			stmttest.GroupRefusal(c.Src, p.count)
			if strings.Contains(got.message, ": second aggregate in WHERE") {
				p.count("count(*): refused for second aggregate in WHERE")
			} else if stmttest.IsAggregateRefused(c.Src) {
				p.count("text with aggregate that s4ql does not support")
			}
		}
		return
	}
	if got.err == "not supported" {
		if strings.Contains(got.message, ": competing subquery errors in WHERE") {
			p.count("aggregates: refused for competing subquery errors in WHERE")
		}
	}
	if strings.Contains(got.err, "misuse of aliased aggregate") {
		p.count("aggregates: SQLite misuse of aliased aggregate")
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
			if len(got.rows) == 1 && p.inTx {
				switch {
				case p.readOnly:
					p.count("count(*): ok in a read-only transaction")
				case p.wrote:
					p.count("count(*): ok in a write transaction after its own writes")
				default:
					p.count("count(*): ok in a write transaction before writes")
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
		if strings.Contains(got.message, ": alias in WHERE ") {
			p.count("count(*): refused for alias in WHERE")
		}
	case strings.Contains(got.err, "misuse of aggregate:"):
		p.count("count(*): SQLite misuse of aggregate in WHERE")
	case strings.Contains(got.err, "misuse of aggregate function"):
		p.count("aggregates: SQLite nested aggregate misuse")
	}
}

func TestEngine_countMinMax(t *testing.T) {
	setUp := []string{
		"create table e (k int primary key, i int, ig integer, r real, s text, b blob) strict, without rowid",
		"create table nulls (k int primary key, i int, ig integer, r real, s text, b blob) strict, without rowid",
		"insert into nulls values (1, null, null, null, null, null)",
		"insert into nulls values (2, null, null, null, null, null)",
		"create table t (k int primary key, i int, ig integer, r real, s text, b blob, n int not null) strict, without rowid",
		"create index t_i on t (i)",
		"create index t_s on t (s)",
		"create index t_ni on t (n, i)",
		"insert into t values (1, 10, 9007199254740993, 1.5, 'b', x'0100', 1)",
		"insert into t values (2, -5, 9007199254740992, -0.0, 'B', x'01', 1)",
		"insert into t values (3, null, null, null, null, null, 2)",
		"insert into t values (4, 9223372036854775807, 9007199254740994, 1e-308, '', x'', 2)",
		"insert into t values (5, -9223372036854775808, -9007199254740993, 1e308, 'ba', x'ff', 3)",
		"insert into t values (6, 10, 0, -1e308, 'é', x'010000', 3)",
		"create table no_nulls (k int primary key, i int not null, s text not null, b blob not null) strict, without rowid",
		"insert into no_nulls values (1, 5, 'ab', x'02')",
		"insert into no_nulls values (2, 2, 'a', x'01ff')",
		"insert into no_nulls values (3, 9, 'abc', x'0200')",
		"create table u (k int primary key, a int) strict, without rowid",
		"insert into u values (1, 10)",
	}

	t.Run("should match SQLite across every class, NULL patterns, empty tables, byte order, extreme integers, and expressions", func(t *testing.T) {
		d := newDuo(t, 0, setUp...)
		for _, c := range []struct {
			src  string
			args []any
		}{
			// Empty table: count is 0, min/max are NULL for every class.
			{"select count(*), count(i), count(ig), count(r), count(s), count(b) from e", nil},
			{"select min(i), max(i), min(ig), max(ig), min(r), max(r), min(s), max(s), min(b), max(b) from e", nil},
			{"select count(1), count(null), min(1), max('z'), min(null), max(null) from e", nil},
			{"select count(?), min(?), max(?) from e", []any{int64(7), "hi", []byte{1, 2}}},
			{"select count(?), min(?), max(?) from e", []any{nil, nil, nil}},
			// All-NULL rows: count(*) is 2, count(col) is 0, min/max are NULL.
			{"select count(*), count(i), count(ig), count(r), count(s), count(b) from nulls", nil},
			{"select min(i), max(i), min(ig), max(ig), min(r), max(r), min(s), max(s), min(b), max(b) from nulls", nil},
			{"select count(1), count(null), min(42), max('a') from nulls", nil},
			// No-NULL rows: every class, byte ordering (prefixes, empty, high bytes).
			{"select count(*), count(i), min(i), max(i), min(s), max(s), min(b), max(b) from no_nulls", nil},
			// Mixed NULL and non-NULL rows, MinInt64/MaxInt64, integers beyond 2^53, extreme reals,
			// ASCII case ('B' < 'b'), empty vs prefix vs multi-byte UTF-8, empty vs prefix vs 0xff blobs.
			{"select count(*), count(i), min(i), max(i) from t", nil},
			{"select count(ig), min(ig), max(ig) from t", nil},
			{"select count(r), min(r), max(r) from t", nil},
			{"select count(s), min(s), max(s) from t", nil},
			{"select count(b), min(b), max(b) from t", nil},
			// Integers beyond 2^53 (2^53, 2^53+1, 2^53+2) are distinguished exactly by min/max.
			{"select min(ig), max(ig) from t where k in (1, 2, 4)", nil},
			// Constants, NULL, parameters, and expressions as arguments.
			{"select count(1), count(null), min('x'), max(x'ab'), min(null), max(null) from t", nil},
			{"select count(?), min(?), max(?) from t", []any{int64(5), 2.5, "abc"}},
			{"select count(?), min(?), max(?) from t", []any{nil, nil, nil}},
			{"select count(i + 1), min(i * 2), max(i - 1) from t where k in (1, 2, 3, 6)", nil},
			{"select count(lower(s)), min(lower(s)), max(lower(s)) from t", nil},
			{"select count(hex(b)), min(hex(b)), max(hex(b)) from t", nil},
			{"select count(s || '!'), min(s || '!'), max(s || '!') from t", nil},
			{"select count(r * 2.0), min(r) + 1.0, max(r) - 1.0 from t where k in (1, 2, 3)", nil},
			// Duplicate deterministic aggregates share one slot and match SQLite.
			{"select min(i), MIN(I), min(i) as a, count(*), count(*) + 1 from t", nil},
			// Aggregates inside expressions of the select list.
			{"select count(*) + 1, count(i) * 2, -count(s) from t", nil},
			{"select max(i) - min(i) from no_nulls", nil},
			{"select max(i) - min(i) from e", nil},
			{"select max(i) - min(i) from nulls", nil},
			{"select lower(min(s)), lower(max(s)), min(s) || ':' || max(s) from t", nil},
			{"select max(s || s) || '!', lower(min('AB')), hex(max('cd')), hex(min(x'01ff')) from t", nil},
			{"select max(s || s) || '!', lower(min('AB')), hex(max('cd')), hex(min(x'01ff')) from e", nil},
			{"select lower(min(s)), hex(max(b)) from e", nil},
			{"select hex(min(b)), hex(max(b)) from t", nil},
			{"select min(i) = max(i), min(i) < max(i), min(i) != max(i) from t", nil},
			{"select min(i) = max(i), min(i) is null, min(i) is not null from e", nil},
			{"select min(i) is null, max(s) is not null from nulls", nil},
			{"select count(*) in (0, 6), count(i) not in (0, 1), 6 in (count(*)) from t", nil},
			{"select min(i) + ?, max(r) * ?, min(s) || ? from t where k in (1, 2)", []any{int64(10), 2.0, "!"}},
			{"select min(?) + 1, min(?) is null from e", []any{int64(5), int64(5)}},
			{"select min(?) + 1, min(?) is null from t", []any{int64(5), nil}},
			{"select min(null) = 1, min(null) is null, min(null) in (1, 2) from t", nil},
			// Values without a column beside aggregates (empty and non-empty).
			{"select count(*), 'x', ?, 1 + 2, lower(?), hex(x'0a'), exists (select k from u), exists (select k from e) from t", []any{int64(9), "HI"}},
			{"select 'x', count(*), min(i), ?, 1 + 2, exists (select k from u), exists (select k from e) from e", []any{"val"}},
			{"select count(*), 1 = 1, 1 is null, 2 in (1, 2) from t", nil},
			// Column names and aliases.
			{`select count(i), MIN( /* c */ i ), "max"(s) as hi, max(i) - min(i) from no_nulls`, nil},
			// WHERE combinations: no passing rows, single passing row, index scans, subqueries.
			{"select count(*), count(i), min(i), max(i) from t where k = 999", nil},
			{"select count(*), count(i), min(i), max(i) from t where k = 3", nil},
			{"select count(*), count(i), min(i), max(i) from t where i = 10", nil},
			{"select count(*), count(i), min(s), max(s) from t where n = 1", nil},
			{"select count(*), min(s), max(b) from t where k >= 2 and k <= 5", nil},
			{"select count(*), min(i), max(i) from t where i = (select a from u where k = 1)", nil},
			{"select count(*), min(i) from t where exists (select k from u where a = 10)", nil},
		} {
			got := d.run(c.src, c.args...)
			is.Equal(t, "", got.got.err, fmt.Sprint(c.src, ": ", got.got.message))
		}
	})

	t.Run("should preserve exact zero bits on columns and constants against SQLite", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		o := newOracle(t)
		for _, src := range []string{
			"create table z (k int primary key, r real default (-0.0), d real default (0.0 * -1), v int, w int) strict, without rowid",
			"create index z_rv on z (r, v)",
			"insert into z values (1, 0.0, 0.0, 1, 2)",
			"insert into z values (2, -0.0, -0.0, -1, 1)",
			"insert into z values (3, 5.0, 5.0, 2, 3)",
			"insert into z (k, v, w) values (4, 0, 0)",
		} {
			is.Equal(t, "", i.exec(src).err, src)
			is.Equal(t, "", o.run(t, src).err, src)
		}
		// Insert -0.0 via parameter too.
		negZero := math.Copysign(0, -1)
		is.Equal(t, "", i.execValues("insert into z values (5, ?, ?, 1, 1)", values([]any{negZero, negZero})).err)
		is.Equal(t, "", o.run(t, "insert into z values (5, ?, ?, 1, 1)", negZero, negZero).err)

		for _, c := range []struct {
			src  string
			args []any
		}{
			{"select count(r * v) from z", nil},
			{"select min(r + 0.0), min(-r) from z", nil},
			{"select k from z where r = (select max(r * v) from z)", nil},
			{"select min(v * w), max(v * w) from z", nil},
			{"select min(r * ?) from z", []any{nil}},
			{"select min(r), max(r), min(d), max(d) from z where k in (1, 4)", nil},
			{"select min(r), max(r), min(d), max(d) from z where k in (2, 5)", nil},
		} {
			is.Equal(t, o.run(t, c.src, c.args...).String(), i.queryValues(c.src, values(c.args)).String(), c.src)
		}

		// Bare REAL columns and constant real expressions keep exact zero bit patterns matching SQLite.
		checkBits := func(src string, args []any, wantBits []uint64) {
			t.Helper()
			rows, err := i.c.Query(t.Context(), src, values(args)...)
			is.NotError(t, err, src)
			var gotRows [][]*s4qlpb.Value
			for row, err := range rows.All() {
				is.NotError(t, err, src)
				gotRows = append(gotRows, row)
			}
			is.Equal(t, 1, len(gotRows), src)
			is.Equal(t, len(wantBits), len(gotRows[0]), src)

			st, err := o.c.Prepare(src)
			is.NotError(t, err, src)
			defer func() { _ = st.Finalize() }()
			for idx, arg := range args {
				is.NotError(t, st.BindDouble(idx+1, arg.(float64)), src)
			}
			ok, err := st.Step()
			is.NotError(t, err, src)
			is.True(t, ok, src)
			for col, want := range wantBits {
				is.Equal(t, s4qlpb.Value_Real_case, gotRows[0][col].WhichKind(), src)
				is.Equal(t, want, math.Float64bits(gotRows[0][col].GetReal()), src)
				is.Equal(t, sqlite.TypeFloat, st.ColumnType(col), src)
				is.Equal(t, want, math.Float64bits(st.ColumnDouble(col)), src)
			}
			more, err := st.Step()
			is.NotError(t, err, src)
			is.True(t, !more, src)
		}
		posBits := math.Float64bits(0.0)
		negBits := math.Float64bits(negZero)
		checkBits("select min(r), max(r), min(d), max(d) from z", nil, []uint64{posBits, math.Float64bits(5.0), posBits, math.Float64bits(5.0)})
		checkBits("select min(r), max(r) from z where k in (1, 2, 4, 5)", nil, []uint64{posBits, posBits})
		checkBits("select min(-0.0), max(-0.0) from z", nil, []uint64{negBits, negBits})
		checkBits("select min(0.0 * -1), max(0.0 * -1) from z", nil, []uint64{negBits, negBits})
		checkBits("select min(0.0), max(0.0) from z", nil, []uint64{posBits, posBits})
		checkBits("select min(?), max(?) from z", []any{negZero, negZero}, []uint64{negBits, negBits})
		checkBits("select min(0.0), min(-0.0) from z", nil, []uint64{posBits, negBits})
	})

	t.Run("should support strftime and randomblob inside and beside aggregates with pinned draw counts, order, and winners", func(t *testing.T) {
		d := newDuo(t, 0,
			"create table t (k int primary key, s text) strict, without rowid",
			"create table e (k int primary key, s text) strict, without rowid",
			"insert into t values (1, 'a')",
			"insert into t values (2, 'b')",
		)
		// Fixed clock for strftime.
		got := d.run("select min(strftime('%Y-%m-%dT%H:%M:%fZ')), strftime('%Y') from t")
		is.Equal(t, "", got.got.err, got.got.message)

		// Enable the same counting randomblob source on both s4ql and SQLite so every draw differs
		// and its 1-based draw number is visible in the blob bytes.
		d.i.random.count()
		is.NotError(t, d.o.c.AddCountingRandomblob())
		checkDraws := func(src string, wantDraws, wantBytes int, wantRow string) {
			t.Helper()
			gDrawsBefore, gBytesBefore := d.i.random.drawn()
			oDrawsBefore, oBytesBefore := d.o.c.TestRandomDrawn()
			got := d.i.query(src)
			want := d.o.run(t, src)
			is.Equal(t, "", got.err, fmt.Sprint(src, ": ", got.message))
			is.Equal(t, "", want.err, fmt.Sprint(src, ": ", want.message))
			is.Equal(t, want.String(), got.String(), src)
			is.EqualSlice(t, []string{wantRow}, got.rows, src)
			gDrawsAfter, gBytesAfter := d.i.random.drawn()
			oDrawsAfter, oBytesAfter := d.o.c.TestRandomDrawn()
			is.Equal(t, wantDraws, gDrawsAfter-gDrawsBefore, src)
			is.Equal(t, wantBytes, gBytesAfter-gBytesBefore, src)
			is.Equal(t, wantDraws, oDrawsAfter-oDrawsBefore, src)
			is.Equal(t, wantBytes, oBytesAfter-oBytesBefore, src)
		}
		// 2 rows: row 1 draws #1 (min), #2 (max); row 2 draws #3 (min), #4 (max); outer draws #5.
		checkDraws("select min(randomblob(4)), max(randomblob(4)), randomblob(4) from t",
			5, 20, "x'01000000',x'04000000',x'05000000'")
		// Reversed text order: row 1 draws #6 (max), #7 (min); row 2 draws #8 (max), #9 (min); outer draws #10.
		checkDraws("select max(randomblob(4)), min(randomblob(4)), randomblob(4) from t",
			5, 20, "x'08000000',x'07000000',x'0a000000'")
		// Empty table: 0 aggregate draws, 1 outer draw (#11).
		checkDraws("select min(randomblob(4)), max(randomblob(4)), randomblob(4) from e",
			1, 4, "null,null,x'0b000000'")
		// Outer randomblob(count(*)): 0 aggregate draws, 1 outer draw of 2 bytes (#12).
		checkDraws("select count(*), hex(randomblob(count(*))) from t",
			1, 2, `2,"0C00"`)
		// count(randomblob(4)) and min(randomblob(4)): row 1 draws #13 (count), #14 (min); row 2 draws #15, #16.
		checkDraws("select count(randomblob(4)), min(randomblob(4)) from t",
			4, 16, "2,x'0e000000'")
	})

	t.Run("should work across every kind of access, read forward without drawing, and report telemetry", func(t *testing.T) {
		h := &events{}
		var opts engine.Options
		opts.Logger = slog.New(h)
		i := newInstance(t, opts)
		for _, src := range setUp {
			is.Equal(t, "", i.exec(src).err, src)
		}
		for _, c := range []struct {
			src, wantAccess, wantIndex string
			wantRead                   string
		}{
			{"select count(i), min(i), max(i) from t", "full_scan", "", "6"},
			{"select count(i), min(i), max(i) from e", "full_scan", "", "0"},
			{"select count(i), min(i), max(i) from t where k = 1", "primary_key", "", "1"},
			{"select count(i), min(i), max(i) from t where k >= 1 and k <= 3", "primary_key", "", "3"},
			{"select count(i), min(s), max(s) from t where i = 10", "index", "t_i", "2"},
			{"select count(i), min(s), max(s) from t where n = 1 and i >= -10", "index", "t_ni", "2"},
			{"select count(i), min(i), max(i) from t where k is null", "none", "", "0"},
		} {
			got := i.query(c.src)
			is.Equal(t, "", got.err, c.src)
			is.True(t, got.access != nil && !got.access.Backward, c.src)
			ev, _ := h.last(t)
			is.Equal(t, c.wantAccess, ev[engine.AttrAccess], c.src)
			is.Equal(t, c.wantIndex, ev[engine.AttrIndex], c.src)
			is.Equal(t, c.wantRead, ev[engine.AttrRowsRead], c.src)
			is.Equal(t, "1", ev[engine.AttrRows], c.src)
			is.Equal(t, "", ev[engine.AttrDirection], c.src)
		}
	})

	t.Run("should give SQLite's answers in transactions after own writes, rollback, restart, and replay", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		o := newOracle(t)
		for _, src := range setUp {
			is.Equal(t, "", i.exec(src).err, src)
			is.Equal(t, "", o.run(t, src).err, src)
		}
		q := "select count(*), count(i), min(i), max(i), min(s), max(s), min(b), max(b) from t"

		is.NotError(t, i.c.Begin(t.Context()))
		is.Equal(t, "", o.run(t, "begin").err)
		for _, s := range []string{
			"insert into t values (7, -100, 1, 0.5, '!', x'00', 4)",
			"update t set s = 'zzz', b = x'ffff' where k = 1",
			"delete from t where k = 5",
		} {
			is.Equal(t, "", i.exec(s).err, s)
			is.Equal(t, "", o.run(t, s).err, s)
			is.Equal(t, o.run(t, q).String(), i.query(q).String(), s)
		}
		is.NotError(t, i.c.Rollback(t.Context()))
		is.Equal(t, "", o.run(t, "rollback").err)
		is.Equal(t, o.run(t, q).String(), i.query(q).String())

		// Read-only transaction snapshot isolation across a committed write.
		ro := i.e.Conn()
		t.Cleanup(func() { _ = ro.Close(context.Background()) })
		is.NotError(t, ro.BeginReadOnly(t.Context()))
		is.Equal(t, "", i.exec("insert into no_nulls values (4, 1, '0', x'00')").err)
		roRows, err := ro.Query(t.Context(), "select min(i), max(i), min(s), min(b) from no_nulls")
		is.NotError(t, err)
		for row, err := range roRows.All() {
			is.NotError(t, err)
			is.Equal(t, int64(2), row[0].GetInteger())
			is.Equal(t, int64(9), row[1].GetInteger())
			is.Equal(t, "a", row[2].GetText())
			is.Equal(t, "01ff", fmt.Sprintf("%x", row[3].GetBlob()))
		}
		is.NotError(t, ro.Commit(t.Context()))

		want := i.query(q).String()
		i.restart(false, engine.Options{})
		is.Equal(t, want, i.query(q).String())
		i.restart(true, engine.Options{})
		is.Equal(t, want, i.query(q).String())
	})

	t.Run("should leave no state behind across repeated runs of a query on one connection", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		o := newOracle(t)
		for _, src := range []string{
			"create table p (k int primary key, a int, s text) strict, without rowid",
			"insert into p values (1, 10, 'b')",
			"insert into p values (2, 20, 'a')",
			"insert into p values (3, null, 'c')",
		} {
			is.Equal(t, "", i.exec(src).err, src)
			is.Equal(t, "", o.run(t, src).err, src)
		}
		src := "select count(*), count(a), min(a), max(a), min(s), max(s), count(a) + ? from p where k >= ?"
		runQuery := func(add, minK int64) {
			t.Helper()
			got := i.queryValues(src, values([]any{add, minK}))
			want := o.run(t, src, add, minK)
			is.Equal(t, "", want.err)
			is.Equal(t, want.String(), got.String())
		}
		// Non-empty -> empty (where filter matches nothing) -> narrower subset -> full after delete.
		runQuery(1, 1)
		runQuery(10, 99)
		runQuery(2, 2)
		runQuery(3, 3)
		is.Equal(t, "", i.exec("delete from p").err)
		is.Equal(t, "", o.run(t, "delete from p").err)
		runQuery(5, 1)
		is.Equal(t, "", i.exec("insert into p values (10, 15, 'm')").err)
		is.Equal(t, "", o.run(t, "insert into p values (10, 15, 'm')").err)
		runQuery(0, 1)
	})

	t.Run("should report argument errors in row and text order before the one row, and outer errors after every row", func(t *testing.T) {
		i := newInstanceLimited(t, engine.Options{}, nil, 1000)
		for _, src := range []string{
			"create table e (k int primary key, a int, b int) strict, without rowid",
			"create table t (k int primary key, a int, b int) strict, without rowid",
			"insert into t values (1, 10, 1)",
			"insert into t values (2, 0, 9223372036854775807)",
		} {
			is.Equal(t, "", i.exec(src).err, src)
		}

		// Empty table: argument error never runs, outer expression error DOES run for the 1 row.
		is.Equal(t, "[0,null]", fmt.Sprint(i.query("select count(10 / a), min(randomblob(1001)) from e").rows))
		rows, err := i.c.Query(t.Context(), "select count(*), randomblob(1001) from e")
		is.NotError(t, err)
		var yielded int
		var gotErr error
		for _, err := range rows.All() {
			if err != nil {
				gotErr = err
				break
			}
			yielded++
		}
		is.Equal(t, 0, yielded)
		is.True(t, gotErr != nil && strings.Contains(gotErr.Error(), "string or blob too big"), fmt.Sprint(gotErr))

		// Empty table: min(a) / ? with ? = 0 yields NULL; count(*) / ? with ? = 0 fails with division by zero.
		is.Equal(t, "[null]", fmt.Sprint(i.query("select min(a) / ? from e", int64(0)).rows))
		rows, err = i.c.Query(t.Context(), "select count(*) / ? from e", values([]any{int64(0)})...)
		is.NotError(t, err)
		yielded, gotErr = 0, nil
		for _, err := range rows.All() {
			if err != nil {
				gotErr = err
				break
			}
			yielded++
		}
		is.Equal(t, 0, yielded)
		is.True(t, errors.Is(gotErr, expr.ErrDivisionByZero), fmt.Sprint(gotErr))

		// Non-empty table: argument error in text order on row k=2 (div-by-zero before overflow).
		rows, err = i.c.Query(t.Context(), "select min(10 / a), max(b + 1) from t")
		is.NotError(t, err)
		yielded, gotErr = 0, nil
		for _, err := range rows.All() {
			if err != nil {
				gotErr = err
				break
			}
			yielded++
		}
		is.Equal(t, 0, yielded)
		is.True(t, errors.Is(gotErr, expr.ErrDivisionByZero), fmt.Sprint(gotErr))

		// Reversed text order: overflow comes before div-by-zero on row k=2.
		rows, err = i.c.Query(t.Context(), "select max(b + 1), min(10 / a) from t")
		is.NotError(t, err)
		yielded, gotErr = 0, nil
		for _, err := range rows.All() {
			if err != nil {
				gotErr = err
				break
			}
			yielded++
		}
		is.Equal(t, 0, yielded)
		is.True(t, errors.Is(gotErr, expr.ErrOverflow), fmt.Sprint(gotErr))

		// Outer expression error after reading all rows: max(b) + 1 overflows after both rows read.
		rows, err = i.c.Query(t.Context(), "select max(b) + 1 from t where k >= 1")
		is.NotError(t, err)
		yielded, gotErr = 0, nil
		for _, err := range rows.All() {
			if err != nil {
				gotErr = err
				break
			}
			yielded++
		}
		is.Equal(t, 0, yielded)
		is.True(t, errors.Is(gotErr, expr.ErrOverflow), fmt.Sprint(gotErr))
	})

	t.Run("should refuse type mismatches on aggregate results and arguments", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		for _, src := range setUp {
			is.Equal(t, "", i.exec(src).err, src)
		}
		for _, c := range []struct {
			src  string
			args []any
			want string
		}{
			{"select min(s) + 1 from t", nil, "aggregate of type text in arithmetic"},
			{"select max(b) + 1 from t", nil, "aggregate of type blob in arithmetic"},
			{"select min(i) || 'x' from t", nil, "aggregate of type integer in a concatenation"},
			{"select lower(min(b)) from t", nil, "aggregate of type blob in a call of lower"},
			{"select hex(min(i)) from t", nil, "aggregate of type integer in a call of hex"},
			{"select randomblob(min(r)) from t", nil, "aggregate of type real as the length of randomblob"},
			{"select min(i) = max(r) from t", nil, "an integer compared with a real"},
			{"select min(i) = max(s) from t", nil, "an integer compared with text"},
			{"select min(i + ?) = 'x' from t", []any{nil}, "arithmetic of NULL compared with text"},
			{"select min(s || ?) = 1 from t", []any{nil}, "text compared with an integer"},
			{"select min(?) + 1 from t", []any{"abc"}, "aggregate of type text in arithmetic"},
			{"select min(?) = 'x' from e", []any{int64(5)}, "an integer compared with text"},
			{"select count(s + 1) from t", nil, "column of type TEXT in arithmetic"},
			{"select min(s) + 1, count(s + 1) from t", nil, "aggregate of type text in arithmetic"},
			{"select count(s + 1), min(s) + 1 from t", nil, "column of type TEXT in arithmetic"},
		} {
			_, err := i.c.Query(t.Context(), c.src, values(c.args)...)
			is.True(t, errors.Is(err, stmt.ErrNotSupported), fmt.Sprint(c.src, ": ", err))
			is.True(t, strings.Contains(err.Error(), c.want), fmt.Sprint(c.src, ": got ", err, ", want ", c.want))
		}
	})

	t.Run("should allow up to 1000 aggregates and refuse more than 1000 aggregates in the statement pass", func(t *testing.T) {
		buildSum := func(terms []string) string {
			// Build a balanced sum so expression depth stays well below 1000.
			var combine func([]string) string
			combine = func(ts []string) string {
				if len(ts) == 1 {
					return ts[0]
				}
				mid := len(ts) / 2
				return "(" + combine(ts[:mid]) + " + " + combine(ts[mid:]) + ")"
			}
			return "select " + combine(terms) + " as s from t"
		}
		d := newDuo(t, 0,
			"create table t (k int primary key) strict, without rowid",
			"insert into t values (1)",
		)
		// 1,000 aggregates succeed (including count(x'0a') and count(x'0A') merged by value).
		terms1000 := make([]string, 1000)
		for idx := range 998 {
			terms1000[idx] = fmt.Sprintf("count(%d)", idx)
		}
		terms1000[998] = "count(x'0a')"
		terms1000[999] = "count(x'0A')"
		is.Equal(t, "", d.run(buildSum(terms1000)).got.err)

		// 1,001 aggregates and 2,002 aggregates (past SQLite's own 2,000-term limit) are refused
		// as more than 1000 aggregates in the statement pass.
		terms1001 := append(slices.Clone(terms1000), "count(998)")
		terms2002 := make([]string, 2002)
		for idx := range terms2002 {
			terms2002[idx] = fmt.Sprintf("count(%d)", idx)
		}
		for _, terms := range [][]string{terms1001, terms2002} {
			_, err := d.i.c.Query(t.Context(), buildSum(terms))
			is.True(t, errors.Is(err, stmt.ErrNotSupported), fmt.Sprint(err))
			is.True(t, strings.Contains(err.Error(), "more than 1000 aggregates"), fmt.Sprint(err))
		}
	})

	t.Run("should match SQLite's length limit for IN list records across aggregates, select lists, subqueries, WHERE, UPDATE, and DO UPDATE", func(t *testing.T) {
		const limit = 1000
		i := newInstanceLimited(t, engine.Options{}, nil, limit)
		o := newOracle(t)
		o.lengthLimit(t, limit)
		for _, src := range []string{
			"create table t (k text primary key, s text, u text, b blob, a int) strict, without rowid",
			"create index t_s on t (s)",
			"create table e (k text primary key, s text, u text, a int) strict, without rowid",
			"create index e_s on e (s)",
			"create table bk (k blob primary key, b blob) strict, without rowid",
			"insert into t values ('b', 'b', 'b', x'62', 1)",
			"insert into t values ('n', null, null, null, 2)",
			"insert into bk values (x'62', x'62')",
		} {
			is.Equal(t, "", i.exec(src).err, src)
			is.Equal(t, "", o.run(t, src).err, src)
		}
		fitText := strings.Repeat("a", 997)
		overText := strings.Repeat("a", 998)
		exactText := strings.Repeat("a", 1000)
		fitBlob := []byte(fitText)
		overBlob := []byte(overText)

		// Cases where s4ql matches SQLite exactly (both succeed, or both fail with 18/18: string or
		// blob too big).
		for _, c := range []struct {
			src string
			arg any
		}{
			// Aggregate select list (fit, over, exact, empty table, computed RHS, blob).
			{"select min(s) in (?, 'b', 'c') as ok from t", fitText},
			{"select min(s) in (?, 'b', 'c') as ok from t", overText},
			{"select min(s) in (?, 'b', 'c') as ok from t", exactText},
			{"select min(s) in (?, 'b', 'c') as ok from e", exactText},
			{"select min(s) in ('b', ?, 'c') as ok from t", overText},
			{"select min(s) in (lower(?), 'b', 'c') as ok from t", strings.ToUpper(overText)},
			{"select min(s) in (?, 'b') as ok from t", fitText},
			{"select min(s) in (?) as ok from t", fitText},
			{"select min(b) in (?, x'62', x'63') as ok from t", fitBlob},
			{"select min(b) in (?, x'62', x'63') as ok from t", overBlob},
			{"select 'b' in (min(s), 'b', 'c') from t", nil},
			// Non-aggregate select list and no-FROM select (including empty table and NULL LHS).
			{"select s in (?, 'b', 'c') from t", overText},
			{"select s in (?, 'b', 'c') from e", overText},
			{"select s in (?, 'b') from e", overText},
			{"select 'b' in (?, 'b', 'c')", exactText},
			{"select null in (?, 'b', 'c')", overText},
			{"select s in (?, 'b', 'c') from t where k = 'n'", overText},
			// EXISTS and scalar subqueries (populated, empty inner, and subquery LIMIT 0).
			{"select exists (select k from t where k in (?, 'b', 'c'))", fitText},
			{"select exists (select k from t where k in (?, 'b', 'c'))", overText},
			{"select exists (select k from e where k in (?, 'b', 'c'))", overText},
			{"select exists (select k from e where k in (?, 'b'))", overText},
			{"select exists (select k from t where k in (?, 'b', 'c') order by k limit 0)", overText},
			{"select k from t where exists (select k from t where k in (?, 'b', 'c'))", overText},
			{"select k from t where k = (select k from t where k in (?, 'b', 'c'))", fitText},
			{"select k from t where k = (select k from t where k in (?, 'b', 'c'))", overText},
			{"select k from t where k = (select k from e where k in (?, 'b', 'c'))", overText},
			{"select k from t where k = (select k from e where k in (?, 'b'))", overText},
			{"select k from t where k = (select k from t where k in (?, 'b', 'c') order by k limit 0)", overText},
			// WHERE over PK, indexed column, expression, NOT IN, 1/2/3 elements, non-constant BLOB
			// PK lookup, constant-propagated column, empty table, NULL tested side, select-list LIMIT 0.
			{"select k from t where k in (?, 'b', 'c')", fitText},
			{"select k from t where k in (?, 'b', 'c')", overText},
			{"select k from t where k in (?, 'b')", fitText},
			{"select k from t where k in (?, 'b')", overText},
			{"select k from t where k in (?)", fitText},
			{"select k from t where s in (?, 'b', 'c')", overText},
			{"select k from t where s in (?, 'b')", overText},
			{"select k from t where s || '' in (?, 'b', 'c')", overText},
			{"select k from t where s not in (?, 'b', 'c')", overText},
			{"select k from t where k = 'n' and s in (?, 'b', 'c')", overText},
			{"select k from t where a = 999 and k in (?, 'b', 'c')", overText},
			{"select k from bk where k in (randomblob(997))", nil},
			{"select k from bk where k in (randomblob(998))", nil},
			{"select k from t where k in (hex(randomblob(498)))", nil},
			{"select k from t where k in (hex(randomblob(499)))", nil},
			{"select k from t where s = 'b' and k in (s || ?)", strings.Repeat("a", 996)},
			{"select k from t where s = 'b' and k in (s || ?)", fitText},
			{"select k from bk where k in (?, randomblob(1), x'01')", overBlob},
			{"select count(*) from t where s = 'b' and k || '' in (?, s, 'c')", overText},
			{"select k from e where s in (?, 'b')", overText},
			{"select k from e where k in (?, 'b', 'c')", overText},
			{"select s in (?, 'b', 'c') from t order by k limit 0", overText},
		} {
			var got, want answer
			if c.arg != nil {
				got = i.queryValues(c.src, values([]any{c.arg}))
				want = o.run(t, c.src, c.arg)
			} else {
				got = i.query(c.src)
				want = o.run(t, c.src)
			}
			is.Equal(t, want.String(), got.String(), fmt.Sprintf("%s (arg=%v)", c.src, fmt.Sprint(c.arg)[:min(10, len(fmt.Sprint(c.arg)))]))
			if got.err != "" {
				is.Equal(t, 0, len(got.before), fmt.Sprintf("rows emitted before error for %s", c.src))
			}
		}

		// Plan-independent rule: any text/blob element of any IN / NOT IN list (1, 2, or 3+
		// elements) whose 1-column record exceeds the limit fails with SQLite's `string or blob too
		// big`, also where SQLite's plan avoids an ephemeral index and answers (allowed by SQLite's
		// answer or an error).
		for _, c := range []struct {
			src string
			arg any
		}{
			// 1-element constant lists.
			{"select k from t where k in (?)", exactText},
			{"select k from t where k in (?)", overText},
			{"select min(s) in (?) as ok from t", overText},
			{"select null in (?)", overText},
			// 2-element lists where SQLite does not use an ephemeral index.
			{"select min(s) in (?, 'b') as ok from t", exactText},
			{"select 'b' in (?, 'b')", overText},
			{"select null in (?, 'b')", overText},
			{"select s in (?, 'b') from t where k = 'n'", overText},
			{"select k from t where u in (?, 'b')", exactText},
			{"select k from t where s || '' in (?, 'b')", exactText},
			{"select k from t where s not in (?, 'b')", exactText},
			{"select k from t where k = 'n' and u in (?, 'b')", overText},
			{"select k from bk where b in (randomblob(998))", nil},
			{"select k from t where k = 'n' and b in (randomblob(998))", nil},
			// 3-element mixed constant/column, empty unindexed, and outer LIMIT 0.
			{"select k from t where s in (?, s, 'c')", exactText},
			{"select k from e where u in (?, 'b', 'c')", overText},
			{"select k from t where k in (?, 'b', 'c') order by k limit 0", overText},
		} {
			var got, want answer
			if c.arg != nil {
				got = i.queryValues(c.src, values([]any{c.arg}))
				want = o.run(t, c.src, c.arg)
			} else {
				got = i.query(c.src)
				want = o.run(t, c.src)
			}
			is.Equal(t, "", want.err, fmt.Sprintf("SQLite should answer for %s", c.src))
			is.Equal(t, "18/18: string or blob too big", got.err, c.src)
			is.Equal(t, 0, len(got.before), fmt.Sprintf("rows emitted before error for %s", c.src))
		}

		// Type refusal still precedes IN record length.
		gotType := i.queryValues("select k from t where k in (?, 1)", values([]any{overText}))
		is.True(t, strings.Contains(gotType.err, "not supported"), fmt.Sprint(gotType))

		// UPDATE and DELETE failing on IN record length set changes() to 0 (step-time error), also
		// on empty tables and for 1/2/3-element lists.
		is.Equal(t, "", i.exec("update t set a = 2 where k = 'b'").err)
		is.Equal(t, "", o.run(t, "update t set a = 2 where k = 'b'").err)
		resUpd, updErr := i.c.Exec(t.Context(), "update t set a = 3 where k in (?, 'b', 'c')", values([]any{overText})...)
		wantUpd := o.run(t, "update t set a = 3 where k in (?, 'b', 'c')", overText)
		var se *sqlerr.Error
		is.True(t, errors.As(updErr, &se), fmt.Sprint(updErr))
		is.Equal(t, wantUpd.err, fmt.Sprintf("%v/%v: %v", se.Code, se.ExtendedCode, se.Message))
		is.True(t, resUpd.SetsChanges)
		is.Equal(t, int64(0), resUpd.Changes)
		wantChanges, _ := o.changes(t)
		is.Equal(t, int64(0), wantChanges)

		for _, src := range []string{
			"update e set a = 1 where k in (?, 'b', 'c')",
			"update e set a = 1 where k in (?, 'b')",
			"delete from e where k in (?, 'b', 'c')",
			"delete from e where k in (?, 'b')",
		} {
			got := i.execValues(src, values([]any{overText}))
			want := o.run(t, src, overText)
			is.Equal(t, want.String(), got.String(), src)
		}

		// DO UPDATE WHERE: 1/2/3-element IN with an over-record element fails with string or blob
		// too big (on conflict, matching SQLite for 3 elements and with NULL tested side; also
		// strictly on 2 elements and no-conflict, before inserting).
		for _, c := range []struct {
			src         string
			matchSQLite bool
		}{
			{"insert into t values ('b', 'b', 'b', x'62', 9) on conflict (k) do update set a = 4 where s in (?, 'b', 'c')", true},
			{"insert into t values ('n', 'b', 'b', x'62', 9) on conflict (k) do update set a = 4 where s in (?, 'b', 'c')", true},
			{"insert into t values ('b', 'b', 'b', x'62', 9) on conflict (k) do update set a = 4 where s in (?, 'b')", false},
			{"insert into t values ('b', 'b', 'b', x'62', 9) on conflict (k) do update set a = 4 where s in (?)", false},
			{"insert into t values ('new', 'b', 'b', x'62', 9) on conflict (k) do update set a = 4 where s in (?, 'b')", false},
		} {
			got := i.execValues(c.src, values([]any{overText}))
			is.Equal(t, "18/18: string or blob too big", got.err, c.src)
			if c.matchSQLite {
				want := o.run(t, c.src, overText)
				is.Equal(t, want.String(), got.String(), c.src)
			}
		}

		// Read-only transaction write fails with readonly error before IN record length.
		is.NotError(t, i.c.BeginReadOnly(t.Context()))
		roGot := i.execValues("update t set a = 5 where k in (?, 'b', 'c')", values([]any{overText}))
		is.NotError(t, i.c.Rollback(t.Context()))
		is.True(t, strings.Contains(roGot.err, "readonly"), fmt.Sprint(roGot))
	})

	t.Run("should match SQLite's misuse errors for count(x), min, max, nested aggregates, aliased aggregates, and row value offsets", func(t *testing.T) {
		setup := []string{
			"create table t (k int primary key, a int, s text) strict, without rowid",
			"create table u (k int primary key, b int) strict, without rowid",
		}
		cases := []struct {
			src, want string
		}{
			// Nested aggregates in SELECT list.
			{"select count(count(*)) from t", "1/1: misuse of aggregate function count()"},
			{"select min(max(a)) from t", "1/1: misuse of aggregate function max()"},
			{"select min(MAX(a)) from t", "1/1: misuse of aggregate function MAX()"},
			{"select min(max(nope)) from t", "1/1: no such column: nope"},
			{"select min(max(a) + nope) from t", "1/1: no such column: nope"},
			{"select min(max(a) + count(*)) from t", "1/1: misuse of aggregate function count()"},
			{"select min(count(*) + nope) from t", "1/1: no such column: nope"},
			{"select min(max(a)) from t where nope = 1", "1/1: misuse of aggregate function max()"},
			{"select min(a), max(min(a)) from t", "1/1: misuse of aggregate function min()"},
			// Aliased aggregate inside an aggregate in WHERE.
			{"select min(k) as m from t where min(m + nope) = 1", "1/1: misuse of aliased aggregate m"},
			{"select min(k) as m from t where min(nope + m) = 1", "1/1: no such column: nope"},
			{"select min(k) as m from t where min(m) = 1", "1/1: misuse of aliased aggregate m"},
			{"select min(k) as m from t where min(M + nope) = 1", "1/1: misuse of aliased aggregate m"},
			{`select min(k) as "MyM" from t where min(mym + nope) = 1`, "1/1: misuse of aliased aggregate MyM"},
			{"select 1 as m, min(k) as m from t where min(m + nope) = 1", "1/1: no such column: nope"},
			{"select min(k) as m, 1 as m from t where min(m + nope) = 1", "1/1: misuse of aliased aggregate m"},
			{"select min(k) as m from t where min(m) = 1 and nope = 2", "1/1: misuse of aliased aggregate m"},
			{"select min(k) as m from t where min(m + 1) = nope", "1/1: no such column: nope"},
			{"select min(k) as m from t where min(m + max(k)) = 1", "1/1: misuse of aliased aggregate m"},
			{"select min(k) as m from t where min(max(k) + m) = 1", "1/1: misuse of aliased aggregate m"},
			{"select min(k) as m from t where min(m) is null", "1/1: misuse of aliased aggregate m"},
			{"select min(k) as m from t where min(m + 1) is null and nope = 1", "1/1: misuse of aliased aggregate m"},
			{"select min(k) as m from t where min(m) = (select * from u)", "1/1: row value misused"},
			{"select min(k) as m from t where min(m) = (select a from u)", "1/1: misuse of aliased aggregate m"},
			{"select min(k) as m from t where 1 = min(m)", "1/1: misuse of aliased aggregate m"},
			{"select min(k) as m from t where m = 1 and min(m + nope) = 1", "1/1: misuse of aliased aggregate m"},
			{"select min(k) as k from t where min(k + nope) = 1", "1/1: no such column: nope"},
			// Row value misused offset after an aggregate points to the aggregate's name.
			{"select k from t where min(k) = (select * from u)", "1/1: row value misused"},
			{"select k from t where min(k) + 1 = (select * from u)", "1/1: row value misused"},
			// Misuse of count(x), min(x), max(x) in WHERE and SET and DO UPDATE.
			{"select k from t where count(a) > 1", "1/1: misuse of aggregate function count()"},
			{"select k from t where min(a) > 1", "1/1: misuse of aggregate function min()"},
			{"select k from t where MAX(a) is null", "1/1: misuse of aggregate function MAX()"},
			{"select k from t where min(nope) > 1", "1/1: no such column: nope"},
			{"select k from t where min(max(a)) > 1", "1/1: misuse of aggregate function max()"},
			{"select min(a) from t where min(max(a)) > 1", "1/1: misuse of aggregate function max()"},
			{"select min(a) from t where min(a) > 1", "1/1: misuse of aggregate: min()"},
			{"select min(a) from t where max(a) > 1", "1/1: misuse of aggregate: max()"},
			{"select min(a) from t where count(a) is null", "1/1: misuse of aggregate: count()"},
			{"select min(a) from t where min(b) = 1 and k = (select * from u)", "1/1: no such column: b"},
			{"select min(a) from t where min(a) = 1 and k = (select * from u)", "1/1: row value misused"},
			{"select k from t where min(a) = 1 and k = (select * from u)", "1/1: misuse of aggregate function min()"},
			{"update t set a = min(a)", "1/1: misuse of aggregate function min()"},
			{"update t set a = max(nope)", "1/1: no such column: nope"},
			{"update t set nope = min(a)", "1/1: misuse of aggregate function min()"},
			{"delete from t where min(a) > 0", "1/1: misuse of aggregate function min()"},
			{"insert into t values (1, 1, 'a') on conflict (k) do update set a = min(excluded.a)", "1/1: misuse of aggregate function min()"},
			{"insert into t values (1, 1, 'a') on conflict (k) do update set a = min(excluded.nope)", "1/1: no such column: excluded.nope"},
			{"insert into t values (1, 1, 'a') on conflict (k) do update set a = 2 where max(a) > 0", "1/1: misuse of aggregate function max()"},
		}
		for _, c := range cases {
			pin(t, setup, c.src, c.want)
		}

		// Two aggregates in WHERE of an aggregate query are refused, same or different name.
		i := newInstanceLimited(t, engine.Options{}, nil, 1000)
		o := newOracle(t)
		o.lengthLimit(t, 1000)
		for _, s := range setup {
			is.Equal(t, "", i.exec(s).err)
			is.Equal(t, "", o.run(t, s).err)
		}
		for _, src := range []string{
			"select min(a) from t where min(a) = 1 and max(a) = 2",
			"select min(a) from t where min(a) = 1 and min(a) = 2",
		} {
			_, err := i.c.Query(t.Context(), src)
			is.True(t, errors.Is(err, stmt.ErrNotSupported), fmt.Sprint(src, ": ", err))
			is.True(t, strings.Contains(err.Error(), "second aggregate in WHERE"), fmt.Sprint(src, ": ", err))
		}

		// Prepare-time misuse in WHERE precedes bind-time length limit on select-list parameter.
		longArg := strings.Repeat("x", 1001)
		is.Equal(t, o.run(t, "select min(?) from t where count(*) > 0", longArg).String(),
			i.queryValues("select min(?) from t where count(*) > 0", values([]any{longArg})).String())
	})

	t.Run("should match SQLite bit for bit across multi-indexed tables with and without reverse_unordered_selects", func(t *testing.T) {
		schema := []string{
			"create table m (k int primary key, i int, j int, v int not null, r real, s text, b blob) strict, without rowid",
			"create index m_i on m (i)",
			"create index m_i_desc on m (i desc)",
			"create index m_vi on m (v, i desc)",
			"create index m_r on m (r)",
			"create index m_r_desc on m (r desc)",
			"create index m_rv on m (r, v)",
			"create index m_s on m (s)",
			"create index m_s_desc on m (s desc)",
			"create index m_b_desc on m (b desc)",
			"create index m_sv on m (s, v)",
			"create table u (k int primary key, a int) strict, without rowid",
			"create index u_a on u (a desc)",
			"insert into u values (1, 1)",
			"insert into u values (2, 2)",
			"insert into u values (3, -1)",
			"insert into m values (1, 0, 1, 1, 0.0, 'a', x'00')",
			"insert into m values (2, 0, -1, 2, -0.0, 'A', x'0000')",
			"insert into m values (3, -5, 2, 1, -5e-324, '', x'')",
			"insert into m values (4, 5, -2, 2, 5e-324, 'a ', x'01')",
			"insert into m values (5, null, null, 3, null, null, null)",
			"insert into m values (6, 9223372036854775807, 1, 1, 1e308, 'é', x'ff')",
			"insert into m values (7, -9223372036854775808, 1, 2, -1e308, 'É', x'80')",
			"insert into m values (8, 0, 0, 3, 0.0, 'aa', x'0100')",
			"insert into m values (9, 10, 3, 1, 1.5, 'b', x'7f')",
			"insert into m values (10, -10, -3, 2, -1.5, 'B', x'fe')",
		}
		i := newInstance(t, engine.Options{})
		oFwd := newOracle(t)
		oRev := newOracle(t)
		for _, s := range schema {
			is.Equal(t, "", i.exec(s).err, s)
			is.Equal(t, "", oFwd.run(t, s).err, s)
			is.Equal(t, "", oRev.run(t, s).err, s)
		}
		is.Equal(t, "", oRev.run(t, "pragma reverse_unordered_selects = on").err)

		selects := []string{
			"count(*)",
			"count(i), min(i), max(i)",
			"count(r), min(r), max(r)",
			"count(s), min(s), max(s)",
			"count(b), min(b), max(b)",
			"count(i + j), min(i + j), max(i + j)",
			"count(i * j), min(i * j), max(i * j)",
			"count(r * v), count(r + 0.0), count(-r)",
			"min(lower(s)), max(lower(s)), count(lower(s))",
			"min(s || 'x'), max(s || 'x')",
			"min(hex(b)), max(hex(b)), min(hex(s)), max(hex(s))",
			"min(r) * -1, max(r) * -1, -min(r), min(r) + 0.0",
			"min(0.0), max(0.0), min(-0.0), max(-0.0), min(0.0 * -1)",
			"min(i) = max(i), min(r) = 0.0, min(r) = -0.0, min(s) < max(s)",
			"min(i) in (0, -10, 5), max(s) not in ('a', 'b')",
			"min(i) is null, max(r) is not null, count(*) = count(i)",
			"count(*) + min(v), max(v) - min(v)",
			"min(strftime('%Y-%m-%d', 'now')), strftime('%Y', 'now')",
			"exists (select k from u where a > 0), min(r), max(s), count(b)",
			"min(i), max(i), min(r), max(r), min(s), max(s), min(b), max(b)",
		}
		wheres := []string{
			"",
			" where k >= 1",
			" where k <= 5",
			" where k = 5",
			" where k = 999",
			" where i = 0",
			" where i >= -5 and i <= 5",
			" where i is null",
			" where i is not null",
			" where v = 1",
			" where v = 2 and i >= -10",
			" where r = 0.0",
			" where r = -0.0",
			" where r >= -1.5 and r <= 1.5",
			" where r is null",
			" where s >= 'A' and s <= 'b'",
			" where s in ('a', 'A', 'b')",
			" where b >= x'00' and b <= x'80'",
			" where v in (1, 2) and j != 0",
			" where exists (select k from u where a = 1)",
			" where v = (select a from u where k = 1)",
		}

		// Compare exact types and bit patterns (including float64 sign bits) against both SQLite
		// forward and reverse_unordered_selects=on across len(selects)*len(wheres) = 420 queries.
		// Only `i + j` on row 6 (MaxInt64 + 1 -> ErrOverflow) and `r * v` on row 7 (-1e308 * 2 ->
		// ErrNotFinite) may fail with an evaluation error in s4ql.
		// The rows 1 and 2 hold 0.0 and -0.0, which are equal, and min and max give the one that the scan
		// reads first. An aggregate reads forward, as SQLite does without reverse_unordered_selects, so only the
		// connection that has it differs, which signs counts.
		signs := map[string]bool{}
		compareExact := func(o *oracle, label, src string) (evalRefused bool) {
			t.Helper()
			st, err := o.c.Prepare(src)
			is.NotError(t, err, label+" "+src)
			defer func() { _ = st.Finalize() }()
			ok, err := st.Step()
			is.NotError(t, err, label+" "+src)
			is.True(t, ok, label+" "+src)

			rows, err := i.c.Query(t.Context(), src)
			is.NotError(t, err, label+" "+src)
			var got []*s4qlpb.Value
			var rowCount int
			var iterErr error
			for row, err := range rows.All() {
				if err != nil {
					iterErr = err
					break
				}
				rowCount++
				got = row
			}
			if iterErr != nil {
				expected := strings.Contains(src, "i + j") && errors.Is(iterErr, expr.ErrOverflow) ||
					strings.Contains(src, "r * v") && errors.Is(iterErr, expr.ErrNotFinite)
				is.True(t, expected, fmt.Sprintf("%s %s: unexpected iter err %v", label, src, iterErr))
				return true
			}
			is.Equal(t, 1, rowCount, src)

			is.Equal(t, st.ColumnCount(), len(got), label+" "+src)
			for col, v := range got {
				switch st.ColumnType(col) {
				case sqlite.TypeNull:
					is.Equal(t, s4qlpb.Value_Null_case, v.WhichKind(), fmt.Sprintf("%s %s col %d", label, src, col))
				case sqlite.TypeInteger:
					is.Equal(t, s4qlpb.Value_Integer_case, v.WhichKind(), fmt.Sprintf("%s %s col %d", label, src, col))
					is.Equal(t, st.ColumnInt64(col), v.GetInteger(), fmt.Sprintf("%s %s col %d", label, src, col))
				case sqlite.TypeFloat:
					is.Equal(t, s4qlpb.Value_Real_case, v.WhichKind(), fmt.Sprintf("%s %s col %d", label, src, col))
					if v.GetReal() == 0 && st.ColumnDouble(col) == 0 && math.Signbit(v.GetReal()) != math.Signbit(st.ColumnDouble(col)) {
						signs[label+" "+src] = true
						continue
					}
					is.Equal(t, math.Float64bits(st.ColumnDouble(col)), math.Float64bits(v.GetReal()),
						fmt.Sprintf("%s %s col %d: sqlite=%#016x s4ql=%#016x", label, src, col, math.Float64bits(st.ColumnDouble(col)), math.Float64bits(v.GetReal())))
				case sqlite.TypeText:
					is.Equal(t, s4qlpb.Value_Text_case, v.WhichKind(), fmt.Sprintf("%s %s col %d", label, src, col))
					is.Equal(t, st.ColumnText(col), v.GetText(), fmt.Sprintf("%s %s col %d", label, src, col))
				case sqlite.TypeBlob:
					is.Equal(t, s4qlpb.Value_Blob_case, v.WhichKind(), fmt.Sprintf("%s %s col %d", label, src, col))
					is.Equal(t, fmt.Sprintf("%x", st.ColumnBlob(col)), fmt.Sprintf("%x", v.GetBlob()), fmt.Sprintf("%s %s col %d", label, src, col))
				}
			}
			more, err := st.Step()
			is.NotError(t, err, label+" "+src)
			is.True(t, !more, label+" "+src)
			return false
		}

		compared, evalRefused := 0, 0
		for _, sel := range selects {
			for _, w := range wheres {
				src := "select " + sel + " from m" + w
				refFwd := compareExact(oFwd, "fwd", src)
				refRev := compareExact(oRev, "rev", src)
				is.Equal(t, refFwd, refRev, src)
				if refFwd {
					evalRefused++
				} else {
					compared++
				}
			}
		}
		is.Equal(t, 407, compared)
		is.Equal(t, 13, evalRefused)
		is.Equal(t, 4, len(signs))
		for src := range signs {
			is.True(t, strings.HasPrefix(src, "rev") && strings.HasSuffix(src, " where s in ('a', 'A', 'b')"), src)
		}
	})
}

func TestEngine_aggregateSubquery(t *testing.T) {
	setup := []string{
		"create table t (k int primary key, i int, r real, s text, b blob) strict, without rowid",
		"create table u (k integer primary key, a integer) strict, without rowid",
		"create table e (k int primary key, a int) strict, without rowid",
		"insert into t values (0, 0, 0.0, '', x'')",
		"insert into t values (1, 2, 1.5, 'a', x'01')",
		"insert into t values (2, 2, -1.5, 'A', x'0100')",
		"insert into t values (3, null, null, null, null)",
		"insert into u values (1, 2)",
		"insert into u values (2, null)",
		"insert into u values (3, 0)",
	}
	t.Run("should compare each class on either side with and without indexes", func(t *testing.T) {
		d := newDuo(t, 0, setup...)
		for _, indexed := range []bool{false, true} {
			if indexed {
				for _, col := range []string{"i", "r", "s", "b"} {
					d.run("create index t_" + col + " on t (" + col + " desc)").ok()
				}
				d.run("create index u_a on u (a)").ok()
			}
			for _, col := range []string{"i", "r", "s", "b"} {
				for _, op := range []string{"=", "==", "!=", "<>", "<", "<=", ">", ">="} {
					d.run("select * from t where " + col + op + "(select min(" + col + ") from t where k > 0)").ok()
					d.run("select * from t where (select max(" + col + ") as m from t where k < 2)" + op + col).ok()
				}
			}
			for _, src := range []string{
				"select k from t where (select count(*) from u) > k",
				"select i from t where i = (select max(a) from u where k < 2) and k > 1",
				"select k from t where i = (select count(a) from u)",
				"select max(i) from t where i = (select max(a) as a from u where a in (0,2))",
				"select k from t where i = (select min(a) from e)",
				"select k from t where i = (select max(a) from u where a is null)",
				"select k from t where k = (select count(*) from e)",
				"select k from t where k = (select min(a) is null from e)",
				"select k from t where b = (select max(null) from u)",
				"select k from t where i = (select count(*) + min(a) from e)",
				"select k from t where k = (select count(*) in (1,2,3) from u)",
				"select k from t where k = (select min(a) < max(a) from u)",
				"select k from t where lower(s) = (select lower(max(s)) from t)",
				"select k from t where i + k = (select min(a + k) + count(a) from u)",
				"select k from t where i = (select max(a) from u) and k > (select min(a) from u) and exists (select k from u)",
			} {
				d.run(src).ok()
			}
			d.run("select k from t where s = (select min(?) from u)", nil).ok()
			d.run("select k from t where s = (select min(? + 1) from u)", nil).is("not supported")
			d.run("select k from t where i = (select max(lower(?)) from u)", nil).is("not supported")
			d.run("select k from t where k > ? and i = (select max(a + ?) as m from u where k < ?) and k < ?", int64(0), int64(0), int64(3), int64(4)).ok()
		}
	})
	t.Run("should resolve aliases, names and aggregate misuse in their own queries", func(t *testing.T) {
		d := newDuo(t, 0, setup...)
		for _, src := range []string{
			"select k from t where k = (select max(a) from missing)",
			"select missing from t where k = (select max(a) from absent)",
			"select k from t where missing = (select max(nope) from u)",
			"select k from t where (select max(nope) from u) = missing",
			"select k from t where k = (select max(a) from u where nope = 1)",
			"select k from t where k = (select min(max(a)) from u)",
			"select k from t where k = (select max(a) from u where count(*) > 0)",
			"select k from t where k = (select max(a) as m from u where min(m) > 0)",
			"select k from t where k = (select max(a) from u where count(*) > 0) and missing = 1",
			"update t set i = 2 where k = (select max(a) from u where count(*) > 0) returning missing",
			"delete from t where k = (select min(a) from u where max(a) > 0) returning missing",
			"select max(k) from t where min(i) > 0 and k = (select count(*) from u)",
			"select max(k) from t where k = (select max(a) from u where count(*) > 0) and min(i) > 0",
			"select k from t where max(i) = (select count(*) from u)",
			"update t set i = 0 where k = (select max(nope) from u)",
			"delete from t where (select count(*) from absent) = missing",
		} {
			got := d.run(src).got
			is.True(t, strings.HasPrefix(got.err, "1/1:"), src+" "+got.message)
		}
		for _, src := range []string{
			"select k from t where i = (select max(i) from u)",
			"select k from t where i = (select max(a) from u where count(*) > 0) and k = (select max(a) from u where min(a) > 0)",
			"update t set i = 2 where k = (select max(a) from u where count(*) > 0) and i = (select * from u)",
			"delete from t where i = (select * from u) and k = (select max(a) from u where count(*) > 0)",
			"select k as m from t where i = (select max(m) from u)",
			"select k from t where i = (select max(a) as m from u where m = 1)",
			"select k from t where s = (select min(a) from e)",
			"select k from t where r = (select count(*) from u)",
			"select k from t where k + 1 = (select max(s) from t)",
			"select k from t where k = (select max(a) from u where min(k) = 1 and count(*) = 1)",
			"select k from t where b = (select min(randomblob(1)) = min(randomblob(1)) from t)",
		} {
			d.run(src).is("not supported")
		}
	})
	t.Run("should refuse the earliest alias across aggregate scopes", func(t *testing.T) {
		d := newDuo(t, 0, setup...)
		src := "select k as z from t where k = (select max(a) as m from u where m = 0) and z = 1"
		got := d.run(src).got
		is.Equal(t, "not supported", got.err)
		is.Equal(t, fmt.Sprintf("s4ql: not supported: alias in WHERE (at offset %d)", strings.Index(src, "m = 0")), got.message)
	})
	t.Run("should refuse an aggregate of outer columns alone before aggregate misuse and keep independent errors", func(t *testing.T) {
		d := newDuo(t, 0, setup...)
		// SQLite takes the aggregate for one of the statement around the subquery, and an aggregate in the WHERE
		// of the subquery with it.
		const aggregate = "aggregate of columns outside a subquery alone, which SQLite computes over the rows of the statement around it; no rewrite as one statement is known, so select the aggregate in a statement of its own, and compute the rest in the application"
		for _, tc := range []struct {
			src, what, at string
		}{
			{"select i from t where i < (select max(i) as m from u where min(m) is not null)", aggregate, "i) as m from"},
			{"select count(*) from t where i < (select max(i) as m from u where min(m) is not null)", aggregate, "i) as m from"},
			{"update t set i = 1 where i < (select max(i) as m from u where min(m) is not null)", aggregate, "i) as m from"},
			{"delete from t where i < (select max(i) as m from u where min(m) is not null)", aggregate, "i) as m from"},
			{"select i from t where i < (select count(i) as m from u where min(m) is not null)", aggregate, "i) as m from"},
			{"select i from t where i < (select max(i) from u where min(a) > 0)", aggregate, "i) from u wh"},
			{"update t set i = 1 where i < (select max(i) from u where min(a) > 0)", aggregate, "i) from u wh"},
			{"delete from t where i < (select max(i) from u where min(a) > 0)", aggregate, "i) from u wh"},
			{"update t set i = 1 where i < (select max(i) from u where min(a) > 0) returning nope", aggregate, "i) from u wh"},
			{"delete from t where i < (select max(i) from u where min(a) > 0) returning nope", aggregate, "i) from u wh"},
			{"update t set i = 1 where i < (select max(i) from u) returning nope", aggregate, "i) from u) r"},
			{"delete from t where i < (select max(i) from u) returning nope", aggregate, "i) from u) r"},
			{"select i from t where i < (select max(i) from u where min(a + max(a)) > 0)", aggregate, "i) from u wh"},
			{"select i from t where i < (select max(i) as m from u where min(nope + m) is not null)", aggregate, "i) as m from"},
			{"select i from t where i < (select max(i) from u where min(a) > 0 and nope = 1)", aggregate, "i) from u wh"},
			{"select i from t where i < (select max(i) from u where nope is null and min(a) is not null)", aggregate, "i) from u wh"},
			{"select i from t where i < (select max(i) from u where min(a) > 0) and nope = 1", aggregate, "i) from u wh"},
			{"select i from t where i < (select max(i) from u where min(a) > 0) order by nope", aggregate, "i) from u wh"},
			{"update t set i = 1 where i < (select max(i) from u where min(a) > 0) and i < (select a from absent)", aggregate, "i) from u wh"},
			{"update t set i = 1 where i < (select max(i) from u where min(a) > 0) and i < (select * from u)", aggregate, "i) from u wh"},
			{"update t set i = 1 where i < (select max(a) as m from u where m is not null) returning nope", "alias in WHERE", "m is not nul"},
			{"delete from t where i < (select max(a) as m from u where m is not null) returning nope", "alias in WHERE", "m is not nul"},
			{"update t set i = 1 where i < (select max(a) as m from u where m is not null) and i < (select * from u) returning nope", "competing subquery errors in WHERE", "(select * from u)"},
			{"update t set i = 1 where i < (select * from u) and i < (select max(a) as m from u where m is not null)", "competing subquery errors in WHERE", "(select max("},
			{"update t set i = 1 where i < (select * from u) and i < (select max(a) from u where i = 1 and min(a) > 0)", "competing subquery errors in WHERE", "(select max("},
			{"select i from t where i < (select max(i) from u where lower(nope) || hex(min(a)) = 'x')", aggregate, "i) from u wh"},
			{"select max(i) as z from t where i < (select max(z) as m from u where min(m) is not null)", aggregate, "z) as m from"},
			{"select i as z from t where z = 1 and i < (select max(i) as m from u where min(m) is not null)", aggregate, "i) as m from"},
			{"update t set i = 1 where i < (select max(i) from u) and i < (select * from u) returning nope", aggregate, "i) from u) a"},
		} {
			got := d.run(tc.src).got
			is.Equal(t, "not supported", got.err, tc.src)
			is.Equal(t, fmt.Sprintf("s4ql: not supported: %s (at offset %d)", tc.what, strings.Index(tc.src, tc.at)), got.message, tc.src)
		}
		for _, tc := range []struct {
			src, want string
		}{
			{"update t set i = 1 where i < (select max(a) from u where i = 1 and min(a) > 0)", "1/1: misuse of aggregate: min()"},
			{"update t set i = 1 where i < (select max(a) from u where min(i) > 0) returning nope", "1/1: misuse of aggregate: min()"},
			{"select i from t where i < (select max(a + i) as m from u where min(m) is not null)", "1/1: misuse of aliased aggregate m"},
			{"update t set i = 1 where i < (select max(a + i) from u) returning nope", "1/1: no such column: nope"},
			{"select i from t where i < (select max(i) as m from u where nope = 1 and min(m) is not null)", "1/1: no such column: nope"},
			{"select i from t where i < (select max(i) from u where nope = 1)", "1/1: no such column: nope"},
			{"select i from t where i < (select max(i) from u where nope is null and min(a) > 0)", "1/1: no such column: nope"},
			{"select i from t where i < (select max(i) from u) and nope = 1", "1/1: no such column: nope"},
			{"select i from t where i < (select max(i) from u) order by nope", "1/1: no such column: nope"},
			{"select i from t where nope = 1 and i < (select max(i) as m from u where min(m) is not null)", "1/1: no such column: nope"},
			{"select i from t where i < (select max(i) from u where min(a) > 0) and i < (select a from absent)", "1/1: no such table: absent"},
			{"update t set i = 1 where i < (select max(i) from u) and i < (select a from absent)", "1/1: no such table: absent"},
			{"update t set i = 1 where i < (select max(a) from u where i = 1) returning nope", "1/1: no such column: nope"},
			{"update t set i = 1 where i < (select i from u) returning nope", "1/1: no such column: nope"},
		} {
			d.run(tc.src).is(tc.want)
		}
	})
	t.Run("should match SQLite or refuse across correlated aggregate subquery combinations", func(t *testing.T) {
		d := newDuo(t, 0, setup...)
		outers := []struct {
			head string
			tail string
			z    bool
		}{
			{"select k from t where ", "", false},
			{"select k as z from t where ", "", true},
			{"select k from t where ", " order by nope", false},
			{"select count(*) from t where ", "", false},
			{"select max(i) as z from t where ", "", true},
			{"select count(*) from t where ", " order by nope", false},
			{"update t set i = 1 where ", "", false},
			{"update t set i = 1 where ", " returning nope", false},
			{"update t set i = count(*) where ", "", false},
			{"delete from t where ", "", false},
			{"delete from t where ", " returning nope", false},
		}
		selects := []struct {
			expr  string
			alias bool
			needZ bool
		}{
			{"max(i)", false, false},
			{"max(i) as m", true, false},
			{"count(i) as m", true, false},
			{"max(i + 1) as m", true, false},
			{"max(i + a) as m", true, false},
			{"max(a) + i as m", true, false},
			{"count(*) + i as m", true, false},
			{"max(a) as m", true, false},
			{"max(z) as m", true, true},
			{"max(min(i))", false, false},
			{"max(a + min(i))", false, false},
			{"max(i + min(a))", false, false},
			{"max(i) + nope", false, false},
			{"nope + max(i)", false, false},
			{"i", false, false},
			{"z", false, true},
			{"a", false, false},
		}
		inWheres := []struct {
			clause string
			needM  bool
		}{
			{"", false},
			{" where min(m) is not null", true},
			{" where min(m) > 0", true},
			{" where min(m + 1) = 1", true},
			{" where min(nope + m) is not null", true},
			{" where min(m + nope) is not null", true},
			{" where min(m) = nope", true},
			{" where min(m) is null and nope is null", true},
			{" where hex(min(m)) = nope", true},
			{" where a in (min(m), 1)", true},
			{" where nope = 1 and min(m) is not null", true},
			{" where nope is null and min(m) is not null", true},
			{" where min(m) is not null and nope = 1", true},
			{" where m is not null", true},
			{" where m = 1 and min(m) is not null", true},
			{" where min(a) > 0", false},
			{" where min(i) > 0", false},
			{" where min(a + max(a)) > 0", false},
			{" where min(a + max(i)) > 0", false},
			{" where i = 1 and min(a) > 0", false},
			{" where i = 1 and min(m) is not null", true},
			{" where nope = 1 and min(a) > 0", false},
			{" where nope is null and min(a) > 0", false},
			{" where nope is null and min(a) is not null", false},
			{" where min(a) > 0 and nope = 1", false},
			{" where i = 1 and nope = 1", false},
			{" where nope = 1", false},
		}
		outerWraps := []struct {
			pre, post string
		}{
			{"i < ", ""},
			{"", " < i"},
			{"nope = 1 and i < ", ""},
			{"nope is null and i < ", ""},
			{"i < ", " and nope = 1"},
			{"count(*) > 0 and i < ", ""},
			{"i < ", " and count(*) > 0"},
			{"i < ", " and i < (select * from u)"},
			{"i < ", " and i < (select a from absent)"},
			{"i < ", " and i < (select max(a) from u where min(a) > 0)"},
		}
		checked := 0
		refused := 0
		matched := 0
		ran := 0
		for _, o := range outers {
			for _, s := range selects {
				if s.needZ && !o.z {
					continue
				}
				for _, w := range inWheres {
					if w.needM && !s.alias {
						continue
					}
					sub := "(select " + s.expr + " from u" + w.clause + ")"
					if s.expr == "i" || s.expr == "z" {
						// It has a row for each of u, which is an error of s4ql alone without LIMIT.
						sub = strings.TrimSuffix(sub, ")") + " limit 1)"
					}
					// Test every outer statement with the bare subquery, and also test outer wraps
					// on a representative subset of outer shapes.
					wraps := outerWraps[:1]
					if o.tail == "" && (o.head == "select k from t where " || o.head == "select count(*) from t where " || o.head == "update t set i = 1 where " || o.head == "delete from t where ") {
						wraps = outerWraps
					}
					for _, wr := range wraps {
						// Skip valid uncorrelated statements with no misuse or missing column so the
						// fixture tables stay unmodified across the search.
						if (s.expr == "max(a) as m" || s.expr == "a") && w.clause == "" && o.tail == "" && !strings.Contains(o.head, "set i = count(*)") && (wr.pre == "i < " && wr.post == "" || wr.pre == "" && wr.post == " < i") {
							continue
						}
						src := o.head + wr.pre + sub + wr.post + o.tail
						got := d.run(src).got
						checked++
						switch got.err {
						case "not supported":
							refused++
						case "":
							// A correlated subquery runs. The table has its rows again for the next statement.
							if !strings.HasPrefix(o.head, "select") {
								d.same()
								d.run("delete from t").ok()
								for _, insert := range setup[3:7] {
									d.run(insert).ok()
								}
							}
							ran++
						default:
							is.True(t, strings.HasPrefix(got.err, "1/1:"), src+" -> "+got.err+" "+got.message)
							matched++
						}
					}
				}
			}
		}
		is.True(t, checked > 1000, fmt.Sprintf("checked %d statements", checked))
		is.True(t, refused > 0 && matched > 0 && ran > 0, fmt.Sprintf("refused=%d matched=%d ran=%d", refused, matched, ran))
	})
	t.Run("should check aggregate misuse before binding parameters", func(t *testing.T) {
		d := newDuo(t, 1000, setup...)
		for _, src := range []string{
			"select ? from t where k = (select max(a) from u where count(*) > 0)",
			"update t set s = ? where k = (select max(a) from u where count(*) > 0)",
			"delete from t where s = ? and k = (select max(a) from u where count(*) > 0)",
		} {
			d.run(src, strings.Repeat("x", 1001)).is("1/1: misuse of aggregate: count()")
		}
		d.run("select k from t where k = (select count(?) from u)", strings.Repeat("x", 1001)).is("18/18: string or blob too big")
	})
	t.Run("should read the state before each change", func(t *testing.T) {
		d := newDuo(t, 0, setup...)
		d.run("update t set i = 0 where i = (select max(i) from t)").ok()
		d.same()
		d.run("delete from t where k < (select count(*) from t)").ok()
		d.same()
	})

	t.Run("should compute each scalar once and each aggregate argument once per passing row", func(t *testing.T) {
		d := newDuo(t, 0, setup...)
		d.i.random.count()
		is.NotError(t, d.o.c.AddCountingRandomblob())
		// The first minimum is x'01', so k=1 reaches the second, x'04'.
		// Sharing a value between the two occurrences would let that row through.
		d.run("select k from t where b = (select min(randomblob(1)) from u) and b = (select min(randomblob(1)) from u)").ok()
		draws, _ := d.i.random.drawn()
		oracle, _ := d.o.c.TestRandomDrawn()
		is.Equal(t, 6, oracle)
		is.Equal(t, oracle, draws)
		d.run("select k from t where b = (select min(randomblob(1)) from u where k <= 2)").ok()
		draws, _ = d.i.random.drawn()
		oracle, _ = d.o.c.TestRandomDrawn()
		is.Equal(t, 8, oracle)
		is.Equal(t, oracle, draws)
	})
	t.Run("should fail at the first error in evaluation order and skip the inner scan with limit zero", func(t *testing.T) {
		d := newDuo(t, 0, setup...)
		for _, tc := range []struct {
			where string
			args  []any
			want  error
		}{
			{"k = (select min(1 / a) from u) and k = (select k from u)", nil, expr.ErrDivisionByZero},
			{"k = (select k from u) and k = (select min(1 / a) from u)", nil, engine.ErrSubqueryRows},
			{"k = (select count(*) / ? from e) and k = null", []any{int64(0)}, expr.ErrDivisionByZero},
			{"k = (select min(1 / a) from u) and s = (select count(*) from u)", nil, stmt.ErrNotSupported},
			{"k = (select min(1 / a) from u) and k = 9223372036854775807 + ?", []any{int64(1)}, expr.ErrOverflow},
			{"k = 9223372036854775807 + ? and k = (select min(1 / a) from u)", []any{int64(1)}, expr.ErrOverflow},
			{"k = (select max(k + 9223372036854775807) from u) and 1 / i = 1", nil, expr.ErrOverflow},
			{"1 / i = 1 and k = (select max(k + 9223372036854775807) from u)", nil, expr.ErrOverflow},
			{"k = (select min(k / (k - 1)) from u where k < 3) and i = 0", nil, expr.ErrDivisionByZero},
		} {
			_, err := d.i.c.Query(t.Context(), "select k from t where "+tc.where, values(tc.args)...)
			is.True(t, errors.Is(err, tc.want), fmt.Sprintf("%v: %v", tc.where, err))
		}
		d.run("select k from t where k = (select min(1 / a) from u) order by k limit 0").ok()
		d.run("select k from t where k = (select min(1 / a) from u where k < 3)").ok()
	})
}

func TestEngine_sumAvg(t *testing.T) {
	d := newDuo(t, 0,
		"create table t (k int primary key, i int, r real, s text, b blob) strict, without rowid",
		"insert into t values (1, 9223372036854775807, 1e100, null, null)",
		"insert into t values (2, 1, 1.0, null, null)",
		"insert into t values (3, -1, -1e100, null, null)",
		"insert into t values (4, null, null, null, null)",
	)
	for _, src := range []string{
		"select avg(i), sum(r), avg(r) from t",
		"select sum(i), avg(i) from t where k < 1",
		"select sum(i), avg(i) from t where k = 4",
		"select sum(i), avg(i) from t where k = 1",
		"select sum(null), avg(null), sum(k * 2), avg(k) + sum(k) from t",
		"select k from t where k = (select sum(i) from t where k = 2)",
		"select k from t where r < (select avg(r) from t)",
	} {
		d.run(src).ok()
	}
	d.run("select sum(i) from t").is("1/1: integer overflow")
	for _, r := range []float64{math.SmallestNonzeroFloat64, -math.SmallestNonzeroFloat64, math.MaxFloat64, -math.MaxFloat64, math.Copysign(0, -1)} {
		d.run("select sum(?), avg(?) from t where k = 1", r, r).ok()
	}
	d.run("select sum(? + k), avg(? + k) from t", nil, nil).ok()
	d.run("select sum(i) from t where k = 1 and i = ?", int64(math.MaxInt64)).ok()
}

// orderedAggregate feeds SQLite the rows of the forced access in key order.
// LIMIT prevents flattening the ordered subquery. The outer select list is
// unchanged, including its column names. realText distinguishes all finite bits.
func orderedAggregate(t *testing.T, d *duo, list, where, key string, args ...any) answer {
	t.Helper()
	src := "select " + list + " from t" + where
	got := d.i.queryValues(src, values(args))
	want := d.o.runAsWritten(t, "select "+list+" from (select * from t"+where+" order by "+key+" limit -1)", args...)
	is.Equal(t, want.String(), got.String(), src+" by "+key+" "+got.message)
	is.True(t, got.access != nil && !got.access.Backward, src)
	return got
}

func TestEngine_sumOrder(t *testing.T) {
	d := newDuo(t, 0,
		"create table t (k int primary key, j int, i int, r real, v int) strict, without rowid",
		"create index rev on t (j)",
		"create index by_i on t (i)",
	)
	// These reals differ by one bit when summed in reverse. The integer
	// total overflows only in primary-key order, and v changes the sign of zero.
	ints := []any{int64(math.MaxInt64), int64(1), int64(-1), nil, nil, nil}
	for n, r := range []float64{-1e100, -2e10, 1, .3, .1, 1e100} {
		i := ints[n]
		d.run("insert into t values (?, ?, ?, ?, ?)", int64(n), -int64(n), i, r, int64(3-2*n)).ok()
	}
	for _, path := range []engine.Path{{Full: true}, {Primary: true}, {Index: "rev"}, {Index: "by_i"}} {
		key := map[string]string{"": "k", "rev": "j, k", "by_i": "i, k"}[path.Index]
		for _, backward := range []bool{false, true} {
			path.Forward, path.Backward = !backward, backward
			d.i.e.SetPath(path)
			for _, list := range []string{
				"sum(i)", "sum(r), avg(r), avg(i), sum(i * 0)",
				"min(v * 0.0), max(v * 0.0)", "min(v * ?), max(v * ?)",
			} {
				var args []any
				if strings.Contains(list, "?") {
					args = []any{0.0, 0.0}
				}
				got := orderedAggregate(t, d, list, " where k >= 0", key, args...)
				is.Equal(t, path.Index, got.access.Index, list)
				if list == "sum(i)" && path.Index == "" {
					is.Equal(t, "1/1: integer overflow", got.err)
				} else {
					is.Equal(t, "", got.err, list)
				}
			}
		}
	}
}

func TestEngine_sumGenerated(t *testing.T) {
	d := newDuo(t, 0,
		"create table t (k int primary key, j int, r real) strict, without rowid",
		"create index rev on t (j)",
	)
	rng := rand.New(rand.NewPCG(43, 61))
	for n := range 40 {
		d.run("delete from t").ok()
		x := math.Ldexp(1+rng.Float64(), rng.IntN(900))
		xs := []float64{x, -x, rng.Float64(), -rng.Float64(), math.SmallestNonzeroFloat64}
		for range rng.IntN(12) {
			xs = append(xs, math.Ldexp(rng.Float64()-.5, rng.IntN(2046)-1022))
		}
		rng.Shuffle(len(xs), func(i, j int) { xs[i], xs[j] = xs[j], xs[i] })
		for k, v := range xs {
			d.run("insert into t values (?, ?, ?)", int64(k), -int64(k), v).ok()
		}
		for _, index := range []string{"", "rev"} {
			d.i.e.SetPath(engine.Path{Index: index, Full: index == ""})
			key := "k"
			if index != "" {
				key = "k desc"
			}
			got := orderedAggregate(t, d, "sum(r), avg(r)", " where k >= 0", key)
			is.Equal(t, "", got.err, fmt.Sprint(n, xs))
			is.Equal(t, index, got.access.Index)
		}
	}
}

func TestEngine_sumErrors(t *testing.T) {
	d := newDuo(t, 0,
		"create table t (k int primary key, i int, r real, s text, b blob) strict, without rowid",
	)
	for _, c := range []struct{ list, refusal string }{
		{"sum(s)", "text in sum"}, {"avg('2')", "text in avg"},
		{"sum(x'01')", "blob in sum"}, {"avg(b)", "blob in avg"},
	} {
		got := d.i.query("select " + c.list + " from t")
		is.Equal(t, "s4ql: not supported: "+c.refusal+" (at offset 7)", got.message)
	}
	for _, list := range []string{"sum(lower(?))", "avg(s || ?)"} {
		got := d.i.queryValues("select "+list+" from t", values([]any{nil}))
		is.Equal(t, "s4ql: not supported: text in "+list[:3]+" (at offset 7)", got.message)
	}
	d.run("select sum(i), avg(i), sum(1 / k) from t").ok()
	for k, i := range []int64{math.MinInt64, -1, math.MaxInt64, 2} {
		d.run("insert into t (k, i, r) values (?, ?, ?)", int64(k), i, math.MaxFloat64).ok()
	}
	d.run("select avg(i) from t").ok()
	d.run("select sum(i) from t").is("1/1: integer overflow")
	d.run("select sum(i), 1 / ? from t", int64(0)).is("1/1: integer overflow")
	d.run("select sum(i), sum(r) from t").is("1/1: integer overflow")
	for _, f := range []string{"sum", "avg"} {
		for _, arg := range []string{"r", "-r"} {
			src := "select " + f + "(" + arg + ") from t"
			want := d.o.run(t, src)
			is.True(t, len(want.rows) == 1 && strings.Contains(want.rows[0], "Inf"), src)
			got := d.i.query(src)
			is.Error(t, expr.ErrNotFinite, got.eval, src)
			is.Equal(t, f+"("+arg+")", src[got.eval.Span.Start:got.eval.Span.End])
			is.Equal(t, "s4ql: real result that is not finite in "+f+" (at offset 7)", got.message)
		}
	}
	for _, src := range []string{
		"select sum(i), avg(1 / (k - 3)) from t",
		"select sum(i), sum(1 / (k - 3)) from t",
		"select sum(r), avg(1 / (k - 3)) from t",
	} {
		got := d.i.query(src)
		is.Error(t, expr.ErrDivisionByZero, got.eval, src)
		is.Equal(t, 0, len(got.before))
	}
}

func TestEngine_sumWrite(t *testing.T) {
	d := newDuo(t, 0,
		"create table t (k int primary key, i int) strict, without rowid",
		"insert into t values (1, 9223372036854775807)",
		"insert into t values (2, 1)",
	)
	for _, src := range []string{
		"delete from t where k = (select sum(i) from t)",
		"update t set i = 5 where k = (select sum(i) from t)",
	} {
		d.run("update t set i = 1 where k = 2").ok()
		d.run(src).is("1/1: integer overflow")
		d.same()
	}
	is.NotError(t, d.i.c.Begin(t.Context()))
	is.Equal(t, "", d.o.run(t, "begin").err)
	d.run("update t set i = 1 where k = 2").ok()
	d.run("delete from t where k = (select sum(i) from t)").is("1/1: integer overflow")
	d.run("delete from t where k = (select sum(i) from t where k = 2)").ok()
	is.NotError(t, d.i.c.Commit(t.Context()))
	is.Equal(t, "", d.o.run(t, "commit").err)
	d.same()
}

func TestEngine_groupBy(t *testing.T) {
	d := newDuo(t, 0,
		"create table t (k int primary key, g int, j int, s text, b blob, r real) strict, without rowid",
		"create index asc_g on t (g, j)", "create index desc_g on t (g desc, j)", "create index partial_g on t (g)",
		"insert into t values (1,null,1,'X',x'01',1.25)",
		"insert into t values (2,1,1,'Y',x'02',0.5)",
		"insert into t values (3,null,1,'X',x'01',null)",
		"insert into t values (4,1,2,null,x'',1.25)",
		"insert into t values (5,2,2,null,null,null)",
		"insert into t values (6,1,2,'X',x'01',1.25)")
	for _, path := range []engine.Path{{}, {Full: true}, {Primary: true}, {Index: "asc_g"}, {Index: "desc_g"}, {Index: "partial_g"}, {Sort: true}, {Backward: true}} {
		d.i.e.SetPath(path)
		for _, src := range []string{
			"select g, count(*), count(s), sum(k), avg(r), min(b), max(s) from t group by g order by g",
			"select g, j, count(*) from t group by g, j order by g desc, j",
			"select g, j, count(*) from t group by g, j order by j desc, g limit 3",
			"select g, j, count(*) from t group by g, j order by g, j",
			"select g, sum(g), g + sum(k) as n from t group by g having count(*) > 1 and min(k) < 4 order by g",
			"select g as a from t where k >= 1 group by g having sum(j) > 0 order by a desc limit 2",
			"select g from t group by g having g is null order by g",
			"select g, count(*) from t group by g having count(*) > 1 order by g desc limit 1",
			"select g, count(*) from t group by g having count(*) > 1 order by g limit 0",
			"select s, lower(s) || min(s) from t group by s having s is not null order by s",
			"select g, count(*) from t where j=1 group by g order by g",
			"select g, g is null, g = min(g), count(*) from t group by g order by g",
			"select g from t group by g having count(*) in (2, 3) order by g",
			"select s, b, r from t group by s, b, r order by s, b, r",
			"select k, min(k) from t group by k order by k",
			"select count(*) from t where k < 0 group by g order by g",
			"select count(*) from t where k < 0 having count(*) = 0",
			"select count(*) from t having max(k) > 99",
			"select count(*) from t group by g having count(*) > 99 order by g",
			"select k from t where k = (select count(*) from t group by g having count(*) = 2)",
			"select k from t where k = (select max(k) from t group by g order by g desc limit 1)",
		} {
			got := d.i.query(src)
			want := d.o.runAsWritten(t, src)
			is.Equal(t, want.String(), got.String(), fmt.Sprint(path, src, got.message))
			is.EqualSlice(t, want.rows, got.rows, src)
			if strings.Contains(src, "group by") && !strings.Contains(src, "(select") {
				is.True(t, got.access != nil && !got.access.Backward, src)
				if path.Index != "" {
					is.Equal(t, path.Index, got.access.Index, src)
				}
			}
			is.Equal(t, "", got.err, src)
		}
	}
}

func TestEngine_groupByErrors(t *testing.T) {
	d := newDuo(t, 0, "create table t (k int primary key, g int, i int) strict, without rowid",
		"create table u (j int primary key) strict, without rowid",
		"insert into t values(1,1,7)", "insert into t values(2,2,9223372036854775807)",
		"insert into t values(3,2,1)", "insert into t values(4,2,-1)")
	for _, src := range []string{
		"select g from t having g = 1",
		"select * from t having count(*) > 0",
		"select *, 1 from t having 1 = 1",
		"select count(*) from t group by missing",
		"select count(*) from t group by g having sum(nope) = 1",
		"select g from t where count(*) > 0 group by g",
		"select g from t group by g having sum(max(k)) > 1",
		"select g from t group by g having min(nope) is null and max(missing) is null",
		"select g from t where bad = 1 group by g having min(worse) = 1",
		"select k from t where k=(select count(*) from u group by a,b order by b)",
	} {
		got := d.i.query(src)
		want := d.o.runAsWritten(t, src)
		is.Equal(t, want.err, got.err, src+" "+got.message)
		is.True(t, got.err != "", src)
	}
	for _, src := range []string{
		"select k, min(i) from t group by g",
		"select g from t group by g having i = 1",
		"select g from t group by g order by k",
		"select g from t group by (1)",
		"select 1 as n from t group by n",
		"select g from t group by g + 1",
		"select g from t group by g having 'x'",
		"select g from t group by g having count(*) = '2'",
		"select g from t group by g having avg(k) = 1",
		"select g from t group by g limit 0",
		"select g from t group by g,i order by i limit 1",
		"select k from t where k=(select k from u group by k)",
		"select k from t where k=(select count(*) from u group by k order by k limit 1)",
		"select k from t where k=(select '1' from u group by j)",
		"select k from t where k=(select count(*) from t group by g limit 1)",
		"select count(randomblob(1)) from t group by g having count(randomblob(1))>0",
	} {
		is.Equal(t, "not supported", d.i.query(src).err, src)
	}
	for _, src := range []string{
		"select g,sum(i) from t group by g order by g",
		"select g from t group by g having sum(i)>0 order by g",
	} {
		got := d.i.query(src)
		is.Equal(t, "1/1: integer overflow", got.err, src)
		is.Equal(t, 1, len(got.before), src)
		is.Equal(t, d.o.runAsWritten(t, src).err, got.err, src)
		for _, limit := range []string{" limit 0", " limit 1"} {
			got = d.i.query(src + limit)
			is.Equal(t, "", got.err, src)
			is.EqualSlice(t, d.o.runAsWritten(t, src+limit).rows, got.rows, src)
		}
	}
	for _, src := range []string{
		"select g from t where 10 / (k - 2) != 0 group by g order by g",
		"select sum(10 / (k - 2)) from t group by g order by g",
		"select g from t group by g having 10 / (g - 2) != 0 order by g",
		"select 10 / (g - 2) from t group by g order by g",
	} {
		got := d.i.query(src)
		is.Error(t, expr.ErrDivisionByZero, got.eval, src)
		is.Equal(t, 1, len(got.before), src)
		got = d.i.query(src + " limit 1")
		is.Equal(t, "", got.err, src)
		is.Equal(t, 1, len(got.rows), src)
	}
}

func TestEngine_groupByOrder(t *testing.T) {
	d := newDuo(t, 0, "create table t (k int primary key, g int, j int, i int, r real, v int) strict, without rowid",
		"create index dg on t (g desc, j, v desc)",
		"create index gk on t (g, k desc, j)")
	// Reversing the inputs changes one bit of the real sum, the sign
	// of both extrema, and whether the integer sum overflows.
	ints := []any{int64(math.MaxInt64), int64(1), int64(-1), nil, nil, nil}
	for n, r := range []float64{-1e100, -2e10, 1, .3, .1, 1e100} {
		for m, g := range []any{nil, nil, int64(1), int64(1)} {
			d.run("insert into t values(?,?,?,?,?,?)", int64(4*n+m), g, int64(m%2), ints[n], r, int64(2*n-3)).ok()
		}
	}
	for _, tc := range []struct {
		index, group, order, forward, backward, inputs string
	}{
		{"", "g", "", "g", "g desc", "k"},
		{"", "g,j", " order by g desc", "g desc,j", "g desc,j desc", "k"},
		{"dg", "g", "", "g desc", "g", "j,v desc,k"},
		{"dg", "g,j", "", "g desc,j", "g,j desc", "v desc,k"},
		{"dg", "j,g", " order by g desc", "g desc,j", "g desc,j desc", "v desc,k"},
		{"dg", "g,j", " order by g desc,j", "g desc,j", "g desc,j", "v desc,k"},
		{"gk", "g,k", "", "g,k desc", "g desc,k", "k"},
		{"", "k", "", "k", "k desc", "k"},
	} {
		for _, backward := range []bool{false, true} {
			d.i.e.SetPath(engine.Path{Index: tc.index, Full: tc.index == "", Forward: !backward, Backward: backward})
			order := tc.forward
			if backward {
				order = tc.backward
			}
			for _, fn := range []string{"sum(r),avg(r),min(v * 0.0),max(v * 0.0)", "sum(i)"} {
				list := "select " + tc.group + "," + fn + " from "
				group := " group by " + tc.group + " having count(*) > 0"
				src := list + "t where k >= 0" + group + tc.order
				got := d.i.query(src)
				// SQLite can ignore ORDER BY inside min and max. Give
				// every aggregate the same ordered input instead.
				ordered := "(select * from t where k >= 0 order by " + tc.inputs + " limit -1)"
				want := d.o.runAsWritten(t, list+ordered+group+" order by "+order)
				msg := fmt.Sprint(src, " via ", tc.index, " in order ", order)
				is.True(t, want.err == "" || want.err == "1/1: integer overflow", msg)
				is.Equal(t, want.err, got.err, msg)
				is.EqualSlice(t, want.rows, got.rows, msg)
				is.Equal(t, tc.index, got.access.Index, msg)
				is.Equal(t, tc.index != "" || tc.group == "k", got.access.Delivered, msg)
				is.Equal(t, backward && (tc.group == "k" || tc.group == "g,k"), got.access.Backward, msg)
			}
		}
	}
	// The bounds apply to g when enumerating prefixes. Applying them
	// again to j under each prefix would lose the rows with j = 0.
	d.i.e.SetPath(engine.Path{Index: "dg", Backward: true})
	const ranged = "select g,j,count(*) from t where g >= 1 and g <= 1 group by g,j order by g desc"
	got := d.i.query(ranged)
	want := d.o.runAsWritten(t, ranged+",j desc")
	is.Equal(t, "", want.err)
	is.Equal(t, "", got.err)
	is.EqualSlice(t, want.rows, got.rows)
	// A forced primary-key scan can deliver any grouping order
	// when the whole key is pinned, even one longer than the key.
	d.i.e.SetPath(engine.Path{Primary: true, Backward: true})
	d.run("select g,j from t where k=1 group by g,j").ok()
}

func TestEngine_groupByDraw(t *testing.T) {
	d := newDuo(t, 0, "create table t (k int primary key, g int, i int) strict, without rowid",
		"create index by_g on t (g)",
		"insert into t values(1,1,-1)", "insert into t values(2,1,1)", "insert into t values(3,1,9223372036854775807)",
		"insert into t values(4,2,1)", "insert into t values(5,3,2)")
	const src = "select g,sum(i) from t group by g"
	want := d.o.runAsWritten(t, "select g,sum(i order by k) from t group by g order by g")
	is.Equal(t, "", want.err)
	reversed := slices.Clone(want.rows)
	slices.Reverse(reversed)
	d.i.e.SetSeed(3)
	for _, tx := range []bool{false, true} {
		if tx {
			is.NotError(t, d.i.c.Begin(t.Context()))
		}
		var forward, backward bool
		for range 32 {
			got := d.i.query(src)
			is.Equal(t, "", got.err)
			if slices.Equal(got.rows, want.rows) {
				forward = true
			} else {
				is.EqualSlice(t, reversed, got.rows)
				backward = true
			}
		}
		is.True(t, forward && backward)
		if tx {
			is.NotError(t, d.i.c.Rollback(t.Context()))
		}
	}
	// Neither a grouped scalar subquery nor a total group order
	// should consume a draw from the seeded sequence.
	sequence := func(before string) []string {
		t.Helper()
		d.i.e.SetSeed(3)
		var first []string
		for range 16 {
			if before != "" {
				got := d.i.query(before)
				is.Equal(t, "", got.err)
			}
			got := d.i.query(src)
			is.Equal(t, "", got.err)
			first = append(first, got.rows[0])
		}
		return first
	}
	base := sequence("")
	for _, before := range []string{
		"select count(*) from t where k = (select max(k) from t group by g having count(*) > 1)",
		"select g from t group by g order by g",
		"select g as x,i from t group by g,i order by i,x desc limit 1",
	} {
		is.EqualSlice(t, base, sequence(before), before)
	}
	// Forward reaches two groups before the division by zero in the third.
	d.i.e.SetPath(engine.Path{Backward: true})
	_, err := d.i.c.Query(t.Context(), "select k from t where k = (select 1 / (g - 3) from t group by g)")
	is.Error(t, engine.ErrSubqueryRows, err)
}

func TestEngine_groupByNames(t *testing.T) {
	d := newDuo(t, 0, "create table t (k int primary key, g int) strict, without rowid",
		"create table u (j int primary key) strict, without rowid")
	for _, src := range []string{
		"select g from t group by g having min(bad) in (lower('x')) and max(missing) is null",
		"select g from t group by g having min(bad) not in (hex('x')) and max(missing) is null",
		"select count(*) as n from t group by n, bad",
		"select k from t where k=(select count(*) from u group by g, bad)",
		"select k from t where k=(select count(*) from u group by g, bad order by g)",
		"select k from t where k=(select k from u where bad = 1 group by k)",
		"select k from t where k=(select count(*) from u group by j having min(bad) is null and max(k) is null)",
		"select k from t where k=(select count(*) from u group by j having max(k) is null and min(bad) is null)",
		"select g, count(*) as c from t group by g having sum(c) > 1",
		"select g, count(*) as c from t where bad = 1 group by g having sum(c) > 1",
		"select g as c from t where bad = 1 group by g having sum(c) > 1",
		"delete from t where k=(select j as a from u where a = 1 group by j) returning bad",
		"delete from t where k=(select k from u group by k) returning bad",
		"delete from t where k=(select count(*) from u group by j,k having k is null) returning bad",
		"update t set g=0 where k=(select k + count(*) from u group by k) returning bad",
		"delete from t where k=(select count(k) as a from u group by j,bad having sum(a)>0) returning worse",
		"select k from t where k=(select count(k+j) as a from u group by j having sum(a)>0)",
		"select count(*) as a from t where k=(select count(*) from u group by a) and bad=0",
		"select count(*) as a from t where bad=0 and k=(select count(*) from u group by a)",
		"select count(*) as a from t where k=(select count(*) from u group by a, missing) and bad=0",
		"select count(*) as k from t where k=(select count(*) from u group by k) and bad=0",
		"select count(*) as a from t where k=(select 1 as a from u group by a) and bad=0",
		"select k from t where k=(select count(k) from u where sum(j)>0 and bad=1 group by j)",
		"select k from t where k=(select count(k) from u where bad=1 and sum(j)>0 group by j)",
		"delete from t where k=(select count(k+j) from u group by j) returning bad",
		"update t set g=0 where k=(select count(j+k) from u group by j) returning bad",
		"delete from t where k=(select count(*) from u group by j having sum(j+k)>0) returning bad",
		"update t set g=0 where k=(select j as a from u group by j having sum(k+a)>0) returning bad",
	} {
		t.Run(src, func(t *testing.T) {
			want := d.o.runAsWritten(t, src)
			got := d.i.query(src)
			is.True(t, want.err != "", src)
			is.Equal(t, want.err, got.err, got.message)
		})
	}
}

func TestEngine_groupByRefusals(t *testing.T) {
	d := newDuo(t, 0, "create table t (k int primary key, g int) strict, without rowid",
		"create table u (j int primary key) strict, without rowid")
	for _, tc := range []struct{ src, what, at string }{
		{"select g as c from t where c=1 group by g having min(c) is null", "alias in WHERE", "c=1"},
		{"select g as c from t group by g having min(c) is null", "alias in HAVING", "c)"},
		{"select 1 as n from t group by n", "value in GROUP BY; add count(*) to the select list, leave out GROUP BY, with any DISTINCT, ORDER BY, and LIMIT above zero, and add count(*) > 0 to HAVING", "n"},
		{"select k from t where k=(select 1 as n from u group by n) and g=0", "value in GROUP BY; read the value in a statement of its own, and bind it, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments", "n)"},
		{"delete from t where k=(select count(k)+sum(j) from u group by j) returning bad", "aggregate of columns outside a subquery alone, which SQLite computes over the rows of the statement around it; no rewrite as one statement is known, so select the aggregate in a statement of its own, and compute the rest in the application", "k)+"},
		{"select k from t where k=(select count(*) from u group by g order by g)", "column outside a subquery in its GROUP BY; leave it out there and in its ORDER BY, or, in place of a GROUP BY of nothing else, write GROUP BY c = c with a column c of the primary key of the first table of the subquery, without any ORDER BY and LIMIT above zero", "g order"},
	} {
		got := d.i.query(tc.src)
		is.Equal(t, "not supported", got.err, tc.src)
		is.Equal(t, fmt.Sprintf("s4ql: not supported: %s (at offset %d)", tc.what, strings.LastIndex(tc.src, tc.at)), got.message)
	}
}

func TestEngine_groupByFirstRowBug(t *testing.T) {
	var opts engine.Options
	opts.Plant("aggExprFromFirst")
	i := newInstance(t, opts)
	is.Equal(t, "", i.exec("create table t (k int primary key,g int) strict, without rowid").err)
	is.Equal(t, "", i.exec("insert into t values(1,7)").err)
	is.Equal(t, "", i.exec("insert into t values(2,7)").err)
	got := i.query("select g, g + count(*) from t group by g")
	is.Equal(t, "", got.err)
	is.EqualSlice(t, i.query("select g, g + 2 from t where k=1").rows, got.rows)
}

func TestEngine_groupByHaving(t *testing.T) {
	d := newDuo(t, 1000,
		"create table t (k int primary key, s text, i int) strict, without rowid",
		"insert into t values(0,null,1)",
		"insert into t values(1,'X',9223372036854775807)",
		"insert into t values(2,'X',1)")
	for _, condition := range []string{
		"s is null",
		"s <> 'X'",
		"lower(s) in ('a', 'b')",
		"s is null and sum(i) > 0",
		"sum(i) > 0 and s is null",
		"count(*) = 0 and 'x' = 'y'",
		"strftime('%Y', 'now') is null",
	} {
		src := "select s, count(*), sum(i) from t group by s having " + condition
		t.Run(condition, func(t *testing.T) {
			want := d.o.runAsWritten(t, src)
			is.Equal(t, "", want.err)
			is.Equal(t, want.String(), d.i.query(src).String())
		})
	}
	d.run("select sum(i) from t group by s having lower(s) = ?", "y").ok()
	d.run("select k from t where k=(select sum(i) from t group by s having s is null)").ok()
	d.run("select sum(i) from t having 1 = 0").is("1/1: integer overflow")
	d.run("select sum(i) from t group by s having max(s) is null").is("1/1: integer overflow")
	d.run("select sum(i) from t group by s having randomblob(1) is null").is("1/1: integer overflow")
	d.run("select sum(1 / (k - 1)) from t group by s having s is null").ok()
	d.run("select sum(i) from t group by s having sum(i) = 0 and hex(?) = s", strings.Repeat("x", 600)).is("18/18: string or blob too big")
}

func TestEngine_groupByConstants(t *testing.T) {
	d := newDuo(t, 1000, "create table t (k int primary key, s text) strict, without rowid")
	long := strings.Repeat("x", 600)
	d.run("select s from t group by s having s is null and hex(?) is null", long).is("18/18: string or blob too big")
	d.run("select s from t group by s having 1 = 0 and hex(?) is null", long).ok()
	d.run("select s from t group by s having hex(?) = s", long).ok()
	d.run("select s from t group by s having hex(?) is null order by s limit 0", long).ok()
}

func TestEngine_groupByCanceled(t *testing.T) {
	d := newDuo(t, 0, "create table t (k int primary key) strict, without rowid")
	is.NotError(t, d.i.c.Begin(t.Context()))
	ctx, cancel := context.WithCancel(t.Context())
	rows, err := d.i.c.Query(ctx, "select k from t group by k having 1 = 0")
	cancel()
	is.NotError(t, err)
	var got error
	for _, err := range rows.All() {
		got = err
	}
	is.Error(t, context.Canceled, got)
	is.NotError(t, d.i.c.Rollback(t.Context()))
}

func TestEngine_groupByNull(t *testing.T) {
	d := newDuo(t, 0,
		"create table t (k int primary key, g int, s text) strict, without rowid",
		"insert into t values(0,0,null)", "insert into t values(1,1,'b')", "insert into t values(2,2,'c')")
	d.run("select g from t group by g having max(s) > 'a'").ok()
	d.run("select k from t where k=(select count(*) from t where k < 0 group by g)").ok()
	d.run("select k from t where k=(select count(*) from t group by g having count(*) > 1)").ok()
	d.run("select k from t where k=(select count(*) from t group by g order by g limit 0)").ok()
	_, err := d.i.c.Query(t.Context(), "select k from t where k=(select count(*) from t group by g having max(s) > 'a')")
	is.Error(t, engine.ErrSubqueryRows, err)
}

func TestEngine_groupByDescending(t *testing.T) {
	d := newDuo(t, 0,
		"create table t (k int primary key, g int, i int) strict, without rowid",
		"create index gk on t (g, k desc)",
		"insert into t values(1,1,9223372036854775807)",
		"insert into t values(2,1,1)", "insert into t values(3,1,-1)")
	d.i.e.SetPath(engine.Path{Index: "gk", Forward: true})
	for _, q := range []struct{ src, oracle string }{
		{"select g, sum(i) from t group by g order by g", "select g, sum(i order by k desc) from t group by g order by g"},
		{"select g, k from t group by g, k order by g", "select g, k from t group by g, k order by g, k desc"},
	} {
		got := d.i.query(q.src)
		is.Equal(t, "", got.err, q.src)
		is.True(t, got.access.Delivered && !got.access.Backward)
		want := d.o.runAsWritten(t, q.oracle)
		is.Equal(t, "", want.err)
		is.EqualSlice(t, want.rows, got.rows, q.src)
	}
}

func TestEngine_spool(t *testing.T) {
	d := newDuo(t, 0, "create table t(k int primary key,g int,v int) strict, without rowid",
		"create index ag on t(g)", "create index dg on t(g desc,k desc)", "create index vk on t(v,k)",
		"insert into t values(1,1,7)", "insert into t values(2,null,4)", "insert into t values(3,3,null)", "insert into t values(4,1,-1)", "insert into t values(5,2,4)")
	for _, path := range []engine.Path{{Full: true}, {Primary: true}, {Index: "ag"}, {Index: "dg"}, {Index: "vk"}, {Index: "dg", Sort: true}} {
		idx := path.Index
		for _, back := range []bool{false, true} {
			path.Forward, path.Backward = !back, back
			d.i.e.SetPath(path)
			tie := ",g"
			if back != (idx == "dg" && !path.Sort) {
				tie += " desc"
			}
			for _, order := range []string{"count(*) desc", "n", "sum(v) + g desc", "min(v)", "max(v) desc", "avg(v)", "count(v)"} {
				for _, tail := range []string{"", " having count(*)=1"} {
					q := "select g,count(*) as n from t where k >= 0 group by g" + tail + " order by " + order
					got := d.i.query(q)
					want := d.o.runAsWritten(t, q+tie)
					is.Equal(t, "", want.err, q)
					is.Equal(t, idx, got.access.Index, q)
					is.Equal(t, "", got.err, q+got.message)
					is.EqualSlice(t, want.rows, got.rows, q+" via "+idx+tie)
				}
			}
			for _, order := range []string{"g desc,count(*)", "n desc,g", "sum(v)+g,g desc"} {
				for _, lim := range []string{"", " limit 0", " limit 1", " limit 3"} {
					q := "select g,count(*) as n from t where k >= 0 group by g order by " + order + lim
					got := d.i.query(q)
					want := d.o.runAsWritten(t, q)
					is.Equal(t, "", want.err, q)
					is.Equal(t, "", got.err, q+got.message)
					is.EqualSlice(t, want.rows, got.rows, q)
				}
			}
		}
	}
}

func TestEngine_spoolPartialOrder(t *testing.T) {
	d := newDuo(t, 0, "create table t(k int primary key,g int,v int) strict, without rowid",
		"create index gv on t(g,v desc,k desc)",
		"insert into t values(1,1,7)", "insert into t values(2,null,4)", "insert into t values(3,1,null)",
		"insert into t values(4,1,-1)", "insert into t values(5,null,3)", "insert into t values(6,1,7)")
	for _, path := range []engine.Path{{Full: true}, {Index: "gv"}, {Index: "gv", Sort: true}} {
		for _, back := range []bool{false, true} {
			path.Forward, path.Backward = !back, back
			d.i.e.SetPath(path)
			tie := ",v"
			if back != (path.Index == "gv" && !path.Sort) {
				tie += " desc"
			}
			for _, order := range []string{"a,count(*)", "count(*) desc,a", "a,sum(k)-sum(k)"} {
				q := "select g as a,v,count(*) from t group by v,g order by " + order
				got := d.i.query(q)
				want := d.o.runAsWritten(t, q+tie)
				is.Equal(t, "", want.err, q)
				is.Equal(t, "", got.err, q+got.message)
				is.EqualSlice(t, want.rows, got.rows, q+tie)
				is.Equal(t, "not supported", d.i.query(q+" limit 1").err, q)
			}
		}
	}
}

func TestEngine_spoolBugScope(t *testing.T) {
	for _, bug := range []string{"groupRankShort", "groupKeyLate"} {
		t.Run(bug, func(t *testing.T) {
			var opts engine.Options
			opts.Plant(bug)
			i := newInstance(t, opts)
			is.Equal(t, "", i.exec("create table t(k int primary key) strict, without rowid").err)
			is.Equal(t, "", i.exec("insert into t values(1)").err)
			is.Equal(t, "", i.exec("insert into t values(2)").err)
			// A second group's failing output key must still reach a reader
			// asking for just one row, before any partial results.
			got := i.query("select k from t group by k order by count(*)/(k-2),k limit 1")
			is.Error(t, expr.ErrDivisionByZero, got.eval)
			is.Equal(t, 0, len(got.before))
		})
	}
}

func TestEngine_spoolErrors(t *testing.T) {
	d := newDuo(t, 0, "create table t(k int primary key,g int,v int) strict, without rowid", "insert into t values(1,1,1)", "insert into t values(2,2,9223372036854775807)", "insert into t values(3,2,1)")
	for _, q := range []string{
		"select count(*) from t order by sum(v)",
		"select count(*) from t order by sum(v)+1",
		"select count(*) as n from t order by n",
		"select count(*) from t order by count(*) / (count(*) - 3)",
		"select g from t group by g order by sum(v)",
		"select g from t group by g order by g desc,sum(v)",
		"select g from t group by g order by g,sum(v) limit 1",
		"select g from t group by g order by g,sum(v) limit 0",
		"select g from t group by g order by sum(missing)",
		"select g from t group by g order by sum(max(v))",
		"select g from t group by g having g=1 order by sum(v)",
		"select g,10/(g-2) from t group by g order by count(*),g limit 1",
		"select g,count(*)+g as n from t group by g order by n desc,g limit 1",
	} {
		got := d.i.query(q)
		want := d.o.runAsWritten(t, q)
		is.Equal(t, want.err, got.err, q+got.message)
		is.EqualSlice(t, want.rows, got.rows, q)
		is.Equal(t, 0, len(got.before), q)
	}
	for _, q := range []string{
		"select g from t group by g order by count(*) limit 0",
		"select g from t group by g order by count(*) limit 1",
		"select g from t group by g order by count(*) + v",
		"select g from t group by g order by sum(randomblob(1)),sum(randomblob(1))",
	} {
		is.Equal(t, "not supported", d.i.query(q).err, q)
	}
	for _, q := range []string{
		"select g,10/(g-2) from t group by g order by count(*)",
		"select g,10/(g-2) from t group by g order by count(*) desc,g limit 1",
		"select g from t group by g order by count(*)/(g-2),g limit 1",
	} {
		got := d.i.query(q)
		is.Error(t, expr.ErrDivisionByZero, got.eval, q)
		is.Equal(t, 0, len(got.before))
	}
}

func TestEngine_spoolEvent(t *testing.T) {
	h := &events{}
	i := newInstance(t, engine.Options{Logger: slog.New(h)})
	for _, q := range []string{"create table t(k int primary key,g int) strict, without rowid", "insert into t values(1,1)", "insert into t values(2,2)"} {
		is.Equal(t, "", i.exec(q).err)
	}
	for _, tc := range []struct {
		q, rows string
		draw    bool
	}{
		{"select g from t group by g order by count(*)", "2", true},
		{"select g+1 from t group by g+1", "2", true},
		{"select g+1 as a from t group by g+1 order by a", "2", false},
		{"select g+1 from t group by g+1 order by count(*)", "4", true},
		{"select g+1 from t group by g+1 order by count(*),g+1 limit 0", "", false},
		{"select g from t group by g order by count(*),g", "2", false},
		{"select g from t group by g having count(*)>1 order by count(*)", "0", true},
		{"select g from t group by g order by count(*),g limit 0", "", false},
		{"select count(*) from t order by count(*)", "", false},
	} {
		is.Equal(t, "", i.query(tc.q).err, tc.q)
		ev, _ := h.last(t)
		is.Equal(t, tc.rows, ev["statement.spool_rows"], tc.q)
		is.Equal(t, tc.draw, ev[engine.AttrDirection] != "", tc.q)
		if strings.Contains(tc.q, "g+1") && tc.rows != "" {
			want := "42"
			if tc.rows == "4" {
				want = "102"
			}
			is.Equal(t, want, ev["statement.spool_bytes"], tc.q)
		} else if tc.rows == "2" {
			is.Equal(t, "60", ev["statement.spool_bytes"], tc.q)
		}
	}
}

func TestEngine_spoolScalar(t *testing.T) {
	d := newDuo(t, 0, "create table t(k int primary key,g int) strict, without rowid", "insert into t values(1,1)", "insert into t values(2,2)", "insert into t values(3,2)")
	for _, q := range []string{
		"select k from t where k=(select g from t group by g order by count(*) desc,g limit 1)",
		"select k from t where k=(select g from t group by g order by sum(k)+g,g desc limit 1)",
		"select k from t where k=(select g from t group by g order by count(*) desc,g limit 0)",
	} {
		got := d.i.query(q)
		want := d.o.runAsWritten(t, q)
		is.Equal(t, "", got.err, q+got.message)
		is.EqualSlice(t, want.rows, got.rows)
	}
}

func TestEngine_spoolScalarWithoutFrom(t *testing.T) {
	t.Run("should give the first group of a scalar subquery with GROUP BY and ORDER BY where the statement around it has no table", func(t *testing.T) {
		d := newDuo(t, 0, "create table t (k int primary key, a int) strict, without rowid", "create table w (k int primary key, v int) strict, without rowid", "insert into t values (1, null), (2, 3), (3, 3)")
		for _, src := range []string{
			"select (select a from t where a = 3 group by a order by a)",
			"select (select max(k) from t where a = 3 group by a order by a)",
			"select (select a from t where a = 3 group by a order by max(k), a limit 1)",
			"select (select count(*) from t where a = 3 group by a having count(*) > 1 order by a desc)",
			"select (select a from t where a = 9 group by a order by a)",
			"select (select a from t where a = 3 group by a order by a limit 1), (select max(k) from t where a = 3 group by a order by a)",
			"select k, (select a from t where a = 3 group by a order by a) from t",
			"select k from t where 3 in (select a from t group by a order by a)",
			"select 1 union all select (select a from t where a = 3 group by a order by a)",
		} {
			d.draws(false, src)
		}
		d.run("insert into w values (1, 0)").ok()
		d.run("update w set v = (select max(k) from t where a = 3 group by a order by a)").ok()
		d.same()
	})
}

func TestEngine_spoolRecord(t *testing.T) {
	d := newDuo(t, 1000, "create table t(k int primary key,g int,v text) strict, without rowid")
	d.run("insert into t values(1,1,?)", strings.Repeat("x", 600)).ok()
	d.run("delete from t where v=(select min(v) from t group by k order by max(v),k limit 1)").is("18/18: string or blob too big")
	for _, q := range []string{
		"select max(v),min(v) from t group by k order by count(*)",
		"select max(v) from t group by k order by max(v)",
		"select max(v) as m from t group by k order by m,k limit 1",
		"select max(v) from t group by k order by max(t.v)",
		"select min(v) from t group by k order by max(v),k limit 1",
		"select strftime(max(v)) from t group by g order by strftime(max(v),'now'),g",
		"select strftime(max(v),'now') from t group by g order by strftime(max(v),'NOW'),g limit 1",
		"select strftime(max(v),'now') from t group by g order by STRFTIME(max(v), /* time */ 'now'),g",
	} {
		got := d.i.query(q)
		want := d.o.runAsWritten(t, q)
		is.Equal(t, want.err, got.err, q)
		is.EqualSlice(t, want.rows, got.rows, q)
	}
}

func TestEngine_spoolScope(t *testing.T) {
	d := newDuo(t, 0, "create table t(k int primary key) strict, without rowid", "create table u(j int primary key) strict, without rowid")
	for _, arg := range []string{"k", "k+j"} {
		q := "delete from t where k=(select j from u group by j order by sum(" + arg + "),j limit 1) returning bad"
		got := d.i.query(q)
		want := d.o.runAsWritten(t, q)
		if arg == "k" {
			is.True(t, strings.Contains(want.err, "misuse of aggregate"), want.err)
			is.Equal(t, "not supported", got.err, q)
		} else {
			is.Equal(t, want.err, got.err, q)
		}
	}
}

func TestEngine_spoolTokens(t *testing.T) {
	d := newDuo(t, 1000, "create table t(k int primary key,g int,v text) strict, without rowid")
	d.run("insert into t values(1,1,'')").ok()
	for _, tc := range []struct{ result, key string }{
		{"count(*)+1.0", "count(*)+1.00"},
		{"count(*)+1e0", "count(*)+1E0"},
		{"count(*)+1.0", "(COUNT(*) + 1.0)"},
		{"count(g)+1.0", "COUNT(\"G\")+1.0"},
		{"count(*)+01", "count(*)+1"},
		{"count(*)+02147483648", "count(*)+2147483648"},
		{"count(*)- -1.0", "count(*)- - /* one */ 1.0"},
		{"count(*)- -0+1.0", "count(*)- 0+1.0"},
		{"count(null)+1.0", "COUNT(NULL)+1.0"},
		{"count(x'af')+1.0", "count(X'AF')+1.0"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			for _, size := range []int{978, 979, 983, 987, 988, 990, 992} {
				d.run("update t set v=?", strings.Repeat("x", size)).ok()
				for _, limit := range []string{"", " limit 1"} {
					q := "select max(v)," + tc.result + " from t group by g order by " + tc.key + ",g" + limit
					got := d.i.query(q)
					want := d.o.runAsWritten(t, q)
					is.Equal(t, want.err, got.err, fmt.Sprint(q, " size ", size, " ", got.message))
					is.EqualSlice(t, want.rows, got.rows, q)
				}
			}
		})
	}
	d.run("update t set v=?", strings.Repeat("x", 979)).ok()
	for _, tc := range []struct{ key, want string }{
		{"+count(*)+1.0", "18/18: string or blob too big"},
		{"count(*)+1.0 collate binary", "18/18: string or blob too big"},
		{"count(*) + (1.0)", ""},
	} {
		q := "select max(v),count(*)+1.0 from t group by g order by " + tc.key + ",g"
		is.Equal(t, "not supported", d.i.query(q).err, q)
		is.Equal(t, tc.want, d.o.runAsWritten(t, q).err, q)
	}
}

func TestEngine_spoolRepeated(t *testing.T) {
	d := newDuo(t, 1000, "create table t(k int primary key,g int,v text) strict, without rowid")
	d.run("insert into t values(1,1,?)", strings.Repeat("x", 400)).ok()
	for _, alias := range []string{"x", "y"} {
		t.Run(alias, func(t *testing.T) {
			q := "select max(v) as x,max(v) as y from t group by g order by max(v)," + alias
			got := d.i.query(q)
			want := d.o.runAsWritten(t, q)
			is.Equal(t, want.err, got.err, q)
			is.EqualSlice(t, want.rows, got.rows, q)
		})
	}
	d.run("update t set v='x'").ok()
	d.i.random.count()
	is.NotError(t, d.o.c.AddCountingRandomblob())
	for _, lim := range []string{"", " limit 1"} {
		q := "select max(v)||hex(randomblob(1)) as m from t group by g order by max(v)||hex(randomblob(1)),m,g" + lim
		got := d.i.query(q)
		want := d.o.runAsWritten(t, q)
		is.Equal(t, want.err, got.err, q+got.message)
		is.EqualSlice(t, want.rows, got.rows, q)
		draws, _ := d.i.random.drawn()
		oracle, _ := d.o.c.TestRandomDrawn()
		is.Equal(t, oracle, draws, q)
	}
}

func TestEngine_groupExpression(t *testing.T) {
	d := newDuo(t, 0, "create table t(k int primary key,g int,v text,b blob) strict, without rowid", "create index rev on t(k desc,g)",
		"insert into t values(1,1,'Ab',x'00')", "insert into t values(2,1,'AB',x'00')", "insert into t values(3,3,'ab',x'')", "insert into t values(4,null,null,null)", "insert into t values(5,null,null,null)")
	for _, path := range []engine.Path{{Full: true}, {Primary: true}, {Index: "rev"}, {Index: "rev", Sort: true}} {
		for _, back := range []bool{false, true} {
			path.Forward, path.Backward = !back, back
			d.i.e.SetPath(path)
			for _, q := range []string{
				"select g/2,count(*) from t group by g/2 order by g/2",
				"select g/2 as a,count(*) from t group by g/2 order by a desc limit 2",
				"select g/2+sum(k) from t group by g/2 having g/2+sum(k)>1 order by sum(k),g/2",
				"select g/2,b,count(*) from t group by g/2,b order by b desc,g/2",
				"select lower(v),count(*) from t group by LOWER(v) order by lower(v)",
				"select v||'!',count(*) from t group by v||'!' order by v||'!'",
				"select strftime(v,'now'),count(*) from t group by strftime(v,'now') order by strftime(v,'now')",
				"select count(*) from t group by g/2,b order by b,g/2",
				"select count(*) from t group by g/2,b order by b desc,count(*) desc,g/2",
				"select g>1 as a,count(*) from t group by g>1 order by a",
				"select g is null,count(*) from t group by g is null order by g is null",
				"select g in (1,2),count(*) from t group by g in (1,2) order by g in (1,2)",
				"select hex(b),count(*) from t group by hex(b) order by count(*) desc,hex(b) limit 2",
			} {
				got := d.i.query(q)
				want := d.o.runAsWritten(t, q)
				is.Equal(t, "", want.err, q)
				is.Equal(t, "", got.err, q+got.message)
				is.EqualSlice(t, want.rows, got.rows, q)
			}
		}
	}
}

func TestEngine_groupExpressionOrder(t *testing.T) {
	d := newDuo(t, 0, "create table t(k int primary key,g int,v int,r real,i int) strict, without rowid", "create index rev on t(g desc,k desc)")
	ints := []any{int64(math.MaxInt64), int64(1), int64(-1), nil, nil, nil}
	for j, r := range []float64{-1e100, -2e10, 1, .3, .1, 1e100} {
		for g := range 2 {
			d.run("insert into t values(?,?,?,?,?)", int64(j*2+g), int64(g), int64(j-2), r, ints[j]).ok()
		}
	}
	for _, path := range []engine.Path{{Full: true}, {Primary: true}, {Index: "rev"}, {Index: "rev", Sort: true}} {
		for _, back := range []bool{false, true} {
			path.Forward, path.Backward = !back, back
			d.i.e.SetPath(path)
			inputs := "k"
			if path.Index != "" {
				inputs = "g desc,k desc"
			}
			tie := "g+1"
			if back {
				tie += " desc"
			}
			for _, tc := range []struct{ list, order, oracle string }{
				{"sum(r),avg(r),min(v*0.0),max(v*0.0)", "", tie + ",v*0.0"},
				{"sum(i)", " order by g+1,v*0.0", "g+1,v*0.0"},
				{"count(*)", " order by count(*)", "count(*)," + tie + ",v*0.0"},
				{"max(k)", " order by max(k),z,g+1", "max(k),z,g+1"},
				{"max(k),v*0.0,(v*0.0)*2.0", " order by g+1,v*0.0", "g+1,v*0.0"},
			} {
				head := "select g+1,v*0.0 as z," + tc.list + " from "
				group := " group by g+1,v*0.0"
				src := head + "t" + group + tc.order
				got := d.i.query(src)
				want := d.o.runAsWritten(t, head+"(select * from t order by "+inputs+" limit -1)"+group+" order by "+tc.oracle)
				msg := fmt.Sprint(src, " via ", path)
				is.True(t, want.err == "" || want.err == "1/1: integer overflow", msg)
				is.Equal(t, want.err, got.err, msg+got.message)
				is.EqualSlice(t, want.rows, got.rows, msg)
				is.Equal(t, path.Index, got.access.Index, msg)
				is.True(t, !got.access.Backward, msg)
			}
		}
	}
}

func TestEngine_groupExpressionParameters(t *testing.T) {
	d := newDuo(t, 0, "create table t(k int primary key) strict, without rowid", "insert into t values(1)", "insert into t values(2)")
	d.run("select count(*) from t where k>? group by k/? having count(*)>?", int64(0), int64(3), int64(1)).ok()
	d.run("select k from t where k=(select count(*) from t group by k/?)", int64(3)).ok()
}

func TestEngine_groupExpressionErrors(t *testing.T) {
	d := newDuo(t, 0, "create table t(k int primary key,g int) strict, without rowid", "insert into t values(1,1)", "insert into t values(2,0)", "insert into t values(3,0)")
	for _, tc := range []struct {
		q    string
		kind error
	}{
		{"select count(*) from t group by 1/(k-1)", expr.ErrDivisionByZero},
		{"select count(*) from t group by 1/g", expr.ErrDivisionByZero},
		{"select count(*) from t group by 1/(k-3)", expr.ErrDivisionByZero},
		{"select sum(1/(k-1)) from t group by k+9223372036854775806", expr.ErrOverflow},
		{"select count(*) from t group by 1/g,k+9223372036854775806", expr.ErrDivisionByZero},
		{"select count(*) from t group by k+9223372036854775806,1/g", expr.ErrOverflow},
		{"select count(*) from t where 1/g>0 group by k+9223372036854775806", expr.ErrDivisionByZero},
		{"select sum(1/g) from t group by g+1 having count(*)>10", expr.ErrDivisionByZero},
	} {
		got := d.i.query(tc.q)
		is.Equal(t, evaluationError, got.err, tc.q+got.message)
		is.Error(t, tc.kind, got.eval)
		is.Equal(t, 0, len(got.before), tc.q)
	}
	for _, q := range []string{
		"select sum(1/g) from t group by g+1 having g+1>1",
		"select count(*) from t group by g+1,1/g having g+1>1",
		"select count(*) from t where g>0 group by 1/g",
		"select count(*) from t group by 1/g order by 1/g limit 0",
		"select count(*) from t group by missing+1",
		"select k from t where k=(select count(*) from t group by a+1,b+1 order by b+1)",
		"select count(*) from t group by g+1 having sum(missing)>0",
	} {
		got, want := d.i.query(q), d.o.runAsWritten(t, q)
		is.Equal(t, want.err, got.err, q+got.message)
		is.EqualSlice(t, want.rows, got.rows, q)
	}
	for _, q := range []string{
		"select g+1.0 from t group by g+1.00",
		"select count(*) from t group by g+1.0 having g+1.00>1.0",
		"select count(*) from t group by g+1.0 order by g+1.00",
		"select count(*) from t group by randomblob(k)",
		"select count(*) from t group by hex(randomblob(k))",
		"select g+1 as a from t group by a+1",
		"select count(*) from t group by g+1,g+1",
		"select count(*) from t group by g+1,k order by k limit 0",
		"select count(*) from t group by g+1 order by sum(k)+g+1 limit 1",
	} {
		is.Equal(t, "not supported", d.i.query(q).err, q)
	}
}

func TestEngine_groupExpressionScalar(t *testing.T) {
	d := newDuo(t, 0, "create table t(k int primary key,g int) strict, without rowid", "insert into t values(1,1)", "insert into t values(2,2)")
	is.NotError(t, d.i.c.Begin(t.Context()))
	d.run("insert into t values(3,2)").ok()
	const sub = "(select g+0 as a from t group by g+0 order by count(*) desc,a limit 1)"
	for _, q := range []string{
		"select k from t where k=" + sub,
		"select k from t where k=(select g+0 from t group by g+0 having count(*)>1 order by g+0)",
		"select k from t where k=(select g+0 from t group by g+0 order by g+0 limit 0)",
		"update t set g=1 where k=" + sub,
		"delete from t where k=" + sub,
		"select k,g from t order by k",
	} {
		d.run(q).ok()
	}
	is.NotError(t, d.i.c.Rollback(t.Context()))
}

func TestEngine_groupExpressionExtremum(t *testing.T) {
	d := newDuo(t, 0, "create table t(k int primary key,v int) strict, without rowid", "insert into t values(1,-1)", "insert into t values(2,1)")
	for _, q := range []string{
		"select (v*0.0)*2 from t group by v*0.0 having min(k)>0 order by max(k)",
		"select (v*0.0)*2,min(k+1.00),max(k) from t group by v*0.0 having min(k+1.0)>0.0",
		"select (v*0.0)*2,min(k+1.0),max(k) from t group by v*0.0 having min(k+1.0)>0.0",
		"select v*0.0,v*0.0,max(k) from t group by v*0.0",
		"select v*0.0,v*0.0,max(k) from t group by 1",
		"select v*0.0,v*0.0,v*0.0,max(k) from t group by 2",
		"select v*0.0,v*0.0 as z,v*0.0,max(k) from t group by z",
		"select v*0.0,v*0.0,max(k) from t group by k/9,1",
		"select v*0.0,v*0.0,max(k) from t group by 1 order by 2",
		"select v*0.0,v*0.0,max(k) from t group by 1 order by max(k), 2",
		"select v*0.0,max(k) from t group by v*0.0 order by max(k),v*0.0",
		"select (v*0.0)*2,max(null) from t group by v*0.0",
		"select v*0.0,v*0.0,min(k),max(k),min(t.k) from t group by v*0.0",
		"select v*0.0,v*0.0,min(t.k),max(k) from t group by 1 having min(k)>0",
		"select (v*0.0)*2,(v*0.0)*2,max(k) from t group by (v*0.0)*2,v*0.0",
		"select x.v*0.0,x.v*0.0,min(y.v),max(x.k),min(y.v),count(*) from t x join t y on y.k=x.k group by x.v*0.0",
	} {
		d.run(q).ok()
	}
}

func TestEngine_groupExpressionWide(t *testing.T) {
	d := newDuo(t, 0, "create table t(k int primary key) strict, without rowid", "insert into t values(1)")
	keys := make([]string, 1000)
	for i := range keys {
		keys[i] = fmt.Sprintf("k+%d", i)
	}
	const prefix = "select count(*) from t group by "
	d.run(prefix + strings.Join(keys[:999], ",")).ok()
	is.Equal(t, "not supported", d.i.query(prefix+strings.Join(keys, ",")).err)
}

func TestEngine_groupExpressionRecord(t *testing.T) {
	d := newDuo(t, 1000, "create table t(k int primary key,v text) strict, without rowid")
	d.run("insert into t values(1,?)", strings.Repeat("x", 900)).ok()
	for _, q := range []string{
		"select lower(v) from t group by lower(v)",
		"select count(*) from t group by lower(v)",
		"select count(*) from t group by lower(v) having lower(v)>'a'",
		"select count(*) from t group by lower(v) order by lower(v)",
		"select k from t where k=(select count(*) from t group by lower(v) order by lower(v))",
		"select k from t where v=(select min(v) from t group by v,k order by k,v)",
		"select count(v) from t group by lower(v)",
		"select count(*) from t group by lower(v) having min(v)>'a'",
		"select min(v),max(v) from t group by k/2,k order by k,k/2",
		"select min(v),max(v) from t group by k/2,k order by k,k/2 limit 1",
	} {
		got, want := d.i.query(q), d.o.runAsWritten(t, q)
		if got.err != want.err {
			t.Errorf("%s: want %q got %q", q, want.err, got.err)
		}
	}
	// SQLite can omit a matching order or sort again, depending on the access.
	for _, q := range []string{
		"select k from t where v=(select min(v) from t group by v,k order by v,k)",
		"select k from t where v=(select min(v) from t group by k,v order by k,v)",
	} {
		is.Equal(t, "not supported", d.i.query(q).err, q)
	}
	d.run("update t set v=v where k=(select count(*) from t group by lower(v) order by lower(v))").is("18/18: string or blob too big")
	d.run("update t set v=v").ok()
	d.run("delete from t where v<>(select min(v) from t group by v,k order by v)").is("18/18: string or blob too big")

	d.run("update t set v=?", strings.Repeat("x", 990)).ok()
	d.run("select k from t where v=(select min(v)||'xxxxxxxxx' from t group by k/2,k order by k,k/2)").is("18/18: string or blob too big")
	// The sequence field of SQLite's implicit LIMIT 1 takes the last byte.
	d.run("select k from t where v=(select min(v)||'xxxx' from t group by k/2,k order by k,k/2)").ok()
	d.run("select k from t where v=(select min(v)||'xxxxx' from t group by k/2,k order by k,k/2)").is("18/18: string or blob too big")

	// SQLite can reuse a lookaside buffer to build a record larger
	// than this test limit. A different allocator can give SQLITE_TOOBIG.
	d.run("update t set v=?", strings.Repeat("x", 550)).ok()
	is.Equal(t, "not supported", d.i.query("select lower(v) from t group by lower(v)").err)
}
