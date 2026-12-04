package engine_test

import (
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/sql/stmt"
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

	t.Run("should read by the access of the other conditions, and leave IN to the filter", func(t *testing.T) {
		h := &events{}
		i := newInstance(t, engine.Options{Logger: slog.New(h)})
		for _, src := range inSetUp {
			is.Equal(t, "", i.exec(src).err, src)
		}
		for _, c := range []struct{ src, want string }{
			{"select k from t where k in (1, 2)", "full_scan reads 5 gives 1 2"},
			{"select k from t where a in (10, 20)", "full_scan reads 5 gives 1 2 5"},
			{"select k from t where s in ('x')", "full_scan reads 5 gives 1"},
			{"select k from t where a in (10) and n = 3", "index t_na reads 1 gives 5"},
			{"select k from t where k in (1, 2, 3) and k > 1", "primary_key reads 4 gives 2 3"},
			{"select k from t where a in (10, 30) and a >= 20", "index t_a reads 2 gives 3"},
			{"select k from t where k = 2 and a not in (10)", "primary_key reads 1 gives 2"},
			{"select k from t where k in (null)", "full_scan reads 5 gives "},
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

	t.Run("should refuse the forms of IN that are not supported, with their own messages", func(t *testing.T) {
		d := newDuo(t, 0, inSetUp...)
		for _, c := range []struct{ src, want string }{
			{"select k from t where k in ()", "s4ql: not supported: empty IN list (at offset 28)"},
			{"select k from t where k in (select k from u)", "s4ql: not supported: IN of a subquery (at offset 22)"},
			{"select k from t where k in u", "s4ql: not supported: IN of a table (at offset 22)"},
			{"select k from t where (k, a) in ((1, 2))", "s4ql: not supported: row value (at offset 22)"},
			{"select k from t where k in (1) = 1", "s4ql: not supported: IN as an operand (at offset 22)"},
			{"select k from t where ? in (k)", "s4ql: not supported: value before IN (at offset 22)"},
			{"update t set a = k in (1)", "s4ql: not supported: IN (at offset 17)"},
		} {
			got := d.run(c.src)
			is.Equal(t, "not supported", got.got.err, c.src)
			is.Equal(t, c.want, got.got.message, c.src)
		}
	})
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
