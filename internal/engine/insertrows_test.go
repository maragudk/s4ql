package engine_test

import (
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sim"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
	"maragu.dev/s4ql/internal/store/simstore"
)

// rowsStep is a step of [checkRowsSteps]: a statement of [runUpserts], and what it gives.
type rowsStep struct {
	src  string
	args []any
	want string
}

// checkRowsSteps runs the steps with [runUpserts], which compares each with SQLite, and requires of
// each what it says it gives, so that a test also fails if both change.
func checkRowsSteps(t *testing.T, i *instance, o *oracle, setup []string, steps []rowsStep) {
	t.Helper()
	var run []upsertStep
	var want []string
	for _, s := range steps {
		run = append(run, upsertStep{s.src, s.args})
		if s.src != "begin read only" && s.src != "rollback" {
			want = append(want, s.want)
		}
	}
	is.EqualSlice(t, want, runUpserts(t, i, o, setup, run))
}

func TestEngine_insertRows(t *testing.T) {
	t.Run("should insert every row as SQLite does, with its rows of RETURNING in the order of the text and its count of changes, on the core and in memory, and replay", func(t *testing.T) {
		steps := []rowsStep{
			{"insert into t values (9, 90, 9.5, 'i', x'09', 9, 9), (7, null, null, null, null, 7, null), (8, 80, 8.5, 'h', x'08', 8, 8)", nil, "; 3"},
			// A list in another order, with the default and NULL of the columns that it leaves out.
			{"insert into t (n, k) values (6, 6), (4, 4), (5, 5) returning k, n, d, v", nil, "6,6,7,null 4,4,7,null 5,5,7,null; 3"},
			{"insert into t (k, n, s) values (?, ?, 'x'), (11, ?, ?), (?, 12, null) returning k, n, s", []any{int64(10), int64(10), int64(11), "y", int64(12)}, `10,10,"x" 11,11,"y" 12,12,null; 3`},
			// A row as often as the text has it.
			{"insert into t (k, n) values (13, 1), (13, 2)", nil, "19/1555: UNIQUE constraint failed: t.k; 0"},
			{"insert into t (k, n) values (14, 1), (1, 2) returning *", nil, "19/1555: UNIQUE constraint failed: t.k; 0"},
			{"insert into t (k, n) values (14, 1)", nil, "; 1"},
		}
		for _, memory := range []bool{false, true} {
			i := newInstance(t, forward())
			if memory {
				i = newMemoryInstance(t)
				i.e.SetPath(engine.Path{Forward: true})
			}
			checkRowsSteps(t, i, newOracle(t), upsertSetUp, steps)
			if !memory {
				want := i.state()
				i.restart(true, forward())
				is.Equal(t, want, i.state(), "after a replay into an empty cache")
			}
		}
	})

	t.Run("should fail with the error of the first row that fails, in the order of the text, and keep no row", func(t *testing.T) {
		checkRowsSteps(t, newInstance(t, forward()), newOracle(t), upsertSetUp, []rowsStep{
			{"insert into t (k, n) values (4, 4), (5, null), (4, 5)", nil, "19/1299: NOT NULL constraint failed: t.n; 0"},
			{"insert into t (k, n) values (4, 4), (4, 5), (5, null)", nil, "19/1555: UNIQUE constraint failed: t.k; 0"},
			{"insert into t (k, n) values (null, 4), (1, 5)", nil, "19/1299: NOT NULL constraint failed: t.k; 0"},
			{"insert into t (k, n) values (1, 4), (null, 5)", nil, "19/1555: UNIQUE constraint failed: t.k; 0"},
			// A column without a default that the list leaves out.
			{"insert into t (k) values (1), (5)", nil, "19/1299: NOT NULL constraint failed: t.n; 0"},
			{"insert into t (k, n) values (?, ?), (?, ?)", []any{int64(4), int64(4), nil, int64(4)}, "19/1299: NOT NULL constraint failed: t.k; 0"},
			// The errors of the names and of the numbers of values, before any row.
			{"insert into t (k, n) values (1, 1), (2)", nil, "1/1: all VALUES must have the same number of terms; 0"},
			{"insert into nope (k, n) values (1, 1), (2)", nil, "1/1: all VALUES must have the same number of terms; 0"},
			{"insert into nope (k, n) values (1, 1), (2, 2)", nil, "1/1: no such table: nope; 0"},
			{"insert into t (k, z) values (1, 1, 1), (2, 2, 2)", nil, "1/1: table t has no column named z; 0"},
			{"insert into t (k, n) values (1, 1, 1), (2, 2, 2)", nil, "1/1: 3 values for 2 columns; 0"},
			{"insert into t values (1, 1), (2, 2) returning z", nil, "1/1: table t has 7 columns but 2 values were supplied; 0"},
			{"insert into t (k, n) values (4, 4), (5, 5) returning z", nil, "1/1: no such column: z; 0"},
			{"insert into t (k, n) values (4, 4), (5, 5)", nil, "; 2"},
		})
	})

	t.Run("should give the errors of the names before that of the numbers of values where a row has a cast, as SQLite's compound does", func(t *testing.T) {
		const width = "1/1: all VALUES must have the same number of terms; 0"
		checkRowsSteps(t, newInstance(t, forward()), newOracle(t), upsertSetUp, []rowsStep{
			// The count of changes after an error of a text is that of the statement before.
			{"insert into t (k, n) values (1, 1)", nil, "19/1555: UNIQUE constraint failed: t.k; 0"},
			{"insert into t (k, z) values (cast(4 as int), 1), (2)", nil, "1/1: table t has no column named z; 0"},
			{"insert into nope (k, n) values (cast(4 as int), 1), (2)", nil, "1/1: no such table: nope; 0"},
			{"insert into t (k, n) values (cast(4 as int), 1), (2)", nil, width},
			// Only a cast of the first row makes a compound.
			{"insert into nope (k, n) values (4, 1), (5), (cast(6 as int), 1)", nil, width},
			{"insert into nope (k, n) values (4, 1), (cast(6 as int), 1), (5)", nil, width},
			// A cast inside an expression makes no compound.
			{"insert into nope (k, n) values (cast(4 as int) + 1, 1), (5)", nil, width},
			{"insert into t (k, n) values (cast(4 as int), 1), (cast('5' as int), 2)", nil, "; 2"},
		})
	})

	t.Run("should undo the rows of an insert that fails in a transaction, and keep the transaction and its other rows", func(t *testing.T) {
		for _, commit := range []bool{true, false} {
			i := newInstance(t, forward())
			p := newPair(t, i, nil)
			step := func(src string, args ...any) {
				t.Helper()
				if failure := p.step(stmttest.Call{Src: src, Args: args, Query: strings.Contains(src, "returning") || strings.HasPrefix(src, "select"), Supported: true}); failure != "" {
					t.Fatal(failure)
				}
			}
			step("create table t (k int primary key, n int not null) strict, without rowid")
			p.beginTx(false)
			step("insert into t values (1, 1), (2, 2)")
			step("insert into t values (3, 3), (1, 4)")
			step("insert into t values (3, 3), (4, null) returning *")
			step("insert into t values (3, 3), (4, 'a')")
			step("insert into t values (3, ?), (4, ?), (5, 5) returning *", int64(3), int64(4))
			step("select * from t")
			p.endTx(commit)
			is.Equal(t, p.o.state(t), i.state())
			i.restart(true, forward())
			is.Equal(t, p.o.state(t), i.state())
		}
	})

	t.Run("should refuse to write in a read-only transaction as SQLite does", func(t *testing.T) {
		checkRowsSteps(t, newInstance(t, forward()), newOracle(t), upsertSetUp, []rowsStep{
			{"begin read only", nil, ""},
			{"insert into t (k, n) values (8, 1), (8, 2)", nil, "8/8: attempt to write a readonly database; 0"},
			{"insert into t (k, n) values (8, 1), (9)", nil, "1/1: all VALUES must have the same number of terms; 0"},
			{"rollback", nil, ""},
		})
	})

	t.Run("should upsert each row, so that a row meets an earlier one, and give a row of RETURNING for each change", func(t *testing.T) {
		checkRowsSteps(t, newInstance(t, forward()), newOracle(t), upsertSetUp, []rowsStep{
			{"insert into t (k, n) values (1, 9), (4, 4), (4, 5), (5, 5) on conflict (k) do nothing returning k, n", nil, "4,4 5,5; 2"},
			{"insert into t (k, n) values (6, 1), (6, 2), (6, 3), (1, 4) on conflict (k) do update set n = n + excluded.n returning k, n", nil, "6,1 6,3 6,6 1,5; 4"},
			{"insert into t (k, n) values (6, 1), (7, 7), (6, 9) on conflict (k) do update set n = excluded.n where excluded.n > n returning k, n", nil, "7,7 6,9; 2"},
			{"insert into t (k, n) values (6, 1), (1, 1) on conflict (k) do nothing", nil, "; 0"},
			// NOT NULL of a proposed row, and of the row that DO UPDATE changes, after earlier rows.
			{"insert into t (k, n) values (8, 1), (1, null) on conflict (k) do nothing", nil, "19/1299: NOT NULL constraint failed: t.n; 0"},
			{"insert into t (k, n) values (8, 1), (8, 2) on conflict (k) do update set n = null", nil, "19/1299: NOT NULL constraint failed: t.n; 0"},
			{"insert into t (k, n) values (8, 1), (9, 2) on conflict (k) do update set n = null returning k, n", nil, "8,1 9,2; 2"},
			{"insert into t (k, n) values (?, ?), (?, ?) on conflict (k) do update set n = ? returning k, n", []any{int64(10), int64(1), int64(10), int64(2), int64(3)}, "10,1 10,3; 2"},
		})
	})

	t.Run("should compute a default once for each row", func(t *testing.T) {
		i, o := newInstance(t, forward()), newOracle(t)
		checkRowsSteps(t, i, o, []string{
			"create table t (k text primary key default ('m_' || lower(hex(randomblob(4)))), v int default (2 + 3), at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')), n int not null) strict, without rowid",
		}, nil)
		i.random.count()
		is.Equal(t, "", i.exec("insert into t (n) values (1), (2), (3)").err)
		a := i.query("select k, v, at, n from t order by n")
		is.Equal(t, "", a.err)
		is.Equal(t, 3, len(a.rows))
		keys, times := map[string]bool{}, map[string]bool{}
		for n, row := range a.rows {
			columns := strings.Split(row, ",")
			keys[columns[0]], times[columns[2]] = true, true
			is.Equal(t, "5", columns[1])
			is.Equal(t, fmt.Sprint(n+1), columns[3])
		}
		is.Equal(t, 3, len(keys), "a randomblob of its own in each row")
		is.Equal(t, 1, len(times), "the time of the statement in every row")

		// Of an upsert, the row that each conflict meets as excluded.
		a = i.query("insert into t (k, v, n) values ('a', 1, 1), ('a', 2, 2) on conflict (k) do update set v = excluded.v, n = n + excluded.n returning k, v, n")
		is.EqualSlice(t, []string{`"a",1,1`, `"a",2,3`}, a.rows)
	})

	t.Run("should compute the defaults of the first row before it writes a row, and after every refusal", func(t *testing.T) {
		i := newInstance(t, forward())
		for _, s := range []string{
			"create table t (k int primary key, v int default (9223372036854775807 + 1), n int not null) strict, without rowid",
			"insert into t values (1, 1, 1)",
		} {
			is.Equal(t, "", i.exec(s).err, s)
		}
		for _, src := range []string{
			"insert into t (k, n) values (2, 2), (3, 3)",
			"insert into t (k, n) values (1, 2), (3, 3)",
			"insert into t (k, n) values (2, null), (3, 3)",
			"insert into t (k, n) values (1, 2), (1, 3) on conflict (k) do nothing",
		} {
			is.Equal(t, "s4ql: integer overflow in + in the DEFAULT of the column t.v", i.exec(src).message, src)
		}
		is.Equal(t, "s4ql: not supported: a string literal for the column t.n of type INT", i.exec("insert into t (k, n) values (2, 2), (3, 'a')").message)
		is.Equal(t, "", i.exec("insert into t (k, v, n) values (2, null, 2), (3, 3, 3)").err)
	})

	t.Run("should refuse a value of another type in any row before it writes a row, whatever the rows before it do", func(t *testing.T) {
		i := newInstance(t, forward())
		for _, s := range upsertSetUp {
			is.Equal(t, "", i.exec(s).err, s)
		}
		for _, c := range []struct {
			src, want string
			args      []any
		}{
			{"insert into t (k, n) values (4, 4), (5, 'a')", "s4ql: not supported: a string literal for the column t.n of type INT", nil},
			{"insert into t (k, n) values (1, 4), (5, 'a')", "s4ql: not supported: a string literal for the column t.n of type INT", nil},
			{"insert into t (k, n) values (4, null), (5, 'a')", "s4ql: not supported: a string literal for the column t.n of type INT", nil},
			{"insert into t (k, n) values (4, 'a'), (5.5, 1)", "s4ql: not supported: a string literal for the column t.n of type INT", nil},
			{"insert into t (k, w) values (4, 1.5), (5, ?)", "s4ql: not supported: argument 1, which is an integer, for the column t.w of type REAL", []any{int64(1)}},
			{"insert into t (k, n) values (4, 4), (4, 'a') on conflict (k) do nothing", "s4ql: not supported: a string literal for the column t.n of type INT", nil},
			{"insert into t (k, n) values (4, 4), (4, 'a') on conflict (k) do update set n = 1", "s4ql: not supported: a string literal for the column t.n of type INT", nil},
			// NOT NULL comes first for an insert of one row.
			{"insert into t (k, n) values ('a', null)", "NOT NULL constraint failed: t.n", nil},
			{"insert into t (k, n) values ('a', null), (5, 5)", "s4ql: not supported: a string literal for the column t.k of type INT", nil},
		} {
			a := i.execValues(c.src, values(c.args))
			if a.message == "" {
				_, a.message, _ = strings.Cut(a.err, ": ")
			}
			is.Equal(t, c.want, a.message, c.src)
			is.EqualSlice(t, []string{"1", "2", "3"}, i.query("select k from t order by k").rows, c.src)
		}
	})

	t.Run("should take as many rows and parameters as SQLite", func(t *testing.T) {
		i, o := newInstance(t, forward()), newOracle(t)
		var literals, parameters []string
		var args []any
		for n := range 16383 {
			literals = append(literals, fmt.Sprintf("(%v, %v)", n, -n))
			parameters = append(parameters, "(?, ?)")
			args = append(args, int64(n+20000), int64(n))
		}
		steps := []rowsStep{
			{"insert into t values " + strings.Join(literals, ", "), nil, "; 16383"},
			{"insert into t values " + strings.Join(parameters, ", "), args, "; 16383"},
		}
		checkRowsSteps(t, i, o, []string{"create table t (k int primary key, v int) strict, without rowid"}, steps)
		_, err := stmt.Check("insert into t values " + strings.Join(parameters, ", ") + ", (?, 1)")
		is.True(t, err != nil)
		is.True(t, strings.Contains(err.Error(), "limit"), err.Error())
	})

	t.Run("should log the number of rows of the text, those that DO UPDATE changed, and the row that failed", func(t *testing.T) {
		h := &events{}
		options := forward()
		options.Logger = slog.New(h)
		i := newInstance(t, options)
		for _, s := range upsertSetUp {
			is.Equal(t, "", i.exec(s).err, s)
		}
		none := "<none>"
		for _, c := range []struct{ src, given, changed, updated, failed string }{
			{"insert into t (k, n) values (4, 4)", "1", "1", none, none},
			{"insert into t (k, n) values (9, null)", "1", "0", none, "1"},
			{"insert into t (k, n) values (5, 5), (6, 6)", "2", "2", none, none},
			{"insert into t (k, n) values (1, 5), (7, 7), (7, 8) on conflict (k) do nothing", "3", "1", "0", none},
			{"insert into t (k, n) values (1, 0), (8, 8), (8, 9), (8, 1) on conflict (k) do update set n = excluded.n where excluded.n > n returning k", "4", "2", "1", none},
			{"insert into t (k, n) values (9, 9), (10, 10), (9, 9), (1, 1)", "4", "0", none, "3"},
			{"insert into t (k, n) values (9, 9), (10, null) on conflict (k) do nothing", "2", "0", "0", "2"},
			{"insert into t (k, n) values (1, 9), (10, null) on conflict (k) do update set n = 5", "2", "0", "0", "2"},
			{"insert into t (k, n) values (9, 9), (10, 'a')", "2", "0", none, none},
			{"insert into nope (k, n) values (9, 9), (10, 10)", "2", "0", none, none},
			{"insert into t (k, n) values (9, 9), (10, 'a') on conflict (k) do nothing", "2", "0", "0", none},
			{"insert into t (k, n) values (9, 9), (10, 'a') on conflict (k) do update set n = 1", "2", "0", "0", none},
			{"update t set n = 1", none, "8", none, none},
		} {
			for _, tx := range []bool{false, true} {
				if tx {
					is.NotError(t, i.c.Begin(t.Context()))
				}
				_, _ = i.c.Exec(t.Context(), c.src)
				e, _ := h.last(t)
				got := []string{}
				for _, name := range []string{"statement.insert.rows", "statement.rows", "statement.insert.updated", "statement.insert.failed_row"} {
					v, ok := e[name]
					if !ok {
						v = none
					}
					got = append(got, v)
				}
				if !tx {
					is.EqualSlice(t, []string{c.given, c.changed, c.updated, c.failed}, got, c.src)
					continue
				}
				// The statement of before is done, so only what the text says holds again.
				is.Equal(t, c.given, got[0], c.src)
				is.NotError(t, i.c.Rollback(t.Context()))
			}
		}
	})
}

// TestInsertAdvice follows the advice of each refusal of a form of an insert, and requires of what s4ql
// then does that it leaves what the refused form leaves in SQLite, and where the message names a
// difference, that both show it.
func TestInsertAdvice(t *testing.T) {
	const ignore = "INSERT OR IGNORE; write ON CONFLICT DO NOTHING, which skips a row for its key and its other unique values, while OR IGNORE also skips a row that has NULL in a NOT NULL column"
	const replace = "write ON CONFLICT (key) DO UPDATE SET, and set every column other than the key to its excluded.column, or DO NOTHING if there is no other column, and before it, for one row at a time and in the same transaction, delete every row with another key that has unique values of it, and delete the rows that reference the row ON DELETE CASCADE, and set the columns of those that do ON DELETE SET NULL to NULL, since REPLACE deletes the row and inserts a new one, which also has the default of a NOT NULL column in place of NULL"
	const notNull = "19/1299: NOT NULL constraint failed: t.n"
	const unique = "19/1555: UNIQUE constraint failed: t.k"
	const other = "19/2067: UNIQUE constraint failed: u.n"
	const key = "19/787: FOREIGN KEY constraint failed"
	const besides = " if no row has unique values that another row has in other columns than those of ON CONFLICT, nor NULL in a NOT NULL column, since "
	const replaces = " then deletes the other row, or gives the column its default"
	const ignoreNothing = "INSERT OR IGNORE with ON CONFLICT; write ON CONFLICT DO NOTHING without columns and without OR IGNORE, which skips a row for its key and its other unique values, while OR IGNORE also skips a row that has NULL in a NOT NULL column"
	const ignoreUpdate = "INSERT OR IGNORE with ON CONFLICT; leave OR IGNORE out" + besides + "OR IGNORE then skips the row"
	const fail = "INSERT OR FAIL; if no row references a later one of the INSERT, insert each row in a statement of its own, in one transaction, with each value that a row or a default computes from the current time given as an argument, all from one reading of the clock, and stop at the first error, and then commit for a NOT NULL or a UNIQUE constraint, which keeps the rows before it, and roll back for any other error, such as that of a FOREIGN KEY, for which INSERT OR FAIL keeps no row either"
	const failUpdate = "INSERT OR FAIL with ON CONFLICT DO UPDATE; leave OR FAIL out, which gives the same rows but where a row breaks a NOT NULL or a UNIQUE constraint that ON CONFLICT does not decide for, since OR FAIL then keeps the rows before it"
	message := func(a answer) string {
		text, _, _ := strings.Cut(a.message, " (at offset ")
		return text
	}
	for _, c := range []struct {
		name string
		// src is the refused text, message what refuses it, and fails its error in SQLite.
		src, message, fails string
		// instead are the statements of the advice, begin, commit, and rollback among them, and last the
		// error of the last statement and of one after "-".
		instead []string
		last    string
		// differs reports whether the rows that the two leave differ.
		differs bool
	}{
		{"or ignore", "insert or ignore into t values (1, 11, 'b'), (3, 30, 'c'), (3, 31, 'd')", ignore, "",
			[]string{"insert into t values (1, 11, 'b'), (3, 30, 'c'), (3, 31, 'd') on conflict do nothing"}, "", false},
		{"or ignore of a row with NULL in a NOT NULL column", "insert or ignore into t values (3, null, 'c'), (4, 40, 'd')", ignore, "",
			[]string{"insert into t values (3, null, 'c'), (4, 40, 'd') on conflict do nothing"}, notNull, true},
		{"or replace", "insert or replace into t values (1, 11, 'b'), (3, 30, 'c'), (3, 31, null)", "INSERT OR REPLACE; " + replace, "",
			[]string{"insert into t values (1, 11, 'b'), (3, 30, 'c'), (3, 31, null) on conflict (k) do update set n = excluded.n, s = excluded.s"}, "", false},
		{"replace of a row without a column, set to its default", "replace into t (k, n) values (1, 11)", "REPLACE; " + replace, "",
			[]string{"insert into t (k, n) values (1, 11) on conflict (k) do update set n = excluded.n, s = excluded.s"}, "", false},
		{"replace in a table of the key alone", "replace into d2 values (1), (2)", "REPLACE; " + replace, "",
			[]string{"insert into d2 values (1), (2) on conflict (k) do nothing"}, "", false},
		{"default values of defaults that are expressions", "insert into d3 default values", "DEFAULT VALUES; name one column and give its default in VALUES, and leave the others out", "",
			[]string{"insert into d3 (k) values ('a' || 'b')"}, "", false},
		{"replace with ON CONFLICT", "replace into t values (1, 11, 'b'), (3, 30, 'c') on conflict (k) do nothing", "REPLACE with ON CONFLICT; write INSERT" + besides + "REPLACE" + replaces, "",
			[]string{"insert into t values (1, 11, 'b'), (3, 30, 'c') on conflict (k) do nothing"}, "", false},
		{"or replace with ON CONFLICT", "insert or replace into t values (1, 11, 'b') on conflict (k) do update set n = excluded.n", "INSERT OR REPLACE with ON CONFLICT; leave OR REPLACE out" + besides + "OR REPLACE" + replaces, "",
			[]string{"insert into t values (1, 11, 'b') on conflict (k) do update set n = excluded.n"}, "", false},
		{"or replace with ON CONFLICT without columns, on a table with another unique column", "insert or replace into u values (2, 7), (3, 3) on conflict do nothing",
			"INSERT OR REPLACE with ON CONFLICT; leave OR REPLACE out if no row has NULL in a NOT NULL column, since OR REPLACE then gives the column its default", "",
			[]string{"insert into u values (2, 7), (3, 3) on conflict do nothing"}, "", false},
		{"or ignore with ON CONFLICT", "insert or ignore into t values (1, 11, 'b') on conflict (k) do update set n = excluded.n", ignoreUpdate, "",
			[]string{"insert into t values (1, 11, 'b') on conflict (k) do update set n = excluded.n"}, "", false},
		{"or ignore with ON CONFLICT DO NOTHING, on a table with another unique column", "insert or ignore into u values (2, 7), (3, 3) on conflict (k) do nothing", ignoreNothing, "",
			[]string{"insert into u values (2, 7), (3, 3) on conflict do nothing"}, "", false},
		// The cases for which the messages give no rewrite, found by the review of 2026-12-25 for DO NOTHING.
		{"replace with ON CONFLICT of a value of another unique column", "replace into u values (2, 7) on conflict (k) do nothing", "REPLACE with ON CONFLICT; write INSERT" + besides + "REPLACE" + replaces, "",
			[]string{"insert into u values (2, 7) on conflict (k) do nothing"}, other, true},
		{"or replace with ON CONFLICT of a value of another unique column", "insert or replace into u values (2, 7) on conflict (k) do nothing", "INSERT OR REPLACE with ON CONFLICT; leave OR REPLACE out" + besides + "OR REPLACE" + replaces, "",
			[]string{"insert into u values (2, 7) on conflict (k) do nothing"}, other, true},
		{"or ignore with ON CONFLICT DO UPDATE of a value of another unique column", "insert or ignore into u values (3, 3), (2, 7) on conflict (k) do update set n = 9", ignoreUpdate, "",
			[]string{"insert into u values (3, 3), (2, 7) on conflict (k) do update set n = 9"}, other, true},
		{"or replace with ON CONFLICT of a NULL in a NOT NULL column", "insert or replace into t values (3, null, 'b') on conflict (k) do nothing", "INSERT OR REPLACE with ON CONFLICT; leave OR REPLACE out" + besides + "OR REPLACE" + replaces, "",
			[]string{"insert into t values (3, null, 'b') on conflict (k) do nothing"}, notNull, true},
		{"or ignore with ON CONFLICT of a NULL in a NOT NULL column", "insert or ignore into t values (3, null, 'b'), (4, 40, 'c') on conflict (k) do nothing", ignoreNothing, "",
			[]string{"insert into t values (3, null, 'b'), (4, 40, 'c') on conflict do nothing"}, notNull, true},
		{"replace without every column set", "replace into t (k, n) values (1, 11)", "REPLACE; " + replace, "",
			[]string{"insert into t (k, n) values (1, 11) on conflict (k) do update set n = excluded.n"}, "", true},
		{"replace of a NULL in a NOT NULL column, which takes its default in SQLite", "replace into t values (1, null, 'b')", "REPLACE; " + replace, "",
			[]string{"insert into t values (1, null, 'b') on conflict (k) do update set n = excluded.n, s = excluded.s"}, notNull, true},
		{"or abort", "insert or abort into t values (3, 30, 'c'), (1, 11, 'b')", "INSERT OR ABORT; leave OR ABORT out, which is what INSERT does", unique,
			[]string{"insert into t values (3, 30, 'c'), (1, 11, 'b')"}, unique, false},
		{"or fail", "insert or fail into t values (3, 30, 'c'), (1, 11, 'b'), (4, 40, 'd')", fail, unique,
			[]string{"begin", "insert into t values (3, 30, 'c')", "-insert into t values (1, 11, 'b')", "commit"}, unique, false},
		{"or fail of a NULL in a NOT NULL column", "insert or fail into t values (3, 30, 'c'), (4, null, 'b')", fail, notNull,
			[]string{"begin", "insert into t values (3, 30, 'c')", "-insert into t values (4, null, 'b')", "commit"}, notNull, false},
		// Found by the review of 2026-12-25: SQLite keeps no row for a broken foreign key.
		{"or fail of a broken foreign key", "insert or fail into c values (1, 1), (2, 2)", fail, key,
			[]string{"begin", "insert into c values (1, 1)", "-insert into c values (2, 2)", "rollback"}, key, false},
		{"or fail of rows whose default reads the time", "insert or fail into w (k) values (3), (4), (3)", fail, "19/1555: UNIQUE constraint failed: w.k",
			[]string{"begin", "insert into w (k, at) values (3, '12:34:56')", "insert into w (k, at) values (4, '12:34:56')", "-insert into w (k, at) values (3, '12:34:56')", "commit"}, "19/1555: UNIQUE constraint failed: w.k", false},
		{"or fail of a value of another type", "insert or fail into t values (3, 30, 'c'), (4, 'x', 'd')", fail, "19/3091: cannot store TEXT value in INT column t.n",
			[]string{"begin", "insert into t values (3, 30, 'c')", "-insert into t values (4, 'x', 'd')", "rollback"}, "not supported", false},
		{"or fail with ON CONFLICT DO NOTHING", "insert or fail into u values (3, 3), (1, 4), (2, 7) on conflict (k) do nothing", fail, other,
			[]string{"begin", "insert into u values (3, 3) on conflict (k) do nothing", "insert into u values (1, 4) on conflict (k) do nothing", "-insert into u values (2, 7) on conflict (k) do nothing", "commit"}, other, false},
		{"or fail with ON CONFLICT DO UPDATE", "insert or fail into u values (3, 3), (1, 4) on conflict (k) do update set n = excluded.n", failUpdate, "",
			[]string{"insert into u values (3, 3), (1, 4) on conflict (k) do update set n = excluded.n"}, "", false},
		{"or fail with ON CONFLICT DO UPDATE that breaks a constraint", "insert or fail into u values (3, 3), (1, 4) on conflict (k) do update set n = 3", failUpdate, other,
			[]string{"insert into u values (3, 3), (1, 4) on conflict (k) do update set n = 3"}, other, false},
		{"or fail with ON CONFLICT DO UPDATE and a value of another unique column", "insert or fail into u values (3, 3), (2, 7) on conflict (k) do update set n = 9", failUpdate, other,
			[]string{"insert into u values (3, 3), (2, 7) on conflict (k) do update set n = 9"}, other, true},
		{"or rollback", "insert or rollback into t values (3, 30, 'c'), (1, 11, 'b')",
			"INSERT OR ROLLBACK; leave OR ROLLBACK out and roll the transaction back when INSERT fails", unique,
			[]string{"insert into t values (3, 30, 'c'), (1, 11, 'b')"}, unique, false},
		{"select", "insert into t select k + 10, n, s from t where n > 5 order by k", "INSERT with SELECT; read the rows with SELECT and insert them with one INSERT of several rows", "",
			[]string{"insert into t values (11, 10, 'a'), (12, 20, null)"}, "", false},
		{"default values", "insert into d default values", "DEFAULT VALUES; name one column and give its default in VALUES, and leave the others out", "",
			[]string{"insert into d (k) values (5)"}, "", false},
	} {
		t.Run("should follow the advice for "+c.name, func(t *testing.T) {
			i, o := newInstance(t, engine.Options{}), newOracle(t)
			for _, src := range []string{
				"create table t (k int primary key, n int not null default 7, s text default 'z') strict, without rowid",
				"create table d (k int primary key default 5, v text default 'v') strict, without rowid",
				"create table d2 (k int primary key) strict, without rowid",
				"create table d3 (k text primary key default ('a' || 'b'), v text default ('v' || 'w')) strict, without rowid",
				"insert into t values (1, 10, 'a'), (2, 20, null)",
				"insert into d2 values (1)",
				"create table w (k int primary key, at text default (strftime('%H:%M:%S', 'now'))) strict, without rowid",
				"create table u (k int primary key, n int unique) strict, without rowid",
				"insert into u values (1, 7)",
				"create table c (k int primary key, a int references d2 (k)) strict, without rowid",
			} {
				is.Equal(t, "", i.exec(src).err, src)
				is.Equal(t, "", o.run(t, src).err, src)
			}
			before := i.state()
			a := i.exec(c.src)
			is.Equal(t, "s4ql: not supported: "+c.message, message(a))
			is.Equal(t, before, i.state())
			is.Equal(t, c.fails, o.run(t, c.src).err)
			for n, src := range c.instead {
				// A statement of the advice runs later than the refused one.
				i.clock.set(standing.Add(time.Duration(n+1) * time.Minute))
				src, fails := strings.CutPrefix(src, "-")
				switch src {
				case "begin":
					is.NotError(t, i.c.Begin(t.Context()))
					continue
				case "commit":
					is.NotError(t, i.c.Commit(t.Context()))
					continue
				case "rollback":
					is.NotError(t, i.c.Rollback(t.Context()))
					continue
				}
				want := ""
				if fails || n == len(c.instead)-1 {
					want = c.last
				}
				is.Equal(t, want, i.exec(src).err, src)
			}
			is.Equal(t, !c.differs, o.state(t) == i.state(), "SQLite has\n"+o.state(t)+"and s4ql\n"+i.state())
		})
	}

	t.Run("should follow the advice for a select with the rows that it reads", func(t *testing.T) {
		d := newDuo(t, 0, "create table a (k int primary key, s text) strict, without rowid", "create table b (k int primary key, s text) strict, without rowid",
			"insert into a values (1, 'x'), (2, null), (3, 'z')", "insert into b values (9, 'old')")
		is.Equal(t, "", d.o.run(t, "insert into b select k, s from a where k > 1").err)
		is.NotError(t, d.i.c.Begin(t.Context()))
		rows, err := d.i.c.Query(t.Context(), "select k, s from a where k > 1")
		is.NotError(t, err)
		var places []string
		var args []*s4qlpb.Value
		for row, err := range rows.All() {
			is.NotError(t, err)
			places = append(places, "(?, ?)")
			for _, v := range row {
				args = append(args, proto.CloneOf(v))
			}
		}
		_, err = d.i.c.Exec(t.Context(), "insert into b values "+strings.Join(places, ", "), args...)
		is.NotError(t, err)
		is.NotError(t, d.i.c.Commit(t.Context()))
		is.Equal(t, d.o.state(t), d.i.state())
	})

	t.Run("should follow the advice for VALUES and WITH as a statement", func(t *testing.T) {
		d := newDuo(t, 0, "create table a (k int primary key) strict, without rowid", "insert into a values (1), (2), (3)")
		is.Equal(t, "s4ql: not supported: VALUES as a statement; write SELECT with the values of one row, without FROM, once for each row, with UNION ALL between them", message(d.i.query("values (1, 'a'), (2, 'b')")))
		var rows []string
		for _, src := range []string{"select 1, 'a'", "select 2, 'b'"} {
			rows = append(rows, d.i.query(src).rows...)
		}
		is.EqualSlice(t, d.o.run(t, "values (1, 'a'), (2, 'b')").rows, rows)

		const with = "with m as (select max(k) as n from a) select k from a where k = (select n from m)"
		is.Equal(t, "s4ql: not supported: CTE in a subquery; run the subquery in a statement of its own, with its CTE before it, and give its value as an argument, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments", message(d.i.query(with)))
		is.EqualSlice(t, []string{"3"}, d.i.query("with m as (select max(k) as n from a) select n from m").rows)
		is.EqualSlice(t, d.o.run(t, with).rows, d.i.query("select k from a where k = ?", int64(3)).rows)
	})
}

// TestEngine_insertRows_limits checks what limits a batch: the statement's budget of buffered rows,
// for its RETURNING alone, the largest commit object of the store, and the length of a row.
func TestEngine_insertRows_limits(t *testing.T) {
	const table = "create table t (k int primary key, v text) strict, without rowid"
	batch := func(n, from, length int) (string, []*s4qlpb.Value) {
		var args []*s4qlpb.Value
		for row := range n {
			args = append(args, s4qlpb.Value_builder{Integer: new(int64(from + row))}.Build(), s4qlpb.Value_builder{Text: new(strings.Repeat("x", length))}.Build())
		}
		return "insert into t values " + strings.TrimSuffix(strings.Repeat("(?, ?), ", n), ", "), args
	}

	t.Run("should keep the rows of RETURNING in the budget of the statement, fail with ErrSpoolLimit above it, and write nothing then", func(t *testing.T) {
		i := &instance{t: t, host: sim.NewFree(sim.Buggify{}), dir: t.TempDir(), spoolLimit: 100_000}
		i.store = simstore.New(i.host, simstore.Options{})
		i.open(true, engine.Options{})
		is.Equal(t, "", i.exec(table).err)
		src, args := batch(90, 0, 1000)
		_, err := i.c.Exec(t.Context(), src+" returning *", args...)
		is.NotError(t, err)
		src, args = batch(110, 1000, 1000)
		for _, tx := range []bool{false, true} {
			if tx {
				is.NotError(t, i.c.Begin(t.Context()))
			}
			for _, tail := range []string{" returning *", " returning v", " on conflict (k) do nothing returning *"} {
				_, err = i.c.Query(t.Context(), src+tail, args...)
				is.Error(t, core.ErrSpoolLimit, err)
				is.EqualSlice(t, []string{"90"}, i.query("select count(*) from t").rows)
			}
			// Without RETURNING, and with its keys alone, the batch buffers less.
			if tx {
				is.NotError(t, i.c.Rollback(t.Context()))
			}
		}
		_, err = i.c.Exec(t.Context(), src, args...)
		is.NotError(t, err)
		src, args = batch(110, 2000, 1000)
		rows, err := i.c.Query(t.Context(), src+" returning k", args...)
		is.NotError(t, err)
		is.NotError(t, rows.Close())
		is.EqualSlice(t, []string{"310"}, i.query("select count(*) from t").rows)
	})

	t.Run("should fail with ErrTooLarge where the store does not take the commit object of the batch, write nothing, and take the batch in parts", func(t *testing.T) {
		i := newInstanceOn(t, simstore.Options{MaxSize: 64 << 10})
		is.Equal(t, "", i.exec(table).err)
		src, args := batch(100, 0, 1000)
		res, err := i.c.Exec(t.Context(), src, args...)
		is.Error(t, engine.ErrTooLarge, err)
		is.Equal(t, engine.Result{SetsChanges: true}, res)
		is.EqualSlice(t, []string{"0"}, i.query("select count(*) from t").rows)
		for part := range 4 {
			src, args := batch(25, 25*part, 1000)
			_, err := i.c.Exec(t.Context(), src, args...)
			is.NotError(t, err)
		}
		is.EqualSlice(t, []string{"100"}, i.query("select count(*) from t").rows)
	})

	t.Run("should measure a literal and a record that are too long when their row comes, and with RETURNING before the first row", func(t *testing.T) {
		long, half := strings.Repeat("l", 1001), strings.Repeat("h", 600)
		setup := []string{"create table t (k int primary key, v text, w text) strict, without rowid", "insert into t values (1, 'a', 'b')"}
		for _, c := range []struct{ src, want string }{
			{"insert into t values (2, 'a', null), (3, '" + long + "', null)", tooBig},
			{"insert into t values (1, 'a', null), (3, '" + long + "', null)", "19/1555: UNIQUE constraint failed: t.k"},
			{"insert into t values (1, 'a', null), (3, '" + long + "', null) returning k", tooBig},
			{"insert into t values (2, '" + half + "', '" + half + "'), (3, 'a', 'a')", tooBig},
		} {
			d := newDuo(t, 1000, setup...)
			before := d.i.state()
			d.run(c.src).is(c.want)
			is.Equal(t, before, d.i.state())
			is.Equal(t, d.o.state(t), d.i.state())
		}
	})
}

// insertWalk is what [pair.walkInsert] finds of an insert of several rows before the pair runs it.
type insertWalk struct {
	s    *stmt.Insert
	args []any
	// draws is the number of draws of random bytes that the instance had made, and calls the number of
	// calls of randomblob in the defaults that each row computes, or -1 where the walk does not know.
	draws, calls int
	// walk is what the inserts of the rows do, or nil where none of them runs: SQLite does not prepare
	// the statement, or refuses the write, or s4ql refuses an argument.
	walk *stmttest.InsertWalk
	// before reports whether the statement fails before it writes a row, by a rule that [pair.step]
	// checks: a refusal, a literal or an argument that is too long, or an expression that fails for
	// whatever row.
	before bool
	// refused reports whether s4ql refuses the statement, so that it computes nothing.
	refused bool
	// long reports whether the row that fails has a literal that is too long, which the engine measures
	// before it computes the defaults of the row.
	long bool
}

// walkInsert of the call c, before the pair runs it: nil for every call but an insert of several rows. It
// is nil too for one with a RETURNING that [pair.checkReturning] judges, which names the row that fails.
func (p *pair) walkInsert(c stmttest.Call) *insertWalk {
	p.t.Helper()
	parsed, _ := stmt.Check(c.Src)
	s, ok := parsed.(*stmt.Insert)
	if !ok || s.More == nil || returnsMore(s) {
		return nil
	}
	w := p.newInsertWalk(c.Src, s, oracleArgs(c.Args))
	if p.i.events != nil {
		p.i.events.keep(true)
	}
	return w
}

// newInsertWalk of the insert s of several rows, of the text src with the arguments args as SQLite
// binds them, on SQLite's database before it.
func (p *pair) newInsertWalk(src string, s *stmt.Insert, args []any) *insertWalk {
	t, o := p.t, p.o
	t.Helper()
	w := &insertWalk{s: s, args: args, calls: -1}
	if p.i.random != nil {
		w.draws, _ = p.i.random.drawn()
	}
	if p.readOnly || len(w.args) != s.Parameters() || slices.ContainsFunc(w.args, func(a any) bool { return refusal(a) != "" }) || o.prepare(t, src) != nil {
		return w
	}
	_, columns := o.columns(t, s.Table.Value)
	positions, _ := stmttest.Positions(columns, s)
	w.calls = 0
	for at, column := range columns {
		if e, ok := stmttest.DefaultExpression(column.Type, column.Default); ok && !slices.Contains(positions, at) {
			w.calls += randomCalls(e)
		}
	}
	for _, a := range s.Conflict.Set {
		if a.Value.Expression.Random() {
			w.calls = -1
		}
	}
	for _, a := range s.Conflict.Where {
		if a.Expression.Random() || a.Value.Expression.Random() {
			w.calls = -1
		}
	}
	refused := false
	long := s.Returning.Present() && p.i.limit > 0 && slices.ContainsFunc(slices.Concat(s.Rows()...), func(v stmt.Term) bool { return byteLength(v.Value) > p.i.limit })
	w.refused, w.before = p.insertEarly(s, src, w.args, p.walkQuery(&refused))
	w.before = w.before || long || p.leafTooLong(s, w.args)
	if refused || w.before {
		// SQLite refuses a query of the rules, which then do not say what fails, or no row is written:
		// then no insert of a row says anything, and SQLite refuses to bind an argument that is too long
		// to a query of the walk, as it does to the statement.
		return w
	}
	before, _ := o.changes(t)
	defer o.setChanges(t, before)
	stop := func(r stmttest.InsertRow) (bool, string) {
		if p.i.limit > 0 && slices.ContainsFunc(r.S.Values, func(v stmt.Term) bool { return byteLength(v.Value) > p.i.limit }) {
			w.long = true
			return true, tooBig
		}
		return p.upsertQuirk(r.Src, r.S, columns, r.Args, nil), ""
	}
	walk := p.walkRows(s, src, columns, w.args, stop)
	if walk.Err == tooBig && s.Returning.Present() {
		// SQLite refuses a row of RETURNING whose record is too long, and s4ql measures none.
		bare, src := *s, src[:s.Returning.Span.Start]+src[s.Returning.Span.End:]
		bare.Returning = stmt.Returning{}
		walk = p.walkRows(&bare, src, columns, w.args, stop)
		walk.Rows = nil
	}
	w.walk = &walk
	return w
}

// insertEarly reports of the insert s, which SQLite prepares, of the text src with the arguments args,
// whether s4ql refuses it, for the type of a value or for what its DO UPDATE does, and whether that, a
// default of its first row, or a part of DO UPDATE without a column fails it before it writes a row.
// It queries SQLite with query.
func (p *pair) insertEarly(s *stmt.Insert, src string, args []any, query func(src string, args []any) ([]string, error)) (refused, early bool) {
	p.t.Helper()
	table, columns := p.o.columns(p.t, s.Table.Value)
	refused = len(stmttest.UpsertRefusals(table, columns, s, args, false)) > 0 || typeRule(p.t, p.o, src, args) != ""
	_, _, dflt, _ := stmttest.DefaultFailure(columns, s, p.o.limit, query)
	parts, _ := stmttest.UpsertPartsFailure(s, args, p.o.limit, query)
	return refused, refused || dflt != nil || parts != nil
}

// rowsSlip reports whether the insert s of several rows, of the text src with the arguments args, which
// the engine refused with `string or blob too big` and SQLite did not, has a row whose record is too
// long by SQLite's own measure of that row where no record comes before it, which it always takes: the
// record of the values, which a RETURNING needs of every row first, or that of the row, the first
// error of the rows one after another. See [pair.recordSlips].
func (p *pair) rowsSlip(s *stmt.Insert, src string, args []any) bool {
	t, o := p.t, p.o
	t.Helper()
	_, columns := o.columns(t, s.Table.Value)
	rows, err := stmttest.InsertRows(s, src, args)
	is.NotError(t, err)
	if s.Returning.Present() {
		// The values alone, which SQLite writes to a table of its own here too: no other record is
		// measured, and the last insert rowid stays.
		for _, r := range rows {
			n := 0
			for _, v := range r.S.Values {
				if v.Parameter > 0 {
					n++
				}
			}
			values := r.Src[r.S.Values[0].Span.Start:r.S.Values[len(r.S.Values)-1].Span.End]
			a := o.run(t, "with v as materialized (values ("+values+")) select * from v", r.Args[:n]...)
			if a.err == tooBig {
				return true
			}
		}
		bare := *s
		src, bare.Returning = src[:s.Returning.Span.Start]+src[s.Returning.Span.End:], stmt.Returning{}
		s = &bare
	}
	w := p.walkRows(s, src, columns, args, nil)
	return w.Failed > 1 && w.Err == tooBig
}

// TestInsertWalk checks that the walk of an insert of several rows runs no insert of a row where the
// statement fails before its rows for an argument longer than the length limit, which SQLite refuses to
// bind to a query of the walk too.
func TestInsertWalk(t *testing.T) {
	t.Run("should leave an insert with an argument that is too long to the rules before the rows", func(t *testing.T) {
		p := newPair(t, newInstanceLimited(t, engine.Options{}, nil, 1000), tally{})
		setup := "create table t (k int primary key, v blob, n int) strict, without rowid"
		is.Equal(t, "", p.step(stmttest.Call{Src: setup}))
		is.Equal(t, "", p.last.err)
		src := "insert into t values (1, x'00', 1), (1, x'01', 2) on conflict (k) do update set n = 3 where v = ? and excluded.n * ? > 0"
		for _, n := range []int{1000, 1001} {
			args := []any{make([]byte, n), int64(2)}
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Args: args}))
			is.Equal(t, map[bool]string{true: tooBig}[n > 1000], p.last.err, n)
		}
	})
	t.Run("should keep the count of changes for an argument that is too long, and set it to 0 for a literal", func(t *testing.T) {
		p := newPair(t, newInstanceLimited(t, engine.Options{}, nil, 1000), tally{})
		exec := func(src, err string, changes int64, args ...any) {
			t.Helper()
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Args: args}))
			is.Equal(t, err, p.last.err)
			counted, _ := p.o.changes(t)
			is.Equal(t, changes, counted)
			is.Equal(t, changes, p.i.changes)
		}
		exec("create table t (k int primary key, v text) strict, without rowid", "", 0)
		exec("insert into t values (1, 'a'), (2, 'b')", "", 2)
		long := strings.Repeat("h", 1001)
		upsert := " on conflict (k) do update set v = excluded.v where v = ?"
		exec("insert into t values (3, 'c'), (1, 'd')"+upsert, tooBig, 2, long)
		exec("insert into t values (3, 'c'), (1, '"+long+"')"+upsert, tooBig, 2, long)
		exec("insert into t values (3, 'c'), (1, '"+long+"')"+upsert, tooBig, 0, "a")
	})
}

// TestRowsSlip checks what [pair.rowsSlip] excuses: a record of the values that is too long, and no
// record of a row of RETURNING.
func TestRowsSlip(t *testing.T) {
	half := strings.Repeat("h", 600)
	for _, c := range []struct {
		name, src string
		want      bool
	}{
		{"not excuse a record of RETURNING that is too long", "insert into t values (1, 'x'), (2, '" + half + "') returning v, v ;", false},
		{"not excuse a record of RETURNING behind rows that succeed", "insert into t values (2, 'x'), (3, '" + half + "') returning v, v", false},
		{"not excuse a record that a default makes too long, behind a row that fails", "insert into d (k, v) values (1, 'x'), (2, '" + half + "') returning k", false},
		{"excuse a record of the values that is too long, also behind a row that fails", "insert into t values (1, 'x'), (2, '" + half + half + "') returning k ;", true},
		{"not excuse a record of DO UPDATE that is too long", "insert into t values (2, 'x'), (3, '" + half + "') on conflict (k) do update set v = v || excluded.v returning k", false},
		{"excuse a record of the row that is too long", "insert into t values (2, 'x'), (3, '" + half + half + "')", true},
		{"not excuse a record behind a row that fails", "insert into t values (1, 'x'), (3, '" + half + half + "')", false},
	} {
		t.Run("should "+c.name, func(t *testing.T) {
			p := newPair(t, newInstanceLimited(t, engine.Options{}, nil, 1000), tally{})
			for _, src := range []string{
				"create table t (k int primary key, v text) strict, without rowid", "insert into t values (1, 'a')",
				"create table d (k int primary key, v text, w text default '" + half + "') strict, without rowid", "insert into d values (1, 'a', 'b')",
			} {
				is.Equal(t, "", p.i.exec(src).err)
				is.Equal(t, "", p.o.run(t, src).err)
			}
			s, err := stmt.Check(c.src)
			is.NotError(t, err)
			is.Equal(t, c.want, p.rowsSlip(s.(*stmt.Insert), c.src, nil))
			_, rowid := p.o.changes(t)
			is.Equal(t, int64(0), rowid)
		})
	}
	t.Run("should measure a record of the values as SQLite measures that of a first row", func(t *testing.T) {
		p := newPair(t, newInstanceLimited(t, engine.Options{}, nil, 1000), tally{})
		is.Equal(t, "", p.o.run(t, "create table t (k int primary key, v text) strict, without rowid").err)
		outcomes := map[bool]int{}
		for n := 985; n <= 1000; n++ {
			src := "insert into t values (1, '" + strings.Repeat("h", n) + "'), (2, 'x') returning k"
			s, err := stmt.Check(src)
			is.NotError(t, err)
			slips := p.rowsSlip(s.(*stmt.Insert), src, nil)
			is.Equal(t, p.o.run(t, src).err == tooBig, slips, n)
			is.Equal(t, "", p.o.run(t, "delete from t").err)
			outcomes[slips]++
		}
		is.True(t, outcomes[true] > 0 && outcomes[false] > 0)
	})
}

// randomCalls is the number of calls of randomblob in e.
func randomCalls(e stmt.Expression) int {
	n := 0
	if e.Kind == stmt.ExprCall && e.Function == stmt.FuncRandomblob {
		n++
	}
	for _, o := range e.Operands {
		n += randomCalls(o)
	}
	return n
}

// walkRows is [stmttest.WalkInsert] of the insert s on SQLite.
func (p *pair) walkRows(s *stmt.Insert, src string, columns []stmttest.TableColumn, args []any, stop func(r stmttest.InsertRow) (bool, string)) stmttest.InsertWalk {
	t, o := p.t, p.o
	t.Helper()
	rows, err := stmttest.InsertRows(s, src, args)
	is.NotError(t, err)
	w, err := stmttest.WalkInsert(rows, stmttest.KeyNames(columns), func(src string, args []any) ([]string, int64, string) {
		a := o.run(t, src, args...)
		changes, _ := o.changes(t)
		return a.rows, changes, a.err
	}, stop)
	is.NotError(t, err)
	return w
}

// rowsQuirk is [pair.upsertQuirk] for the upsert s of several rows: whether the first row for which
// SQLite shows the quirk of an operator of DO UPDATE, on the table as the rows before it leave it,
// shows that of ee, or of any operator for a nil ee.
func (p *pair) rowsQuirk(src string, s *stmt.Insert, columns []stmttest.TableColumn, args []any, ee *expr.Error) bool {
	p.t.Helper()
	if own, _ := stmt.Check(src); own != nil {
		// The offsets of s may be those of another text of the same statement than src.
		s = own.(*stmt.Insert)
	}
	before, _ := p.o.changes(p.t)
	defer p.o.setChanges(p.t, before)
	shows := false
	p.walkRows(s, src, columns, args, func(r stmttest.InsertRow) (bool, string) {
		if !p.upsertQuirk(r.Src, r.S, columns, r.Args, nil) {
			return false, ""
		}
		shows = true
		if ee != nil {
			alone := *ee
			alone.Span.Start, alone.Span.End = ee.Span.Start+r.Shift, ee.Span.End+r.Shift
			shows = p.upsertQuirk(r.Src, r.S, columns, r.Args, &alone)
		}
		return true, ""
	})
	return shows
}

// checkWalk compares the last answer of the instance, to the call c of an insert of several rows, with
// what w found: its rows of RETURNING in the order of the text, or in its reverse as the engine drew,
// its error, that of the first row that fails, the counts and the row of its event, and the draws of
// random bytes, one for each call in the default of each row. [pair.step] has compared the answer with
// SQLite's own to the whole statement. It counts what the call reaches, and gives what differs, or "".
func (p *pair) checkWalk(c stmttest.Call, w *insertWalk) string {
	p.t.Helper()
	var event map[string]string
	if p.i.events != nil {
		if event = p.i.events.keep(false); event == nil {
			return fmt.Sprintf("the insert of several rows %q with %#v: it logs no event", c.Src, c.Args)
		}
	}
	return p.judgeWalk(c, w, p.last, event)
}

// judgeWalk is [pair.checkWalk] of the answer got and the attributes of the event of the insert, nil
// where the test keeps none.
func (p *pair) judgeWalk(c stmttest.Call, w *insertWalk, got answer, event map[string]string) string {
	p.t.Helper()
	fail := func(format string, args ...any) string {
		return fmt.Sprintf("the insert of several rows %q with %#v: ", c.Src, c.Args) + fmt.Sprintf(format, args...)
	}
	if event != nil {
		if n := fmt.Sprint(len(w.s.Rows())); event["statement.insert.rows"] != n {
			return fail("its event has %q rows, and its text %v", event["statement.insert.rows"], n)
		}
	}
	failed := event["statement.insert.failed_row"]
	if updated, ok := event["statement.insert.updated"]; event != nil && (ok != w.s.Conflict.Present() || got.err != "" && ok && updated != "0") {
		return fail("its event has %q updated rows, and it gives %v", updated, got)
	}
	shape := stmttest.InsertShape(w.s)
	outcome := "ok"
	if got.err != "" {
		outcome = messageKind(got.err)
	}
	where := ""
	if p.inTx {
		where = map[bool]string{true: " in a read-only transaction", false: " in a write transaction"}[p.readOnly]
	}
	if where != "" {
		p.count("rows: insert" + where + ": " + outcome)
	}
	if got.err == tooBig && w.s.Returning.Present() && failed == "" {
		// SQLite writes the values of every row to a table of its own before the first row, and gives
		// this error of a record there, which [pair.step] has compared.
		w.before = true
	}
	if w.walk == nil || w.before {
		if failed != "" {
			return fail("its event names the row %v, and it fails before its rows", failed)
		}
		if w.refused && p.i.random != nil {
			if draws, _ := p.i.random.drawn(); draws != w.draws {
				return fail("it is refused after %v draws of random bytes", draws-w.draws)
			}
		}
		if w.before && got.err == "" {
			return fail("it succeeds, and by the rules it fails before its rows")
		}
		p.count("rows: fails before its rows: " + outcome)
		return ""
	}
	walk := w.walk
	reached := len(w.s.Rows())
	switch {
	case walk.Failed == 0 && got.err != "":
		return fail("it gives %v, and by its rows none fails", got)
	case walk.Failed == 0 && got.err == "" && p.i.changes != walk.Changes:
		return fail("it counts %v changes, and its rows %v", p.i.changes, walk.Changes)
	case walk.Failed > 0 && walk.Err == "" && got.err != evaluationError:
		return fail("it gives %v, and by the rules an operator of DO UPDATE fails on the row %v", got, walk.Failed)
	case walk.Failed > 0 && walk.Err != "" && got.err != walk.Err:
		return fail("it gives %v, and its row %v %v", got, walk.Failed, walk.Err)
	case walk.Failed > 0:
		reached = walk.Failed
		on := ": fails on " + map[bool]string{true: "the first row", false: "a later row"}[reached == 1]
		p.count("rows: " + shape + on)
		p.count("rows: " + strings.TrimSuffix(shape, " with RETURNING") + on + ": " + outcome)
	}
	if want := map[bool]string{true: fmt.Sprint(walk.Failed)}[walk.Failed > 0]; event != nil && failed != want {
		return fail("its event has the row %q as the one that failed, and by its rows it is %q", failed, want)
	}
	if updated := event["statement.insert.updated"]; event != nil && w.s.Conflict.Present() && updated != fmt.Sprint(walk.Updated) {
		return fail("its event has %q updated rows, and by its rows it is %v", updated, walk.Updated)
	}
	computed := reached
	if w.long {
		computed--
	}
	draws := w.draws + w.calls*computed
	if p.i.random != nil && w.calls >= 0 {
		draws, _ = p.i.random.drawn()
	}
	if w.calls >= 0 && draws-w.draws != w.calls*computed {
		return fail("it draws random bytes %v times for the defaults of %v rows with %v calls each", draws-w.draws, computed, w.calls)
	} else if w.calls > 0 && got.err == "" {
		p.count("rows: a default with randomblob for each row")
	}
	if got.err == "" {
		p.count("rows: " + shape + ": ok")
	}
	if got.err != "" {
		if walk.Failed > 1 && p.inTx && p.i.c != nil {
			// The rows before the one that failed are taken back, and the transaction goes on.
			src := "select * from " + stmttest.Quote(w.s.Table.Value)
			if got, want := p.i.queryValues(src, nil), p.o.run(p.t, src); got.String() != want.String() {
				return fail("the transaction then reads %v from the table, and in SQLite %v", got, want)
			}
			p.count("rows: table read back in a write transaction after a later row failed: " + outcome)
		}
		return ""
	}
	if c.Query && walk.Rows != nil {
		want := slices.Clone(walk.Rows)
		if got.backward == nil {
			return fail("its rows have no direction")
		}
		if *got.backward {
			slices.Reverse(want)
		}
		if !slices.Equal(got.rows, want) {
			return fail("it gives the rows %v, and its rows in the order of the text %v, backward: %v", got.rows, walk.Rows, *got.backward)
		}
		if len(want) > 1 && !slices.Equal(want, walk.Rows) == *got.backward {
			p.count("rows: RETURNING in the " + map[bool]string{true: "reverse of the order", false: "order"}[*got.backward] + " of the text")
		}
	}
	if walk.Met > 0 {
		p.count("rows: " + shape + " whose row meets an earlier one")
	}
	if walk.Updated > 0 {
		p.count("rows: " + shape + " that changes a row")
	}
	if int64(reached) > walk.Changes && walk.Changes > 0 {
		p.count("rows: " + shape + " that writes some of its rows")
	}
	if reached > 30 {
		p.count("rows: " + shape + " of more than 30 rows")
	}
	if len(w.args) > 0 {
		p.count("rows: " + shape + " with parameters")
	}
	return ""
}
