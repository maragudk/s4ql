package engine_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// inSetUp is the table of [TestEngine_in]: a column of each type beside the key, with an index
// on the text, an index on the integer, and a composite index whose second column is the integer, and
// rows with NULL in each column that takes it.
var inSetUp = []string{
	"create table t (k int primary key, a int, r real, s text, b blob, n int not null) strict, without rowid",
	"create index t_a on t (a)",
	"create index t_s on t (s)",
	"create index t_na on t (n, a)",
	"insert into t values (1, 10, 1.5, 'x', x'01', 1)",
	"insert into t values (2, 20, -0.0, 'y', x'02', 1)",
	"insert into t values (3, 30, null, 'Y', x'', 2)",
	"insert into t values (4, null, 4.5, null, null, 2)",
	"insert into t values (5, 10, 5.5, 'z', x'05', 3)",
	"create table u (k int primary key, a int) strict, without rowid",
	"insert into u values (1, 10)",
	"insert into u values (2, null)",
}

func TestEngine_in(t *testing.T) {
	t.Run("should give SQLite's rows for IN and NOT IN of every type, with NULL, duplicates, one element, and elements of every kind", func(t *testing.T) {
		d := newDuo(t, 0, inSetUp...)
		for _, c := range []struct {
			src  string
			args []any
		}{
			// glue's statement, with arguments of each kind.
			{"select k from t where k in (?, ?)", []any{int64(2), int64(4)}},
			{"select k from t where k in (?, ?)", []any{int64(9), nil}},
			{"select k from t where r in (?, ?) order by k", []any{1.5, 0.0}},
			{"select k from t where s in (?, ?) order by k", []any{"y", "Y"}},
			{"select k from t where b in (?, ?) order by k", []any{[]byte{1}, []byte{}}},
			{"select k from t where a in (?) order by k", []any{nil}},
			// Every type against a list of literals of its type.
			{"select k from t where a in (10, 30) order by k", nil},
			{"select k from t where r in (-0.0, 4.5) order by k", nil},
			{"select k from t where s in ('x', 'z', 'Z') order by k", nil},
			{"select k from t where b in (x'02', x'') order by k", nil},
			{"select k from t where n in (2) order by k", nil},
			// NULL as x, as an element, and both, with and without a match.
			{"select k from t where a in (10, null) order by k", nil},
			{"select k from t where a in (null) order by k", nil},
			{"select k from t where a not in (10, null) order by k", nil},
			{"select k from t where a not in (10, 20) order by k", nil},
			{"select k from t where s not in ('x') order by k", nil},
			{"select k from t where a not in (null) order by k", nil},
			// Duplicates and one element.
			{"select k from t where a in (10, 10, 10) order by k", nil},
			{"select k from t where k in (3, 3)", nil},
			{"select k from t where k in (3)", nil},
			// Elements that are columns, arithmetic, and text functions.
			{"select k from t where a in (k * 10, n * 10) order by k", nil},
			{"select k from t where k in (n, n + 1) order by k", nil},
			{"select k from t where a in (? + 10, ? * 2) order by k", []any{int64(10), int64(15)}},
			{"select k from t where s in (lower(?), lower(s)) order by k", []any{"Y"}},
			{"select k from t where s in (hex(b), 'x') order by k", nil},
			{"select k from t where lower(s) in ('y') order by k", nil},
			{"select k from t where a + 1 in (11, 31) order by k", nil},
			{"select k from t where -k in (-1, -5) order by k", nil},
			// With other conditions on either side.
			{"select k from t where n = 1 and a in (10, 20, 30) order by k", nil},
			{"select k from t where a in (10, 20, 30) and n = 1 order by k", nil},
			{"select k from t where a in (10, 30) and s not in ('Y') and k > 0 order by k", nil},
			// ORDER BY, LIMIT, and LIMIT 0.
			{"select k from t where a in (10, 20, 30) order by a desc, k limit 2", nil},
			{"select k from t where a in (10, 20, 30) order by k limit 0", nil},
			{"select k, a from t where a in (30, 10) order by k desc limit 1", nil},
			// The LIMIT counts the rows that IN keeps, not the rows that the access reads.
			{"select k from t where a in (20, 30) order by k limit 2", nil},
			{"select k from t where a in (10) and k > 0 order by k desc limit 2", nil},
			// In a subquery.
			{"select k from t where exists (select * from u where a in (10, ?)) order by k", []any{int64(5)}},
			{"select k from t where exists (select * from u where a not in (10, 20)) order by k", nil},
			{"select k from t where a = (select a from u where k in (1, 3)) order by k", nil},
			{"select k from t where a = (select a from u where a not in (20) order by k limit 1) order by k", nil},
			// As a value of the select list.
			{"select k, a in (10, 20), a not in (10, null), s in ('x', ?), b in (b) from t order by k", []any{nil}},
			{"select 1 in (1, 2), 3 in (1, 2), null in (1), 1 in (2, null), 1 not in (2, null), ? in (?, 5)", []any{int64(5), int64(4)}},
			{"select k, -k in (-1, -2), lower(s) in ('y') from t order by k", nil},
		} {
			got := d.run(c.src, c.args...)
			is.Equal(t, "", got.got.err, fmt.Sprint(c.src, ": ", got.got.message))
		}
	})

	t.Run("should change each row that IN finds once, in an update that changes the column that it tests, a delete, and DO UPDATE", func(t *testing.T) {
		d := newDuo(t, 0, inSetUp...)
		for _, c := range []struct {
			src  string
			args []any
		}{
			{"update t set a = a + 10 where a in (10, 20, 30)", nil},
			{"update t set k = k + 10 where k in (1, 2, 11)", nil},
			{"update t set s = 'w' where s not in ('w', 'Y') and k in (?, ?, ?)", []any{int64(4), int64(5), int64(12)}},
			{"delete from t where a in (20, 40) returning k", nil},
			{"insert into t values (3, 1, 1.0, 'q', x'03', 1) on conflict (k) do update set a = 99 where excluded.a in (1, 2)", nil},
			{"insert into t values (5, 1, 1.0, 'p', x'04', 1) on conflict (k) do update set a = 98 where a in (1, 2) and excluded.s not in ('p')", nil},
			{"insert into t values (5, 7, 1.0, 'p', x'04', 1) on conflict (k) do update set a = 97 where excluded.a in (a, 7)", nil},
			{"delete from t where k not in (13, 3)", nil},
		} {
			got := d.run(c.src, c.args...)
			is.Equal(t, "", got.got.err, fmt.Sprint(c.src, ": ", got.got.message))
			d.same()
		}
	})

	t.Run("should take the longest list, of as many parameters as SQLite takes", func(t *testing.T) {
		d := newDuo(t, 0, inSetUp...)
		args := make([]any, 32766)
		for i := range args {
			args[i] = int64(i % 7)
		}
		src := "select k from t where k in (" + strings.TrimSuffix(strings.Repeat("?, ", len(args)), ", ") + ")"
		d.run(src, args...).ok()
		d.run(src+" and k not in (?)", append(args, int64(1))...).is("not supported")
	})

	t.Run("should look the values of IN up by the key or an index, and leave an IN that serves neither to the filter", func(t *testing.T) {
		h := &events{}
		i := newInstance(t, engine.Options{Logger: slog.New(h)})
		for _, src := range inSetUp {
			is.Equal(t, "", i.exec(src).err, src)
		}
		for _, c := range []struct{ src, want string }{
			{"select k from t where k in (1, 2)", "primary_key reads 2 gives 1 2"},
			{"select k from t where k in (2, 9, 1, null, 2, 1 + 1)", "primary_key reads 2 gives 1 2"},
			{"select k from t where a in (10, 20)", "index t_a reads 3 gives 1 2 5"},
			{"select k from t where s in ('x')", "index t_s reads 1 gives 1"},
			{"select k from t where a in (10) and n = 3", "index t_na reads 1 gives 5"},
			{"select k from t where n in (1, 3) and a = 10", "index t_na reads 2 gives 1 5"},
			{"select k from t where k in (1, 2, 3) and k > 1", "primary_key reads 3 gives 2 3"},
			{"select k from t where a in (10, 30) and a >= 20", "index t_a reads 3 gives 3"},
			{"select k from t where k = 2 and a not in (10)", "primary_key reads 1 gives 2"},
			{"select k from t where k in (null)", "primary_key reads 0 gives "},
			{"select k from t where r in (null)", "full_scan reads 5 gives "},
			{"select k from t where r in (1.5, 4.5)", "full_scan reads 5 gives 1 4"},
			{"select k from t where k not in (1, 2)", "full_scan reads 5 gives 3 4 5"},
			{"select k from t where k + 0 in (1, 2)", "full_scan reads 5 gives 1 2"},
			{"select k from t where k in (1, n)", "full_scan reads 5 gives 1"},
			{"select k from t where k in (1, 2) or k in (3)", "full_scan reads 5 gives 1 2 3"},
			{"select k from t where k in (1, 2, 4) order by k desc limit 1", "primary_key reads 1 gives 4"},
			{"select k from t where k in (1, 2, 4) order by a, k limit 1", "primary_key reads 3 gives 4"},
		} {
			got := i.query(c.src)
			is.Equal(t, "", got.err, c.src)
			e, _ := h.last(t)
			access := e[engine.AttrAccess]
			if e[engine.AttrIndex] != "" {
				access += " " + e[engine.AttrIndex]
			}
			is.Equal(t, c.want, fmt.Sprint(access, " reads ", e[engine.AttrRowsRead], " gives ", strings.Join(slices.Sorted(slices.Values(got.rows)), " ")), c.src)
		}
	})

	t.Run("should compute an element without a column once, before any row, and one with a column or randomblob for each row that reaches IN", func(t *testing.T) {
		d := newDuo(t, 0, inSetUp...)
		drawn, _ := d.i.random.drawn()
		d.run("select k from t where b in (randomblob(1), randomblob(2)) order by k").ok()
		got, _ := d.i.random.drawn()
		is.Equal(t, drawn+10, got, "two blobs for each of the five rows")
		d.run("select k from t where k > 3 and b not in (randomblob(1)) order by k").ok()
		after, _ := d.i.random.drawn()
		is.Equal(t, got+2, after, "a blob for each row that reaches IN")

		// An element without a column fails before any row, also on an empty table and after an
		// element that is equal, where SQLite computes no element or stops at the equal one.
		empty := newDuo(t, 0, "create table e (k int primary key) strict, without rowid")
		for _, dd := range []*duo{d, empty} {
			table := map[*duo]string{d: "t", empty: "e"}[dd]
			src := "select k from " + table + " where k in (1, 9223372036854775807 + 1)"
			got := dd.i.query(src)
			is.Equal(t, evaluationError, got.err, src)
			is.Equal(t, fmt.Sprintf("s4ql: integer overflow in + (at offset %v)", strings.Index(src, "9223372036854775807")), got.message, src)
			is.Equal(t, "", dd.o.run(t, src).err, "SQLite: "+src)
		}

		// An element that calls randomblob is computed for each row, so one above the length limit on an
		// empty table gives no row. SQLite computes the list before it looks the key up, and gives
		// `string or blob too big` there, and scans a column without an index and gives no row: outcomes
		// of its plan, which the oracle does not judge.
		blobs := newDuo(t, 0, "create table eb (k blob primary key, b blob) strict, without rowid")
		for _, c := range []struct{ src, sqlite string }{
			{"select k from eb where k in (x'01', randomblob(2000000000))", "18/18: string or blob too big"},
			{"select k from eb where b in (x'01', randomblob(2000000000))", ""},
		} {
			a := blobs.i.query(c.src)
			is.Equal(t, "", a.err, a.message)
			is.Equal(t, 0, len(a.rows))
			is.Equal(t, c.sqlite, blobs.o.run(t, c.src).err, "SQLite: "+c.src)
		}
	})

	t.Run("should fail for an element with a column that fails, before and after an equal one, where SQLite stops at the equal one", func(t *testing.T) {
		d := newDuo(t, 0, inSetUp...)
		d.run("update t set n = 0 where k = 2").ok()
		for _, c := range []struct {
			src    string
			at     string
			sqlite string
		}{
			// SQLite gives NULL for the division by zero, and no row; s4ql fails.
			{"select k from t where k in (10 / n, 2) and k = 2", "10 / n", `columns "k INT", rows ["2"]`},
			// After the element that is equal, SQLite computes no other.
			{"select k from t where k in (2, 10 / n) and k = 2", "10 / n", `columns "k INT", rows ["2"]`},
			{"select k, k in (2, 10 / n) from t where k = 2", "10 / n", `columns "k INT, k in (2, 10 / n) ", rows ["2,1"]`},
			{"delete from t where k not in (2, 10 / n)", "10 / n", ""},
		} {
			got := d.i.queryValues(c.src, nil)
			if !strings.HasPrefix(c.src, "select") {
				got = d.i.execValues(c.src, nil)
			}
			is.Equal(t, evaluationError, got.err, c.src)
			is.True(t, errors.Is(got.eval, expr.ErrDivisionByZero), got.message)
			is.Equal(t, fmt.Sprintf("s4ql: division by zero in / (at offset %v)", strings.Index(c.src, c.at)), got.message, c.src)
			sqlite := d.o.run(t, c.src)
			if c.sqlite != "" {
				is.Equal(t, c.sqlite, sqlite.String(), "SQLite: "+c.src)
			}
		}
	})

	t.Run("should compute the elements with a column in the order of the text, and give the error of the first that fails", func(t *testing.T) {
		d := newDuo(t, 0, inSetUp...)
		// On the row of k = 1, a + 9223372036854775800 overflows and a / (k - 1) divides by zero; SQLite
		// gives a real and NULL for them, and an answer.
		for _, c := range []struct{ src, at, want string }{
			{"select k from t where a in (a + 9223372036854775800, a / (k - 1)) and k = 1", "a + 9223372036854775800", "integer overflow in +"},
			{"select k from t where a in (a / (k - 1), a + 9223372036854775800) and k = 1", "a / (k - 1)", "division by zero in /"},
			{"select k from t where a not in (a / (k - 1), a + 9223372036854775800) and k = 1", "a / (k - 1)", "division by zero in /"},
			{"select k, a in (a + 9223372036854775800, a / (k - 1)) from t where k = 1", "a + 9223372036854775800", "integer overflow in +"},
		} {
			got := d.i.queryValues(c.src, nil)
			is.Equal(t, evaluationError, got.err, c.src)
			is.Equal(t, fmt.Sprintf("s4ql: %v (at offset %v)", c.want, strings.Index(c.src, c.at)), got.message, c.src)
			is.Equal(t, "", d.o.run(t, c.src).err, "SQLite: "+c.src)
		}
	})

	t.Run("should give the refusal of a later condition before it computes an element without a column", func(t *testing.T) {
		d := newDuo(t, 0, inSetUp...)
		for _, c := range []struct{ src, refused string }{
			{"select k from t where a in (? + 9223372036854775807) and s in (1)", "an integer literal compared with the column t.s of type TEXT"},
			{"select k from t where a in (1, ? + 9223372036854775807) and s = 1", "an integer literal compared with the column t.s of type TEXT"},
			{"delete from t where a in (? + 9223372036854775807) and b in ('x')", "a string literal compared with the column t.b of type BLOB"},
			{"update t set r = 1.0 where a not in (? + 9223372036854775807) and k in (2.5)", "a real literal compared with the column t.k of type INT"},
		} {
			got := d.run(c.src, int64(1))
			is.Equal(t, "not supported", got.got.err, c.src)
			is.Equal(t, "s4ql: not supported: "+c.refused, got.got.message, c.src)
		}
		d.same()
	})

	t.Run("should compute the part without a column of an element of DO UPDATE before the insert, with or without a conflict", func(t *testing.T) {
		d := newDuo(t, 0, inSetUp...)
		before := d.same()
		for _, src := range []string{
			// No row has the key 8, so SQLite inserts the row.
			"insert into t values (8, 7, 1.0, 'p', x'04', 1) on conflict (k) do update set a = 1 where a in (excluded.a + (? + 9223372036854775807))",
			"insert into t values (8, 7, 1.0, 'p', x'04', 1) on conflict (k) do update set a = 1 where a in (7, excluded.a * (? + 9223372036854775807))",
			"insert into t values (3, 7, 1.0, 'p', x'04', 1) on conflict (k) do update set a = 1 where a in (excluded.a + (? + 9223372036854775807))",
		} {
			got := d.i.execValues(src, values([]any{int64(1)}))
			is.Equal(t, evaluationError, got.err, src)
			is.Equal(t, fmt.Sprintf("s4ql: integer overflow in + (at offset %v)", strings.Index(src, "? + 9223372036854775807")), got.message, src)
			is.Equal(t, before, d.i.state(), src)
		}
	})

	t.Run("should evaluate the WHERE of every row of an update with randomblob in an IN list before it changes the first, and not replay it", func(t *testing.T) {
		for _, i := range []*instance{newInstance(t, engine.Options{}), newMemoryInstance(t)} {
			for _, src := range inSetUp {
				is.Equal(t, "", i.exec(src).err, src)
			}
			before := i.state()
			i.random.count()
			// The first draw is x'01', the blob of the row of k = 1, so the first row read holds; the update
			// still draws for the WHERE of each of the five rows before NOT NULL fails.
			got := i.exec("update t set n = null where b in (randomblob(1), x'01')")
			is.Equal(t, "19/1299: NOT NULL constraint failed: t.n", got.err, got.message)
			draws, bytes := i.random.drawn()
			is.Equal(t, 5, draws)
			is.Equal(t, 5, bytes)
			is.Equal(t, before, i.state())
		}
	})

	t.Run("should give SQLite's answer for excluded columns as elements of IN in DO UPDATE", func(t *testing.T) {
		d := newDuo(t, 0, inSetUp...)
		for _, src := range []string{
			"insert into t values (5, 7, 1.0, 'p', x'04', 1) on conflict (k) do update set a = 99 where a in (excluded.a, 7)",
			"insert into t values (3, 30, 1.0, 'p', x'04', 1) on conflict (k) do update set a = 98 where a in (excluded.a, 7)",
			"insert into t values (1, 9, 1.0, 'p', x'04', 1) on conflict (k) do update set a = 97 where a in (excluded.a + 1, excluded.n)",
			"insert into t values (2, 9, 1.0, 'y', x'04', 1) on conflict (k) do update set s = 'w' where s not in (excluded.s, 'q')",
			"insert into t values (4, 9, 1.0, 'y', x'04', 1) on conflict (k) do update set a = 96 where k in (excluded.k) and b in (excluded.b, null)",
		} {
			d.run(src).ok()
			d.same()
		}
	})

	t.Run("should refuse an element of another type than the side that IN tests, as the comparison of the two, before any row", func(t *testing.T) {
		d := newDuo(t, 0, inSetUp...)
		// Each IN with the comparison of its side with the element of another type, whose refusal it
		// gives.
		for _, c := range []struct {
			src, compared string
			args          []any
		}{
			{"select k from t where a in (1, 'x')", "select k from t where a = 'x'", nil},
			{"select k from t where r in (1.5, 2)", "select k from t where r = 2", nil},
			{"select k from t where s in (?, ?)", "select k from t where s = ? and s = ?", []any{"x", int64(1)}},
			{"select k from t where a in (?)", "select k from t where a = ?", []any{1.5}},
			{"select k from t where b in (s)", "select k from t where b = s", nil},
			{"select k from t where a + 1 in (r)", "select k from t where a + 1 = r + 0", nil},
			{"select k from t where a in (k, 1.0 * ?)", "select k from t where a = k and a = 1.0 * ?", []any{int64(1)}},
			{"select k from t where s in (lower(s), a)", "select k from t where s = a", nil},
			{"update t set a = 1 where b in (x'01', ?)", "update t set a = 1 where b = x'01' and b = ?", []any{"x"}},
			{"select k, a in (1, 'x') from t", "select k, a = 'x' from t", nil},
		} {
			got := d.run(c.src, c.args...)
			is.Equal(t, "not supported", got.got.err, c.src)
			compared := d.run(c.compared, c.args...)
			is.Equal(t, "not supported", compared.got.err, c.compared)
			is.Equal(t, compared.got.message, got.got.message, c.src)
		}
		d.same()
	})

	t.Run("should give SQLite's error for a column that the table does not have, in the order of the text", func(t *testing.T) {
		d := newDuo(t, 0, inSetUp...)
		for _, src := range []string{
			"select k from t where nosuch in (1, 2)",
			"select k from t where a in (1, nosuch)",
			"select k from t where a in (nosuch1, nosuch2)",
			"select k from t where a in (lower(nosuch1), lower(nosuch2))",
			"select k from t where lower(nosuch0) in (lower(nosuch1), lower(nosuch2))",
			"select k from t where a in (lower(nosuch1), nosuch2)",
			"select k from t where a in (lower(nosuch1), 1)",
			"select k from t where a in (k, lower(nosuch1)) and nosuch2 = 1",
			"select k from t where nosuch1 in (nosuch2)",
			"select k from t where lower(nosuch1) in (nosuch2)",
			"select k from t where a in (lower(nosuch1), 1) and nosuch2 is null",
			"select k from t where nosuch1 is null and a in (1)",
			"select k from t where nosuch1 is null and a in (lower(nosuch2))",
			"select k, nosuch in (1) from t",
			"update t set a = 1 where a in (1, nosuch)",
			"insert into t values (1, 1, 1.0, 'a', x'', 1) on conflict (k) do update set a = 1 where excluded.a in (excluded.nosuch)",
		} {
			got := d.run(src)
			is.True(t, got.got.err != "" && got.got.err != "not supported", src)
		}
		d.same()
	})

	t.Run("should match SQLite error precedence for single-element constant IN and NOT IN in SELECT, UPDATE, DELETE, and DO UPDATE", func(t *testing.T) {
		for _, c := range []struct {
			src  string
			args []any
		}{
			// Constant single-element IN / NOT IN (including parameters and strftime) stops a pending error.
			{"select 0 from a where count(*) in (hex('a')) and a = (select * from a)", nil},
			{"select 0 from a where count(*) not in (hex('a')) and a = (select * from a)", nil},
			{"select 0 from a where nosuch is null and a in (hex('a')) and a = (select * from a)", nil},
			{"select 0 from a where lower(nosuch) in (hex('a')) and a = (select * from a)", nil},
			{"select 0 from a where lower(nosuch) not in (hex('a')) and a = (select * from a)", nil},
			{"select 0 from a where lower(nosuch) in (lower('A')) and a = (select * from a)", nil},
			{"select 0 from a where lower(nosuch) in (strftime('%Y')) and a = (select * from a)", nil},
			{"select 0 from a where lower(nosuch) in (hex(?)) and a = (select * from a)", []any{"x"}},
			{"select 0 from a where lower(nosuch) in (lower(?)) and a = (select * from a)", []any{"x"}},
			{"select 0 from a where lower(nosuch) in (strftime(?)) and a = (select * from a)", []any{"%Y"}},
			{"select 0 from a where lower(nosuch) in (hex(lower(?))) and a = (select * from a)", []any{"x"}},
			{"select 0 from a where count(*) in (hex(?)) and a = (select * from a)", []any{"x"}},
			{"select 0 from a where count(*) in (lower('a' || ?)) and a = (select * from a)", []any{"x"}},
			{"select 0 from a where count(*) in (strftime('%Y' || ?)) and a = (select * from a)", []any{"x"}},
			{"select 0 from a where lower(nosuch) in (hex('a')) and nosuch2 is null", nil},
			{"update a set b = 1 where count(*) in (hex('a')) and nosuch is null", nil},
			{"update a set b = 1 where count(*) not in (hex('a')) and nosuch is null", nil},
			{"update a set b = 1 where lower(nosuch) in (hex('a')) and nosuch2 is null", nil},
			{"update a set b = 1 where lower(nosuch) not in (hex('a')) and nosuch2 is null", nil},
			{"update a set b = 1 where lower(nosuch) in (hex(?)) and nosuch2 is null", []any{"x"}},
			{"update a set b = 1 where lower(nosuch) in (strftime(?)) and nosuch2 is null", []any{"%Y"}},
			{"delete from a where count(*) in (hex('a')) and nosuch is null", nil},
			{"delete from a where count(*) not in (hex('a')) and nosuch is null", nil},
			{"delete from a where lower(nosuch) in (hex('a')) and nosuch2 is null", nil},
			{"delete from a where lower(nosuch) not in (hex('a')) and nosuch2 is null", nil},
			{"delete from a where lower(nosuch) in (hex(?)) and nosuch2 is null", []any{"x"}},
			{"delete from a where lower(nosuch) in (strftime(?)) and nosuch2 is null", []any{"%Y"}},
			{"insert into a values (1, 2) on conflict (a) do update set b = 3 where lower(nosuch) in (hex('a')) and nosuch2 is null", nil},
			{"insert into a values (1, 2) on conflict (a) do update set b = 3 where lower(nosuch) not in (hex(?)) and nosuch2 is null", []any{"x"}},
			// Non-constant elements (randomblob, columns, aggregates) and multi-element lists do not stop a pending error.
			{"select 0 from a where count(*) in (randomblob(1)) and a = (select * from a)", nil},
			{"select 0 from a where count(*) in (hex(randomblob(1))) and a = (select * from a)", nil},
			{"select 0 from a where count(*) in (hex(randomblob(?))) and a = (select * from a)", []any{int64(1)}},
			{"select 0 from a where count(*) in (hex(b)) and a = (select * from a)", nil},
			{"select 0 from a where count(*) in (lower('a' || b)) and a = (select * from a)", nil},
			{"select 0 from a where count(*) in (hex('a'), lower('a')) and a = (select * from a)", nil},
			{"select 0 from a where a in (lower(nosuch)) and a = (select * from a)", nil},
			{"select 0 from a where lower(nosuch) in (randomblob(1)) and a = (select * from a)", nil},
			{"select 0 from a where lower(nosuch) in (hex(randomblob(1))) and a = (select * from a)", nil},
			{"select 0 from a where lower(nosuch) in (hex(b)) and a = (select * from a)", nil},
			{"select 0 from a where lower(nosuch) in (hex(nosuch2)) and a = (select * from a)", nil},
			{"select 0 from a where lower(nosuch) in (count(*)) and a = (select * from a)", nil},
			{"select 0 from a where lower(nosuch) in (count(*))", nil},
			{"update a set b = 1 where lower(nosuch) in (randomblob(1)) and nosuch2 is null", nil},
			{"update a set b = 1 where lower(nosuch) in (hex(randomblob(1))) and nosuch2 is null", nil},
			{"update a set b = 1 where lower(nosuch) in (hex(b)) and nosuch2 is null", nil},
			{"update a set b = 1 where lower(nosuch) in (hex('a'), lower('a')) and nosuch2 is null", nil},
			{"delete from a where lower(nosuch) in (randomblob(1)) and nosuch2 is null", nil},
			{"delete from a where lower(nosuch) in (hex(b)) and nosuch2 is null", nil},
			{"delete from a where lower(nosuch) in (hex('a'), lower('a')) and nosuch2 is null", nil},
		} {
			t.Run(c.src, func(t *testing.T) {
				d := newDuo(t, 0, "create table a (a int primary key, b int) strict, without rowid")
				got := d.run(c.src, c.args...)
				is.True(t, got.got.err != "" && got.got.err != "not supported", c.src)
				d.same()
			})
		}
	})

	t.Run("should refuse the forms of IN that are not supported, with their own messages", func(t *testing.T) {
		d := newDuo(t, 0, inSetUp...)
		for _, c := range []struct{ src, want string }{
			{"select k from t where k in ()", "s4ql: not supported: empty IN list; write 0 for IN and 1 for NOT IN, or as a condition 1 = 0 and 1 = 1 (at offset 28)"},
			{"select k from t where (k, a) in ((1, 2))", "s4ql: not supported: row value; compare each column, as in a = 1 AND b = 2, a >= 1 AND (a > 1 OR b > 2) for (a, b) > (1, 2), ((a = 1 AND b = 2) OR (a = 3 AND b = 4)) for IN, or ((a <> 1 OR b <> 2) AND (a <> 3 OR b <> 4)) for NOT IN (at offset 22)"},
			{"select k from t where k in (1) = 1", "s4ql: not supported: IN as an operand (at offset 22)"},
			{"select k from t where k in (1) is null", "s4ql: not supported: IN as an operand (at offset 22)"},
			{"update t set a = k in (1)", "s4ql: not supported: IN (at offset 17)"},
			{"update t set a = (k in (1))", "s4ql: not supported: IN (at offset 18)"},
		} {
			got := d.run(c.src)
			is.Equal(t, "not supported", got.got.err, c.src)
			is.Equal(t, c.want, got.got.message, c.src)
		}
	})
}

func TestPair_in(t *testing.T) {
	check := func(t *testing.T, src string) stmt.Statement {
		t.Helper()
		s, err := stmt.Check(src)
		is.NotError(t, err, src)
		return s
	}

	t.Run("should give the parameters and the columns of the side that IN tests and then of each element, in the order of the text", func(t *testing.T) {
		for _, c := range []struct{ src, parameters, columns string }{
			{"select * from t where k + ? in (?, a * ?, b)", "[1 2 3]", "[k a b]"},
			{"select * from t where k not in (?, a, ? - b)", "[1 2]", "[k a b]"},
			{"select * from t where a = ? and k in (1, ?)", "[2]", "[k]"},
		} {
			w := check(t, c.src).(*stmt.Select).Where
			in := w[len(w)-1]
			is.Equal(t, c.parameters, fmt.Sprint(conditionParameters(in)), c.src)
			var names []string
			for _, n := range conditionColumns(in) {
				names = append(names, n.Value)
			}
			is.Equal(t, c.columns, fmt.Sprint(names), c.src)
		}
	})

	t.Run("should find text of ||, lower, or hex in an element of IN", func(t *testing.T) {
		is.True(t, textIn(check(t, "select * from t where s in ('x', lower(s))")))
		is.True(t, textIn(check(t, "delete from t where s not in (s || 'x')")))
		is.True(t, textIn(check(t, "select * from t where k = (select k from u where s in (hex(b)))")))
		is.True(t, !textIn(check(t, "select * from t where s in ('x', s)")))
	})

	t.Run("should know no rows of a sorted subquery with a literal of an element of IN longer than the length limit, as for the value of a comparison", func(t *testing.T) {
		o := newOracle(t)
		for _, src := range []string{"create table t (k int primary key) strict, without rowid", "create table u (k int primary key, s text) strict, without rowid", "insert into u values (1, 'a')"} {
			is.Equal(t, "", o.run(t, src).err, src)
		}
		o.lengthLimit(t, 200)
		for _, src := range []string{
			"select k from t where k = (select k from u where s = '" + strings.Repeat("a", 201) + "' order by k)",
			"select k from t where k = (select k from u where s in ('a', '" + strings.Repeat("a", 201) + "') order by k)",
		} {
			q := check(t, src).(*stmt.Select).Subqueries[0]
			is.True(t, !subqueryFound(t, o, src, q, nil).known, src)
		}
	})
}

func TestEngine_inLookups(t *testing.T) {
	// lookupSetUp are tables whose rows an IN of a list finds by a key: w, by its key of one column, by an
	// index with a descending second column, by a unique one, and by a descending one, with NULL in each but
	// the last, and m, by a key of three columns and by an index that holds the key in another order.
	lookupSetUp := []string{
		"create table w (k int primary key, g int, h text, u int, d int not null, r real, b blob) strict, without rowid",
		"create index w_gh on w (g, h desc)",
		"create unique index w_u on w (u)",
		"create index w_d on w (d desc)",
		"create index w_r on w (r)",
		"create index w_b on w (b)",
		"insert into w values (1, 1, 'a', 10, 3, 0.0, x''), (2, 1, 'b', 20, 1, 1.5, x'00'), (3, 1, 'b', null, 2, null, null), (4, 2, 'a', 40, 3, 1.5, x'01'), " +
			"(5, 2, null, null, 2, -2.0, x'00'), (6, null, 'a', 60, 1, 1.5, x''), (7, null, null, 70, 3, 0.0, x'ff'), (8, 3, 'c', 80, 2, 1e300, x'0000'), (9, 3, 'a', 90, 1, null, x'')",
		"create table m (a int, b text, c int, v int, primary key (a, b, c)) strict, without rowid",
		"create index m_cb on m (c, b desc)",
		"insert into m values (1, 'x', 1, 5), (1, 'x', 2, 4), (1, 'y', 1, 3), (1, 'z', 3, 2), (2, 'x', 1, 1), (2, 'y', 2, 0), (2, 'z', 1, null), (3, 'x', 3, 7), (3, 'y', 1, 8)",
	}

	t.Run("should give SQLite's rows in SQLite's order for an IN that a key serves, in every direction and by every path", func(t *testing.T) {
		d := newDuo(t, 0, lookupSetUp...)
		for _, c := range []struct {
			ordered bool
			src     string
			args    []any
		}{
			// Values twice, NULL, and values that no row has, in no order.
			{src: "select k from w where k in (3, 1, 3, null, 12, 2)"},
			{src: "select k from w where k in (?, 4, ?, ?)", args: []any{int64(7), nil, int64(7)}},
			{src: "select k from w where k in (null)"},
			{src: "select k from w where k in (null, ?)", args: []any{nil}},
			{src: "select k from w where g in (2, null, 1)"},
			{src: "select k from w where r in (1.5, 0.0, -0.0, null)"},
			{src: "select k from w where r in (?, ?)", args: []any{math.Copysign(0, -1), 1e300}},
			{src: "select k from w where b in (x'', x'00', ?)", args: []any{[]byte{}}},
			{src: "select k from w where h in ('a', 'b', 'A') and g = 1"},
			// The order of the key, forward, backward, and with a limit.
			{ordered: true, src: "select k from w where k in (5, 2, 9) order by k"},
			{ordered: true, src: "select k from w where k in (5, 2, 9) order by k desc"},
			{ordered: true, src: "select k from w where k in (5, 2, 9) order by k desc limit 2"},
			{ordered: true, src: "select k from w where d in (1, 3) order by d desc, k"},
			{ordered: true, src: "select k from w where d in (1, 3) order by d, k desc limit 4"},
			// The column of IN is not fixed: its values order the rows, and the next column does not.
			{ordered: true, src: "select k from w where g in (1, 2) order by k"},
			{ordered: true, src: "select k from w where g in (2, 1) order by k limit 3"},
			{ordered: true, src: "select k from w where g in (2, 1) order by k desc limit 1"},
			{ordered: true, src: "select h, k from w where g in (2, 1) order by h desc, k"},
			{ordered: true, src: "select h, k from w where g in (2, 1) order by h desc, k limit 3"},
			{ordered: true, src: "select g, h, k from w where g in (2, 1) order by g, h desc, k"},
			{ordered: true, src: "select g, h, k from w where g in (2, 1) order by g desc, h, k desc limit 4"},
			{ordered: true, src: "select u from w where u in (20, 90, 10) order by u desc, k limit 1"},
			{ordered: true, src: "select k, d from w where k in (6, 2, 9, 1) order by d, k limit 2"},
			// A key of several columns, with = before and after the column of IN, and a range after it.
			{src: "select * from m where a = 1 and b in ('z', 'x')"},
			{ordered: true, src: "select * from m where a = 1 and b in ('z', 'x') order by b desc, c"},
			{ordered: true, src: "select * from m where a = 1 and b in ('z', 'x') order by a, b, c limit 2"},
			{ordered: true, src: "select * from m where a = 1 and b in ('z', 'x') order by c, b"},
			{src: "select * from m where a in (3, 1) and b = 'x'"},
			{ordered: true, src: "select * from m where a in (3, 1) and b = 'x' order by a desc, c desc"},
			{ordered: true, src: "select * from m where a in (3, 1) and b = 'x' order by c, a"},
			{src: "select * from m where a in (3, 1) and b = 'x' and c > 1"},
			{ordered: true, src: "select * from m where a in (2, 1) and b >= 'y' order by a, b, c"},
			{ordered: true, src: "select * from m where a in (2, 1) and b >= 'y' order by a desc, b desc, c desc limit 2"},
			{src: "select * from m where a = 1 and b in ('x', 'y') and c = 1"},
			{src: "select * from m where c = 1 and b in ('z', 'x')"},
			{ordered: true, src: "select * from m where c in (3, 1) and b in ('z', 'x') order by c, b desc, a"},
			// Two INs, and one beside other conditions on its column.
			{src: "select * from m where a in (1, 2) and b in ('x', 'z')"},
			{src: "select k from w where k in (1, 2, 3) and k in (2, 3, 4)"},
			{src: "select k from w where g in (1, 2, 3) and g > 1 and g <> 3"},
			{src: "select k from w where g in (1, 2) and g is null"},
			{src: "select k from w where g in (1, 2) and g = 2"},
			{src: "select k from w where g in (1, 2) and h is null"},
			// NOT IN serves nothing, and IN beside it does.
			{src: "select k from w where k not in (1, 2) and g in (1, 2)"},
			{src: "select k from w where k not in (1, null)"},
			// Groups, distinct rows, and aggregates.
			{ordered: true, src: "select g, count(*), max(h) from w where g in (3, 1) group by g order by g desc"},
			{src: "select h, count(*) from w where g in (3, 1) group by h"},
			{src: "select g, h, count(*) from w where g in (3, 1) group by g, h"},
			{ordered: true, src: "select h, g, count(*) from w where g in (2, 1) group by h, g order by h, g"},
			{src: "select distinct h from w where g in (1, 2)"},
			{src: "select distinct g from w where g in (1, 2)"},
			{ordered: true, src: "select distinct g from w where g in (1, 2, 3) order by g desc limit 2"},
			{src: "select count(*), sum(k), min(h), count(distinct h) from w where g in (1, 2)"},
			{src: "select k, row_number() over (partition by g order by k desc) from w where g in (1, 2)"},
			// Joins, whose first table IN serves, bodies, compounds, and subqueries.
			{src: "select x.k, y.k from w x join w y on y.k = x.g where x.k in (4, 1, 8)"},
			{ordered: true, src: "select x.k, y.k from w x left join w y on y.g = x.g and y.k in (2, 5) where x.k in (4, 1, 6) order by x.k desc, y.k"},
			{src: "select x.k from w x where exists (select 1 from m where m.a = x.k and m.b in (x.h, 'z'))"},
			{src: "select x.k, (select max(m.v) from m where m.a in (x.g, x.k)) from w x"},
			{src: "with c as (select k, g from w where k in (1, 5, 8)) select g from c where g in (1, 3)"},
			{src: "select k from w where k in (1, 2) union select a from m where a in (2, 3)"},
			{src: "select k from w where k in (1, 2) or g in (3)"},
			{src: "select k from w where k in (4, 5, 6) and (g = 2 or h = 'a')"},
			{src: "select k from w where k in (select a from m where a in (3, 1))"},
		} {
			d.draws(c.ordered, c.src, c.args...)
		}
	})

	t.Run("should give the rows of a list of more values than the cache looks up at once, sorted and not", func(t *testing.T) {
		d := newDuo(t, 0, lookupSetUp...)
		args := make([]any, 20000)
		for i := range args {
			args[i] = int64(len(args)-i) * 2
		}
		in := "(?" + strings.Repeat(", ?", len(args)-1) + ")"
		for _, src := range []string{"select k from w where k in " + in + " order by k desc", "select k, h from w where k in " + in + " order by h, k", "select u from w where u in " + in + " order by d, k"} {
			d.ordered(src, args...)
		}
	})

	t.Run("should change each row once, and SQLite's rows, for an update or a delete that changes the column that IN looks up", func(t *testing.T) {
		for _, src := range []string{
			// The key moves to another value of the list, up and down.
			"update w set k = k + 10 where k in (1, 11, 21)",
			"update w set k = k + 1 where k in (9, 10, 11)",
			"update w set k = k - 1 where k in (1, 0, -1)",
			"update w set k = -k where k in (2, -2, 1, -1) returning k",
			"update w set k = case k when 1 then 2 else 1 end where k in (2, 1)",
			// The column of an index does.
			"update w set g = g + 1 where g in (1, 2, 3)",
			"update w set g = g - 1 where g in (3, 1, 2)",
			"update w set g = 1 where g in (2, 1) returning k, g",
			"update w set d = d + 1 where d in (1, 2, 3)",
			"update w set u = u + 10 where u in (10, 80, 90)",
			"update w set u = 5 where u in (10, 80)",
			"update w set g = null where g in (null, 2)",
			"update m set b = 'z', c = c + 5 where a in (1, 2) and b = 'x'",
			"update m set a = a + 1 where a in (1, 2) and b = 'z'",
			"update m set a = 2 where a = 1 and b in ('x', 'z')",
			"update w set g = (select count(*) from w where g in (1, 2)) where k in (3, 4)",
			"delete from w where k in (3, 1, 3, 77)",
			"delete from w where g in (1, null, 2) returning k",
			"delete from m where a = 1 and b in ('z', 'x') and c < 3",
			"insert into w (k, d) values (1, 7), (2, 7), (30, 7) on conflict (k) do update set d = excluded.d + 1 where k in (2, 5)",
		} {
			d := newDuo(t, 0, lookupSetUp...)
			if strings.Contains(src, "returning") {
				is.Equal(t, "", d.hunt(huntStep{src: src}, false), src)
				continue
			}
			is.True(t, d.run(src).got.err != "not supported", src)
			d.same()
		}
	})

	t.Run("should refuse a value of another type than the column before it reads a row", func(t *testing.T) {
		d := newDuo(t, 0, lookupSetUp...)
		for _, c := range []struct {
			src  string
			args []any
		}{
			{"select k from w where k in (1, 'a')", nil},
			{"select k from w where k in (1, 2.0)", nil},
			{"select k from w where r in (1.5, ?)", []any{int64(1)}},
			{"select k from w where h in ('a', ?)", []any{[]byte("a")}},
			{"select k from w where g = 1 and k in (?, ?)", []any{int64(1), "1"}},
		} {
			is.Equal(t, "not supported", d.i.queryValues(c.src, values(c.args)).err, c.src)
		}
	})

	t.Run("should compute no row outside the values, and fail for the first that fails in the order of the key", func(t *testing.T) {
		d := newDuo(t, 0, "create table z (k int primary key, n int not null, s text) strict, without rowid", "insert into z values (1, 1, 'x'), (2, 0, 'x'), (3, 2, 'x'), (4, 9223372036854775807, 'x')")
		d.run("select k from z where 10 / n > 1 and k in (3, 1)").ok()
		for _, c := range []struct {
			path engine.Path
			want string
		}{{engine.Path{Forward: true}, "division by zero in /"}, {engine.Path{Backward: true}, "integer overflow in +"}} {
			d.i.e.SetPath(c.path)
			got := d.i.query("select k from z where k in (4, 2, 3) and (n + 1) / n > 0")
			is.True(t, strings.Contains(got.message, c.want), got.message)
		}
	})

	t.Run("should sort the rows of several values of a unique index, also where = holds a column of the primary key after them", func(t *testing.T) {
		d := newDuo(t, 0, "create table p (a int, b int, u int, v int, primary key (a, b)) strict, without rowid", "create unique index p_u on p (u)",
			"insert into p values (7, 1, 1, 5), (7, 2, 2, 4), (8, 1, 3, 3)")
		d.draws(true, "select b, v from p where u in (1, 2, 3) and a = 7 order by v")
		seven, one, two := s4qlpb.Value_builder{Integer: new(int64(7))}.Build(), s4qlpb.Value_builder{Integer: new(int64(1))}.Build(), s4qlpb.Value_builder{Integer: new(int64(2))}.Build()
		order := []core.KeyColumn{{Position: 3}}
		for _, scan := range []core.IndexScan{
			{Index: "p_u", In: []*s4qlpb.Value{one, two}, Equal: []*s4qlpb.Value{seven}, Order: order},
			{Index: "p_u", In: []*s4qlpb.Value{one, two}, InAt: 1, Equal: []*s4qlpb.Value{one}, Order: order},
			{Index: "p_u", In: []*s4qlpb.Value{one}, Equal: []*s4qlpb.Value{seven}, Order: order},
			{Index: "p_u", In: []*s4qlpb.Value{one}, InAt: 1, Equal: []*s4qlpb.Value{one}, Order: order},
		} {
			sql, plan := scanPlan(t, d.i, "p", scan)
			is.EqualSlice(t, wantPlans(scan, d.table("p"), d.indexes("p")), plan, sql)
		}
	})

	t.Run("should say in its event how many values it looks up, and only where IN serves the access", func(t *testing.T) {
		h := &events{}
		i := newInstance(t, engine.Options{Logger: slog.New(h)})
		for _, src := range lookupSetUp {
			is.Equal(t, "", i.exec(src).err, src)
		}
		for _, c := range []struct{ src, want string }{
			{"select k from w where k in (3, 1, 3, null, 12)", "primary_key 3 reads 2"},
			{"select k from w where g in (2, 1)", "index 2 reads 5"},
			{"select k from w where k in (null)", "primary_key 0 reads 0"},
			{"select k from w where k = null and k in (1)", "none  reads 0"},
			{"select k from w where k = 1 and g in (1, 2)", "primary_key  reads 1"},
			{"select k from w where k + 0 in (1, 2)", "full_scan  reads 9"},
			{"select k from w where k not in (1, 2)", "full_scan  reads 9"},
			{"select x.k from w x join w y on y.k = x.g where x.k in (4, 1)", "primary_key 2 reads 4"},
			{"with c as (select k from w where k in (4, 1) order by k limit 5) select k + 1 from c", "primary_key 2 reads 2"},
			{"select k from w where k in (1, 2) union all select a from m", "full_scan  reads 11"},
			{"update w set d = 2 where k in (1, 2)", "primary_key 2 reads 4"},
			{"delete from w where k in (1, 2)", "primary_key 2 reads 2"},
		} {
			got := i.query(c.src)
			is.Equal(t, "", got.err, c.src)
			e, _ := h.last(t)
			is.Equal(t, c.want, fmt.Sprint(e[engine.AttrAccess], " ", e[engine.AttrInLookups], " reads ", e[engine.AttrRowsRead]), c.src)
		}
	})
}

// reachLookups counts what the statement s of the call c, whose answer is got and whose event is event,
// reached of an IN of a list, as [stmttest.LookupKinds] names it.
func (p *pair) reachLookups(s stmt.Statement, c stmttest.Call, got answer, event map[string]string) {
	if event == nil || s == nil || got.err == "not supported" || got.err == "wrong number of arguments" {
		return
	}
	for _, kind := range stmttest.LookupKinds(s, c.Args, event, got.err != "") {
		p.count("inlookup: " + kind)
	}
}

// againstScan compares the answer looked of the select s by the rules, which look the values of an IN up,
// with the answer scanned of the engine that reads every row: the same rows as a multiset, or the same
// error. Where a condition that is computed for each row stands before the last condition that a lookup can use, an IN of
// a list, = or IS NULL, the scan can fail for a row that the lookups leave out, and only the model judges the two. It
// gives what differs, or "".
func (p *pair) againstScan(s stmt.Statement, c stmttest.Call, looked, scanned answer) string {
	if looked.String() == scanned.String() {
		p.count("inlookup: scan of every row that gives the same " + map[bool]string{true: "rows", false: "error"}[looked.err == ""])
		return ""
	}
	computed := false
	for _, where := range inConditions(s) {
		seen := false
		for _, cond := range *where {
			seen = seen || cond.Expression.Present()
			computed = computed || seen && (isIn(cond) || !cond.Expression.Present() && (cond.Operator == stmt.OpEqual || cond.Operator == stmt.OpIsNull))
		}
	}
	if computed && scanned.err == evaluationError {
		p.count("inlookup: scan of every row that fails for a row that the lookups leave out")
		return ""
	}
	return fmt.Sprintf("%q with %#v: the engine gives %v by its rules, and %v by a scan of every row", c.Src, c.Args, looked, scanned)
}

func TestPair_againstScan(t *testing.T) {
	p := newInventedPair(t)
	for _, test := range []struct {
		name, src string
		taken     bool
	}{
		{"should take an error of the scan alone before an IN", "select k from t where 6 / a > 1 and a in (1, 2)", true},
		{"should take an error of the scan alone before an IS NULL", "select k from t where a in (0, 1) and 6 / a > 1 and a is null", true},
		{"should take an error of the scan alone before an =", "select k from t where a in (0, 1) and 6 / a > 1 and a = 1", true},
		{"should find an error of the scan alone in a computed =", "select k from t where a in (0, 1) and 6 / a = 1", false},
		{"should find an error of the scan alone in a computed IS NULL", "select k from t where a in (0, 1) and 6 / a is null", false},
		{"should find an error of the scan alone behind every lookup", "select k from t where a in (0, 1) and a is null and 6 / a > 1", false},
		{"should find an error of the scan alone before a range", "select k from t where a in (0, 1) and 6 / a > 1 and a > 1", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := p.againstScan(stmtOf(test.src), stmttest.Call{Src: test.src, Query: true}, answer{}, answer{err: evaluationError})
			is.Equal(t, test.taken, got == "", got)
		})
	}
}

// inConditions gives the WHERE of the select, the update, or the delete s, of each of its subqueries,
// and of the DO UPDATE of the upsert s.
func inConditions(s stmt.Statement) []*[]stmt.Condition {
	var ws []*[]stmt.Condition
	var subs []stmt.Select
	switch s := s.(type) {
	case *stmt.Select:
		ws, subs = append(ws, &s.Where), s.Subqueries
	case *stmt.Update:
		ws, subs = append(ws, &s.Where), s.Subqueries
	case *stmt.Delete:
		ws, subs = append(ws, &s.Where), s.Subqueries
	case *stmt.Insert:
		ws = append(ws, &s.Conflict.Where)
	}
	for i := range subs {
		ws = append(ws, &subs[i].Where)
	}
	return ws
}

// isIn reports whether the condition c is IN or NOT IN of a list.
func isIn(c stmt.Condition) bool {
	return c.Operator == stmt.OpIn || c.Operator == stmt.OpNotIn
}

// hasIn reports whether the statement s has IN or NOT IN of a list in a condition, as
// [inConditions] gives them.
func hasIn(s stmt.Statement) bool {
	for _, w := range inConditions(s) {
		if slices.ContainsFunc(*w, isIn) {
			return true
		}
	}
	return false
}

// inSubquerySetUp is the tables of the tests of IN of a subquery: t has a value of each type and a NULL,
// u has duplicates, a NULL, and values that t lacks, and e has no row.
var inSubquerySetUp = []string{
	"create table t (k int primary key, a int, s text, r real, b blob, n int not null) strict, without rowid",
	"create table u (k int primary key, a int, s text, r real, b blob, t int) strict, without rowid",
	"create table e (k int primary key, a int, s text) strict, without rowid",
	"create index t_a on t (a)",
	"create index u_s on u (s, a)",
	"insert into t values (1, 10, 'x', 0.0, x'01', 1)",
	"insert into t values (2, 20, 'y', 1.5, x'', 1)",
	"insert into t values (3, null, null, null, null, 2)",
	"insert into t values (4, 10, 'X', -0.0, x'0102', 2)",
	"insert into t values (5, 40, '', 2.5, x'02', 3)",
	"insert into u values (1, 10, 'x', -0.0, x'01', 1)",
	"insert into u values (2, 10, 'x', 1.5, x'', 1)",
	"insert into u values (3, null, '', null, x'01', 2)",
	"insert into u values (7, 40, 'z', 2.5, null, null)",
}

func TestEngine_inSubquery(t *testing.T) {
	t.Run("should give SQLite's answer in each place of a select, of every type, with NULL, duplicates, and no value", func(t *testing.T) {
		d := newDuo(t, 0, inSubquerySetUp...)
		for _, c := range []struct {
			src  string
			args []any
		}{
			// NULL on the left, among the values, both, and beside no value.
			{"select k from t where a in (select a from u)", nil},
			{"select k from t where a not in (select a from u)", nil},
			{"select k from t where a not in (select a from u where a is not null)", nil},
			{"select k from t where a in (select a from u where a is null)", nil},
			{"select k from t where a in (select a from e)", nil},
			{"select k from t where a not in (select a from e)", nil},
			{"select k from t where null in (select k from u)", nil},
			{"select k from t where null not in (select k from u)", nil},
			{"select k from t where null not in (select k from e)", nil},
			{"select k from t where ? not in (select k from e)", []any{nil}},
			{"select k from t where 1 in (select k from u)", nil},
			{"select k from t where ? not in (select k from u)", []any{int64(9)}},
			// Every type, also a zero of each sign, and text by its bytes.
			{"select k from t where s in (select s from u)", nil},
			{"select k from t where s not in (select s from u)", nil},
			{"select k from t where r in (select r from u)", nil},
			{"select k from t where b in (select b from u)", nil},
			{"select k from t where b not in (select b from u where b is not null)", nil},
			// An expression on either side, and arguments in the order of the text.
			{"select k from t where k + ? in (select k * ? from u where a = ?) and k <> ?", []any{int64(1), int64(2), int64(10), int64(3)}},
			{"select k from t where lower(s) in (select lower(s) from u)", nil},
			{"select k from t where (select max(k) from t) in (select k + 4 from u)", nil},
			// Each shape of a select.
			{"select k from t where k in (select max(k) from u)", nil},
			{"select k from t where a in (select max(a) from e)", nil},
			{"select k from t where a not in (select max(a) from e)", nil},
			{"select k from t where k in (select count(*) from u group by a)", nil},
			{"select k from t where a in (select a from u group by a having count(*) > 1)", nil},
			{"select k from t where k not in (select count(distinct a) from u group by k > 1)", nil},
			{"select n from t group by n having count(distinct a) in (select count(distinct a) from u)", nil},
			{"select k from t where a in (select distinct a from u)", nil},
			{"select k from t where k in (select k from u order by k desc limit 2)", nil},
			{"select k from t where k in (select k from u order by a desc, k limit ?)", []any{int64(1)}},
			{"select k from t where k in (select k from u order by k limit 0)", nil},
			{"select k from t where k not in (select k from u order by k limit 0)", nil},
			{"select k from t where k in (select k from u order by a)", nil},
			{"select k from t where k in (select x.k from u x join t y on y.k = x.k where y.n = 1)", nil},
			{"select k from t where k in (select y.k from t x left join u y on y.k = x.a)", nil},
			{"select k from t where k in (select z.k from u as z where z.k > 1)", nil},
			// Beside AND and OR, more than one, and over the same table.
			{"select k from t where n = 1 and k in (select k from u) and a in (select a from u)", nil},
			{"select k from t where n = 3 or k in (select k from u where a = 10)", nil},
			{"select k from t where n = 3 or a = 20 and k not in (select k from u where a = 10)", nil},
			{"select k from t where k in (select k from t where a = 10)", nil},
			{"select k from t where a in (select a from u) and exists (select * from u) and k = (select min(k) from u)", nil},
			// ON of both joins, and HAVING.
			{"select t.k, u.k from t join u on u.k = t.k and t.a in (select a from u)", nil},
			{"select t.k, u.k from t left join u on u.k = t.k and u.k in (select k from t where n = 1)", nil},
			{"select t.k, u.k from t left join u on u.k = t.k where u.k not in (select k from t where n = 1)", nil},
			{"select a, count(*) from t group by a having a in (select a from u)", nil},
			{"select a, count(*) from t group by a having a not in (select a from e)", nil},
			{"select a, count(*) from t group by a having count(*) in (select k from u where k > ?) or a not in (select a from u where a is not null)", []any{int64(1)}},
			{"select sum(k) from t having sum(k) not in (select k from u)", nil},
			{"select n, count(*) from t where k in (select k from u) group by n having count(*) > 1 and n in (select k from u)", nil},
			{"select count(*), sum(a) from t where k in (select k from u)", nil},
			{"select k from t where k in (select k from u) order by a, k limit 2", nil},
			{"select k from t where k in (select k from u) order by k limit 0", nil},
			{"select distinct a from t where k not in (select k from u where k < 3)", nil},
		} {
			for range 3 {
				d.run(c.src, c.args...).ok()
			}
		}
	})

	t.Run("should give SQLite's rows with CASE and the functions that choose on both sides", func(t *testing.T) {
		d := newDuo(t, 0, inSubquerySetUp...)
		for _, src := range []string{
			"select k from t where case when n > 1 then a else k end in (select a from u) order by k",
			"select k from t where a in (select case when a > 5 then a else 1 end from u) order by k",
			"select k from t where a in (select distinct coalesce(a, 20) from u where case when k > 1 then 1 else 0 end = 1) order by k",
			"select k from t where coalesce(a, 10) not in (select coalesce(a, 7) from u) order by k",
			"select k from t where s in (select case when a > 5 then s end from u) order by k",
			"select k from t where s not in (select nullif(s, 'z') from u) order by k",
			"select a, count(*) from t group by a having iif(a > 5, a, 1) in (select a from u) order by a",
			"select a, count(*) from t group by a having max(k) in (select max(case when a > 5 then k else 1 end) from u) order by a",
		} {
			d.run(src).ok()
		}
		for _, src := range []string{
			"update t set n = coalesce(a, 1) where iif(a > 15, a, 10) in (select ifnull(a, 20) from u)",
			"delete from t where coalesce(a, 1) in (select ifnull(a, 1) from u)",
		} {
			d.run(src).ok()
			d.same()
		}
	})

	t.Run("should give SQLite's rows of an update and a delete, whose subquery sees the table as it was before the statement", func(t *testing.T) {
		for _, src := range []string{
			"update t set a = a + 1 where k in (select k from u)",
			"update t set k = k + 10 where k in (select k from t where a is not null)",
			"update t set a = 99 where a in (select max(a) from t)",
			"update t set n = 1 where n not in (select n from t where n > 1)",
			"update t set k = k + 10, a = null where n = 3 or k + 1 in (select k from t)",
			"delete from t where k in (select k from u)",
			"delete from t where k + 1 in (select k from t)",
			"delete from t where k not in (select max(k) from t)",
			"delete from t where a in (select min(a) from t)",
			"delete from t where a not in (select a from u)",
			"delete from t where n = 3 or a in (select a from t group by a having count(*) > 1)",
		} {
			for range 3 {
				d := newDuo(t, 0, inSubquerySetUp...)
				d.run(src).ok()
				d.same()
				d = newDuo(t, 0, inSubquerySetUp...)
				d.run(src + " returning *").ok()
				d.same()
			}
		}
	})

	t.Run("should keep the values in the budget of the statement and fail with ErrSpoolLimit above it, and write nothing then", func(t *testing.T) {
		h := &events{}
		i := newInstance(t, engine.Options{Logger: slog.New(h)})
		i.spoolLimit = 4096
		i.restart(false, engine.Options{Logger: slog.New(h)})
		for _, src := range []string{"create table t (k int primary key, s text) strict, without rowid", "create table u (k int primary key, s text, v text) strict, without rowid", "insert into t values (1, 'a')"} {
			is.Equal(t, "", i.exec(src).err, src)
		}
		for k := range 64 {
			is.Equal(t, "", i.exec(fmt.Sprintf("insert into u values (%v, '%v', '%v%v')", k, k%4, strings.Repeat("v", 200), k)).err)
		}
		// Four distinct values fit, however many rows have them, and sixty-four do not.
		is.Equal(t, "", i.query("select k from t where s not in (select s from u)").err)
		e, _ := h.last(t)
		is.Equal(t, "4", e["statement.in.values"])
		for _, buffer := range []int64{0, 1 << 20} {
			i.e.SetSortBuffer(buffer)
			for _, src := range []string{"select k from t where s not in (select v from u)", "select s from t group by s having s = 'b' or s not in (select v from u)"} {
				rows, err := i.c.Query(t.Context(), src)
				if err == nil {
					for _, rowErr := range rows.All() {
						err = rowErr
					}
				}
				is.Error(t, core.ErrSpoolLimit, err, src)
			}
			_, err := i.c.Exec(t.Context(), "delete from t where s not in (select v from u)")
			is.Error(t, core.ErrSpoolLimit, err)
			is.EqualSlice(t, []string{"1"}, i.query("select k from t").rows)
		}
	})

	t.Run("should find the values once they are in the temporary database of the spool", func(t *testing.T) {
		for _, buffer := range []int64{0, 200} {
			d := newDuo(t, 0, inSubquerySetUp...)
			d.i.e.SetSortBuffer(buffer)
			for _, src := range []string{
				"select k from t where a in (select a from u)", "select k from t where a not in (select a from u where a is not null)",
				"select k from t where s in (select s from u)", "select k from t where r in (select r from u)", "select k from t where r not in (select r from u where r is not null)",
				"select k from t where b in (select b from u)", "select n from t group by n having n in (select k from u)",
				"delete from t where a in (select a from u) and k in (select k from u)",
			} {
				d.run(src).ok()
			}
			d.same()
		}
	})
}

func TestEngine_inSubqueryEvent(t *testing.T) {
	h := &events{}
	i := newInstance(t, engine.Options{Logger: slog.New(h)})
	for _, src := range inSubquerySetUp {
		is.Equal(t, "", i.exec(src).err, src)
	}
	for _, c := range []struct {
		src  string
		want map[string]string
	}{
		{"select k from t where k = 1", map[string]string{"statement.in.values": "", "statement.in.null": ""}},
		{"select k from t where k = (select max(k) from u)", map[string]string{"statement.in.values": "", "statement.in.null": ""}},
		{"select k from t where k in (select k from u)", map[string]string{"statement.in.values": "4", "statement.in.null": "false", "statement.subqueries": "1", "statement.subqueries.found": "1",
			"statement.subqueries.rows_read": "4", "statement.subqueries.access": "full_scan", "statement.access": "full_scan", "statement.rows_read": "9"}},
		{"select k from t where a not in (select a from u)", map[string]string{"statement.in.values": "2", "statement.in.null": "true"}},
		{"select k from t where a not in (select a from u where s = 'x') and k in (select k from e)", map[string]string{"statement.in.values": "1", "statement.in.null": "false",
			"statement.subqueries": "2", "statement.subqueries.found": "1", "statement.subqueries.access": "index,full_scan", "statement.subqueries.index": "u_s,"}},
		{"select k from t where k in (select y.k from u x join t y on y.a = x.a)", map[string]string{"statement.in.values": "3", "statement.subqueries.access": "full_scan+index", "statement.subqueries.index": "+t_a"}},
		{"select k from t where k in (select y.k from u x join t y on y.a = x.a join e z on z.k = y.k where x.k = 1)", map[string]string{"statement.subqueries.access": "primary_key+index+primary_key", "statement.subqueries.index": "+t_a+"}},
		{"select k from t where k in (select y.k from u x join e z on z.k = x.k join t y on y.a = x.a where x.s = 'x')", map[string]string{"statement.subqueries.access": "index+primary_key+index", "statement.subqueries.index": "u_s++t_a"}},
		{"select k from t where n > 0 or k in (select k from u)", map[string]string{"statement.in.values": "", "statement.subqueries.access": "skipped", "statement.ors": "1"}},
		{"select n from t group by n having n in (select k from u) or n = 9", map[string]string{"statement.in.values": "4", "statement.subqueries.access": "full_scan"}},
		{"select n from t group by n having n > 0 or n in (select k from u)", map[string]string{"statement.in.values": "", "statement.subqueries.access": "skipped"}},
		{"select k from t where k in (select x.k from u x join t y on y.k = x.k and (y.n = 1 or y.n = 2))", map[string]string{"statement.ors": "1"}},
		{"select k from t where k in (select k from u) order by k limit 0", map[string]string{"statement.in.values": "", "statement.subqueries.access": "", "statement.subqueries": "1"}},
		{"select k from t where k in (select k from u order by k limit 0)", map[string]string{"statement.in.values": "0", "statement.in.null": "false", "statement.subqueries.access": "none", "statement.subqueries.rows_read": "0"}},
	} {
		is.Equal(t, "", i.query(c.src).err, c.src)
		e, _ := h.last(t)
		for name, want := range c.want {
			is.Equal(t, want, e[name], c.src+": "+name)
		}
	}
}

func TestEngine_inSubqueryErrors(t *testing.T) {
	t.Run("should give the stop of an instance that is closed after the first row, and no row of a NOT IN that it has not looked up", func(t *testing.T) {
		d := newDuo(t, 0, "create table t (k int primary key, b int) strict, without rowid", "insert into t values (1, 0), (2, 3)",
			"create table u (k int primary key, a int) strict, without rowid", "insert into u values (1, 0), (2, 2), (3, 3), (4, 9)")
		// The rows of y are held, so that the closed cache reads none after the first.
		const src = "select y.a from t join (select a, 1 as one, count(*) as n from u group by a) as y on y.one = 1 where t.k = 1 and y.a not in (select b from t)"
		d.run(src).ok()
		rows, err := d.i.c.Query(t.Context(), src)
		is.NotError(t, err)
		closed := make(chan error, 1)
		given := 0
		for _, err = range rows.All() {
			if err != nil {
				break
			}
			if given++; given == 1 {
				go func() { closed <- d.i.d.Close(context.WithoutCancel(t.Context())) }()
				<-d.i.d.Done()
			}
		}
		is.Equal(t, 1, given)
		is.Error(t, core.ErrClosed, err)
		is.NotError(t, rows.Close())
		is.NotError(t, <-closed)
	})

	t.Run("should give SQLite's errors of the tables, the names, and the columns, where SQLite gives them", func(t *testing.T) {
		d := newDuo(t, 0, inSubquerySetUp...)
		for _, src := range []string{
			// The tables of a select come first, then those of ON, and those of HAVING last.
			"select nosuch from t where k in (select k from missing)",
			"select k from t where k in (select nosuch from u) and a in (select a from missing)",
			"select t.k from t join u on u.k = t.k and t.k in (select k from missing1) where t.k in (select k from missing2)",
			"select t.k from t join u on u.k = t.k and t.k = (select k from missing1) where t.k = (select k from missing2)",
			"select t.k from t join u on u.k = t.k and exists (select k from missing1) where exists (select k from missing2)",
			"select k from t where k in (select x.k from u x join missing y on y.k = x.k)",
			"select t.k, count(*) from t join u on u.k = t.k and t.k in (select k from missing1) group by t.k having t.k in (select k from missing2)",
			"select t.k, count(*) from t left join u on u.k = t.k and t.k in (select k from missing1) group by t.k having t.k in (select k from missing2)",
			"select t.k, count(*) from t join u on u.k = t.k and t.k in (select k from missing1) where t.k in (select k from missing3) group by t.k having t.k in (select k from missing2)",
			"select k from t where k in (select z.* from u) and a in (select k from missing)",
			"select k from t where k in (select z.* from u) and nosuch = 1",
			"select z.* from t where k in (select x.k from u x join missing y on y.k = x.k)",
			"select z.*, t.k from t join u on u.k = t.k and t.k in (select x.k from u x join e y on y.k = x.k join missing w on w.k = x.k)",
			"select k from t where k in (select t.* from u)",
			// A subquery before the side on the left, and NOT before both.
			"select k from t where nosuch in (select nosuch2 from u)",
			"select k from t where lower(nosuch) in (select nosuch2 from u)",
			"select k from t where nosuch in (select k from u)",
			"select k from t where nosuch is null and k in (select nosuch2 from u)",
			"select k from t where nosuch is null and k not in (select nosuch2 from u)",
			"select k from t where nosuch is null and nosuch2 in (select k from u)",
			"delete from t where nosuch is null and k in (select k from missing)",
			"delete from t where nosuch is null and k not in (select k from missing)",
			"delete from t where nosuch in (select k from missing)",
			"delete from t where nosuch = 1 and k in (select k from missing)",
			"update t set a = 1 where k in (select nosuch from u) returning nosuch2",
			"select n from t group by n having n in (select nosuch2 from u) and n in (select k from u where nosuch3 = 1)",
			// Each clause of a subquery.
			"select k from t where k in (select k from u where nosuch = 1)",
			"select k from t where k in (select k from u order by nosuch)",
			"select k from t where k in (select k from u x join e y on y.k = x.k)",
			"select k from t where k in (select sum(k) from u where sum(k) = 1)",
			// More than one column, after every name and before those of RETURNING.
			"select k from t where k in (select k, a from u)",
			"select k from t where k in (select * from u)",
			"select k from t where k + 1 not in (select * from u)",
			"select k from t where 1 in (select u.* from u)",
			"select k from t where k in (select * from u) order by nosuch",
			"select k from t where k in (select k, a from u) and nosuch = 1",
			"select t.k from t join u on u.k = t.k and t.k in (select k, a from u)",
			"select n from t group by n having n in (select k, a from u)",
			"select k from t where k in (select count(distinct a, k) from u) and nosuch = 1",
			"select k from t where nosuch = 1 and k in (select count(distinct a, k) from u)",
			"update t set a = 1 where k in (select * from u) returning nosuch",
			"delete from t where k in (select k, a from u)",
			"select k from t where k in (select s from u) and k in (select k, a from u)",
		} {
			got := d.run(src).got
			is.True(t, got.err != "" && got.err != "not supported", src+": "+got.err)
			is.Equal(t, d.o.run(t, src).offset, got.offset, src)
		}
	})

	t.Run("should give an error of the subquery before any row, also where the table has none, and not where nothing needs it", func(t *testing.T) {
		d := newDuo(t, 0, inSubquerySetUp...)
		const src = "k in (select 6 / (k - 1) from u)"
		for _, c := range []struct{ src, want string }{
			{"select k from t where " + src, "evaluation error"},
			{"select k from e where " + src, "evaluation error"},
			{"select k from t where n = 99 and " + src, "evaluation error"},
			{"select n from t group by n having n in (select 6 / (k - 1) from u)", "evaluation error"},
			{"delete from t where " + src, "evaluation error"},
			{"select k from t where n > 0 or " + src, ""},
			{"select k from t where n > 1 or " + src, "evaluation error"},
			{"select n from t group by n having n > 0 or n in (select 6 / (k - 1) from u)", ""},
			{"select n from t group by n having n > 1 or n in (select 6 / (k - 1) from u)", "evaluation error"},
			{"select k from t where " + src + " order by k limit 0", ""},
		} {
			var got answer
			if strings.HasPrefix(c.src, "delete") {
				got = d.i.exec(c.src)
			} else {
				got = d.i.query(c.src)
			}
			is.Equal(t, c.want, got.err, c.src)
			if !strings.Contains(c.src, " or ") {
				is.Equal(t, 0, len(got.before), c.src)
			}
		}
		d.same()
	})

	t.Run("should test IN of a subquery in HAVING on the finished groups, whose errors come first, unlike IN of a list", func(t *testing.T) {
		d := newDuo(t, 0, append(slices.Clone(inSubquerySetUp), "create table ov (k int primary key, g int, n int) strict, without rowid",
			"insert into ov values (1, 1, 9223372036854775807), (2, 1, 1), (3, 2, 5)")...)
		for _, having := range []string{
			"g in (select k from u where k = 2)", "g not in (select k from u where k = 1)", "99 in (select k from u)", "(g in (select k from u where k = 2) or g = 7)",
			"g = 2 and g in (select k from u)", "g > 1 and 99 in (select k from u)", "g in (2) and g in (select k from u)", "g in (2)",
		} {
			for _, tail := range []string{"", " order by g limit 1", " order by sum(n), g"} {
				src := "select g, sum(n) from ov group by g having " + having + tail
				want, got := d.o.run(t, src), d.i.query(src)
				is.Equal(t, want.err, got.err, src)
				if want.err == "" {
					is.EqualSlice(t, slices.Sorted(slices.Values(want.rows)), slices.Sorted(slices.Values(got.rows)), src)
				}
			}
		}
	})

	t.Run("should give the values of a subquery that orders by a result column and drops the order", func(t *testing.T) {
		d := newDuo(t, 0, inSubquerySetUp...)
		for _, body := range []string{
			"select k + 1 as x from u order by x", "select k + 1 as x, a from u order by x", "select k + 1 as x from u order by a desc, x desc",
			"select x.k + 1 as v from u x join t y on y.k = x.k order by v", "select distinct k + 1 as x from u order by x", "select a + 1 as x from u group by a order by a",
		} {
			d.run("select k from t where k in (" + body + ")")
		}
	})

	t.Run("should refuse a subquery whose conditions are deeper than SQLite takes", func(t *testing.T) {
		d := newDuo(t, 0, inSubquerySetUp...)
		and := func(term string, n int) string { return strings.TrimSuffix(strings.Repeat(term+" and ", n), " and ") }
		for _, src := range []string{
			"select k from t where k in (select x.k from t x join u y on %v)", "select k from t where k not in (select x.k from t x left join u y on %v)",
			"select k from t where k in (select x.k from t x join u y on %v where x.k = 1)", "select k from t where k in (select x.k from t x where %v)",
			"select n from t group by n having n in (select x.k from t x join u y on %v)", "select k from t where k in (select x.k from t x join u y on y.k = x.k where %v)",
			"select x.k from t x join u y on y.k = x.k where %v",
		} {
			term := "x.k = y.k"
			switch {
			case strings.Contains(src, "x.k where %v"):
				term = "x.s is not null"
			case strings.HasSuffix(src, "x where %v)"):
				term = "x.k = 1"
			}
			deep := 0
			for n := 490; n <= 1000; n++ {
				if n == 505 {
					n = 985
				}
				text := fmt.Sprintf(src, and(term, n))
				want, got := d.o.run(t, text), d.i.query(text)
				if want.err != "" {
					is.Equal(t, "1/1: Expression tree is too large (maximum depth 1000)", want.err)
					want.err = "not supported"
					deep++
				}
				is.Equal(t, want.err, got.err, src, n)
			}
			is.True(t, deep > 0 && deep < 31, src)
		}
	})

	t.Run("should give the error of a text of the subquery that SQLite computes at the start, also where no row or group needs it", func(t *testing.T) {
		d := newDuo(t, 1000, inSubquerySetUp...)
		for _, src := range []string{
			"select k from t where n > 0 or s in (select s from e where s = '" + strings.Repeat("x", 600) + "' || ?)",
			"select n from t group by n having n > 0 or max(s) in (select s from e where s = '" + strings.Repeat("x", 600) + "' || ?)",
			"select k from t where n > 0 or s in (select x.s from t x join e y on y.k = x.k and y.s = '" + strings.Repeat("x", 600) + "' || ?)",
			"select k from t where n > 0 or s in (select s from e where k = 1 or s in ('a', '" + strings.Repeat("x", 600) + "' || ?))",
			"select k from t where n > 0 or s in (select s from e where s = '" + strings.Repeat("x", 1001) + "' || ?)",
			"select k from t where n > 0 or s in (select s from e where s in ('a', s, '" + strings.Repeat("x", 600) + "' || ?))",
			"select n from t group by n having 1 in (select sum(9223372036854775807) from t) and (n > 0 or max(s) in (select s from e where s = '" + strings.Repeat("x", 600) + "' || ?))",
		} {
			want := d.o.run(t, src, strings.Repeat("y", 600))
			is.Equal(t, "18/18: string or blob too big", want.err)
			is.Equal(t, want.err, d.i.queryValues(src, []*s4qlpb.Value{s4qlpb.Value_builder{Text: new(strings.Repeat("y", 600))}.Build()}).err)
		}
		// One with a call, or in a list of three, SQLite computes where a row reaches it.
		for _, src := range []string{
			"select k from t where n > 0 or s in (select s from u where s = hex(?))",
			"select n from t group by n having n > 0 or max(s) in (select s from u where s = hex(?))",
			"select k from t where n > 0 or s in (select s from e where s in ('a', 'b', '" + strings.Repeat("x", 600) + "' || ?))",
			"select k from t where n > 0 or s in (select x.s from t x left join u y on y.k = x.k and y.s = '" + strings.Repeat("x", 600) + "' || ?)",
		} {
			is.Equal(t, "", d.o.run(t, src, strings.Repeat("y", 600)).err)
			is.Equal(t, "", d.i.queryValues(src, []*s4qlpb.Value{s4qlpb.Value_builder{Text: new(strings.Repeat("y", 600))}.Build()}).err, src)
		}
		// The refusal of another type comes before an evaluation.
		for _, first := range []string{"k", "k + 1", "max(k)"} {
			src := "select k from t where s in (select " + first + " from u where s = '" + strings.Repeat("x", 600) + "' || ?)"
			is.Equal(t, "not supported", d.i.queryValues(src, []*s4qlpb.Value{s4qlpb.Value_builder{Text: new(strings.Repeat("y", 600))}.Build()}).err, first)
		}
	})

	t.Run("should give SQLite's error for a value whose record is longer than the limit, and none for a long name of a column", func(t *testing.T) {
		d := newDuo(t, 1000, "create table t (k int primary key, b blob) strict, without rowid", "create table e (k int primary key, s text) strict, without rowid", "insert into t values (1, null)")
		d.run("update t set b = ?", make([]byte, 499)).ok()
		for _, src := range []string{
			"select k from t where 'a' in (select lower(hex(b)) from t)",
			"select k from t where 'a' not in (select hex(b) || '1' from t)",
			"select k from t where k = 2 or x'01' in (select randomblob(998) from t)",
			"delete from t where 'a' not in (select lower(hex(b)) from t)",
		} {
			d.run(src).is("18/18: string or blob too big")
		}
		d.run("select k from t where x'01' in (select randomblob(997) from t)").ok()
		// SQLite measures a record only where it needs more memory than the register that takes it has. That
		// of hex often has room to spare, and with the address sanitizer, which gives no byte more than
		// SQLite asks for, it has none.
		is.True(t, slices.Contains([]string{"", "18/18: string or blob too big"}, d.o.run(t, "select k from t where 'a' in (select hex(b) from t)").err))
		is.Equal(t, "18/18: string or blob too big", d.i.query("select k from t where 'a' in (select hex(b) from t)").err)
		d.run("select k from t where 'a' not in (select s || '" + strings.Repeat("v", 998) + "' from e)").ok()
	})
}

// TestEngine_inSubqueryRefusals pins what is refused of IN of a subquery, follows the advice of each
// refusal, and requires SQLite's rows of the refused statement of the rewrite.
func TestEngine_inSubqueryRefusals(t *testing.T) {
	// list gives the text of the list of the rows of the subqueries, each a statement of its own.
	list := func(t *testing.T, d *duo, queries ...string) string {
		t.Helper()
		var values []string
		for _, src := range queries {
			got := d.i.query(src)
			is.Equal(t, "", got.err, src)
			for _, v := range got.rows {
				if text, ok := strings.CutPrefix(v, `"`); ok {
					v = "'" + strings.TrimSuffix(text, `"`) + "'"
				}
				values = append(values, v)
			}
		}
		is.True(t, len(values) > 0)
		return "(" + strings.Join(values, ", ") + ")"
	}
	const first = "run the subquery as a statement of its own first, and "
	const inner = "run the inner SELECT as a statement of its own first, and "
	const outside = ", or, where it names a column outside it, read the rows of the statement first, without the subquery and any LIMIT, DISTINCT, GROUP BY, or aggregate, and run the SELECT around it for each of them in the same transaction, after any WITH of the statement, and with the columns of the row as arguments"
	const named = "; before that, write each column in an aggregate with its table, since an aggregate of columns outside its subquery alone has no such rewrite"
	for _, c := range []struct {
		refused, want string
		rewrite       func(t *testing.T, d *duo) []string
	}{
		{"select k from t where (k, a) in (select k, a from u)", "row value before IN; " + first + "compare its columns with those of each row, as in (a = ? AND b = ?) OR (a = ? AND b = ?)",
			func(t *testing.T, d *duo) []string {
				var or []string
				for _, row := range d.i.query("select k, a from u").rows {
					v := strings.Split(row, ",")
					or = append(or, "(k = "+v[0]+" and a = "+v[1]+")")
				}
				return []string{"select k from t where " + strings.Join(or, " or ")}
			}},
		{"select k from t where (k, n) not in (select k, t from u where t is not null)", "row value before IN; " + first + "compare its columns with those of each row, as in (a <> ? OR b <> ?) AND (a <> ? OR b <> ?)",
			func(t *testing.T, d *duo) []string {
				var and []string
				for _, row := range d.i.query("select k, t from u where t is not null").rows {
					v := strings.Split(row, ",")
					and = append(and, "(k <> "+v[0]+" or n <> "+v[1]+")")
				}
				return []string{"select k from t where " + strings.Join(and, " and ")}
			}},
		{"select k from t where k in (select k from u where a in (select a from t))", "IN of a subquery in a subquery; " + inner + "write its values in the list" + outside,
			func(t *testing.T, d *duo) []string {
				return []string{"select k from t where k in (select k from u where a in " + list(t, d, "select a from t") + ")"}
			}},
		{"select k from t where k = (select max(k) from u where k in (select k from t))", "IN of a subquery in a subquery; " + inner + "write its values in the list" + outside + named,
			func(t *testing.T, d *duo) []string {
				return []string{"select k from t where k = (select max(k) from u where k in " + list(t, d, "select k from t") + ")"}
			}},
		{"select k from t where k in (select k from u where a = (select min(a) from t))", "subquery in a subquery, where s4ql runs one level; " + inner + "write what it gives as arguments" + outside + named,
			func(t *testing.T, d *duo) []string {
				return []string{"select k from t where k in (select k from u where a = " + strings.Trim(list(t, d, "select min(a) from t"), "()") + ")"}
			}},
		{"insert into t (k, n) values (1, 9) on conflict (k) do update set n = 9 where k in (select k from u)", "IN of a subquery in DO UPDATE; write one INSERT for each row, and before each, in the same transaction, run the subquery as a statement of its own, with the values of its row for the columns of excluded and those of the row that it meets, read by its key, for the columns of the table, as arguments, and write its values in the list",
			func(t *testing.T, d *duo) []string {
				return []string{"insert into t (k, n) values (1, 9) on conflict (k) do update set n = 9 where k in " + list(t, d, "select k from u")}
			}},
		{"select k, case when a in (select a from u) then 1 else 0 end from t", "IN of a subquery or a table in CASE or a function; run a SELECT of the values as a statement of its own first, and write them in the list, or, if it names a column of this statement, run it for each row with the values of the row as arguments, and compute the CASE or the function in the application",
			func(t *testing.T, d *duo) []string {
				return []string{"select k, case when a in (" + strings.Join(d.i.query("select a from u").rows, ", ") + ") then 1 else 0 end from t"}
			}},
		{"select k, coalesce(a in (select a from u where a is not null), 7) from t", "IN of a subquery or a table in CASE or a function; run a SELECT of the values as a statement of its own first, and write them in the list, with the test as CASE WHEN it is true THEN 1 WHEN its opposite is true THEN 0 END, or, if it names a column of this statement, run it for each row with the values of the row as arguments, and compute the CASE or the function in the application",
			func(t *testing.T, d *duo) []string {
				values := list(t, d, "select a from u where a is not null")
				return []string{"select k, coalesce(case when a in " + values + " then 1 when a not in " + values + " then 0 end, 7) from t"}
			}},
		{"select k, case when a in (select a from u where u.k = t.k) then 1 else 0 end from t", "IN of a subquery or a table in CASE or a function; run a SELECT of the values as a statement of its own first, and write them in the list, or, if it names a column of this statement, run it for each row with the values of the row as arguments, and compute the CASE or the function in the application",
			func(t *testing.T, d *duo) []string {
				yes := list(t, d, "select k from t where a in (select a from u where u.k = t.k)")
				return []string{"select k, 1 from t where k in " + yes, "select k, 0 from t where k not in " + yes}
			}},
		{"select k from t where iif(a not in (select a from u where a is not null), 1, 0) = 1", "IN of a subquery or a table in CASE or a function; run a SELECT of the values as a statement of its own first, and write them in the list, or, if it names a column of this statement, run it for each row with the values of the row as arguments, and compute the CASE or the function in the application",
			func(t *testing.T, d *duo) []string {
				return []string{"select k from t where iif(a not in (" + strings.Join(d.i.query("select a from u where a is not null").rows, ", ") + "), 1, 0) = 1"}
			}},
		{"select k, a in (select a from u where a is not null) from t", "IN of a subquery as a value; " + first + "write its values in the list, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments",
			func(t *testing.T, d *duo) []string {
				return []string{"select k, a in " + list(t, d, "select a from u where a is not null") + " from t"}
			}},
		{"update t set n = k in (select k from u)", "IN of a subquery in SET; select the keys of the rows for each value first, then write one UPDATE for each value, with its keys in WHERE, in one transaction",
			func(t *testing.T, d *duo) []string {
				yes, no := list(t, d, "select k from t where k in (select k from u)"), list(t, d, "select k from t where k not in (select k from u)")
				return []string{"update t set n = 1 where k in " + yes, "update t set n = 0 where k in " + no}
			}},
		{"select k from t where a in (select a from u union select k from u)", "compound SELECT in a subquery of IN; write one IN for each SELECT, joined by OR",
			func(*testing.T, *duo) []string {
				return []string{"select k from t where a in (select a from u) or a in (select k from u)"}
			}},
		{"select k from t where k not in (select a from u where a is not null union all select k from u)", "compound SELECT in a subquery of NOT IN; write one NOT IN for each SELECT, joined by AND",
			func(*testing.T, *duo) []string {
				return []string{"select k from t where k not in (select a from u where a is not null) and k not in (select k from u)"}
			}},
		{"select k from t where k in (select k from u except select a from u where a is not null)", "compound SELECT in a subquery of IN; run each SELECT as a statement of its own first, combine their rows in the application, and write the values in the list, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments",
			func(t *testing.T, d *duo) []string {
				all, but := d.i.query("select k from u").rows, d.i.query("select a from u where a is not null").rows
				all = slices.DeleteFunc(all, func(v string) bool { return slices.Contains(but, v) })
				return []string{"select k from t where k in (" + strings.Join(all, ", ") + ")"}
			}},
		{"select k from t where k in (values (1), (2))", "IN of VALUES; write the values in the list, as in x IN (1, 2)",
			func(*testing.T, *duo) []string { return []string{"select k from t where k in (1, 2)"} }},
		{"select k from t where k in (select 1)", "IN of a SELECT without FROM; write the value in the list, as in x IN (1)",
			func(*testing.T, *duo) []string { return []string{"select k from t where k in (1)"} }},
		{"select k from t where k in (select 1 where 1 = 1)", "IN of a SELECT without FROM and with WHERE, GROUP BY, HAVING, or LIMIT; decide in the application whether it gives its value, and write the value, if it does, in the list, as in x IN (1)",
			func(*testing.T, *duo) []string { return []string{"select k from t where k in (1)"} }},
		{"select k not in () from t", "empty IN list; write 0 for IN and 1 for NOT IN, or as a condition 1 = 0 and 1 = 1",
			func(*testing.T, *duo) []string { return []string{"select 1 from t"} }},
		{"select k from t where k not in () and n = 1", "empty IN list; write 0 for IN and 1 for NOT IN, or as a condition 1 = 0 and 1 = 1",
			func(*testing.T, *duo) []string { return []string{"select k from t where 1 = 1 and n = 1"} }},
		{"select k in one from t", "IN of a table; run a SELECT of its column as a statement of its own first, and write the values in the list",
			func(t *testing.T, d *duo) []string {
				return []string{"select k in " + list(t, d, "select v from one") + " from t"}
			}},
		{"select k from t where k in one", "IN of a table; write IN (SELECT ... FROM ...) with the column of the table",
			func(*testing.T, *duo) []string { return []string{"select k from t where k in (select v from one)"} }},
		{"select k from t where a in (select a from u group by a order by count(*))", "ORDER BY an aggregate in a subquery of IN without LIMIT; leave out ORDER BY, which decides nothing there",
			func(*testing.T, *duo) []string {
				return []string{"select k from t where a in (select a from u group by a)"}
			}},
		{"select k from t where a in (select distinct a from u group by a, k having count(*) > 0)", "DISTINCT with GROUP BY that the select list does not repeat; leave out DISTINCT, which decides nothing in a subquery of IN without LIMIT",
			func(*testing.T, *duo) []string {
				return []string{"select k from t where a in (select a from u group by a, k having count(*) > 0)"}
			}},
		{"select k from t where a in (select distinct a from u order by k limit 1)", "ORDER BY k outside the list of SELECT DISTINCT; read the values in a statement of its own, and write them in the list, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments",
			func(t *testing.T, d *duo) []string {
				return []string{"select k from t where a in (" + strings.Split(d.i.query("select a, k from u order by k").rows[0], ",")[0] + ")"}
			}},
		{"select k from t where a in (select distinct a from u where a is not null order by t desc, a limit 1)", "ORDER BY t outside the list of SELECT DISTINCT; read the values in a statement of its own, and write them in the list, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments",
			func(t *testing.T, d *duo) []string {
				return []string{"select k from t where a in (" + strings.Split(d.i.query("select a, t, k from u where a is not null order by t desc, a, k").rows[0], ",")[0] + ")"}
			}},
		{"select k from t where a in (select distinct a from u order by k + 1 limit 1)", "ORDER BY outside the list of SELECT DISTINCT; read the values in a statement of its own, and write them in the list, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments",
			func(t *testing.T, d *duo) []string {
				return []string{"select k from t where a in (" + strings.Split(d.i.query("select a, k + 1 as x from u order by x, k").rows[0], ",")[0] + ")"}
			}},
		{"select k from t where a in (select distinct a from u order by k, s limit 1)", "ORDER BY k outside the list of SELECT DISTINCT; read the values in a statement of its own, and write them in the list, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments",
			func(t *testing.T, d *duo) []string {
				return []string{"select k from t where a in (" + strings.Split(d.i.query("select a, k, s from u order by k").rows[0], ",")[0] + ")"}
			}},
		{"select k from t where a in (select distinct a from u order by k + 1, s limit 1)", "ORDER BY outside the list of SELECT DISTINCT; read the values in a statement of its own, and write them in the list, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments",
			func(t *testing.T, d *duo) []string {
				return []string{"select k from t where a in (" + strings.Split(d.i.query("select a, k, s from u order by k").rows[0], ",")[0] + ")"}
			}},
	} {
		t.Run(c.refused, func(t *testing.T) {
			d := newDuo(t, 0, append(slices.Clone(inSubquerySetUp), "create table one (v int primary key) strict, without rowid", "insert into one values (2)", "insert into one values (6)",
				"create table i (v integer primary key) strict, without rowid", "insert into i values (1)")...)
			query := strings.HasPrefix(c.refused, "select")
			run := func(src string) answer {
				if query {
					return d.i.query(src)
				}
				return d.i.exec(src)
			}
			got := run(c.refused)
			is.Equal(t, "not supported", got.err)
			is.True(t, strings.HasPrefix(got.message, "s4ql: not supported: "+c.want+" (at offset "), got.message)
			rewrite := c.rewrite(t, d)
			want := d.o.run(t, c.refused)
			is.Equal(t, "", want.err)
			is.True(t, !query || len(want.rows) > 0, "rows of SQLite")
			var rows []string
			for _, src := range rewrite {
				got = run(src)
				is.Equal(t, "", got.err, src)
				rows = append(rows, got.rows...)
			}
			if query {
				is.EqualSlice(t, slices.Sorted(slices.Values(want.rows)), slices.Sorted(slices.Values(rows)), rewrite[0])
			}
			is.Equal(t, d.o.state(t), d.i.state())
		})
	}

	const convert = "; run the subquery as a statement of its own first, convert its values without rounding to the type of the other side in the application, for the number of a column, but not of an expression, in text to each spelling that the text has, and write them in the list"
	t.Run("should give what SQLite gives for a value of another type, once the application has converted it", func(t *testing.T) {
		d := newDuo(t, 0, "create table t (k int primary key, a int, s text, r real) strict, without rowid", "create table u (k int primary key, a int, s text, r real) strict, without rowid",
			"insert into t values (1, 10, '10', 1.0), (2, 5, '5', 2.5), (3, null, null, null), (4, 7, '7', 7.0), (6, null, '010', null)", "insert into u values (1, 10, '5', 2.0), (2, 1, 'x', 2.5), (3, 2, '10', 1.0)")
		// A text that is no number, and a real that is no integer, equal no integer.
		number := func(v string) string {
			f, err := strconv.ParseFloat(strings.Trim(strings.TrimPrefix(v, "real "), `"`), 64)
			if err != nil || f != math.Trunc(f) {
				return ""
			}
			return fmt.Sprint(int64(f))
		}
		for _, c := range []struct {
			left, column string
			convert      func(v string) string
		}{
			{"a", "s", number}, {"k", "r", number},
			{"s", "a", func(v string) string { return "'" + v + "', '0" + v + "'" }},
			{"s", "a + 0", func(v string) string { return "'" + v + "'" }},
			{"r", "k", func(v string) string { return v + ".0" }},
		} {
			for _, op := range []string{" in ", " not in "} {
				refused := "select k from t where " + c.left + op + "(select " + c.column + " from u)"
				got := d.i.query(refused)
				is.Equal(t, "not supported", got.err)
				is.True(t, strings.HasSuffix(got.message, convert), got.message)
				var values []string
				for _, v := range d.i.query("select " + c.column + " from u").rows {
					if v = c.convert(v); v != "" {
						values = append(values, v)
					}
				}
				want := d.o.run(t, refused)
				is.True(t, len(want.rows) > 0, refused)
				got = d.i.query("select k from t where " + c.left + op + "(" + strings.Join(values, ", ") + ")")
				is.Equal(t, "", got.err, got.message)
				is.EqualSlice(t, slices.Sorted(slices.Values(want.rows)), slices.Sorted(slices.Values(got.rows)), refused)
			}
		}
	})

	t.Run("should refuse values of several types on either side, and say to give them one", func(t *testing.T) {
		d := newDuo(t, 0, inSubquerySetUp...)
		const one = "; write every value that CASE or the function gives with one type, such as 0.0 instead of 0 beside a real"
		for _, test := range []struct{ src, message, instead string }{
			{"select k from t where case when n > 1 then r else 2 end in (select r from u)", "subquery 1, of the column u.r of type REAL, compared with an expression of type integer or real", "select k from t where case when n > 1 then r else 2.0 end in (select r from u)"},
			{"select k from t where r in (select case when a > 5 then r else 0 end from u)", "subquery 1, of an expression of type integer or real, compared with the column t.r of type REAL", "select k from t where r in (select case when a > 5 then r else 0.0 end from u)"},
			{"select r from t group by r having case when r > 1.0 then r else 0 end in (select r from u)", "integers and reals compared with a real", "select r from t group by r having case when r > 1.0 then r else 0.0 end in (select r from u)"},
			{"select r from t group by r having r in (select case when a > 5 then r else 0 end from u)", "a real compared with integers and reals", "select r from t group by r having r in (select case when a > 5 then r else 0.0 end from u)"},
		} {
			got := d.i.query(test.src)
			is.Equal(t, "not supported", got.err, test.src)
			message, _, _ := strings.Cut(got.message, " (at offset ")
			is.Equal(t, "s4ql: not supported: "+test.message+one, message, test.src)
			is.Equal(t, d.o.run(t, test.src).String(), d.i.query(test.instead).String(), test.instead)
		}
	})

	t.Run("should refuse a value of another type than the side on the left, which SQLite converts", func(t *testing.T) {
		d := newDuo(t, 0, inSubquerySetUp...)
		for _, c := range []struct{ src, want string }{
			{"select k from t where a in (select s from u)", "subquery 1, of the column u.s of type TEXT, compared with the column t.a of type INT" + convert},
			{"select k from t where s in (select a from u)", "subquery 1, of the column u.a of type INT, compared with the column t.s of type TEXT" + convert},
			{"select k from t where k in (select r from u)", "subquery 1, of the column u.r of type REAL, compared with the column t.k of type INT" + convert},
			{"select k from t where k + 1 in (select count(*) * 1.5 from u)", "subquery 1, of an expression of type real, compared with an expression of type integer" + convert},
			{"select k from t where ? in (select s from u)", "subquery 1, of the column u.s of type TEXT, compared with argument 1, which is an integer" + convert},
			{"select n from t group by n having n in (select s from u)", "an integer compared with text" + convert + " (at offset 34)"},
		} {
			var got answer
			if strings.Contains(c.src, "?") {
				got = d.i.query(c.src, 1)
			} else {
				got = d.i.query(c.src)
			}
			is.Equal(t, "not supported", got.err, c.src)
			is.Equal(t, "s4ql: not supported: "+c.want, got.message, c.src)
		}
	})
}

func TestJudgeJoin_inSubquery(t *testing.T) {
	judge := func(t *testing.T, src string, fake bool) string {
		d := newDuo(t, 1000, "create table t (k int primary key, a int, s text) strict, without rowid", "create table u (k int primary key, a int) strict, without rowid",
			"insert into t values (1, 10, 'a')", "update t set s = hex(hex(hex(hex('0123456789012345678901234567890123456789'))))", "insert into t values (2, 20, 'b')", "insert into u values (1, 10)")
		s, err := stmt.Check(src)
		is.NotError(t, err)
		got := d.i.query(src)
		if fake {
			got = answer{columns: got.columns}
		}
		is.Equal(t, "", got.err, src)
		return judgeJoin(t, d.o, stmttest.Call{Src: src, Query: true}, s.(*stmt.Select), got, nil, nil, nil)
	}

	t.Run("should take the rows of the engine where SQLite computes a text too long before IN of a subquery in an OR", func(t *testing.T) {
		is.Equal(t, "", judge(t, "select k from t where a in (select a from u) or hex(s) = 'q'", false))
	})

	t.Run("should report rows where SQLite gives another error", func(t *testing.T) {
		is.True(t, strings.Contains(judge(t, "select k from t where a in (select k, a from u) or k = 1", true), "sub-select returns 2 columns"))
	})
}
