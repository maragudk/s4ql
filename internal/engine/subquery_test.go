package engine_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/sqlerr"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
	"maragu.dev/s4ql/internal/sqlite"
)

// subquerySetUp is the tables of the tests of subqueries, with rows: t of a column of each type, u
// with an index that serves a subquery by y in the order of x, u1 of one column, for `*`, and e,
// which is empty.
var subquerySetUp = []string{
	"create table t (k int primary key, v text, w int, r real, b blob) strict, without rowid",
	"create table u (k integer primary key, x text, y int not null) strict, without rowid",
	"create index uy on u (y, x)",
	"create table u1 (k int primary key) strict, without rowid",
	"create table e (k int primary key) strict, without rowid",
	"insert into t values (1, 'a', 0, 1.5, x'01')",
	"insert into t values (2, 'b', 0, 2.5, x'02')",
	"insert into t values (3, 'c', 1, null, null)",
	"insert into t values (4, 'b', 1, 2.5, x'02')",
	"insert into u values (1, 'b', 7)",
	"insert into u values (2, 'c', 7)",
	"insert into u values (3, null, 8)",
	"insert into u1 values (2)",
}

// subqueryTestCall is a statement of the tests, with the arguments of its parameters, which runs
// through Exec if exec, and through Query otherwise.
type subqueryTestCall struct {
	src  string
	args []any
	exec bool
}

// call of the statement for [pair.step].
func (c subqueryTestCall) call() stmttest.Call {
	return stmttest.Call{Src: c.src, Args: c.args, Query: !c.exec, Supported: true}
}

// subqueryReads are selects with a subquery, which change nothing.
var subqueryReads = func() []subqueryTestCall {
	cs := []subqueryTestCall{
		// No row, one row, and the first row of an order that decides it, of another table and of the
		// table of the statement.
		{src: "select k from t where k = (select k from u where k = 5)"},
		{src: "select k from t where k = (select k from e)"},
		{src: "select * from t where k = (select k from u where x = 'b')"},
		{src: "select k from t where k = (select k from u order by k desc limit 1)"},
		{src: "select k from t where v = (select v from t where k = 4)"},
		// By the index of u, which delivers its order, and against it.
		{src: "select k from t where v = (select x from u where y = ? order by x desc, k desc limit 1)", args: []any{int64(7)}},
		{src: "select k from t where v = (select x from u where y = 7 order by k limit 1)"},
		// NULL from a row, and NULL compared on either side.
		{src: "select k from t where v = (select x from u where k = 3)"},
		{src: "select k from t where (select x from u where k = 3) = v"},
		{src: "select k from t where r = (select r from t where k = 3)"},
		{src: "select k from t where r != (select r from t where k = 3)"},
		{src: "select k from t where b = (select b from t where k = 2)"},
		{src: "select k from t where r < (select r from t where k = 2)"},
		// NULL from the first row under the ORDER BY of a LIMIT, where later rows hold values: NULL comes
		// first in an ascending order, and a row with NULL in the column comes first by another column.
		{src: "select k from t where r = (select r from t order by r, k limit 1)"},
		{src: "select k from t where b <= (select b from t order by w desc, k limit 1)"},
		// Parameters before, inside, and after the subquery, in the order of the text.
		{src: "select k from t where w = ? and k = (select k from u where y = ? and x = ?) and v = ?", args: []any{int64(0), int64(7), "b", "a"}},
		{src: "select k from t where (select k from u where x > ? order by k limit ?) <= k order by k limit ?", args: []any{"a", int64(1), int64(2)}},
		// Two subqueries.
		{src: "select k from t where k >= (select k from u where x = 'b') and k < (select k from u where y = 8)"},
		// `*` of one column, of several, and a table or a column that does not exist.
		{src: "select k from t where k = (select * from u1)"},
		{src: "select k from t where k = (select * from u)"},
		{src: "select k from t where (select * from u) > k"},
		{src: "select k from t where (select * from u) != k"},
		{src: "select k from t where k <> (select * from u)"},
		{src: "select k from t where nope is null and k = (select * from u)"},
		{src: "select nope from t where k = (select * from u)"},
		{src: "select k from t where k = (select k from nope)"},
		{src: "select nope from t where k = (select k from nope)"},
		{src: "select k from t where k = (select nope from u)"},
		{src: "select k from t where k = (select k from u where nope = 1)"},
		{src: "select k from t where k = (select k from u where nope is null order by nope2)"},
		{src: "select k from t where k = (select k from u order by nope)"},
		{src: "select k from t where nope = (select nope2 from u)"},
		{src: "select k from t where (select nope2 from u) = nope"},
		{src: "select k from t where nope is null and k = (select nope2 from u)"},
		{src: "select k from t where k = (select nope from u) order by nope2"},
		{src: "select k from nope where k = (select k from nope2)"},
		// Correlated: a name of t in a subquery of u, after the errors that SQLite gives for the names.
		{src: "select k from t where k = (select v from u)"},
		{src: "select k from t where k = (select k from u where w = 0)"},
		{src: "select k from t where k = (select k from u order by r)"},
		{src: "select k from t where k = (select v from u where nope = 1)"},
		{src: "select k from t where k = (select v from u where w = 0 order by r)"},
		{src: "select k from t where k = (select k from u where w is null and nope is null)"},
		{src: "select k from t where k = (select v from u) order by nope"},
		// LIMIT of the subquery: 0, arguments of each kind, and those that s4ql refuses.
		{src: "select k from t where k = (select k from u order by k limit 0)"},
		{src: "select k from t where k = (select k from u order by k limit ?)", args: []any{int64(0)}},
		{src: "select k from t where k = (select k from u order by k limit ?)", args: []any{int64(-1)}},
		{src: "select k from t where k = (select k from u order by k limit ?)", args: []any{"x"}},
		{src: "select k from t where k = (select k from u order by k limit ?)", args: []any{nil}},
		{src: "select k from t where k = (select k from u order by k limit ?)", args: []any{1.5}},
		// A LIMIT without ORDER BY and one whose ORDER BY can tie, of the subquery and of the statement,
		// which s4ql refuses after the errors of the names and its other refusals.
		{src: "select k from t where k = (select k from u limit 1)"},
		{src: "select k from t where k = (select k from u where y = 7 limit 0)"},
		{src: "select k from t where k = (select k from t order by w limit 1)"},
		{src: "select k from t where k = (select k from u order by y limit ?) and v = 2", args: []any{int64(1)}},
		{src: "select k from t where k = (select k from u order by y limit ?)", args: []any{int64(-1)}},
		{src: "select k from t where k = (select k from u order by nope limit 1)"},
		{src: "select k from t where k = (select k from u order by r limit 1)"},
		{src: "select k from t where k = (select k from u order by k limit 1) order by w limit 1"},
		{src: "select k from t where k = (select k from u order by y limit 1) order by w limit 1"},
		{src: "select k from t where k = (select k from u order by k limit 1) limit 1"},
		// Values of another type than their column, outside the subquery and inside it.
		{src: "select k from t where v = (select k from u)"},
		{src: "select k from t where k = 'x' and k = (select k from u)"},
		{src: "select k from t where k = (select k from u where x = 1)"},
		{src: "select k from t where k = (select k from u where x = ?) and v = 2", args: []any{int64(1)}},
		// ORDER BY and LIMIT of the statement.
		{src: "select k, v from t where v >= (select x from u where k = 1) order by v, k limit 2"},
		{src: "select k from t where w = (select y from u where k = 9) order by k desc limit 1"},
		{src: "select * from t where w <= (select k from u1) order by w desc"},
		// A LIMIT of the statement that lets rows through, as a literal and as an argument, of 1 and of
		// more, for which the engine computes the subquery.
		{src: "select k from t where k = (select k from u1) order by k limit 1"},
		{src: "select k from t where k = (select k from u1) order by k desc limit ?", args: []any{int64(1)}},
		{src: "select k from t where w = (select w from t order by k limit 1) order by w, k limit 2"},
		{src: "select k from t where w = (select w from t order by k limit 1) order by k limit ?", args: []any{int64(3)}},
		// LIMIT 0 of the statement, as a literal and as an argument, for which the engine computes no
		// subquery, and another condition that is never true, beside which it computes them.
		{src: "select k from t where k = (select k from u1) order by k desc limit 0"},
		{src: "select k from t where k = (select k from u1) order by k limit ?", args: []any{int64(0)}},
		{src: "select k from t where k = (select k from u1) order by k limit 0"},
		{src: "select k from t where k is null and k = (select k from u1) order by k"},
		{src: "select k from t where w = ? and k = (select k from u1) order by k limit 2", args: []any{nil}},
		// The same with a subquery that finds more than one row, which fails beside the condition that is
		// never true.
		{src: "select k from t where k = (select k from u) order by k limit 0"},
		{src: "select k from t where k = (select k from u) order by k desc limit ?", args: []any{int64(0)}},
		{src: "select k from t where k is null and k = (select k from u)"},
		{src: "select k from t where w = ? and k = (select k from u)", args: []any{nil}},
		{src: "select k from t where k = (select k from u) and w = ? + 1", args: []any{nil}},
		// A subquery that finds more than one row, also after the insert of a row into u, and so fails,
		// where SQLite gives the value of its first row: without an order, under an order without LIMIT,
		// which decides nothing, and with a LIMIT of more than 1.
		{src: "select k from t where k = (select k from u)"},
		{src: "select k from t where k = (select k from u where y = 7 order by y)"},
		{src: "select k from t where k = (select k from u where y >= 7 order by y desc)"},
		{src: "select k from t where k = (select k from t where w = 1)"},
		{src: "select k from t where w = (select w from t order by w)"},
		{src: "select k from t where k = (select k from t order by w)"},
		{src: "select k from t where (select v from t where w = 1 order by w desc) < v"},
		{src: "select k from t where v = (select x from u where y = ? order by x desc)", args: []any{int64(7)}},
		{src: "select k from t where v = (select x from u where y = ? order by x)", args: []any{int64(7)}},
		{src: "select k from t where v = (select x from u order by x)"},
		{src: "select k from t where (select x from u order by x) <= v"},
		{src: "select k from t where v = (select x from u order by y desc)"},
		{src: "select k from t where v != (select x from u where y >= ? order by y desc, k)", args: []any{int64(7)}},
		{src: "select k from t where r = (select r from t order by r)"},
		{src: "select k from t where k = (select k from u order by k limit ?)", args: []any{int64(2)}},
		{src: "select k from t where k = (select k from u order by k limit 3)"},
		// The second of two subqueries, after one that finds one row, and the first of two.
		{src: "select k from t where k >= (select k from u where x = 'b') and k < (select k from u where y = 7)"},
		{src: "select k from t where k >= (select k from u where y = 7) and k < (select k from u where x = 'b')"},
		// Two subqueries that each find more than one row, which fail at the first.
		{src: "select k from t where k >= (select k from u) and v = (select v from t)"},
		{src: "select k from t where (select v from t order by v) = v and k = (select k from u where y = 7)"},
	}
	// Every operator, in each of its spellings, on both sides.
	for _, op := range []string{"=", "==", "!=", "<>", "<", "<=", ">", ">="} {
		cs = append(cs,
			subqueryTestCall{src: "select k from t where k " + op + " (select k from u where x = 'b')"},
			subqueryTestCall{src: "select k from t where (select k from u where x = 'b') " + op + " k"},
			subqueryTestCall{src: "select k from t where v " + op + " (select x from u where k = 3)"})
	}
	return cs
}()

// subqueryWrites are updates and deletes with a subquery, in an order in which each changes what it
// is meant to.
var subqueryWrites = []subqueryTestCall{
	// A subquery that finds more than one row, which fails before the writes below change t, with
	// RETURNING and without it.
	{src: "update t set w = 7 where v = (select x from u order by x) returning k"},
	{src: "update t set w = 7 where v >= (select x from u order by y desc)", exec: true},
	{src: "delete from t where r = (select r from t order by r) returning k"},
	{src: "update t set w = 6 where k = (select k from u where y = 7) returning k"},
	{src: "delete from t where k = (select k from u where y = 7) returning k"},
	{src: "delete from t where k = (select k from u where y = 7)", exec: true},
	// NULL from the first row under the ORDER BY of a LIMIT, where later rows hold values, which
	// changes no row, and a LIMIT whose ORDER BY can tie, which is refused.
	{src: "delete from t where r = (select r from t order by r limit 1) returning k"},
	{src: "delete from t where (select b from t order by w desc, k limit 1) = b"},
	// Another condition that is never true, beside which the engine computes the subquery.
	{src: "update t set w = 7 where k is null and k = (select k from u1) returning k"},
	{src: "delete from t where w = ? and k = (select k from u1) returning *", args: []any{nil}},
	// The table that the subquery reads, as it is before the statement.
	{src: "update t set w = 9 where k = (select k from t where w = 0 order by k limit 1) returning *"},
	{src: "update t set w = 5 where w = (select w from t order by k limit 1)", exec: true},
	{src: "update t set v = ? where k = (select k from u where x = ?) returning v, k", args: []any{"z", "c"}},
	{src: "update t set r = ? where (select r from t where k = ?) = r", args: []any{9.5, int64(2)}, exec: true},
	// The errors: of `*`, of a type, of NOT NULL, of names, correlated, and of a missing table before
	// RETURNING.
	{src: "update t set w = 1 where k = (select * from u)"},
	{src: "update t set w = 1 where (select * from u) != k"},
	{src: "delete from t where (select * from u) <> k"},
	// `*` with != or <> on the right, and with another operator on the left, which are SQLite's
	// `sub-select returns 3 columns - expected 1`.
	{src: "update t set w = 1 where k != (select * from u)"},
	{src: "update t set w = 1 where k <> (select * from u)"},
	{src: "delete from t where k != (select * from u)"},
	{src: "delete from t where k <> (select * from u) returning k"},
	{src: "update t set w = 1 where (select * from u) = k"},
	{src: "delete from t where (select * from u) < k"},
	{src: "delete from t where k = (select * from u) and nope = 1"},
	{src: "delete from t where k = (select * from u) returning nope"},
	{src: "delete from t where k = (select * from u) and w = (select * from u)"},
	{src: "update t set w = 1 where v = (select k from u)"},
	{src: "update u set y = null where k = (select k from u where x = 'b')"},
	{src: "update u set y = null where k = (select k from u where x = 'nope')"},
	{src: "update t set nope = 1 where k = (select k from nope)"},
	{src: "update t set w = 1 where nope = 1 and k = (select k from nope)"},
	{src: "update t set w = 1 where k = (select k from nope) returning nope"},
	{src: "update t set w = 1 where (select k from nope) = nope"},
	{src: "update t set w = 1 where nope is null and k = (select nope2 from u)"},
	{src: "update t set w = 1 where k = (select v from u)"},
	{src: "update t set w = 1 where k = (select v from u) returning nope"},
	{src: "delete from t where k = (select k from u where w = 0)"},
	// A delete of the row that the subquery picks, and of the table that it reads.
	{src: "delete from t where k >= (select k from u1)"},
	{src: "delete from u where k = (select k from u order by k limit 1) returning *"},
}

// subqueryRowsFailed checks that err, of the statement src with one subquery, is the evaluation error
// of a subquery that found a second row, at the opening parenthesis of the subquery.
func subqueryRowsFailed(t *testing.T, src string, err error) {
	t.Helper()
	is.True(t, errors.Is(err, engine.ErrSubqueryRows), src)
	is.True(t, errors.Is(err, expr.ErrEvaluation), src)
	is.Equal(t, fmt.Sprintf("s4ql: subquery used as a value gave more than one row (at offset %v)", strings.Index(src, "(select")), fmt.Sprint(err), src)
	_, isSQLite := errors.AsType[*sqlerr.Error](err)
	is.True(t, !isSQLite, src)
}

// collectRows of a query, or its error, at its start or among its rows.
func collectRows(rows *engine.Rows, err error) ([][]*s4qlpb.Value, error) {
	if err != nil {
		return nil, err
	}
	var all [][]*s4qlpb.Value
	for row, err := range rows.All() {
		if err != nil {
			return nil, err
		}
		all = append(all, row)
	}
	return all, nil
}

func TestEngine_subquery(t *testing.T) {
	t.Run("should give what SQLite gives for a subquery that finds at most one row, fail one that finds more, and give the errors, on the core and in memory", func(t *testing.T) {
		y := tally{}
		for _, i := range []*instance{newInstance(t, engine.Options{}), newMemoryInstance(t)} {
			p := newPair(t, i, y)
			for _, src := range subquerySetUp {
				is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
			}
			for _, c := range append(slices.Clone(subqueryReads), subqueryWrites...) {
				if failure := p.step(c.call()); failure != "" {
					t.Fatal(failure)
				}
			}
			is.Equal(t, p.o.state(t), i.state())
		}
		for _, k := range []string{"reached: subquery whose value was NULL", "reached: subquery whose value was that of its one row", "reached: subquery that gave ErrSubqueryRows", "excused: " + excusedSubqueryRows,
			"reached: subquery that the engine did not compute, of a select that gave no row", "excused: " + excusedType,
			"reached: select with a subquery and a LIMIT by a literal of 1 that gave rows", "reached: select with a subquery and a LIMIT by an argument of 1 that gave rows",
			"reached: select with a subquery and a LIMIT by a literal of more than 1 that gave rows", "reached: select with a subquery and a LIMIT by an argument of more than 1 that gave rows"} {
			t.Log(k, y[k])
			is.True(t, y[k] > 0, k)
		}
	})

	t.Run("should run a subquery in a transaction on its state, keep its change with the commit, and take it back with the roll back", func(t *testing.T) {
		for _, commit := range []bool{true, false} {
			i := newInstance(t, engine.Options{})
			p := newPair(t, i, tally{})
			for _, src := range subquerySetUp {
				is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
			}
			p.beginTx(false)
			// A change of the transaction, which the subqueries after it read.
			is.Equal(t, "", p.step(stmttest.Call{Src: "insert into u values (4, 'a', 9)", Supported: true}))
			for _, c := range append(slices.Clone(subqueryReads), subqueryWrites...) {
				if failure := p.step(c.call()); failure != "" {
					t.Fatal(failure)
				}
			}
			p.endTx(commit)
			is.Equal(t, p.o.state(t), i.state())
			// After a restart with an empty cache, the log gives the same rows, and the subqueries read
			// them.
			i.restart(true, engine.Options{})
			p.other.restart(true, engine.Options{})
			is.Equal(t, p.o.state(t), i.state())
			for _, c := range subqueryReads {
				if failure := p.step(c.call()); failure != "" {
					t.Fatal(failure)
				}
			}
		}
	})

	t.Run("should read a subquery in a read-only transaction, and refuse an update or a delete with one after the errors of its names, as SQLite does", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		p := newPair(t, i, nil)
		for _, src := range subquerySetUp {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
		}
		p.beginTx(true)
		for _, c := range append(slices.Clone(subqueryReads), subqueryWrites...) {
			if failure := p.step(c.call()); failure != "" {
				t.Fatal(failure)
			}
		}
	})

	t.Run("should give SQLite's rows for every pair of types of a column and of the column of its subquery, or refuse the pair as of other types", func(t *testing.T) {
		types := []string{"int", "integer", "real", "text", "blob"}
		// Values that SQLite's affinities would make equal across the types: 1, 1.0, '1', and x'31'.
		values := []string{"1", "1", "1.0", "'1'", "x'31'"}
		setUp := []string{
			"create table a (k int primary key, i int, n integer, r real, s text, b blob) strict, without rowid",
			"create table a2 (k int primary key, i int, n integer, r real, s text, b blob) strict, without rowid",
			"insert into a values (1, " + strings.Join(values, ", ") + ")",
			"insert into a values (2, 2, 2, 2.0, '2', x'32')",
			"insert into a values (3, null, null, null, null, null)",
			"insert into a2 values (1, " + strings.Join(values, ", ") + ")",
			"insert into a2 values (2, null, null, null, null, null)",
		}
		columns := []string{"i", "n", "r", "s", "b"}
		y := tally{}
		p := newPair(t, newInstance(t, engine.Options{}), y)
		for _, src := range setUp {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
		}
		for x, outer := range columns {
			for z, inner := range columns {
				for _, src := range []string{
					"select k from a where " + outer + " = (select " + inner + " from a2 where k = 1)",
					"select k from a where (select " + inner + " from a2 where k = ?) <= " + outer,
					"select k from a where " + outer + " != (select " + inner + " from a2 where k = 2)",
					// Row 2 has the values that the update gives it.
					"update a set r = 2.0 where k = 2 and " + outer + " >= (select " + inner + " from a2 order by k limit 1) returning k",
				} {
					args := []any{}
					if strings.Contains(src, "?") {
						args = []any{int64(1)}
					}
					if failure := p.step(stmttest.Call{Src: src, Args: args, Query: true, Supported: true}); failure != "" {
						t.Fatal(failure)
					}
					same := storageClass(strings.ToUpper(types[x])) == storageClass(strings.ToUpper(types[z]))
					is.Equal(t, same, p.last.err == "", src, p.last.err)
					if !same {
						is.Equal(t, fmt.Sprintf("s4ql: not supported: subquery 1, of the column a2.%v of type %v, compared with the column a.%v of type %v",
							inner, strings.ToUpper(types[z]), outer, strings.ToUpper(types[x])), p.last.message, src)
					}
				}
			}
		}
		is.Equal(t, 4*(25-7), y["excused: "+excusedType])
	})

	t.Run("should refuse an argument of the LIMIT of a subquery that is longer than the length limit as SQLite does, before the types, and change nothing", func(t *testing.T) {
		// With a length limit of 1,000 bytes, as SQLite has it for the same connection.
		const limit = 1000
		i, o := newInstanceLimited(t, engine.Options{}, nil, limit), newOracleLimited(t, limit)
		t.Cleanup(o.close)
		for _, src := range subquerySetUp {
			is.Equal(t, "", i.exec(src).err, src)
			is.Equal(t, "", o.run(t, src).err, src)
		}
		before := i.state()
		long := strings.Repeat("x", limit+1)
		for _, c := range []struct {
			src  string
			args []any
		}{
			{"select k from t where k = (select k from u order by k limit ?)", []any{long}},
			{"select k from t where k = (select k from u order by k limit ?)", []any{[]byte(long)}},
			// After the values of the conditions of the subquery, and before their types, those of the
			// statement, and the argument of the LIMIT of the statement.
			{"select k from t where k = (select k from u where x = ? limit ?)", []any{int64(1), long}},
			{"select k from t where k = (select k from u where x = ? limit ?)", []any{long, 1.5}},
			{"select k from t where k = (select k from u where y = 7 and x = ?) and v = ?", []any{[]byte(long), int64(1)}},
			{"select k from t where k = (select k from u limit ?) and v = ?", []any{long, int64(1)}},
			{"select k from t where k = (select k from u limit ?) limit ?", []any{long, 1.5}},
			{"update t set w = 1 where k = (select k from u limit ?)", []any{long}},
			{"delete from t where (select k from u limit ?) = k returning k", []any{[]byte(long)}},
		} {
			is.Equal(t, tooBig, i.queryValues(c.src, values(c.args)).err, c.src)
			is.Equal(t, tooBig, o.run(t, c.src, c.args...).err, "SQLite: "+c.src)
		}
		is.Equal(t, before, i.state())
		is.Equal(t, o.state(t), i.state())
	})

	t.Run("should end a subquery with the error of its context, and change nothing", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		for _, src := range subquerySetUp {
			is.Equal(t, "", i.exec(src).err, src)
		}
		before := i.state()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		for _, src := range []string{"select k from t where k = (select k from u)", "update t set w = 3 where k = (select k from u order by k limit 1)", "delete from t where k >= (select k from u1)"} {
			_, err := i.c.Exec(ctx, src)
			is.True(t, errors.Is(err, context.Canceled), src)
		}
		is.Equal(t, before, i.state())
	})

	t.Run("should end a subquery with the error of its context when it ends while the subquery reads, and change nothing", func(t *testing.T) {
		// s has 80 rows, each with w = 1, and its subquery by v = 'v40' reads 40 rows at least, in
		// either direction, and looks at its context at each, before it gives 1. The statement reads the
		// 4 rows of t at most.
		setUp := slices.Clone(subquerySetUp)
		setUp = append(setUp, "create table s (k int primary key, v text, w int) strict, without rowid")
		for k := range 80 {
			setUp = append(setUp, fmt.Sprintf("insert into s values (%v, 'v%v', 1)", k, k))
		}
		for _, src := range []string{
			"select k from t where w = (select w from s where v = 'v40')",
			"update t set r = 0.5 where w = (select w from s where v = 'v40')",
			"delete from t where (select w from s where v = 'v40') = w",
		} {
			i, o := newInstance(t, engine.Options{}), newOracle(t)
			t.Cleanup(o.close)
			for _, src := range setUp {
				is.Equal(t, "", i.exec(src).err, src)
				is.Equal(t, "", o.run(t, src).err, src)
			}
			before := i.state()
			// The context is canceled at each call of its Err in turn, until the statement no longer
			// calls it as often, and succeeds.
			canceled := 0
			for n := int64(0); ; n++ {
				_, err := i.c.Exec(newFlipContext(t.Context(), n), src)
				if err == nil {
					break
				}
				is.True(t, errors.Is(err, context.Canceled), fmt.Sprint(src, ": the error of a canceled statement: ", err))
				is.Equal(t, before, i.state(), fmt.Sprint(src, ": the state after a cancel at the call ", n))
				canceled++
				is.True(t, n < 100_000, "the statement succeeds once its context is no longer canceled")
			}
			is.True(t, canceled > 40, fmt.Sprint(src, ": the statement is canceled at each of its calls of Err, which are more than the 40 rows that its subquery reads: ", canceled))
			is.Equal(t, "", o.run(t, src).err, src)
			is.Equal(t, o.state(t), i.state(), src)
		}
	})

	t.Run("should give row value misused of a subquery of * of more than one column in a select at SQLite's offset, the left side of the comparison", func(t *testing.T) {
		setup := []string{"create table t (k int primary key, v int) strict, without rowid", "create table u (a int primary key, b int) strict, without rowid"}
		pin(t, setup, "select * from t where k = (select * from u)", "1/1: row value misused")
		pin(t, setup, "select * from t where v < 1 and   (select * from u) != k", "1/1: row value misused")
		pin(t, setup, "select k from t where v = ? and k >= (select * from u where a = ?) order by k", "1/1: row value misused", int64(1), int64(2))
		// On the left of an expression that the condition tests, SQLite gives the offset of its first
		// number, after the sign of a negative literal.
		for _, src := range []string{
			"select * from t where k + 1 = (select * from u)",
			"select * from t where 5 - k > (select * from u)",
			"select * from t where 0 * k > (select * from u)",
			"select * from t where -5 + k = (select * from u)",
			"select * from t where -5 * k * 2 != (select * from u)",
			"select * from t where 2.5 * k < (select * from u)",
			"select * from t where -2.5 * k < (select * from u)",
			"select * from t where -0.0 + k <= (select * from u)",
		} {
			pin(t, setup, src, "1/1: row value misused")
		}
	})

	t.Run("should give row value misused of a subquery of * of more than one column in an update or a delete on the left of an expression, and sub-select returns N columns on its right", func(t *testing.T) {
		setup := []string{"create table t (k int primary key, v int) strict, without rowid", "create table u (a int primary key, b int) strict, without rowid"}
		pin(t, setup, "update t set v = 1 where (select * from u) = k + 1", "1/1: row value misused")
		pin(t, setup, "update t set v = 1 where (select * from u) < k * 2", "1/1: row value misused")
		pin(t, setup, "update t set v = 1 where (select * from u) >= -k", "1/1: row value misused")
		pin(t, setup, "delete from t where v = 1 and (select * from u) > k - ?", "1/1: row value misused", int64(1))
		pin(t, setup, "update t set v = 1 where k + 1 = (select * from u)", "1/1: sub-select returns 2 columns - expected 1")
		pin(t, setup, "delete from t where k + 1 != (select * from u)", "1/1: sub-select returns 2 columns - expected 1")
		pin(t, setup, "delete from t where (select * from u) <= k", "1/1: sub-select returns 2 columns - expected 1")
	})

	// rowsSetUp is the tables of the tests of a subquery that finds more than one row: in the order of
	// the key of u, the rows where z is 2 are the first two, and 10 / y fails in the third, after the
	// two rows for which 10 / y > 0 is true.
	rowsSetUp := []string{
		"create table t (k int primary key, v int) strict, without rowid",
		"create table u (k int primary key, y int, z int) strict, without rowid",
		"insert into t values (1, 10)", "insert into t values (2, 20)", "insert into t values (3, 30)",
		"insert into u values (1, 1, 2)", "insert into u values (2, 2, 2)", "insert into u values (3, 0, 1)",
	}
	const rowsState = "t: 1,10; 2,20; 3,30 | u: 1,1,2; 2,2,2; 3,0,1"
	// queryRows runs src with args on the instance i, and gives its rows, or its error.
	queryRows := func(i *instance, src string, args ...int64) (string, error) {
		rows, err := collectRows(i.c.Query(t.Context(), src, integers(args)...))
		var texts []string
		for _, row := range rows {
			texts = append(texts, valueText(t, row[0]))
		}
		return strings.Join(texts, ","), err
	}
	// stateOf the tables t and u on the instance i.
	stateOf := func(i *instance) string {
		var parts []string
		for _, table := range []string{"t", "u"} {
			rows, err := collectRows(i.c.Query(t.Context(), "select * from "+table+" order by k"))
			is.NotError(t, err)
			var texts []string
			for _, row := range rows {
				var values []string
				for _, v := range row {
					values = append(values, valueText(t, v))
				}
				texts = append(texts, strings.Join(values, ","))
			}
			parts = append(parts, table+": "+strings.Join(texts, "; "))
		}
		return strings.Join(parts, " | ")
	}
	newRowsInstance := func(t *testing.T) *instance {
		i := newInstance(t, engine.Options{})
		for _, src := range rowsSetUp {
			is.Equal(t, "", i.exec(src).err, src)
		}
		return i
	}

	t.Run("should give NULL for a subquery that finds no row, the value of one that finds one, and fail one that finds two", func(t *testing.T) {
		i := newRowsInstance(t)
		const src = "select k from t where k = (select k from u where z = ?)"
		got, err := queryRows(i, src, 5)
		is.NotError(t, err)
		is.Equal(t, "", got)
		got, err = queryRows(i, src, 1)
		is.NotError(t, err)
		is.Equal(t, "3", got)
		_, err = queryRows(i, src, 2)
		subqueryRowsFailed(t, src, err)
	})

	t.Run("should stop a subquery at its second row, give the evaluation error of a row before it, and read forward whatever its ORDER BY without LIMIT says", func(t *testing.T) {
		i := newRowsInstance(t)
		for _, c := range []struct{ src, want string }{
			// The third row, whose 10 / y fails, is not read.
			{src: "select k from t where k = (select k from u where 10 / y > 0)"},
			{src: "select k from t where k = (select k from u where 10 / y > 0 order by k desc)"},
			{src: "select k from t where k = (select k from u where 10 / y > 0 order by y, k)"},
			// The third row fails before a second row is found.
			{src: "select k from t where k = (select k from u where 10 / y > 0 and k != 2)", want: "s4ql: division by zero in / (at offset 49)"},
			{src: "select k from t where k = (select k from u where 10 / y > 0 and k != 2 order by k)", want: "s4ql: division by zero in / (at offset 49)"},
		} {
			_, err := queryRows(i, c.src)
			if c.want == "" {
				subqueryRowsFailed(t, c.src, err)
				continue
			}
			is.True(t, errors.Is(err, expr.ErrDivisionByZero), c.src)
			is.True(t, !errors.Is(err, engine.ErrSubqueryRows), c.src)
			is.Equal(t, c.want, fmt.Sprint(err), c.src)
		}
	})

	t.Run("should read the rows of a subquery with a LIMIT in its order: one with LIMIT 1, none with LIMIT 0, and fail with LIMIT 2", func(t *testing.T) {
		i := newRowsInstance(t)
		got, err := queryRows(i, "select k from t where k = (select k from u where 10 / y > 0 order by k limit 1)")
		is.NotError(t, err)
		is.Equal(t, "1", got)
		got, err = queryRows(i, "select k from t where k = (select k from u where z = 2 order by k desc limit ?)", 1)
		is.NotError(t, err)
		is.Equal(t, "2", got)
		got, err = queryRows(i, "select k from t where k = (select k from u where 10 / y > 0 order by k limit 0)")
		is.NotError(t, err)
		is.Equal(t, "", got)
		const two = "select k from t where k = (select k from u where 10 / y > 0 order by k limit 2)"
		_, err = queryRows(i, two)
		subqueryRowsFailed(t, two, err)
		const more = "select k from t where k = (select k from u where z = 2 order by k limit ?)"
		_, err = queryRows(i, more, 9)
		subqueryRowsFailed(t, more, err)
		// In the order of the LIMIT, the row whose 10 / y fails comes first.
		_, err = queryRows(i, "select k from t where k = (select k from u where 10 / y > 0 order by k desc limit 1)")
		is.Equal(t, "s4ql: division by zero in / (at offset 49)", fmt.Sprint(err))
	})

	t.Run("should fail a subquery of more than one row in a select, an update, and a delete, through Exec and Query, with RETURNING and without it, and change nothing", func(t *testing.T) {
		i := newRowsInstance(t)
		for _, src := range []string{
			"select k from t where k = (select k from u where z = 2)",
			"select k from t where (select k from u where 10 / y > 0) <= k",
			"update t set v = 0 where k = (select k from u where z = 2)",
			"update t set v = 0 where k = (select k from u where 10 / y > 0) returning k",
			"delete from t where k >= (select k from u where z = 2)",
			"delete from t where (select k from u where 10 / y > 0) = k returning *",
			"delete from u where k = (select k from u where z = 2)",
		} {
			_, err := i.c.Exec(t.Context(), src)
			subqueryRowsFailed(t, src, err)
			_, err = queryRows(i, src)
			subqueryRowsFailed(t, src, err)
			is.Equal(t, rowsState, stateOf(i), src)
		}
	})

	t.Run("should refuse the type of a value of SET before any subquery is computed, also one of more than one row or with an evaluation error, as SQLite gives its answer", func(t *testing.T) {
		d := newDuo(t, 0, rowsSetUp...)
		for _, c := range []struct{ src, want, sqlite string }{
			// SQLite takes the first row of each subquery, where the engine fails at the second, and finds the
			// row of k 1, where it cannot store text or a real in v; and its division by zero is NULL, so it
			// finds no row.
			{"update t set v = 'x' where k = (select k from u where z = 2)", "a string literal for the column t.v of type INT", "19/3091: cannot store TEXT value in INT column t.v"},
			{"update t set v = 1.5 where k = (select k from u where 10 / y > 0) returning k", "a real literal for the column t.v of type INT", "19/3091: cannot store REAL value in INT column t.v"},
			{"update t set v = k * 1.5 where v = (select v from t where k = 1 / (k - k))", "an expression of type real for the column t.v of type INT", ""},
		} {
			got := d.run(c.src)
			got.is("not supported")
			is.Equal(t, "s4ql: not supported: "+c.want, got.got.message, c.src)
			is.Equal(t, "", d.o.run(t, "savepoint s").err)
			is.Equal(t, c.sqlite, d.o.run(t, c.src).err, "SQLite: "+c.src)
			is.Equal(t, "", d.o.run(t, "rollback to s").err)
			is.Equal(t, "", d.o.run(t, "release s").err)
		}
		d.same()
	})

	t.Run("should keep a transaction open after a subquery of more than one row, with its changes before and none of the statement, as after any evaluation error", func(t *testing.T) {
		for _, commit := range []bool{true, false} {
			i := newRowsInstance(t)
			is.NotError(t, i.c.Begin(t.Context()))
			is.Equal(t, "", i.exec("insert into t values (4, 40)").err)
			const src = "update t set v = 0 where k = (select k from u where z = 2) returning k"
			_, err := queryRows(i, src)
			subqueryRowsFailed(t, src, err)
			_, err = i.c.Exec(t.Context(), "delete from t where k = (select k from u where 10 / y > 0)")
			subqueryRowsFailed(t, "delete from t where k = (select k from u where 10 / y > 0)", err)
			got, err := queryRows(i, "update t set v = 5 where k = (select k from u where z = 1) returning v")
			is.NotError(t, err)
			is.Equal(t, "5", got)
			if commit {
				is.NotError(t, i.c.Commit(t.Context()))
				is.Equal(t, "t: 1,10; 2,20; 3,5; 4,40 | u: 1,1,2; 2,2,2; 3,0,1", stateOf(i))
				continue
			}
			is.NotError(t, i.c.Rollback(t.Context()))
			is.Equal(t, rowsState, stateOf(i))
		}
	})

	t.Run("should give the same error of a subquery on every run, whatever directions the engine draws", func(t *testing.T) {
		i := newRowsInstance(t)
		// A subquery that read backward would read the row whose 10 / y fails first.
		for range 50 {
			for _, src := range []string{"select k from t where k = (select k from u where 10 / y > 0)", "select k from t where k = (select k from u where 10 / y > 0 order by k desc)"} {
				_, err := queryRows(i, src)
				subqueryRowsFailed(t, src, err)
			}
			_, err := queryRows(i, "select k from t where k = (select k from u where 10 / y > 0 and k != 2)")
			is.Equal(t, "s4ql: division by zero in / (at offset 49)", fmt.Sprint(err))
		}
	})

	t.Run("should compute the subqueries of a statement in the order of the text and fail at the first that fails, by its rows or by an error of a row of its own", func(t *testing.T) {
		i := newRowsInstance(t)
		// Both subqueries find more than one row: the error is that of the first.
		for _, src := range []string{
			"select k from t where k = (select k from u where z = 2) and v = (select v from t)",
			"select k from t where (select v from t) = v and k = (select k from u where z = 2)",
			"update t set v = 0 where v = (select v from t) and k = (select k from u where z = 2) returning k",
			"delete from t where k >= (select k from u where z = 2) and (select v from t) = v",
			// The first fails by its rows, and the second by a row of its own before its second.
			"select k from t where k = (select k from u where z = 2) and v = (select k from u where 10 / y > 0 and k != 2)",
			"delete from t where k = (select k from u where z = 2) and v = (select k from u where y + 9223372036854775807 > 0)",
		} {
			_, err := queryRows(i, src)
			subqueryRowsFailed(t, src, err)
			is.Equal(t, rowsState, stateOf(i), src)
		}
		// The first fails by a row of its own, a division by zero or an integer overflow, before its
		// second row, and the second by its rows: the error is that of the first.
		for _, c := range []struct {
			src  string
			want error
			// at is where the error is, at the left operand of the operator that fails.
			at string
		}{
			{src: "select k from t where k = (select k from u where 10 / y > 0 and k != 2) and v = (select v from t)", want: expr.ErrDivisionByZero, at: "10 /"},
			{src: "update t set v = 0 where k = (select k from u where 10 / y > 0 and k != 2) and v = (select k from u where z = 2)", want: expr.ErrDivisionByZero, at: "10 /"},
			{src: "select k from t where v = (select k from u where y + 9223372036854775807 > 0) and k = (select k from u where z = 2)", want: expr.ErrOverflow, at: "y + 9"},
		} {
			_, err := queryRows(i, c.src)
			is.True(t, errors.Is(err, c.want), fmt.Sprint(c.src, ": ", err))
			is.True(t, !errors.Is(err, engine.ErrSubqueryRows), c.src)
			is.True(t, strings.HasSuffix(fmt.Sprint(err), fmt.Sprintf("(at offset %v)", strings.Index(c.src, c.at))), fmt.Sprint(c.src, ": ", err))
			is.Equal(t, rowsState, stateOf(i), c.src)
		}
	})

	t.Run("should compute no subquery of a select with LIMIT 0 or of a write in a read-only transaction, and so give none of their errors, and compute them beside a condition that is never true", func(t *testing.T) {
		i := newRowsInstance(t)
		for _, c := range []struct {
			src  string
			args []int64
		}{
			{src: "select k from t where v = (select v from t) order by k limit 0"},
			{src: "select k from t where v = (select v from t) order by k limit ?", args: []int64{0}},
		} {
			got, err := queryRows(i, c.src, c.args...)
			is.NotError(t, err, c.src)
			is.Equal(t, "", got, c.src)
			is.Equal(t, rowsState, stateOf(i), c.src)
		}
		// Another condition that can never be true, a comparison with NULL or a test for NULL of a column
		// of the primary key, does not keep the subqueries from being computed.
		for _, src := range []string{
			"select k from t where v = (select v from t) and v = null",
			"select k from t where k is null and k = (select k from u where z = 2)",
			"update t set v = 0 where v = null and k = (select k from u where z = 2) returning k",
			"delete from t where k is null and v = (select v from t)",
		} {
			_, err := queryRows(i, src)
			subqueryRowsFailed(t, src, err)
			is.Equal(t, rowsState, stateOf(i), src)
		}
		// A write in a read-only transaction computes none and fails with SQLite's error of a write;
		// a select there still computes its subqueries.
		is.NotError(t, i.c.BeginReadOnly(t.Context()))
		for _, src := range []string{
			"update t set v = 0 where k = (select k from u where z = 2)",
			"delete from t where v = (select v from t) returning k",
		} {
			_, err := queryRows(i, src)
			se, ok := errors.AsType[*sqlerr.Error](err)
			is.True(t, ok, fmt.Sprint(src, ": ", err))
			is.Equal(t, sqlerr.CodeReadOnly, se.Code, src)
			is.True(t, !errors.Is(err, engine.ErrSubqueryRows), src)
		}
		const read = "select k from t where k = (select k from u where z = 2)"
		_, err := queryRows(i, read)
		subqueryRowsFailed(t, read, err)
		is.NotError(t, i.c.Rollback(t.Context()))
		is.Equal(t, rowsState, stateOf(i))
	})

	t.Run("should run goqite's receive without its arithmetic on goqite's table, two in a row picking two messages, and none on an empty queue", func(t *testing.T) {
		p := newPair(t, newInstance(t, engine.Options{}), tally{})
		for _, src := range []string{goqiteTable, goqiteIndex} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
		}
		receive := "update goqite set timeout = ?, received = ? where queue = ? and id = (select id from goqite where queue = ? and ? >= timeout and received < ? order by priority desc, created, id limit 1) returning id, body, received"
		now, later := "2026-11-24T12:00:00.000Z", "2026-11-24T12:01:00.000Z"
		args := []any{later, int64(1), "default", "default", now, int64(3)}
		is.Equal(t, "", p.step(stmttest.Call{Src: receive, Args: args, Query: true, Supported: true}))
		is.Equal(t, 0, len(p.last.rows))
		send := "insert into goqite (id, created, updated, queue, body, timeout, received, priority) values (?, ?, ?, ?, ?, ?, 0, ?)"
		// m_2 and m_3 have the highest priority, and m_3 the earlier time; m_4 ties with m_3 on both,
		// and comes after it by its id, which ends the ORDER BY, as goqite's own ORDER BY does not.
		for _, m := range []struct {
			id, created string
			priority    int64
		}{{"m_1", "2026-11-24T11:50:00.000Z", 0}, {"m_2", "2026-11-24T11:52:00.000Z", 1}, {"m_3", "2026-11-24T11:51:00.000Z", 1}, {"m_4", "2026-11-24T11:51:00.000Z", 1}, {"o_1", "2026-11-24T11:40:00.000Z", 5}} {
			queue := "default"
			if m.id == "o_1" {
				queue = "other"
			}
			is.Equal(t, "", p.step(stmttest.Call{Src: send, Args: []any{m.id, m.created, m.created, queue, []byte("body " + m.id), now, m.priority}, Supported: true}))
		}
		var received []string
		for range 5 {
			is.Equal(t, "", p.step(stmttest.Call{Src: receive, Args: args, Query: true, Supported: true}))
			received = append(received, strings.Join(p.last.rows, " "))
		}
		is.EqualSlice(t, []string{`"m_3",x'626f6479206d5f33',1`, `"m_4",x'626f6479206d5f34',1`, `"m_2",x'626f6479206d5f32',1`, `"m_1",x'626f6479206d5f31',1`, ""}, received)
		is.Equal(t, p.o.state(t), p.i.state())
	})

	t.Run("should give SQLite's 1 for EXISTS whose subquery finds a row and 0 for one that finds none, in the select list and the WHERE, with and without FROM", func(t *testing.T) {
		w := newSelectListTrio(t, 0)
		for _, src := range []string{
			"select exists (select * from e)",
			"select exists (select * from u)",
			"select exists (select k from u where x = 'z')",
			"select exists (select k, x from u where x = 'b') as e",
			"select exists (select * from migrations)",
			"select exists (select * from t where i is null), exists (select * from t where i > 100)",
			"select exists (select * from u), exists (select * from e), exists (select * from u where k = 2)",
			"select k, exists (select * from u where x = 'a') from t",
			"select k, exists (select * from e) as none, s from t where k < 3",
			"select k, exists (select * from u where k = 1), exists (select * from u where k = 9), exists (select * from u where k = 2) from t",
			"select exists (select * from u) from e",
			"select k from t where exists (select * from u)",
			"select k from t where exists (select * from e)",
			"select k from t where exists (select * from u where x = 'b') and k > 2",
			"select k from t where k > 2 and exists (select * from u where x = 'z')",
			"select k from t where exists (select * from u) and exists (select * from e)",
			"select k from t where k = (select k from u where x = 'b') and exists (select * from u where k = 1)",
			"select k from t where exists (select * from u where k = 1) and k = (select k from u where x = 'b')",
			"select k from t where i > 0 and exists (select * from t where s is null)",
			"select k from t where k is null and exists (select * from u)",
			// The select list of the subquery is not computed: of every kind, and one that would fail.
			"select exists (select 1, 'a', null, x'00', k + 1, lower(x), x || 'y' from u)",
			"select exists (select 9223372036854775807 + k from u), exists (select -(-9223372036854775807 - 1 - k) from u)",
			// ORDER BY and LIMIT of the subquery.
			"select exists (select * from u order by k desc limit 1), exists (select * from u order by k limit 0), exists (select * from e order by k limit 2)",
			"select k from t where exists (select k from u order by x, k limit 0)",
		} {
			w.same(false, src)
		}
		w.same(true, "select k, exists (select * from u where k = 2) as e from t order by e, k desc")
		w.same(true, "select * from t where exists (select * from u) order by k desc limit 2")
		w.same(false, "select exists (select * from migrations)")
		// The arguments of the subquery in the order of the text, before and after it, also with a
		// scalar subquery in the WHERE.
		for _, args := range [][]any{{"b", int64(2)}, {"z", int64(0)}, {nil, int64(9)}} {
			w.same(false, "select k, exists (select * from u where x = ?) from t where k > ?", args...)
			w.same(false, "select k from t where k > ? and exists (select * from u where x = ?)", args[1], args[0])
		}
		for _, args := range [][]any{{"a", int64(5), "b"}, {"b", int64(5), "z"}, {"z", int64(1), "a"}} {
			w.same(false, "select exists (select * from u where x = ?) as e, k from t where k < ? and k = (select k from u where x = ?)", args...)
			w.same(false, "select k from t where k = (select k from u where x = ?) and k < ? and exists (select * from u where x = ?)", args...)
		}
		w.same(false, "select exists (select k / ? from u), exists (select * from u order by k limit ?), exists (select * from u order by k limit ?)", int64(0), int64(0), int64(1))
	})

	t.Run("should give SQLite's errors of the names of EXISTS, in its order, and refuse a correlated name", func(t *testing.T) {
		w := newSelectListTrio(t, 0)
		for _, src := range []string{
			"select exists (select * from nope)",
			"select k from t where exists (select * from nope)",
			"select exists (select * from nope) from nope2",
			"select k from nope where exists (select * from nope2)",
			"select nope, exists (select * from nope2) from t",
			"select exists (select * from nope2), nope from t",
			"select exists (select nope from u)",
			"select exists (select k, nope from u)",
			"select exists (select nope + 1, nope2 from u)",
			"select exists (select lower(nope), nope2 from u)",
			"select exists (select nope is null, nope2 from u)",
			"select exists (select * from u where nope = 1)",
			"select exists (select nope from u where nope2 = 1)",
			"select exists (select * from u order by nope)",
			"select exists (select nope from u order by nope2 limit 1)",
			"select nope, exists (select nope2 from u) from t",
			"select exists (select nope2 from u), nope from t",
			"select k from t where nope = 1 and exists (select nope2 from u)",
			"select k from t where exists (select nope2 from u) and nope = 1",
			"select k from t where lower(nope) = 'a' and exists (select nope2 from u)",
			"select k from t where nope is null and exists (select nope2 from u)",
			// With a pending column, SQLite aborts on non-call/non-IS operators in EXISTS, while bare
			// columns, calls, and IS NULL overwrite pending.
			"select k from t where nope is null and exists (select nope2 + 1 from u)",
			"select k from t where nope is null and exists (select nope2 = 1 from u)",
			"select k from t where nope is null and exists (select nope2 || 'a' from u)",
			"select k from t where nope is null and exists (select -nope2 from u)",
			"select k from t where nope is null and exists (select lower(nope2 || 'a') from u)",
			"select k from t where nope is null and exists (select lower(nope2) from u)",
			"select k from t where nope is null and exists (select nope2 is null from u)",
			"select k from t where nope is null and exists (select lower(nope2) is null from u)",
			"select k from t where nope is null and exists (select lower(x), nope2 from u)",
			"select k from t where nope is null and exists (select k, nope2 from u)",
			"select k from t where nope is null and exists (select 1, nope2 from u)",
			"select k from t where nope is null and exists (select nope2 + 1 from u limit 1)",
			"select k from t where lower(nope) = 'a' and exists (select nope2 + 1 from u)",
			"select k from t where exists (select * from u where nope = 1) order by nope2",
			// An alias of the select list is no name in its subqueries.
			"select 1 as n, exists (select * from u where x = n) from t",
			"select exists (select * from u where x = n), 1 as n",
			// SQLite's `no tables specified` of a select without FROM gives way to a `no such table` of
			// its subqueries, which it finds after it.
			"select *, exists (select * from nope)",
			"select exists (select * from nope), *",
			"select *, exists (select * from u where nope = 1)",
		} {
			w.same(false, src)
		}
		// SQLite's limit of 2,000 result columns holds for the select of EXISTS too, a * counting as the
		// columns of its table, once it has found its table, and before the tables of the subqueries
		// after it and any name.
		many := strings.Repeat("1, ", 2000) + "1"
		stars := strings.Repeat("*, ", 1000) + "*"
		for _, src := range []string{
			"select exists (select " + many + " from u)",
			"select exists (select " + stars + " from u)",
			"select k from t where exists (select " + many + " from u)",
			"select k, exists (select " + many + " from u) from t",
			"delete from t where exists (select " + many + " from u)",
			// With a pending column in UPDATE/DELETE, SQLite confirms the table exists and returns the
			// pending column without checking the column limit of EXISTS.
			"delete from t where nope is null and exists (select " + many + " from u)",
			"update t set i = 1 where nope is null and exists (select " + many + " from u)",
			"delete from t where nope is null and exists (select " + many + " from nope2)",
			"update t set i = 1 where nope is null and exists (select " + many + " from nope2)",
			"delete from t where nope is null and exists (select * from nope2)",
			"delete from t where nope is null and exists (select nope2 from u)",
			"select *, exists (select " + many + " from u)",
			"select *, exists (select " + many + " from u), exists (select * from nope)",
			"select exists (select " + many + " from u), *",
			"select exists (select " + many + " from u), exists (select * from nope)",
			"select exists (select * from nope), exists (select " + many + " from u)",
			"select nope, exists (select " + many + " from u) from t",
			"select exists (select " + many + " from nope)",
			"select exists (select " + strings.Repeat("1, ", 1999) + "1 from u)",
			"select exists (select " + strings.Repeat("*, ", 999) + "* from u)",
		} {
			w.same(false, src)
		}
		w.refused("correlated subquery", "s)", "select exists (select * from u where x = s) from t")
		w.refused("correlated subquery", "s from u", "select exists (select s from u) from t")
		w.refused("correlated subquery", "s || 'x' from u", "select exists (select s || 'x' from u) from t")
		w.refused("correlated subquery", "s)", "select k from t where exists (select * from u where x = s)")
		w.refused("correlated subquery", "i limit", "select k from t where exists (select * from u order by i limit 1)")
		w.refused("correlated subquery", "n)", "select s as n from t where exists (select * from u where x = n)")
		// The first correlated name in the text, of the select list before the WHERE.
		w.refused("correlated subquery", "s)", "select exists (select * from u where x = s) from t where exists (select * from u where x = r)")
		// Under ValueFirst, the left expression's correlated column comes before the right column.
		w.refused("correlated subquery", "i + 1", "select k from t where exists (select * from u where i + 1 = r)")
		w.refused("correlated subquery", "i + 1", "select k from t where k = (select k from u where i + 1 = r)")
		w.refused("correlated subquery", "i + 1", "select k from t where exists (select * from u where i + 1 = i)")
		w.refused("correlated subquery", "s ||", "select k from t where exists (select * from u where s || 'a' = s)")
	})

	t.Run("should refuse a value of EXISTS of another type than its column, and its LIMIT, before any value is computed, and give SQLite's errors of lengths", func(t *testing.T) {
		w := newSelectListTrio(t, 0)
		for _, c := range []struct {
			src  string
			args []any
			want string
		}{
			{"select exists (select * from u where x = 1)", nil, "s4ql: not supported: an integer literal compared with the column u.x of type TEXT"},
			{"select 9223372036854775807 + k, exists (select * from u where x = ?) from t", []any{int64(1)}, "s4ql: not supported: argument 1, which is an integer, compared with the column u.x of type TEXT"},
			{"select k from t where exists (select * from u where k = 'a')", nil, "s4ql: not supported: a string literal compared with the column u.k of type INT"},
			{"select exists (select * from u limit ?)", []any{"x"}, "s4ql: not supported: argument 1, which is text, for LIMIT, which takes an integer from 0"},
			{"select exists (select * from u limit -1)", nil, "s4ql: not supported: negative LIMIT (at offset 37)"},
			// The LIMIT of EXISTS is under an order that cannot tie, as the LIMIT of any subquery.
			{"select exists (select * from u limit 1)", nil, "s4ql: not supported: LIMIT without ORDER BY; add an ORDER BY that holds the columns of a unique key of u, such as its primary key k (at offset 37)"},
			{"select exists (select * from u order by x limit 1)", nil, "s4ql: not supported: LIMIT under an ORDER BY that can tie; add the columns of a unique key of u to the ORDER BY, such as its primary key k (at offset 48)"},
			{"select exists (select x + 1 from u)", nil, "s4ql: not supported: column of type TEXT in arithmetic (at offset 22)"},
			{"select exists (select ? + 1 from u)", []any{"x"}, "s4ql: not supported: argument 1 in arithmetic, which is text (at offset 22)"},
			{"select exists (select k = 'x' from u)", nil, "s4ql: not supported: an integer compared with text (at offset 22)"},
			// The select list of the statement before its WHERE.
			{"select exists (select * from u where x = 1) from t where exists (select * from u where k = 'a')", nil, "s4ql: not supported: an integer literal compared with the column u.x of type TEXT"},
			// The refusal of a later result column comes before EXISTS is computed, which would fail with
			// a division by zero on the row of u of k 1, with and without FROM.
			{"select exists (select * from u where 10 / (k - 1) > 0), 1 = 1.0", nil, "s4ql: not supported: an integer compared with a real (at offset 56)"},
			{"select exists (select * from u where 10 / (k - 1) > 0), k = 1.0 from t", nil, "s4ql: not supported: an integer compared with a real (at offset 56)"},
		} {
			is.Equal(t, "", w.o.run(t, c.src, oracleArgs(c.args)...).err, c.src)
			for _, i := range []*instance{w.byKey, w.all} {
				got := i.queryValues(c.src, values(c.args))
				is.Equal(t, "not supported", got.err, c.src)
				is.Equal(t, c.want, got.message, c.src)
			}
		}
		w = newSelectListTrio(t, 1000)
		long := strings.Repeat("a", 1001)
		for _, c := range []struct {
			src  string
			args []any
		}{
			{src: "select exists (select '" + long + "' from u)"},
			{src: "select exists (select * from u where x = '" + long + "')"},
			{src: "select exists (select * from u where x = ?)", args: []any{long}},
			{src: "select exists (select ? from u)", args: []any{long}},
			{src: "select exists (select ? || 'x' from u)", args: []any{long[:1000]}},
			{src: "select k from t where exists (select * from u where x = ?)", args: []any{long}},
			{src: "select exists (select * from u) as " + long},
		} {
			w.same(false, c.src, c.args...)
		}
	})

	t.Run("should compute EXISTS once, before the first row, and evaluate the conditions of its rows in scan order up to the first that passes", func(t *testing.T) {
		w := newSelectListTrio(t, 0)
		for _, i := range []*instance{w.byKey, w.all} {
			// The row of k 1 passes, and the row of k 2, which divides by zero, is not read.
			for _, src := range []string{
				"select exists (select * from u where 10 / (2 - k) > 0)",
				"select k, exists (select * from u where 10 / (2 - k) > 0) from t where k = 1",
				"select k from t where exists (select * from u where 10 / (2 - k) > 0) and k = 1",
			} {
				given, err := givenRows(t, i, src)
				is.NotError(t, err, src)
				is.Equal(t, 1, len(given), src)
			}
			// The row of k 1 divides by zero before any row passes, and fails the statement before its
			// first row.
			for _, src := range []string{
				"select exists (select * from u where 10 / (k - 1) > 0)",
				"select k, exists (select * from u where 10 / (k - 1) > 0) from t",
				"select k from t where exists (select * from u where 10 / (k - 1) > 0)",
				"select exists (select * from u), exists (select * from u where 10 / (k - 1) > 0) from t",
				// Once before the first row, also where no row of the statement passes its WHERE.
				"select exists (select * from u where 10 / (k - 1) > 0) from t where k > 9",
				"select exists (select * from u where 10 / (k - 1) > 0) from e",
			} {
				given, err := givenRows(t, i, src)
				is.True(t, errors.Is(err, expr.ErrEvaluation), fmt.Sprint(src, err))
				is.Equal(t, 0, len(given), src)
			}
		}
	})

	t.Run("should compute every subquery once, scalar or of EXISTS, in the order of the text, before any row, and none with LIMIT 0 or for a write in a read-only transaction", func(t *testing.T) {
		w := newSelectListTrio(t, 0)
		state := stateOf(w.byKey)
		// Both subqueries fail on the row of u of k 1, the one of `10 /` with a division by zero and the
		// one of `9223372036854775807 +` with an overflow, so the error tells which was computed first.
		const division, overflow = "(select * from u where 10 / (k - 1) > 0)", "(select k from u where 9223372036854775807 + k > 0)"
		// failing is EXISTS that fails, and empty EXISTS that gives 0.
		const failing, empty = "exists " + division, "exists (select * from u where k > 9)"
		const overflowing = "exists (select * from u where 9223372036854775807 + k > 0)"
		for _, i := range []*instance{w.byKey, w.all} {
			for _, c := range []struct{ src, want string }{
				// The order of the text across kinds, the select list before the WHERE, in a select, an
				// update, and a delete.
				{"select " + failing + " from t where k = " + overflow, "division by zero"},
				{"select " + overflowing + " from t where " + failing, "overflow"},
				{"select k from t where k = " + overflow + " and " + failing, "overflow"},
				{"select k from t where " + failing + " and k = " + overflow, "division by zero"},
				{"select " + failing + ", " + overflowing, "division by zero"},
				{"update t set i = 1 where k = " + overflow + " and " + failing, "overflow"},
				{"update t set i = 1 where " + failing + " and k = " + overflow, "division by zero"},
				{"delete from t where k = " + overflow + " and " + failing + " returning k", "overflow"},
				{"delete from t where " + failing + " and k = " + overflow, "division by zero"},
				// The expressions without a column of the WHERE come before every subquery, also before an
				// EXISTS of the select list.
				{"select " + failing + " from t where k = 9223372036854775807 + 1", "overflow"},
				{"select " + failing + " from t where " + failing + " and i = 9223372036854775807 + 1", "overflow"},
				// An EXISTS that gives 0 does not stop the subqueries after it.
				{"select k from t where " + empty + " and k = " + overflow, "overflow"},
				{"select k from t where " + empty + " and " + failing, "division by zero"},
				{"select " + failing + " from t where " + empty, "division by zero"},
				{"update t set i = 1 where " + empty + " and k = " + overflow, "overflow"},
				{"delete from t where " + empty + " and " + failing, "division by zero"},
				// Beside another condition that can never be true: a comparison with NULL, as a literal and
				// as an argument, and a test for NULL of the primary key.
				{"select k from t where k = null and k = " + overflow, "overflow"},
				{"select k from t where k is null and " + failing, "division by zero"},
				{"select " + failing + " from t where k = null", "division by zero"},
				{"select k from t where s = ? and i = " + overflow, "overflow"},
				{"update t set i = 1 where k is null and k = " + overflow, "overflow"},
				{"update t set i = 1 where k = ? and " + failing, "division by zero"},
				{"delete from t where k = null and " + failing, "division by zero"},
				{"delete from t where k is null and k = " + overflow + " returning k", "overflow"},
			} {
				var args []*s4qlpb.Value
				if strings.Contains(c.src, "?") {
					args = values([]any{nil})
				}
				given, err := givenRows(t, i, c.src, args...)
				is.True(t, errors.Is(err, expr.ErrEvaluation) && strings.Contains(fmt.Sprint(err), c.want), fmt.Sprint(c.src, ": ", err))
				is.Equal(t, 0, len(given), c.src)
				is.Equal(t, state, stateOf(i), c.src)
			}
			// With LIMIT 0, as a literal and as an argument, a select computes none.
			for _, c := range []struct {
				src  string
				args []any
			}{
				{src: "select " + failing + " from t order by k limit 0"},
				{src: "select k from t where k = " + overflow + " and " + failing + " order by k limit 0"},
				{src: "select " + failing + " from t where " + failing + " order by k limit ?", args: []any{int64(0)}},
			} {
				given, err := givenRows(t, i, c.src, values(c.args)...)
				is.NotError(t, err, c.src)
				is.Equal(t, 0, len(given), c.src)
			}
			// A write in a read-only transaction computes none and fails with SQLite's error of a write; a
			// select there computes its subqueries.
			is.NotError(t, i.c.BeginReadOnly(t.Context()))
			for _, src := range []string{
				"update t set i = 1 where " + failing + " and k = " + overflow,
				"delete from t where k = " + overflow + " and " + failing + " returning k",
			} {
				_, err := givenRows(t, i, src)
				se, ok := errors.AsType[*sqlerr.Error](err)
				is.True(t, ok, fmt.Sprint(src, ": ", err))
				is.Equal(t, sqlerr.CodeReadOnly, se.Code, src)
			}
			read := "select k from t where " + failing
			_, err := givenRows(t, i, read)
			is.True(t, errors.Is(err, expr.ErrDivisionByZero), fmt.Sprint(read, ": ", err))
			is.NotError(t, i.c.Rollback(t.Context()))
			is.Equal(t, state, stateOf(i))
		}

		// The same against SQLite, with SQLite's own error of a value that is too long: `hex(x)` of the
		// row of u of k 3, which a subquery reaches after the rows of k 1 and 2.
		w = newSelectListTrio(t, 1000)
		w.exec("insert into u values (3, '" + strings.Repeat("a", 600) + "')")
		const long, longScalar = "exists (select * from u where hex(x) = '')", "(select k from u where hex(x) = '')"
		// SQLite fails too, and the engines give its error.
		for _, src := range []string{
			"select k from t where k = null and " + long,
			"select k from t where " + long + " and i = null",
			"select k from t where k = 99 and " + long,
			"select k from t where s = null and i = " + longScalar,
			"delete from t where " + empty + " and k = " + longScalar + " returning k",
			"delete from t where " + empty + " and i = " + longScalar + " returning k",
			"update t set s = 'z' where " + empty + " and k = " + longScalar + " returning k",
			"delete from t where s = null and i = " + longScalar + " returning k",
		} {
			w.same(false, src)
		}
		// SQLite gives rows or no rows, as its plan does not reach the text, and the engines, which
		// compute every subquery, give the error: SQLite's answer or an error.
		for _, src := range []string{
			"select " + long + " from t where " + empty,
			"select k from t where k is null and " + long,
			"select k from t where " + long + " and k is null",
			"select k from t where " + empty + " and " + long,
			"select k from t where " + empty + " and k = " + longScalar,
			"delete from t where k = 99 and " + long + " returning k",
			"delete from t where " + empty + " and s = (select x from u where hex(x) = '') returning k",
			"update t set s = 'z' where " + empty + " and s = (select x from u where hex(x) = '') returning k",
		} {
			is.Equal(t, "", w.o.run(t, src).err, src)
			for _, i := range []*instance{w.byKey, w.all} {
				is.Equal(t, tooBig, i.queryValues(src, nil).err, src)
			}
		}
		// SQLite reaches the text that is too long first, and the engines the overflow of the scalar
		// subquery before it in the text: the evaluation error of s4ql's own, in its order.
		const first = "select k from t where k = " + overflow + " and " + long
		is.Equal(t, tooBig, w.o.run(t, first).err)
		for _, i := range []*instance{w.byKey, w.all} {
			_, err := givenRows(t, i, first)
			is.True(t, errors.Is(err, expr.ErrOverflow), fmt.Sprint(first, ": ", err))
			is.Equal(t, w.o.state(t), i.state())
		}
		// An EXISTS that gives 0 is a condition that is never true, computed before the access, so the
		// statement reads no row by the rules, and a condition before it in the text, which would divide
		// by zero on the row of t of k 1, is evaluated on none, as in SQLite. The engine that reads every
		// row evaluates it.
		for _, src := range []string{
			"select k from t where 10 / (k - 1) > 0 and " + empty,
			"delete from t where 10 / (k - 1) > 0 and " + empty + " returning k",
			"update t set s = 'z' where 10 / (k - 1) > 0 and " + empty + " returning k",
		} {
			want := w.o.run(t, src)
			is.Equal(t, "", want.err, src)
			is.Equal(t, want.String(), w.byKey.queryValues(src, nil).String(), src)
			_, err := givenRows(t, w.all, src)
			is.True(t, errors.Is(err, expr.ErrDivisionByZero), fmt.Sprint(src, ": ", err))
		}
	})

	t.Run("should run EXISTS in an update and a delete as SQLite does, and in a transaction on its state", func(t *testing.T) {
		for _, commit := range []bool{true, false} {
			w := newSelectListTrio(t, 0)
			instances := []*instance{w.byKey, w.all}
			// run src with args on SQLite and on both engines, a query or a write that gives rows through
			// Query, and anything else through Exec, and require SQLite's answer.
			run := func(src string, args ...any) {
				t.Helper()
				if strings.HasPrefix(src, "select") || strings.Contains(src, "returning") {
					w.same(false, src, args...)
					return
				}
				want := w.o.run(t, src, oracleArgs(args)...)
				want.columns, want.rows = "", nil
				for _, i := range instances {
					is.Equal(t, want.String(), i.execValues(src, values(args)).String(), src)
				}
			}
			for _, c := range []struct {
				src  string
				args []any
			}{
				{src: "update t set i = 5 where exists (select * from u where x = 'a')"},
				{src: "update t set i = 6 where k > 2 and exists (select * from e)"},
				{src: "update t set i = 7 where exists (select * from t where k = 4) and k < 3"},
				{src: "update t set i = i + 1 where exists (select * from u where x = ?) returning k, i", args: []any{"b"}},
				{src: "update t set i = ? where k = ? and exists (select * from u where k = ?)", args: []any{int64(9), int64(4), int64(2)}},
				{src: "delete from t where exists (select * from u where x = 'z') and k = 1"},
				{src: "delete from t where k = (select k from u where x = 'b') and exists (select * from u)"},
				{src: "delete from t where exists (select * from u where k = 1) and k = 5 returning *"},
				{src: "select * from t"},
				{src: "update t set s = 'x' where exists (select * from nope)"},
				{src: "delete from t where nope = 1 and exists (select * from nope2)"},
				{src: "delete from t where exists (select nope from u)"},
			} {
				run(c.src, c.args...)
			}
			for _, i := range instances {
				is.NotError(t, i.c.Begin(t.Context()))
			}
			for _, src := range oracleBegin(false) {
				is.Equal(t, "", w.o.run(t, src).err, src)
			}
			// The subqueries read the changes of the transaction before them.
			for _, src := range []string{
				"select exists (select * from e), exists (select * from u where k = 2)",
				"insert into e values (1, 'a')",
				"delete from u where k = 2",
				"select exists (select * from e), exists (select * from u where k = 2)",
				"select k from t where exists (select * from e)",
				"delete from u where exists (select * from u where x = 'a')",
				"select k, exists (select * from u) from t",
				"update t set i = 0 where exists (select * from u)",
				"update e set s = 'b' where exists (select * from e where s = 'a')",
				// The subquery reads the rows as they were before the statement changes any.
				"delete from t where exists (select * from t where k = 1)",
				"update e set s = 'c' where exists (select * from e where s = 'b')",
				"select * from t",
				"select * from e",
			} {
				run(src)
			}
			for _, i := range instances {
				if commit {
					is.NotError(t, i.c.Commit(t.Context()))
				} else {
					is.NotError(t, i.c.Rollback(t.Context()))
				}
			}
			for _, src := range oracleEnd(false, commit) {
				is.Equal(t, "", w.o.run(t, src).err, src)
			}
			for _, src := range []string{"select exists (select * from e), exists (select * from u)", "select * from t", "select * from u", "select * from e"} {
				run(src)
			}
			is.Equal(t, w.byKey.state(), w.all.state())
		}
	})
}

// subqueried reports whether s is a select, an update, or a delete with a scalar subquery and no
// EXISTS or aggregate scalar subquery, whose subqueries a [subqueryCall] knows. EXISTS gives 1 or 0
// and an aggregate scalar subquery is judged by [listedStatement], and either may read any number of
// rows.
func subqueried(s stmt.Statement) bool {
	return subqueriesIn(s) != nil && !hasExists(s) && !hasAggregateSubquery(s)
}

// hasExists reports whether s is a select, an update, or a delete with EXISTS, in its select list or
// its WHERE.
func hasExists(s stmt.Statement) bool {
	var where []stmt.Condition
	switch s := s.(type) {
	case *stmt.Select:
		if slices.ContainsFunc(s.Results, func(r stmt.ResultColumn) bool { return r.Value.Expression.Kind == stmt.ExprExists }) {
			return true
		}
		where = s.Where
	case *stmt.Update:
		where = s.Where
	case *stmt.Delete:
		where = s.Where
	}
	return slices.ContainsFunc(where, func(c stmt.Condition) bool { return c.Operator == stmt.OpExists })
}

// subqueryCall is what a [pair] knows of the scalar subqueries of a call before it runs, from SQLite
// on the state before it: for each subquery, the rows that it finds, as [subqueryFound] gives them.
//
// By the rule of the roadmap, a subquery used as a value gives NULL where it finds no row, the value
// of its row where it finds one, and fails with s4ql's [engine.ErrSubqueryRows] where it finds two or
// more, after its LIMIT, where SQLite gives the value of the first of them by its plan. A LIMIT is
// under an ORDER BY that cannot tie, so which rows it keeps is decided. So the value that an instance
// computes for a subquery must be the one that SQLite finds, as [subqueryCall.check] says, and the
// error of a subquery must be at the first that finds two rows or more, as [subqueryCall.rowsError]
// says. Where the instance computed the values, SQLite runs the statement with each subquery replaced
// by a parameter bound to its value, as [subqueryCall.flatten] gives it, so that the comparisons of
// the rows of a select with ORDER BY or LIMIT read a statement without a subquery.
type subqueryCall struct {
	src   string
	s     stmt.Statement
	subs  []stmt.Select
	args  []any
	found []subqueryRows
	// none reports whether the engine computes none of the subqueries, as [computesNone] says.
	none bool
}

// subqueryRows that SQLite finds for a subquery: whether they are known, as they are where SQLite
// runs the subquery and s4ql refuses it neither for its names nor for its LIMIT, and the texts of the
// values of the rows that it finds, after its LIMIT, as [oracle.run] writes values, up to the second,
// which fails it.
type subqueryRows struct {
	known  bool
	values []string
}

// subqueriesOf the call c of the pair, on SQLite's state before it: what [subqueryCall] says, or nil
// for a call without a subquery, with another number of arguments than parameters, or with an
// argument that no column holds.
func (p *pair) subqueriesOf(c stmttest.Call) *subqueryCall {
	t := p.t
	t.Helper()
	s, err := stmt.Check(c.Src)
	if err != nil || s == nil || !subqueried(s) {
		return nil
	}
	// An argument with a name is given to the engine by its value, as the driver would refuse it first.
	if len(c.Args) != s.Parameters() || slices.ContainsFunc(unnamed(c.Args), func(a any) bool { return refusal(a) != "" }) {
		return nil
	}
	return newSubqueryCall(t, p.o, c.Src, s, oracleArgs(c.Args))
}

// newSubqueryCall of the statement s of the text src, with a scalar subquery, with the arguments args
// as SQLite binds them, one for each parameter, on the database of o: what [subqueryCall] says.
func newSubqueryCall(t testing.TB, o *oracle, src string, s stmt.Statement, args []any) *subqueryCall {
	t.Helper()
	sc := &subqueryCall{src: src, s: s, subs: subqueriesIn(s), args: args, none: computesNone(s, args)}
	for _, q := range sc.subs {
		sc.found = append(sc.found, subqueryFound(t, o, src, q, args))
	}
	return sc
}

// computesNone reports whether the engine computes no subquery of the select, the update, or the
// delete s, with the arguments args as SQLite binds them: a select of LIMIT 0. Any other statement
// computes every subquery, in the order of the text, before any of its own rows, whatever its other
// conditions. A write in a read-only transaction computes none too, but it fails before it computes
// anything, so no statement that succeeds or fails on a subquery is one.
func computesNone(s stmt.Statement, args []any) bool {
	sel, ok := s.(*stmt.Select)
	return ok && sel.Limited() && stmttest.BoundValue(sel.Limit, args) == int64(0)
}

// subqueriesIn the select, the update, or the delete s.
func subqueriesIn(s stmt.Statement) []stmt.Select {
	switch s := s.(type) {
	case *stmt.Select:
		return s.Subqueries
	case *stmt.Update:
		return s.Subqueries
	case *stmt.Delete:
		return s.Subqueries
	}
	return nil
}

// subqueryFound of the subquery q of the statement of the text src, with the arguments args of the
// statement, on the database of o: the rows that it finds, after its LIMIT, in the order of its ORDER
// BY; none known for a subquery whose table SQLite does not have, of `*` of more than one column,
// with a name that its table does not have, with an argument of LIMIT that s4ql refuses, or that
// SQLite refuses alone. A subquery with ORDER BY is sorted by SQLite without the lowered length
// limit.
func subqueryFound(t testing.TB, o *oracle, src string, q stmt.Select, args []any) subqueryRows {
	t.Helper()
	_, columns := o.columns(t, q.Table.Value)
	if columns == nil {
		return subqueryRows{}
	}
	if q.HasAggregate() {
		var names []stmt.Name
		for _, r := range q.Results {
			names = append(names, expressionColumns(r.Value.Expression)...)
		}
		for _, c := range q.Where {
			names = append(names, conditionColumns(c)...)
		}
		if slices.ContainsFunc(names, func(n stmt.Name) bool { return stmttest.ColumnOf(columns, n) < 0 }) {
			return subqueryRows{}
		}
		text, bound := stmttest.SelectText(&stmt.Select{Table: q.Table, Results: q.Results, Where: q.Where}, args, "")
		rows := o.unlimited(t, text, bound...)
		if rows.err != "" || len(rows.rows) != 1 {
			return subqueryRows{}
		}
		return subqueryRows{known: true, values: []string{splitValues(t, rows.rows[0])[0]}}
	}
	if q.Columns == nil && len(columns) != 1 {
		return subqueryRows{}
	}
	result := q.Columns
	if result == nil {
		result = []stmt.Name{{Value: columns[0].Name}}
	}
	names := slices.Clone(result)
	for _, c := range q.Where {
		names = append(names, conditionColumns(c)...)
	}
	for _, c := range q.OrderBy {
		names = append(names, c.Name)
	}
	if slices.ContainsFunc(names, func(n stmt.Name) bool { return stmttest.ColumnOf(columns, n) < 0 }) || limitRule(&q, args) != "" {
		return subqueryRows{}
	}
	var bound []any
	for _, p := range parametersIn(q) {
		bound = append(bound, args[p-1])
	}
	// Both selects below sort a subquery with ORDER BY, and SQLite refuses a sort under the lowered
	// length limit for the record of what it sorts of a row, which s4ql answers: the known difference
	// of slice 13, as for a select, see [pair.sortTooBig]. So they run without the limit then, unless
	// a literal or an argument of the subquery is longer than the limit, which s4ql refuses.
	long := func(v any) bool { return o.limit > 0 && byteLength(v) > o.limit }
	// The values of the conditions, and the elements of IN, which s4ql measures as it measures a value.
	var valueTerms []stmt.Term
	for _, c := range q.Where {
		valueTerms = append(append(valueTerms, c.Value), c.List...)
	}
	longLiteral := slices.ContainsFunc(valueTerms, func(v stmt.Term) bool { return long(v.Value) })
	run := o.run
	if q.OrderBy != nil && !long(q.Limit.Value) && !slices.ContainsFunc(bound, long) && !longLiteral {
		run = o.unlimited
	}
	alone := run(t, src[q.Span.Start:q.Span.End], bound...)
	constantTooLong := slices.ContainsFunc(valueTerms, func(v stmt.Term) bool {
		e := v.Expression
		if e.Kind != stmt.ExprConcat && e.Kind != stmt.ExprCall || e.PerRow() {
			return false
		}
		text, textArgs := stmttest.ExpressionText(e, args)
		return o.run(t, "select "+text, textArgs...).err == tooBig
	})
	if alone.err == tooBig && q.OrderBy == nil && !constantTooLong && !long(q.Limit.Value) && !slices.ContainsFunc(bound, long) && !longLiteral {
		// A text with a column of the subquery that is too long for a row that SQLite reads before it
		// finds its first row, which an engine that reads by another path may not read: its rows are
		// those that SQLite gives without the limit. A text without a column that is too long fails on
		// any row that reaches it, and so by every path.
		run = o.unlimited
		alone = run(t, src[q.Span.Start:q.Span.End], bound...)
	}
	if alone.err != "" {
		// SQLite refuses the subquery, as for a value of another type than its column, which s4ql
		// refuses, and SQLite may not.
		return subqueryRows{}
	}
	// The LIMIT, which s4ql takes only as an integer that is not negative, or none.
	limit := int64(-1)
	if q.Limited() {
		if n, ok := stmttest.BoundValue(q.Limit, args).(int64); ok && n >= 0 {
			limit = n
		}
	}
	list, orderBy := slices.Clone(result), ""
	for i, c := range q.OrderBy {
		list = append(list, c.Name)
		if i == 0 {
			orderBy += " order by "
		} else {
			orderBy += ", "
		}
		orderBy += stmttest.Quote(c.Name.Value)
		if c.Descending {
			orderBy += " desc"
		}
	}
	text, bound := stmttest.SelectText(&stmt.Select{Table: q.Table, Columns: list, Where: q.Where}, args, orderBy)
	rows := run(t, text, bound...)
	if rows.err == tooBig {
		// A literal of the subquery that is longer than the length limit, which SQLite turns into NULL
		// for a blob in the text, and refuses as an argument here, and s4ql refuses before it computes
		// a value.
		return subqueryRows{}
	}
	if rows.err != "" {
		t.Fatalf("%q: SQLite gives %v for %q", src, rows.err, text)
	}
	// The subquery stops at its second row, and so does what is known of it.
	found := rows.rows[:min(len(rows.rows), 2)]
	if limit >= 0 && int64(len(found)) > limit {
		found = found[:limit]
	}
	r := subqueryRows{known: true}
	for _, row := range found {
		r.values = append(r.values, splitValues(t, row)[0])
	}
	return r
}

// value that the subquery of r gives: NULL as [oracle.run] writes it for none of its rows, and the
// value of its one row; and whether it finds two rows or more, which fail it.
func (r subqueryRows) value() (string, bool) {
	switch len(r.values) {
	case 0:
		return "null", false
	case 1:
		return r.values[0], false
	}
	return "", true
}

func TestSubqueryFound(t *testing.T) {
	// As in TestPair_sortTooBig, SQLite refuses `select b from l order by c` under a limit of 1,000
	// bytes for the record of what it sorts of the row of the long text, the known difference of
	// slice 13, and s4ql gives the row.
	long := strings.Repeat("x", 990)
	newSetUp := func(t *testing.T, rows ...string) *pair {
		t.Helper()
		p := newPair(t, newInstanceLimited(t, engine.Options{}, nil, 1000), tally{})
		for _, src := range append([]string{"create table l (k int primary key, a text, b text, c real, d real) strict, without rowid"}, rows...) {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
		}
		return p
	}
	foundOf := func(t *testing.T, p *pair, src string, args ...any) subqueryRows {
		t.Helper()
		s, err := stmt.Check(src)
		is.NotError(t, err)
		return subqueryFound(t, p.o, src, subqueriesIn(s)[0], args)
	}

	t.Run("should give no row, one row, and two rows of the WHERE, after the LIMIT in the order of the ORDER BY, and stop at the second", func(t *testing.T) {
		p := newSetUp(t, "insert into l values (1, 'p', 'one', 1.0, 5.0)", "insert into l values (2, 'q', 'two', 2.0, 5.0)", "insert into l values (3, 'q', 'three', 3.0, 5.0)")
		for _, c := range []struct {
			src    string
			args   []any
			values []string
			value  string
			many   bool
		}{
			{"select k from l where b = (select b from l where a = 'r')", nil, nil, "null", false},
			{"select k from l where b = (select b from l where a = 'p')", nil, []string{`"one"`}, `"one"`, false},
			{"select k from l where b = (select b from l where a = 'q')", nil, []string{`"two"`, `"three"`}, "", true},
			{"select k from l where b = (select b from l)", nil, []string{`"one"`, `"two"`}, "", true},
			{"select k from l where b = (select b from l order by c desc limit 1)", nil, []string{`"three"`}, `"three"`, false},
			{"select k from l where b = (select b from l order by c desc limit ?)", []any{int64(2)}, []string{`"three"`, `"two"`}, "", true},
			{"select k from l where b = (select b from l where a = 'q' order by k limit 5)", nil, []string{`"two"`, `"three"`}, "", true},
			{"select k from l where b = (select b from l order by k limit 0)", nil, nil, "null", false},
		} {
			r := foundOf(t, p, c.src, c.args...)
			is.True(t, r.known, c.src)
			is.EqualSlice(t, c.values, r.values, c.src)
			value, many := r.value()
			is.Equal(t, c.value, value, c.src)
			is.Equal(t, c.many, many, c.src)
		}
	})

	t.Run("should take the row of a sorted subquery that SQLite refuses under the lowered length limit from SQLite without the limit", func(t *testing.T) {
		// Sequence 25196 of TestDifferential met it in goqite's receive.
		p := newSetUp(t, "insert into l values (1, '', '"+long+"', 4.0, 5.0)")
		is.Equal(t, tooBig, p.o.run(t, "select b from l order by c, k limit 1").err)

		src := "update l set a = 'y' where b = (select b from l order by c, k limit 1) returning k"
		is.EqualSlice(t, []string{strconv.Quote(long)}, foundOf(t, p, src).values)

		is.Equal(t, "", p.step(stmttest.Call{Src: src, Query: true, Supported: true}), src)
		is.Equal(t, "", p.last.err)
		is.Equal(t, p.o.state(t), p.i.state())
	})

	t.Run("should take the row from SQLite without the limit where only the sort of every row is too big", func(t *testing.T) {
		// SQLite's sort for LIMIT 1 builds no record of a row that sorts after the first, so the subquery
		// alone succeeds, and the sort of every row does not.
		p := newSetUp(t, "insert into l values (1, '', 'short', 1.0, 5.0)", "insert into l values (2, '', '"+long+"', 4.0, 5.0)")
		is.Equal(t, "", p.o.run(t, "select b from l order by c, k limit 1").err)
		is.Equal(t, tooBig, p.o.run(t, "select b, c from l order by c").err)

		src := "update l set a = 'y' where b = (select b from l order by c, k limit 1) returning k"
		is.EqualSlice(t, []string{`"short"`}, foundOf(t, p, src).values)
		is.Equal(t, "", p.step(stmttest.Call{Src: src, Query: true, Supported: true}), src)
		is.Equal(t, p.o.state(t), p.i.state())
	})

	t.Run("should know no rows of a sorted subquery with a literal or an argument longer than the limit, which s4ql refuses", func(t *testing.T) {
		p := newSetUp(t, "insert into l values (1, '', 'short', 1.0, 5.0)")
		longer := strings.Repeat("z", 1200)
		for _, c := range []struct {
			src  string
			args []any
		}{
			{"select k from l where b = (select b from l where a < '" + longer + "' order by c, k limit 1)", nil},
			{"select k from l where b = (select b from l where a < ? order by c, k limit 1)", []any{longer}},
		} {
			r := foundOf(t, p, c.src, c.args...)
			is.True(t, !r.known, c.src)
			is.Equal(t, 0, len(r.values), c.src)
		}
	})
}

// parametersIn the subquery q: the numbers of its parameters, in the order of the text.
func parametersIn(q stmt.Select) []int {
	var ps []int
	for _, c := range q.Where {
		ps = append(ps, conditionParameters(c)...)
	}
	if q.Limit.Parameter > 0 {
		ps = append(ps, q.Limit.Parameter)
	}
	return ps
}

// splitValues of a row as [oracle.run] writes it: the text of each value.
func splitValues(t testing.TB, row string) []string {
	t.Helper()
	var values []string
	for row != "" {
		var value string
		if row[0] == '"' {
			quoted, err := strconv.QuotedPrefix(row)
			is.NotError(t, err, row)
			value = quoted
		} else {
			value, _, _ = strings.Cut(row, ",")
		}
		values, row = append(values, value), strings.TrimPrefix(row[len(value):], ",")
	}
	return values
}

// check the values that an instance of the engine, who, computed for the call: each must be the one
// that SQLite finds for its subquery, NULL for no row and the value of its one row, and no subquery
// may find two rows or more, which fail it. It counts with count what the values reach, and gives
// what differs, or "".
func (sc *subqueryCall) check(t testing.TB, who string, computed []*s4qlpb.Value, count func(string)) string {
	t.Helper()
	if computed == nil {
		return ""
	}
	if sc == nil || len(computed) != len(sc.subs) {
		return fmt.Sprintf("%v computed %v subqueries of a call whose subqueries SQLite does not run", who, len(computed))
	}
	for j, v := range computed {
		text := valueText(t, v)
		found := sc.found[j]
		want, many := found.value()
		switch {
		case !found.known:
			return fmt.Sprintf("%q with %#v: %v gives the subquery %v the value %v, and SQLite does not run it, or s4ql refuses it", sc.src, sc.args, who, j+1, text)
		case many:
			return fmt.Sprintf("%q with %#v: %v gives the subquery %v the value %v, and SQLite finds the rows %v for it, so that it fails with %q", sc.src, sc.args, who, j+1, text, found.values, engine.ErrSubqueryRows)
		case text != want:
			return fmt.Sprintf("%q with %#v: %v gives the subquery %v the value %v, and SQLite %v", sc.src, sc.args, who, j+1, text, want)
		case len(found.values) == 0:
			count("subquery whose value was NULL")
		default:
			count("subquery whose value was that of its one row")
		}
	}
	return ""
}

// excusedSubqueryRows is the kind of a call whose subquery found a second row, which s4ql fails with
// [engine.ErrSubqueryRows], where SQLite gives the value of the first, and which is not run in SQLite.
const excusedSubqueryRows = "subquery that found a second row, which s4ql fails"

// subqueryRowsOf reports whether the answer a of the engine is its error of a subquery that found a
// second row.
func subqueryRowsOf(a answer) bool {
	return a.eval != nil && a.eval.Kind == stmttest.ErrSubqueryRows
}

// rowsError judges an error of the engine for the call, a subquery that found a second row, at the
// offset of the opening parenthesis of a subquery: by the rule of [subqueryCall], it must be at the
// first subquery that finds two rows or more, in the order of the conditions, in which the engine
// computes them, and the subqueries before it must be known. It gives what is wrong with it, or "".
func (sc *subqueryCall) rowsError(offset int) string {
	if sc == nil {
		return "is of a call whose subqueries SQLite does not run"
	}
	if sc.none {
		return "is of a select of LIMIT 0, which computes no subquery"
	}
	_, where := tableWhere(sc.s)
	for _, c := range where {
		q := c.Value.Subquery
		if q == 0 {
			continue
		}
		found := sc.found[q-1]
		if !found.known {
			return fmt.Sprintf("comes after subquery %v, which SQLite does not run, or s4ql refuses", q)
		}
		if _, many := found.value(); !many {
			continue
		}
		if c.Value.Span.Start != offset {
			return fmt.Sprintf("is not at subquery %v, at offset %v, the first that finds more than one row, %v", q, c.Value.Span.Start, found.values)
		}
		return ""
	}
	return "is of a call whose subqueries each find one row or none"
}

// flatten the call with the values of its subqueries: the text of its statement with each subquery
// replaced by a parameter, and the arguments of the parameters of that text, in the order of the
// text, with the value of each subquery in its place.
func (sc *subqueryCall) flatten(values []*s4qlpb.Value) (string, []any) {
	var terms []stmt.Term
	switch s := sc.s.(type) {
	case *stmt.Select:
		terms = append(append(conditionTerms(s.Join.On), conditionTerms(s.Where)...), s.Limit)
	case *stmt.Update:
		for _, a := range s.Set {
			terms = append(terms, a.Value)
		}
		terms = append(terms, conditionTerms(s.Where)...)
	case *stmt.Delete:
		terms = conditionTerms(s.Where)
	}
	src := sc.src
	var args []any
	for i := len(terms) - 1; i >= 0; i-- {
		switch term := terms[i]; {
		case term.Subquery > 0:
			src = src[:term.Span.Start] + "?" + src[term.Span.End:]
			args = append(args, goValue(values[term.Subquery-1]))
		default:
			// The parameters of the term, an arithmetic expression among them, in the order of the text,
			// which args holds reversed until the end.
			ps := termParameters(term)
			for j := len(ps) - 1; j >= 0; j-- {
				args = append(args, sc.args[ps[j]-1])
			}
		}
	}
	slices.Reverse(args)
	return src, args
}

// goValue of a value of the engine, as SQLite binds it.
func goValue(v *s4qlpb.Value) any {
	switch v.WhichKind() {
	case s4qlpb.Value_Integer_case:
		return v.GetInteger()
	case s4qlpb.Value_Real_case:
		return v.GetReal()
	case s4qlpb.Value_Text_case:
		return v.GetText()
	case s4qlpb.Value_Blob_case:
		return v.GetBlob()
	}
	return nil
}

// wideRule of the select, the update, or the delete s with scalar subqueries, which SQLite does not
// prepare, with the error err: s4ql's refusal of the second of two subqueries of `*` of more than one
// column of an update or a delete, whose error SQLite gives for one that its plan chooses, or "".
func wideRule(t testing.TB, o *oracle, s stmt.Statement, err *sqlite.Error) string {
	t.Helper()
	if _, isSelect := s.(*stmt.Select); isSelect || err.Message != "row value misused" && !strings.HasPrefix(err.Message, "sub-select returns ") {
		return ""
	}
	_, where := tableWhere(s)
	subs := subqueriesIn(s)
	var wide []stmt.Term
	for _, c := range where {
		if q := c.Value.Subquery; q > 0 && c.Operator != stmt.OpExists && !subs[q-1].HasAggregate() && len(subs[q-1].GroupBy) == 0 {
			if _, columns := o.columns(t, subs[q-1].Table.Value); subs[q-1].Columns == nil && len(columns) > 1 {
				wide = append(wide, c.Value)
			}
		}
	}
	if len(wide) < 2 {
		return ""
	}
	return fmt.Sprintf("s4ql: not supported: second subquery of * of more than one column (at offset %v)", wide[1].Span.Start)
}

// subqueryRule of the select, the update, or the delete s of the text src, with scalar subqueries,
// with the arguments args as SQLite binds them, on the database of o: s4ql's "not supported", or "",
// in the order in which the engine checks them. For a statement that SQLite does not prepare, it is
// the refusal of two subqueries of `*` of more than one column of an update or a delete, whose error
// SQLite gives for one that its plan chooses, and otherwise "". For one that SQLite prepares, it is
// the refusal of the first correlated name, as the engine looks the names up; then for an update the
// rule of its SET, as [stmttest.UpdateRule] gives it, but in a read-only transaction, where SQLite
// refuses the write first; and then, condition by condition in the order of the text, the rule of the
// type of a value as [stmttest.WhereRule] gives it, and for a subquery the rule of its conditions on
// its table, of its argument of LIMIT, as [limitRule] gives it, and of the type of its column, which
// must be the type of the column that it is compared with, INT and INTEGER being one; and then for a
// select the rule of its LIMIT, then the rule of the order under each LIMIT, as [orderRule] gives it,
// also in a read-only transaction. Every refusal comes before the engine computes a subquery or reads
// a row, so none depends on the values of the subqueries.
func subqueryRule(t testing.TB, o *oracle, src string, s stmt.Statement, args []any, readOnly bool) string {
	t.Helper()
	if len(args) != s.Parameters() {
		return ""
	}
	table, where := tableWhere(s)
	subs := subqueriesIn(s)
	if err := o.prepare(t, src); err != nil {
		return wideRule(t, o, s, err)
	}
	name, columns := o.columns(t, table.Value)
	if rule := correlatedRule(t, o, where, subs); rule != "" {
		return rule
	}
	if u, ok := s.(*stmt.Update); ok && !readOnly {
		set := &stmt.Update{Table: u.Table, Set: u.Set}
		if rule := stmttest.UpdateRule(name, columns, set, args[:set.Parameters()]); rule != "" {
			return rule
		}
	}
	for _, c := range where {
		q := c.Value.Subquery
		if q == 0 {
			if rule := stmttest.WhereRule(name, columns, []stmt.Condition{c}, args); rule != "" {
				return rule
			}
			continue
		}
		sub := subs[q-1]
		innerName, inner := o.columns(t, sub.Table.Value)
		if rule := stmttest.WhereRule(innerName, inner, sub.Where, args); rule != "" {
			return rule
		}
		if rule := limitRule(&sub, args); rule != "" {
			return rule
		}
		position := 0
		if sub.Columns != nil {
			position = stmttest.ColumnOf(inner, sub.Columns[0])
		}
		in, out := inner[position], columns[stmttest.ColumnOf(columns, c.Column)]
		if storageClass(in.Type) != storageClass(out.Type) {
			return fmt.Sprintf("s4ql: not supported: subquery %v, of the column %v.%v of type %v, compared with the column %v.%v of type %v", q, innerName, in.Name, in.Type, name, out.Name, out.Type)
		}
	}
	if sel, ok := s.(*stmt.Select); ok {
		if rule := limitRule(sel, args); rule != "" {
			return rule
		}
	}
	return orderRule(t, o, s)
}

// correlatedRule of the conditions where of a statement that SQLite prepares, whose subqueries are
// subs, on the database of o: s4ql's refusal of the first name of a subquery, in the order in which
// the engine looks them up, that the table of the subquery does not have, which SQLite takes from the
// table of the statement, since it prepares the statement; or "".
func correlatedRule(t testing.TB, o *oracle, where []stmt.Condition, subs []stmt.Select) string {
	t.Helper()
	for _, c := range where {
		q := c.Value.Subquery
		if q == 0 || subs[q-1].HasAggregate() || len(subs[q-1].GroupBy) > 0 {
			continue
		}
		_, inner := o.columns(t, subs[q-1].Table.Value)
		var names []stmt.Name
		names = append(names, subs[q-1].Columns...)
		for _, c := range subs[q-1].Where {
			names = append(names, conditionColumns(c)...)
		}
		for _, c := range subs[q-1].OrderBy {
			names = append(names, c.Name)
		}
		for _, n := range names {
			if stmttest.ColumnOf(inner, n) < 0 {
				return fmt.Sprintf("s4ql: not supported: correlated subquery (at offset %v)", n.Offset)
			}
		}
	}
	return ""
}

// subqueryTerms of the subqueries of the statement s: the values of their conditions and their
// LIMIT, in the order of the text.
func subqueryTerms(s stmt.Statement) []stmt.Term {
	var terms []stmt.Term
	for _, q := range subqueriesIn(s) {
		for _, c := range q.Where {
			terms = append(append(terms, c.Value), c.List...)
		}
		terms = append(terms, q.Limit)
	}
	return terms
}

// storageClass of the declared type of a column of a STRICT table: the kind of its values, which is
// one for INT and INTEGER.
func storageClass(typ string) string {
	if typ == "INT" {
		return "INTEGER"
	}
	return typ
}

// reachSubquery counts what the call c of a statement with scalar subqueries, whose answer of the
// engine is got, reaches of slice 15, on SQLite's state before it, as the pair knows it from
// [pair.subqueriesOf] and the values that the instance computed: by the kind of the statement and its
// outcome, how it ran, with RETURNING, with two subqueries, a text that ran before, and the refusals
// of s4ql; for a select that gave rows, its own LIMIT, by literal or ? and by 1 or more, which the
// engine must not take for one that gives no row; for a statement that succeeded, each comparison by
// its operator and side, the table of
// each subquery, its `*`, its LIMIT, where its parameters are, and whether an index serves it, as the
// model chooses; for each subquery whose value the instance computed, the rows that it finds, by
// whether the ORDER BY of its LIMIT decides the one of several and with NULL first, by the kind of
// the statement; an update or a delete whose subquery reads what it changes; and goqite's receive.
func (p *pair) reachSubquery(c stmttest.Call, got answer) {
	t, o, sc := p.t, p.o, p.sub
	t.Helper()
	count := p.count
	kind := map[string]string{"*stmt.Select": "select", "*stmt.Update": "update", "*stmt.Delete": "delete"}[fmt.Sprintf("%T", sc.s)]
	outcome := "ok"
	switch {
	case got.err == "not supported":
		outcome = "not supported"
		for _, refusal := range []string{"correlated subquery", "second subquery of * of more than one column", "for LIMIT", "compared with the column", "LIMIT without ORDER BY", "LIMIT under an ORDER BY that can tie"} {
			if strings.Contains(got.message, refusal) {
				count(kind + " with a subquery refused: " + refusal)
			}
		}
	case got.err != "":
		outcome = messageKind(got.err)
		for _, e := range []string{"row value misused", "sub-select returns"} {
			if strings.Contains(got.err, e) {
				count(kind + " with a subquery of * of more than one column: " + e)
			}
		}
	}
	how := map[bool]string{true: "through Query", false: "through Exec"}[c.Query]
	count(kind + " with a subquery " + how + " " + outcome)
	if p.inTx {
		// Again by the transaction that it ran in, whose state its subqueries read.
		count(kind + " with a subquery " + outcome + map[bool]string{true: " in a read-only transaction", false: " in a write transaction"}[p.readOnly])
	}
	if len(sc.subs) > 1 {
		count(kind + " with two subqueries " + outcome)
	}
	table, where := tableWhere(sc.s)
	returns := false
	switch s := sc.s.(type) {
	case *stmt.Update:
		returns = s.Returning.Present()
	case *stmt.Delete:
		returns = s.Returning.Present()
	}
	if returns {
		count(kind + " with a subquery and RETURNING " + how + " " + outcome)
	}
	if p.ran[c.Src] {
		count(kind + " with a subquery whose text ran before " + outcome)
	}
	p.ran[c.Src] = true
	if receive, _ := receiveOf(t, o, sc.s, sc.subs); receive >= 0 {
		changed := map[bool]string{true: ", no row found", false: ", rows changed"}[p.i.changes == 0]
		count("goqite's receive " + how + " " + outcome + map[bool]string{true: changed}[got.err == ""])
	}
	if got.err != "" {
		return
	}
	if s, ok := sc.s.(*stmt.Select); ok && s.Limited() && len(got.rows) > 0 {
		// A select with a LIMIT of its own that gave rows, so that its subqueries were computed: by
		// whether the LIMIT is a literal or a ?, and whether it is 1 or more.
		limited := func(n any, by string) {
			count(fmt.Sprint("select with a subquery and a LIMIT by ", by, " of ", map[bool]string{true: "1", false: "more than 1"}[n == any(int64(1))], " that gave rows"))
		}
		if s.Limit.Parameter > 0 {
			limited(sc.args[s.Limit.Parameter-1], "an argument")
		} else if i, ok := s.Limit.Value.(stmt.Integer); ok {
			limited(int64(i), "a literal")
		}
	}
	// Each comparison with a subquery, and where the parameters are.
	params := 0
	for i, w := range where {
		if w.Value.Parameter > 0 {
			params++
		}
		if w.Value.Subquery == 0 {
			continue
		}
		op := w.Operator
		if w.ValueFirst {
			op = op.Swapped()
		}
		count(fmt.Sprint("subquery ", map[bool]string{true: "on the left of ", false: "on the right of "}[w.ValueFirst], op, " in a ", kind))
		q := sc.subs[w.Value.Subquery-1]
		if params > 0 || slices.ContainsFunc(where[:i], func(c stmt.Condition) bool {
			return c.Value.Subquery > 0 && len(parametersIn(sc.subs[c.Value.Subquery-1])) > 0
		}) {
			count("subquery with a parameter before it")
		}
		if len(parametersIn(q)) > 0 {
			count("subquery with a parameter in it")
		}
		if slices.ContainsFunc(where[i+1:], func(c stmt.Condition) bool { return c.Value.Parameter > 0 }) {
			count("subquery with a parameter after it")
		}
	}
	for j, q := range sc.subs {
		count(map[bool]string{true: "subquery of the table of the statement in a ", false: "subquery of another table in a "}[q.Table.Fold() == table.Fold()] + kind)
		if q.Columns == nil {
			count("subquery of * of one column")
		}
		zero := q.Limit.Value == stmt.Value(stmt.Integer(0)) || q.Limit.Parameter > 0 && sc.args[q.Limit.Parameter-1] == any(int64(0))
		switch {
		case zero:
			count("subquery with LIMIT 0")
		case q.Limit.Parameter > 0:
			count("subquery with LIMIT ?")
		case q.Limited() && q.Limit.Value != stmt.Value(stmt.Integer(1)):
			count("subquery with a LIMIT above 1")
		}
		if !sc.found[j].known || p.computed == nil {
			continue
		}
		name, columns := o.columns(t, q.Table.Value)
		_, indexes := o.tableIndexes(t, name, columns)
		// The subquery as a select of its own with LIMIT 1, whose parameters are numbered from 1.
		inner := q
		inner.Limit = stmt.Term{Value: stmt.Integer(1)}
		inner.Where = slices.Clone(q.Where)
		var innerArgs []any
		for i, c := range inner.Where {
			if c.Value.Parameter > 0 {
				innerArgs = append(innerArgs, sc.args[c.Value.Parameter-1])
				inner.Where[i].Value.Parameter = len(innerArgs)
			}
		}
		if a, ok := stmttest.ChosenAccess(columns, indexes, &inner, innerArgs); ok && a.Index != "" {
			count(map[bool]string{true: "subquery whose order an index delivers", false: "subquery that an index serves"}[a.Delivered])
		}
		// The rows that the WHERE of the subquery finds, and how the ORDER BY of its LIMIT decides the
		// one that it gives; it finds several only under a LIMIT of 1, since a second row fails it.
		text, bound := stmttest.SelectText(&stmt.Select{Table: q.Table, Where: q.Where}, sc.args, "")
		rows := len(o.run(t, text, bound...).rows)
		value := valueText(t, p.computed[j])
		switch {
		case zero:
		case rows == 0:
			count("subquery that finds no row in a " + kind)
		case rows == 1:
			count("subquery that finds one row in a " + kind)
		default:
			count("subquery whose ORDER BY decides the first of several rows in a " + kind)
			if value == "null" {
				count("subquery whose ORDER BY puts NULL first of several rows")
			}
		}
		if value == "null" && rows > 0 && !zero {
			count("subquery whose value was the NULL of a row")
		}
	}
	if kind == "select" {
		return
	}
	// An update or a delete whose subquery reads its own table, and a column of it that the statement
	// changes, so that a subquery that saw the changes of its statement would give another value.
	for _, q := range sc.subs {
		if q.Table.Fold() != table.Fold() || p.i.changes == 0 {
			continue
		}
		changed := kind == "delete"
		if u, ok := sc.s.(*stmt.Update); ok {
			read := slices.Clone(q.Columns)
			for _, c := range q.Where {
				read = append(read, c.Column)
			}
			for _, c := range q.OrderBy {
				read = append(read, c.Name)
			}
			changed = slices.ContainsFunc(u.Set, func(a stmt.Assignment) bool {
				return q.Columns == nil || slices.ContainsFunc(read, func(n stmt.Name) bool { return n.Fold() == a.Column.Fold() })
			})
		}
		if changed {
			count(fmt.Sprint(kind, " whose subquery reads what it changes, of ", map[bool]string{true: "one row", false: "several rows"}[p.i.changes == 1]))
		}
	}
	// goqite's receive, which changes the one row of the message that it gives.
	if receive, pinned := receiveOf(t, o, sc.s, sc.subs); receive >= 0 && p.i.changes == 1 {
		count(fmt.Sprint("goqite's receive: an update with RETURNING of the row whose key a subquery of its own table gives, with ", map[bool]string{true: "a pin of another column", false: "no other pin"}[pinned]))
	}
}

// receiveOf reports whether s, with the subqueries subs, is goqite's receive on the database of
// o: an update with RETURNING whose WHERE has the key = a subquery of its own table with an ORDER BY
// of two columns or more and a LIMIT of 1 or of a ?, with the number of that subquery from 0, or -1;
// and whether it also pins another column with =, as goqite's queue = ?.
func receiveOf(t testing.TB, o *oracle, s stmt.Statement, subs []stmt.Select) (receive int, pinned bool) {
	t.Helper()
	receive = -1
	u, ok := s.(*stmt.Update)
	if !ok || !u.Returning.Present() {
		return -1, false
	}
	_, columns := o.columns(t, u.Table.Value)
	for _, w := range u.Where {
		position := stmttest.ColumnOf(columns, w.Column)
		switch {
		case position < 0 || w.Operator != stmt.OpEqual:
		case columns[position].PrimaryKey && w.Value.Subquery > 0:
			q := subs[w.Value.Subquery-1]
			if q.Table.Fold() == u.Table.Fold() && len(q.OrderBy) > 1 && (q.Limit.Value == stmt.Value(stmt.Integer(1)) || q.Limit.Parameter > 0) {
				receive = w.Value.Subquery - 1
			}
		case !columns[position].PrimaryKey && w.Value.Subquery == 0:
			pinned = true
		}
	}
	return receive, pinned
}
