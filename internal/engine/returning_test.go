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
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sim"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
	"maragu.dev/s4ql/internal/store/simstore"
)

// returningSetUp is the table of the tests of RETURNING: a column of each type, NULL in all but the
// key and s, a default on s and on d, and an index on s.
var returningSetUp = []string{
	"create table t (k int primary key, i integer, r real, s text not null default 'x', b blob, d int default 7) strict, without rowid",
	"create index ts on t (s)",
}

// returningCall is a statement of [returningCalls], with the arguments of its parameters, which runs
// through Exec if exec, and through Query otherwise.
type returningCall struct {
	src  string
	args []any
	exec bool
}

// returningMemories are the sizes up to which the rows of a RETURNING stay in memory that put them
// always and never in the database of a spool.
var returningMemories = []int64{0, math.MaxInt64}

// call of the statement for [pair.step].
func (c returningCall) call() stmttest.Call {
	return stmttest.Call{Src: c.src, Args: c.args, Query: !c.exec, Supported: true}
}

// returningCalls are statements with RETURNING of each kind, in their order, which the tests run
// against SQLite.
var returningCalls = []returningCall{
	// An insert of every column, of the columns that the list names with the defaults of the others,
	// of NULL, of -0.0, by arguments, and of each type.
	{src: "insert into t (k, i, r, s, b, d) values (1, 10, 1.5, 'a', x'01', 3) returning *"},
	{src: "insert into t (k) values (2) returning k, d, s, k"},
	{src: "insert into t (k, i, r, b) values (3, null, null, null) returning *"},
	{src: "insert into t (k, r) values (4, -0.0) returning r, K"},
	{src: "insert into t (k, i, r, s, b) values (?, ?, ?, ?, ?) returning *", args: []any{int64(5), int64(-9223372036854775808), math.Copysign(0, -1), "é", []byte{}}},
	{src: "insert into t values (?, ?, ?, ?, ?, ?) returning b, i", args: []any{int64(6), nil, 2.5, "b", []byte{0, 1}, nil}},
	{src: `insert into t (k, s) values (7, 'c') returning "d", S`},
	{src: "insert into t (k) values (8) returning d", exec: true},
	// The failures of an insert: a key that exists, NULL in the key, NULL in a column that takes none,
	// a value of another type, and a column of RETURNING that the table does not have, after the
	// errors of the rest of the statement.
	{src: "insert into t (k) values (1) returning *"},
	{src: "insert into t (k) values (null) returning k"},
	{src: "insert into t (k, s) values (9, null) returning k"},
	{src: "insert into t (k, s) values (9, 1) returning k"},
	{src: "insert into t (k) values (9) returning nope"},
	{src: `insert into t (k) values (9) returning k, "nope"`},
	{src: "insert into t (nope) values (9) returning nope2"},
	{src: "insert into t (k, i) values (9) returning nope"},
	{src: "insert into nope (k) values (9) returning nope"},
	// An update of one row, of the key, of an indexed column, with the values that the row has, of
	// every row, of the rows of the index, and of no row.
	{src: "update t set s = 'y' where k = 1 returning *"},
	{src: "update t set s = 'y' where k = 1 returning s, k"},
	{src: "update t set k = 100 where k = 1 returning k, s"},
	{src: "update t set k = ? where k = ? returning *", args: []any{int64(1), int64(100)}},
	{src: "update t set s = 'z' where s = 'x' returning k, s"},
	{src: "update t set r = 0.5 returning k, r"},
	{src: "update t set r = -0.0, i = null where k >= 2 returning r, i, r"},
	{src: "update t set b = ? where s > ? returning *", args: []any{[]byte{9}, "b"}},
	{src: "update t set d = 1 where k > 1000 returning *"},
	{src: "update t set d = 1 where k is null returning k"},
	{src: "update t set d = 2 where d = 7 returning k", exec: true},
	// The failures of an update: a key that another row has, NULL in a column that takes none, a value
	// of another type, and a column of RETURNING that the table does not have, after those of SET and
	// of WHERE.
	{src: "update t set k = 2 where k = 1 returning k"},
	{src: "update t set k = 9 where k > 1 returning k"},
	{src: "update t set s = null where k = 1 returning k"},
	{src: "update t set s = 1 where k = 1 returning k"},
	{src: "update t set s = 'q' where k = 1 returning nope"},
	{src: "update t set nope = 'q' where k = 1 returning nope2"},
	{src: "update t set s = 'q' where nope = 1 returning nope2"},
	{src: "update t set s = 'q' where nope is null returning nope2"},
	// A delete of one row, of the rows of the index, of no row, and of every row.
	{src: "delete from t where k = ? returning *", args: []any{int64(6)}},
	{src: "delete from t where s = 'z' returning k, s, k"},
	{src: "delete from t where k = 1000 returning *"},
	{src: "delete from t where k = 3 returning k", exec: true},
	{src: "delete from t where nope = 1 returning k"},
	{src: "delete from t where k = 1 returning nope"},
	{src: "delete from t returning d, k"},
	{src: "delete from t returning *"},
}

func TestEngine_returningExpressions(t *testing.T) {
	// calls have more than columns in their RETURNING. They run in their order, after [returningSetUp].
	calls := []returningCall{
		// Each kind of expression, over the values that an insert writes, its defaults and -0.0 among them.
		{src: "insert into t (k, i, r, s, b, d) values (1, 10, 1.5, 'Ab', x'01', 3) returning k + 1, i * 2 - d, -i, r / 2.0, s || '!' || s, lower(s), hex(s), hex(b)"},
		{src: "insert into t (k) values (2) returning d + 1, s || 'y', i is null, s is not null, i + 1, b is null"},
		{src: "insert into t (k, r) values (3, -0.0) returning -r, r + 0.0, r * 1.0, r = 0.0, r"},
		{src: "insert into t (k, r) values (4, 5.0) returning r / 2.0, r + k, r"},
		{src: "insert into t (k, i) values (5, 7) returning k = 5, k <> 5, i < k, i >= 7, k in (1, 5), k not in (1, 5), i in (null, 1), null = k, 'x' = s, k in (d - 2, 9)"},
		{src: "insert into t (k, i) values (?, ?) returning ?, k + ?, s || ?, k = ?, ? is null", args: []any{int64(6), nil, "a", int64(3), "b", int64(6), nil}},
		{src: "insert into t (k) values (7) returning 1, 'a', null, x'0a', 1.5, -3, 1 + 2, 'a' || 'b', 1 = 1"},
		// Names: an alias, which no other result column sees, the text of an expression, * beside others, and
		// the name of the table before a column.
		{src: "insert into t (k) values (8) returning k as a, k + 1 as \"b c\", k + 1, k+1 , k /* c */ + 1, *, s as k"},
		{src: "insert into t (k) values (9) returning *, k, *"},
		{src: "insert into t (k) values (10) returning t.k, T.S, t.k + 1, \"t\".\"d\" as x"},
		{src: "insert into t (k) values (11) returning k as z, z"},
		{src: "insert into t (k) values (11) returning k + 1, u.k"},
		{src: "insert into t (k) values (11) returning t.nope"},
		{src: "insert into t (k) values (11) returning excluded.k"},
		{src: "insert into t (k) values (11) returning hex(nope) || s, nope2"},
		// Several rows, each with its own values, and an upsert, which gives the row as it is after it.
		{src: "insert into t (k, i) values (11, 1), (12, 2), (13, null) returning k * 10 + i, s || 'q'"},
		{src: "insert into t (k, i) values (11, 5), (14, 6) on conflict (k) do nothing returning i + 1, k"},
		{src: "insert into t (k, i) values (11, 5), (15, 6) on conflict (k) do update set i = excluded.i + 100 returning i - 1, k = 11"},
		{src: "insert into t (k, i) values (11, 5), (11, 6) on conflict (k) do update set i = i + excluded.i where i < 110 returning i, i * 2"},
		{src: "insert into t (k) values (11) on conflict (k) do nothing returning k + 1"},
		{src: "insert into t (k) values (16) returning k + 1", exec: true},
		// The errors of a write that come before those of its RETURNING, and after a row of it.
		{src: "insert into t (k) values (17), (1) returning k + 1"},
		{src: "insert into t (k, s) values (17, null) returning k + 1"},
		{src: "insert into t (k) values (null) returning k + 1"},
		// An aggregate, which RETURNING does not take, after every column that the table does not have.
		{src: "insert into t (k) values (17) returning count(*)"},
		{src: "insert into t (k) values (17) returning k, max(k) + 1"},
		{src: "insert into t (k) values (17) returning count(*), nope"},
		{src: "insert into t (k) values (17) returning 1 + count(*), count(k)"},
		{src: "insert into t (k) values (17) returning count(*) > hex(max(s))"},
		{src: "update t set s = 'q' where nope = 1 returning sum(k)"},
		{src: "delete from t returning min(k), *"},
		{src: "delete from t returning count(distinct k)"},
		{src: "delete from t returning k, count(distinct k) + 1, nope"},
		{src: "delete from t returning count(distinct k, i)"},
		// CASE and the functions that give one of their arguments, over the row as it is written or was, with an
		// operand that would fail in a row that does not take it.
		{src: "insert into t (k, i) values (17, 0), (18, null), (19, 4) returning k, coalesce(i, d, 0) as i, case when i = 0 then 0 else 10 / i end, case when i > 0 then 'a' else 'b' end"},
		{src: "insert into t (k, i, s) values (17, 1, ''), (20, 2, 'n') on conflict (k) do update set i = null returning ifnull(i, s), nullif(s, ''), iif(i is null, 'updated', 'new') as what, if(i = 2, k)"},
		{src: "insert into t (k, i) values (17, 1), (21, 2) on conflict (k) do nothing returning coalesce(i, 1 / (k - k)), case k when 21 then i when 1 / (k - 21) then 0 end"},
		{src: "update t set i = 0 where k in (18, 19) returning case when i = 0 then 0 else 10 / i end, case when i <> 0 and 10 / i = 1 then 1 end, coalesce(t.k, 1 / (1 - 1)), *"},
		{src: "update t set s = '' where k = 18 returning coalesce(nullif(s, ''), ?) || '!', case when k = ? then ? else r end", args: []any{"none", int64(18), "p"}},
		{src: "delete from t where k > 16 returning coalesce(i, 0.5), case when i = 0 then 'zero' when i is null then null else 10 / i end, count(*)"},
		{src: "delete from t where k > 16 returning coalesce(i, 0.5), case when i = 0 then 'zero' when i is null then null else 10 / i end"},
		// An update gives the values after it, of its key too, and a delete those of the row that it deletes.
		{src: "update t set i = i + 1, s = s || 'u' where k < 5 returning i, i + 1, s || '.', k"},
		{src: "update t set k = k + 100 where k = 1 returning k, k - 100, t.k"},
		{src: "update t set k = k - 100 where k > 100 returning k + 100 as old, *"},
		{src: "update t set i = null, r = -0.0 where k in (1, 2) returning i is null, r * 2.0, -r"},
		{src: "update t set d = ? where k > ? returning d * ?, k > ?", args: []any{int64(2), int64(9), int64(3), int64(12)}},
		{src: "update t set d = 5 where k > 1000 returning d + 1, 2"},
		{src: "update t set d = 5 returning k * 2", exec: true},
		{src: "delete from t where k = 2 returning k + 1, s || 'd', d"},
		{src: "delete from t where s = 'x' returning -k, d is null, lower(s) as l"},
		{src: "delete from t where k > 1000 returning k + 1"},
		{src: "delete from t returning *, k + 1, t.s || t.k is null"},
	}
	setUp := func(t *testing.T, i *instance) *pair {
		t.Helper()
		p := newPair(t, i, nil)
		for _, src := range returningSetUp {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
		}
		return p
	}

	t.Run("should give what SQLite gives for expressions, aliases, * beside others, and columns of the table by its name, with its names and its errors", func(t *testing.T) {
		for _, i := range []*instance{newInstance(t, engine.Options{}), newMemoryInstance(t)} {
			p := setUp(t, i)
			for range 3 {
				for _, c := range calls {
					if failure := p.step(c.call()); failure != "" {
						t.Fatal(failure)
					}
				}
			}
			is.Equal(t, p.o.state(t), i.state())
		}
	})

	t.Run("should do so in a transaction, and give the same table from the log", func(t *testing.T) {
		for _, commit := range []bool{true, false} {
			i := newInstance(t, engine.Options{})
			p := setUp(t, i)
			p.beginTx(false)
			for _, c := range calls[:len(calls)-1] {
				if failure := p.step(c.call()); failure != "" {
					t.Fatal(failure)
				}
			}
			p.endTx(commit)
			is.Equal(t, p.o.state(t), i.state())
			i.restart(true, engine.Options{})
			is.Equal(t, p.o.state(t), i.state())
		}
	})

	t.Run("should fail the statement with the error of an expression, give no row, and leave nothing of the statement, in a transaction too", func(t *testing.T) {
		overflow := func(op string) string { return "s4ql: integer overflow in " + op }
		for _, i := range []*instance{newInstance(t, engine.Options{}), newMemoryInstance(t)} {
			p := setUp(t, i)
			is.Equal(t, "", p.step(stmttest.Call{Src: "insert into t (k, i, s) values (1, 1, 'a'), (2, 9223372036854775807, 'b'), (3, 0, 'c')", Supported: true}))
			before := i.state()
			for _, c := range []struct {
				src, err string
				args     []any
				// at starts the part that fails, at its last place in src.
				at string
			}{
				// The second row fails, after the first is written.
				{"insert into t (k, i) values (8, 1), (9, 9223372036854775807) returning k, i + 1", overflow("+"), nil, "i + 1"},
				{"insert into t (k, i) values (8, 1), (1, 9223372036854775800) on conflict (k) do update set i = excluded.i returning i * 10", overflow("*"), nil, "i * 10"},
				{"update t set s = 'z' returning i + 1", overflow("+"), nil, "i + 1"},
				{"update t set i = i - 1 where i < 10 returning 10 / i", "s4ql: division by zero in /", nil, "10 /"},
				{"delete from t returning 10 / i", "s4ql: division by zero in /", nil, "10 /"},
				{"delete from t where k < 3 returning hex(s), -i - ?", overflow("-"), []any{int64(9)}, "-i"},
				{"delete from t returning r, randomblob(i - k)", "s4ql: length of randomblob that is NULL or below 1 in randomblob", nil, "randomblob"},
				{"update t set r = 1e308 where k = 1 returning r * 10.0", "s4ql: real result that is not finite in *", nil, "r *"},
				// Two errors in one row: the first in the order of the text.
				{"delete from t where k = 2 returning i + 1, k / (k - k)", "s4ql: integer overflow in +", nil, "i + 1"},
				{"delete from t where k = 2 returning k / (k - 2), i + 1", "s4ql: division by zero in /", nil, "k /"},
				// A part without a column, before any row and with none, and before a constraint.
				{"delete from t where k = 99 returning k, 1 / (1 - 1)", "s4ql: division by zero in /", nil, "1 / (1"},
				{"update t set s = 'z' where k = 99 returning k + (9223372036854775807 + ?)", overflow("+"), []any{int64(1)}, "9223"},
				{"insert into t (k) values (1) returning 1 / (1 - 1)", "s4ql: division by zero in /", nil, "1 / (1"},
				{"insert into t (k, s) values (9, null) returning 1 / (1 - 1)", "s4ql: division by zero in /", nil, "1 / (1"},
				{"insert into t (k) values (1) on conflict (k) do nothing returning 1 / (1 - 1)", "s4ql: division by zero in /", nil, "1 / (1"},
				// The error of a row comes before a constraint that a later row fails.
				{"insert into t (k) values (9), (1) returning k / (k - k)", "s4ql: division by zero in /", nil, "k /"},
				{"insert into t (k) values (9), (1) returning 1 / (k - 9)", "s4ql: division by zero in /", nil, "1 / (k"},
				// The operand of a CASE or a function that a row takes, and its part that every row computes, before any row.
				{"delete from t returning case when i <> 0 then 0 else 10 / i end", "s4ql: division by zero in /", nil, "10 /"},
				{"update t set i = null where k = 3 returning k, coalesce(i, 1 / (1 - 1))", "s4ql: division by zero in /", nil, "1 / (1"},
				{"insert into t (k) values (1) on conflict (k) do nothing returning case when k = 1 / (1 - 1) then k end", "s4ql: division by zero in /", nil, "1 / (1"},
				{"delete from t where k = 99 returning coalesce(1 / (1 - 1), k)", "s4ql: division by zero in /", nil, "1 / (1"},
			} {
				want := fmt.Sprintf("%v (at offset %v)", c.err, strings.LastIndex(c.src, c.at))
				for _, exec := range []bool{false, true} {
					run := i.queryValues
					if exec {
						run = i.execValues
					}
					got := run(c.src, values(c.args))
					is.Equal(t, evaluationError, got.err, c.src)
					is.Equal(t, want, got.message, c.src)
					is.Equal(t, 0, len(got.rows)+len(got.before), c.src)
					is.Equal(t, before, i.state(), c.src)

					// The transaction goes on after it, and keeps what it had.
					is.NotError(t, i.c.Begin(t.Context()))
					is.Equal(t, "", i.exec("insert into t (k) values (50)").err)
					is.Equal(t, want, run(c.src, values(c.args)).message, c.src)
					is.Equal(t, `["1" "2" "3" "50"]`, fmt.Sprintf("%q", i.query("select k from t order by k").rows), c.src)
					is.NotError(t, i.c.Rollback(t.Context()))
				}
			}
			// With the constraint first, it is the constraint that fails, and SQLite says so too.
			for _, src := range []string{"insert into t (k) values (1), (9) returning 1 / (k - 9)", "insert into t (k) values (1) returning k / (k - 1)", "insert into t (k, s) values (1, null) returning k / (k - 1)"} {
				is.Equal(t, "", p.step(stmttest.Call{Src: src, Query: true, Supported: true}), src)
			}
			// No row, no error of a part that has a column or a call.
			for _, src := range []string{"delete from t where k = 99 returning 1 / (k - k), randomblob(1 - 2)", "update t set k = 9 where k = 99 returning randomblob(1 - 1)", "delete from t where k = 99 returning case when k = 1 then 1 / (1 - 1) end, coalesce(1 / (1 - 1), 2)", "insert into t (k) values (1) on conflict (k) do nothing returning k / (k - k)"} {
				is.Equal(t, "", p.step(stmttest.Call{Src: src, Query: true, Supported: true}), src)
			}
			is.Equal(t, before, i.state())
			is.Equal(t, p.o.state(t), i.state())
		}
	})

	t.Run("should give SQLite's string or blob too big for a value longer than the limit, and leave nothing of the statement", func(t *testing.T) {
		long := strings.Repeat("a", 600)
		i := newInstanceLimited(t, engine.Options{}, nil, 1000)
		p := newPair(t, i, nil)
		p.o.lengthLimit(t, 1000)
		for _, src := range []string{"create table t (k int primary key, s text) strict, without rowid", "insert into t (k, s) values (1, 'a'), (2, '" + long + "')"} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
		}
		for _, src := range []string{
			"insert into t (k, s) values (3, 'b'), (4, '" + long + "') returning s || s",
			"insert into t (k, s) values (1, '" + long + "') on conflict (k) do update set s = excluded.s returning hex(s) as h",
			"update t set k = k + 10 returning s || s as d",
			"delete from t returning k, s || s",
			"delete from t where k = 2 returning randomblob(1001)",
			"delete from t where k = 2 returning k as " + strings.Repeat("n", 1001),
		} {
			is.Equal(t, tooBig, i.query(src).err, src)
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Query: true, Supported: true}), src)
			is.Equal(t, p.o.state(t), i.state(), src)
		}
		// A concatenation of arguments alone comes before any row, and inside a constant with a call or a
		// comparison with one, only with the first row.
		args := []any{long, long}
		for _, write := range []string{"delete from t where k = 99", "update t set k = 9 where k = 99", "insert into t (k) values (1) on conflict (k) do nothing", "insert into t (k) values (1)", "delete from t where k = 1"} {
			for _, list := range []string{"? || ?", "s || (? || ?)", "s = ? || ?", "k, lower(s) || lower('a') || (? || ?)", "lower(? || ?)", "'x' || lower(? || ?)", "lower('x') = ? || ?", "hex(x'00') || (? || ?)", "strftime(? || ?)", "s || lower(? || ?)", "k, lower(s) = lower(? || ?)", "lower('x') in ('y', ? || ?)",
				// SQLite puts a list of more than two constants in a table with the first row, and computes what
				// is left of IN where the row needs it.
				"s in ('a', ? || ?)", "s in ('a', 'b', ? || ?)", "s not in ('a', 'b', lower('c'), ? || ?)", "s in ('a', s, ? || ?)", "s in ('a', 'b', 'c' || (? || ?))",
				"s in ('a', 'b', lower('c') || (? || ?))", "s in ('a', 'b', lower(? || ?))", "(? || ?) in (s, 'b')", "s || (? || ?) in ('a', 'b')", "(? || ?) in ('a', 'b', 'c')", "k in (1, 2, k)",
				// One constant in the list makes the IN an equality.
				"s || (? || ?) in ('a')", "s || (? || ?) not in (lower('a'))", "lower(s || (? || ?)) in ('a' || 'b')", "s in (? || ?)", "s in (lower(? || ?))", "(? || ?) in (s)"} {
				src := write + " returning " + list
				args := args[:strings.Count(src, "?")]
				is.Equal(t, "", p.o.run(t, "savepoint before").err)
				want := p.o.run(t, src, args...).err
				is.Equal(t, "", p.o.run(t, "rollback to before").err)
				is.Equal(t, "", p.o.run(t, "release before").err)
				is.Equal(t, "", p.step(stmttest.Call{Src: src, Args: args, Query: true, Supported: true}), src)
				is.Equal(t, want, p.last.err, src)
				is.Equal(t, p.o.state(t), i.state(), src)
			}
		}
	})

	t.Run("should compute a constant that a CASE or a function takes for some rows only where a row takes it, also where SQLite computes it before any row", func(t *testing.T) {
		long := strings.Repeat("a", 600)
		i := newInstanceLimited(t, engine.Options{}, nil, 1000)
		p := newPair(t, i, nil)
		p.o.lengthLimit(t, 1000)
		for _, src := range []string{"create table t (k int primary key, s text) strict, without rowid", "insert into t (k, s) values (1, 'a'), (2, null)"} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
		}
		for _, c := range []struct {
			list string
			// taken by the row 2, and sqlite where SQLite gives the error whatever the rows.
			taken, sqlite bool
		}{
			{"ifnull(s, ? || ?)", true, false},
			{"case when s = 'a' then s else ? || ? end", true, false},
			{"case when k = 3 then ? || ? end", false, false},
			{"case when k = 3 and ? || ? = 'a' then 1 end", false, true},
			{"case s when null then ? || ? else 'b' end", false, false},
			{"iif(k = 3, s || (? || ?), 'b')", false, true},
			{"coalesce(k, lower(? || ?), 'b')", false, false},
			{"case when k = 3 then 1 when s = ? || ? then 2 end", true, true},
		} {
			for _, write := range []string{"delete from t where k = 99", "delete from t where k = 1", "update t set k = k + 0", "insert into t (k) values (2) on conflict (k) do nothing"} {
				src := write + " returning " + c.list
				is.Equal(t, "", p.o.run(t, "savepoint before").err)
				free := p.o.unlimited(t, src, long, long)
				is.Equal(t, "", p.o.run(t, "rollback to before").err)
				limited := p.o.run(t, src, long, long)
				is.Equal(t, "", p.o.run(t, "rollback to before").err)
				is.Equal(t, "", p.o.run(t, "release before").err)
				got := i.queryValues(src, values([]any{long, long}))
				if c.sqlite {
					is.Equal(t, tooBig, limited.err, src)
				}
				if c.taken && strings.HasPrefix(write, "update") || strings.HasPrefix(c.list, "case when k = 3 then 1") && strings.HasSuffix(write, "k = 1") {
					is.Equal(t, tooBig, got.err, src)
					continue
				}
				is.Equal(t, "", got.err, src)
				is.EqualSlice(t, free.rows, got.rows, src)
				if !c.sqlite {
					is.EqualSlice(t, free.rows, limited.rows, src)
				}
				if strings.HasPrefix(write, "delete from t where k = 1") {
					is.Equal(t, "", i.query("insert into t (k, s) values (1, 'a')").err)
				}
			}
		}
	})

	t.Run("should judge a constant of WHERE that SQLite computes later, and an argument that is too long before a refusal and before a part of the list", func(t *testing.T) {
		i := newInstanceLimited(t, engine.Options{}, nil, 1000)
		p := newPairWith(t, i, nil, engine.Options{})
		long, tooLong := strings.Repeat("a", 600), strings.Repeat("a", 1200)
		is.Equal(t, "", p.step(stmttest.Call{Src: "create table t (k int primary key, s text) strict, without rowid"}))
		is.Equal(t, "", p.step(stmttest.Call{Src: "insert into t (k, s) values (1, ?)", Args: []any{long}}))
		is.Equal(t, "", p.step(stmttest.Call{Src: "create table e (k text primary key) strict, without rowid"}))
		for _, c := range []struct {
			src  string
			args []any
		}{
			{"delete from t where k = 99 and s in ('a', 'b', ? || ?) returning k + 1", []any{long, long}},
			{"delete from e where 1 = 2 and k = ? || ? returning k || 'a'", []any{long, long}},
			{"delete from e where k > ? || ? and 1 = 2 returning k || 'a'", []any{long, long}},
			{"delete from t where s = ? || ? returning k + 1", []any{long, long}},
			{"insert into t (k, s) values (7, 2) returning 1 / (1 - 1), ?", []any{tooLong}},
			{"insert into t (k, s) values (7, ?) returning 1 / (1 - 1)", []any{tooLong}},
			{"delete from t where k = 1 returning s in (s, s || s)", nil},
		} {
			is.Equal(t, "", p.step(stmttest.Call{Src: c.src, Args: c.args, Query: true, Supported: true}), c.src)
			is.Equal(t, "18/18: string or blob too big", p.last.err, c.src)
		}
	})

	t.Run("should hand a statement whose errors come at other times in SQLite to the comparison with SQLite", func(t *testing.T) {
		for _, src := range []string{
			"delete from t where (k = 1 or s || ('a' || 'b') = 'a') and k = 1 returning k + 1",
			"delete from t where k = 99 and s || ('a' || 'b') = 'a' returning k + 1",
			"update t set s = s || ('a' || 'b') where k = 99 returning k + 1",
			"insert into t (k, s) values (1, 'a') on conflict (k) do update set s = 'b' where s || ('a' || 'b') = 'a' returning k + 1",
			"delete from t returning s || ('a' || 'b') in (lower(s), 'b')",
			"delete from t returning s in ('a', 'b', s || lower('a' || 'b'))",
			"delete from t returning s in ('a', lower('a' || 'b'))",
			"delete from t returning k / 2 in (1, 2, 1 / 2)",
		} {
			s, err := stmt.Check(src)
			is.NotError(t, err)
			is.True(t, !stmttest.HoldsReturning(s), src)
		}
	})

	t.Run("should give SQLite's string or blob too big for a value of any part of the statement before it refuses a type of another", func(t *testing.T) {
		i := newInstanceLimited(t, engine.Options{}, nil, 1000)
		o := newOracle(t)
		o.lengthLimit(t, 1000)
		const table = "create table t (k int primary key, s text) strict, without rowid"
		is.Equal(t, "", i.exec(table).err)
		is.Equal(t, "", o.run(t, table).err)
		long := strings.Repeat("a", 1001)
		for _, src := range []string{
			"update t set s = 1 returning ?",
			"update t set k = s returning k = ?",
			"delete from t where s = 1 returning ?",
			"insert into t (k, s) values (1, 2) returning lower(?)",
			"insert into t (k, s) values (1, ?) returning s + 1",
			"insert into t (k, s) values (1, 'a') on conflict (k) do update set s = ? returning s + 1",
			"insert into t (k, s) values (1, 'a') on conflict (k) do update set s = 'b' where s = ? returning s + 1",
			"insert into t (k, s) values (1, 'a') on conflict (k) do update set s = k returning s = ?",
		} {
			is.Equal(t, "not supported", i.queryValues(src, values([]any{"a"})).err, src)
			is.Equal(t, tooBig, o.run(t, src, long).err, src)
			is.Equal(t, tooBig, i.queryValues(src, values([]any{long})).err, src)
			is.NotError(t, i.c.BeginReadOnly(t.Context()))
			is.Equal(t, tooBig, i.queryValues(src, values([]any{long})).err, src)
			is.NotError(t, i.c.Rollback(t.Context()))
		}
	})

	t.Run("should give the error of a default of the first row before that of a part of RETURNING without a column, and a type that the table does not take before both", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		is.Equal(t, "", i.exec("create table t (k int primary key, i int default (1 / (2 - 2))) strict, without rowid").err)
		for _, conflict := range []string{"", " on conflict (k) do nothing", " on conflict (k) do update set i = 2"} {
			src := "insert into t (k) values (1)" + conflict + " returning 1 / (1 - 1)"
			is.Equal(t, "s4ql: division by zero in / in the DEFAULT of the column t.i", i.query(src).message, src)
			src = "insert into t (k) values ('a')" + conflict + " returning 1 / (1 - 1)"
			is.Equal(t, "not supported", i.query(src).err, src)
		}
		// Where nothing fails before the row, NOT NULL comes first, as without the RETURNING.
		o := newOracle(t)
		for _, src := range []string{"create table n (k int primary key, i int) strict, without rowid", "insert into n (k, i) values (null, 'a') returning 1 + 1", "insert into n (k, i) values (null, 'a') on conflict (k) do nothing returning 1 + 1", "insert into n (k, i) values (null, 'a') returning k + 1"} {
			is.Equal(t, o.run(t, src).err, i.query(src).err, src)
		}
		p := newPairWith(t, newInstance(t, engine.Options{}), nil, engine.Options{})
		for _, src := range []string{"create table n (k int primary key, i int) strict, without rowid", "insert into n (k, i) values (null, 'a') returning 1 / (1 - 1)", "insert into n (k, i) values (null, 'a') returning 1 + 1",
			"create table d (k int primary key, i int, d int default (1 + 1)) strict, without rowid", "insert into d (k, i) values (null, 'a') returning 1 + 1"} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Query: true, Supported: true}), src)
		}
	})

	t.Run("should draw random bytes for each row and each call, also through Exec, and none for a row that is not written", func(t *testing.T) {
		for _, i := range []*instance{newInstance(t, engine.Options{}), newMemoryInstance(t)} {
			is.Equal(t, "", i.exec("create table t (k int primary key, b blob default (randomblob(2))) strict, without rowid").err)
			i.random.count()
			start, _ := i.random.drawn()
			at := func(n int) string { return fmt.Sprintf(`x'%02x%02x'`, byte(start+n), byte((start+n)>>8)) }
			drawn := func() int {
				n, _ := i.random.drawn()
				return n - start
			}
			// The defaults of a row, then its RETURNING, and then the next row.
			a := i.query("insert into t (k) values (1), (2) returning k, b, randomblob(2), randomblob(2)")
			is.Equal(t, "", a.err, a.message)
			want := []string{"1," + at(1) + "," + at(2) + "," + at(3), "2," + at(4) + "," + at(5) + "," + at(6)}
			is.Equal(t, fmt.Sprintf("%q", want), fmt.Sprintf("%q", a.rows))
			is.Equal(t, 6, drawn())
			is.Equal(t, 2, len(i.query("update t set k = k returning randomblob(2) = b").rows))
			is.Equal(t, 8, drawn())
			is.Equal(t, "", i.exec("update t set k = k returning randomblob(2)").err)
			is.Equal(t, 10, drawn())
			// The default of the row that conflicts, and nothing for the row that it does not write.
			is.Equal(t, 0, len(i.query("insert into t (k) values (1) on conflict (k) do nothing returning randomblob(2)").rows))
			is.Equal(t, 11, drawn())
			is.Equal(t, 0, len(i.query("delete from t where k = 9 returning randomblob(2)").rows))
			is.Equal(t, 11, drawn())
			// What the table holds is the default's, and not what RETURNING drew.
			is.Equal(t, fmt.Sprintf("%q", []string{at(1), at(4)}), fmt.Sprintf("%q", i.query("select b from t order by k").rows))
		}
	})

	t.Run("should read the clock once for a statement, its defaults, its SET, its WHERE, and its RETURNING, and never for one whose RETURNING has no time", func(t *testing.T) {
		for _, i := range []*instance{newInstance(t, engine.Options{}), newMemoryInstance(t)} {
			is.Equal(t, "", i.exec("create table t (k int primary key, at text default (strftime('%f'))) strict, without rowid").err)
			// Each read of the clock gives a time of its own.
			at := time.Date(2026, 12, 3, 23, 59, 58, 999_000_000, time.UTC)
			i.clock.tick(time.Millisecond)
			for _, c := range []struct {
				src   string
				rows  string
				reads int
			}{
				{"insert into t (k) values (1), (2) returning k, at = strftime('%f'), current_date", `["1,1,\"2026-12-03\"" "2,1,\"2026-12-03\""]`, 1},
				{"insert into t (k, at) values (1, 'x') on conflict (k) do update set at = strftime('%f') returning at = strftime('%f')", `["1"]`, 1},
				{"update t set at = strftime('%f') where current_date > '' returning at = strftime('%f'), unixepoch() = unixepoch('now')", `["1,1" "1,1"]`, 1},
				{"update t set at = 'x' where k = 1 returning k + 1", `["2"]`, 0},
				{"delete from t where k = 9 returning current_timestamp", `[]`, 1},
				{"delete from t where k = 1 returning unixepoch() - k, at", `["1796342397,\"x\""]`, 1},
			} {
				i.clock.set(at)
				reads := i.clock.count()
				a := i.query(c.src)
				is.Equal(t, "", a.err, a.message)
				is.Equal(t, c.rows, fmt.Sprintf("%q", a.rows), c.src)
				is.Equal(t, c.reads, i.clock.count()-reads, c.src)
			}
		}
	})

	t.Run("should log the rows that the statement wrote and its text, and nothing of what RETURNING gave", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		is.Equal(t, "", i.exec("create table t (k int primary key, s text) strict, without rowid").err)
		i.random.count()
		calls := []struct{ src, change string }{
			{"insert into t (k, s) values (1, 'a') returning k + 41, hex(randomblob(3)), current_timestamp", `upsert t 1,"a"`},
			{"update t set s = s || 'b' returning s || 'secret', strftime('%f')", `upsert t 1,"ab"`},
			{"insert into t (k, s) values (1, 'c') on conflict (k) do update set s = excluded.s returning hex(s), randomblob(2)", `upsert t 1,"c"`},
			{"delete from t returning k * 7, unixepoch()", "delete t 1"},
		}
		for _, c := range calls {
			a := i.query(c.src)
			is.Equal(t, "", a.err, a.message)
			is.Equal(t, 1, len(a.rows), c.src)
		}
		notes, changes := logAnnotations(t, i.store), logChanges(t, i.store)
		is.Equal(t, len(calls)+1, len(changes))
		for n, c := range calls {
			is.EqualSlice(t, []string{c.change}, changes[n+1])
			is.EqualSlice(t, []string{c.src}, notes[n+1])
		}
	})

	t.Run("should name and type the columns as a select list does: a column with its declared type, an expression with its text and no type, and an alias with its own name", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		is.Equal(t, "", i.exec("create table T (K int primary key, V text) strict, without rowid").err)
		for _, c := range []struct{ src, columns string }{
			{"insert into t (k, v) values (1, 'a') returning k, t.V, k as n, k  +  1, K+1 as m, lower( v ), ?1, 'x', null as \"a b\", *", `K INT, V TEXT, n INT, k  +  1, m, lower( v ), ?1, 'x', a b, K INT, V TEXT`},
			{"delete from t where k = 9 returning -K, v || v, v is null", "-K, v || v, v is null"},
		} {
			var args []*s4qlpb.Value
			if strings.Contains(c.src, "?1") {
				c.src, c.columns = strings.ReplaceAll(c.src, "?1", "?"), strings.ReplaceAll(c.columns, "?1", "?")
				args = values([]any{int64(1)})
			}
			for _, tx := range []bool{false, true} {
				if tx {
					is.NotError(t, i.c.Begin(t.Context()))
				}
				rows, err := i.c.Query(t.Context(), c.src, args...)
				is.NotError(t, err, c.src)
				var columns []string
				for _, column := range rows.Columns() {
					columns = append(columns, strings.TrimSuffix(column.Name+" "+column.DeclType, " "))
				}
				is.Equal(t, c.columns, strings.Join(columns, ", "), c.src)
				is.NotError(t, rows.Close())
				if tx {
					is.NotError(t, i.c.Commit(t.Context()))
				} else {
					is.Equal(t, "", i.exec("delete from t").err)
				}
			}
		}
	})

	t.Run("should take 2,000 result columns, each * counting as the columns of the table, and give SQLite's error for one more, before a name that the table does not have", func(t *testing.T) {
		p := setUp(t, newInstance(t, engine.Options{}))
		most := strings.Repeat("k + 1, ", 1994)
		for _, c := range []struct {
			src string
			err string
		}{
			{"insert into t (k) values (1) returning " + most + "*", ""},
			{"insert into t (k) values (2) returning " + most + "*, k", "1/1: too many columns in result set"},
			{"insert into t (k) values (2) returning nope, " + most + "*, k", "1/1: too many columns in result set"},
			{"delete from t returning " + strings.Repeat("*, ", 333) + "k + 1, k", ""},
			{"delete from t returning " + strings.Repeat("*, ", 333) + "k + 1, k, k", "1/1: too many columns in result set"},
		} {
			if c.err != "" {
				is.Equal(t, c.err, p.i.query(c.src).err)
			}
			is.Equal(t, "", p.step(stmttest.Call{Src: c.src, Query: true, Supported: true}))
		}
		is.Equal(t, p.o.state(t), p.i.state())
	})

	t.Run("should refuse a write in a read-only transaction after the errors of the names of its RETURNING, and compute nothing", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		p := setUp(t, i)
		is.Equal(t, "", p.step(stmttest.Call{Src: "insert into t (k) values (1)", Supported: true}))
		drawn, _ := i.random.drawn()
		reads := i.clock.count()
		p.beginTx(true)
		for _, c := range []struct{ src, err string }{
			{"insert into t (k) values (2) returning k + 1", "8/8: attempt to write a readonly database"},
			{"insert into t (k) values (2) returning nope + 1", "1/1: no such column: nope"},
			{"update t set s = 'y' returning count(*)", "1/1: misuse of aggregate function count()"},
			{"update t set s = 'y' returning randomblob(4), current_timestamp", "8/8: attempt to write a readonly database"},
			{"delete from t returning hex(s)", "8/8: attempt to write a readonly database"},
			{"delete from t where k = 9 returning 1 / (1 - 1)", "8/8: attempt to write a readonly database"},
		} {
			is.Equal(t, c.err, i.query(c.src).err, c.src)
			is.Equal(t, "", p.step(stmttest.Call{Src: c.src, Query: true, Supported: true}))
		}
		after, _ := i.random.drawn()
		is.Equal(t, drawn, after)
		is.Equal(t, reads, i.clock.count())
	})

	t.Run("should refuse a subquery, * of a table, and a type that an operator does not take", func(t *testing.T) {

		for _, c := range []struct {
			src, message string
		}{
			{"insert into t (k, i) values (9, 4) returning k, (select max(i) from t)", "subquery in RETURNING"},
			{"update t set i = 70 where k = 1 returning k, (select max(i) from t)", "subquery in RETURNING"},
			{"delete from t where k = 2 returning k, exists (select k from t where k = 2) as more", "subquery in RETURNING"},
			{"delete from t where k = 2 returning k, (select max(u.i) from t as u where u.k < t.k)", "subquery in RETURNING"},
			{"delete from t where k = 2 returning k, case when k in (select k from t) then 1 else 0 end as more", "subquery in RETURNING"},
			{"delete from t where k = 2 returning k, coalesce(exists (select k from t where k = 2), 5) as more", "subquery in RETURNING"},
			{"delete from t where k = 2 returning t.*", "* of a table in RETURNING"},
			{"delete from t where k = 2 returning k + 1, t.*", "* of a table in RETURNING"},
		} {
			p := setUp(t, newInstance(t, engine.Options{}))
			is.Equal(t, "", p.step(stmttest.Call{Src: "insert into t (k, i) values (1, 10), (2, 20)", Supported: true}))
			state := p.i.state()
			got := p.i.query(c.src)
			is.Equal(t, "not supported", got.err, c.src)
			is.True(t, strings.HasPrefix(got.message, "s4ql: not supported: "+c.message+" (at offset "), got.message)
			is.Equal(t, state, p.i.state())
			// SQLite takes no * of a table in RETURNING.
			is.Equal(t, "", p.o.run(t, strings.ReplaceAll(c.src, "t.*", "*")).err, c.src)
		}
	})

	t.Run("should say in the event of an insert of several rows which row's RETURNING failed", func(t *testing.T) {
		h := &events{}
		i := newInstanceLogged(t, engine.Options{Logger: slog.New(h)}, nil)
		is.Equal(t, "", i.exec("create table t (k int primary key, i int) strict, without rowid").err)
		for _, c := range []struct{ src, row string }{
			{"insert into t (k, i) values (1, 1), (2, 0), (3, 1) returning 1 / i", "2"},
			{"insert into t (k, i) values (1, 1), (2, 2) returning 1 / (1 - 1)", ""},
		} {
			is.Equal(t, evaluationError, i.query(c.src).err, c.src)
			e, _ := h.last(t)
			is.Equal(t, c.row, e[engine.AttrFailedRow], c.src)
			is.Equal(t, "0", e[engine.AttrRows], c.src)
		}
	})
}

func TestEngine_returningNotTaken(t *testing.T) {
	t.Run("should not compute a value of a list of IN that its CASE or its function does not reach", func(t *testing.T) {
		d := newDuo(t, 0, "create table t (k int primary key, a int) strict, without rowid", "insert into t values (1, 2), (2, null)")
		for _, list := range []string{
			"k in (7, 8, case when 1 = 1 then 1 else 1 / (1 - 1) end)",
			"k in (7, coalesce(1, 1 / (1 - 1)))",
			"k in (7, iif(1 = 0, 1 / (1 - 1), 2))",
			"a not in (7, ifnull(2, 1 / (1 - 1)))",
			"a in (7, case 1 when 1 then 2 when 1 / (1 - 1) then 3 end)",
			"k in (1, case when 1 = 0 then 1 when 1 = 1 then 2 else 1 / (1 - 1) end), a",
		} {
			for _, src := range []string{
				"insert into t values (7, 7) returning k, " + list,
				"insert into t values (7, 9) on conflict (k) do update set a = excluded.a returning k, " + list,
				"update t set a = 2 where k = 1 returning k, " + list,
				"delete from t where k = 7 returning k, " + list,
			} {
				want := d.o.run(t, src)
				is.Equal(t, "", want.err, src)
				got := d.i.queryValues(src, nil)
				is.Equal(t, want.String(), got.String(), src)
				d.same()
			}
		}
	})

	t.Run("should fail for a value that is always computed, before the first row changes", func(t *testing.T) {
		d := newDuo(t, 0, "create table t (k int primary key, a int) strict, without rowid", "insert into t values (1, 2), (2, null)")
		before := d.same()
		for _, list := range []string{"k in (7, 1 / (1 - 1))", "k in (7, coalesce(1 / (1 - 1), 1))", "k in (7, case when 1 / (1 - 1) = 1 then 1 end)"} {
			is.Equal(t, "evaluation error", d.i.queryValues("update t set a = 2 returning k, "+list, nil).err, list)
			is.Equal(t, before, d.i.state())
		}
	})
}

func TestEngine_returning(t *testing.T) {
	t.Run("should give the rows of RETURNING that SQLite gives, with its columns and its errors, in the order of the key, on the core and in memory", func(t *testing.T) {
		for _, i := range []*instance{newInstance(t, engine.Options{}), newMemoryInstance(t)} {
			y := tally{}
			p := newPair(t, i, y)
			for _, src := range returningSetUp {
				is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
			}
			for range 2 {
				for _, c := range returningCalls {
					if failure := p.step(c.call()); failure != "" {
						t.Fatal(failure)
					}
				}
				is.Equal(t, p.o.state(t), i.state())
			}
		}
	})

	t.Run("should give the rows in a transaction, keep them with its commit, and take them back with its roll back", func(t *testing.T) {
		for _, commit := range []bool{true, false} {
			i := newInstance(t, engine.Options{})
			p := newPair(t, i, nil)
			for _, src := range returningSetUp {
				is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
			}
			p.beginTx(false)
			for _, c := range returningCalls {
				if failure := p.step(c.call()); failure != "" {
					t.Fatal(failure)
				}
			}
			p.endTx(commit)
			is.Equal(t, p.o.state(t), i.state())
			// After a restart with an empty cache, the log gives the same rows.
			i.restart(true, engine.Options{})
			is.Equal(t, p.o.state(t), i.state())
		}
	})

	t.Run("should refuse a statement with RETURNING in a read-only transaction after the errors of its names, as SQLite does", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		p := newPair(t, i, nil)
		for _, src := range returningSetUp {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
		}
		is.Equal(t, "", p.step(stmttest.Call{Src: "insert into t (k) values (1)", Supported: true}))
		p.beginTx(true)
		for _, src := range []string{"insert into t (k) values (2) returning k", "update t set s = 'y' returning *", "delete from t returning k",
			"delete from t returning nope", "update t set s = 'q' where k = 1 returning nope"} {
			if failure := p.step(stmttest.Call{Src: src, Query: true, Supported: true}); failure != "" {
				t.Fatal(failure)
			}
		}
	})

	t.Run("should keep the rows of RETURNING after a restart with an empty cache, and with its cache", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		p := newPair(t, i, nil)
		for _, src := range returningSetUp {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
		}
		for n, c := range returningCalls {
			if failure := p.step(c.call()); failure != "" {
				t.Fatal(failure)
			}
			if n%7 == 6 {
				i.restart(n%2 == 0, engine.Options{})
				is.Equal(t, p.o.state(t), i.state())
			}
		}
	})
}

func TestEngine_returningOrder(t *testing.T) {
	setUp := []string{
		"create table p (k int primary key, g int not null, s text not null) strict, without rowid",
		"create table m (a int, b text, n int not null, primary key (b, a)) strict, without rowid",
		"create table f (k int primary key, p int not null references p (k) on update cascade on delete cascade) strict, without rowid",
		"insert into p values (1, 5, 'e'), (2, 4, 'd'), (3, 4, 'c'), (4, 2, 'b'), (5, 1, 'a')",
		"insert into m values (1, 'x', 4), (2, 'x', 3), (1, 'y', 2), (2, 'y', 1)",
		"insert into f values (10, 5), (20, 4), (30, 1)",
	}
	indexes := []string{"create index p_g on p (g)", "create index p_s on p (s, g desc)", "create unique index p_u on p (s desc)", "create index m_n on m (n)"}

	for _, test := range []struct {
		name, src string
		rows      []string
	}{
		{"should give the rows of VALUES as they are written", "insert into p values (9, 0, 'z'), (7, 0, 'y'), (8, 0, 'x') returning k", []string{"9", "7", "8"}},
		{"should give a row that an upsert touches twice twice, each where it is written", "insert into p values (9, 0, 'z'), (2, 1, 'y'), (9, 7, 'w'), (2, 3, 'v') on conflict (k) do update set g = g * 10 + excluded.g returning k, g",
			[]string{"9,0", "2,41", "9,7", "2,413"}},
		{"should leave out a row that DO NOTHING passes over", "insert into p values (9, 0, 'z'), (2, 1, 'y'), (7, 7, 'w') on conflict (k) do nothing returning k", []string{"9", "7"}},
		{"should give the rows of an update in the order of the key", "update p set g = 6 - g where g > 1 returning k, g", []string{"1,1", "2,2", "3,2", "4,4"}},
		{"should do so where the conditions name an index", "update p set s = s || 'q' where g = 4 or g = 5 returning k", []string{"1", "2", "3"}},
		{"should do so where the sides of an OR are ranges of an index", "update p set s = s || 'q' where g < 3 or g > 4 returning k", []string{"1", "4", "5"}},
		{"should do so for a delete where each side of an OR is one = of an index", "delete from p where g = 5 or g = 1 or g = 2 returning k, g", []string{"1,5", "4,2", "5,1"}},
		{"should do so for a delete where the sides of an OR are ranges of an index", "delete from p where s < 'b' or s > 'd' returning k", []string{"1", "5"}},
		{"should give them in the order of the key before the update where it changes the key", "update p set k = 100 - k where s > 'a' returning k", []string{"99", "98", "97", "96"}},
		{"should do so for a key of two columns", "update m set b = case b when 'x' then 'z' else 'a' end, a = 3 - a returning b, a", []string{`"z",2`, `"z",1`, `"a",2`, `"a",1`}},
		{"should give the rows of a delete in the order of the key", "delete from p where s in ('a', 'c', 'e') returning k", []string{"1", "3", "5"}},
		{"should do so for a key of two columns in another order than those of the table", "delete from m where n < 4 returning a, b", []string{`2,"x"`, `1,"y"`, `2,"y"`}},
		{"should give no row that a cascade changes", "update p set k = k + 50 where g < 3 returning k", []string{"54", "55"}},
		{"should give no row that a cascade deletes", "delete from p where g < 3 returning k", []string{"4", "5"}},
		{"should give the rows of a select in its order", "insert into p select k + 10, g, s || 's' from p order by g, k desc returning k", []string{"15", "14", "13", "12", "11"}},
		{"should do so where the select reads the ranges of an OR", "insert into p select k + 10, g, s || 's' from p where g < 2 or g > 3 order by g desc, k desc returning k", []string{"11", "13", "12", "15"}},
		{"should do so where an index alone answers the select", "insert into m select k, 'q', g from p order by g, k desc returning a", []string{"5", "4", "3", "2", "1"}},
		{"should give the row of a max by the end of an index", "insert into p select max(g) + 10, 0, 'z' from p returning k", []string{"15"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			for n := range len(indexes) + 2 {
				// With no index, with each, and with all of them.
				on := indexes
				if n < len(indexes) {
					on = indexes[n : n+1]
				} else if n == len(indexes) {
					on = nil
				}
				for _, reverse := range []string{"off", "on"} {
					o, i, m := newOracle(t), newInstance(t, engine.Options{}), newMemoryInstance(t)
					is.Equal(t, "", o.run(t, "pragma foreign_keys = on").err)
					for _, src := range slices.Concat(setUp, on) {
						is.Equal(t, "", o.run(t, src).err, src)
						is.Equal(t, "", i.exec(src).err, src)
						is.Equal(t, "", m.exec(src).err, src)
					}
					is.Equal(t, "", o.run(t, "pragma reverse_unordered_selects = "+reverse).err)
					// One instance gives the rows by a loop, and the other by the cursor.
					i.forms.Force(new(reverse == "on"))
					m.forms.Force(new(reverse == "off"))
					is.EqualSlice(t, test.rows, i.query(test.src).rows, fmt.Sprint(on))
					is.EqualSlice(t, test.rows, m.query(test.src).rows, fmt.Sprint(on))
					is.EqualSlice(t, test.rows, o.run(t, test.src).rows, fmt.Sprint("SQLite, ", on, ", reverse_unordered_selects = ", reverse))
				}
			}
		})
	}

	t.Run("should give the first row of the order where the caller reads one, and write them all", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		for _, src := range setUp {
			is.Equal(t, "", i.exec(src).err, src)
		}
		rows, err := i.c.Query(t.Context(), "update p set k = 100 - k returning k")
		is.NotError(t, err)
		var first []int64
		for row, err := range rows.All() {
			is.NotError(t, err)
			first = append(first, row[0].GetInteger())
			break
		}
		is.EqualSlice(t, []int64{99}, first)
		is.NotError(t, rows.Close())
		is.EqualSlice(t, []string{"95", "96", "97", "98", "99"}, i.query("select k from p order by k").rows)
	})
}

func TestConn_returning(t *testing.T) {
	t.Run("should give the columns of RETURNING as the table stores them, also where the statement changes no row", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		is.Equal(t, "", i.exec("create table T (K int primary key, V text, W real) strict, without rowid").err)
		for _, c := range []struct{ src, columns string }{
			{"insert into t (k, v) values (1, 'a') returning k, v, \"w\", v", "K INT, V TEXT, W REAL, V TEXT"},
			{"insert into t (k, v) values (2, 'a') returning *", "K INT, V TEXT, W REAL"},
			{"update t set v = 'b' where k = 3 returning w", "W REAL"},
			{"delete from t where k = 3 returning *", "K INT, V TEXT, W REAL"},
		} {
			got := i.queryValues(c.src, nil)
			is.Equal(t, "", got.err, c.src)
			is.Equal(t, c.columns, got.columns, c.src)
		}
	})

	t.Run("should count the changes of a statement with RETURNING as without it, through Exec and Query", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		is.Equal(t, "", i.exec("create table t (k int primary key, v text) strict, without rowid").err)
		for k := range 4 {
			res, err := i.c.Exec(t.Context(), "insert into t (k, v) values (?, 'a') returning k", s4qlpb.Value_builder{Integer: new(int64(k))}.Build())
			is.NotError(t, err)
			is.Equal(t, engine.Result{Changes: 1, SetsChanges: true}, res)
		}
		res, err := i.c.Exec(t.Context(), "update t set v = 'a' where k > 0 returning *")
		is.NotError(t, err)
		is.Equal(t, engine.Result{Changes: 3, SetsChanges: true}, res)
		rows, err := i.c.Query(t.Context(), "delete from t where k < 2 returning v")
		is.NotError(t, err)
		is.Equal(t, engine.Result{Changes: 2, SetsChanges: true}, rows.Result())
		n := 0
		for _, err := range rows.All() {
			is.NotError(t, err)
			n++
		}
		is.Equal(t, 2, n)
	})

	t.Run("should log one event for a statement with RETURNING when it has ended, as the write it is, with the rows that it returned", func(t *testing.T) {
		h := &events{}
		i := newInstanceLogged(t, engine.Options{Logger: slog.New(h)}, nil)
		is.Equal(t, "", i.exec("create table t (k int primary key, v text) strict, without rowid").err)
		for k := range 3 {
			is.Equal(t, "", i.exec("insert into t (k, v) values (?, 'a')", int64(k)).err)
		}
		for _, c := range []struct {
			src, kind, access, rows, read string
		}{
			{"insert into t (k, v) values (3, 'b') returning *", "insert", "", "1", ""},
			{"insert into t (k, v) values (4, 'b'), (5, 'c') returning *", "insert", "", "2", ""},
			{"update t set v = 'c' where k > 0 returning k", "update", "primary_key", "5", "10"},
			{"delete from t returning v", "delete", "full_scan", "6", "12"},
			{"delete from t where k = 9 returning v", "delete", "primary_key", "0", "0"},
		} {
			n := len(h.records)
			rows, err := i.c.Query(t.Context(), c.src)
			is.NotError(t, err, c.src)
			// The event is logged before the rows are read, and not again when they end.
			is.Equal(t, n+1, len(h.records), c.src)
			e, _ := h.last(t)
			is.Equal(t, c.kind, e[engine.AttrKind], c.src)
			is.Equal(t, "ok", e[engine.AttrOutcome], c.src)
			is.Equal(t, c.rows, e[engine.AttrRows], c.src)
			is.Equal(t, c.access, e[engine.AttrAccess], c.src)
			is.Equal(t, c.read, e[engine.AttrRowsRead], c.src)
			is.True(t, e[engine.AttrParent] != "", c.src)
			for _, err := range rows.All() {
				is.NotError(t, err)
			}
			is.NotError(t, rows.Close())
			is.Equal(t, n+1, len(h.records), c.src)
		}

		is.Equal(t, "", i.exec("insert into t (k, v) values (1, 'a')").err)
		is.NotError(t, i.c.Begin(t.Context()))
		for _, src := range []string{"update t set v = 'd' returning k", "delete from t returning v"} {
			rows, err := i.c.Query(t.Context(), src)
			is.NotError(t, err, src)
			e, _ := h.last(t)
			is.Equal(t, "1", e[engine.AttrRows], src)
			is.NotError(t, rows.Close())
		}
		is.NotError(t, i.c.Commit(t.Context()))
	})

	t.Run("should give the error of a commit that fails and no rows, and leave nothing of the change", func(t *testing.T) {
		// The commit object of each statement holds a text of 5,000 bytes, as a value or in the text of
		// the statement, which the store refuses as too large.
		i := newInstanceOn(t, simstore.Options{MaxSize: 4 << 10})
		is.Equal(t, "", i.exec("create table t (k int primary key, v text) strict, without rowid").err)
		is.Equal(t, "", i.exec("insert into t (k, v) values (1, 'a')").err)
		long := strings.Repeat("x", 5000)
		for _, c := range []struct {
			src  string
			args []*s4qlpb.Value
		}{
			{"insert into t (k, v) values (2, ?) returning *", []*s4qlpb.Value{s4qlpb.Value_builder{Text: new(long)}.Build()}},
			{"update t set v = ? returning *", []*s4qlpb.Value{s4qlpb.Value_builder{Text: new(long)}.Build()}},
			{"delete from t where v != '" + long + "' returning *", nil},
		} {
			rows, err := i.c.Query(t.Context(), c.src, c.args...)
			is.Error(t, engine.ErrTooLarge, err)
			is.Error(t, core.ErrTooLarge, err)
			is.True(t, rows == nil || len(rows.Columns()) == 0, c.src)
			res, err := i.c.Exec(t.Context(), c.src, c.args...)
			is.Error(t, engine.ErrTooLarge, err)
			is.Equal(t, engine.Result{SetsChanges: true}, res)
			got := i.queryValues("select * from t order by k", nil)
			is.Equal(t, "", got.err)
			is.Equal(t, `1,"a"`, strings.Join(got.rows, " "), c.src)
		}
		is.Equal(t, 2, len(logAnnotations(t, i.store)))
	})

	t.Run("should give the error of a context that ends before the statement and no rows, and change nothing, and give every row where it ends after the change", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		is.Equal(t, "", i.exec("create table t (k int primary key, v text) strict, without rowid").err)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := i.c.Query(ctx, "insert into t (k, v) values (1, 'a') returning k")
		is.True(t, errors.Is(err, context.Canceled))
		got := i.queryValues("select * from t order by k", nil)
		is.Equal(t, "", got.err)
		is.Equal(t, 0, len(got.rows))

		// A context that ends after the commit does not end the rows, which hold nothing, and the
		// change stays.
		ctx, cancel = context.WithCancel(t.Context())
		rows, err := i.c.Query(ctx, "insert into t (k, v) values (1, 'a') returning k")
		is.NotError(t, err)
		cancel()
		var keys []int64
		for row, err := range rows.All() {
			is.NotError(t, err)
			keys = append(keys, row[0].GetInteger())
		}
		is.EqualSlice(t, []int64{1}, keys)
		is.NotError(t, rows.Close())
		is.Equal(t, `1,"a"`, strings.Join(i.queryValues("select * from t order by k", nil).rows, " "))

		// Nor in a transaction, where the change is made too.
		is.NotError(t, i.c.Begin(t.Context()))
		ctx, cancel = context.WithCancel(t.Context())
		rows, err = i.c.Query(ctx, "update t set v = 'b' returning v")
		is.NotError(t, err)
		cancel()
		n := 0
		for _, err := range rows.All() {
			is.NotError(t, err)
			n++
		}
		is.Equal(t, 1, n)
		is.NotError(t, rows.Close())
		is.NotError(t, i.c.Commit(t.Context()))
		is.Equal(t, `1,"b"`, strings.Join(i.queryValues("select * from t order by k", nil).rows, " "))
	})

	t.Run("should drop the rows of RETURNING in Exec, with the errors and the count of Query, and read no deleted row again", func(t *testing.T) {
		h := &events{}
		i := newInstanceLogged(t, engine.Options{Logger: slog.New(h)}, nil)
		is.Equal(t, "", i.exec("create table t (k int primary key, v text) strict, without rowid").err)
		for k := range 3 {
			is.Equal(t, "", i.exec("insert into t (k, v) values (?, 'a')", int64(k)).err)
		}
		for _, src := range []string{
			"delete from t where k = 9 returning nope",
			"update t set v = 1 returning nope",
			"insert into t (k, v) values (1, 'b') returning nope",
			"insert into t (k, v) values (1, 'b') returning k",
		} {
			_, queryErr := i.c.Query(t.Context(), src)
			is.True(t, queryErr != nil, src)
			_, execErr := i.c.Exec(t.Context(), src)
			is.Equal(t, queryErr.Error(), fmt.Sprint(execErr), src)
		}
		// Of its own and in a transaction.
		for _, inTx := range []bool{false, true} {
			if inTx {
				for k := 1; k < 3; k++ {
					is.Equal(t, "", i.exec("insert into t (k, v) values (?, 'a')", int64(k)).err)
				}
				is.NotError(t, i.c.Begin(t.Context()))
			}
			res, err := i.c.Exec(t.Context(), "delete from t where k > 0 returning v")
			is.NotError(t, err)
			is.Equal(t, engine.Result{Changes: 2, SetsChanges: true}, res)
			e, _ := h.last(t)
			is.Equal(t, "2", e[engine.AttrRows])
			// The access by the key reads each row that it finds once, and the delete reads none again to
			// give its values, as Query does.
			is.Equal(t, "2", e[engine.AttrRowsRead], fmt.Sprint("in a transaction: ", inTx))
			if inTx {
				is.NotError(t, i.c.Commit(t.Context()))
			}
			is.Equal(t, `0,"a"`, strings.Join(i.queryValues("select * from t order by k", nil).rows, " "))
		}
	})

	t.Run("should refuse a statement in a transaction while the rows of a RETURNING of it are open, and run one outside a transaction", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		is.Equal(t, "", i.exec("create table t (k int primary key, v text) strict, without rowid").err)
		rows, err := i.c.Query(t.Context(), "insert into t (k, v) values (1, 'a') returning k")
		is.NotError(t, err)
		// Outside a transaction the rows hold nothing.
		is.Equal(t, "", i.exec("insert into t (k, v) values (2, 'b')").err)
		is.Equal(t, 2, len(i.queryValues("select * from t order by k", nil).rows))
		is.NotError(t, i.c.Begin(t.Context()))
		is.NotError(t, rows.Close())
		rows, err = i.c.Query(t.Context(), "insert into t (k, v) values (3, 'c') returning k")
		is.NotError(t, err)
		_, err = i.c.Exec(t.Context(), "insert into t (k, v) values (4, 'd')")
		is.True(t, errors.Is(err, engine.ErrRowsOpen))
		is.NotError(t, rows.Close())
		is.Equal(t, "", i.exec("insert into t (k, v) values (4, 'd')").err)
		is.NotError(t, i.c.Rollback(t.Context()))
		is.Equal(t, 2, len(i.queryValues("select * from t order by k", nil).rows))
	})

	t.Run("should hold nothing with the rows of a RETURNING outside a transaction, which a begin and a statement beside them do not wait for, and hold the connection with them in one", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		is.Equal(t, "", i.exec("create table t (k int primary key, v text) strict, without rowid").err)

		rows, err := i.c.Query(t.Context(), "insert into t (k, v) values (1, 'a') returning k")
		is.NotError(t, err)
		is.True(t, !rows.Holds(), "rows of a RETURNING outside a transaction")
		// Nothing waits for them, also a begin while they are open.
		is.NotError(t, i.c.Begin(t.Context()))
		tx, err := i.c.Query(t.Context(), "insert into t (k, v) values (2, 'b') returning k")
		is.NotError(t, err)
		is.True(t, tx.Holds(), "rows of a RETURNING in a transaction")
		is.NotError(t, tx.Close())
		is.True(t, !tx.Holds(), "rows of a RETURNING in a transaction once closed")
		is.NotError(t, i.c.Commit(t.Context()))
		var got [][]*s4qlpb.Value
		for row, err := range rows.All() {
			is.NotError(t, err)
			got = append(got, row)
		}
		is.Equal(t, 1, len(got))
		is.Equal(t, int64(1), got[0][0].GetInteger())

		none, err := i.c.Query(t.Context(), "insert into t (k, v) values (3, 'c')")
		is.NotError(t, err)
		is.True(t, !none.Holds(), "rows of a statement without RETURNING")
		query, err := i.c.Query(t.Context(), "select k from t order by k")
		is.NotError(t, err)
		is.True(t, query.Holds(), "rows of a query")
		is.NotError(t, query.Close())
	})

	t.Run("should run goqite's send and receive as far as the slices take them, as SQLite does", func(t *testing.T) {
		p := newPair(t, newInstance(t, engine.Options{}), nil)
		for _, src := range []string{goqiteTable, goqiteIndex} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
		}
		// goqite's send, with the id from the caller, since the default of the id is an expression.
		send := "insert into goqite (id, created, updated, queue, body, timeout, received, priority) values (?, ?, ?, ?, ?, ?, 0, ?) returning id"
		now := "2026-11-23T12:00:00.000Z"
		// Each message is created a minute after the one before, so that no two tie in the order of the
		// receive.
		for n, id := range []string{"m_1", "m_2", "m_3"} {
			created := fmt.Sprintf("2026-11-23T11:5%v:00.000Z", n)
			is.Equal(t, "", p.step(stmttest.Call{Src: send, Args: []any{id, created, created, "default", []byte("body " + id), now, int64(n % 2)}, Query: true, Supported: true}))
			is.Equal(t, `"`+id+`"`, strings.Join(p.last.rows, " "))
		}
		// goqite's receive, with the id that its select of the next message gives, since a scalar
		// subquery and arithmetic are not supported.
		next := "select id from goqite where queue = ? and ? >= timeout and received < ? order by priority desc, created, id limit 1"
		is.Equal(t, "", p.step(stmttest.Call{Src: next, Args: []any{"default", now, int64(3)}, Query: true, Supported: true}))
		is.Equal(t, `"m_2"`, strings.Join(p.last.rows, " "))
		receive := "update goqite set timeout = ?, received = ? where id = ? returning id, body"
		is.Equal(t, "", p.step(stmttest.Call{Src: receive, Args: []any{"2026-11-23T12:01:00.000Z", int64(1), "m_2"}, Query: true, Supported: true}))
		is.Equal(t, `"m_2",x'626f6479206d5f32'`, strings.Join(p.last.rows, " "))
		is.Equal(t, "", p.step(stmttest.Call{Src: next, Args: []any{"default", now, int64(3)}, Query: true, Supported: true}))
		is.Equal(t, `"m_1"`, strings.Join(p.last.rows, " "))
		is.Equal(t, "", p.step(stmttest.Call{Src: "delete from goqite where queue = ? and id = ?", Args: []any{"default", "m_2"}, Supported: true}))
		is.Equal(t, p.o.state(t), p.i.state())
	})
}

// returnsMore reports whether s has a RETURNING with more than columns, which [pair.checkReturning] judges.
func returnsMore(s stmt.Statement) bool {
	return stmttest.ReturningOf(s).Results != nil && !insertsSelect(s)
}

// returningWrite is what SQLite gives for a statement with [returnsMore]: s4ql's answer to it, by
// [stmttest.PlanReturning], with its rows in the order in which SQLite writes them, and SQLite's count of
// changes after it.
type returningWrite struct {
	want    answer
	changes int64
	// failed is the number, from 1, of the row of an insert whose error want has, or 0 for one that
	// succeeds, that fails before its first row, or that SQLite refuses.
	failed int
	// plan of the statement, or nil where SQLite gives an error of its names or refuses the write.
	plan *stmttest.ReturningWrite
	// tooBig is set where SQLite refuses only the record of the rows of the RETURNING, as
	// [pair.returningTooBig] says.
	tooBig bool
}

// returningWriteOf runs the statement s of the text src on SQLite, in a read-only transaction if readOnly,
// and leaves what it changes, which is nothing if it fails. It gives an error for a statement that
// [stmttest.PlanReturning] does not hold, or whose text there gives another answer than src where s4ql has
// no error of its own.
func returningWriteOf(t testing.TB, o *oracle, src string, args []any, s stmt.Statement, readOnly bool) (*returningWrite, error) {
	t.Helper()
	if o.prepare(t, src) != nil || readOnly || o.tooLong(args) {
		w := &returningWrite{want: o.run(t, src, args...)}
		w.changes, _ = o.changes(t)
		return w, nil
	}
	plan, err := stmttest.PlanReturning(src, s, args, o.joinRows(t))
	if err != nil {
		return nil, err
	}
	w := &returningWrite{plan: plan}
	back := func() {
		is.Equal(t, "", o.run(t, "rollback to s4ql_returning").err)
	}
	is.Equal(t, "", o.run(t, "savepoint s4ql_returning").err)
	defer func() { is.Equal(t, "", o.run(t, "release s4ql_returning").err) }()
	own := o.run(t, src, args...)
	back()
	w.want.err = plan.Early
	if plan.Early != "" && !plan.Stricter && !strings.HasPrefix(plan.Early, "s4ql: ") && own.err != plan.Early {
		return nil, fmt.Errorf("SQLite gives %v, and the model the error %q before any row", own, plan.Early)
	}
	if plan.Early == "" {
		w.want = o.run(t, plan.Text)
		if w.want.err == tooBig && own.err == tooBig {
			// The record of a row of RETURNING can be too long where none of its values is.
			back()
			if w.want = o.run(t, plan.Lengths); w.want.err == "" {
				back()
				w.want, w.tooBig = o.unlimited(t, plan.Text), true
			}
		}
	}
	w.changes, _ = o.changes(t)
	if w.want.err == "" {
		untaken := plan.Untaken && own.err == tooBig
		if w.want.columns = own.columns; !w.tooBig && !untaken && (own.err != "" || !slices.Equal(own.rows, w.want.rows)) {
			return nil, fmt.Errorf("SQLite gives %v, and for the text of the model %v", own, w.want)
		}
		if w.tooBig || untaken {
			// SQLite refuses the statement itself, and names its columns as for the same rows without a limit.
			w.want.columns = columnsOf(t, o, src)
		}
		return w, nil
	}
	back()
	raised := stmttest.ReturningError(w.want.err)
	// SQLite computes no element of an IN after an equal one, and s4ql every one.
	stopped := own.err == "" && raised == tooBig && slices.ContainsFunc(stmttest.ReturningOf(s).Results, func(r stmt.ResultColumn) bool { return r.Value.Expression.Kind == stmt.ExprIn })
	if raised == w.want.err && plan.Early == "" && own.err != w.want.err && own.err != tooBig && !stopped {
		return nil, fmt.Errorf("SQLite gives %v, and for the text of the model %v", own, w.want)
	}
	w.want = answer{err: raised, offset: -1}
	if insert, ok := s.(*stmt.Insert); ok && plan.Early == "" {
		// The first rows, until one more fails.
		for w.failed = 1; w.failed < len(insert.Rows()); w.failed++ {
			short := *insert
			short.More = insert.More[:w.failed-1]
			plan, err := stmttest.PlanReturning(src, &short, args, o.joinRows(t))
			if err != nil {
				return nil, err
			}
			got := o.run(t, plan.Lengths)
			back()
			if got.err != "" {
				break
			}
		}
	}
	return w, nil
}

// judgeReturning gives what differs between the answer got of the engine to a call, a query if query, and
// that of SQLite, or "". The rows must be those of SQLite in its order. The event of an insert, unless it is nil, must name the row that fails.
func judgeReturning(w *returningWrite, got answer, event map[string]string, query bool) string {
	own := got.err
	if got.eval != nil {
		own = got.eval.Error()
	}
	switch {
	case got.err == "not supported":
		return fmt.Sprintf("the engine refuses it with %q", got.message)
	case own != w.want.err:
		return fmt.Sprintf("the engine gives the error %q with the rows %q, and SQLite %q with %q", own, got.rows, w.want.err, w.want.rows)
	case own != "" && got.eval == nil && got.offset != w.want.offset && !strings.HasPrefix(own, negativeZeroOf):
		// An error of s4ql alone has no offset.
		return fmt.Sprintf("the engine gives the offset %v with the error %q, and SQLite %v", got.offset, own, w.want.offset)
	case own != "" && len(got.before) > 0:
		return fmt.Sprintf("the engine gives the rows %q before its error", got.before)
	case event != nil && w.plan != nil && event["statement.insert.failed_row"] != map[bool]string{true: fmt.Sprint(w.failed)}[w.failed > 0]:
		return fmt.Sprintf("its event has the row %q as the one that failed, and in SQLite it is %v", event["statement.insert.failed_row"], w.failed)
	case own != "" || !query:
		return ""
	case got.columns != w.want.columns:
		return fmt.Sprintf("the engine names the columns %q, and SQLite %q", got.columns, w.want.columns)
	case returnedAs(got, w.want) != "":
		return returnedAs(got, w.want)
	case !slices.Equal(got.rows, w.want.rows):
		return fmt.Sprintf("the engine gives the rows\n%v\nand SQLite\n%v", got.rows, w.want.rows)
	}
	return ""
}

// checkReturning runs the call c of the statement s, which [returnsMore] reports, on both instances of the
// pair, and compares each with SQLite, as [judgeReturning] does, with their counts of changes. It judges a
// statement that s4ql refuses, or that [stmttest.PlanReturning] does not hold, as [pair.checkValues] does,
// unless the profile of the sequence is that of the expressions in RETURNING. The statement of a text of
// several runs on the instance alone, as [pair.several] says.
func (p *pair) checkReturning(c stmttest.Call, s stmt.Statement) string {
	t, o := p.t, p.o
	t.Helper()
	fail := func(format string, args ...any) string {
		return fmt.Sprintf("%q with %#v: %v", c.Src, c.Args, fmt.Sprintf(format, args...))
	}
	args := oracleArgs(c.Args)
	if !stmttest.HoldsReturning(s) {
		if p.returnings {
			return fail("the model does not hold the statement")
		}
		return p.checkValues(c, s)
	}
	before, other := p.prev, p.other.changes
	var answers []answer
	var events []map[string]string
	var draws []int
	instances := []*instance{p.i, p.other}
	if p.walking {
		// The other instance runs the text of several statements in one call.
		instances = instances[:1]
	}
	for n, i := range instances {
		if n == 1 {
			i.e.SetPath(engine.Path{Full: !stmttest.ConditionsCompute(s)})
		}
		drawn, _ := i.random.drawn()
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
			if event = i.events.keep(false); event == nil && got.err != "not supported" {
				return fail("the write logs no event")
			}
		}
		answers, events = append(answers, got), append(events, event)
		after, _ := i.random.drawn()
		draws = append(draws, after-drawn)
	}
	got := answers[0]
	p.last = got
	p.y.add(c.Src, got)
	if kind, failure := checkArguments(c, got); kind != "" {
		if failure == "" {
			p.y.excused(kind)
		}
		return failure
	}
	if got.err == "not supported" && answers[len(answers)-1].message == got.message {
		refusals := returningRefusals(t, o, c.Src, s, args, p.readOnly)
		if p.returnings && len(c.Mistyped) == 0 {
			// The profile writes no other value of a type that its place does not take.
			refusals = []string{wholeRealRule(t, o, s)}
		}
		if !slices.Contains(refusals, got.message) {
			return fail("the engine refuses it with %q, and the rules have %q", got.message, refusals)
		}
		if failure := judgeForm(c, got, func(kind string) { p.count(c.RefusalKind(p.refusalKindOf(c), kind)) }); failure != "" {
			return fail("%v", failure)
		}
		p.count("returning: refused for its types")
		return ""
	}
	if got.err == "" {
		// The statement ran, so the rules refuse none of the types of its RETURNING.
		_, columns := o.columns(t, writtenTable(s).Value)
		if refusals := stmttest.ReturningRefusals(columns, s, args); len(refusals) > 0 {
			return fail("the engine runs it, and the rules refuse it with one of %q", refusals)
		}
	}
	if insert, ok := s.(*stmt.Insert); ok && got.dflt != nil {
		if kind, failure := p.checkDefault(c, insert, args, got); kind != "" {
			if failure == "" {
				p.y.excused(kind)
			}
			return failure
		}
	}
	if insert, ok := s.(*stmt.Insert); ok && !p.readOnly {
		if rule := refusedBeforeEarly(t, o, c.Src, insert, args); rule != "" {
			return fail("the engine gives %q, and the rules refuse it with %q before any part of RETURNING", got.err, rule)
		}
	}
	w, err := returningWriteOf(t, o, c.Src, args, s, p.readOnly)
	if err != nil {
		return fail("the model does not hold the statement: %v", err)
	}
	for n, got := range answers {
		if failure := judgeReturning(w, got, events[n], c.Query); failure != "" {
			return fail("%v", failure)
		}
		// The bytes of a draw are a function of their number, so only the count of the draws tells whether
		// two rows share one.
		if want := stmttest.ReturningDraws(s, len(w.want.rows)); p.returnings && w.want.err == "" && draws[n] != want {
			return fail("it draws random bytes %v times, and its rows need %v", draws[n], want)
		}
	}
	p.y.compared()
	if p.returnings && c.Follows != "" && w.want.err == "" {
		p.count("returning: follows a refusal: " + c.Follows)
	}
	if w.plan != nil {
		w.plan.Kinds(w.want.err, w.want.rows, func(kind string) { p.count("returning: " + kind) })
	}
	if got.err == evaluationError || strings.HasPrefix(got.err, negativeZeroOf) {
		// An error of evaluation leaves the count of changes, and SQLite's own error sets it to 0.
		o.setChanges(t, before)
		p.prev = before
		if p.i.changes != before || !p.walking && p.other.changes != other {
			return fail("the instances count %v and %v changes after the error, and %v and %v before it", p.i.changes, p.other.changes, before, other)
		}
		return ""
	}
	if got.err != "" && w.plan != nil {
		o.setChanges(t, 0)
		w.changes = 0
	}
	p.prev = w.changes
	if p.i.changes != w.changes || !p.walking && p.other.changes != w.changes {
		return fail("the instances count %v and %v changes, and SQLite %v", p.i.changes, p.other.changes, w.changes)
	}
	return ""
}

// returningRefusals are the messages with which s4ql can refuse the statement s for a type or a value, by
// the rules of a select list for its RETURNING.
func returningRefusals(t testing.TB, o *oracle, src string, s stmt.Statement, args []any, readOnly bool) []string {
	t.Helper()
	table, columns := o.columns(t, writtenTable(s).Value)
	refusals := append(arithmeticRefusals(t, o, s, args, readOnly), stmttest.ReturningRefusals(columns, s, args)...)
	if insert, ok := s.(*stmt.Insert); ok {
		refusals = append(refusals, stmttest.UpsertRefusals(table, columns, insert, args, readOnly)...)
		positions, _ := stmttest.Positions(columns, insert)
		for at, column := range columns {
			if _, ok := stmttest.DefaultExpression(column.Type, column.Default); ok && !slices.Contains(positions, at) {
				refusals = append(refusals, stmttest.ComputedTypeRule(table, columns, insert, args))
			}
		}
		if rule := refusedBeforeEarly(t, o, src, insert, args); rule != "" && !readOnly {
			refusals = append(refusals, rule)
		}
	}
	return append(refusals, typeRule(t, o, src, args))
}

// writtenTable of the insert, the update, or the delete s.
func writtenTable(s stmt.Statement) stmt.Name {
	if insert, ok := s.(*stmt.Insert); ok {
		return insert.Table
	}
	return stmttest.OrTable(s)
}

// wholeRealRule is [stmttest.WholeRealRule] of the write s on the database of o.
func wholeRealRule(t testing.TB, o *oracle, s stmt.Statement) string {
	t.Helper()
	_, columns := o.columns(t, writtenTable(s).Value)
	return stmttest.WholeRealRule(columns, s)
}

// tooLong reports whether SQLite refuses to bind one of args for its length limit.
func (o *oracle) tooLong(args []any) bool {
	return o.limit > 0 && slices.ContainsFunc(args, func(a any) bool {
		s, _ := a.(string)
		b, _ := a.([]byte)
		return max(len(s), len(b)) > o.limit
	})
}

// refusedBeforeEarly is the refusal of a value of the insert s for its type where a part of its RETURNING
// fails before the first row, or "": then no NOT NULL comes before the refusal.
func refusedBeforeEarly(t testing.TB, o *oracle, src string, s *stmt.Insert, args []any) string {
	t.Helper()
	all := *s
	all.Conflict.Action = stmt.DoUpdate
	table, columns := o.columns(t, s.Table.Value)
	rule := stmttest.UpsertRowRule(table, columns, &all, args)
	if rule == "" || o.tooLong(args) || o.prepare(t, src) != nil || !stmttest.HoldsReturning(s) {
		return ""
	}
	if plan, err := stmttest.PlanReturning(src, s, args, o.joinRows(t)); err != nil || plan.Early == "" {
		return ""
	}
	return rule
}

// columnsOf the statement src that SQLite prepares, as an [answer] has them.
func columnsOf(t testing.TB, o *oracle, src string) string {
	t.Helper()
	s, err := o.c.Prepare(src)
	is.NotError(t, err, src)
	defer func() { _ = s.Finalize() }()
	var columns []string
	for i := range s.ColumnCount() {
		columns = append(columns, s.ColumnName(i)+" "+s.ColumnDeclType(i))
	}
	return strings.Join(columns, ", ")
}

func TestCheck_returning(t *testing.T) {
	t.Run("should check an insert, an update, or a delete with RETURNING as without it, and give the pass's error for a result column of RETURNING that it does not support", func(t *testing.T) {
		for _, c := range []struct {
			src string
			n   int
		}{
			{"insert into t1 (v1, v2) values (?, ?) returning v1", 2},
			{"update t1 set v2 = ? where v1 = ? returning v1, v2", 2},
			{"delete from t1 where v1 = ? returning *", 1},
			{" ; DELETE FROM t /* returning */ RETURNING \"returning\";", 0},
			{"insert into goqite (queue, body, timeout, priority) values (?, ?, ?, ?) returning id", 4},
			{"insert into t (k) values (?) on conflict (k) do update set v = ? where v < ? returning v + ?, k as id, *", 4},
			{"delete from t returning ?", 1},
		} {
			is.NotError(t, engine.Check(c.src, c.n), c.src)
			is.Error(t, engine.ErrArguments, engine.Check(c.src, c.n+1), c.src)
		}
		err := engine.Check("delete from t returning (select v from t)", 0)
		is.Error(t, stmt.ErrNotSupported, err)
		is.Equal(t, "s4ql: not supported: subquery in RETURNING (at offset 24)", err.Error())
	})
}

func TestPair_returning(t *testing.T) {
	t.Run("should hold a statement with RETURNING to the rules of its values and of its arguments, through Exec and Query", func(t *testing.T) {
		for _, src := range []string{"insert into t1 (v1) values ('x') returning v1", "update t1 set v1 = 'x' returning v1", "insert into t1 (v1) values (2) returning v1",
			"delete from t1 where v1 = 'x' returning *", "delete from t1 where v1 = ? returning *"} {
			for _, exec := range []bool{true, false} {
				y := tally{}
				p := newPair(t, newMemoryInstance(t), y)
				for _, s := range fuzzSetUp {
					is.Equal(t, "", p.step(stmttest.Call{Src: s, Supported: true}), s)
				}
				is.Equal(t, "", p.step(stmttest.Call{Src: src, Query: !exec, Supported: true}), src)
			}
		}
	})

	t.Run("should excuse a statement whose row of RETURNING is longer than its row in the table, which SQLite refuses under the lowered length limit, by SQLite's answer without the limit", func(t *testing.T) {
		for _, src := range []string{"delete from t where k = 1 returning b, b", "update t set k = 2 where k = 1 returning b, k, b", "insert into t (k, b) values (3, ?) returning b, b"} {
			y := tally{}
			p := newPair(t, newInstanceLimited(t, engine.Options{}, nil, stmttest.LengthLimit), y)
			// A blob of 85 hundredths of the limit, which fits a row, and twice in a row of RETURNING does not.
			long := []byte(strings.Repeat("v", 85*stmttest.LengthLimit/100))
			for _, c := range []stmttest.Call{{Src: "create table t (k int primary key, b blob) strict, without rowid", Supported: true},
				{Src: "insert into t (k, b) values (1, ?)", Args: []any{long}, Supported: true}} {
				is.Equal(t, "", p.step(c), c.Src)
			}
			var args []any
			if strings.Contains(src, "?") {
				args = []any{long}
			}
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Args: args, Query: true, Supported: true}), src)
			is.Equal(t, 1, y["excused: "+excusedReturningTooBig], src)
			is.Equal(t, p.o.state(t), p.i.state(), src)
		}

		// The record of the table holds an integral value of a REAL column as an integer, 0 in no byte,
		// and that of a row of RETURNING in eight, so SQLite refuses a row near the limit with
		// RETURNING * too, which names no column twice, as in sequence 16832 of TestDifferential.
		for _, src := range []string{"insert into c values (0.0, ?) returning *", "insert into c values (0.0, '" + strings.Repeat("x", 995) + "') returning *"} {
			y := tally{}
			p := newPair(t, newInstanceLimited(t, engine.Options{}, nil, stmttest.LengthLimit), y)
			c := stmttest.Call{Src: "create table c (a real not null, b text not null primary key) strict, without rowid", Supported: true}
			is.Equal(t, "", p.step(c), c.Src)
			var args []any
			if strings.Contains(src, "?") {
				args = []any{strings.Repeat("x", 995)}
			}
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Args: args, Query: true, Supported: true}), src)
			is.Equal(t, 1, y["excused: "+excusedReturningTooBig], src)
			is.Equal(t, p.o.state(t), p.i.state(), src)
		}

		// An update of two rows builds the row of RETURNING of the first before it checks the key of the
		// second, so SQLite refuses it for the length, and without RETURNING, and without the limit,
		// with UNIQUE, which s4ql gives, as in sequence 8782 of TestDifferential.
		for _, src := range []string{"update d set k = 0.0, p = ? returning p, p", "update d set k = 0.0, p = ? returning p, k, p"} {
			y := tally{}
			p := newPair(t, newInstanceLimited(t, engine.Options{}, nil, stmttest.LengthLimit), y)
			for _, c := range []stmttest.Call{{Src: "create table d (p blob not null, k real primary key not null) strict, without rowid", Supported: true},
				{Src: "insert into d (p, k) values (x'00', 1.0)", Supported: true}, {Src: "insert into d (p, k) values (x'00', 2.0)", Supported: true}} {
				is.Equal(t, "", p.step(c), c.Src)
			}
			args := []any{[]byte(strings.Repeat("x", 995))}
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Args: args, Query: true, Supported: true}), src)
			is.Equal(t, 1, y["excused: "+excusedReturningTooBig], src)
			is.Equal(t, p.o.state(t), p.i.state(), src)
		}
	})
}

func TestNewPlan_returning(t *testing.T) {
	t.Run("should plan RETURNING on an insert, an update, and a delete, and none on a statement without it", func(t *testing.T) {
		for _, c := range []struct{ src, want string }{
			{"insert into t (k, v) values (1, ?) returning k, V, k", "insert into t (k, v) returning k, V, k\n  values (1, ?1)\n"},
			{"insert into t values (1) returning *", "insert into t returning *\n  values (1)\n"},
			{"update t set v = 1 where k = 2 returning *", "update t set v = 1 returning *\n  filter k = 2\n    scan t\n"},
			{`delete from t returning "v"`, "delete from t returning \"v\"\n  scan t\n"},
			{"delete from t", "delete from t\n  scan t\n"},
		} {
			s, err := stmt.Check(c.src)
			is.NotError(t, err, c.src)
			is.Equal(t, c.want, engine.Format(engine.NewPlan(s)), c.src)
		}
	})
}

func TestReturningSpoolSQLite(t *testing.T) {
	for _, inTx := range []bool{false, true} {
		for n := range 6 {
			take, memory := []int{0, 1, 3}[n/2], returningMemories[n%2]
			i, o := newInstance(t, engine.Options{}), newOracle(t)
			i.e.SetReturningMemory(memory)
			const create = "create table t(k int primary key,v int default (2+3)) strict, without rowid"
			is.Equal(t, "", o.run(t, create).err)
			is.Equal(t, "", i.exec(create).err)
			if inTx {
				is.NotError(t, i.c.Begin(t.Context()))
				is.Equal(t, "", o.run(t, "begin").err)
			}
			for _, src := range []string{
				"insert into t(k) values(2) returning k,v",
				"insert into t(k) values(1) on conflict(k) do nothing returning *",
				"insert into t(k) values(1) on conflict(k) do update set v=v+excluded.v returning *",
				"insert into t(k) values(2) on conflict(k) do nothing returning *",
				"update t set v=v+k returning k,v",
				"delete from t returning k,v",
			} {
				want := o.run(t, src)
				is.Equal(t, "", want.err, src)
				rows, err := i.c.Query(t.Context(), src)
				is.NotError(t, err, src)
				var got []string
				if take > 0 {
					for row, err := range rows.All() {
						is.NotError(t, err)
						got = append(got, valueText(t, row[0])+","+valueText(t, row[1]))
						if len(got) == take {
							break
						}
					}
				}
				is.NotError(t, rows.Close())
				is.EqualSlice(t, want.rows[:min(take, len(want.rows))], got, src)
				const check = "select k,v from t order by k"
				state := i.query(check)
				is.Equal(t, "", state.err)
				is.EqualSlice(t, o.run(t, check).rows, state.rows, src)
			}
			if inTx {
				is.NotError(t, i.c.Commit(t.Context()))
				is.Equal(t, "", o.run(t, "commit").err)
			}
			is.Equal(t, o.state(t), i.state())
		}
	}
}

func TestReturningSpoolRollback(t *testing.T) {
	i := newInstance(t, engine.Options{})
	for _, src := range []string{"create table t(k int primary key) strict, without rowid", "insert into t values(1)", "insert into t values(2)"} {
		is.Equal(t, "", i.exec(src).err)
	}
	for n := range 4 {
		partial := n < 2
		i.e.SetReturningMemory(returningMemories[n%2])
		is.NotError(t, i.c.Begin(t.Context()))
		rows, err := i.c.Query(t.Context(), "delete from t returning k")
		is.NotError(t, err)
		if partial {
			n := 0
			for row, err := range rows.All() {
				if n == 0 {
					is.NotError(t, err)
					is.NotError(t, i.c.Rollback(t.Context()))
				} else {
					is.Error(t, engine.ErrTxDone, err)
					is.True(t, row == nil)
				}
				n++
			}
			is.Equal(t, 2, n)
		} else {
			is.NotError(t, i.c.Rollback(t.Context()))
			for _, err := range rows.All() {
				is.NotError(t, err)
				t.Fatal("row after rollback")
			}
		}
		is.NotError(t, rows.Close())
		is.EqualSlice(t, []string{"1", "2"}, i.query("select k from t order by k").rows)
	}
}

func TestReturningMemory(t *testing.T) {
	t.Run("should be 64 KiB for an engine on the core", func(t *testing.T) {
		// The engine of an instance of the tests draws its size.
		i := newInstance(t, engine.Options{})
		is.Equal(t, int64(64<<10), engine.New(i.d, i.host, engine.Options{}).ReturningMemory())
	})

	t.Run("should give the same rows, order, errors, event, and state whether the rows are in memory or in a database, without and under a limit", func(t *testing.T) {
		// A row of a small k and the v of the first inserts is 1018 bytes with its number, so that the
		// memories below are one byte under, at, and one over the size of one, two, and six rows.
		const row = 1018
		keys := []int{1, 2, 4, 8, 16, 32}
		statements := []string{
			"update t set v = v returning *",
			// The new key of the fifth row exists.
			"update t set k = k + 16 returning *",
			"insert into t values (64, 'a') returning *",
			"insert into t values (1, 'b') returning *",
			"insert into t values (1, 'b') on conflict (k) do update set v = excluded.v returning v, k, v",
			"insert into t values (1, 'b') on conflict (k) do nothing returning *",
			"update t set k = k * 100 where k > 2 returning k",
			"update t set v = null where k > 2 returning *",
			"delete from t where k = 1000 returning *",
			"delete from t where nope = 1 returning *",
			"delete from t returning nope",
			"delete from t returning k + 1",
			"delete from t where k > 500 returning v, v",
			"delete from t returning *",
		}
		run := func(memory, limit int64, inTx bool) []string {
			h := &events{}
			i := &instance{t: t, host: sim.NewFree(sim.Buggify{}), dir: t.TempDir(), spoolLimit: limit}
			i.store = simstore.New(i.host, simstore.Options{})
			options := engine.Options{Logger: slog.New(h)}
			i.open(true, options)
			defer func() {
				i.close()
				is.NotError(t, i.c.Close(t.Context()))
			}()
			i.e.SetReturningMemory(memory)
			is.Equal(t, "", i.exec("create table t (k int primary key, v text not null) strict, without rowid").err)
			for _, k := range keys {
				is.Equal(t, "", i.exec(fmt.Sprintf("insert into t values (%v, '%v')", k, strings.Repeat("x", 1000))).err)
			}
			if inTx {
				is.NotError(t, i.c.Begin(t.Context()))
			}
			var out []string
			for _, src := range statements {
				rows, err := i.c.Query(t.Context(), src)
				got := []string{fmt.Sprint(err)}
				if err == nil {
					for row, err := range rows.All() {
						is.NotError(t, err)
						got = append(got, fmt.Sprint(row))
					}
					is.NotError(t, rows.Close())
				}
				e, _ := h.last(t)
				out = append(out, strings.Join(got, "\n")+"\n"+strings.Join([]string{e[engine.AttrOutcome], e[engine.AttrRows], e["statement.spool_rows"], e["statement.spool_bytes"], e["statement.sort_bytes"]}, " "))
			}
			if inTx {
				is.NotError(t, i.c.Commit(t.Context()))
			}
			return append(out, i.state(), fmt.Sprint(logAnnotations(t, i.store)))
		}
		memories := []int64{0, row - 1, row, row + 1, 2*row - 1, 2 * row, 2*row + 1, 6*row - 1, 6 * row, 6*row + 1}
		limits := []int64{0, 11, 12, 25, row - 1, row, 3 * row, 6*row - 1, 6 * row}
		refused := 0
		for n, limit := range limits {
			for _, inTx := range []bool{false, true} {
				want := run(math.MaxInt64, limit, inTx)
				if limit == 0 {
					is.True(t, strings.HasSuffix(want[0], fmt.Sprint("ok 6 6 ", 6*row, " ")), want[0])
					is.True(t, strings.Contains(strings.SplitN(want[0], "\n", 3)[1], "integer:1"), want[0][:100])
					is.True(t, strings.HasPrefix(want[1], "UNIQUE constraint failed: t.k"), want[1])
				}
				for _, a := range want {
					if strings.HasPrefix(a, core.ErrSpoolLimit.Error()) {
						refused++
					}
				}
				for m, memory := range memories {
					if m > 0 && (m+n)%3 != 0 {
						// Every limit meets no memory, and a third of the others.
						continue
					}
					is.EqualSlice(t, want, run(memory, limit, inTx), fmt.Sprint("memory ", memory, ", limit ", limit, ", transaction ", inTx))
				}
			}
		}
		is.True(t, refused > 0)
	})

	t.Run("should still give the rows in memory and in a database once the context of the statement has ended", func(t *testing.T) {
		for _, memory := range returningMemories {
			i := newInstance(t, engine.Options{})
			i.e.SetReturningMemory(memory)
			is.Equal(t, "", i.exec("create table t (k int primary key) strict, without rowid").err)
			ctx, cancel := context.WithCancel(t.Context())
			for k := range int64(3) {
				is.Equal(t, "", i.exec("insert into t values (?)", k).err)
			}
			rows, err := i.c.Query(ctx, "update t set k = k returning k")
			is.NotError(t, err)
			cancel()
			n := 0
			for _, err := range rows.All() {
				is.NotError(t, err)
				n++
			}
			is.Equal(t, 3, n)
			is.NotError(t, rows.Close())
		}
	})

	t.Run("should give what SQLite gives for drawn statements, each with its rows in memory, in a database, or moved from one to the other", func(t *testing.T) {
		const seeds, steps = 6, 50
		var ran, several, failed int
		moved := map[string]int{}
		for seed := range uint64(seeds) {
			r := rand.New(rand.NewPCG(seed, 364))
			i, o := newInstanceBuffered(t, engine.Options{}, 0, seed+1), newOracle(t)
			for _, src := range []string{
				"create table t (k int primary key, a int, b text default ('d' || 'e'), c real not null default 1.5, d blob default x'0102') strict, without rowid",
				"create index ia on t (a)", "create index ib on t (b desc, a)",
			} {
				is.Equal(t, "", o.run(t, src).err)
				is.Equal(t, "", i.exec(src).err)
			}
			inTx := false
			for range steps {
				if r.IntN(6) == 0 {
					end := []string{"commit", "rollback"}[r.IntN(2)]
					switch {
					case !inTx:
						is.NotError(t, i.c.Begin(t.Context()))
						end = "begin"
					case end == "commit":
						is.NotError(t, i.c.Commit(t.Context()))
					default:
						is.NotError(t, i.c.Rollback(t.Context()))
					}
					is.Equal(t, "", o.run(t, end).err)
					inTx = !inTx
				}
				memory := []int64{0, int64(20 + r.IntN(400)), math.MaxInt64}[r.IntN(3)]
				i.e.SetReturningMemory(memory)
				src := returningStatement(r)
				got := i.query(src)
				want := o.run(t, src)
				is.Equal(t, want.err, got.err, src)
				is.Equal(t, want.columns, got.columns, src)
				if got.err != "" {
					failed++
				} else {
					ran++
					if len(want.rows) > 1 {
						several++
						moved[fmt.Sprint(memory == 0, memory == math.MaxInt64)]++
					}
					is.EqualSlice(t, want.rows, got.rows, src)
				}
				if !inTx {
					is.Equal(t, o.state(t), i.state(), src)
				}
			}
			if inTx {
				is.NotError(t, i.c.Commit(t.Context()))
				is.Equal(t, "", o.run(t, "commit").err)
			}
			is.Equal(t, o.state(t), i.state())
			i.restart(true, engine.Options{})
			is.Equal(t, o.state(t), i.state())
		}
		t.Logf("%v statements succeeded, %v of them with several rows (%v by where their rows were), and %v failed", ran, several, moved, failed)
		is.True(t, several > 0 && failed > 0 && len(moved) == 3)
	})
}

// returningStatement draws an insert, an upsert, an update, or a delete with RETURNING on the table
// t (k int primary key, a int, b text, c real, d blob), whose keys are small, so that statements
// meet the rows of those before them.
func returningStatement(r *rand.Rand) string {
	pick := func(vs ...string) string { return vs[r.IntN(len(vs))] }
	num := func() string { return fmt.Sprint(r.IntN(14)) }
	value := func(column string) string {
		switch column {
		case "k":
			return fmt.Sprint(r.IntN(28))
		case "a":
			return pick(num(), num(), "null")
		case "b":
			return pick("'b"+num()+"'", "null", "''", "'é'", "'"+strings.Repeat("long", r.IntN(50))+"'")
		case "c":
			return pick("0.0", "-0.0", "1e300", num()+".25")
		}
		return pick("x''", "x'00ff'", "null")
	}
	returning := " returning " + pick("*", "k", "k, a", "b, k, b", "c, d, k", "d, k, a", "a, b, c, d, k")
	where := pick("", "", " where k = "+num(), " where a = "+num(), " where a > "+num(), " where a < "+num()+" and k > "+num(),
		" where b = 'b"+num()+"'", " where b is null", " where k >= "+num(), " where k in ("+num()+", "+num()+", "+num()+")") + returning
	switch r.IntN(15) {
	case 0, 1, 2, 3, 4, 5, 6:
		columns := strings.Split(pick("k", "k,a", "k,a,b", "k,c,d", "k,a,b,c,d", "b,k"), ",")
		var vs []string
		for _, c := range columns {
			vs = append(vs, value(c))
		}
		return "insert into t (" + strings.Join(columns, ", ") + ") values (" + strings.Join(vs, ", ") + ")" + returning
	case 7, 8:
		return "insert into t (k, a, b) values (" + num() + ", " + value("a") + ", " + value("b") + ") on conflict (k) do " +
			pick("nothing", "update set a = excluded.a", "update set a = a + 1, b = excluded.b", "update set b = excluded.b where a > "+num(), "update set c = c + 1.5") + returning
	case 9, 10, 11:
		return "update t set " + pick("a = a + 1", "b = 'b"+num()+"'", "c = c + 0.5", "a = "+num()+", b = null", "d = x'aa'", "a = k, c = 2.0", "c = 0.0") + where
	case 12, 13:
		return "update t set " + pick("k = k + 20", "k = k + 1", "k = k - 1", "k = k * 2 + 1, a = k", "k = -k", "k = a") + where
	}
	return "delete from t" + where
}
