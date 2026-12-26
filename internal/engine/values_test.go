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
	"time"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/sim"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
	"maragu.dev/s4ql/internal/store/simstore"
)

// computedSetUp has a column of each type that an expression of VALUES gives, and defaults, two of
// which are expressions.
var computedSetUp = []string{
	"create table t (k int primary key, n int, r real, s text, b blob, at text default current_timestamp, m int not null default (2 + 3)) strict, without rowid",
	"insert into t (k, n, s) values (1, 10, 'a'), (2, 20, 'b')",
}

func TestEngine_valuesExpressions(t *testing.T) {
	t.Run("should store the value of each kind of expression as SQLite does, on the core and in memory, and replay", func(t *testing.T) {
		steps := []rowsStep{
			{"insert into t (k, n, r, s, b) values (2 + 1, -(4 * 5), 1.5 / 2, 'a' || 'b' || lower('C'), randomblob(2)) returning k, n, r, s", nil, `3,-20,real 0.75,"abc"; 1`},
			{"insert into t (k, s, b) values (4, hex('x') || '-' || hex(x'0a'), randomblob(1 + 1)) returning k, s", nil, `4,"78-0A"; 1`},
			{"insert into t (k, s) values (5, current_timestamp), (6, current_date), (7, current_time), (8, datetime()), (9, strftime('%Y-%m-%dT%H:%M:%fZ')) returning s, at", nil,
				`"2026-12-03 12:34:56","2026-12-03 12:34:56" "2026-12-03","2026-12-03 12:34:56" "12:34:56","2026-12-03 12:34:56" "2026-12-03 12:34:56","2026-12-03 12:34:56" "2026-12-03T12:34:56.789Z","2026-12-03 12:34:56"; 5`},
			// Parameters are numbered in the order of the text, through every row and clause.
			{"insert into t (s, k, n) values ('m_' || ?, ?, ? * 2), (lower(?), ? + 1, -?) returning k, n, s", []any{"x", int64(10), int64(4), "ABC", int64(10), int64(7)}, `10,8,"m_x" 11,-7,"abc"; 2`},
			{"insert into t (k, n) values (? + 1, ?), (12, ? + 1) on conflict (k) do update set n = excluded.n + ? where n <> ? returning k, n", []any{int64(10), int64(1), int64(2), int64(100), int64(5)}, "11,101 12,3; 2"},
			// NULL, of an argument and of strftime, which is no default.
			{"insert into t (k, n, r, s, at) values (13, ? + 1, null, strftime('%Q'), lower(?)) returning n, s, at", []any{nil, nil}, "null,null,null; 1"},
			{"insert into t (k, m) values (14, ? + 1)", []any{nil}, "19/1299: NOT NULL constraint failed: t.m; 0"},
			{"insert into t (k) values (? + 1)", []any{nil}, "19/1299: NOT NULL constraint failed: t.k; 0"},
			// A row of literals among rows with expressions.
			{"insert into t (k, n) values (15, 1), (15 + 1, 2), (17, 3), (9 + 9, 4) returning k", nil, "15 16 17 18; 4"},
		}
		for _, memory := range []bool{false, true} {
			i := newInstance(t, forward())
			if memory {
				i = newMemoryInstance(t)
				i.e.SetPath(engine.Path{Forward: true})
			}
			o := newOracle(t)
			checkRowsSteps(t, i, o, computedSetUp, steps)
			if memory {
				continue
			}
			want := i.state()
			for _, empty := range []bool{true, false} {
				// The log has the values, so a replay computes nothing, at another time too.
				i.clock.set(time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC))
				drawn, _ := i.random.drawn()
				i.restart(empty, forward())
				is.Equal(t, want, i.state(), "after a replay")
				after, _ := i.random.drawn()
				is.Equal(t, drawn, after)
			}
		}
	})

	t.Run("should log the values and the text of the statement, and no expression", func(t *testing.T) {
		d := newDuo(t, 0, computedSetUp...)
		const src = "insert into t (k, s) values (1 + 2, 'm_' || current_date)"
		d.run(src).ok()
		commits := readLog(d.i.store)
		last := commits[len(commits)-1]
		is.Equal(t, 1, len(last.changes))
		rows := last.changes[0].GetUpsertRows().GetRows()
		is.Equal(t, 1, len(rows))
		is.Equal(t, int64(3), rows[0].GetValues()[0].GetInteger())
		is.Equal(t, "m_2026-12-03", rows[0].GetValues()[3].GetText())
	})

	t.Run("should read the clock once for the rows, their defaults, and DO UPDATE", func(t *testing.T) {
		i := newInstance(t, forward())
		is.Equal(t, "", i.exec("create table c (k int primary key, a text, b text default (strftime('%f')), c real default (julianday()), d real) strict, without rowid").err)
		i.clock.tick(time.Second)
		reads := i.clock.count()
		a := i.query("insert into c (k, a, d) values (1, strftime('%f'), julianday()), (2, strftime('%f'), julianday()), (1, 'x', julianday()) " +
			"on conflict (k) do update set a = excluded.b || strftime('%f') returning a, b, c, d")
		is.Equal(t, "", a.err)
		is.Equal(t, 3, len(a.rows))
		is.Equal(t, a.rows[0], a.rows[1])
		is.Equal(t, reads+1, i.clock.count())
	})

	t.Run("should draw a value for each row and each place", func(t *testing.T) {
		i := newInstance(t, forward())
		is.Equal(t, "", i.exec("create table b (k int primary key, a blob, b blob, c blob default (randomblob(8))) strict, without rowid").err)
		i.random.count()
		is.Equal(t, "", i.exec("insert into b (k, a, b) values (1, randomblob(8), randomblob(8)), (2, randomblob(8), randomblob(8)), (3, randomblob(8), randomblob(8))").err)
		a := i.query("select a, b, c from b")
		seen := map[string]bool{}
		for _, row := range a.rows {
			for _, v := range strings.Split(row, ",") {
				seen[v] = true
			}
		}
		is.Equal(t, 9, len(seen), fmt.Sprint(a.rows))
	})

	t.Run("should read the clock once for the rows, their defaults, and RETURNING, and draw for each place of both", func(t *testing.T) {
		i := newInstance(t, forward())
		is.Equal(t, "", i.exec("create table c (k int primary key, a text, b text default (strftime('%f')), r blob, d blob default (randomblob(8))) strict, without rowid").err)
		i.clock.tick(time.Second)
		i.random.count()
		reads := i.clock.count()
		drawn, _ := i.random.drawn()
		a := i.query("insert into c (k, a, r) values (1, strftime('%f'), randomblob(8)), (2, strftime('%f'), randomblob(8)) returning a = b, b = strftime('%f'), r, d, randomblob(8)")
		is.Equal(t, "", a.err)
		is.Equal(t, reads+1, i.clock.count())
		after, _ := i.random.drawn()
		is.Equal(t, drawn+6, after)
		seen := map[string]bool{}
		for _, row := range a.rows {
			values := strings.Split(row, ",")
			is.EqualSlice(t, []string{"1", "1"}, values[:2])
			for _, v := range values[2:] {
				seen[v] = true
			}
		}
		is.Equal(t, 6, len(seen), fmt.Sprint(a.rows))
	})

	t.Run("should compute the rows of VALUES before any row is written, and so before RETURNING of the first, but for the parts of RETURNING that come before the first row", func(t *testing.T) {
		long := strings.Repeat("y", 600)
		// raise is a division in SQLite that fails with the tag where s4ql's does.
		raise := func(tag, dividend, divisor string) string {
			return fmt.Sprintf("case when %[3]v = 0 then json_extract('{}', '%[1]v') else %[2]v / %[3]v end", tag, dividend, divisor)
		}
		second, returned := raise("second", "6", "?1"), raise("returned", "12", "n")
		const division = "s4ql: division by zero in / (at offset %v)"
		for _, c := range []struct {
			src, oracle string
			args        []any
			// at is the place of the division that fails, or "" for SQLite's string or blob too big.
			at, tag, failed string
		}{
			{"insert into t (k, n) values (5, 0), (6, 6 / ?) returning 12 / n", "insert into t (k, n) values (5, 0), (6, " + second + ") returning " + returned, []any{int64(0)}, "6 / ?", "second", "2"},
			{"insert into t (k, n) values (1, 0), (6, 6 / ?) returning 12 / n", "insert into t (k, n) values (1, 0), (6, " + second + ") returning " + returned, []any{int64(0)}, "6 / ?", "second", "2"},
			{"insert into t (k, n) values (5, 0), (6, 6 / ?) on conflict (k) do nothing returning 12 / n", "insert into t (k, n) values (5, 0), (6, " + second + ") on conflict (k) do nothing returning " + returned, []any{int64(0)}, "6 / ?", "second", "2"},
			{"insert into t (k, n) values (5, 1), (6, 6 / ?) returning lower(? || ?)", "insert into t (k, n) values (5, 1), (6, " + second + ") returning lower(?2 || ?3)", []any{int64(0), long, long}, "6 / ?", "second", "2"},
			{"insert into t (k, n) values (5, 1), (6, 6 / ?) returning ? || ?", "insert into t (k, n) values (5, 1), (6, " + second + ") returning ?2 || ?3", []any{int64(0), long, long}, "", "", ""},
			{"insert into t (k, n) values (5, 1 - ?), (1, 2) returning 12 / n", "insert into t (k, n) values (5, 1 - ?1), (1, 2) returning " + returned, []any{int64(1)}, "12 / n", "returned", "1"},
			{"insert into t (k, n) values (5, 1 - ?), (6, ? + 1) returning 12 / n", "insert into t (k, n) values (5, 1 - ?1), (6, ?2 + 1) returning " + returned, []any{int64(1), nil}, "12 / n", "returned", "1"},
		} {
			d := newDuo(t, 1000, "create table t (k int primary key, n int not null) strict, without rowid", "insert into t (k, n) values (1, 5)")
			before := d.same()
			d.i.events.keep(true)
			got := d.i.queryValues(c.src, values(c.args))
			event := d.i.events.keep(false)
			want := d.o.run(t, c.oracle, c.args...)
			if c.at == "" {
				is.Equal(t, tooBig, got.err, c.src)
				is.Equal(t, tooBig, want.err, c.oracle)
			} else {
				is.True(t, got.eval != nil, c.src)
				is.Equal(t, fmt.Sprintf(division, strings.Index(c.src, c.at)), got.eval.Error(), c.src)
				is.True(t, strings.Contains(want.err, "'"+c.tag+"'"), want.err)
			}
			is.Equal(t, c.failed, event["statement.insert.failed_row"], c.src)
			is.Equal(t, before, d.same())
		}
	})

	t.Run("should give excluded the computed value", func(t *testing.T) {
		checkRowsSteps(t, newInstance(t, forward()), newOracle(t), computedSetUp, []rowsStep{
			{"insert into t (k, n, s) values (0 + 1, 2 * 3, lower('X') || 'y') on conflict (k) do update set n = n + excluded.n, s = excluded.s || s returning n, s", nil, `16,"xya"; 1`},
			{"insert into t (k, n) values (4, 1), (2 + 2, 2), (5 - 1, 3) on conflict (k) do update set n = n * 10 + excluded.n where excluded.n > 1 returning k, n", nil, "4,1 4,12 4,123; 3"},
			{"insert into t (k, n) values (4 * 1, 9), (5, 9) on conflict (k) do nothing returning k", nil, "5; 1"},
		})
	})

	t.Run("should give SQLite's errors of the names, the numbers of values, and the constraints, in SQLite's order", func(t *testing.T) {
		checkRowsSteps(t, newInstance(t, forward()), newOracle(t), computedSetUp, []rowsStep{
			{"insert into t (k, n) values (3, n)", nil, "1/1: no such column: n; 2"},
			{"insert into t (k, n) values (3, t.n)", nil, "1/1: no such column: t.n; 2"},
			{"insert into t (k, n) values (3, excluded.n + 1) on conflict (k) do nothing", nil, "1/1: no such column: excluded.n; 2"},
			{`insert into t (k, s) values (3, "a")`, nil, `1/1: no such column: "a" - should this be a string literal in single-quotes?; 2`},
			{"insert into t (k, n) values (3, 1 + a), (b, c + d)", nil, "1/1: no such column: b; 2"},
			{"insert into t (k, z) values (3, a)", nil, "1/1: table t has no column named z; 2"},
			{"insert into nope values (a)", nil, "1/1: no such table: nope; 2"},
			{"insert into t (k, n) values (3, 1, a)", nil, "1/1: no such column: a; 2"},
			{"insert into t (k, n) values (3, 1 + 1, 2)", nil, "1/1: 3 values for 2 columns; 2"},
			{"insert into t (k, n) values (3, a) on conflict (z) do nothing returning y", nil, "1/1: no such column: a; 2"},
			{"insert into nope values (1 + 1), (2, 3)", nil, "1/1: all VALUES must have the same number of terms; 2"},
			{"insert into nope values (randomblob(1)), (2, 3)", nil, "1/1: no such table: nope; 2"},
			{"insert into t (k, b) values (3, randomblob(1)), (4)", nil, "1/1: all VALUES must have the same number of terms; 2"},
			{"insert into t (k, n) values (3 + 1, 1), (2 - 1, 2)", nil, "19/1555: UNIQUE constraint failed: t.k; 0"},
			{"insert into t (k, m) values (3 + 1, 1), (5, ? + 1), (1, 1)", []any{nil}, "19/1299: NOT NULL constraint failed: t.m; 0"},
			{"begin read only", nil, ""},
			{"insert into t (k, n) values (8 + 1, 9223372036854775807 + 1)", nil, "8/8: attempt to write a readonly database; 0"},
			{"insert into t (k, n) values (8 + 1, a)", nil, "1/1: no such column: a; 0"},
			{"rollback", nil, ""},
		})
	})

	t.Run("should fail the statement with the evaluation error of a row, after the errors of the rows before it, and keep no row, in a transaction too", func(t *testing.T) {
		for _, c := range []struct {
			src, want string
			args      []any
		}{
			{"insert into t (k, n) values (3, 9223372036854775807 + 1)", "s4ql: integer overflow in + (at offset 32)", nil},
			{"insert into t (k, n) values (3, 3), (4, 9223372036854775807 + ?), (5, 5)", "s4ql: integer overflow in + (at offset 40)", []any{int64(1)}},
			{"insert into t (k, n) values (3, 3), (4, 9223372036854775807 + 1), (1, 5)", "s4ql: integer overflow in + (at offset 40)", nil},
			{"insert into t (k, n) values (1, 3), (4, 9223372036854775807 + 1)", "UNIQUE constraint failed: t.k", nil},
			{"insert into t (k, m) values (3, null), (4, 9223372036854775807 + 1)", "NOT NULL constraint failed: t.m", nil},
			// SQLite computes every row before it writes the first where the insert returns its rows.
			{"insert into t (k, n) values (1, 3), (4, 9223372036854775807 + 1) returning k", "s4ql: integer overflow in + (at offset 40)", nil},
			{"insert into t (k, n) values (1, 9223372036854775807 + 1), (4, 9223372036854775807 * 2)", "s4ql: integer overflow in + (at offset 32)", nil},
			{"insert into t (k, n) values (9223372036854775807 * 2, 9223372036854775807 + 1)", "s4ql: integer overflow in * (at offset 29)", nil},
			// The values come before the defaults, and before what DO UPDATE computes.
			{"insert into t (k, n) values (1, 9223372036854775807 + 1) on conflict (k) do update set n = 9223372036854775807 * 2", "s4ql: integer overflow in + (at offset 32)", nil},
			{"insert into t (k, n) values (3, 3), (3, 9223372036854775807 + 1) on conflict (k) do nothing", "s4ql: integer overflow in + (at offset 40)", nil},
			{"insert into t (k, n) values (3, ? / ?)", "s4ql: division by zero in / (at offset 32)", []any{int64(1), int64(0)}},
			// A refusal of any row comes before the evaluation of every one.
			{"insert into t (k, n) values (3, 9223372036854775807 + 1), (4, 'a' || 'b')", "s4ql: not supported: an expression of type text for the column t.n of type INT", nil},
			{"insert into t (k, n) values (1, 1), (4, 1.5 * 2)", "s4ql: not supported: an expression of type real for the column t.n of type INT", nil},
			{"insert into t (k, n) values (1, 1), (4, ? + 1)", "s4ql: not supported: an expression of type real for the column t.n of type INT", []any{1.5}},
			{"insert into t (k, s) values (1, 'a'), (4, lower(?))", "s4ql: not supported: argument 1 in a call of lower, which is an integer (at offset 48)", []any{int64(1)}},
			{"insert into t (k, r) values (3, 1 + 1)", "s4ql: not supported: an expression of type integer for the column t.r of type REAL", nil},
		} {
			for _, tx := range []bool{false, true} {
				d := newDuo(t, 0, computedSetUp...)
				if tx {
					is.NotError(t, d.i.c.Begin(t.Context()))
					is.Equal(t, "", d.i.exec("insert into t (k) values (100)").err)
				}
				before := d.i.query("select * from t order by k").rows
				a := d.i.execValues(c.src, values(c.args))
				if strings.Contains(c.src, "returning") {
					a = d.i.queryValues(c.src, values(c.args))
				}
				got := a.message
				if got == "" {
					_, got, _ = strings.Cut(a.err, ": ")
				}
				is.Equal(t, c.want, got, c.src)
				is.EqualSlice(t, before, d.i.query("select * from t order by k").rows, c.src)
				if !tx {
					continue
				}
				is.Equal(t, "", d.i.exec("insert into t (k, n) values (200, 1 + 1)").err)
				is.NotError(t, d.i.c.Commit(t.Context()))
				is.Equal(t, len(before)+1, len(d.i.query("select k from t").rows), c.src)
			}
		}
	})

	t.Run("should give string or blob too big for a value that is too long where SQLite does", func(t *testing.T) {
		const limit = 1000
		long := strings.Repeat("x", 600)
		literal := "'" + strings.Repeat("y", 1001) + "'"
		steps := []struct {
			src  string
			args []any
			want string
		}{
			{"insert into t (k, s) values (3, ? || ?)", []any{long, long}, "18/18: string or blob too big"},
			{"insert into t (k, s) values (3, 'a'), (4, ? || ?)", []any{long, long}, "18/18: string or blob too big"},
			{"insert into t (k, s) values (1, 'a'), (4, ? || ?)", []any{long, long}, "19/1555: UNIQUE constraint failed: t.k"},
			{"insert into t (k, s) values (1, 'a'), (4, hex(?))", []any{long}, "19/1555: UNIQUE constraint failed: t.k"},
			{"insert into t (k, s) values (1, 'a'), (4, hex(randomblob(501)))", nil, "19/1555: UNIQUE constraint failed: t.k"},
			{"insert into t (k, b) values (1, x'00'), (4, randomblob(1001))", nil, "19/1555: UNIQUE constraint failed: t.k"},
			{"insert into t (k, s) values (1, ? || ?)", []any{long, long}, "18/18: string or blob too big"},
			// A literal in an expression is measured where its row is built, and an argument when it is bound.
			{"insert into t (k, s) values (1, 'a'), (4, lower(" + literal + "))", nil, "19/1555: UNIQUE constraint failed: t.k"},
			{"insert into t (k, s) values (3, 'a'), (4, lower(" + literal + "))", nil, "18/18: string or blob too big"},
			// After an insert that sets the count of changes to 1, which the error sets to 0.
			{"insert into t (k, s) values (5, 'a')", nil, ""},
			{"insert into t (k, s) values (6, lower(" + literal + "))", nil, "18/18: string or blob too big"},
			{"insert into t (k, s) values (6, 'a')", nil, ""},
			{"insert into t (k, s) values (7, lower(" + literal + ")), (8, 'a')", nil, "18/18: string or blob too big"},
			{"insert into t (k, s) values (1, 'a'), (4, lower(?))", []any{strings.Repeat("y", 1001)}, "18/18: string or blob too big"},
			// The record of the row, of values that fit alone.
			{"insert into t (k, s, b) values (1, lower(?), randomblob(600))", []any{long}, "18/18: string or blob too big"},
			{"insert into t (k, s, b) values (3, lower(?), randomblob(100))", []any{long}, ""},
		}
		d := newDuo(t, limit, computedSetUp...)
		for _, s := range steps {
			d.run(s.src, s.args...).is(s.want)
		}
		d.same()
		// With RETURNING, SQLite computes and measures every row before it writes the first.
		for _, s := range steps {
			if strings.HasPrefix(s.want, "19/") {
				want := d.o.run(t, s.src+" returning k", oracleArgs(s.args)...)
				is.Equal(t, "18/18: string or blob too big", want.err, s.src)
				is.Equal(t, want.String(), d.i.queryValues(s.src+" returning k", values(s.args)).String(), s.src)
			}
		}
		d.same()
	})

	t.Run("should store what the SET of an update stores for the same expression, or refuse it with the same message", func(t *testing.T) {
		expressions := []string{"1 + 1", "1.5 + 1", "2 * 3 - 4", "7 / 2", "7.0 / 2", "-(3)", "-9223372036854775808 - 1", "'a' || 'B'", "lower('ÆB')", "hex('ab')", "hex(x'ff')", "randomblob(3)",
			"hex(randomblob(2))", "strftime('%s')", "strftime('%Q')", "date()", "time()", "datetime()", "unixepoch()", "julianday()", "unixepoch() - 86400", "date() || 'T' || time()",
			"? + 1", "? || 'x'", "lower(?)", "-?", "hex(?)", "? * ?", "randomblob(?)", "strftime(?)"}
		arguments := []any{nil, int64(3), int64(math.MinInt64), 2.5, "a%Y", []byte{1, 2}}
		cases, ran, refused, failed := 0, 0, 0, 0
		for _, column := range []string{"n", "r", "s", "b"} {
			for _, e := range expressions {
				t.Run(e+" for "+column, func(t *testing.T) {
					cases++
					for _, argument := range arguments {
						n := strings.Count(e, "?")
						args := slices.Repeat([]any{argument}, n)
						set, insert := newInstance(t, forward()), newInstance(t, forward())
						for _, i := range []*instance{set, insert} {
							is.Equal(t, "", i.exec("create table t (k int primary key, n int, r real, s text, b blob) strict, without rowid").err)
						}
						is.Equal(t, "", set.exec("insert into t (k) values (1)").err)
						want := set.execValues("update t set "+column+" = "+e+" where k = 1", values(args))
						got := insert.execValues("insert into t (k, "+column+") values (1, "+e+")", values(args))
						message := func(a answer) string {
							m, _, _ := strings.Cut(a.message, " (at offset ")
							if a.err == "not supported" {
								// VALUES names a rewrite, and SET not always.
								m, _, _ = strings.Cut(m, "; ")
							}
							return a.err + " " + m
						}
						is.Equal(t, message(want), message(got), fmt.Sprint(e, " for ", column, " with ", argument))
						switch want.err {
						case "":
							is.Equal(t, set.state(), insert.state(), e)
							ran++
						case evaluationError:
							failed++
						default:
							refused++
						}
						if n == 0 {
							break
						}
					}
				})
			}
		}
		// A run of single cases counts less.
		is.True(t, cases < 4*len(expressions) || ran > 40 && refused > 100 && failed > 2, fmt.Sprint(ran, " ran, ", refused, " refused, ", failed, " failed"))
	})

	t.Run("should insert in a transaction as SQLite does, with the time of each statement, and commit and roll back", func(t *testing.T) {
		for _, commit := range []bool{true, false} {
			i := newInstance(t, forward())
			p := newPair(t, i, nil)
			step := func(src string, args ...any) {
				t.Helper()
				if failure := p.step(stmttest.Call{Src: src, Args: args, Query: strings.Contains(src, "returning") || strings.HasPrefix(src, "select"), Supported: true}); failure != "" {
					t.Fatal(failure)
				}
			}
			for _, src := range computedSetUp {
				step(src)
			}
			p.beginTx(false)
			step("insert into t (k, n, s) values (3, 1 + 2, current_timestamp), (4, ?, 'a' || ?)", int64(4), "b")
			step("insert into t (k, n) values (5, 5), (2 - 1, 6)")
			step("insert into t (k, n) values (5, 5 * 5) returning *")
			step("select * from t")
			p.endTx(commit)
			is.Equal(t, p.o.state(t), i.state())
			i.restart(true, forward())
			is.Equal(t, p.o.state(t), i.state())
		}
	})

	t.Run("should measure the record of a row before it holds its values, with RETURNING", func(t *testing.T) {
		i := &instance{t: t, host: sim.NewFree(sim.Buggify{}), dir: t.TempDir(), limit: 1000, spoolLimit: 1100}
		i.store = simstore.New(i.host, simstore.Options{})
		i.open(true, forward())
		t.Cleanup(func() {
			i.close()
			is.NotError(t, i.c.Close(context.WithoutCancel(t.Context())))
		})
		is.Equal(t, "", i.exec(computedSetUp[0]).err)
		is.Equal(t, tooBig, i.query("insert into t (k, s, b) values (10, 'a', null), (11, hex(randomblob(300)), randomblob(600)) returning k").err)
	})

	t.Run("should close what it holds where the random bytes of a later row panic", func(t *testing.T) {
		i := newInstance(t, forward())
		is.Equal(t, "", i.exec(computedSetUp[0]).err)
		var held *core.ReadSpool
		i.e.SetReturningMemory(0)
		i.e.WatchReturning(func(s *core.ReadSpool) { held = s })
		drawn, _ := i.random.drawn()
		i.random.panics = drawn + 3
		func() {
			defer func() { is.True(t, recover() != nil) }()
			_, _ = i.c.Exec(t.Context(), "insert into t (k, b) values (1, randomblob(9)), (2, randomblob(9)), (3, randomblob(9)) returning k")
		}()
		is.True(t, held != nil)
		// A closed spool takes no row.
		is.Error(t, core.ErrInvalid, held.Put(t.Context(), nil, nil))
	})

	t.Run("should fail in a read-only transaction as SQLite does, before a literal that is too long, and measure a literal alone when the statement runs", func(t *testing.T) {
		long := "'" + strings.Repeat("x", 1001) + "'"
		for _, readOnly := range []bool{false, true} {
			d := newDuo(t, 1000, computedSetUp...)
			for _, src := range []string{
				"insert into t (k, s) values (8, " + long + ")",
				"insert into t (k, s) values (8, lower(" + long + "))",
				"insert into t (k, s) values (8, lower(" + long + ")), (9, 'a') returning k",
				"insert into t (k, s) values (1, 'a') on conflict (k) do update set s = " + long,
				"update t set s = " + long,
				"update t set n = 1 where s in ('a', " + long + ")",
				"delete from t where s = " + long,
				"delete from t where s = lower(" + long + ")",
				"delete from t where s = (select max(s) || " + long + " from t)",
				// SQLite measures an argument first, when it binds it.
				"insert into t (k, s) values (8, " + long + "), (9, ?)",
				"insert into t (k, s) values (8, lower(" + long + ")), (9, ?)",
				"update t set s = " + long + " where s = ?",
			} {
				var args []any
				if strings.Contains(src, "?") {
					args = append(args, strings.Repeat("x", 1001))
				}
				d.run("update t set n = n where k = 1").ok()
				if readOnly {
					is.NotError(t, d.i.c.BeginReadOnly(t.Context()))
					d.o.run(t, "pragma query_only = 1")
				}
				want, got := d.o.run(t, src, args...), d.i.execValues(src, values(args))
				is.Equal(t, map[bool]string{false: "18/18: string or blob too big", true: "8/8: attempt to write a readonly database"}[readOnly && args == nil], want.err)
				is.Equal(t, want.err, got.err, src)
				changes, _ := d.o.changes(t)
				is.Equal(t, changes, d.i.changes, src)
				if readOnly {
					is.NotError(t, d.i.c.Rollback(t.Context()))
					d.o.run(t, "pragma query_only = 0")
				}
			}
		}
	})

	t.Run("should run a prepared text again with other arguments and at another time", func(t *testing.T) {
		d := newDuo(t, 0, computedSetUp...)
		for n := range int64(4) {
			d.setClock(standing.Add(time.Duration(n) * time.Hour))
			d.run("insert into t (k, n, s) values (? + 10, ? * 2, 'id_' || current_time), (? + 20, 1, lower(?))", n, n, n, fmt.Sprint("N", n)).ok()
		}
		d.same()
	})

	t.Run("should count the values of every row after the first before one is written, with RETURNING, against the spool limit, and hold them in a database above the memory of the rows of RETURNING", func(t *testing.T) {
		// Each row computes about 1000 bytes, of which RETURNING gives none.
		batch := func(n, from int) string {
			var rows []string
			for k := range n {
				rows = append(rows, fmt.Sprintf("(%v + 1, %v * 0.5, 'x' || lower('Y'), randomblob(1000), %v)", from+k, k, k))
			}
			return "insert into t (k, r, s, b, m) values " + strings.Join(rows, ", ")
		}
		i := &instance{t: t, host: sim.NewFree(sim.Buggify{}), dir: t.TempDir(), spoolLimit: 100_000}
		i.store = simstore.New(i.host, simstore.Options{})
		i.open(true, forward())
		t.Cleanup(func() {
			i.close()
			is.NotError(t, i.c.Close(context.WithoutCancel(t.Context())))
		})
		is.Equal(t, "", i.exec(computedSetUp[0]).err)
		o := newOracle(t)
		is.Equal(t, "", o.run(t, computedSetUp[0]).err)
		from := 0
		for _, tx := range []bool{false, true} {
			if tx {
				is.NotError(t, i.c.Begin(t.Context()))
			}
			for _, tail := range []string{" returning k", " on conflict (k) do nothing returning k", " on conflict (k) do update set b = excluded.b returning k"} {
				_, err := i.c.Query(t.Context(), batch(110, from)+tail)
				is.Error(t, core.ErrSpoolLimit, err)
				res, err := i.c.Exec(t.Context(), batch(110, from)+tail)
				is.Error(t, core.ErrSpoolLimit, err)
				is.Equal(t, engine.Result{SetsChanges: true}, res)
				for _, memory := range []int64{0, 10_000, math.MaxInt64} {
					i.e.SetReturningMemory(memory)
					src := batch(90, from) + tail
					is.EqualSlice(t, o.run(t, src).rows, i.query(src).rows)
					from += 90
				}
			}
			if tx {
				is.NotError(t, i.c.Commit(t.Context()))
			}
		}
		// Without RETURNING, the insert holds one row at a time.
		is.Equal(t, "", i.exec(batch(110, from)).err)
		is.Equal(t, "", o.run(t, batch(110, from)).err)
		const read = "select k, r, s, m from t order by k"
		is.EqualSlice(t, o.run(t, read).rows, i.query(read).rows)
		is.EqualSlice(t, []string{fmt.Sprint(from + 110)}, i.query("select count(*) from t where b is not null").rows)
	})

	t.Run("should log the row whose expression failed", func(t *testing.T) {
		h := &events{}
		options := forward()
		options.Logger = slog.New(h)
		i := newInstance(t, options)
		for _, s := range computedSetUp {
			is.Equal(t, "", i.exec(s).err, s)
		}
		for _, c := range []struct{ src, rows, failed string }{
			{"insert into t (k, n) values (3, 1 + 1), (4, 2 + 2)", "2", ""},
			{"insert into t (k, n) values (5, 9223372036854775807 + 1)", "1", "1"},
			{"insert into t (k, n) values (5, 5), (6, 9223372036854775807 + 1)", "2", "2"},
			{"insert into t (k, n) values (5, 5), (6, 6), (7, 9223372036854775807 + 1) returning k", "3", "3"},
			{"insert into t (k, n) values (5, 5), (6, 9223372036854775807 + 1) on conflict (k) do nothing", "2", "2"},
			{"insert into t (k, n) values (5, 5), (6, 'a' || 'b')", "2", ""},
		} {
			_, _ = i.c.Exec(t.Context(), c.src)
			e, _ := h.last(t)
			is.Equal(t, c.rows, e["statement.insert.rows"], c.src)
			is.Equal(t, c.failed, e["statement.insert.failed_row"], c.src)
			is.Equal(t, c.src, e["statement.sql"], c.src)
		}
	})
}

// choiceDraw draws values of VALUES that choose, and collects their arguments in the order of the text.
type choiceDraw struct {
	*rand.Rand
	args []any
	// mixed reports whether some values are of another type than the one asked for.
	mixed bool
}

func (g *choiceDraw) pick(s ...string) string { return s[g.IntN(len(s))] }

// value of the type class, "integer", "real", or "text", with at most depth choices or operators in one
// another.
func (g *choiceDraw) value(class string, depth int) string {
	v := g.operand(class, depth)
	if strings.HasPrefix(v, "(") {
		return v[1 : len(v)-1]
	}
	return v
}

// operand is [choiceDraw.value] as an operator takes it, in parentheses if it is of an operator itself.
func (g *choiceDraw) operand(class string, depth int) string {
	if g.IntN(12) == 0 {
		return "null"
	}
	if g.mixed && g.IntN(5) == 0 {
		class = g.pick("integer", "real", "text")
	}
	if depth == 0 {
		return g.leaf(class)
	}
	depth--
	switch g.IntN(9) {
	case 0:
		s := "coalesce(" + g.value(class, depth) + ", " + g.value(class, depth)
		for g.IntN(3) == 0 {
			s += ", " + g.leaf(class)
		}
		return s + ")"
	case 1:
		return g.pick("ifnull", "nullif") + "(" + g.value(class, depth) + ", " + g.value(class, depth) + ")"
	case 2:
		return g.pick("iif", "if") + "(" + g.condition(depth) + ", " + g.value(class, depth) + ", " + g.value(class, depth) + ")"
	case 3, 4:
		return "case when " + g.condition(depth) + " then " + g.value(class, depth) + " when " + g.condition(depth) + " then " + g.value(class, depth) + " end"
	case 5:
		of := g.pick("integer", "real", "text")
		return "case " + g.value(of, depth) + " when " + g.value(of, depth) + " then " + g.value(class, depth) + " else " + g.value(class, depth) + " end"
	case 6:
		switch class {
		case "integer":
			if g.IntN(2) == 0 {
				s := "(" + g.operand(class, depth) + " / ?)"
				g.args = append(g.args, int64(g.IntN(3)))
				return s
			}
			return "(" + g.operand(class, depth) + g.pick(" + ", " - ", " * ", " / ") + g.operand(class, depth) + ")"
		case "real":
			return "(" + g.operand(class, depth) + g.pick(" + ", " * ", " / ") + g.operand(class, depth) + ")"
		}
		return "(" + g.operand(class, depth) + " || " + g.operand(class, depth) + ")"
	}
	return g.leaf(class)
}

func (g *choiceDraw) leaf(class string) string {
	argument := map[string][]any{"integer": {int64(g.IntN(4)), int64(-1), nil}, "real": {0.5, 1.0, nil}, "text": {"a", "zz", nil}}[class]
	if g.IntN(3) == 0 {
		g.args = append(g.args, argument[g.IntN(3)])
		return "?"
	}
	switch class {
	case "integer":
		return g.pick("0", "1", "2", "-1", "7", "9223372036854775807")
	case "real":
		return g.pick("0.0", "0.5", "-1.5", "2.0")
	}
	return g.pick("'a'", "'A'", "''", "'b'", "lower('B')", "current_date")
}

func (g *choiceDraw) condition(depth int) string {
	class := g.pick("integer", "integer", "real", "text")
	switch g.IntN(6) {
	case 0:
		return g.value(class, depth) + g.pick(" in (", " not in (") + g.leaf(class) + ", " + g.leaf(class) + ")"
	case 1:
		return g.value(class, depth) + g.pick(" = ", " < ") + g.value(class, depth) + " and " + g.value(class, 0) + g.pick(" <> ", " >= ") + g.value(class, 0)
	}
	return g.value(class, depth) + g.pick(" = ", " <> ", " < ", " <= ", " > ", " >= ") + g.value(class, depth)
}

// choiceSetUp has a column of three types, and defaults that choose.
var choiceSetUp = []string{
	"create table t (k int primary key, n int default (case when 1 = 2 then 4 else coalesce(null, 7) end), r real default (iif(1 = 1, 0.5, 1.5)), " +
		"s text default (nullif('a', 'b')), m int not null default (ifnull(null, 5))) strict, without rowid",
	"insert into t (k) values (1), (2)",
}

// insert into the table of [choiceSetUp] whose rows hold values that choose, and maybe an ON CONFLICT and
// a RETURNING.
func (g *choiceDraw) insert() (src string, query bool) {
	g.args, g.mixed = nil, g.IntN(6) == 0
	columns, classes := []string{"k"}, []string{"integer"}
	for _, c := range [][2]string{{"n", "integer"}, {"r", "real"}, {"s", "text"}, {"m", "integer"}} {
		if g.IntN(3) > 0 {
			columns, classes = append(columns, c[0]), append(classes, c[1])
		}
	}
	var rows []string
	for range 1 + g.IntN(3) {
		row := []string{g.pick("", "coalesce(null, ", "iif(1 = 2, 0, ")}
		key := fmt.Sprint(g.IntN(60))
		if row[0] != "" {
			key += ")"
		}
		row[0] += key
		for i, class := range classes[1:] {
			v := g.value(class, 1+g.IntN(2))
			if columns[i+1] == "m" && g.IntN(4) > 0 {
				v = "coalesce(" + v + ", 1)"
			}
			row = append(row, v)
		}
		rows = append(rows, "("+strings.Join(row, ", ")+")")
	}
	src = "insert into t (" + strings.Join(columns, ", ") + ") values " + strings.Join(rows, ", ")
	switch g.IntN(4) {
	case 0:
		src += " on conflict (k) do nothing"
	case 1, 2:
		src += " on conflict (k) do update set " + g.pick("n = coalesce(excluded.n, n)", "n = case when excluded.m > m then excluded.n else -1 end, m = excluded.m", "s = ifnull(excluded.s, 'none'), r = nullif(excluded.r, r)")
	}
	if g.IntN(3) == 0 {
		return src + " returning *", true
	}
	return src, false
}

// checkValuesChoice runs the insert src with args on both, compares s4ql with [stmttest.ValuesPlan] and with
// SQLite's run of the text, and gives what the insert did, or what is wrong.
func checkValuesChoice(d *duo, src string, args []any, query bool) (kind, failure string) {
	d.t.Helper()
	exec := func() answer {
		if query {
			return d.i.queryValues(src, values(args))
		}
		return d.i.execValues(src, values(args))
	}
	fail := func(format string, a ...any) (string, string) {
		return "", fmt.Sprintf("%v with %#v: %v", src, args, fmt.Sprintf(format, a...))
	}
	s, err := stmt.Check(src)
	if err != nil {
		if got := exec(); got.err != "not supported" {
			return fail("%v is given, and the statement pass refuses it: %v", got, err)
		}
		return "refused by its text", ""
	}
	plan, err := valuesPlan(d.t, d.o, src, s.(*stmt.Insert), args, 0)
	if err != nil {
		return fail("the model of the values: %v", err)
	}
	before, _ := d.o.changes(d.t)
	got := exec()
	if len(plan.Refusals) > 0 && got.err == "not supported" {
		// Of a condition with a choice in it, s4ql names the inner fault and the rule the outer one.
		return "refused by its types", ""
	}
	if failure := plan.Judge(valuesAnswer(got, query, nil, nil)); failure != "" {
		return fail("%v", failure)
	}
	if len(plan.Failures) > 0 {
		if d.i.changes != before {
			return fail("the count of changes is %v after the error, and %v before", d.i.changes, before)
		}
		return "evaluation error", ""
	}
	want := d.o.run(d.t, src, oracleArgs(args)...)
	if !query {
		want.columns, want.rows = "", nil
	}
	if got.backward != nil && *got.backward {
		slices.Reverse(got.rows)
	}
	if changes, _ := d.o.changes(d.t); got.String() != want.String() || changes != d.i.changes {
		return fail("the engine gives %v and %v changes, and SQLite %v and %v", got, d.i.changes, want, changes)
	}
	if got.err != "" {
		return "constraint", ""
	}
	return "ok", ""
}

// TestEngine_valuesChoices checks CASE and the functions that give one of their arguments in VALUES.
func TestEngine_valuesChoices(t *testing.T) {
	t.Run("should store what each form gives as SQLite does, with one row and several, and replay", func(t *testing.T) {
		i, o := newInstance(t, forward()), newOracle(t)
		checkRowsSteps(t, i, o, computedSetUp, []rowsStep{
			{"insert into t (k, n, s) values (?, coalesce(?, 0), case when ? > 0 then 'a' else 'b' end) returning k, n, s", []any{int64(3), nil, int64(1)}, `3,0,"a"; 1`},
			{"insert into t (k, n, r, s) values (4, nullif(5, ?), ifnull(null, 0.5), iif(? = 'x', 'y', 'z')), (coalesce(null, 5), case ? when 1 then 10 when 2 then 20 end, null, if(1 = 2, 'n')) returning k, n, r, s",
				[]any{int64(5), "x", int64(2)}, `4,null,real 0.5,"y" 5,20,null,null; 2`},
			{"insert into t (k, n) values (5, coalesce(?, 7)) on conflict (k) do update set n = coalesce(n, 0) + excluded.n returning n", []any{nil}, "27; 1"},
			// NULL of a choice is no default.
			{"insert into t (k, m) values (6, case when 1 = 2 then 3 end)", nil, "19/1299: NOT NULL constraint failed: t.m; 0"},
			// An operand that is not taken is not computed.
			{"insert into t (k, n) values (6, coalesce(1, 1 / ?)), (7, iif(1 = 1, 2, 9223372036854775807 + 1)) returning n", []any{int64(0)}, "1 2; 2"},
		})
		want := i.state()
		i.restart(true, forward())
		is.Equal(t, want, i.state())
	})

	t.Run("should fail with an evaluation error in an operand that is taken, and keep no row", func(t *testing.T) {
		d := newDuo(t, 0, computedSetUp...)
		before := d.i.state()
		a := d.i.execValues("insert into t (k, n) values (3, 1), (4, coalesce(null, 1 / ?))", values([]any{int64(0)}))
		is.Equal(t, evaluationError, a.err)
		is.Equal(t, before, d.i.state())
	})

	t.Run("should do as its rule and SQLite do for drawn inserts, in and outside a transaction, and replay", func(t *testing.T) {
		kinds := map[string]int{}
		for seed := range uint64(12) {
			g := &choiceDraw{Rand: rand.New(rand.NewPCG(seed, 0))}
			d := newDuo(t, 0, choiceSetUp...)
			for range 6 {
				tx := g.IntN(2) == 0
				if tx {
					is.NotError(t, d.i.c.Begin(t.Context()))
					is.Equal(t, "", d.o.run(t, "begin").err)
				}
				for range 6 {
					src, query := g.insert()
					kind, failure := checkValuesChoice(d, src, g.args, query)
					is.Equal(t, "", failure, fmt.Sprintf("seed %v", seed))
					kinds[kind]++
				}
				if tx {
					is.NotError(t, d.i.c.Commit(t.Context()))
					is.Equal(t, "", d.o.run(t, "commit").err)
				}
				d.same()
			}
			d.i.restart(true, engine.Options{})
			d.same()
		}
		for kind, least := range map[string]int{"ok": 100, "constraint": 20, "evaluation error": 10, "refused by its text": 10, "refused by its types": 10} {
			is.True(t, kinds[kind] >= least, fmt.Sprintf("%v: %v", kind, kinds))
		}
	})
}

// TestValuesAdvice follows what each refusal of a value of VALUES says to write instead, and requires
// that s4ql then leaves the rows that the refused text leaves in SQLite.
func TestValuesAdvice(t *testing.T) {
	const compute = "; compute the value in the application and pass it as a ?"
	const exists = "; run it as the result column of a SELECT of its own, in the same transaction, and pass the value as a ?"
	const separately = "; run its SELECT as a statement of its own, in the same transaction, and pass the value as a ?"
	insert := func(values string) string { return "insert into t (k, n, s) values " + values }
	for _, c := range []struct {
		// values are those of the refused insert, with args, and what the refusal says.
		values string
		args   []any
		what   string
		// reads is the SELECT of the advice, whose value is the last argument of instead, or "".
		reads       string
		instead     string
		insteadArgs []any
	}{
		{"(3, sign(-3), 'x')", nil, "function that s4ql does not have" + compute, "", "(3, ?, 'x')", []any{int64(-1)}},
		{"(3, 7 % 4, 'x')", nil, "binary operator" + compute, "", "(3, ?, 'x')", []any{int64(3)}},
		{"(3, 1 = 1, 'x')", nil, "", "", "(3, ?, 'x')", []any{int64(1)}},
		{"(3, 1 or 0, 'x')", nil, "OR in VALUES" + compute, "", "(3, ?, 'x')", []any{int64(1)}},
		{"(3, 1 in (1, 2), 'x')", nil, "", "", "(3, ?, 'x')", []any{int64(1)}},
		{"(3, null is null, 'x')", nil, "", "", "(3, ?, 'x')", []any{int64(1)}},
		{"(3, not 1, 'x')", nil, "NOT operator; write the value that it gives, 0, 1, or NULL", "", "(3, 0, 'x')", nil},
		{"(3, cast('5' as bigint), 'x')", nil, "type of CAST other than INTEGER, REAL, TEXT, and BLOB; write INTEGER", "", "(3, cast('5' as INTEGER), 'x')", nil},
		{"(3, 0x10, 'x')", nil, "hex literal" + compute, "", "(3, ?, 'x')", []any{int64(16)}},
		{"(3, 1, upper(5))", nil, "number as an argument; write CAST(... AS TEXT)", "", "(3, 1, upper(CAST(5 AS TEXT)))", nil},
		{"(3, 1, date('now', '+1 day'))", nil, "modifier of a date and time function" + compute, "", "(3, 1, ?)", []any{standing.AddDate(0, 0, 1).Format(time.DateOnly)}},
		{"(3, 1, 1 || 'a')", nil, "number in a concatenation" + compute, "", "(3, 1, ?)", []any{"1a"}},
		{"(3, (4), 'x')", nil, "parentheses; leave them out, which gives the same value", "", "(3, 4, 'x')", nil},
		{"(3, 5 * -(-4), 'x')", nil, "parentheses" + compute, "", "(3, ?, 'x')", []any{int64(20)}},
		{"(3, -(-- a\n4), 'x')", nil, "parentheses" + compute, "", "(3, ?, 'x')", []any{int64(-4)}},
		{"(3, - (-4), 'x')", nil, "parentheses" + compute, "", "(3, ?, 'x')", []any{int64(4)}},
		{"(3, - /* a */ ( /* b */ -4), 'x')", nil, "parentheses" + compute, "", "(3, ?, 'x')", []any{int64(4)}},
		{"(3, 2 * ((1 + 1)), 'x')", nil, "parentheses; keep one pair around an operator that is not a condition or the whole argument of a function, and none around anything else, which gives the same value", "", "(3, 2 * (1 + 1), 'x')", nil},
		{"(3, 1, lower((('A' || 'b'))))", nil, "parentheses; keep one pair around an operator that is not a condition or the whole argument of a function, and none around anything else, which gives the same value", "", "(3, 1, lower('A' || 'b'))", nil},
		{"(3, 1, hex(randomblob(((1 + 2)) * 3)))", nil, "parentheses; keep one pair around an operator that is not a condition or the whole argument of a function, and none around anything else, which gives the same value", "", "(3, 1, hex(randomblob((1 + 2) * 3)))", nil},
		{"(3, 1, hex(randomblob(((1 + 2) * 3))))", nil, "parentheses; keep one pair around an operator that is not a condition or the whole argument of a function, and none around anything else, which gives the same value", "", "(3, 1, hex(randomblob((1 + 2) * 3)))", nil},
		{"(3, -- -\n(4), 'x')", nil, "parentheses; leave them out, which gives the same value", "", "(3, 4, 'x')", nil},
		{"(3, ((4)), 'x')", nil, "parentheses; keep one pair around an operator that is not a condition or the whole argument of a function, and none around anything else, which gives the same value", "", "(3, 4, 'x')", nil},
		{"(3, coalesce((4), 0), 'x')", nil, "parentheses; leave them out, which gives the same value", "", "(3, coalesce(4, 0), 'x')", nil},
		// Without its parentheses the OR would take the AND beside it.
		{"(3, case when 1 = 2 and (1 = 2 or 1 = 1) then 4 else 5 end, 'x')", nil, "OR in a condition of CASE or iif; write a WHEN for each side, with the same THEN", "", "(3, case when 1 = 2 and 1 = 2 then 4 when 1 = 2 and 1 = 1 then 4 else 5 end, 'x')", nil},
		{"(3, case when ((1 = 1) or 1 = 2) then 4 else 5 end, 'x')", nil, "OR in a condition of CASE or iif; write a WHEN for each side, with the same THEN", "", "(3, case when 1 = 1 then 4 when 1 = 2 then 4 else 5 end, 'x')", nil},
		{"(3, coalesce(null, 4, 0.5), 'x')", nil, "an expression of type integer or real for the column t.n of type INT; write every value that CASE or the function gives with one type, such as 0.0 instead of 0 beside a real", "", "(3, coalesce(null, 4, 0), 'x')", nil},
		{"(3, coalesce((select max(n) from t), 0), 'x')", nil, "subquery in CASE or a function; run it on its own, in the same transaction, and pass its value as a ?", "select max(n) from t", "(3, coalesce(?, 0), 'x')", nil},
		{"(3, case when 1 in (select k from t) then 4 else 5 end, 'x')", nil, "IN of a subquery or a table in CASE or a function; run a SELECT of the values as a statement of its own, in the same transaction, and write them in the list", "", "(3, case when 1 in (1, 2) then 4 else 5 end, 'x')", nil},
		{"(3, coalesce(1 in (select k from t), 4), 'x')", nil, "IN of a subquery or a table in CASE or a function; run a SELECT of the values as a statement of its own, in the same transaction, and write them in the list, with the test as CASE WHEN it is true THEN 1 WHEN its opposite is true THEN 0 END", "", "(3, coalesce(case when 1 in (1, 2) then 1 when 1 not in (1, 2) then 0 end, 4), 'x')", nil},
		{"(3, 1 in (select k from t), 'x')", nil, "IN of a subquery in VALUES" + compute, "", "(3, ?, 'x')", []any{int64(1)}},
		{"(3, (1 in (select k from t)), 'x')", nil, "IN of a subquery in VALUES" + compute, "", "(3, ?, 'x')", []any{int64(1)}},
		{"(3, +4, 'x')", nil, "+ sign; leave it out, which gives the same value", "", "(3, 4, 'x')", nil},
		{"(3, true, 'x')", nil, "TRUE or FALSE; write 1 or 0", "", "(3, 1, 'x')", nil},
		{"(?, ?1, 'x')", []any{int64(3)}, "parameters of two kinds, ? and ?1; write every parameter of the statement as one kind, ?, ?1, :name, @name, or $name", "", "(?1, ?1, 'x')", []any{int64(3)}},
		{"(:k, @k, 'x')", []any{int64(3), int64(4)}, "parameters of two kinds, :k and @k; write every parameter of the statement as one kind, ?, ?1, :name, @name, or $name", "", "(:k, :n, 'x')", []any{int64(3), int64(4)}},
		{"(3, (select max(n) from t), 'x')", nil, "subquery" + separately, "select max(n) from t", "(3, ?, 'x')", nil},
		{"(3, (select n from t where k = 100), 'x')", nil, "subquery" + separately, "select n from t where k = 100", "(3, ?, 'x')", []any{nil}},
		{"(3, exists (select k from t), 'x')", nil, "EXISTS" + exists, "select exists (select k from t)", "(3, ?, 'x')", nil},
		{"(3, exists (select k from t where k = 100), 'x')", nil, "EXISTS" + exists, "select exists (select k from t where k = 100)", "(3, ?, 'x')", nil},
	} {
		t.Run("should follow the advice for "+c.values, func(t *testing.T) {
			d := newDuo(t, 0, computedSetUp...)
			before := d.i.state()
			a := d.i.execValues(insert(c.values), values(c.args))
			is.Equal(t, "not supported", a.err)
			got, _, _ := strings.Cut(strings.TrimPrefix(a.message, "s4ql: not supported: "), " (at offset ")
			if c.what != "" {
				is.Equal(t, c.what, got)
			}
			is.True(t, strings.Contains(got, "; "), got)
			is.Equal(t, before, d.i.state())
			is.Equal(t, "", d.o.run(t, insert(c.values), oracleArgs(c.args)...).err)
			is.NotError(t, d.i.c.Begin(t.Context()))
			args := values(c.insteadArgs)
			if c.reads != "" && len(args) == 0 {
				rows, err := d.i.c.Query(t.Context(), c.reads)
				is.NotError(t, err)
				for row, err := range rows.All() {
					is.NotError(t, err)
					args = append(args, row[0])
				}
			}
			is.Equal(t, "", d.i.execValues(insert(c.instead), args).err)
			is.NotError(t, d.i.c.Commit(t.Context()))
			d.same()
		})
	}

	t.Run("should follow the advice for an aggregate, which SQLite gives an error of its own", func(t *testing.T) {
		d := newDuo(t, 0, computedSetUp...)
		src := insert("(3, max(5), 'x'), (4, 1, hex(randomblob(1)))")
		a := d.i.exec(src)
		is.True(t, strings.HasPrefix(a.message, "s4ql: not supported: aggregate in VALUES; select it from its table in a statement of its own, in the same transaction, and pass the value as a ?"), a.message)
		is.Equal(t, "1/1: misuse of aggregate: max()", d.o.run(t, src).err)
		is.EqualSlice(t, []string{"5"}, d.i.query("select max(5) from t").rows)
		d.run(insert("(3, ?, 'x'), (4, 1, hex(randomblob(1)))"), int64(5)).ok()
		d.same()
	})

	t.Run("should not advise where SQLite fails too, and where s4ql stores no such value", func(t *testing.T) {
		d := newDuo(t, 0, computedSetUp...)
		for src, want := range map[string]string{
			insert("(3, [a], 'x')"):   "name in brackets",
			insert("(3, `a`, 'x')"):   "name in backticks",
			insert("(3, 1e999, 'x')"): "infinite real number",
			// SQLite finds no column in VALUES, so the messages name none to select.
			insert("(3, 1, date(now))"): "time value other than 'now'; write 'now' in single quotes",
			insert("(3, 1, date(k))"):   "time value other than 'now'" + compute,
		} {
			got, _, _ := strings.Cut(d.i.exec(src).message, " (at offset ")
			is.Equal(t, "s4ql: not supported: "+want, got)
		}
		_, err := d.i.c.Exec(t.Context(), insert("(3, ?, 'x')"), values([]any{math.Inf(1)})...)
		is.True(t, err != nil && !errors.Is(err, expr.ErrEvaluation))
	})
}

// valuesPlan is the plan of [stmttest.PlanValues] of the insert s of the text src, with the arguments
// args, on the database of o, under the length limit of limit bytes, or none.
func valuesPlan(t testing.TB, o *oracle, src string, s *stmt.Insert, args []any, limit int) (*stmttest.ValuesPlan, error) {
	t.Helper()
	before, _ := o.changes(t)
	defer o.setChanges(t, before)
	table, columns := o.columns(t, s.Table.Value)
	query := func(src string, args []any) ([]string, error) {
		if a := o.unlimited(t, src, args...); a.err != "" {
			return nil, errors.New(a.err)
		} else {
			return a.rows, nil
		}
	}
	run := func(src string, args []any) ([]string, int64, string) {
		a := o.run(t, src, args...)
		changes, _ := o.changes(t)
		return a.rows, changes, a.err
	}
	return stmttest.PlanValues(src, s, args, table, columns, limit, query, run)
}

// valuesAnswer is the answer a of the engine to an insert with expressions in VALUES, with its count of
// changes and its event, or nil for either that is not known. read reports whether its rows are known.
func valuesAnswer(a answer, read bool, changes *int64, event map[string]string) stmttest.ValuesAnswer {
	got := stmttest.ValuesAnswer{Err: a.err, Rows: a.rows, Read: read, Backward: a.backward, Changes: changes, Event: event}
	if a.message != "" && (a.err == "not supported" || a.err == evaluationError || a.dflt != nil) {
		got.Err = a.message
	}
	return got
}

// checkInsertValues runs the insert s of the call c, which has expressions in VALUES, on both instances of
// the pair, and compares each with [stmttest.ValuesPlan], and with SQLite's run of its text. An insert
// that SQLite does not prepare, that a read-only transaction refuses, or that the model does not hold
// is compared with SQLite alone.
func (p *pair) checkInsertValues(c stmttest.Call, s *stmt.Insert) string {
	t, o := p.t, p.o
	t.Helper()
	fail := func(format string, args ...any) string {
		return fmt.Sprintf("%q with %#v: %v", c.Src, c.Args, fmt.Sprintf(format, args...))
	}
	args := oracleArgs(c.Args)
	kind := func(string) {}
	if p.y != nil {
		kind = func(what string) { p.count("values: " + what) }
	}
	var plan *stmttest.ValuesPlan
	unheld := ""
	switch err := o.prepare(t, c.Src); {
	case err != nil:
		unheld = "names: " + messageKind(sqliteText(t, err))
	case p.readOnly:
		unheld = "a read-only transaction"
	case len(args) != s.Parameters() || slices.ContainsFunc(args, func(a any) bool { return refusal(a) != "" }):
		unheld = "arguments"
	default:
		var err error
		if plan, err = valuesPlan(t, o, c.Src, s, args, p.i.limit); errors.Is(err, stmttest.ErrNotHeld) {
			unheld = "not held by the model"
		} else if err != nil {
			return fail("the model of the values: %v", err)
		}
	}
	var answers []answer
	other := p.other.changes
	instances := []*instance{p.i, p.other}
	if p.walking {
		// The other instance runs the whole text, after the instance has run its statements.
		instances = instances[:1]
	}
	for n, i := range instances {
		if i.events != nil {
			i.events.keep(true)
		}
		drawn := 0
		if i.random != nil {
			drawn, _ = i.random.drawn()
		}
		var got answer
		if c.Query {
			got = i.queryValues(c.Src, values(c.Args))
		} else {
			got = i.execValues(c.Src, values(c.Args))
		}
		var event map[string]string
		if i.events != nil {
			if event = i.events.keep(false); event == nil {
				return fail("the insert logs no event")
			}
		}
		if n == 0 {
			p.last = got
			p.y.add(c.Src, got)
			if failure := judgeAdvice(c, got, func(what string) { p.count(c.AdviceKind(p.adviceOf(c), what)) }); failure != "" {
				return fail("%v", failure)
			}
		}
		answers = append(answers, got)
		if excuse, failure := checkArguments(c, got); excuse != "" {
			if failure != "" || n == len(instances)-1 {
				p.y.excused(excuse)
				return failure
			}
			continue
		}
		if plan == nil {
			continue
		}
		var changes *int64
		if got.err == "" {
			changes = new(i.changes)
		}
		if failure := plan.Judge(valuesAnswer(got, c.Query, changes, event)); failure != "" {
			return fail("%v", failure)
		}
		if want, known := plan.Draws(); known && i.random != nil {
			if after, _ := i.random.drawn(); after-drawn != want {
				return fail("it draws random bytes %v times, and its values and defaults call randomblob %v times", after-drawn, want)
			}
		}
		if n == 0 {
			plan.Kinds(kind)
		}
	}
	if plan != nil && (len(plan.Refusals) > 0 || len(plan.Failures) > 0 && plan.Failures[0].Own() == "") {
		// Nothing was written, and the count of changes stays.
		if p.i.changes != p.prev || !p.walking && p.other.changes != other {
			return fail("the instances count %v and %v changes after the error, and before it %v and %v", p.i.changes, p.other.changes, p.prev, other)
		}
		p.y.compared()
		return ""
	}
	slips := plan != nil && plan.TooBig
	if slips {
		is.Equal(t, "", o.run(t, "savepoint s4ql_values").err)
	}
	want := o.run(t, c.Src, args...)
	changes, _ := o.changes(t)
	if slips {
		is.Equal(t, "", o.run(t, "rollback to s4ql_values").err)
		is.Equal(t, "", o.run(t, "release s4ql_values").err)
		if want.err != tooBig && s.More != nil {
			// SQLite does not measure every record of a statement of several rows. The insert fails in
			// its run, which sets the count of changes to 0.
			want, changes = answer{err: tooBig, offset: -1}, 0
		}
		o.setChanges(t, changes)
	}
	if want.err == tooBig && plan != nil && plan.Succeeds() {
		// SQLite measures a record of RETURNING, and s4ql does not: SQLite runs the insert without the
		// limit.
		want = o.unlimited(t, c.Src, args...)
		changes, _ = o.changes(t)
	}
	if want.err == "1/1: SQL logic error" {
		// SQLite gives this in the place of a message that is longer than the limit, such as one with a long name.
		want = o.unlimited(t, c.Src, args...)
		changes, _ = o.changes(t)
	}
	if !c.Query {
		want.columns, want.rows = "", nil
	}
	for n, got := range answers {
		if got.String() != want.String() || got.offset != want.offset {
			return fail("the engine %v gives %v (at %v), and SQLite %v (at %v)", n, got, got.offset, want, want.offset)
		}
		if failure := returnedAs(got, want); failure != "" {
			return fail("%v", failure)
		}
	}
	p.prev = changes
	if changes != p.i.changes || !p.walking && changes != p.other.changes {
		return fail("the engine counts %v and %v changes, and SQLite %v", p.i.changes, p.other.changes, changes)
	}
	if unheld != "" {
		kind(unheld)
	}
	if plan != nil && p.inTx {
		kind("insert in a write transaction: " + map[bool]string{true: "ok", false: "fails"}[want.err == ""])
	}
	p.y.compared()
	return ""
}
