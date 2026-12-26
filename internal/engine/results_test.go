package engine_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/sqlerr"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// selectListTrio is a [whereTrio] for the select list: SQLite, and two engines, which must give
// the same answers.
type selectListTrio struct {
	*whereTrio
}

// newSelectListTrio of the tables of the tests of the select list, with rows, under the length limit,
// or SQLite's default for 0: t of a column of each type, with an index on i, and NULL in each column
// outside the key, u for subqueries, and e, which is empty.
func newSelectListTrio(t *testing.T, limit int) selectListTrio {
	t.Helper()
	var all engine.Options
	all.ScanAll()
	w := &whereTrio{t: t, byKey: newInstanceLimited(t, engine.Options{}, nil, limit), all: newInstanceLimited(t, all, nil, limit), o: newOracle(t)}
	if limit > 0 {
		w.o.lengthLimit(t, limit)
	}
	for _, src := range []string{
		"create table t (k int primary key, i int, r real, s text, b blob) strict, without rowid",
		"create index ti on t (i)",
		"create table u (k int primary key, x text) strict, without rowid",
		"create table e (k int primary key, s text) strict, without rowid",
		"insert into t values (1, 10, 1.5, 'Bb', x'01ff')",
		"insert into t values (2, -3, -0.5, 'a', x'')",
		"insert into t values (3, null, null, null, null)",
		"insert into t values (4, 7, 2.0, 'Ä', x'00')",
		"insert into t values (5, 10, 1e300, '', x'7f')",
		"insert into u values (1, 'a')",
		"insert into u values (2, 'b')",
	} {
		w.exec(src)
	}
	return selectListTrio{w}
}

// same requires that src with args gives SQLite's answer on both engines: its error, or its columns,
// each with its name and declared type, and its rows, in their order, if ordered, and as a multiset
// otherwise. It gives SQLite's answer.
func (w selectListTrio) same(ordered bool, src string, args ...any) answer {
	w.t.Helper()
	want := w.o.run(w.t, src, oracleArgs(args)...)
	for _, i := range []*instance{w.byKey, w.all} {
		got := i.queryValues(src, values(args))
		is.Equal(w.t, want.String(), got.String(), fmt.Sprintf("%v with %#v", src, args))
		if ordered && want.err == "" {
			is.Equal(w.t, strings.Join(want.rows, " | "), strings.Join(got.rows, " | "), fmt.Sprintf("the order of %v with %#v", src, args))
		}
	}
	return want
}

// refused requires that src with args gives rows in SQLite, and "not supported" in both engines with
// the message of what, at the offset of the first at in src.
func (w selectListTrio) refused(what, at, src string, args ...any) {
	w.t.Helper()
	is.Equal(w.t, "", w.o.run(w.t, src, oracleArgs(args)...).err, src)
	for _, i := range []*instance{w.byKey, w.all} {
		got := i.queryValues(src, values(args))
		is.Equal(w.t, "not supported", got.err, src)
		is.Equal(w.t, fmt.Sprintf("s4ql: not supported: %v (at offset %v)", what, strings.Index(src, at)), got.message, src)
	}
}

// givenRows of src with args on the instance i: the rows that the engine gives, as text, before its
// error, and the error.
func givenRows(t *testing.T, i *instance, src string, args ...*s4qlpb.Value) ([]string, error) {
	t.Helper()
	rows, err := i.c.Query(t.Context(), src, args...)
	if err != nil {
		return nil, err
	}
	var given []string
	for row, err := range rows.All() {
		if err != nil {
			return given, err
		}
		var texts []string
		for _, v := range row {
			texts = append(texts, valueText(t, v))
		}
		given = append(given, strings.Join(texts, ","))
	}
	return given, nil
}

func TestEngine_selectList(t *testing.T) {
	t.Run("should give SQLite's columns and rows for every kind of result column, with NULL, *, duplicate names, and aliases", func(t *testing.T) {
		w := newSelectListTrio(t, 0)
		for _, src := range []string{
			"select i + 1, i - 1, i * 2, i / 2, -i, r * 2, r / 4, -r from t",
			"select s || 'x', lower(s), hex(s), hex(b), lower(s || s), hex(lower(s)), 'x' || s || 'y' from t",
			"select 1, 1.5, 'x', x'ff', x'', null, -1, -0.0, 9223372036854775807 from t",
			"select *, k, i + 1 as n, * from t",
			"select k as i, i as k, i, k from t",
			"select i + 1 as n, s as n, k as N from t",
			"select i as I, s as \"weird name\", (i + 1) * 2 from t",
			"select i  +  1 /* c */, k -- c\n from t",
			"select k, i + k, i * k, s || s from t where k > 2",
			"select k + 1 from e",
			"select * , * from e",
		} {
			w.same(false, src)
		}
	})

	t.Run("should take parameters in the select list, numbered before those of the WHERE, of every type", func(t *testing.T) {
		w := newSelectListTrio(t, 0)
		for _, args := range [][]any{{int64(5), "a", int64(2)}, {1.5, nil, int64(0)}, {[]byte{1}, "", int64(9)}, {nil, "x", nil}} {
			w.same(false, "select ?, s || ?, k from t where k > ?", args...)
		}
		w.same(false, "select i + ? as n, k from t where i > ?", int64(1), int64(0))
		w.same(false, "select lower(?) from t where k = 1", "ABC")
		w.same(true, "select k, ? as n from t order by n, k limit ?", "x", int64(3))
	})

	t.Run("should order by an alias as SQLite does: of a column, of an expression, ascending and descending, with NULL, with and without LIMIT, and over a column of its name", func(t *testing.T) {
		w := newSelectListTrio(t, 0)
		for _, src := range []string{
			"select k, i + 1 as n from t order by n, k",
			"select k, i + 1 as n from t order by n desc, k",
			"select k, i + 1 as n from t order by n desc, k desc",
			"select k, i + 1 as n from t order by n, k limit 2",
			"select k, i + 1 as n from t order by n desc, k limit 3",
			"select k, i + 1 as n from t order by k desc, n limit 1",
			"select k, s || 'x' as n from t order by n, k",
			"select k, lower(s) as n from t order by n desc, k",
			"select k, r * -1 as n from t order by n, k",
			"select k, hex(b) as n from t order by n, k",
			"select k as key, s from t order by key desc",
			"select k as key, s from t order by key desc limit 2",
			"select k as i, i as k from t order by i",
			"select k as i, i as k from t order by k, i",
			"select i * -1 as i, k from t order by i, k",
			"select k, i as n, i + 1 as n from t order by n, k",
			// The first of two equal aliases wins, and the second orders the other way.
			"select k, i as n, -i as n from t order by n, k",
			// Reals that share an integer part: 0.375, -0.125, and 0.5.
			"select k, r / 4 as n from t order by n, k",
			"select 1 as n, k from t order by n, k",
			"select k, i + 1 as N from t order by n, k",
			"select k, i + 1 as n from t where i > 0 order by n desc, k",
			"select k, i + 1 as n from t where k = (select k from u where x = 'b') order by n",
			"select k, i - k as n from t where i is not null order by n",
			"select k, i - k as n, * from t where i is not null order by n desc, k limit 2",
		} {
			w.same(true, src)
		}
		w.same(true, "select ? as n, k from t order by n desc, k", "z")
		// An ORDER BY of a literal or a parameter alone orders nothing.
		w.same(false, "select 1 as n, k from t order by n")
		w.same(false, "select ? as n, k from t order by n", "z")
		// Multiple expression keys in the spool, including a tie in the first key broken by the second.
		w.same(true, "select k, i + 1 as a, -i as b from t order by b, a, k")
		w.same(true, "select k, -k as a, -i as b from t order by b, a")
		w.same(true, "select k, i + 1 as a, -i as b from t order by b desc, a desc, k")
		// An alias before * wins over the column of * of its name.
		w.same(false, "select i * -1 as k, * from t order by k, i")
		w.same(true, "select i * -1 as k, * from t where k < 5 order by k, i")
		w.same(true, "select k * -1 as i, * from t order by i")
		// An unaliased column before an explicit alias of the same name wins over the alias.
		w.same(true, "select k, i, -i as i from t where k < 5 order by i")
		w.same(true, "select k, i, -i as i from t order by i, k")
		// The alias of a column alone orders by the column, which an index can deliver.
		w.same(true, "select i as n, k from t where i >= 7 order by n, k")
		w.same(true, "select i as n, k from t order by n desc, k desc")
		// A blob as a key beside an expression, sorted in the spool: blobs in another order than their
		// insertion, one a prefix of another, and the empty blob.
		w.exec("create table bs (k int primary key, i int, b blob) strict, without rowid")
		for _, src := range []string{
			"insert into bs values (1, 1, x'02')",
			"insert into bs values (2, 2, x'01ff')",
			"insert into bs values (3, 3, x'01')",
			"insert into bs values (4, 4, x'')",
			"insert into bs values (5, 5, x'0100')",
			"insert into bs values (6, 6, x'01')",
			"insert into bs values (7, 7, null)",
		} {
			w.exec(src)
		}
		w.same(true, "select k, i + 1 as n, b from bs order by b, n")
		w.same(true, "select k, -i as n, b from bs order by b desc, n")
		w.same(true, "select k, i + 1 as n, b from t order by b, n")
	})

	t.Run("should give SQLite's errors of the names, in its order: the select list, then the WHERE, then the ORDER BY", func(t *testing.T) {
		w := newSelectListTrio(t, 0)
		for _, src := range []string{
			"select nope + 1 from t",
			"select k, nope as n from t",
			"select nope, nope2 + 1 from t",
			"select lower(nope), nope2 from t",
			"select lower(nope) || nope2 from t",
			"select hex(nope) || s || nope2 from t",
			"select n, i + 1 as n from t",
			"select i + 1 as n, n + 1 from t",
			"select nope + 1 from t where nope2 = 1",
			"select k + 1 from t where nope = 1 order by nope2",
			"select k + 1 as n from t order by nope",
			"select k + 1 as n from t where n = 1 order by nope",
			"select k + 1 as n from t where k = (select nope from u) and n = 1",
			"select k + 1 from nope",
			"select k + 1 as n from t where k = (select k from nope)",
		} {
			w.same(false, src)
		}
	})

	t.Run("should take a name of the WHERE for the column of the table where the table has one, and refuse it where SQLite takes it for an alias, after SQLite's errors of the names", func(t *testing.T) {
		w := newSelectListTrio(t, 0)
		w.same(false, "select i + 1 as k from t where k = 2")
		w.same(false, "select i + 1 as k from t where k = (select k from u where x = 'b')")
		// A column of * of the name of a later alias would win over it, which only the table tells.
		w.refused("alias in WHERE", "n >", "select i + 1 as n, k from t where n > 5")
		w.refused("alias in WHERE", "key +", "select k as key from t where key + 1 > 2")
		w.refused("alias in WHERE", "n is", `select i * 2 as "N" from t where n is not null`)
		w.refused("alias in WHERE", "n > 5", "select i + 1 as n from t where k > 0 and n > 5 order by k")
		w.refused("alias in WHERE", "n = 3", "select i + 1 as n from t where 3 = k and n = 3")
		w.refused("alias in WHERE", "n + 1", "select i + 1 as n, i + 2 as m from t where n + 1 < m")
		const inside = "alias of the select list in a subquery; write the column or the expression that it names in its place"
		w.refused(inside, "n)", "select s || 'x' as n from t where s = (select x from u where x = n)")
		w.refused(inside, "n from u", "select s || 'x' as n from t where s = (select n from u)")
		w.refused("alias in WHERE", "n > 1", "select i + 1 as n from t where n > 1 and k = (select k from u where x = s)")
		w.refused("alias in WHERE", "n > 1", "select i + 1 as n from t where k = (select k from u where x = s) and n > 1")

		// SQLite refuses the alias of an aggregate there. A subquery that also orders by the alias is
		// refused for its ORDER BY, which the rules of the generated checks take too.
		src := "select max(i) as n from t where i = (select k from u where x = n order by n limit 1)"
		got := w.byKey.query(src).message
		is.Equal(t, fmt.Sprintf("s4ql: not supported: column outside a subquery in its ORDER BY; leave it out, as it orders nothing (at offset %v)", strings.Index(src, "n limit")), got)
		s, err := stmt.Check(src)
		is.NotError(t, err)
		rules := prepareRefusals(t, w.o, s, nil, true, "misuse of aggregate: max()")
		is.True(t, slices.Contains(rules, got), fmt.Sprintf("%q is not one of %q", got, rules))
	})

	t.Run("should refuse an expression of a type that its place does not take, after the errors of the names and the lengths, the select list before the WHERE", func(t *testing.T) {
		w := newSelectListTrio(t, 0)
		for _, c := range []struct{ src, want string }{
			{"select s + 1 from t", "s4ql: not supported: column of type TEXT in arithmetic (at offset 7)"},
			{"select i || 'x' from t", "s4ql: not supported: column of type INT in a concatenation (at offset 7)"},
			{"select k, lower(b) from t where k = 'x'", "s4ql: not supported: column of type BLOB in a call of lower (at offset 16)"},
		} {
			for _, i := range []*instance{w.byKey, w.all} {
				got := i.query(c.src)
				is.Equal(t, "not supported", got.err, c.src)
				is.Equal(t, c.want, got.message, c.src)
			}
		}
		// The argument of a parameter is checked when the statement runs.
		got := w.byKey.queryValues("select ? + 1 from t", values([]any{"x"}))
		is.Equal(t, "not supported", got.err)
		w.same(false, "select nope, s + 1 from t")
	})

	t.Run("should compute a result column when its row is given, so that LIMIT 0 computes nothing and the error of a later row comes after the rows before it", func(t *testing.T) {
		w := newSelectListTrio(t, 0)
		for _, i := range []*instance{w.byKey, w.all} {
			given, err := givenRows(t, i, "select k, 12 / (k - 3) from t order by k")
			is.EqualSlice(t, []string{"1,-6", "2,-12"}, given)
			is.True(t, errors.Is(err, expr.ErrEvaluation), fmt.Sprint(err))
			given, err = givenRows(t, i, "select k, 12 / (k - 3) from t order by k limit 2")
			is.NotError(t, err)
			is.EqualSlice(t, []string{"1,-6", "2,-12"}, given)
			for _, src := range []string{"select 12 / (k - 3) from t order by k limit 0", "select k / (k - k) from t where k > 9", "select k / (k - k) from e"} {
				given, err = givenRows(t, i, src)
				is.NotError(t, err, src)
				is.Equal(t, 0, len(given), src)
			}
		}
	})

	t.Run("should compute an expression that ORDER BY sorts by through its alias for every row before the first, and its error comes before any row", func(t *testing.T) {
		w := newSelectListTrio(t, 0)
		for _, i := range []*instance{w.byKey, w.all} {
			given, err := givenRows(t, i, "select k, 12 / (k - 3) as n from t order by n")
			is.Equal(t, 0, len(given))
			is.True(t, errors.Is(err, expr.ErrEvaluation), fmt.Sprint(err))
			given, err = givenRows(t, i, "select k, 12 / (k - 3) as n from t order by n, k limit 0")
			is.NotError(t, err)
			is.Equal(t, 0, len(given))
		}
		// Only for the rows that pass the WHERE: the row of k = 3 would divide by zero.
		for _, src := range []string{
			"select k, 12 / (k - 3) as n from t where k <> 3 order by n",
			"select k, 12 / (k - 3) as n from t where k > 3 order by n, k limit 1",
		} {
			is.Equal(t, "", w.same(true, src).err, src)
		}
	})

	t.Run("should refuse a LIMIT under an ORDER BY of an expression that can tie, and take one with the primary key or an alias of it", func(t *testing.T) {
		w := newSelectListTrio(t, 0)
		for _, src := range []string{
			"select i + 1 as n from t order by n limit 1",
			"select k + 1 as n from t order by n limit 1",
			"select 1 as n, k from t order by n limit 1",
		} {
			for _, i := range []*instance{w.byKey, w.all} {
				got := i.query(src)
				is.Equal(t, "not supported", got.err, src)
				is.True(t, strings.Contains(got.message, "LIMIT under an ORDER BY that can tie"), got.message)
			}
		}
		for _, i := range []*instance{w.byKey, w.all} {
			got := i.queryValues("select ? as n, k from t order by n limit 1", values([]any{"z"}))
			is.Equal(t, "not supported", got.err)
			is.True(t, strings.Contains(got.message, "LIMIT under an ORDER BY that can tie"), got.message)
		}
		w.same(true, "select i + 1 as n, k from t order by n, k limit 2")
		w.same(true, "select k as key, i + 1 from t order by key limit 2")
	})

	t.Run("should give SQLite's string or blob too big for a name, a literal, or an argument of the select list longer than the limit, and for a text that a row makes too long", func(t *testing.T) {
		w := newSelectListTrio(t, 1000)
		long := strings.Repeat("a", 1001)
		sum := "k" + strings.Repeat(" + 1", 250)
		for _, c := range []struct {
			src  string
			args []any
		}{
			{src: "select k as " + long[:1000] + " from t"},
			{src: "select k as " + long + " from t"},
			{src: "select k as " + long + " from e"},
			{src: "select " + sum + " from t"},
			{src: "select " + sum + " as n from t"},
			{src: "select " + sum + " from e where nope = 1"},
			{src: "select s || '" + long + "' as n from e"},
			{src: "select ? as n from e", args: []any{long}},
			{src: "select s || ? as n from e", args: []any{long}},
			{src: "select s || ? as n from t order by k", args: []any{long[:999]}},
			{src: "select k, s || ? as n from t order by k limit 1", args: []any{long[:999]}},
			{src: "select k, s || ? as n from t order by n", args: []any{long[:999]}},
			{src: "select k, s || ? as n from t order by n, k limit 0", args: []any{long[:999]}},
			{src: "select k, s || ? as n from t where k >= 2 order by k", args: []any{long[:999]}},
			{src: "select k, s || ? as n from t where k >= 2 order by k limit 2", args: []any{long[:999]}},
		} {
			w.same(strings.Contains(c.src, "order by"), c.src, c.args...)
		}
		// A later row that overflows the length limit gives the rows before it first.
		for _, i := range []*instance{w.byKey, w.all} {
			given, err := givenRows(t, i, "select k, s || ? as n from t where k >= 2 order by k", values([]any{long[:999]})...)
			is.Equal(t, 2, len(given))
			is.Equal(t, `2,"a`+long[:999]+`"`, given[0])
			is.Equal(t, "3,null", given[1])
			se, ok := errors.AsType[*sqlerr.Error](err)
			is.True(t, ok, fmt.Sprint(err))
			is.Equal(t, sqlerr.CodeTooBig, se.Code)
		}
		// Deep select-list expressions check literal and argument lengths without excess allocations.
		deepSum := "1" + strings.Repeat(" + 1", 998)
		deepConcat := "'a'" + strings.Repeat(" || 'a'", 997)
		w.same(false, "select "+deepSum+" as n")
		w.same(false, "select "+deepSum[:len(deepSum)-1]+"? as n", long)
		w.same(false, "select "+deepConcat+" || '"+long+"' as n")
		w.same(false, "select "+deepConcat+" || ? as n", long)
		// A literal longer than the limit is too big also where no row is read, which SQLite gives for
		// a literal alone only when a row computes it, as for a literal of a WHERE.
		for _, src := range []string{
			"select '" + long + "' as n from e",
			"select k, '" + long + "' as n from t where k > 9",
			"select hex(x'" + strings.Repeat("00", 1001) + "') as n from e",
		} {
			is.Equal(t, "", w.o.run(t, src).err, src)
			for _, i := range []*instance{w.byKey, w.all} {
				is.Equal(t, "18/18: string or blob too big", i.query(src).err, src)
			}
		}
	})

	t.Run("should give SQLite's too many columns in result set above 2,000 columns, also of *, after the table and before the tables of subqueries and any name", func(t *testing.T) {
		w := newSelectListTrio(t, 0)
		for _, src := range []string{
			"select " + strings.Repeat("k + 1, ", 1999) + "k from t",
			"select " + strings.Repeat("k + 1, ", 2000) + "k from t",
			"select " + strings.Repeat("k, ", 2000) + "k from t",
			"select " + strings.Repeat("*, ", 400) + "k from t",
			"select " + strings.Repeat("*, ", 399) + "k as n, k, k, k, k from t",
			"select " + strings.Repeat("*, ", 400) + "nope from t where k = (select k from nope)",
			"select " + strings.Repeat("*, ", 400) + "k from nope",
		} {
			w.same(false, src)
		}
	})

	t.Run("should give one row for a select without FROM, with SQLite's names, no declared types, and its values of every type", func(t *testing.T) {
		w := newSelectListTrio(t, 0)
		for _, src := range []string{
			"select 1",
			"select 'test' as value",
			"select 1, 1.5, 'x', x'ff', x'', null, -1, -0.0, 9223372036854775807, -9223372036854775808",
			"select 1 + 2 * 3, (1 + 2) * 3, 7 / 2, 7.0 / 2, -(1 - 3), 1e300 * 10 / 1e300",
			"select 'a' || 'b', lower('ÄB'), hex('é'), hex(x'00ff'), lower('x' || 'Y') as l",
			"select 1 as a, 2 as a, 3 as \"A b\", 4 as k",
			"select 1  +  1 /* c */ , 2 -- c\n",
			"select 4 /* e */ ",
			"select 4 ;",
			"select 4 /* e */ ; -- f",
			"select 1, 'x' -- tail\n;\n",
			"select 1 /* a */ ;",
			"SELECT (1 + 1), 2 AS v;",
		} {
			w.same(false, src)
		}
		for _, args := range [][]any{{int64(5), "a", nil}, {1.5, "", []byte{1}}, {int64(-1), "ÄB", int64(0)}, {nil, "x", 2.5}} {
			w.same(false, "select ? + 1 as n, lower(?), null, ?", args...)
			w.same(false, "select ?, ?, ?", args...)
		}
		w.same(false, "select ? || 'x' as s, hex(?)", "a", []byte{0, 1})
	})

	t.Run("should give SQLite's errors of a select without FROM: too many columns, then no tables specified for *, then no such column for the first name", func(t *testing.T) {
		w := newSelectListTrio(t, 0)
		for _, src := range []string{
			"select *",
			"select * ;",
			"select 1, *",
			"select *, *",
			"select nope, *",
			"select nope + 1, *, 1 as n",
			"select nope",
			"select k",
			"select k, nope",
			"select nope, k",
			"select 1, k, nope",
			"select k + 1",
			"select 1 + 2 * k",
			"select lower(s)",
			"select hex(nope) || s",
			`select "nope"`,
			`select "k" + 1 as n`,
			"select 1 as a, a",
			"select a, 1 as a",
			"select " + strings.Repeat("1, ", 1999) + "1",
			"select " + strings.Repeat("1, ", 2000) + "1",
			"select " + strings.Repeat("nope, ", 2000) + "nope",
			"select " + strings.Repeat("1, ", 2000) + "*",
			"select " + strings.Repeat("1, ", 2001) + "*",
			"select *, " + strings.Repeat("nope, ", 2000) + "nope",
		} {
			w.same(false, src)
		}
	})

	t.Run("should give SQLite's error for a select without FROM with * and multiple EXISTS subqueries", func(t *testing.T) {
		w := newSelectListTrio(t, 0)
		many := strings.Repeat("1, ", 2000) + "1"
		for _, src := range []string{
			"select *, exists (select * from u), exists (select * from nope)",
			"select exists (select * from u), *, exists (select * from nope)",
			"select exists (select * from u), exists (select * from nope), *",
			"select *, exists (select * from nope), exists (select * from u)",
			"select exists (select * from nope), *, exists (select * from u)",
			"select exists (select * from nope), exists (select * from u), *",
			"select *, exists (select * from nope), exists (select * from nope2)",
			"select exists (select * from nope), *, exists (select * from nope2)",
			"select exists (select * from nope), exists (select * from nope2), *",
			"select 1, *, exists (select * from nope)",
			"select 1, exists (select * from u), *, exists (select * from nope)",
			"select *, exists (select " + many + " from u), exists (select * from nope)",
			"select exists (select " + many + " from u), *, exists (select * from nope)",
			"select exists (select " + many + " from u), exists (select * from nope), *",
			"select *, exists (select " + many + " from nope)",
			"select exists (select * from u), exists (select * from nope)",
			"select exists (select " + many + " from u), exists (select * from nope)",
		} {
			w.same(false, src)
		}
	})

	t.Run("should give SQLite's too many terms in ORDER BY clause above 2,000 terms, after resolving names", func(t *testing.T) {
		w := newSelectListTrio(t, 0)
		aliases := make([]string, 2000)
		names := make([]string, 2000)
		for i := range 2000 {
			names[i] = fmt.Sprintf("a%d", i)
			aliases[i] = fmt.Sprintf("1 as %s", names[i])
		}
		selectAliases := strings.Join(aliases, ", ")
		order2000 := strings.Join(names, ", ")
		for _, src := range []string{
			"select " + selectAliases + " from t order by " + order2000,
			"select " + selectAliases + " from t order by k, " + order2000,
			"select " + selectAliases + " from t order by " + order2000 + ", nope",
			"select " + selectAliases + " from t order by k, " + strings.Join(names[:1999], ", ") + ", nope",
		} {
			w.same(false, src)
		}
		// orderColumns (subquery with 2,000 inner columns plus 1 outer correlated column = 2,001 distinct ORDER BY terms).
		w.exec("create table wide (" + manyColumns(2000) + ") strict, without rowid")
		wideCols := make([]string, 2000)
		for i := range 2000 {
			wideCols[i] = fmt.Sprintf("c%d", i)
		}
		wideOrder := strings.Join(wideCols, ", ")
		for _, src := range []string{
			"select k from t where k = (select c0 from wide order by " + wideOrder + " limit 1)",
			"select k from t where k = (select c0 from wide order by k, " + wideOrder + " limit 1)",
			"select k from t where k = (select c0 from wide order by " + wideOrder + ", nope limit 1)",
			"select exists (select * from wide order by " + wideOrder + ")",
			"select exists (select * from wide order by k, " + wideOrder + ")",
			"select exists (select * from wide order by " + wideOrder + ", nope)",
		} {
			w.same(false, src)
		}
	})

	t.Run("should refuse WHERE, ORDER BY, and LIMIT of a select without FROM, and every result column that a select with FROM refuses", func(t *testing.T) {
		w := newSelectListTrio(t, 0)
		w.refused("WHERE without FROM", "where", "select 1 where 1")
		w.refused("WHERE without FROM", "where", "select ? + 1 as n where ? > 0", int64(1), int64(2))
		// The pass refuses the WHERE before the engine looks for a name, where SQLite gives `no such
		// column`, which is no syntax error.
		for _, i := range []*instance{w.byKey, w.all} {
			is.Equal(t, "s4ql: not supported: WHERE without FROM (at offset 9)", i.query("select k where 0").message)
		}
		w.refused("ORDER BY without FROM", "order", "select 1 as n order by n")
		w.refused("LIMIT without FROM", "limit", "select 1 limit 1")
		w.refused("aggregate without FROM", ";", "select count(*);")
		w.refused("function that s4ql does not have; compute the value in the application and pass it as a ?", "quote", "select 1, quote(-1) where 1")
		w.refused("alias without AS", "n", "select 1 n")
		w.same(true, "select distinct 1, 1")
		w.refused("value of a condition in parentheses; write CASE WHEN it is true THEN 1 WHEN its opposite is true THEN 0 END in their place", "(1 = 1)", "select (1 = 1) + 1")
		w.refused("comparison as an operand", "1 = 1 =", "select 1 = 1 = 1")
		w.refused("NOT operator; write the opposite operator: = and <>, < and >=, > and <=, IS NULL and IS NOT NULL, IN and NOT IN are opposites", "not", "select not null is null")
		w.refused("parentheses; leave them out, which gives the same value", "(1)", "select (1)")
		w.refused("SELECT without FROM", ")", "select exists (select 1)")
		w.refused("GROUP BY clause", "group", "select 1 group by 1")
		// The refusal names the first refused clause in the text.
		w.refused("GROUP BY clause", "group", "select 1 group by 1 order by 1")
		w.refused("WINDOW clause", "window", "select 1 window w as () order by 1 limit 1")
		w.refused("ORDER BY without FROM", "order", "select 1 order by 1 limit 1")
		w.refused("SELECT without FROM", ")", "select * from t where k = (select k)")
		w.refused("result column other than a column or *; write the value in place of the subquery", "1)", "select * from t where k = (select 1)")
		w.refused("TRUE or FALSE", "true", "select true")
		w.refused("string in arithmetic", "'a'", "select 'a' + 1")
		// SQLite's syntax error comes before any refusal.
		w.same(false, "select 1 where")
		w.same(false, "select 1 from")
	})

	t.Run("should refuse an argument of a type that its place in a select without FROM does not take, when the statement runs", func(t *testing.T) {
		w := newSelectListTrio(t, 0)
		for _, c := range []struct {
			src  string
			args []any
			want string
		}{
			{"select ? + 1", []any{"x"}, "s4ql: not supported: argument 1 in arithmetic, which is text (at offset 7)"},
			{"select 1, lower(?)", []any{int64(1)}, "s4ql: not supported: argument 1 in a call of lower, which is an integer (at offset 16)"},
			{"select ?, ? || 'a'", []any{int64(1), []byte{1}}, "s4ql: not supported: argument 2 in a concatenation, which is a blob (at offset 10)"},
		} {
			is.Equal(t, "", w.o.run(t, c.src, oracleArgs(c.args)...).err, c.src)
			for _, i := range []*instance{w.byKey, w.all} {
				got := i.queryValues(c.src, values(c.args))
				is.Equal(t, "not supported", got.err, c.src)
				is.Equal(t, c.want, got.message, c.src)
			}
		}
	})

	t.Run("should compute an expression of a select without FROM when its row is given, so that its evaluation error comes from the first Next", func(t *testing.T) {
		w := newSelectListTrio(t, 0)
		for _, c := range []struct {
			src  string
			args []any
		}{
			{src: "select 1 / (1 - 1)"},
			{src: "select 1, 9223372036854775807 + 1 as n"},
			{src: "select ? / ?", args: []any{int64(1), int64(0)}},
			{src: "select 'x', -(-9223372036854775807 - 1)"},
			{src: "select 1e308 * 10"},
		} {
			for _, i := range []*instance{w.byKey, w.all} {
				rows, err := i.c.Query(t.Context(), c.src, values(c.args)...)
				is.NotError(t, err, c.src)
				n := 0
				for _, err := range rows.All() {
					is.True(t, errors.Is(err, expr.ErrEvaluation), fmt.Sprint(c.src, err))
					n++
				}
				is.Equal(t, 1, n, c.src)
			}
		}
	})

	t.Run("should give the error of a context that has ended for a select without FROM, from Query before it and from the rows after it", func(t *testing.T) {
		w := newSelectListTrio(t, 0)
		for _, src := range []string{"select 1", "select ? + 1 as n, 'x'"} {
			args := values([]any{int64(1)})[:strings.Count(src, "?")]
			for _, i := range []*instance{w.byKey, w.all} {
				ended, cancel := context.WithCancel(t.Context())
				cancel()
				_, err := i.c.Query(ended, src, args...)
				is.True(t, errors.Is(err, context.Canceled), fmt.Sprint(src, err))

				ctx, cancel := context.WithCancel(t.Context())
				rows, err := i.c.Query(ctx, src, args...)
				is.NotError(t, err, src)
				cancel()
				n := 0
				for row, err := range rows.All() {
					is.Equal(t, 0, len(row), src)
					is.True(t, errors.Is(err, context.Canceled), fmt.Sprint(src, err))
					n++
				}
				is.Equal(t, 1, n, src)
			}
		}
	})

	t.Run("should give SQLite's string or blob too big for a name, a literal, or an argument of a select without FROM longer than the limit", func(t *testing.T) {
		w := newSelectListTrio(t, 1000)
		long := strings.Repeat("a", 1001)
		sum := "1" + strings.Repeat(" + 1", 250)
		for _, c := range []struct {
			src  string
			args []any
		}{
			{src: "select 1 as " + long[:1000]},
			{src: "select 1 as " + long},
			{src: "select " + sum},
			{src: "select " + sum + " as n"},
			{src: "select '" + long[:1000] + "'"},
			{src: "select '" + long + "' as n"},
			{src: "select 'b' || '" + long + "' as n"},
			{src: "select ? as n", args: []any{long}},
			{src: "select ? as n", args: []any{long[:1000]}},
			{src: "select ? || 'x' as n", args: []any{long[:999]}},
			{src: "select ? || 'xy' as n", args: []any{long[:999]}},
			{src: "select hex(?) as n", args: []any{long[:500]}},
			{src: "select hex(?) as n", args: []any{long[:501]}},
			{src: "select 1 as n, nope as " + long},
			// The lengths come before the types: a text argument too long for arithmetic gives
			// SQLite's error, not the refusal of text in arithmetic.
			{src: "select ? + 1", args: []any{long}},
			{src: "select 1, ? + 1 as n", args: []any{long}},
		} {
			w.same(false, c.src, c.args...)
		}
	})

	t.Run("should give SQLite's 1, 0, or NULL for each comparison and test for NULL of the select list, on every type, with NULL on either side", func(t *testing.T) {
		w := newSelectListTrio(t, 0)
		for _, src := range []string{
			"select k, i = 10, i == 10, i != 10, i <> 10, i < 7, i <= 7, i > 7, i >= 7, i is null, i is not null from t",
			"select k, r = 1.5, r == 2.0, r != 1.5, r <> -0.5, r < 1.5, r <= 1.5, r > 1.5, r >= 1.5, r is null, r is not null from t",
			"select k, s = 'a', s == 'Bb', s != 'a', s <> '', s < 'a', s <= 'a', s > 'a', s >= 'a', s is null, s is not null from t",
			"select k, b = x'00', b == x'', b != x'00', b <> x'7f', b < x'01', b <= x'01', b > x'01', b >= x'01', b is null, b is not null from t",
			"select k, i = k, i < k, k <= i, r > r, s >= s, b != b, s = s from t",
			"select k, i = null, null = i, null < r, s <> null, null >= b, null is null, null is not null from t",
			"select k, i + 1 = k * 11, s || 'x' = 'ax', lower(s) > 'a', hex(b) < '7F', -r <= 0.5 from t",
			"select 1 = 1, 1 < 0, 'a' >= 'b', x'01' != x'02', 1.5 <= 2.5, null = 1, 1 <> null, null is null, 1 is not null, 'x' is null",
			"select k = 1 as one, i is null as missing, s from t",
			"select i is null, k from e",
			"select 2 > 1   /* c */ , 3 == 4 -- c\n from t where k = 1",
			// A test for NULL of a value that is never NULL.
			"select k is null, 1 + k is not null, lower('a') is null from t",
		} {
			w.same(false, src)
		}
		for _, args := range [][]any{{int64(10), 1.5, "a", []byte{1, 0xff}}, {nil, nil, nil, nil}, {int64(-3), 1e300, "", []byte{}}} {
			w.same(false, "select k, i < ?, r >= ?, s = ?, b <= ? from t", args...)
			w.same(false, "select k, ? = i, ? is null, ? is not null, ? != b from t", args...)
		}
		w.same(false, "select ? = ?, ? is null", int64(1), int64(1), nil)
		w.same(true, "select k, i > 5 as big from t order by big, k")
		w.same(true, "select k, s is null as n from t order by n desc, k limit 3")
	})

	t.Run("should refuse a comparison of values of two types before any value is computed, the select list before the WHERE", func(t *testing.T) {
		w := newSelectListTrio(t, 0)
		w.refused("an integer compared with text", "i =", "select i = 'x' from t")
		w.refused("text compared with an integer", "s <", "select k, s < 1 from t")
		w.refused("a blob compared with text", "b =", "select b = s from t")
		w.refused("a real compared with an integer", "r >", "select r > k from t")
		w.refused("an integer compared with a real", "1 =", "select 1 = 1.0")
		w.refused("text compared with a blob", "'a' <", "select 'a' < x'00'")
		w.refused("an integer compared with text", "k + 1", "select k + 1 = s || 'x' from t where s = 1")
		// The refusal comes before any value is computed, also of a row before it.
		w.refused("an integer compared with text", "i <", "select 9223372036854775807 + k, i < 'x' from t")
		for _, c := range []struct {
			src  string
			args []any
			want string
		}{
			{"select i = ? from t", []any{"x"}, "s4ql: not supported: an integer compared with text (at offset 7)"},
			{"select ? < s from t", []any{int64(1)}, "s4ql: not supported: an integer compared with text (at offset 7)"},
			{"select ? = ?", []any{1.5, int64(1)}, "s4ql: not supported: a real compared with an integer (at offset 7)"},
			{"select k, b >= ? from t where k = ?", []any{"x", int64(1)}, "s4ql: not supported: a blob compared with text (at offset 10)"},
		} {
			is.Equal(t, "", w.o.run(t, c.src, oracleArgs(c.args)...).err, c.src)
			for _, i := range []*instance{w.byKey, w.all} {
				got := i.queryValues(c.src, values(c.args))
				is.Equal(t, "not supported", got.err, c.src)
				is.Equal(t, c.want, got.message, c.src)
			}
		}
	})

	t.Run("should give SQLite's no such column for a name of a comparison or a test for NULL, in its order", func(t *testing.T) {
		w := newSelectListTrio(t, 0)
		for _, src := range []string{
			"select nope = 1 from t",
			"select 1 = nope from t",
			"select nope is null, nope2 from t",
			"select nope is not null, nope2 = 1 from t",
			"select lower(nope) = nope2 from t",
			"select nope is null",
			"select 1 = nope",
		} {
			w.same(false, src)
		}
	})

	t.Run("should give the plan of the select list", func(t *testing.T) {
		s, err := stmt.Check("select v + ? as n, lower(w), v, *, 'x' from t order by n desc, v")
		is.NotError(t, err)
		is.Equal(t, "query\n  project (v + ?1) as n, lower(w), v, *, 'x'\n    order by n (result 1) desc, v\n      scan t\n", engine.Format(engine.NewPlan(s)))
		s, err = stmt.Check("select ? + 1 as n, lower(?), null")
		is.NotError(t, err)
		is.Equal(t, "query\n  project (?1 + 1) as n, lower(?2), null\n    values ()\n", engine.Format(engine.NewPlan(s)))
		s, err = stmt.Check("select v = ? as e, w is not null, exists (select * from u where x = 1) from t where exists (select k from u)")
		is.NotError(t, err)
		is.Equal(t, "query\n  project (v = ?1) as e, w IS NOT NULL, exists (subquery 1)\n    filter exists (subquery 2)\n      scan t\n  subquery 1\n    project *\n      filter x = 1\n        scan u\n  subquery 2\n    project k\n      scan u\n", engine.Format(engine.NewPlan(s)))
		s, err = stmt.Check("select v from t group by v having count(*) not in (select k from u) or v in (1, 2)")
		is.NotError(t, err)
		is.Equal(t, "query\n  project v\n    aggregate count(*) group by v having ((count(*) NOT IN (subquery 1)) or (v IN (1, 2)))\n      scan t\n  subquery 1\n    project k\n      scan u\n", engine.Format(engine.NewPlan(s)))
		s, err = stmt.Check("select exists (select * from u), 1 is null")
		is.NotError(t, err)
		is.Equal(t, "query\n  project exists (subquery 1), 1 IS NULL\n    values ()\n  subquery 1\n    project *\n      scan u\n", engine.Format(engine.NewPlan(s)))
	})
}

func TestEngine_aliasSpool(t *testing.T) {
	d := newDuo(t, 0,
		"create table t(k int primary key, j int, i int, r real, s text, b blob) strict, without rowid",
		"create index ti on t(i desc,j desc,k)",
		"create index ts on t(s,k desc)",
		"insert into t values(1,1,7,0.0,'a',x'00')",
		"insert into t values(5,2,-2,-1.0,'A',x'0000')",
		"insert into t values(2,1,null,null,null,null)",
		"insert into t values(4,2,7,2.0,'Ä',x'')",
		"insert into t values(3,1,7,0.0,'a',x'01')")
	for _, path := range []engine.Path{{Full: true}, {Primary: true}, {Index: "ti"}, {Index: "ts"}} {
		for _, back := range []bool{false, true} {
			path.Forward, path.Backward = !back, back
			d.i.e.SetPath(path)
			tie := ", k, j"
			if back {
				tie = ", k desc, j desc"
			}
			check := func(q, suffix string) {
				t.Helper()
				want := d.o.runAsWritten(t, q+suffix)
				is.Equal(t, "", want.err, q)
				for _, buffer := range sortBuffers {
					d.i.e.SetSortBuffer(buffer)
					got := d.i.query(q)
					is.Equal(t, "", got.err, q+got.message)
					is.Equal(t, path.Index, got.access.Index, q)
					// A LIMIT reads forward, whatever is forced.
					is.Equal(t, back && suffix != "", got.access.Backward, q)
					is.EqualSlice(t, want.rows, got.rows, fmt.Sprint(q, " via ", path, " with ", buffer))
				}
			}
			for _, order := range []string{"n", "n desc", "z desc,n", "a,b desc", "n desc,a,z", "a desc,n,b"} {
				q := "select k,j,i+1 as n,lower(s) as a,r * -1 as z from t where k>=1 order by " + order
				check(q, tie)
				for _, lim := range []string{"0", "1", "3", "10"} {
					check(q+", k desc, j limit "+lim, "")
				}
			}
			// A scalar aggregate and the outer sort share the statement.
			check("select k,j,i+1 as n from t where k >= (select count(*) as c from t group by k order by c,k limit 1) order by n", tie)
		}
	}
}

func TestEngine_aliasSpoolErrors(t *testing.T) {
	d := newDuo(t, 1000, "create table t(k int primary key,i int,s text,v int) strict, without rowid",
		"create index ti on t(i)", "insert into t values(1,3,'a',0)", "insert into t values(2,2,'bb',0)", "insert into t values(3,1,'ccc',9223372036854775807)", "insert into t values(4,4,'dddd',0)")
	for _, path := range []engine.Path{{Full: true}, {Primary: true}, {Index: "ti"}} {
		for _, back := range []bool{false, true} {
			path.Forward, path.Backward = !back, back
			d.i.e.SetPath(path)
			for i, tail := range []string{"", ", k limit 1", "", ", k limit 1"} {
				d.i.e.SetSortBuffer(sortBuffers[i/2])
				q := "select k,s || ? as n from t where k>=1 order by n" + tail
				arg := strings.Repeat("x", 998)
				want := d.o.runAsWritten(t, q, arg)
				got := d.i.queryValues(q, values([]any{arg}))
				is.Equal(t, "18/18: string or blob too big", want.err)
				is.Equal(t, want.err, got.err, q)
				is.Equal(t, 0, len(got.before), q)
				// Row 2 divides by zero, row 3 overflows. Both are visited after a good row on the primary scan, which
				// a LIMIT reads forward.
				got = d.i.query("select k,1/(k-2) as a,v+1 as n from t where k>=1 order by a,n" + tail)
				first := expr.ErrDivisionByZero
				if (back && tail == "") != (path.Index == "ti") {
					first = expr.ErrOverflow
				}
				is.NotNil(t, got.eval, got.message)
				is.Error(t, first, got.eval, got.message)
				is.Equal(t, 0, len(got.before))
			}
		}
	}
}

func TestEngine_aliasSpoolEvent(t *testing.T) {
	h := &events{}
	i := newInstance(t, engine.Options{Logger: slog.New(h)})
	for _, q := range []string{"create table t(k int primary key) strict, without rowid", "insert into t values(1)", "insert into t values(2)"} {
		is.Equal(t, "", i.exec(q).err)
	}
	for _, tc := range []struct{ q, rows string }{
		{"select -k as n from t order by n", "2"},
		{"select -k as n from t order by n,k limit 1", "1"},
		{"select -k as n from t order by n,k limit 0", ""},
		{"select k as n from t order by n", ""},
		{"select -k as n from t where k>2 order by n", "0"},
		{"select -k as n from t where k>=(select count(*) as c from t group by k order by c,k limit 1) order by n", "3"},
	} {
		got := i.query(tc.q)
		is.Equal(t, "", got.err, tc.q+got.message)
		ev, _ := h.last(t)
		is.Equal(t, tc.rows, ev["statement.spool_rows"], tc.q)
		is.Equal(t, tc.rows != "", ev["statement.spool_bytes"] != "", tc.q)
	}
}

func TestEngine_aliasSpoolScalar(t *testing.T) {
	for _, path := range []engine.Path{{Full: true}, {Primary: true}, {Index: "ti"}} {
		for _, back := range []bool{false, true} {
			d := newDuo(t, 0, "create table t(k int primary key,i int) strict, without rowid", "create index ti on t(i)", "insert into t values(1,2)", "insert into t values(2,1)")
			path.Forward, path.Backward = !back, back
			d.i.e.SetPath(path)
			is.NotError(t, d.i.c.Begin(t.Context()))
			is.Equal(t, "", d.o.run(t, "begin").err)
			d.run("insert into t values(3,1)").ok()
			const scalar = "(select count(*) as n from t group by i order by n desc,i limit 1)"
			for _, q := range []string{"update t set i=3 where k=" + scalar, "delete from t where k=" + scalar} {
				d.run(q).ok()
				read := "select k,-i as n from t order by n,k"
				is.EqualSlice(t, d.o.run(t, read).rows, d.i.query(read).rows)
			}
			is.NotError(t, d.i.c.Rollback(t.Context()))
			is.Equal(t, "", d.o.run(t, "rollback").err)
			for _, prefix := range []string{"select k from t", "update t set i=3", "delete from t"} {
				d.run(prefix + " where k=(select i+1 as n from t order by n,k limit 1)").is("not supported")
			}
		}
	}
}

func TestEngine_aliasSpoolWide(t *testing.T) {
	d := newDuo(t, 0, "create table t(k int primary key,i int,r real,s text,b blob) strict, without rowid",
		"insert into t values(1,0,0.0,'A',x'00')", "insert into t values(2,1,-1.0,'AB',x'0000')",
		"insert into t values(3,-1,2.0,'',x'')", "insert into t values(4,null,null,null,null)",
		"insert into t values(5,-2,-2.0,'B',x'ff')")
	// Force comparison past the last term the spool can store separately.
	var fields, keys strings.Builder
	for i := range 999 {
		fmt.Fprintf(&fields, "k-k as x%d,", i)
		fmt.Fprintf(&keys, "x%d,", i)
	}
	for _, suffix := range []string{"i", "r desc", "s", "b desc", "b", "z desc"} {
		q := "select " + fields.String() + "k,-r as z from t order by " + keys.String() + suffix + ",k desc limit 4"
		want := d.o.runAsWritten(t, q)
		is.Equal(t, "", want.err, suffix)
		for _, buffer := range sortBuffers {
			d.i.e.SetSortBuffer(buffer)
			got := d.i.query(q)
			is.Equal(t, "", got.err, got.message)
			is.EqualSlice(t, want.rows, got.rows, suffix)
		}
	}
}
