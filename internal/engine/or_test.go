package engine_test

import (
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// orSetUp has a table with a column of each type beside the key, NULL in every column that takes it, an
// index that a condition outside an OR can use, and a second table for the subqueries.
var orSetUp = []string{
	"create table t (k int primary key, a int, n int not null, r real, s text, b blob) strict, without rowid",
	"create index t_n on t (n)",
	"insert into t values (1, 10, 1, 1.5, 'x', x'01')",
	"insert into t values (2, 20, 1, -0.0, 'y', x'02')",
	"insert into t values (3, 30, 2, null, 'Y', x'')",
	"insert into t values (4, null, 2, 4.5, null, null)",
	"insert into t values (5, 10, 3, 5.5, 'z', x'05')",
	"insert into t values (6, null, 0, null, null, null)",
	"create table u (k int primary key, a int, s text) strict, without rowid",
	"insert into u values (1, 10, 'x')",
	"insert into u values (2, null, null)",
	"insert into u values (3, 30, 'z')",
	"create table e (k int primary key, s text) strict, without rowid",
}

// orConditions hold for the table t of [orSetUp], each with an OR, and SQLite gives the same rows for them
// as s4ql, in any order of their evaluation.
var orConditions = []struct {
	where string
	args  []any
}{
	// True, false, and NULL on either side.
	{"a = 10 or n = 2", nil},
	{"n = 2 or a = 10", nil},
	{"a = 10 or a = 20", nil},
	{"a > 100 or n > 100", nil},
	{"a = null or n = 1", nil},
	{"a = null or a = null", nil},
	{"a = 10 or a is null", nil},
	{"a is not null or s is null", nil},
	{"a <> 10 or r > 4.0", nil},
	// Each kind of condition in a side.
	{"a in (10, 30) or s not in ('y')", nil},
	{"a in (20, null) or a not in (10, null)", nil},
	{"r = 0.0 or b = x''", nil},
	{"lower(s) = 'y' or a + 1 = 11", nil},
	{"a = k * 10 or n = k", nil},
	{"5 < k or 3 > k", nil},
	{"hex(b) = '05' or s || 'a' = 'xa'", nil},
	{"a = ? or s = ?", []any{int64(20), "z"}},
	{"a = ? or s = ?", []any{nil, "z"}},
	{"k = (select k from u where a = 30) or n = 2", nil},
	{"n = 2 or k = (select k from u where a = 30)", nil},
	{"k = (select k from u where a = 99) or n = 2", nil},
	{"a = (select max(a) from u) or a = (select min(a) from u)", nil},
	{"exists (select * from u where a = 10) or n = 2", nil},
	{"n = 2 or exists (select * from u where a = 99)", nil},
	{"k = 1 or n = 2 and exists (select * from u)", nil},
	// AND inside, OR inside AND, parentheses, and precedence without them.
	{"a = 10 or a = 20 and n = 9", nil},
	{"(a = 10 or a = 20) and n = 1", nil},
	{"n = 1 and (a = 10 or a = 20)", nil},
	{"a = 10 and n = 3 or a = 20 and n = 1", nil},
	{"(a = 10 or n = 2) and (k > 3 or s = 'x')", nil},
	{"n = 2 or (a = 10 and (s = 'x' or (k = 5 and r > 5.0)))", nil},
	{"((n = 1)) and ((((a = 10)) or (a is null)))", nil},
	{"a = 30 or a = 20 or a = 10 or n = 0", nil},
	{"a = 30 or (a = 20 or (a = 10 or n = 0))", nil},
	// Sides between values, and whole ORs of them.
	{"1 = 1 or a = 10", nil},
	{"1 = 2 or a = 10", nil},
	{"a = 10 or 1 = 1", nil},
	{"a = 10 or null = 1", nil},
	{"a = 10 and 1 = 1 or 2 = 2 and n = 2", nil},
	{"1 = 2 or 2 = 2", nil},
	{"1 = 2 or ? is not null", []any{nil}},
	{"null = 1 or 1 = 2", nil},
	{"n = 1 and (1 = 2 or 2 = 2)", nil},
	{"n = 1 and (1 = 2 or null = 2)", nil},
	{"(? = 1 or ? = 1) and n = 1", []any{int64(2), int64(1)}},
	{"(? is null or n = ?) and k < 5", []any{nil, int64(3)}},
	{"(? is null or n = ?) and k < 5", []any{int64(2), int64(2)}},
	{"(select count(*) from u) = 3 or 1 = 2", nil},
	{"(select count(*) from u) = 4 or 1 = 2", nil},
	{"exists (select * from u where k = 9) or 1 in (2, 3)", nil},
	// With conditions that serve the access.
	{"k > 2 and (a = 10 or n = 2)", nil},
	{"(a = 10 or n = 2) and k > 2 and n > 1", nil},
	{"k = 4 and (a = 10 or n = 2)", nil},
	{"k = 2 and (a = 10 or n = 2)", nil},
}

func TestEngine_or(t *testing.T) {
	t.Run("should give SQLite's rows for an OR of every kind of condition, with NULL, AND, parentheses, and values", func(t *testing.T) {
		d := newDuo(t, 0, orSetUp...)
		for _, c := range orConditions {
			for _, rest := range []string{" order by k", " order by a desc, k limit 2", " order by k desc limit 1"} {
				d.run("select k, a from t where "+c.where+rest, c.args...).ok()
			}
			d.run("select count(*), sum(a), min(s) from t where "+c.where, c.args...).ok()
			d.run("select n, count(*) from t where "+c.where+" group by n order by n", c.args...).ok()
		}
	})

	t.Run("should give the rows of a query without ORDER BY in the order of its access in either direction", func(t *testing.T) {
		d := newDuo(t, 0, orSetUp...)
		for _, c := range []struct{ where, order string }{
			{"a = 10 or n = 2", "k"},
			{"n > 0 and (a = 10 or a is null)", "n, k"},
			{"n = 1 and (a = 10 or a = 20)", "k"},
			{"k > 1 and (a = 10 or a is null)", "k"},
		} {
			seen := map[string]bool{}
			for seed := range uint64(8) {
				d.i.e.SetSeed(seed)
				q := "select k from t where " + c.where
				got := d.i.query(q)
				is.Equal(t, "", got.err, q)
				seen[strings.Join(got.rows, " ")] = true
			}
			want := map[string]bool{}
			for _, desc := range []string{"", " desc"} {
				order := strings.ReplaceAll(c.order, ",", desc+",") + desc
				want[strings.Join(d.o.run(t, "select k from t where "+c.where+" order by "+order).rows, " ")] = true
			}
			is.Equal(t, fmt.Sprint(want), fmt.Sprint(seen), c.where)
		}
	})

	t.Run("should choose the access by the conditions outside the OR alone, and read the whole table without one", func(t *testing.T) {
		h := &events{}
		i := newInstance(t, engine.Options{Logger: slog.New(h)})
		for _, src := range orSetUp {
			is.Equal(t, "", i.exec(src).err, src)
		}
		for _, c := range []struct{ where, want string }{
			{"k = 1 or k = 2", "full_scan reads 6 gives 1 2"},
			{"n = 1 or n = 1", "full_scan reads 6 gives 1 2"},
			{"(k = 1 or a = 20)", "full_scan reads 6 gives 1 2"},
			{"n = 1 and (a = 10 or k = 2)", "index t_n reads 2 gives 1 2"},
			{"(a = 10 or k = 2) and n = 1", "index t_n reads 2 gives 1 2"},
			{"k = 2 and (a = 10 or k = 2)", "primary_key reads 1 gives 2"},
			{"k >= 5 and (a = 10 or k = 2)", "primary_key reads 2 gives 5"},
			{"(k = 1)", "primary_key reads 1 gives 1"},
			{"((k = 1) and (n = 1))", "primary_key reads 1 gives 1"},
			{"1 = 2 or 2 = 3", "none reads 0 gives "},
			{"1 = null or null = 3", "none reads 0 gives "},
			{"a = 10 and (1 = 2 or 2 = 3)", "none reads 0 gives "},
			{"(a = 10 or n = 2) and (select count(*) from u) = 0", "none reads 3 gives "},
			{"(a = 10 or n = 2 and (k = 1 or k = 3)) and (select count(*) from u) = 0", "none reads 3 gives "},
			{"(a = 10 or n = 2 and (k = 1 or 1 + 1 = n)) and (select count(*) from u) = 0", "full_scan reads 9 gives "},
			{"(a = 10 or 1 + 1 = n) and (select count(*) from u) = 0", "full_scan reads 9 gives "},
			{"1 = 2 or 2 = 2", "full_scan reads 6 gives 1 2 3 4 5 6"},
			{"1 = 2 or k = 1", "full_scan reads 6 gives 1"},
		} {
			src := "select k from t where " + c.where
			got := i.query(src)
			is.Equal(t, "", got.err, src)
			e, _ := h.last(t)
			access := e[engine.AttrAccess]
			if e[engine.AttrIndex] != "" {
				access += " " + e[engine.AttrIndex]
			}
			is.Equal(t, c.want, fmt.Sprint(access, " reads ", e[engine.AttrRowsRead], " gives ", strings.Join(slices.Sorted(slices.Values(got.rows)), " ")), src)
		}
	})

	t.Run("should not compute what no row reaches, and give the error of what a row reaches", func(t *testing.T) {
		d := newDuo(t, 0, orSetUp...)
		for _, c := range []struct{ where, want string }{
			// The right side after a true left one, for every row.
			{"n >= 0 or 1 / (k - 1) = 5", ""},
			{"n >= 0 or 1 + 9223372036854775807 = k", ""},
			{"n >= 0 or 1 + 9223372036854775807 = 1", ""},
			{"n >= 0 or k in (1, 1 + 9223372036854775807)", ""},
			{"n >= 0 or a = (select a from u)", ""},
			{"n >= 0 or (select a from u) = 1", ""},
			{"n >= 0 or a = 5 and 1 + 9223372036854775807 = 1", ""},
			{"1 = 1 or 1 + 9223372036854775807 = 1", ""},
			{"1 = 1 or 1 / (k - 1) = 1", ""},
			{"1 = 1 or (select a from u) = 1", ""},
			// The rest of a side after a condition that is not true.
			{"n < 0 and 1 + 9223372036854775807 = 1 or n = 1", ""},
			{"a = null and 1 + 9223372036854775807 = 1 or n = 1", ""},
			{"a = null and a = (select a from u) or n = 1", ""},
			// A false or NULL left side, for one row or for all.
			{"k <> 3 or 1 + 9223372036854775807 = 1", "s4ql: integer overflow in + (at offset %v)"},
			{"a <> 1 or 1 + 9223372036854775807 = 1", "s4ql: integer overflow in + (at offset %v)"},
			{"1 = 2 or 1 + 9223372036854775807 = 1", "s4ql: integer overflow in + (at offset %v)"},
			{"null = 2 or 1 + 9223372036854775807 = 1", "s4ql: integer overflow in + (at offset %v)"},
			// The left side, also where the right is true.
			{"1 + 9223372036854775807 = 1 or n >= 0", "s4ql: integer overflow in + (at offset %v)"},
			// A condition outside before the OR leaves it out, and one after it does not.
			{"k = 9 and (n = 5 or 1 + 9223372036854775807 = 1)", ""},
			{"(n = 5 or 1 + 9223372036854775807 = 1) and k = 9", ""},
			{"1 = 2 and (1 = 2 or 1 + 9223372036854775807 = 1)", ""},
			{"1 = 2 and (n = 5 or 1 + 9223372036854775807 = 1)", ""},
			{"n = 9 and (n = 5 or 1 + 9223372036854775807 = 1)", ""},
		} {
			src := "select k from t where " + c.where
			got := d.i.query(src)
			if c.want == "" {
				is.Equal(t, "", got.err, src+": "+got.message)
				continue
			}
			is.Equal(t, evaluationError, got.err, src)
			is.Equal(t, fmt.Sprintf(c.want, strings.Index(src, "1 + 9223372036854775807")), got.message, src)
		}
		// No row of an empty table reaches a side, but an OR between values is tested without one.
		is.Equal(t, "", d.i.query("select k from e where k = 1 or 1 + 9223372036854775807 = 1").err)
		is.Equal(t, "", d.i.query("select k from e where k = 1 or k = (select a from u)").err)
		is.Equal(t, evaluationError, d.i.query("select k from e where 1 = 2 or 1 + 9223372036854775807 = 1").err)
		// Nor is it with LIMIT 0.
		is.Equal(t, "", d.i.query("select k from t where 1 = 2 or 1 + 9223372036854775807 = 1 order by k limit 0").err)
	})

	t.Run("should give SQLite's string or blob too big where and only where SQLite gives it", func(t *testing.T) {
		d := newDuo(t, 1000, orSetUp...)
		long := strings.Repeat("y", 600)
		const failed = "18/18: string or blob too big"
		for _, c := range []struct {
			where string
			args  []any
			want  string
		}{
			// A call without a column.
			{"n >= 0 or s = hex(?)", []any{long}, ""},
			{"1 = 1 or s = hex(?)", []any{long}, ""},
			{"n = 1 or s = hex(?)", []any{long}, failed},
			{"n = 9 and s = hex(?) or k = 1", []any{long}, ""},
			{"n >= 0 or hex(?) = 'x'", []any{long}, ""},
			{"n = 1 or hex(?) = 'x'", []any{long}, failed},
			{"n >= 0 or s in ('x', hex(?))", []any{long}, ""},
			{"n = 1 or s in ('x', hex(?))", []any{long}, failed},
			{"1 = 2 or hex(?) = 'x'", []any{long}, failed},
			// A concatenation without a column and without a call, which SQLite computes first.
			{"n >= 0 or s = ? || ?", []any{long, long}, failed},
			{"1 = 1 or ? || ? = 'x'", []any{long, long}, failed},
			{"n = 9 and s in ('x', ? || ?) or k = 1", []any{long, long}, failed},
			{"n >= 0 or k = (select k from u where s = ? || ?)", []any{long, long}, failed},
			{"n >= 0 or exists (select * from u where ? || ? = s)", []any{long, long}, failed},
			{"n >= 0 or (n = 1 and (k = 1 or s = ? || ?))", []any{long, long}, failed},
			{"n >= 0 or s = cast(? || ? as text)", []any{long, long}, failed},
			{"n >= 0 or n in (7, 1 + cast(? || ? as integer))", []any{long, long}, failed},
			{"n >= 0 or cast(cast('9' || ? as text) || ? as blob) = x'00'", []any{long, long}, failed},
			{"n >= 0 or s = cast(length(? || ?) as text)", []any{long, long}, ""},
			// The operand of IN, which SQLite computes where a row reaches it, but for a list of one.
			{"n >= 0 or ? || ? in ('a', 'b')", []any{long, long}, ""},
			{"n >= 0 or cast(? || ? as text) not in ('a', s)", []any{long, long}, ""},
			{"n = 1 or ? || ? in ('a', 'b')", []any{long, long}, failed},
			{"n >= 0 or ? || ? in ('a')", []any{long, long}, failed},
			{"n >= 0 or ? || ? in (s)", []any{long, long}, ""},
			{"n >= 0 or cast(? || ? as blob) in (randomblob(4))", []any{long, long}, ""},
			// An error of s4ql's own beside it, which waits for a row.
			{"n >= 0 or n = 100 / cast('0' || '' as integer)", nil, ""},
			{"n >= 0 or n = 9223372036854775807 + cast('1' || '2' as integer)", nil, ""},
			{"n >= 0 or s = cast(cast(x'ff' as text) || ? as text)", []any{long}, ""},
			{"n >= 0 or n = 1 / ? + cast(? || ? as integer)", []any{int64(0), long, long}, failed},
			// One with a column, for each row.
			{"n >= 0 or s || ? || ? = 'x'", []any{long, long}, ""},
			{"n = 1 or s || ? || ? = 'x'", []any{long, long}, failed},
		} {
			for _, table := range []string{"t", "e"} {
				if table == "e" {
					c.where = strings.NewReplacer("n >= 0", "k >= 0", "n = ", "k = ").Replace(c.where)
				}
				src := "select k from " + table + " where " + c.where + " order by k"
				got := d.run(src, c.args...)
				if table == "t" {
					got.is(c.want)
				}
			}
		}
	})

	t.Run("should fail before any row for a text with a cast that fails, where SQLite goes on past it", func(t *testing.T) {
		d := newDuo(t, 1000, orSetUp...)
		long := strings.Repeat("y", 600)
		src := "select k from t where n >= 0 or s = cast(cast(x'ff' as text) || ? || ? as text) order by k"
		is.Equal(t, evaluationError, d.i.queryValues(src, values([]any{long, long})).err)
		is.Equal(t, "18/18: string or blob too big", d.o.run(t, src, oracleArgs([]any{long, long})...).err)
	})

	t.Run("should compute a subquery once, when the first row reaches it, and say what it read", func(t *testing.T) {
		h := &events{}
		i := newInstance(t, engine.Options{Logger: slog.New(h)})
		for _, src := range orSetUp {
			is.Equal(t, "", i.exec(src).err, src)
		}
		for _, c := range []struct{ where, want string }{
			{"n >= 0 or a = (select max(a) from u)", "6 rows, reads 6 of which 0, access skipped"},
			{"n = 1 or a = (select max(a) from u)", "3 rows, reads 9 of which 3, access full_scan"},
			{"a = (select max(a) from u) and n = 2 or k = (select k from u where k = 2)", "2 rows, reads 10 of which 4, access full_scan,primary_key"},
			{"k = (select k from u where k = 2) and (n = 1 or exists (select * from u))", "1 rows, reads 2 of which 1, access primary_key,skipped"},
			{"1 = 2 or exists (select * from u)", "6 rows, reads 7 of which 1, access full_scan"},
			{"1 = 1 or exists (select * from u)", "6 rows, reads 6 of which 0, access skipped"},
			// The third row of t reaches the subquery, whose second row fails it.
			{"n = 1 or a = (select a from u) order by k", "failed, reads 5 of which 2, access full_scan"},
		} {
			src := "select k from t where " + c.where
			got := i.query(src)
			outcome := fmt.Sprint(len(got.rows), " rows")
			if got.err != "" {
				is.Equal(t, evaluationError, got.err, src)
				outcome = "failed"
			}
			e, _ := h.last(t)
			is.Equal(t, c.want, fmt.Sprint(outcome, ", reads ", e[engine.AttrRowsRead], " of which ", e["statement.subqueries.rows_read"], ", access ", e["statement.subqueries.access"]), src)
		}
	})
}

func TestEngine_orEvent(t *testing.T) {
	h := &events{}
	i := newInstance(t, engine.Options{Logger: slog.New(h)})
	for _, src := range orSetUp {
		is.Equal(t, "", i.exec(src).err, src)
	}
	for _, c := range []struct{ src, want string }{
		{"select k from t where a = 10 and n = 1", ""},
		{"select k from t where a = 10 or n = 1", "1"},
		{"select k from t where a = 10 or n = 1 or s = 'x'", "1"},
		{"select k from t where (a = 10 or n = 1) and (a = 20 or n = 1 and (s = 'x' or k = 1))", "3"},
		{"select k from t where k = (select k from u where a = 10 or s = 'x' limit 1)", "1"},
		{"select n from t where a = 10 or n = 1 group by n having count(*) > 1 or 6 / (n + 1) = 3 and (n = 1 or n = 2)", "3"},
		{"select t.k from t left join u on u.k = t.k and (t.a = 10 or u.a = 10) where t.n = 1 or u.k is null", "2"},
		{"update t set a = 11 where a = 10 or n = 7 returning k", "1"},
		{"delete from t where a = 99 or n = 99", "1"},
		{"delete from t where a = 99 or nosuch = 99", "1"},
	} {
		if strings.HasPrefix(c.src, "delete") {
			i.exec(c.src)
		} else {
			i.query(c.src)
		}
		e, _ := h.last(t)
		is.Equal(t, c.want, e["statement.ors"], c.src)
	}
}

func TestEngine_orAgain(t *testing.T) {
	t.Run("should compute what an OR keeps again for each run of a statement", func(t *testing.T) {
		d := newDuo(t, 0, orSetUp...)
		const src = "select k from t where a = ? + 1 or n = (select max(a) from u) or s = ? || 'x' order by k"
		for _, args := range [][]any{{int64(9), ""}, {int64(29), "z"}, {nil, nil}, {int64(9), ""}} {
			d.run(src, args...).ok()
		}
		d.run("update u set a = 2 where k = 1 or a > 20").ok()
		is.EqualSlice(t, []string{"3", "4"}, d.i.queryValues(src, values([]any{nil, nil})).rows)
		d.run(src, nil, nil).ok()
	})

	t.Run("should draw random bytes for a side only where a row reaches it", func(t *testing.T) {
		d := newDuo(t, 0, orSetUp...)
		for _, where := range []string{"n >= 0 or b = randomblob(1000)", "n >= 0 or hex(randomblob(4)) = s", "n = 1 or b <> randomblob(4)", "b = x'01' or hex(randomblob(2)) = '00'"} {
			d.run("select k from t where " + where + " order by k").ok()
		}
		is.Equal(t, "", d.i.query("select k from t where n >= 0 or b = randomblob(1000000001)").err)
		is.Equal(t, "18/18: string or blob too big", d.i.query("select k from t where n > 0 or b = randomblob(1000000001)").err)
	})
}

func TestEngine_orNames(t *testing.T) {
	d := newDuo(t, 0, orSetUp...)
	for _, src := range []string{
		"select k from t where nosuch = 1 or nosuch2 = 1",
		"select k from t where a = 1 or nosuch2 = 1",
		"select k from t where a = 1 or n = 2 and nosuch = 1",
		"select k from t where nosuch is null or a = 1",
		"select k from t where nosuch is null or nosuch2 is null",
		"select k from t where nosuch is null or a = 1 and nosuch2 = 1",
		"select k from t where hex(nosuch) = 'a' or a = 1",
		"select k from t where a = 1 or k = (select nosuch from u)",
		"select k from t where a = 1 or k = (select k from nosuch)",
		"select k from t where nosuch = 1 or exists (select * from nosuch)",
		"select k from t where a = 1 or count(*) = 1",
		"select count(*) from t where a = 1 or count(*) = 1",
		"select k from t where a = 1 or k = (select * from u)",
		"select k from t where a = 1 or (select * from u) = k",
		"update t set a = 1 where a = 1 or k = (select * from u)",
		"update t set a = 1 where a = 1 or (select * from u) <> k",
		"update t set nosuch = 1 where nosuch2 = 1 or a = 1",
		"delete from t where a = 1 or nosuch = 1",
		"delete from t where a = 1 or k = (select nosuch from u)",
		"delete from t where a = 1 or k = (select k from nosuch)",
	} {
		is.True(t, d.run(src).got.err != "", src)
	}

	t.Run("should refuse a value of another type in a side as outside an OR", func(t *testing.T) {
		for src, want := range map[string]string{
			"select k from t where a = 1 or a = 'x'":               "s4ql: not supported: a string literal compared with the column t.a of type INT",
			"select k from t where 1 = 1 or s = 1":                 "s4ql: not supported: an integer literal compared with the column t.s of type TEXT",
			"select k from t where 1 = 1 or a = (select s from u)": "s4ql: not supported: subquery 1, of the column u.s of type TEXT, compared with the column t.a of type INT",
		} {
			d.run(src).is("not supported")
			is.Equal(t, want, d.i.query(src).message, src)
		}
	})
}

func TestEngine_orHaving(t *testing.T) {
	d := newDuo(t, 0, orSetUp...)
	for _, c := range []struct {
		having string
		args   []any
	}{
		{"count(*) > 1 or n = 3", nil},
		{"n = 3 or count(*) > 1", nil},
		{"sum(a) > 25 or min(a) is null", nil},
		{"sum(a) = null or n = 2", nil},
		{"n = 2 or n = 3", nil},
		{"n = 1 and (count(*) = 2 or max(a) = 1) or n = 0", nil},
		{"(n = 1 or n = 2) and (count(*) = 2 or max(a) = 1)", nil},
		{"((max(a) in (30, 20) or n in (0, 1)))", nil},
		{"count(*) = ? or min(s) = ?", []any{int64(1), "Y"}},
		{"1 = 2 or 2 = 3", nil},
		{"1 = 2 or 2 = 2", nil},
		{"1 = 2 or n = 2", nil},
		{"1 = 1 or count(*) = 7", nil},
		{"max(s) = 'y' or lower(max(s)) = 'y' or sum(r) > 5.0", nil},
	} {
		d.run("select n, count(*) from t group by n having "+c.having+" order by n", c.args...).ok()
		d.run("select n, count(*) from t where a = 10 or n = 0 group by n having "+c.having+" order by count(*), n limit 2", c.args...).ok()
		if !strings.Contains(c.having, "n ") {
			d.run("select count(*) from t having "+c.having, c.args...)
		}
	}

	t.Run("should take a condition that GROUP BY groups by as a side", func(t *testing.T) {
		for _, having := range []string{"a is null or count(*) > 4", "count(*) > 4 or a is null", "a is null and count(*) = 2 or count(*) = 4", "(a is null or count(*) = 1) and count(*) < 3"} {
			d.run("select count(*) from t group by a is null having " + having + " order by a is null").ok()
		}
		d.run("select count(*) from t group by a > 10, n in (1, 2) having a > 10 or n in (1, 2) and count(*) = 1 order by a > 10, n in (1, 2)").ok()
	})

	t.Run("should compute no more of an OR than decides it", func(t *testing.T) {
		for having, want := range map[string]string{
			"count(*) > 0 or 1 / (n - 1) = 1":                     "",
			"n >= 0 or 1 / (n - 1) = 1":                           "",
			"n >= 0 or 1 + 9223372036854775807 = 1":               "",
			"count(*) = 9 and 1 / (n - 1) = 1 or n = 1":           "",
			"max(a) = null and 1 / (n - 1) = 1 or n = 1":          "",
			"count(*) = 9 or 1 / (n - 1) = 1":                     evaluationError,
			"1 / (n - 1) = 1 or n >= 0":                           evaluationError,
			"sum(a) = null or 1 + 9223372036854775807 = count(*)": evaluationError,
		} {
			src := "select n from t group by n having " + having
			is.Equal(t, want, d.i.query(src).err, src)
		}
	})
}

func TestEngine_orJoin(t *testing.T) {
	d := joined(t)
	for _, on := range []string{
		"b.g = a.g and (b.k = 1 or a.k = 3)",
		"(b.k = 1 or a.k = 3) and b.g = a.g",
		"b.g = a.g and (a.k = 1 or a.k = 3)",
		"b.g = a.g and (b.x = 7 or b.x = 3 and a.k > 1)",
		"b.k = a.k and (b.x > a.k or a.v = '2')",
		"b.k = a.k and (b.g = a.g or b.x + a.k = 7)",
		"(b.g = a.g)",
		"((b.g = a.g) and (b.k = 1))",
		"b.g = a.g and (1 = 2 or 2 = 2)",
		"b.g = a.g and (1 = 2 or 2 = null)",
		"b.k = a.k and (b.x in (7, 5) or a.k = (select max(k) from b))",
	} {
		for _, where := range []string{"", " where a.k = 1 or b.k = 3", " where a.k = 1 or a.k = 3", " where b.x = 7 or b.x is null", " where a.k > 1 and (b.x = 3 or a.v = '1')"} {
			for _, order := range []string{" order by a.k, b.k", " order by b.k desc, a.k limit 2"} {
				q := "select a.k, b.k, x from a join b on " + on + where + order
				checkJoin(t, d, q, q)
				q = "select a.k, b.k, x from a left join b on " + on + where + order
				checkJoin(t, d, q, q)
			}
			q := "select count(*), sum(x) from a left join b on " + on + where
			checkJoin(t, d, q, q)
		}
	}

	t.Run("should decide by the OR of ON which rows match, and by the OR of WHERE which pairs stay, in either direction of either loop", func(t *testing.T) {
		d := leftJoined(t)
		for _, c := range []struct{ on, where string }{
			{"b.g = a.g and (b.x > 100 or a.x = 50)", ""},
			{"b.g = a.g and (a.x = 10 or a.x = 20)", ""},
			{"b.g = a.g and (b.x = 1 or a.x = null)", ""},
			{"b.g = a.g", "b.x > 100 or b.x is null"},
			{"b.g = a.g", "a.x = 10 or a.x = 20"},
			{"b.g = a.g and (b.x > 100 or b.v = 'z')", "b.k is null or a.v = 'p'"},
			// The conditions of the ON and of the OR fail for one row only, the left one of k 5.
			{"b.g = a.g and (a.x < 50 or 1 / (b.x - 5) = 9)", ""},
			{"b.g = a.g", "a.x < 50 or 1 / (b.x - 200) = 9"},
		} {
			for _, draw := range joinDraws {
				d.i.e.SetSeed(draw.seed)
				q := "select a.k, b.k from a left join b on " + c.on
				var where []string
				if c.where != "" {
					q += " where " + c.where
					where = append(where, c.where)
				}
				got := d.i.queryValues(q, nil)
				oracle := nested("a.k, b.k", "k"+draw.outer, "k"+draw.inner, c.on, where...)
				if strings.Contains(q, "1 / ") {
					// SQLite gives NULL for the division, so it gives the rows before the error, and those after.
					is.Equal(t, evaluationError, got.err, q)
					all := d.o.runAsWritten(t, oracle).rows
					is.True(t, len(got.before) <= len(all), q)
					is.EqualSlice(t, all[:len(got.before)], got.before, q)
					continue
				}
				is.Equal(t, "", got.err, q)
				is.EqualSlice(t, d.o.runAsWritten(t, oracle).rows, got.rows, q)
			}
		}
	})

	t.Run("should test an OR between values in WHERE of a left join also where a condition between values in ON matches no row", func(t *testing.T) {
		d := leftJoined(t)
		for _, on := range []string{"1 = 2", "(select max(k) from b) = 0", "(1 = 2 or null = 1)", "(1 = 2 or (select max(k) from b) = 0)"} {
			for _, where := range []string{"1 = 1 or 1 = 2", "(select max(k) from b) > 0 or 1 = 2", "exists (select * from b) or 1 = 2", "1 = 2 or null = (select max(k) from b)"} {
				d.run("select a.k, b.k from a left join b on b.g = a.g and " + on + " where " + where)
				d.run("select a.k, b.k from a join b on b.g = a.g and " + on + " where " + where)
			}
		}
		is.Equal(t, `1,null`, d.i.query("select a.k, b.k from a left join b on b.g = a.g and 1 = 2 where (exists (select * from b) or 1 = 2) order by a.k, b.k limit 1").rows[0])
	})

	t.Run("should test an OR with a subquery in ON of a left join after the conditions before it in the text alone", func(t *testing.T) {
		d := leftJoined(t)
		for _, on := range []string{
			"(1 = 2 or (select k from b) = 1) and 1 = 0",
			"(1 = 2 or 1 + 9223372036854775807 = 1) and 1 = 0",
			"(1 = 2 or 1 + 9223372036854775807 = 1) and (select max(k) from b) = 0",
		} {
			q := "select a.k, b.k from a left join b on b.g = a.g and " + on
			is.Equal(t, evaluationError, d.i.query(q).err, q)
		}
		for _, on := range []string{"1 = 0 and (1 = 2 or (select k from b) = 1)", "1 = 0 and (1 = 2 or 1 + 9223372036854775807 = 1)", "(select max(k) from b) = 0 and (1 = 2 or (select k from b) = 1)", "exists (select * from b where k = 99) and (1 = 2 or (select k from b) = 1)"} {
			q := "select a.k, b.k from a left join b on b.g = a.g and " + on
			is.Equal(t, "", d.i.query(q).err, q)
		}
	})

	t.Run("should compute a text of literals alone in an OR of a left join's ON where a pair reaches it, and in WHERE and an inner join before any row", func(t *testing.T) {
		d := newDuo(t, 1000,
			"create table a (k int primary key) strict, without rowid",
			"create table b (k int primary key, g int, p text) strict, without rowid",
			"create index bg on b (g)",
			"insert into a values (1)",
			"insert into b values (1, 5, 'x')",
		)
		y := strings.Repeat("y", 600)
		long := "'" + y + "' || '" + y + "'"
		for _, c := range []struct {
			q   string
			err bool
		}{
			{"select a.k, b.k from a left join b on b.g = 5 and (a.k = 1 or " + long + " = 'x')", false},
			{"select a.k, b.k from a left join b on b.g = 5 and (a.k = 1 or b.p in (" + long + ", 'a'))", false},
			{"select a.k, b.k from a left join b on b.g = 2 and (a.k = 2 or " + long + " = 'x')", false},
			{"select a.k, b.k from a left join b on b.g = 5 and (a.k = 2 or " + long + " = 'x')", true},
			{"select a.k, b.k from a left join b on b.g = 5 and (a.k = 1 or a.k = (select k from b where p = " + long + "))", true},
			{"select a.k, b.k from a left join b on b.g = 5 where a.k = 1 or " + long + " = 'x'", true},
			{"select a.k, b.k from a join b on b.g = 5 and (a.k = 1 or " + long + " = 'x')", true},
		} {
			got := d.run(c.q)
			is.Equal(t, c.err, got.got.err != "", strings.ReplaceAll(c.q, y, "y…"))
		}
		// SQLite runs a left join whose WHERE rejects the row of NULLs as an inner join, and then fails first.
		q := "select a.k, b.k from a left join b on b.g = 5 and (a.k = 1 or " + long + " = 'x') where b.k > 0"
		is.Equal(t, tooBig, d.o.run(t, q).err)
		is.EqualSlice(t, []string{"1,1"}, d.i.query(q).rows)
	})
}

// TestEngine_orChain has an OR in each clause of a join of three tables, on the columns of one, two, and three.
func TestEngine_orChain(t *testing.T) {
	t.Run("should test an OR at the first loop with all its columns, and in ON of a left join on each pair", func(t *testing.T) {
		d := joined(t)
		second := []string{"b.g = a.g", "b.g = a.g and (a.k = 1 or b.x = 3)", "b.g = a.g and (b.x = 7 or b.x = 3 and a.k > 1)"}
		third := []string{"c.k = b.k", "c.k = a.k and (a.k = 1 or a.v = '3')", "c.k = a.k and (b.x = 3 or a.k = 4)", "c.k = a.k and (a.k = 1 or b.x is null or c.g = 4)"}
		for _, first := range []string{"join", "left join"} {
			for _, last := range []string{"join", "left join"} {
				for _, on := range second {
					for _, then := range third {
						for _, where := range []string{"", " where a.k = 1 or a.k = 4", " where b.k is null or a.k = 1", " where a.k = 1 or b.x = 3 or c.k is null"} {
							q := fmt.Sprintf("select a.k, b.k, c.k from a %v b on %v %v a as c on %v%v order by a.k, b.k, c.k", first, on, last, then, where)
							checkJoin(t, d, q, q)
						}
					}
				}
			}
		}
	})

	t.Run("should test an OR between values in ON of a left join whatever is false in the ON of another", func(t *testing.T) {
		d := joined(t)
		for _, never := range []string{"1 = 0", "(1 = 0 or 1 = 2)", "(select max(k) from b) = 0"} {
			for _, or := range []string{"(1 = 2 or 2 = 2)", "(1 = 2 or null = 2)", "(1 = 2 or (select max(k) from b) = 3)"} {
				for _, last := range []string{"join", "left join"} {
					for _, on := range [][2]string{{never, or}, {or, never}} {
						q := fmt.Sprintf("select a.k, b.k, c.k from a left join b on b.k = a.k and %v %v a as c on c.k = a.k and %v order by a.k, b.k, c.k", on[0], last, on[1])
						checkJoin(t, d, q, q)
					}
				}
			}
		}
	})

	t.Run("should find no rows by an OR in any join, and advise a join for each side only where each side finds them", func(t *testing.T) {
		d := joined(t)
		const pin = "pin the first column of a key or index by equality with a column of an earlier table or a constant"
		for _, c := range []struct{ q, want string }{
			{"select a.k from a join b on b.k = a.k join a as c on c.k = a.k or c.k = b.g", "join without a lookup on a; an OR does not find rows; write one join for each side of the OR, and take a pair that two of them give once"},
			{"select a.k from a join b on b.k = a.k left join a as c on c.k = a.k or c.k = b.g", "left join without a lookup on a; an OR does not find rows of the right table; write one JOIN for each side of the OR, take a pair that two of them give once, and select the left rows that no pair has on their own"},
			{"select a.k from a join b on b.k = a.k join a as c on a.k = 1 or c.k = b.g", "join without a lookup on a; " + pin},
			{"select a.k from a join b on b.k = a.k join a as c on a.k = 1 or b.k = 2", "join without a lookup on a; " + pin},
			{"select a.k from a join b on b.x > 7 join a as c on c.k = a.k where b.k = c.k or c.v = '1'", "join without a lookup on b; pin the first column of a key or index by equality with a column of the outer table or a constant"},
			{"select a.k from a join b on b.x > 7 join a as c on c.k = a.k where b.k = a.k or b.g = a.g and c.v = '1'", "join without a lookup on b; an OR does not find rows; write one join for each side of the OR, and take a pair that two of them give once"},
		} {
			got := d.i.query(c.q)
			is.Equal(t, "not supported", got.err, c.q)
			is.True(t, strings.HasPrefix(got.message, "s4ql: not supported: "+c.want+" (at offset "), c.q+": "+got.message)
		}
		// Each side as a join of its own gives the rows of the refused join, once those of both are left out.
		const q = "select a.k, b.k, c.k from a join b on b.k = a.k join a as c on "
		rows := map[string]bool{}
		for _, side := range []string{"c.k = a.k", "c.k = b.g"} {
			got := d.i.query(q + side)
			is.Equal(t, "", got.err, side)
			for _, row := range got.rows {
				rows[row] = true
			}
		}
		is.EqualSlice(t, slices.Sorted(slices.Values(d.o.run(t, q+"c.k = a.k or c.k = b.g").rows)), slices.Sorted(maps.Keys(rows)))
	})
}

// TestEngine_orAdvice follows the advice of a join whose rows only an OR could find, and requires SQLite's
// rows of the refused statement then.
func TestEngine_orAdvice(t *testing.T) {
	d := joined(t)
	refused := func(q, want string) {
		t.Helper()
		got := d.i.query(q)
		is.Equal(t, "not supported", got.err, q)
		is.Equal(t, fmt.Sprintf("s4ql: not supported: %v (at offset %v)", want, strings.Index(q, "join b ")+len("join ")), got.message)
	}
	// each gives the rows of the joins of the sides, a pair that two of them give once.
	each := func(sides ...string) []string {
		t.Helper()
		pairs := map[string]bool{}
		for _, side := range sides {
			got := d.i.query("select a.k, b.k from a join b on " + side)
			is.Equal(t, "", got.err, side+": "+got.message)
			for _, row := range got.rows {
				pairs[row] = true
			}
		}
		return slices.Collect(maps.Keys(pairs))
	}
	rows := func(q string) []string { return slices.Sorted(slices.Values(d.o.run(t, q).rows)) }
	sorted := func(rows []string) []string { slices.Sort(rows); return rows }

	const inner = "join without a lookup on b; an OR does not find rows; write one join for each side of the OR, and take a pair that two of them give once"
	for _, q := range []string{"on b.k = a.k or b.g = a.g", "on 1 = 1 where b.k = a.k or b.g = a.g"} {
		q = "select a.k, b.k from a join b " + q
		refused(q, inner)
		is.EqualSlice(t, rows(q), sorted(each("b.k = a.k", "b.g = a.g")), q)
	}
	q := "select a.k, b.k from a join b on b.k = a.k or b.g is null"
	refused(q, inner)
	is.EqualSlice(t, rows(q), sorted(each("b.k = a.k", "b.g is null")), q)

	q = "select a.k, b.k from a join b on b.k = a.k and b.x > 3 or a.v = '3' and b.k = 2 or b.g = a.g"
	refused(q, inner)
	is.EqualSlice(t, rows(q), sorted(each("b.k = a.k and b.x > 3", "a.v = '3' and b.k = 2", "b.g = a.g")), q)

	q = "select a.k, b.k from a left join b on b.k = a.k or b.g = a.g"
	refused(q, "left join without a lookup on b; an OR does not find rows of the right table; write one JOIN for each side of the OR, take a pair that two of them give once, and select the left rows that no pair has on their own")
	pairs := each("b.k = a.k", "b.g = a.g")
	for _, k := range d.i.query("select k from a").rows {
		if !slices.ContainsFunc(pairs, func(pair string) bool { return strings.HasPrefix(pair, k+",") }) {
			pairs = append(pairs, k+",null")
		}
	}
	is.EqualSlice(t, rows(q), sorted(pairs), q)

	// A side that finds no rows needs a lookup beside the OR, or in the side.
	const pin = "join without a lookup on b; pin the first column of a key or index by equality with a column of the outer table or a constant"
	for _, on := range []string{"b.k = a.k or b.x = a.k", "b.k > a.k or b.k = 1", "a.k = 1 or a.k = 2"} {
		refused("select a.k, b.k from a join b on "+on, pin)
		q := "select a.k, b.k from a join b on (" + on + ") and b.g = a.g order by a.k, b.k"
		checkJoin(t, d, q, q)
	}
	refused("select a.k, b.k from a left join b on b.k > a.k where b.k = a.k or b.g = a.g", "left "+strings.Replace(strings.Replace(pin, "equality", "equality in ON", 1), "outer", "left", 1))
}

// TestEngine_orRewrites follows the advice of each refusal of NOT and of an OR in another place, and
// requires SQLite's rows of the refused statement of the rewrite.
func TestEngine_orRewrites(t *testing.T) {
	const opposite = "NOT operator; write the opposite operator: = and <>, < and >=, > and <=, IS NULL and IS NOT NULL, IN and NOT IN are opposites"
	for _, c := range []struct{ refused, want, rewrite string }{
		{"select k from t where not a = 10", opposite, "select k from t where a <> 10"},
		{"select k from t where n = 2 or not a < 20", opposite, "select k from t where n = 2 or a >= 20"},
		{"select k from t where not a is null", opposite, "select k from t where a is not null"},
		{"select k from t where not a in (10, null)", opposite, "select k from t where a not in (10, null)"},
		{"select n from t group by n having not count(*) > 1", opposite, "select n from t group by n having count(*) <= 1"},
		{"select k from t where not (a = 10 or s = 'y')", "NOT operator; write the opposite of each condition, with OR for AND and AND for OR", "select k from t where a <> 10 and s <> 'y'"},
		{"select k from t where not (a = 10 and s = 'x')", "NOT operator; write the opposite of each condition, with OR for AND and AND for OR", "select k from t where a <> 10 or s <> 'x'"},
		{"select k from t where not not (a = 10)", "NOT operator; leave out both NOTs", "select k from t where a = 10"},
		{"select k from t where not not a or n = 0", "NOT operator; compare the value with 0, as in v <> 0", "select k from t where a <> 0 or n = 0"},
		{"select k, not not n from t", "NOT operator; compare the value with 0, as in v <> 0", "select k, n <> 0 from t"},
		{"select sum(a = 10 or n = 2) from t", "OR as a value; in a statement of its own, count the rows with the condition in WHERE, which gives 0 where SUM gives NULL, and no group without a row", "select count(*) from t where a = 10 or n = 2"},
		{"select sum(not a = 10) from t", "NOT operator; in a statement of its own, count the rows with the condition in WHERE, which gives 0 where SUM gives NULL, and no group without a row", "select count(*) from t where a <> 10"},
		{"select n from t group by n having (not (n = 1 or n = 2)) = 1", "NOT operator; write it as a condition of its own, or its opposite where the comparison needs it false", "select n from t group by n having n <> 1 and n <> 2"},
		{"select n from t group by n having (not (n = 1 or n = 2)) = 0", "NOT operator; write it as a condition of its own, or its opposite where the comparison needs it false", "select n from t group by n having n = 1 or n = 2"},
		{"select n is null, count(*) from t group by n is null having not n is null", opposite + "; add the opposite of a key to GROUP BY", "select n is null, count(*) from t group by n is null, n is not null having n is not null"},
		{"select n is null, count(*) from t group by n is null having not n is null or count(*) > 1", opposite + "; add the opposite of a key to GROUP BY", "select n is null, count(*) from t group by n is null, n is not null having n is not null or count(*) > 1"},
		{"select n = 1, count(*) from t group by n = 1 having not (n = 1 or count(*) > 4)", "NOT operator; write the opposite of each condition, with OR for AND and AND for OR; add the opposite of a key to GROUP BY", "select n = 1, count(*) from t group by n = 1, n <> 1 having n <> 1 and count(*) <= 4"},
		{"select n from t group by n having (not count(*)) = 0", "NOT operator; compare the value with 0 in a condition of its own", "select n from t group by n having count(*) <> 0"},
		{"select k from t where not n", "NOT operator; compare the value with 0, as in v = 0", "select k from t where n = 0"},
		{"select k, not (a = 10 or n = 2) from t", "NOT operator; select each condition as a result column of its own", "select k, a = 10, n = 2 from t"},
		{"select k, not exists (select * from u) from t", "NOT operator; select EXISTS (...), which is 0 where NOT EXISTS is 1", "select k, exists (select * from u) from t"},
		{"select k from t where (a = 10 or n = 2) = 1", "OR as an operand; write it as a condition of its own, or its opposite where the comparison needs it false", "select k from t where a = 10 or n = 2"},
		{"select n from t group by n having not exists (select * from e)", "NOT EXISTS in HAVING; write the SELECT with its GROUP BY, without this condition, any window function, DISTINCT, ORDER BY, and LIMIT, as a subquery in FROM, with those in the SELECT around it, as in SELECT * FROM (SELECT ... GROUP BY ...) AS x WHERE NOT EXISTS (...)",
			"select * from (select n from t group by n) as x where not exists (select * from e)"},
		{"select k, a = 10 or n = 2 from t", "OR as a value; select each condition as a result column of its own", "select k, a = 10, n = 2 from t"},
	} {
		d := newDuo(t, 0, orSetUp...)
		got := d.i.query(c.refused)
		is.Equal(t, "not supported", got.err, c.refused)
		is.True(t, strings.HasPrefix(got.message, "s4ql: not supported: "+c.want+" (at offset "), c.refused+": "+got.message)
		want := d.o.run(t, c.refused)
		is.Equal(t, "", want.err, c.refused)
		rewritten := d.i.query(c.rewrite)
		is.Equal(t, "", rewritten.err, c.rewrite)
		rows := rewritten.rows
		if strings.HasPrefix(c.refused, "select k, ") {
			// The application computes the value of the refused column from those of the rewrite.
			rows = nil
			for _, row := range rewritten.rows {
				v := strings.Split(row, ",")
				if strings.Contains(c.refused, "not not") {
					rows = append(rows, row)
					continue
				}
				truth := "0"
				switch {
				case slices.Contains(v[1:], "1"):
					truth = "1"
				case slices.Contains(v[1:], "null"):
					truth = "null"
				}
				if strings.Contains(c.refused, ", not ") {
					truth = map[string]string{"0": "1", "1": "0", "null": "null"}[truth]
				}
				rows = append(rows, v[0]+","+truth)
			}
		}
		is.EqualSlice(t, slices.Sorted(slices.Values(want.rows)), slices.Sorted(slices.Values(rows)), c.refused)
	}

	const (
		each    = "; select the keys of the rows for each value first, then write one UPDATE for each value, with its keys in WHERE, in one transaction"
		literal = "; write the value that it gives, 0, 1, or NULL"
		upsert  = "insert into t (k, n) values (1, 7) on conflict (k) do "
	)
	for _, c := range []struct {
		refused, want string
		rewrite       []string
	}{
		{"update t set n = a = 10 or n = 2 where a is not null", "OR in SET" + each, []string{
			"select k from t where a is not null and (a = 10 or n = 2)", "select k from t where a is not null and a <> 10 and n <> 2",
			"update t set n = 1 where k in (KEYS)", "update t set n = 0 where k in (KEYS)",
		}},
		{"update t set n = not (a = 10 or n = 2) where a is not null", "NOT operator" + each, []string{
			"select k from t where a is not null and (a = 10 or n = 2)", "select k from t where a is not null and a <> 10 and n <> 2",
			"update t set n = 0 where k in (KEYS)", "update t set n = 1 where k in (KEYS)",
		}},
		{"update t set n = not n where n in (0, 1)", "NOT operator; write 1 - v for a value v of 0 or 1", []string{"update t set n = 1 - n where n in (0, 1)"}},
		{upsert + "update set a = 5 where a = 10 or n = 9", "OR in DO UPDATE; for each row, write an INSERT of its own with DO NOTHING and, if it inserts no row, an UPDATE of the row of that key with the condition and with the values for excluded, all in one transaction", []string{
			upsert + "nothing", "update t set a = 5 where k = 1 and (a = 10 or n = 9)",
		}},
		// Of several rows, some insert and some meet a row, so each needs statements of its own.
		{"insert into t (k, n) values (50, 7), (1, 8) on conflict (k) do update set a = excluded.n where a = 10 or n = 9", "OR in DO UPDATE; for each row, write an INSERT of its own with DO NOTHING and, if it inserts no row, an UPDATE of the row of that key with the condition and with the values for excluded, all in one transaction", []string{
			"insert into t (k, n) values (50, 7) on conflict (k) do nothing", "insert into t (k, n) values (1, 8) on conflict (k) do nothing", "update t set a = 8 where k = 1 and (a = 10 or n = 9)",
		}},
		{"create table v (k int primary key, v int default (1 = 2 or 3 = 3)) strict, without rowid", "OR in a DEFAULT" + literal, []string{
			"create table v (k int primary key, v int default 1) strict, without rowid", "insert into v (k) values (1)",
		}},
		{"create table v (k int primary key, v int default (not 1 = 2)) strict, without rowid", "NOT operator" + literal, []string{
			"create table v (k int primary key, v int default 1) strict, without rowid", "insert into v (k) values (1)",
		}},
	} {
		d := newDuo(t, 0, orSetUp...)
		got := d.i.exec(c.refused)
		is.Equal(t, "not supported", got.err, c.refused)
		is.True(t, strings.HasPrefix(got.message, "s4ql: not supported: "+c.want+" (at offset "), c.refused+": "+got.message)
		is.Equal(t, "", d.o.run(t, c.refused).err, c.refused)
		var keys []string
		for _, src := range c.rewrite {
			if strings.HasPrefix(src, "select") {
				keys = append(keys, strings.Join(d.i.query(src).rows, ", "))
				continue
			}
			if strings.Contains(src, "KEYS") {
				src, keys = strings.Replace(src, "KEYS", keys[0], 1), keys[1:]
			}
			is.Equal(t, "", d.i.exec(src).err, src)
		}
		table := "t"
		if strings.HasPrefix(c.refused, "create") {
			table = "v"
			is.Equal(t, "", d.o.run(t, c.rewrite[1]).err)
		}
		q := "select * from " + table + " order by k"
		is.EqualSlice(t, d.o.run(t, q).rows, d.i.query(q).rows, c.refused)
	}
}

// TestEngine_orRewritesOutside follows the advice whose rewrite leaves a part to the application, and
// requires SQLite's rows of the refused statement of what the application computes.
func TestEngine_orRewritesOutside(t *testing.T) {
	// either gives the value of an OR of two conditions by theirs, and negated that of NOT of one.
	either := func(a, b string) string {
		switch {
		case a == "1" || b == "1":
			return "1"
		case a == "null" || b == "null":
			return "null"
		}
		return "0"
	}
	negated := func(v string) string { return map[string]string{"0": "1", "1": "0", "null": "null"}[v] }
	const (
		aggregate = "; select each condition as a result column of its own, and group and aggregate the rows outside the statement"
		group     = "; group by each condition as a key of its own, and combine the groups"
		sort      = "; select each condition as a result column of its own, and sort by the whole value outside the statement, without LIMIT"
	)
	// rows of the rewrite, each cut into its values.
	rows := func(t *testing.T, i *instance, src string) [][]string {
		t.Helper()
		got := i.query(src)
		is.Equal(t, "", got.err, src)
		var cut [][]string
		for _, row := range got.rows {
			cut = append(cut, strings.Split(row, ","))
		}
		return cut
	}
	// counted gives how many of the values are not NULL.
	counted := func(values []string) string {
		return fmt.Sprint(len(slices.DeleteFunc(slices.Clone(values), func(v string) bool { return v == "null" })))
	}
	// combined adds the counts of the groups with one value.
	combined := func(rows [][]string, value func(row []string) string) []string {
		counts := map[string]int{}
		for _, row := range rows {
			n, err := strconv.Atoi(row[len(row)-1])
			is.NotError(t, err)
			counts[value(row)] += n
		}
		var got []string
		for _, n := range counts {
			got = append(got, fmt.Sprint(n))
		}
		return got
	}
	// sorted puts NULL first, and then 0 before 1, and gives the first two columns.
	sorted := func(rows [][]string, value func(row []string) string) []string {
		slices.SortStableFunc(rows, func(a, b []string) int {
			rank := map[string]int{"null": 0, "0": 1, "1": 2}
			return rank[value(a)] - rank[value(b)]
		})
		var got []string
		for _, row := range rows {
			got = append(got, row[0]+","+row[1])
		}
		return got
	}
	ofBoth := func(from int) func(row []string) string {
		return func(row []string) string { return either(row[from], row[from+1]) }
	}
	ofNot := func(from int) func(row []string) string {
		return func(row []string) string { return negated(either(row[from], row[from+1])) }
	}
	values := func(rows [][]string, value func(row []string) string) []string {
		var got []string
		for _, row := range rows {
			got = append(got, value(row))
		}
		return got
	}
	for _, c := range []struct {
		refused, want, rewrite string
		compute                func(rows [][]string) []string
		ordered                bool
	}{
		{"select count(a = 10 or n = 2) from t", "OR as a value" + aggregate, "select a = 10, n = 2 from t",
			func(rows [][]string) []string { return []string{counted(values(rows, ofBoth(0)))} }, false},
		{"select count(not (a = 10 or n = 2)) from t", "NOT operator" + aggregate, "select a = 10, n = 2 from t",
			func(rows [][]string) []string { return []string{counted(values(rows, ofNot(0)))} }, false},
		{"select count(*) from t group by a = 10 or n = 2", "OR as a value" + group, "select a = 10, n = 2, count(*) from t group by a = 10, n = 2",
			func(rows [][]string) []string { return combined(rows, ofBoth(0)) }, false},
		{"select count(*) from t group by not (a = 10 or n = 2)", "NOT operator" + group, "select a = 10, n = 2, count(*) from t group by a = 10, n = 2",
			func(rows [][]string) []string { return combined(rows, ofNot(0)) }, false},
		{"select a, count(*) from t group by a order by a = 10 or a = 30, a", "OR as a value" + sort, "select a, count(*), a = 10, a = 30 from t group by a order by a",
			func(rows [][]string) []string { return sorted(rows, ofBoth(2)) }, true},
		{"select a, count(*) from t group by a order by not (a = 10 or a = 30), a", "NOT operator" + sort, "select a, count(*), a = 10, a = 30 from t group by a order by a",
			func(rows [][]string) []string { return sorted(rows, ofNot(2)) }, true},
	} {
		d := newDuo(t, 0, orSetUp...)
		got := d.i.query(c.refused)
		is.True(t, strings.HasPrefix(got.message, "s4ql: not supported: "+c.want+" (at offset "), c.refused+": "+got.message)
		want := d.o.run(t, c.refused)
		is.Equal(t, "", want.err, c.refused)
		computed := c.compute(rows(t, d.i, c.rewrite))
		if !c.ordered {
			slices.Sort(want.rows)
			slices.Sort(computed)
		}
		is.EqualSlice(t, want.rows, computed, c.refused)
	}

	t.Run("should set the value of DO UPDATE that a select of the row gives", func(t *testing.T) {
		for _, c := range []struct {
			value, want string
			set         map[string]string
		}{
			{"a = 10 or n = 2", "OR in SET", map[string]string{"1": "1", "0": "0"}},
			{"not (a = 10 or n = 2)", "NOT operator", map[string]string{"1": "0", "0": "1"}},
		} {
			for _, k := range []string{"1", "3", "5"} {
				d := newDuo(t, 0, orSetUp...)
				insert := "insert into t (k, n) values (" + k + ", 7) on conflict (k) do update set n = "
				got := d.i.exec(insert + c.value)
				is.True(t, strings.HasPrefix(got.message, "s4ql: not supported: "+c.want+"; compute it from a SELECT of the row of that key, in the same transaction, and write the value, 0, 1, or NULL (at offset "), got.message)
				is.Equal(t, "", d.o.run(t, insert+c.value).err)
				row := rows(t, d.i, "select a = 10, n = 2 from t where k = "+k)[0]
				is.Equal(t, "", d.i.exec(insert+c.set[either(row[0], row[1])]).err)
				is.EqualSlice(t, d.o.run(t, "select * from t order by k").rows, d.i.query("select * from t order by k").rows, k)
			}
		}
	})
}

func TestEngine_orTransaction(t *testing.T) {
	t.Run("should see the transaction's own changes in every side, and in a subquery of one, and take back a write that fails", func(t *testing.T) {
		d := newDuo(t, 0, orSetUp...)
		is.NotError(t, d.i.c.Begin(t.Context()))
		is.Equal(t, "", d.o.run(t, "begin immediate").err)
		for _, src := range []string{
			"update t set a = 77 where k = 1 or s = 'z'",
			"insert into u values (4, 77, 'n')",
			"select k, a from t where a = 77 or n = 2 order by k",
			"select k from t where n = 9 or a = (select max(a) from u where a = 77 or a = 5) order by k",
			"delete from t where a = 77 and k = 1 or exists (select * from u where a = 78)",
			"update t set a = a + 1 where a = 77 or a = 30",
			"select k, a from t where a = 78 or a = 31 or a = 77 order by k",
			"update t set n = n + 1 where n = 0 or 6 / (k - 6) > 9",
			"update t set k = 3 where a = 20 or a is null",
			"update t set n = null where n = 7 or a is null and k = 6",
		} {
			d.run(src)
		}
		is.NotError(t, d.i.c.Commit(t.Context()))
		is.Equal(t, "", d.o.run(t, "commit").err)
		d.same()
	})

	t.Run("should run in a read-only transaction, and refuse a write there", func(t *testing.T) {
		d := newDuo(t, 0, orSetUp...)
		is.NotError(t, d.i.c.BeginReadOnly(t.Context()))
		d.run("select k from t where a = 10 or n = (select max(n) from t) order by k").ok()
		is.Equal(t, "8/8: attempt to write a readonly database", d.i.exec("delete from t where a = 10 or n = 2").err)
		is.NotError(t, d.i.c.Rollback(t.Context()))
	})
}

func TestEngine_orWrites(t *testing.T) {
	t.Run("should fail as SQLite does for a row that an OR finds, in SQLite's order of the rows, and change nothing", func(t *testing.T) {
		d := newDuo(t, 0, orSetUp...)
		before := d.same()
		for _, c := range []struct{ src, want string }{
			{"update t set n = null where a = 20 or n = 2", "19/1299: NOT NULL constraint failed: t.n"},
			{"update t set k = 3 where a = 20 or a is null", "19/1555: UNIQUE constraint failed: t.k"},
			{"update t set k = k + 1 where a = 10 or n = 2", "19/1555: UNIQUE constraint failed: t.k"},
			{"update t set k = 7, n = null where k = 6 or a = 20", "19/1299: NOT NULL constraint failed: t.n"},
			{"update t set a = 6 / (k - 4) where k = 1 or n = 2", evaluationError},
			// An update of the key finds its rows first, and one of another column tests and changes row by row.
			{"update t set k = k + 1 where a = 10 and n = 1 or 6 / (k - 4) > 9", evaluationError},
			{"update t set n = null where a = 10 and n = 1 or 6 / (k - 4) > 9", "19/1299: NOT NULL constraint failed: t.n"},
			{"update t set k = k + 100 where k = 1 or 6 / (k - 4) > 9", evaluationError},
			{"delete from t where k = 1 or 6 / (k - 4) > 9", evaluationError},
			{"delete from t where k = 1 or a = (select a from u)", evaluationError},
		} {
			got := d.i.exec(c.src)
			if c.want != evaluationError {
				is.Equal(t, got.String(), d.o.run(t, c.src).String(), c.src)
			}
			is.Equal(t, c.want, got.err, c.src)
			is.Equal(t, before, d.same(), c.src)
		}
	})

	d := newDuo(t, 0, orSetUp...)
	for _, c := range orConditions {
		found := d.i.queryValues("select k from t where "+c.where+" order by k", values(c.args)).rows
		for _, change := range []string{"update t set a = 77", "update t set a = a + 1, n = n + 1", "update t set k = k + 10, r = 9.5", "delete from t"} {
			src := change + " where " + c.where
			d.run(src, c.args...).ok()
			is.Equal(t, int64(len(found)), d.i.changes, src)
			d.same()
			d.run("delete from t").ok()
			for _, row := range orSetUp[2:8] {
				d.run(row).ok()
			}
			src += " returning k, a"
			got, want := d.i.queryValues(src, values(c.args)), d.o.run(t, src, oracleArgs(c.args)...)
			is.Equal(t, "", got.err, src+": "+got.message)
			slices.Sort(got.rows)
			slices.Sort(want.rows)
			is.EqualSlice(t, want.rows, got.rows, src)
			is.Equal(t, len(found), len(got.rows), src)
			d.same()
			d.run("delete from t").ok()
			for _, row := range orSetUp[2:8] {
				d.run(row).ok()
			}
		}
	}
}

func TestPair_checkFilter(t *testing.T) {
	t.Run("should take a statement of no profile whose OR passes a side that SQLite fails, because it tests a subquery last", func(t *testing.T) {
		p := newPair(t, newInstanceLimited(t, engine.Options{}, nil, 1000), nil)
		for _, src := range []string{"create table u (k int primary key) strict, without rowid", "create table t (k int primary key, s text) strict, without rowid", "insert into u values (1)", "insert into t values (1, 'a')", "insert into t values (2, 'b')"} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src}))
		}
		const where = " where (select count(*) from u) > 0 or s || ? = 'x'"
		// The model does not hold a real.
		for _, list := range []string{"k", "k, 1.5"} {
			c := stmttest.Call{Src: "select " + list + " from t" + where, Args: []any{strings.Repeat("y", 1000)}, Query: true}
			is.Equal(t, tooBig, p.o.run(t, c.Src, c.Args...).err)
			is.Equal(t, "", p.step(c))
			is.Equal(t, 2, len(p.last.rows))
		}
	})
}

// filtersOf gives the word before the kinds of the profile p, or "" for one other than [stmttest.Or],
// [stmttest.Like], [stmttest.InSubquery], and [stmttest.CorrelatedSubqueries], whose statements have an OR, a
// LIKE, IN of a subquery, or a correlated subquery.
func filtersOf(p *stmttest.Profile) string {
	switch p {
	case stmttest.Or, stmttest.Like:
		return p.Name
	case stmttest.InSubquery:
		return "in"
	case stmttest.CorrelatedSubqueries:
		return "correlated"
	}
	return ""
}

// formOf gives the prefix of the kinds of the write s, which has an OR, a LIKE, or IN of a subquery: that of the
// profile, and for the profile of IN what [stmttest.FormOf] says, since its statements have an OR too.
func (p *pair) formOf(s stmt.Statement) string {
	if p.sets {
		return stmttest.FormOf(s)
	}
	return p.filters + ": "
}

// checkFilter runs the call c of the statement s, which has an OR, a LIKE, or IN of a subquery, on both instances of the pair and compares
// each with SQLite: a select as [pair.checkJoinModel] does, and an update or a delete as
// [pair.checkFilterWrite] does. A statement of no profile that [stmttest.JoinModel] does not hold is compared
// with SQLite's rows alone.
func (p *pair) checkFilter(c stmttest.Call, s stmt.Statement) string {
	t := p.t
	t.Helper()
	if p.filters == "" {
		sel, isSelect := s.(*stmt.Select)
		if isSelect && sel.Table.Raw == "" {
			return p.checkValues(c, s)
		}
		if isSelect && c.Query {
			p.last = p.i.queryValues(c.Src, values(c.Args))
			if p.modelled(c, sel) {
				return p.checkJoinModel(c, sel)
			}
		}
		if failure := p.checkValues(c, s); failure != "" || !isSelect {
			return failure
		}
		return p.unmodelledBoth(c, stmttest.TotalJoinOrder(sel, p.o.joinTables(t, sel)))
	}
	if sel, ok := s.(*stmt.Select); ok {
		return p.checkJoinModel(c, sel)
	}
	return p.checkFilterWrite(c, s)
}

// orWriteOf the write s of the text src with the arguments args, on the database of o, whose outer
// access is forced.
func orWriteOf(t testing.TB, o *oracle, src string, args []any, s stmt.Statement, forced *stmttest.Access) (*stmttest.OrWrite, error) {
	t.Helper()
	return stmttest.PlanOrWrite(src, s, args, o.joinTable(t, stmttest.OrTable(s)), forced, o.joinRows(t))
}

// judgeOrWrite is [stmttest.OrWrite.Judge] of the answer got of the engine to the write w, and its event,
// or nil.
func judgeOrWrite(w *stmttest.OrWrite, got answer, event map[string]string) string {
	o := joinOutcome(got, nil)
	if failure := w.Judge(o.Err, o.Refused, event); failure != "" {
		switch {
		case o.Refused != "":
			return fmt.Sprintf("the write is refused with %q, and %v", o.Refused, failure)
		case o.Err != "":
			return fmt.Sprintf("the write fails with %q, and %v", o.Err, failure)
		}
		return fmt.Sprintf("the engine gives %v, and %v", got, failure)
	}
	return ""
}

// checkFilterWrite runs the update or the delete s of the call c, which has an OR or a LIKE, on both instances of the
// pair, and compares each with SQLite: a write fails where the select of its rows by
// [stmttest.JoinModel] does, and changes nothing then; else its answer, its count, and the tables are
// SQLite's. SQLite can fail where s4ql does not, because it tests a subquery last, or first where it
// serves an index: it then changes the rows of the model by their keys.
func (p *pair) checkFilterWrite(c stmttest.Call, s stmt.Statement) string {
	t, o := p.t, p.o
	t.Helper()
	fail := func(format string, args ...any) string {
		return fmt.Sprintf("%q with %#v: %v", c.Src, c.Args, fmt.Sprintf(format, args...))
	}
	args := oracleArgs(c.Args)
	// A write that SQLite does not prepare, as one of a table that a rollback took, has no rows.
	prepared := o.prepare(t, c.Src) == nil
	var answers []answer
	// refused is set where the rules refuse a subquery of IN, which comes before the error of a write in a
	// read-only transaction.
	refused := false
	other := p.other.changes
	for n, i := range []*instance{p.i, p.other} {
		var forced *stmttest.Access
		if n == 1 {
			i.e.SetPath(engine.Path{Full: true})
		}
		if i.e.ScansAll() {
			forced = &stmttest.Access{Full: true}
		}
		var w *stmttest.OrWrite
		if !p.readOnly && prepared {
			var err error
			w, err = orWriteOf(t, o, c.Src, args, s, forced)
			if n == 1 && err == nil && w.Err != "" && answers[0].err == "" {
				// A scan reads a row that fails and that the access of the rules leaves out. The tables of the
				// two must stay the same.
				i.e.SetPath(engine.Path{})
				if i.e.ScansAll() {
					return fail("both instances scan the table, and the model finds an error for one")
				}
				w, err = orWriteOf(t, o, c.Src, args, s, nil)
			}
			if err != nil {
				return fail("the model of joins does not hold the write: %v", err)
			}
		}
		if i.events != nil {
			i.events.keep(true)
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
				return fail("the write logs no event")
			}
		}
		if n == 0 {
			p.last = got
			p.y.add(c.Src, got)
		}
		answers = append(answers, got)
		if w == nil && prepared && got.err == "not supported" && (stmttest.HasSet(s) || lateral(t, o, s)) {
			var err error
			if w, err = orWriteOf(t, o, c.Src, args, s, forced); err != nil {
				return fail("the model of joins does not hold the write: %v", err)
			}
			refused = true
		}
		if w == nil {
			continue
		}
		if failure := judgeOrWrite(w, got, event); failure != "" {
			return fail("%v", failure)
		}
		if n == 0 && p.correlated {
			if failure := judgeLateralAdvice(c, got, func(kind string) { p.count("correlated: " + kind) }); failure != "" {
				return failure
			}
		}
		if n == 0 {
			w.Kinds(func(kind string) { p.count(p.formOf(s) + kind) })
		}
	}
	if refused && answers[0].err != answers[1].err {
		return fail("the engine gives %v by one access, and %v by another", answers[0], answers[1])
	}
	if answers[0].err != "" && (!p.readOnly || refused) && prepared {
		// SQLite's error sets the count of changes to 0, and one of evaluation leaves it.
		if answers[0].err != evaluationError && answers[0].err != "not supported" {
			p.prev = 0
		}
		if answers[1].err != evaluationError && answers[1].err != "not supported" {
			other = 0
		}
		o.setChanges(t, p.prev)
		if p.i.changes != p.prev || p.other.changes != other {
			return fail("the instances count %v and %v changes after the error, and SQLite %v and %v", p.i.changes, p.other.changes, p.prev, other)
		}
		p.y.compared()
		return ""
	}
	// The rows of the model, before SQLite changes them.
	var w *stmttest.OrWrite
	if !p.readOnly && prepared {
		var err error
		if w, err = orWriteOf(t, o, c.Src, args, s, nil); err != nil {
			return fail("the model of joins does not hold the write: %v", err)
		}
	}
	want := o.run(t, c.Src, args...)
	if want.err != "" && w != nil {
		if always := failsAlways(t, o, s, args, false); always != "" {
			return fail("the engine gives %v, without the error %v of a LIKE for every row", answers[0], always)
		}
		p.count(p.formOf(s) + "write that SQLite fails in its own order")
		want = o.run(t, w.Keyed, w.Args...)
	}
	if !c.Query {
		want.columns, want.rows = "", nil
	}
	for _, got := range answers {
		if got.String() != want.String() {
			return fail("the engine gives %v, and SQLite %v", got, want)
		}
		if failure := returnedAs(got, want); failure != "" {
			return fail("%v", failure)
		}
	}
	changes, _ := o.changes(t)
	p.prev = changes
	if changes != p.i.changes || changes != p.other.changes {
		return fail("the engine counts %v and %v changes, and SQLite %v", p.i.changes, p.other.changes, changes)
	}
	p.y.compared()
	return ""
}
