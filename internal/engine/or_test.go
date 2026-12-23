package engine_test

import (
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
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
		} {
			src := "select k from t where " + c.where
			got := i.query(src)
			is.Equal(t, "", got.err, src)
			e, _ := h.last(t)
			is.Equal(t, c.want, fmt.Sprint(len(got.rows), " rows, reads ", e[engine.AttrRowsRead], " of which ", e["statement.subqueries.rows_read"], ", access ", e["statement.subqueries.access"]), src)
		}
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
	q := "select a.k, b.k from a join b on b.k = a.k and b.x > 3 or a.v = '3' and b.k = 2 or b.g = a.g"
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

func TestEngine_orWrites(t *testing.T) {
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

// checkOr runs the call c of the statement s, which has an OR, on both instances of the pair and compares
// each with SQLite: a select as [pair.checkJoinModel] does, and an update or a delete as
// [pair.checkOrWrite] does. A statement of no profile that [stmttest.JoinModel] does not hold is compared
// with SQLite's rows alone.
func (p *pair) checkOr(c stmttest.Call, s stmt.Statement) string {
	t := p.t
	t.Helper()
	if !p.ors {
		if failure := p.checkValues(c, s); failure != "" {
			return failure
		}
		sel, ok := s.(*stmt.Select)
		if !ok {
			return ""
		}
		if !p.modelled(c, sel) {
			return p.unmodelled(c, p.last, stmttest.TotalJoinOrder(sel, p.o.joinTable(t, sel.Table), p.o.joinTable(t, sel.Join.Table)))
		}
		return p.checkJoinModel(c, sel)
	}
	if sel, ok := s.(*stmt.Select); ok {
		return p.checkJoinModel(c, sel)
	}
	return p.checkOrWrite(c, s)
}

// orWrite is an update or a delete with an OR: what [stmttest.JoinModel] says of the select of the keys
// of the rows with its condition.
type orWrite struct {
	model *stmttest.JoinModel
	// keyed is the text of the write that has the keys of its rows in place of its condition, and args its
	// arguments.
	keyed string
	args  []any
	// errs are the errors that the write can fail with, by the direction in which it reads its rows, or
	// "" twice.
	errs [2]string
	keys []string
}

// orWriteOf the write s of the text src with the arguments args, on the database of o, whose outer
// access is forced.
func orWriteOf(t testing.TB, o *oracle, src string, args []any, s stmt.Statement, forced *stmttest.Access) (*orWrite, error) {
	t.Helper()
	sel := &stmt.Select{}
	switch s := s.(type) {
	case *stmt.Update:
		sel.Table, sel.Where, sel.Subqueries = s.Table, s.Where, s.Subqueries
	case *stmt.Delete:
		sel.Table, sel.Where, sel.Subqueries = s.Table, s.Where, s.Subqueries
	}
	table := o.joinTable(t, sel.Table)
	key := table.Columns[slices.IndexFunc(table.Columns, func(c stmttest.TableColumn) bool { return c.PrimaryKey })].Name
	sel.Columns = []stmt.Name{{Raw: stmttest.Quote(key), Value: key}}
	m, err := stmttest.PlanJoin(sel, args, table, stmttest.JoinTable{}, forced, o.joinRows(t))
	if err != nil {
		return nil, err
	}
	w := &orWrite{model: m}
	for i := range w.errs {
		got, err := m.Outcome([2]bool{i == 1})
		if err != nil {
			return nil, err
		}
		w.errs[i], w.keys = got.Err, got.Rows
	}
	where := strings.Index(src, " where ")
	if where < 0 {
		return nil, errors.New("a write without its WHERE")
	}
	w.args = args[:strings.Count(src[:where], "?")]
	w.keyed = src[:where] + " where " + stmttest.Quote(key) + " in (" + strings.Join(w.keys, ", ") + ")"
	if len(w.keys) == 0 {
		w.keyed = src[:where] + " where 1 = 0"
	}
	if at := strings.Index(src, " returning "); at >= 0 {
		w.keyed += src[at:]
	}
	return w, nil
}

// judge the answer got of the engine to the write before SQLite runs it, and the event of the write,
// or nil. It gives what differs, or "".
func (w *orWrite) judge(got answer, event map[string]string) string {
	if o := joinOutcome(got, nil); w.errs[0] != "" || o.Err != "" || o.Refused != "" {
		if o.Refused != "" || !slices.Contains(w.errs[:], o.Err) {
			return fmt.Sprintf("the engine gives %v, and the rows of the condition, read forward and backward, the errors %q", got, w.errs)
		}
		return ""
	}
	if event != nil && !w.model.Unsure {
		access, index := w.model.OuterAccess()
		if event["statement.access"] != access || event["statement.index"] != index {
			return fmt.Sprintf("the write reads its rows by the access %v %q, and the model by %v %q", event["statement.access"], event["statement.index"], access, index)
		}
	}
	return ""
}

// orWriteKinds counts with count what the write s of the answer got reached.
func orWriteKinds(s stmt.Statement, w *orWrite, got answer, count func(string)) {
	kind := "update"
	returning := false
	switch s := s.(type) {
	case *stmt.Update:
		returning = s.Returning.Present()
	case *stmt.Delete:
		kind, returning = "delete", s.Returning.Present()
	}
	kind += " with or"
	switch {
	case w.errs[0] != "":
		count(kind + " that fails")
	case len(w.keys) == 0:
		count(kind + " that changes no row")
	default:
		count(kind)
		if returning {
			count(kind + " and RETURNING")
		}
	}
}

// checkOrWrite runs the update or the delete s of the call c, which has an OR, on both instances of the
// pair, and compares each with SQLite: a write fails where the select of its rows by
// [stmttest.JoinModel] does, and changes nothing then; else its answer, its count, and the tables are
// SQLite's. SQLite can fail where s4ql does not, because it tests a subquery last, or first where it
// serves an index: it then changes the rows of the model by their keys.
func (p *pair) checkOrWrite(c stmttest.Call, s stmt.Statement) string {
	t, o := p.t, p.o
	t.Helper()
	fail := func(format string, args ...any) string {
		return fmt.Sprintf("%q with %#v: %v", c.Src, c.Args, fmt.Sprintf(format, args...))
	}
	args := oracleArgs(c.Args)
	// A write that SQLite does not prepare, as one of a table that a rollback took, has no rows.
	prepared := o.prepare(t, c.Src) == nil
	var answers []answer
	for n, i := range []*instance{p.i, p.other} {
		var forced *stmttest.Access
		if n == 1 {
			i.e.SetPath(engine.Path{Full: true})
		}
		if i.e.ScansAll() {
			forced = &stmttest.Access{Full: true}
		}
		var w *orWrite
		if !p.readOnly && prepared {
			var err error
			w, err = orWriteOf(t, o, c.Src, args, s, forced)
			if n == 1 && err == nil && w.errs[0] != "" && answers[0].err == "" {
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
		if w == nil {
			continue
		}
		if failure := w.judge(got, event); failure != "" {
			return fail("%v", failure)
		}
		if n == 0 {
			orWriteKinds(s, w, got, func(kind string) { p.count("or: " + kind) })
		}
	}
	if answers[0].err != "" && !p.readOnly && prepared {
		o.setChanges(t, p.i.changes)
		p.prev = p.i.changes
		p.y.compared()
		return ""
	}
	// The rows of the model, before SQLite changes them.
	var w *orWrite
	if !p.readOnly && prepared {
		var err error
		if w, err = orWriteOf(t, o, c.Src, args, s, nil); err != nil {
			return fail("the model of joins does not hold the write: %v", err)
		}
	}
	want := o.run(t, c.Src, args...)
	if want.err != "" && w != nil {
		p.count("or: write that SQLite fails in its own order")
		want = o.run(t, w.keyed, w.args...)
	}
	if !c.Query {
		want.columns, want.rows = "", nil
	}
	for _, got := range answers {
		if got.String() != want.String() {
			return fail("the engine gives %v, and SQLite %v", got, want)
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
