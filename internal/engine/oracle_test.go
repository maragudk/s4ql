package engine_test

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// invented is a wrong answer that no rule of s4ql and no order of SQLite gives for the statements of
// [TestPair_invented].
type invented struct {
	name   string
	answer answer
}

// inventedAnswers are the answers that the five excuses of docs/research/oracle-drift-2026-12-25.md took
// where no model held a statement: rows beside an error of SQLite, an error of evaluation, a text that is
// too long, a refusal, and a refusal by a part of its message.
func inventedAnswers() []invented {
	refused := func(what string) answer {
		return answer{err: "not supported", message: (&stmt.NotSupportedError{What: what, Offset: 7}).Error()}
	}
	failed := func(kind error, op stmt.ExpressionKind) answer {
		ee := &expr.Error{Kind: kind, Op: op, Span: stmt.Span{Start: 7, End: 12}}
		return answer{err: evaluationError, message: ee.Error(), eval: ee}
	}
	return []invented{
		{"rows", answer{columns: "k INT", rows: []string{"999", "999"}}},
		{"a division by zero", failed(expr.ErrDivisionByZero, stmt.ExprDivide)},
		{"an overflow", failed(expr.ErrOverflow, stmt.ExprAdd)},
		{"an overflow of a sum", answer{err: "1/1: integer overflow"}},
		{"a text that is too long", answer{err: tooBig}},
		{"a refusal", refused("sheep")},
		{"a refusal of a comparison of equal types", refused("k INT compared with a value of type INT")},
	}
}

func TestPair_queryDeclaration(t *testing.T) {
	// mixed-26080, several-17038 and several-15630 query several statements.
	// SQLite skips the first declaration only on the populated database.
	const first = "create table if not exists t (a int primary key, A text) strict, without rowid"
	const want = "1/1: duplicate column name: A"
	c := stmttest.Call{Src: first + "; select ?", Statements: 2, Query: true, Args: []any{int64(1)}}
	newPairWithTable := func(t *testing.T) *pair {
		t.Helper()
		p := newPair(t, newInstance(t, engine.Options{}), tally{})
		is.Equal(t, "", p.step(stmttest.Call{Src: "create table t (k int primary key) strict, without rowid", Supported: true}))
		return p
	}
	t.Run("should compare the first declaration with SQLite on the empty database for a query of several statements", func(t *testing.T) {
		p := newPairWithTable(t)
		is.True(t, p.o.prepare(t, c.Src) == nil)
		is.Equal(t, want, sqliteText(t, p.empty.prepare(t, c.Src)))
		before := p.y[comparedWithSQLite]
		is.Equal(t, "", p.step(c))
		is.Equal(t, want, p.last.err)
		is.Equal(t, before+1, p.y[comparedWithSQLite])
		// In an Exec the statements run one at a time against the actual schema.
		is.Equal(t, "", p.step(stmttest.Call{Src: first + "; insert into t values (1)", Statements: 2, Each: true, Supports: []bool{true, true}}))
	})
	for _, wrong := range []invented{
		{"success", answer{}},
		{"a refusal", answer{err: "not supported"}},
		{"a different message", answer{err: "1/1: duplicate column name: a", offset: -1}},
		{"a different extended code", answer{err: "1/257: duplicate column name: A", offset: -1}},
		{"a different offset", answer{err: want, offset: 0}},
	} {
		t.Run("should reject "+wrong.name+" even if SQLite accepts the declaration on the populated database", func(t *testing.T) {
			p := newPairWithTable(t)
			for _, i := range []*instance{p.i, p.other} {
				i.overlay = func(string, answer) answer { return wrong.answer }
			}
			is.True(t, p.step(c) != "")
		})
	}
}

func TestPair_invented(t *testing.T) {
	big := []any{strings.Repeat("a", 600), strings.Repeat("a", 600)}
	one := []any{int64(1), int64(1)}
	tests := []struct {
		name string
		src  string
		args []any
	}{
		{name: "condition between values", src: "select k from t where ? = ? and k = 99 and s || (? || ?) = 'x'", args: append(one[:2:2], big...)},
		{name: "division beside a condition between values", src: "select k from t where ? = ? and a / k = 1 order by k", args: one},
		{name: "join with a sum in a subquery", src: "select t.k from t join u on u.k = t.k where t.a / t.k = 1 and t.k < (select sum(k) from u) order by t.k"},
		{name: "join with a sum in a subquery and a long text", src: "select t.k from t join u on u.k = t.k where t.k = 99 and t.k < (select sum(k) from u) and t.s || (? || ?) = 'x'", args: big},
		{name: "body", src: "select k from (select k, a, s from t) where a / k = 1 order by 1"},
		{name: "body with a long text", src: "select k from (select k, a, s from t) where k = 99 and s || (? || ?) = 'x'", args: big},
		{name: "distinct", src: "select distinct a from t where a / k = 1 order by 1"},
		{name: "distinct with a long text", src: "select distinct a from t where k = 99 and s || (? || ?) = 'x'", args: big},
		{name: "window with a long text", src: "select k, row_number() over (order by k) from t where k = 99 and s || (? || ?) = 'x'", args: big},
		{name: "or with a long text", src: "select k from t where k = 99 and (k = 2 or s || (? || ?) = 'x')", args: big},
		{name: "groups with a long text", src: "select a, count(*) from t where k = 99 and s || (? || ?) = 'x' group by a", args: big},
		{name: "window", src: "select k, row_number() over (order by k) from t where a / k = 1 order by k"},
		{name: "or", src: "select k from t where a / k = 1 or k = 2 order by k"},
		{name: "correlated subquery", src: "select k from t where exists (select 1 from u where u.k = t.k) and a / k = 1 order by k"},
		{name: "correlated subquery with a long text", src: "select k from t where k = 99 and exists (select 1 from u where u.k = t.k and t.s || (? || ?) = 'x')", args: big},
		{name: "groups", src: "select a, count(*) from t where a / k = 1 group by a order by a"},
		{name: "update", src: "update t set a = 1 where ? = ? and a / k = 1", args: one},
		{name: "column alone", src: "select k from t where k = 1"},
		{name: "form that the pass refuses", src: "select k from t natural join u"},
	}
	for _, test := range tests {
		t.Run("should refuse every invented answer for a "+test.name, func(t *testing.T) {
			c := stmttest.Call{Src: test.src, Args: test.args, Query: strings.HasPrefix(test.src, "select")}
			// The statement runs once without an overlay, so that what the oracle refuses is the answer and not
			// the statement.
			if failure := newInventedPair(t).step(c); failure != "" {
				t.Fatal(failure)
			}
			var taken []string
			for _, wrong := range inventedAnswers() {
				p := newInventedPair(t)
				for _, i := range []*instance{p.i, p.other} {
					i.overlay = func(string, answer) answer { return wrong.answer }
				}
				if p.step(c) == "" {
					taken = append(taken, wrong.name)
				}
			}
			is.Equal(t, 0, len(taken), fmt.Sprintf("%q takes %q", c.Src, taken))
		})
	}
}

// The rows that a select gives before its error are SQLite's rows for the values that do not fail.
func TestPair_rowsBeforeError(t *testing.T) {
	for _, test := range []struct {
		src  string
		args []any
	}{
		{src: "select k from t where k = 1 or 6 / (k - 2) > 0 order by k"},
		{src: "select k from t where k = 1 or s like ? escape ? order by k", args: []any{"%", "ab"}},
	} {
		t.Run("should refuse a row before the error that SQLite does not have for "+test.src, func(t *testing.T) {
			c := stmttest.Call{Src: test.src, Args: test.args, Query: true}
			p := newInventedPair(t)
			is.Equal(t, "", p.step(c))
			is.EqualSlice(t, []string{"1"}, p.last.before)
			for _, before := range [][]string{{"2"}, {"1", "1"}} {
				p := newInventedPair(t)
				for _, i := range []*instance{p.i, p.other} {
					i.overlay = func(_ string, a answer) answer {
						a.before = before
						return a
					}
				}
				is.True(t, strings.Contains(p.step(c), "before its error"), fmt.Sprint(before))
			}
		})
	}
}

// SQLite's own answer does not pass where s4ql must refuse the statement or fail, and neither do its rows in another
// order or before an error that comes before every row.
func TestPair_sqliteAnswer(t *testing.T) {
	big := []any{strings.Repeat("a", 600), strings.Repeat("b", 600)}
	turned := func(a answer) answer {
		slices.Reverse(a.rows)
		return a
	}
	for _, test := range []struct {
		name, src string
		args      []any
		// other changes SQLite's answer, or is nil.
		other func(answer) answer
	}{
		{name: "a refusal by the types of a join", src: "select t.k from t join u on u.k = t.k where t.s = 1"},
		{name: "a refusal by the types of a REAL column", src: "select r.k from (select k, r from r) as r where r.r = 'a'"},
		{name: "a division by zero of a result column of a join", src: "select 1 / (t.k - 1) from t join u on u.k = t.k where t.s || t.s <> 'z' order by t.k"},
		{name: "a division by zero of a condition of a join", src: "select t.k from t join u on u.k = t.k where 1 / (t.k - 1) > 0 and t.s || t.s <> 'z' order by t.k"},
		{name: "an integer overflow of a REAL table", src: "select r.k, r.r, 9223372036854775807 + r.k from r order by k"},
		{name: "a division by zero of an expression without a column", src: "select k, r from r where 1 / ? = k", args: []any{int64(0)}},
		{name: "a division by zero before a condition on a later column of an index", src: "select k, r from i where h / g > 0 and h = 2 order by k"},
		{name: "a division by zero under a LIMIT that cuts no row", src: "select k, r from i where h / g > 0 order by k limit 5"},
		{name: "a division by zero before a condition behind an equality of two columns", src: "select k, r from i where ? = ? and h / g > 0 and g = k and h = 2 order by k", args: []any{int64(1), int64(1)}},
		{name: "a division by zero in a body before a condition behind an equality of two columns", src: "select x.k, x.r from (select k, g, h, r from i) as x where x.h / x.g > 0 and x.g = x.k and x.h = 2 order by 1"},
		{name: "a division by zero before a condition behind an equality of another select", src: "select k, r from i where h / g > 0 and h = 2 and k in (select k from i as y where y.g = 1) order by k"},
		{name: "a document that is JSON5 of a join", src: "select d.k, d.j -> '$.a', d.r from d join t on t.k = d.k where t.s || t.s <> 'z' order by d.k"},
		{name: "a document that is JSON5 of a condition of an ON", src: "select t.k from t join d on d.k = t.k and d.j -> '$.a' <> '2' where t.s || t.s <> 'z' order by t.k"},
		{name: "a boolean in a CAST to TEXT", src: "select d.k, cast(d.j ->> '$.a' as text), d.r from d join t on t.k = d.k where t.s || t.s <> 'z' and d.k = 2"},
		{name: "a division by zero in an ON", src: "select t.k from t join u on u.k = t.k and 1 / (t.k - 1) > 0 where t.s || t.s <> 'z' and t.k < (select sum(k) from u) order by t.k"},
		{name: "a division by zero without a column under a LIMIT of 0", src: "select k, r from r where ? = ? and 1 / ? = k order by k limit 0", args: []any{int64(1), int64(1), int64(0)}},
		{name: "a division by zero of a body without a column under a LIMIT of 0", src: "select x.k, x.r from (select k, r from r) as x where 1 / ? = x.k order by x.k limit 0", args: []any{int64(0)}},
		{name: "a text that is too long under a LIMIT of 0", src: "select x.k from (select k, r from r) as x where 'a' = lower(? || ?) order by x.k limit 0", args: big},
		{name: "a document that is JSON5 of a condition that a row passes before the ON", src: "select t.k from t join d on d.k = t.k and d.r + t.k > 5.0 where d.j -> '$.a' <> '2' order by t.k"},
		{name: "a document that is JSON5 in an IN under a LIMIT", src: "select x.k, x.r from (select k, j, r from d) as x where x.j -> '$.a' in ('1', '2') order by x.k limit 1"},
		{name: "a document that is JSON5 in a function that chooses", src: "select d.k, d.r, coalesce(d.j -> '$.a', 'x') from d join t on t.k = d.k where t.s || t.s <> 'z' order by d.k, t.k limit 1"},
		{name: "a division by zero of a row that sorts before those of a LIMIT", src: "select k, r from i where h / g > 0 order by k limit 1"},
		{name: "a division by zero before a second IN on a column of an index", src: "select k, r from i where ? = ? and h / g > 0 and g in (0, 1) and h in (2, 3) order by k", args: []any{int64(1), int64(1)}},
		{name: "a division by zero before a condition that a subquery compares with a column of an index", src: "select t.k, t.r from i as t where t.h / t.g > 0 and t.h = 2 and exists (select 1 from i as q where q.g = t.g) order by k"},
		{name: "a division by zero without a column of a join", src: "select t.k, d.r from t join d on d.k = t.k where 1 / ? = 1 order by t.k", args: []any{int64(0)}},
		{name: "the order by the position of a column whose alias is another column", src: "select k as h, h as k, r from (select k, h, r from j) order by 1", other: func(a answer) answer {
			a.rows[1], a.rows[2] = a.rows[2], a.rows[1]
			return a
		}},
		{name: "a row before a refusal", src: "select k, r from r where r = 'a'", other: func(answer) answer {
			return answer{err: "not supported", message: "s4ql: not supported: a string literal compared with the column r.r of type REAL", before: []string{"1,real 1.5"}}
		}},
		{name: "the order by the position of a column", src: "select x.k, x.r from (select k, r from r) as x order by 2, 1", other: turned},
		{name: "the order of a body", src: "select x.k, x.r from (select k, r from r) as x order by x.r desc, x.k", other: turned},
		{name: "the order of a REAL column", src: "select k from r where r + 1.0 > 0.0 order by r, k", other: turned},
		{name: "the error of a LIKE in a merged body under a LIMIT of 0", src: "select x.k from (select k, s from t where s like 'a' escape ?) as x order by x.k limit 0", args: []any{"ab"}},
		{name: "the error of a LIKE in a body of a merged body under a LIMIT of 0", src: "with x as (select k, s from t where s like 'a' escape ?), y as (select k from x where k > 0) select k from y order by k limit 0", args: []any{"ab"}},
		{name: "a row before the error of a LIMIT of 0", src: "select x.k from (select k, r from r) as x where 'a' = lower(? || ?) order by x.k limit 0", args: big,
			other: func(answer) answer {
				return answer{err: tooBig, message: "string or blob too big", before: []string{"1"}}
			}},
	} {
		t.Run("should not pass for "+test.name, func(t *testing.T) {
			c := stmttest.Call{Src: test.src, Args: test.args, Query: true}
			step := func(overlay func(p *pair) func(string, answer) answer) string {
				p := newInventedPair(t)
				p.i.overlay, p.other.overlay = overlay(p), overlay(p)
				return p.step(c)
			}
			is.Equal(t, "", step(func(*pair) func(string, answer) answer {
				return func(_ string, a answer) answer {
					is.Equal(t, strings.Contains(test.name, "refusal"), a.err == "not supported", a.message)
					return a
				}
			}))
			is.True(t, step(func(p *pair) func(string, answer) answer {
				theirs := p.o.unlimited(t, test.src, oracleArgs(test.args)...)
				if test.other != nil {
					theirs = test.other(theirs)
				}
				return func(string, answer) answer { return theirs }
			}) != "", "the pair takes it")
		})
	}
}

// What the judge must take: the engine's own answers to statements whose error a stricter judge would demand.
func TestPair_ownAnswer(t *testing.T) {
	for _, test := range []struct {
		name, src string
		args      []any
	}{
		{"rows of an IN on a column of an index that leaves out the row that fails", "select k, r from i where ? = ? and h / g > 0 and g in (0, 1) and h = 2 order by k", []any{int64(1), int64(1)}},
		{"rows under a LIMIT that stops before a row that fails", "select k, r from i where h / g > 0 order by k desc limit 1", nil},
		{"the error of a document in the WHERE of a join, of a row that the ON drops", "select t.k from t join d on d.k = t.k and d.r + t.k > 5.0 where d.j -> '$.a' <> '2' order by t.k", nil},
		{"a delete whose subquery reads by an index", "delete from r where k in (select k from i where g = 0 and 1 / (k - 1) > 0 and h = 5)", nil},
		{"an update whose EXISTS has a result column without a column that fails, which nothing computes", "update r set r = 1.0 where exists (select -1.7976931348623157e308 - 1e308 from r where k <> 9 limit 0) and exists (select * from r)", nil},
		{"a delete whose EXISTS has a result column without a column that fails, which nothing computes", "delete from r where exists (select 1 / (1 - 1) from r where k <> 9) and r = 9.5", nil},
		{"an update whose CASE has a branch without a column that fails, which nothing computes", "update r set r = case when 1 = 2 then 1.0 / (1 - 1) else r end where k = 99", nil},
		{"a delete whose CASE has a branch without a column that fails, which nothing computes", "delete from r where case when 1 = 2 then 1 / (1 - 1) else 0 end = 1", nil},
		{"the error of a LIKE in a merged body of a join under a LIMIT of 0", "select t.k from t join (select k, s from t where s like 'a' escape ?) as x on x.k = t.k order by t.k limit 0", []any{"ab"}},
		{"the error of a LIKE in a merged body that computes a value under a LIMIT of 0", "select x.k, x.b from (select k, a + 1 as b from t where s like 'a' escape ?) as x order by x.k limit 0", []any{"ab"}},
		{"no row for a LIMIT of 0 around a LIKE that fails in a streamed body", "select x.k from (select distinct k, s from t where s like 'a' escape ?) as x order by x.k limit 0", []any{"ab"}},
		{"no row for a LIMIT of 0 around a LIKE that fails in a streamed body of a merged one", "select y.k from (select x.k from (select distinct k, s from t where s like 'a' escape ?) as x where x.k > 0) as y order by y.k limit 0", []any{"ab"}},
		{"no row for a LIMIT of 0 around a LIKE that fails in a body that a subquery names", "select x.k from (select k, s from t where s like 'a' escape ?) as x where x.k in (select k from u where k = x.k) order by x.k limit 0", []any{"ab"}},
		{"no row for a LIMIT of 0, whose result column without a column fails", "select x.k, x.r, 1 / ? from (select k, r from r) as x order by x.k limit 0", []any{int64(0)}},
		{"no row for a LIMIT of 0, whose result column of a document fails", "select x.k, x.r, cast(? as text) -> '$.a' from (select k, r from r) as x order by x.k limit 0", []any{"{"}},
		{"the error of an operator in a document that is no JSON", "select t.k from t join u on u.k = t.k where t.s || t.s <> 'z' and ('{' || cast(9223372036854775807 + t.k as text)) -> '$.a' = '1' order by t.k", nil},
	} {
		t.Run("should take "+test.name, func(t *testing.T) {
			p, c := newInventedPair(t), stmttest.Call{Src: test.src, Args: test.args, Query: strings.HasPrefix(test.src, "select")}
			is.Equal(t, "", p.step(c))
			// A write here changes no row, so its answer is also that of the state after it. A model can hold it.
			is.Equal(t, "", judgeText(t, p.o, c, stmtOf(c.Src), p.last))
		})
	}
}

// An error that names something else than SQLite finds, or rows before an error that hold the one that fails.
func TestPair_changedError(t *testing.T) {
	for _, test := range []struct {
		name, src string
		args      []any
		change    func(a *answer)
	}{
		{"the type of a value in a document", "select d.k, d.r, cast(d.j ->> '$.a' as text) from d join t on t.k = d.k where t.s || t.s <> 'z' and d.k = 2", nil,
			func(a *answer) { a.message = strings.Replace(a.message, "a boolean", "an object", 1) }},
		{"the path of a value in a document", "select d.k, d.r, cast(d.j ->> '$.a' as text) from d join t on t.k = d.k where t.s || t.s <> 'z' and d.k = 2", nil,
			func(a *answer) { a.message = strings.Replace(a.message, "$.a", "$.b", 1) }},
		{"the row that fails in an IN before the error of a document", "select d.k, d.r from d join t on t.k = d.k where t.s || t.s <> 'z' and d.j -> '$.a' in ('1', 'true') order by d.k", nil,
			func(a *answer) { a.before = []string{"1,real 1"} }},
		{"the row that fails in a LIKE before the error of a document", "select d.k, d.r from d join t on t.k = d.k where t.s || t.s <> 'z' and d.j -> '$.a' like '1' order by d.k", nil,
			func(a *answer) { a.before = []string{"1,real 1"} }},
		{"the row that fails in an IN after an equal element before the error", "select k, r from i where ? = ? and k in (k, 6 / g) order by k", []any{int64(1), int64(1)},
			func(a *answer) { a.before = []string{"1,real 1.5"} }},
	} {
		t.Run("should refuse "+test.name, func(t *testing.T) {
			c := stmttest.Call{Src: test.src, Args: test.args, Query: true}
			is.Equal(t, "", newInventedPair(t).step(c))
			p := newInventedPair(t)
			for _, i := range []*instance{p.i, p.other} {
				i.overlay = func(_ string, a answer) answer {
					before := fmt.Sprint(a, a.message, a.before)
					test.change(&a)
					is.True(t, before != fmt.Sprint(a, a.message, a.before), "the change changes nothing of "+before)
					return a
				}
			}
			is.True(t, p.step(c) != "", "the pair takes it")
		})
	}
}

// SQLite writes each row of the select before it computes the next one, and s4ql computes them all first.
func TestJudgeText_selectBeforeWrite(t *testing.T) {
	o := newOracle(t)
	for _, src := range []string{"create table d (k int primary key, n real) strict, without rowid", "create table g (k int primary key, h int not null, n int not null) strict, without rowid",
		"insert into d values (1, 1.0)", "insert into g values (1, 1, 1), (2, 2, 9223372036854775807), (3, 2, 1)"} {
		is.Equal(t, "", o.run(t, src).err)
	}
	const overflow = "1/1: integer overflow"
	for _, c := range []struct {
		name, src string
		wrong     bool
	}{
		{"should take the overflow of a later group than the one whose key is there", "insert into d select h, total(n) from g where true group by h", false},
		{"should not take one that no group has", "insert into d select h, total(n) from g where h = 1 group by h", true},
		{"should not take one of an insert of values", "insert into d values (1, 2.0)", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, err := stmt.Check(c.src)
			is.NotError(t, err)
			is.Equal(t, "19/1555: UNIQUE constraint failed: d.k", o.trial(t, c.src, nil, false).err)
			failure := judgeText(t, o, stmttest.Call{Src: c.src, Supported: true}, s, answer{err: overflow, message: overflow, offset: -1})
			is.Equal(t, c.wrong, failure != "", failure)
		})
	}
}

// A difference that no entry holds is kept until the end of the step, whatever the next instance gives.
func TestOracle_disagrees(t *testing.T) {
	for _, src := range []string{"select k from t", "select count(*) from t"} {
		t.Run("should keep an unknown difference of "+src, func(t *testing.T) {
			p := newInventedPair(t)
			textAnswer(t, p.o, src, nil, answer{err: "19/1555: UNIQUE constraint failed: t.k", offset: -1})
			textAnswer(t, p.o, src, nil, p.o.unlimited(t, src))
			is.True(t, strings.Contains(p.o.unknown, "UNIQUE"), p.o.unknown)
		})
	}
}

// An error of the right kind at the second of two operators that have it passes neither.
func TestPair_firstDue(t *testing.T) {
	// The row of k = 1 fails at the first operator, and that of k = 2 at the second.
	for _, src := range []string{"select k from t where 6 / (k - 1) <> 99 and 6 / (k - 2) <> 99 order by k limit 5", "select k from t where s <> 'z' and 6 / (k - 1) <> 99 and 6 / (k - 2) <> 99 order by k limit 5"} {
		t.Run("should refuse the second of two errors of "+src, func(t *testing.T) {
			c := stmttest.Call{Src: src, Query: true}
			is.Equal(t, "", newInventedPair(t).step(c))
			p := newInventedPair(t)
			for _, i := range []*instance{p.i, p.other} {
				i.overlay = func(_ string, a answer) answer {
					ee := *a.eval
					by := strings.LastIndex(src, "6 / ") - strings.Index(src, "6 / ")
					ee.Span.Start, ee.Span.End = ee.Span.Start+by, ee.Span.End+by
					a.eval, a.message = &ee, ee.Error()
					return a
				}
			}
			is.True(t, p.step(c) != "", "the pair takes the error at the second operator")
		})
	}
}

// newInventedPair gives a pair with a length limit of 1,000 bytes and the tables of [TestPair_invented].
func newInventedPair(t *testing.T) *pair {
	t.Helper()
	p := newPair(t, newInstanceLimited(t, engine.Options{}, nil, 1000), nil)
	for _, src := range []string{
		"create table t (k int primary key, a int, s text) strict, without rowid", "create table u (k int primary key, a int) strict, without rowid",
		"insert into t values (1, 1, 'a'), (2, 2, 'b')", "insert into u values (1, 1), (2, 1)",
		"create table r (k int primary key, r real) strict, without rowid", "insert into r values (1, 1.5), (2, 2.5)",
		"create table i (k int primary key, g int, h int, r real) strict, without rowid", "create index i_g_h on i (g, h)", "insert into i values (1, 0, 1, 1.5), (2, 1, 2, 2.5)",
		"create table j (k int primary key, h int, r real) strict, without rowid", "insert into j values (1, 5, 1.0), (2, 4, 1.0), (3, 4, 2.0)",
		"create table d (k int primary key, j text, r real) strict, without rowid", `insert into d values (1, '{"a":1,}', 1.0), (2, '{"a":true}', 1.0), (3, '{"a":"b"}', 1.0)`,
	} {
		is.Equal(t, "", p.step(stmttest.Call{Src: src}))
	}
	return p
}

// judgeText judges the answer got to the call c of the statement s by the text of the statement, for one that no
// model holds. It gives what is wrong with it, or "":
//
//   - The rows are SQLite's without the length limit, and, where SQLite has an error of a value all the same, those
//     of [stmttest.Raised], which tests the conditions of a WHERE in the order of the text.
//   - An error that is s4ql's own, or one of a value that SQLite can have at another row or not at all, is one that
//     an operator of the statement has where SQLite computes it: in the order of the text or in its own, in a select
//     in parentheses alone, or in an expression without a column alone.
//   - A refusal is one that the rules of s4ql give, by its whole message, as [ruledRefusals] lists them.
//   - A sum, an avg, or a total without an ORDER BY overflows where some order of its rows does, as [stmttest.AnyOrder]
//     has SQLite tell, and one of reals is refused as [sumRules] says.
//   - Every other error is SQLite's.
//
// SQLite's database is as it was before.
func judgeText(t testing.TB, o *oracle, c stmttest.Call, s stmt.Statement, got answer) string {
	t.Helper()
	o.judged = c.Src
	fail := func(format string, args ...any) string {
		return fmt.Sprintf("%q with %#v: %v", c.Src, c.Args, fmt.Sprintf(format, args...))
	}
	if kind, failure := checkArguments(c, got); kind != "" {
		return failure
	}
	args := oracleArgs(c.Args)
	if rules, ok := o.sumsOf(t, c.Src, c.Args); ok {
		if failure, done := rules.judge(c.Src, c.Args, got); done {
			return failure
		}
		rules.answered(got)
	}
	readOnly := slices.Equal(o.unlimited(t, "pragma query_only").rows, []string{"1"})
	// meets is the refusal of an insert whose rows can meet in an order that nothing in the text decides.
	meets, sure := "", true
	// open is the refusal of one with a RETURNING whose rows nothing in the text puts in one order.
	open, known := "", true
	insert, inserts := s.(*stmt.Insert)
	if inserts = inserts && insert.Select != nil; inserts {
		meets, sure = meetRefusal(t, o, insert, args)
		open, known = openRefusal(t, o, insert, args)
	}
	if got.err == "not supported" {
		if len(got.before) > 0 {
			return fail("the engine refuses it after the rows %q", got.before)
		}
		// These have rules of what they can be. The others are due where they come.
		var due []string
		ruled := true
		switch {
		case strings.Contains(got.message, stmttest.UnionJoined), strings.Contains(got.message, stmttest.Resorted):
			due = stmttest.UnionJoinRefusals(s)
		case strings.Contains(got.message, stmttest.ExtremeCalls):
			due = stmttest.ExtremeCallRefusals(s)
		case inserts && strings.Contains(got.message, stmttest.BodiesTied):
			// The model of the select judges that of a select. SQLite refuses the write of a read-only transaction first.
			if !readOnly {
				due = stmttest.BodiesTiedRefusals(s)
			}
		case stmttest.Meets(got.message):
			if due = nil; !readOnly && meets != "" && strings.HasPrefix(got.message, meets) {
				due = []string{got.message}
			}
		case inserts && opens(got):
			if due = nil; !readOnly && (got.message == open || !known) {
				due = []string{got.message}
			}
		default:
			ruled = false
		}
		if ruled {
			if !slices.Contains(due, got.message) {
				return fail("the engine refuses it with %q, and the rules with %q", got.message, due)
			}
		} else if rules := ruledRefusals(t, o, s, args, readOnly); !slices.ContainsFunc(rules, func(rule string) bool { return strings.EqualFold(rule, got.message) }) {
			// The engine names the table of a column in the case of the FROM, or of the CREATE TABLE where a name is qualified.
			model := modelRefuses(t, o, c, got)
			// No model holds an EXISTS that names a column of a body in a body.
			// The engine knows less than the model of what the columns of a body show, and refuses its LIMIT before that of a compound around it,
			// which the model refuses.
			excused := strings.Contains(model, ": the model of ") || strings.Contains(model, `and the rules with ["LIMIT on a compound SELECT whose rows can tie in the ORDER BY"]`)
			if model != "" && (!excused || !slices.Contains(stmttest.BodiesTiedRefusals(s), got.message)) {
				return fail("the engine refuses it with %q, and the rules with %q, and %v", got.message, rules, model)
			}
		}
		o.y.excused(excusedRefusal)
		return ""
	}
	changes, _ := o.changes(t)
	defer o.setChanges(t, changes)
	r, err := stmttest.Raise(c.Src, o.limit)
	if err != nil {
		return fail("%v", err)
	}
	r.Tied = o.tied
	// A literal or an argument over the length limit has its error before a refusal of a type.
	if o.prepare(t, c.Src) == nil && (got.err != tooBig || !o.tooLong(args) && !r.LongLiteral()) {
		rules := ruledRefusals(t, o, s, args, readOnly || strings.HasPrefix(got.err, "8/"))
		if meets != "" && sure && !readOnly {
			rules = append(rules, meets)
		}
		if open != "" && !readOnly {
			rules = append(rules, open)
		}
		if len(rules) > 0 {
			return fail("the engine gives %v, and the rules refuse it with %q", got, rules)
		}
	}
	ofValue := func(err string) bool {
		return err == tooBig || err == "1/1: integer overflow" || err == malformedJSON || likeFailed(err)
	}
	form := o.guards(t)
	want := o.trial(t, c.Src, args, false)
	theirs := want
	if o.limit > 0 {
		theirs = o.trial(t, c.Src, args, true)
	}
	if unknown := o.disagrees(t, c.Src, args, got, theirs, want); unknown != "" {
		return unknown
	}
	if got.err == "" {
		if sel, ok := s.(*stmt.Select); ok && theirs.err == tooBig && stmttest.GroupsRepeated(sel) && o.trial(t, stmttest.Unordered(c.Src), args, true).err == tooBig {
			return fail("the engine gives %v, and SQLite's record of a row has the value of two names twice: %v", got, theirs)
		}
		if sel, ok := s.(*stmt.Select); ok && theirs.err == tooBig && sel.GroupBy != nil && sel.OrderBy != nil && !sel.Limited() && !sel.HasWindow() && o.trial(t, stmttest.Unordered(c.Src), args, true).err != tooBig {
			return fail("the engine gives %v, and SQLite's record of a finished group is too long: %v", got, theirs)
		}
		if sel, ok := s.(*stmt.Select); ok && ofValue(want.err) && stmttest.ComputesGroups(sel) {
			fails := true
			for _, a := range pathAnswers(t, o, c.Src, args, sel) {
				if fails = a.err != ""; !fails {
					break
				}
			}
			if fails {
				return fail("the engine gives %v, and SQLite fails on every path: %v", got, want)
			}
		}
		if sel, ok := s.(*stmt.Select); ok && want.err == "1/1: integer overflow" {
			if path, ok := groupByAccess(t, o, c.Src, args, sel, got); ok {
				o.y.excused(groupByAccessKind)
				// SQLite computes NULL for what s4ql refuses on that path too.
				c.Src = path
				return judgeText(t, o, c, s, got)
			}
		}
		if ofValue(want.err) {
			if c.Query {
				want.columns = columnsOf(t, o, c.Src)
			}
			soft := form
			soft.Hard, soft.Escapes = []int{}, true
			soft.Quiet = func(src string) bool { return o.trial(t, src, args, false).err != "" }
			if raised := o.trial(t, r.Text(soft), args, false); raised.err == "" {
				want.err, want.rows = "", raised.rows
			}
		}
		if !c.Query {
			want.columns, want.rows = "", nil
		}
		sel, isSelect := s.(*stmt.Select)
		if failure := returnedAs(got, want); stmttest.ReturningOf(s).Present() && failure != "" {
			return fail("%v", failure)
		}
		if got.String() != want.String() {
			return fail("the engine gives %v, and SQLite %v", got, want)
		}
		if isSelect && len(got.rows) > 0 {
			if failure := o.strays(t, r, args, got.rows); failure != "" {
				return fail("the engine gives the rows %q in order, and SQLite %q: %v", got.rows, want.rows, failure)
			}
		}
		for i, op := range r.Operators {
			if op.First {
				if raised := o.trial(t, r.Alone(i), args, false); raised.err != "" {
					return fail("the engine gives %v, and an expression without a column has the error %q", got, cmp.Or(r.Raised(raised.err), raised.err))
				}
			}
		}
		if isSelect && sel.Limited() {
			if computesNone(s, args) {
				if always := failsAlways(t, o, s, args, false); always != "" {
					return fail("the engine gives %v, without the error %q of a LIKE for every row", got, always)
				}
				return ""
			}
			// Fewer rows than a LIMIT allows have s4ql read them all.
			if limit, ok := stmttest.BoundValue(sel.Limit, args).(int64); ok && limit >= 0 && int64(len(got.rows)) >= limit {
				if !stmttest.HasWindow(sel) {
					return ""
				}
				form.Windowed, form.Hard = true, r.Windowed()
			}
			form.Sorted = true
		}
		// The order in which a join reads its rows is not that of the text.
		texts := r.Demands(form)
		if !isSelect || !joins(s) {
			texts = []string{r.Text(form)}
		}
		for _, text := range texts {
			raised := o.trial(t, text, args, false)
			e := r.Raised(raised.err)
			if e == "" && (!joins(s) || !ofValue(raised.err)) {
				// SQLite computes what names no table of a join before it reads a row, unless it is an operator of r.
				e = raised.err
			}
			if e != "" {
				return fail("the engine gives %v, and a value of the text has the error %q", got, e)
			}
		}
		// A body that is streamed does not run where a condition between values around it is not true.
		between := isSelect && sel.Body != nil && slices.ContainsFunc(sel.Where, stmt.Condition.TestsValue)
		if always := failsAlways(t, o, s, args, false); always != "" && !between {
			return fail("the engine gives %v, without the error %q of a LIKE for every row", got, always)
		}
		return ""
	}
	// given checks the rows before the error.
	given := func() string {
		if len(got.before) == 0 {
			return ""
		}
		sel, _ := s.(*stmt.Select)
		if sel != nil && stmttest.AddsUpAll(sel) {
			return fail("the engine gives the rows %q before its error, and the select has one row", got.before)
		}
		if failure := o.strays(t, r, args, got.before); failure != "" {
			return fail("the engine gives the rows %q before its error, and SQLite no row like that: %v", got.before, failure)
		}
		return ""
	}
	message := got.err
	if got.err == evaluationError {
		message = got.message
	}
	if message == "" {
		return fail("the engine gives an error without a message")
	}
	if got.err != evaluationError && !ofValue(got.err) || got.err == theirs.err {
		if got.err != theirs.err || got.offset != theirs.offset {
			return fail("the engine gives %v (%v) at the offset %v, and SQLite %v at %v", got, got.message, got.offset, theirs, theirs.offset)
		}
		if !ofValue(got.err) {
			return given()
		}
	}
	if got.err != evaluationError && got.offset != -1 {
		return fail("the engine gives %v at the offset %v, and an error of a value has none", got, got.offset)
	}
	if computesNone(s, args) {
		if message == tooBig && (o.tooLong(args) || r.LongLiteral()) || o.dueAlone(t, r, args, message) || likeFailed(message) && (failsAlways(t, o, s, args, false) == message || failsMerged(t, o, s, args) == message) {
			return given()
		}
		return fail("the engine gives %v (%v) for a LIMIT of 0, which computes expressions without a column alone", got, got.message)
	}
	if sel, ok := s.(*stmt.Select); ok && message == tooBig && o.sortsTooBig(t, c.Src, sel, args) {
		return given()
	}
	if o.due(t, r, s, args, message) {
		return given()
	}
	if sel, ok := s.(*stmt.Select); ok && stmttest.ComputesGroups(sel) {
		for _, a := range pathAnswers(t, o, c.Src, args, sel) {
			if a.err == message {
				// Of the rows of a group that tie, another one stands for it on that path.
				return given()
			}
		}
	}
	// SQLite computes every row of the select before it writes the first if the insert has a RETURNING.
	if inserts && strings.HasPrefix(want.err, "19/") && !stmttest.ReturningOf(s).Present() && o.trial(t, c.Src+" returning 1", args, false).err == message {
		return given()
	}
	return fail("the engine gives %q, which no operator of the text has for a row that SQLite reaches; SQLite gives %v", message, want)
}

// sortsTooBig reports whether a record of the groups of the select s of the text src is over the length limit where SQLite
// does not have them in the order of the ORDER BY, and sorts them.
func (o *oracle) sortsTooBig(t testing.TB, src string, s *stmt.Select, args []any) bool {
	t.Helper()
	return s.GroupBy != nil && s.OrderBy != nil && o.trial(t, stmttest.SortsApart(src), args, true).err == tooBig
}

// strays is [stmttest.Strays] of the rows that the engine gave for the select of r, or before its error, against those of
// SQLite with NULL for what fails.
func (o *oracle) strays(t testing.TB, r *stmttest.Raised, args []any, rows []string) string {
	t.Helper()
	fails := func(src string) bool { return o.trial(t, src, args, false).err != "" }
	guards := o.guards(t)
	form := stmttest.RaisedForm{Hard: []int{}, Quiet: fails, Once: guards.Once, Keys: guards.Keys, Failing: true}
	text, keys := r.Keyed(form)
	if text == "" {
		text = r.Text(form)
	}
	all := o.trial(t, text, args, false)
	if all.err == "1/1: integer overflow" {
		// A group has a sum that overflows, whose row s4ql can reach after others, or on this path alone.
		form.Totals = true
		if text, keys = r.Keyed(form); text == "" {
			text = r.Text(form)
		}
		all = o.trial(t, text, args, false)
	}
	if all.err != "" {
		return fmt.Sprintf("SQLite gives %v for %q", all, text)
	}
	valuesOf := func(rows []string) [][]string {
		var all [][]string
		for _, row := range rows {
			all = append(all, rowValue.FindAllString(row, -1))
		}
		return all
	}
	return stmttest.Strays(valuesOf(rows), valuesOf(all.rows), keys)
}

// trial runs the text src with those of args that it names, without the length limit unless limited, and leaves
// nothing of it.
func (o *oracle) trial(t testing.TB, src string, args []any, limited bool) answer {
	t.Helper()
	is.Equal(t, "", o.run(t, "savepoint s4ql_trial").err)
	run := o.unlimited
	if limited {
		run = o.runAsWritten
	}
	a := run(t, src, stmttest.Used(src, args)...)
	is.Equal(t, "", o.run(t, "rollback to s4ql_trial").err)
	is.Equal(t, "", o.run(t, "release s4ql_trial").err)
	return a
}

// guards gives the form of a text that tests first what decides which rows s4ql reads: a subquery that runs alone, and a
// condition on a column of a key or an index.
func (o *oracle) guards(t testing.TB) stmttest.RaisedForm {
	t.Helper()
	known := map[string][][]string{}
	return stmttest.RaisedForm{
		Any:   true,
		Likes: true,
		Once:  func(src string) bool { return o.prepare(t, src) == nil },
		Keys: func(name string) [][]string {
			if keys, ok := known[name]; ok || name == "" {
				return keys
			}
			table, columns := o.columns(t, name)
			var keys [][]string
			named := func(positions []int) {
				var key []string
				for _, i := range positions {
					if i >= 0 && i < len(columns) {
						key = append(key, strings.ToLower(columns[i].Name))
					}
				}
				keys = append(keys, key)
			}
			named(stmttest.KeyOf(columns))
			_, indexes := o.tableIndexes(t, table, columns)
			for _, ix := range indexes {
				var key []int
				for _, c := range ix.Columns {
					key = append(key, c.Position)
				}
				named(key)
			}
			known[name] = keys
			return keys
		},
	}
}

// dueAlone reports whether an expression without a column that is no part of a result column has the error of message.
func (o *oracle) dueAlone(t testing.TB, r *stmttest.Raised, args []any, message string) bool {
	t.Helper()
	r = r.Only(message)
	for i, op := range r.Operators {
		if alone := r.Alone(i); alone != "" && !op.Result {
			if a := o.trial(t, alone, args, false); r.Raises(a.err) {
				return true
			}
		}
	}
	return false
}

// due reports whether the statement s of r, with the arguments args, has the error of message, one of a value:
// that of an evaluation error, or SQLite's own with its codes. An operator has it where SQLite computes it, for a
// row that its order or that of the text reaches, or s4ql before any row; a record that SQLite builds is longer
// than the length limit; or an argument or a LIKE has it whatever the rows are.
func (o *oracle) due(t testing.TB, r *stmttest.Raised, s stmt.Statement, args []any, message string) bool {
	t.Helper()
	fails := func(src string) bool { return o.trial(t, src, args, false).err != "" }
	if a := o.trial(t, r.Text(stmttest.RaisedForm{Hard: []int{}, Late: true}), args, true); a.err == message || message == tooBig && (o.tooLong(args) || r.LongLiteral()) ||
		likeFailed(message) && (failsAlways(t, o, s, args, false) == message || failsAlways(t, o, s, args, true) == message) {
		return true
	}
	if likeFailed(message) {
		for _, text := range r.LikeDues() {
			if o.trial(t, text, args, false).err == message {
				return true
			}
		}
	}
	r = r.Only(message)
	for i := range r.Operators {
		if slices.ContainsFunc(r.Dues(i, s), func(text string) bool {
			a := o.trial(t, text, args, false)
			if likeFailed(a.err) {
				// The engine can have read another row before the one with the error of the LIKE.
				a = o.trial(t, r.Text(stmttest.RaisedForm{Hard: []int{i}, Quiet: fails}), args, false)
			}
			return r.Raises(a.err)
		}) {
			return true
		}
	}
	return false
}

// dueOf is [oracle.due] for the statement of the text src.
func (o *oracle) dueOf(t testing.TB, src string, args []any, message string) bool {
	t.Helper()
	s, err := stmt.Check(src)
	is.NotError(t, err, src)
	r, err := stmttest.Raise(src, o.limit)
	is.NotError(t, err, src)
	return o.due(t, r, s, args, message)
}

// textAnswer is SQLite's answer to the text src with the arguments args, which the answer got of the engine must
// equal where both have rows. Where the engine has rows and SQLite a value or a record over the length limit, it
// is the answer without the limit: the model of the statement says where s4ql has that error, and the rows are
// compared all the same.
func textAnswer(t testing.TB, o *oracle, src string, args []any, got answer) answer {
	t.Helper()
	text := o.run(t, src, args...)
	unlimited := text
	if got.err == "" && text.err == tooBig {
		unlimited = o.unlimited(t, src, args...)
	}
	o.unknown = cmp.Or(o.unknown, o.disagrees(t, src, args, got, text, unlimited))
	return unlimited
}

// disagrees counts the answer got of the engine to a statement that a model or the text judges, where want of SQLite is
// another one that a known difference allows, by what the engine gives there, and unlimited what SQLite gives without
// the length limit. It says which answer is none of the differences of its excuse, or gives "".
func (o *oracle) disagrees(t testing.TB, src string, args []any, got, want, unlimited answer) string {
	t.Helper()
	kind := excusedRows
	switch {
	case got.err == want.err:
		return ""
	case got.err == "not supported":
		kind = excusedRefusal
	case got.err != "":
		kind = excusedError
	}
	o.y.excused(kind)
	differences, err := stmttest.DifferencesOf(kind)
	is.NotError(t, err)
	seen := stmttest.Observed{Src: src, Args: args, Limit: o.limit,
		Unlimited: stmttest.Given{Err: unlimited.err, Message: unlimited.message, Rows: unlimited.rows},
		Ours:      stmttest.Given{Err: got.err, Message: got.message, Rows: got.rows},
		Theirs:    stmttest.Given{Err: want.err, Message: want.message, Rows: want.rows}}
	if !slices.ContainsFunc(differences, func(d stmttest.Difference) bool { return d.Holds != nil && d.Holds(seen) }) {
		return fmt.Sprintf("%q with %#v: the engine gives %v (%v) and SQLite %v, which is no known difference of %q", src, args, got, got.message, want, kind)
	}
	return ""
}

// ruledRefusals are the messages with which the rules of s4ql refuse the statement s with the arguments args as
// SQLite binds them, in a read-only transaction if readOnly.
func ruledRefusals(t testing.TB, o *oracle, s stmt.Statement, args []any, readOnly bool) []string {
	t.Helper()
	s = stmttest.WithLeaves(s)
	rules := listedRefusals(t, o, s, args)
	columnsOf := func(name string) (string, []stmttest.TableColumn) { return o.columns(t, name) }
	if table, _ := tableWhere(s); table.Raw != "" {
		rules = append(rules, arithmeticRefusals(t, o, s, args, readOnly)...)
		_, columns := columnsOf(table.Value)
		rules = append(rules, stmttest.OuterAggregateRefusals(s, columns, columnsOf)...)
	}
	if insert, ok := s.(*stmt.Insert); ok {
		name, columns := o.columns(t, insert.Table.Value)
		rules = append(rules, stmttest.UpsertRefusals(name, columns, insert, args, readOnly)...)
	}
	if _, insert := s.(*stmt.Insert); !insert || !readOnly {
		// SQLite refuses the write of a read-only transaction first.
		rules = append(rules, stmttest.CascadeRefusals(s, keyed{t, o})...)
	}
	return slices.Concat(rules, stmttest.MergedRefusals(s, args, readOnly, columnsOf))
}

// modelRefuses judges the refusal got of the statement of c by the model of its form, and gives what is wrong
// with it, or "".
//
// The models hold no REAL and no BLOB column. Their refusals of a form follow the names and the keys, so a column of
// such a type stands for one of integers here, and so does a real, and [stmttest.StandIn] puts another expression for
// an operator of JSON.
func modelRefuses(t testing.TB, o *oracle, c stmttest.Call, got answer) string {
	t.Helper()
	said, _ := modelSays(t, o, c, got)
	return said
}

// modelSays is [modelRefuses], and whether a model held the statement: a join of a body that none holds has "".
func modelSays(t testing.TB, o *oracle, c stmttest.Call, got answer) (said string, held bool) {
	t.Helper()
	o.judged = c.Src
	if strings.Contains(got.message, "LIMIT on a compound SELECT") {
		// The two zeros of a real tie, which a stand-in does not have.
		s, err := stmt.Check(c.Src)
		sel, _ := s.(*stmt.Select)
		if insert, ok := s.(*stmt.Insert); ok {
			sel = insert.Select
		}
		if err == nil && sel != nil && slices.Contains(stmttest.TiedLimitRefusals(sel, func(n stmt.Name) stmttest.JoinTable { return o.joinTable(t, n) }, oracleArgs(c.Args)), got.message) {
			return "", true
		}
	}
	// A model counts nothing here: the statement is one of [judgeText].
	y, unknown := o.y, o.unknown
	o.asIntegers, o.y = true, nil
	defer func() { o.asIntegers, o.y, o.unknown = false, y, unknown }()
	s, err := stmt.Check(c.Src)
	is.NotError(t, err)
	stmttest.StandIn(s)
	c.Args = slices.Clone(c.Args)
	for i, a := range c.Args {
		if _, ok := a.(float64); ok {
			c.Args[i] = int64(1)
		}
	}
	sel, ok := s.(*stmt.Select)
	if !ok {
		w, err := orWriteOf(t, o, c.Src, oracleArgs(c.Args), s, nil)
		if err != nil {
			return err.Error(), true
		}
		return w.Judge("", strings.TrimPrefix(got.message, "s4ql: not supported: "), nil), true
	}
	switch {
	case joinsBodies(s):
		held = true
		said = judgeBodyJoin(t, o, c, sel, got, nil, nil, func(kind string) { held = held && kind != rowsAlone })
		return said, held
	case bodies(s):
		return judgeBody(t, o, c, sel, got, nil, nil, nil), true
	case hasWindow(s):
		return judgeWindow(t, o, c, sel, got, nil, nil, nil), true
	case countsDistinct(s):
		return judgeCountDistinct(t, o, c, sel, got, nil, nil, nil), true
	case distincts(s) && !slices.ContainsFunc(sel.Results, func(r stmt.ResultColumn) bool { return r.Value.Subquery > 0 || r.Value.Expression.Present() }) || distincts(s) && !lateral(t, o, s):
		return judgeDistinct(t, o, c, sel, got, nil, nil, nil), true
	case sel.HasTable():
		return judgeJoin(t, o, c, sel, got, nil, nil, nil), true
	}
	return "no model holds it", false
}

// rowValue matches a value of a row, whose texts are quoted.
var rowValue = regexp.MustCompile(`"(?:[^"\\]|\\.)*"|[^,]+`)

// settleText is [judgeText], and then leaves the database of o and its count of changes as the answer got of the
// instance i says: a write that the engine made is made there.
func settleText(t testing.TB, i *instance, o *oracle, c stmttest.Call, s stmt.Statement, got answer) string {
	t.Helper()
	o.judged = c.Src
	if failure := judgeText(t, o, c, s, got); failure != "" {
		return failure
	}
	if _, isSelect := s.(*stmt.Select); isSelect || got.err != "" {
		o.setChanges(t, i.changes)
		return ""
	}
	args := oracleArgs(c.Args)
	want := o.unlimited(t, c.Src, args...)
	if want.err != "" {
		want = o.unlimited(t, raisedText(t, c.Src), args...)
	}
	is.Equal(t, "", want.err, c.Src)
	if changes, _ := o.changes(t); changes != i.changes {
		return fmt.Sprintf("%q with %#v: the engine counts %v changes, and SQLite %v", c.Src, c.Args, i.changes, changes)
	}
	return ""
}

// TestPair_excuses reaches every excuse of the pair with a statement that has its difference, and shows that the pair
// takes no invented answer for it but SQLite's own.
func TestPair_excuses(t *testing.T) {
	t.Run("should give SQLite's duplicate column error before a later syntax error without an excuse", func(t *testing.T) {
		pin(t, nil, "create table n (a int, a int) )", "1/1: duplicate column name: a")
	})

	long := func(n int) string { return strings.Repeat("x", n) }
	base := []string{
		"create table t (k int primary key, s text, u text, v text) strict, without rowid", "create index t_s on t (s)", "insert into t values (1, 'a', 'b', 'c')",
		"create table e (k int primary key, s text, u text, v text) strict, without rowid", "create index e_s on e (s)",
		"create table q (id text primary key, v text not null) strict, without rowid", "create index q_v on q (v)", "insert into q values ('m_1', 'x')",
	}
	a, b := long(600), long(600)
	tests := []struct {
		kind  string
		setup []string
		src   string
		args  []any
		// inTx is whether the statement runs in a transaction, after the delete of every row of t.
		inTx bool
		// keyed is whether the statement is one of the profile of foreign keys.
		keyed bool
	}{
		{kind: excusedArguments, setup: base, src: "select k from t where k = ?"},
		{kind: excusedArgument, setup: base, src: "select k from t where s = ? order by k", args: []any{"a\x00"}},
		{kind: excusedType, setup: base, src: "select k from t where k = 'x'"},
		{kind: excusedLong, setup: base, src: "insert into t (k, s) values (2, '" + long(1001) + "')"},
		{kind: excusedLongChange, setup: base, src: "update t set s = '" + long(1001) + "' where k = 7"},
		{kind: excusedLongCondition, setup: append(base[:len(base):len(base)], "create table b (k int primary key, c blob) strict, without rowid"), src: "select k from b where c = x'" + strings.Repeat("ab", 1001) + "'"},
		{kind: excusedRecordSlip, setup: append(base[:0:0], "create table t (k int primary key, a text, b text not null) strict, without rowid", "insert into t values (1, '', '')", "insert into t values (2, '"+long(301)+"', '')"), src: "update t set b = '" + long(700) + "'"},
		{kind: excusedRowsSlip, setup: base, src: "insert into t (k, s, u) values (2, 'x', '" + long(700) + "'), (3, '" + long(301) + "', '" + long(700) + "')"},
		{kind: excusedCacheLimit, setup: nil, src: "create table c (k int primary key" + shortColumns(90) + ")strict,without rowid"},
		{kind: excusedUpsertType, setup: base, src: "insert into t (k, s) values (1, 'x') on conflict (k) do update set s = 1"},
		{kind: excusedSortTooBig, setup: []string{"create table l (k int primary key, a text, b text, c real, d real) strict, without rowid", "insert into l values (1, '', '" + long(990) + "', 4.0, 5.0)"}, src: "select * from l order by b, k"},
		{kind: excusedPlannerOrder, setup: []string{"create table w (k int primary key, a int, b int, x int not null, y int not null, nx int, ny int) strict, without rowid", "create index ia on w (a)", "insert into w values (1, 20, 5, 1, 1, null, 1)", "insert into w values (2, 10, 5, 1, 1, 1, null)"}, src: "update w set x = nx, y = ny"},
		{kind: excusedGroupTooBig, setup: []string{"create table g (k int primary key, a text, b text, n int) strict, without rowid", "insert into g values (1, '" + long(350) + "', 'y', 3)"}, src: "select a || a, count(*) from g group by a || a order by 1"},
		{kind: excusedUniqueOrder, setup: []string{"create table q (k int primary key, n int unique, v int) strict, without rowid", "create index qv on q (v desc)", "insert into q values (1, 1, 1), (2, 2, 2)"}, src: "update q set n = n - 1"},
		{kind: groupByAccessKind, setup: []string{"create table m (k int primary key, g int, v int) strict, without rowid", "create index mg on m (g desc, k desc)", "insert into m values (1, 1, 5), (2, 1, -9223372036854775808), (3, 2, 6)"}, src: "select g, count(*) over () from (select k, g, abs(v) as a from m) as x group by g, coalesce(g, a) order by coalesce(g, a), g"},
		{kind: excusedDrop, setup: append(base[:len(base):len(base)], "create index t_u on t (u)"), src: "alter table t drop column u"},
		{kind: excusedReturningTooBig, setup: []string{"create table l (k int primary key, s text) strict, without rowid", "insert into l values (1, '" + long(600) + "')"}, src: "delete from l where k = 1 returning s, s"},
		{kind: excusedArithmeticType, setup: base, src: "select k from t where s + 1 = 1"},
		{kind: excusedEvaluation, setup: base, src: "select k from t where k + 9223372036854775807 = 1 order by k"},
		{kind: excusedTextSubquery, setup: base, src: "select k from t where k = 99 and u = (select s from t where s || ? = 'x')", args: []any{long(1000)}},
		{kind: excusedTextAccess, setup: base, src: "select k from t where ? || ? || u = 'x' and k = 99", args: []any{a, b}},
		{kind: excusedTextOrder, setup: base, src: "select k from t where lower(u || ?) = 'x' and s = 'a' and s = 'b' order by k", args: []any{long(1000)}},
		{kind: excusedTextNull, setup: base, src: "select k from t where s || ? = 'x' and u = ? order by k", args: []any{long(1000), nil}},
		{kind: excusedTextPropagated, setup: base, src: "select k from e where u = 'q' and u || ? = 'x' order by k", args: []any{long(1000)}},
		{kind: excusedTextHoisted, setup: base, src: "select k from t where u = (select u from t where u = ? || ?) order by k limit 0", args: []any{a, b}},
		{kind: excusedTextConstant, setup: base, src: "select k from t where k = 99 and s <> lower(? || ?)", args: []any{a, b}},
		{kind: excusedTextPart, setup: base, src: "delete from t where k = 99 and ? || ? || s = 'x'", args: []any{a, b}},
		{kind: excusedListedRefusal, setup: base, src: "select k, s + 1 from t"},
		{kind: excusedSubqueryRows, setup: []string{"create table u (k int primary key, a int) strict, without rowid", "insert into u values (1, 1), (2, 1)"}, src: "select k from u where k = (select k from u where a = 1)"},
		{kind: excusedUpsertPart, setup: base, src: "insert into t (k, s) values (2, 'p') on conflict (k) do update set s = ? || ? || s", args: []any{a, b}},
		{kind: excusedDefault, setup: []string{"create table d (k int primary key, x int default (9223372036854775807 + 1)) strict, without rowid"}, src: "insert into d (k) values (1)"},
		{kind: excusedRefusal, setup: base, src: "select t.k from t join e on e.k = t.k limit 1"},
		{kind: excusedError, setup: base, src: "select t.k from t join e on e.k = t.k where 1 / ? = 1 order by t.k", args: []any{int64(0)}},
		{kind: excusedRows, setup: base, src: "select t.k from t join q on q.v = t.s where t.k = 99 and t.s || (? || ?) = 'x'", args: []any{a, b}},
		{kind: "a statement that s4ql refuses for a foreign key, checked against its rule", setup: base, src: "create table c (k int primary key, x text references t (s)) strict, without rowid", keyed: true},
		{kind: recounting, setup: []string{"create table f (k int primary key, up int references f (k)) strict, without rowid", "insert into f values (1, null), (2, 1)", "insert into f values (3, 1)"}, src: "drop table f", keyed: true},
		{kind: excusedEmptied, setup: base, src: "alter table t add c int not null", inTx: true},
		{kind: acceptedStartedTable, setup: base, src: "create table t (v1 int primary key) x y"},
		{kind: "error about the database before a syntax error" + knownGapSuffix, setup: base, src: "alter table nosuch add v1 int primary key x y"},
		{kind: "syntax error where SQLite does not say" + knownGapSuffix, setup: base, src: "create table n (a int default (b), )"},
	}
	kinds := map[string]bool{}
	for _, test := range tests {
		kinds[test.kind] = true
		// step runs the statement on a pair of its own, whose instances give the answer of overlay, and gives the
		// answer that the instance gave without it.
		var sqlite answer
		step := func(t *testing.T, overlay func(answer) answer) (y tally, got answer, failure string) {
			t.Helper()
			y = tally{}
			p := newPair(t, newInstanceLimited(t, engine.Options{}, nil, 1000), y)
			p.uniques, p.foreigns = test.kind == excusedUniqueOrder, test.keyed
			for _, src := range test.setup {
				is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
			}
			if test.inTx {
				p.beginTx(false)
				is.Equal(t, "", p.step(stmttest.Call{Src: "delete from t", Supported: true}))
			}
			if p.o.prepare(t, test.src) == nil {
				is.Equal(t, "", p.o.run(t, "savepoint s4ql_trial").err)
				sqlite = p.o.runAsWritten(t, test.src, oracleArgs(test.args)...)
				is.Equal(t, "", p.o.run(t, "rollback to s4ql_trial").err)
				is.Equal(t, "", p.o.run(t, "release s4ql_trial").err)
				p.o.setChanges(t, p.prev)
			}
			for _, i := range []*instance{p.i, p.other} {
				i.overlay = func(src string, a answer) answer {
					if src == test.src {
						got = a
						return overlay(a)
					}
					return a
				}
			}
			query := strings.HasPrefix(test.src, "select") || strings.HasPrefix(test.src, "with") || strings.Contains(test.src, " returning ")
			return y, got, p.step(stmttest.Call{Src: test.src, Args: test.args, Query: query, Supported: true})
		}
		t.Run("should excuse the engine's answer, and no other, as "+test.kind, func(t *testing.T) {
			y, right, failure := step(t, func(a answer) answer { return a })
			is.Equal(t, "", failure)
			// SQLite does not measure every record on every platform.
			slip := test.kind == excusedRecordSlip || test.kind == excusedRowsSlip
			is.True(t, y["excused: "+test.kind] > 0 || slip && sqlite.String() == right.String(), fmt.Sprint(y))
			var taken []string
			for _, wrong := range inventedAnswers() {
				same := func(a answer) bool {
					return a.err != "" && wrong.answer.String() == a.String() && (wrong.answer.message == a.message || a.err != "not supported" && a.err != evaluationError)
				}
				if same(right) || same(sqlite) {
					continue
				}
				if _, _, failure := step(t, func(answer) answer { return wrong.answer }); failure == "" {
					taken = append(taken, wrong.name)
				}
			}
			is.Equal(t, 0, len(taken), fmt.Sprintf("%q, which gives %v (%v), takes %q", test.src, right, right.message, taken))
		})
	}

	t.Run("should have a statement for the excuse of every difference", func(t *testing.T) {
		for _, d := range stmttest.Differences() {
			for _, kind := range d.Excuses {
				is.True(t, kinds[kind], kind)
			}
		}
	})
}

// shortColumns are n columns behind another, whose names s4ql's cache writes in quotes.
func shortColumns(n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, ",c%v int", i)
	}
	return b.String()
}

// TestPair_planted plants a wrong answer in the reply of one instance of the pair, or of both, and shows that the pair
// takes the answer as it is and no wrong one.
func TestPair_planted(t *testing.T) {
	const (
		order   = "two rows in each other's place"
		reverse = "the rows in reverse"
		none    = "no error and no row"
		long    = "a text that is too long for the error"
		first   = "no first row before the error"
		last    = "no last row before the error"
		twice   = "a row twice before the error"
		more    = "a refusal with more text"
		another = "a refusal of another form"
		row     = "a row in place of the refusal"
		names   = "columns of other names"
		changes = "one change more"
		value   = "the row of a group in place of the error of another"
	)
	// wrongAnswers are each made of the one that it is given, or false where that has nothing to make it of.
	wrongAnswers := map[string]func(a answer) (answer, bool){
		order: func(a answer) (answer, bool) {
			if len(a.rows) < 3 || a.rows[0] == a.rows[1] {
				return a, false
			}
			a.rows = slices.Clone(a.rows)
			a.rows[0], a.rows[1] = a.rows[1], a.rows[0]
			return a, true
		},
		reverse: func(a answer) (answer, bool) {
			if len(a.rows) < 2 {
				return a, false
			}
			a.rows = slices.Clone(a.rows)
			slices.Reverse(a.rows)
			return a, true
		},
		value: func(a answer) (answer, bool) {
			failed := a.err == evaluationError
			a.err, a.message, a.eval, a.before = "", "", nil, nil
			a.columns, a.rows = "a INT, 10 / (count(*) - 1) ", []string{"1,10"}
			return a, failed
		},
		none: func(a answer) (answer, bool) {
			return answer{columns: "k INT"}, a.err != ""
		},
		long: func(a answer) (answer, bool) {
			return answer{err: tooBig}, a.err != ""
		},
		first: func(a answer) (answer, bool) {
			if len(a.before) == 0 {
				return a, false
			}
			a.before = a.before[1:]
			return a, true
		},
		last: func(a answer) (answer, bool) {
			if len(a.before) == 0 {
				return a, false
			}
			a.before = a.before[:len(a.before)-1]
			return a, true
		},
		twice: func(a answer) (answer, bool) {
			if len(a.before) == 0 {
				return a, false
			}
			a.before = append(slices.Clone(a.before), a.before[0])
			return a, true
		},
		changes: func(a answer) (answer, bool) {
			a.result.Changes++
			return a, a.err == "" && a.result.SetsChanges
		},
		names: func(a answer) (answer, bool) {
			if a.err != "" || len(a.rows) == 0 {
				return a, false
			}
			a.columns = "x" + a.columns
			return a, true
		},
		row: func(a answer) (answer, bool) {
			return answer{columns: "k INT", rows: []string{"1"}}, a.err == "not supported"
		},
		another: func(a answer) (answer, bool) {
			a.message = strings.Replace(a.message, " (at offset", " or something (at offset", 1)
			return a, a.err == "not supported"
		},
		more: func(a answer) (answer, bool) {
			a.message += " or something"
			return a, a.err == "not supported"
		},
	}
	tests := []struct {
		profile *stmttest.Profile
		setup   []string
		src     string
		wrong   []string
		// refusal and form are those of the call, where the profile draws the statement as refused.
		refusal, form string
	}{
		{profile: stmttest.Union, src: "select h from t intersect select g from u", wrong: []string{more, another, row}, refusal: "group for INTERSECT", form: "INTERSECT"},
		{profile: stmttest.Union, src: "select k, a from t union all select k, h + 0.0 from t order by 2, 1", wrong: []string{row}, refusal: "write one type for ORDER BY", form: "values of several types in …"},
		{profile: stmttest.Union, src: "select k, a from t union all select k, g from u order by 1, 2", wrong: []string{order, reverse, names}},
		{profile: stmttest.Joins, setup: []string{"create index ug on u (g)"}, src: "select t.k, u.k from t join u on u.g = t.a order by t.k, u.k", wrong: []string{order, reverse, names}},
		{profile: stmttest.Joins, setup: []string{"create index ug on u (g)"}, src: "select t.k, u.k, 6 / (u.k - 2) as q from t join u on u.g = t.a where u.k <> 2 order by t.k, u.k", wrong: []string{names}},
		{profile: stmttest.Or, src: "delete from t where a = 1 or k = 5 returning k", wrong: []string{order, reverse}},
		{profile: stmttest.Or, src: "update t set h = 0 where a = 1 or k = 5 returning k", wrong: []string{order, reverse}},
		{profile: stmttest.InSubquery, src: "delete from t where a in (select g from u) returning k", wrong: []string{order, reverse}},
		{profile: stmttest.Like, src: "delete from t where s like '%b%' returning k", wrong: []string{order, reverse}},
		{profile: stmttest.CorrelatedSubqueries, src: "update t set h = 0 where exists (select 1 from u where u.g = t.a) returning k", wrong: []string{order, reverse}},
		{profile: stmttest.ForeignKeys, setup: []string{"create table c (k int primary key, p int references t (k)) strict, without rowid"}, src: "delete from t where k > 2 returning k", wrong: []string{order, reverse}},
		{profile: stmttest.Mixed, src: "delete from t where a = 1 or k = 5 returning k", wrong: []string{order, reverse}},
		{profile: stmttest.Mixed, src: "update t set a = 9 where k > 2 returning k", wrong: []string{order, reverse}},
		{profile: stmttest.Mixed, src: "delete from t where k > 2 returning k", wrong: []string{order, reverse}},
		{profile: stmttest.Mixed, src: "delete from t where k + 0 > 2 returning k", wrong: []string{order, reverse}},
		{profile: stmttest.Mixed, src: "insert into t values (11, 1, 'x', 1), (13, 1, 'x', 1), (12, 1, 'x', 1) returning k", wrong: []string{order, reverse}},
		{profile: stmttest.Subquery, src: "update t set a = (select g from u where k = 1) where k = 1", wrong: []string{changes}},
		{profile: stmttest.Subquery, src: "delete from t where k = (select g from u where k = 1)", wrong: []string{changes}},
		{profile: stmttest.CorrelatedSubqueries, src: "update t set h = (select count(*) from u where u.g = t.a) where k > 1", wrong: []string{changes}},
		{profile: stmttest.Or, src: "update t set h = 0 where a = 1 or k = 5", wrong: []string{changes}},
		{profile: stmttest.Mixed, src: "insert into t values (11, 1, 'x', 1), (12, 1, 'x', 1)", wrong: []string{changes}},
		{profile: stmttest.Mixed, src: "select k from t where a / (k - 2) = 1 order by k", wrong: []string{none, long}},
		{profile: stmttest.Mixed, src: "select k from t where 10 / (k - 3) > 0 order by k", wrong: []string{none, long}},
		{profile: stmttest.Mixed, src: "select k from t where 10 / (k - 5) < 0 order by k", wrong: []string{none, long, first, last, twice}},
		{profile: stmttest.Mixed, src: "select k from t where a / (k - 2) = 1 order by k desc", wrong: []string{none, long, first, last, twice}},
		{profile: stmttest.Arithmetic, src: "select k from t where 10 / (k - 5) < 0 order by k", wrong: []string{none, long, first, last, twice}},
		{profile: stmttest.Or, src: "delete from t where exists (select 1 from u where g = 1) returning k", wrong: []string{order, reverse}},
		{profile: stmttest.Subquery, src: "delete from t where k < (select max(g) from u) returning k", wrong: []string{order, reverse}},
		{profile: stmttest.Aggregates, src: "select a, 10 / (count(*) - 1) from t group by a order by count(*) desc, a limit 1", wrong: []string{value, none}},
		{profile: stmttest.Aggregates, src: "select a, 10 / (count(*) - 2) from t group by a order by count(*), a limit 1", wrong: []string{names}},
		{profile: stmttest.Subquery, src: "select k from t where k <> (select 10 / (count(*) - 1) from t group by a order by count(*) desc, a limit 1) order by k", wrong: []string{none, long}},
		{profile: stmttest.Subquery, src: "select k from t where k <> (select 10 / (count(*) - 2) from t group by a order by count(*), a limit 1) order by k", wrong: []string{names}},
		{profile: stmttest.Aggregates, src: "select a, 10 / (sum(k) - 7) from t group by a order by a", wrong: []string{none, long, first, last, twice}},
		{profile: stmttest.Aggregates, src: "select a, 10 / sum(k - 2) from t group by a order by a", wrong: []string{none, long, first, last, twice}},
		{profile: stmttest.Aggregates, src: "select a, 10 / (sum(k) - 7) from t group by a order by a", wrong: []string{none, long, first, last, twice}},
		{profile: stmttest.Aggregates, src: "select a, sum(k) + 9223372036854775807 from t group by a order by a", wrong: []string{none, long}},
		{profile: stmttest.CorrelatedSubqueries, setup: []string{"create table r (k int primary key, a int, s text, r real) strict, without rowid", "insert into r values (1, 1, 'a', 0.5), (2, 2, 'b', 1.5), (3, 1, 'c', null), (4, 7, 'd', 2.0)"}, src: "select k, (select g from u where u.k = r.a) from r order by k", wrong: []string{order, reverse}},
		{profile: stmttest.CorrelatedSubqueries, setup: []string{"create table r (k int primary key, a int, s text, r blob) strict, without rowid", "insert into r values (1, 1, 'a', x'01'), (2, 2, 'b', x'02'), (3, 1, 'c', null), (4, 7, 'd', x'')"}, src: "select k from r where exists (select 1 from u where u.k = r.a) order by k", wrong: []string{order, reverse}},
		{profile: stmttest.Joins, src: "select t.k, u.k from t join u on u.g = t.a order by t.k, u.k limit 3", wrong: []string{more, another}},
		{profile: stmttest.ForeignKeys, setup: []string{"create table c (k int primary key, p int references t (k)) strict, without rowid"}, src: "drop table t", wrong: []string{more, another}},
	}
	// both is the pair, and the others are its instances.
	const both = "both instances"
	where := []string{"the main instance", "the other instance", both}
	for _, test := range tests {
		c := stmttest.Call{Src: test.src, Refusal: test.refusal, Form: test.form, Query: strings.HasPrefix(test.src, "select") || strings.Contains(test.src, " returning ")}
		if test.profile == stmttest.Mixed {
			c.Supported = true
		}
		// step runs the statement on a pair of its own, with the wrong answers planted at the place, and gives
		// whether each was planted and what the pair says.
		step := func(t *testing.T, seed uint64, at string, wrong func(answer) (answer, bool)) (planted bool, failure string) {
			t.Helper()
			p := newPair(t, newInstanceSeeded(t, engine.Options{}, nil, 0, seed), nil)
			for _, src := range append([]string{
				"create table t (k int primary key, a int, s text, h int not null) strict, without rowid", "create index ta on t (a)",
				"create table u (k int primary key, g int, s text) strict, without rowid",
				"insert into t values (1, 1, 'ab', 5), (2, 2, 'b', 4), (3, 1, 'abc', 3), (4, null, null, 2), (5, 2, 'c', 1)",
				"insert into u values (1, 2, 'x'), (2, 1, 'y'), (3, 1, 'x'), (4, 7, null)",
			}, test.setup...) {
				is.Equal(t, "", p.step(stmttest.Call{Src: src}), src)
			}
			p.of(test.profile)
			// The other instance reads by a path in turn.
			p.ways = int(seed)
			for n, i := range []*instance{p.i, p.other} {
				if at != both && at != where[n] {
					continue
				}
				i.overlay = func(src string, a answer) answer {
					if src != test.src {
						return a
					}
					b, ok := wrong(a)
					planted = planted || ok
					if !ok {
						return a
					}
					return b
				}
			}
			failure = p.step(c)
			return planted, failure
		}
		t.Run(fmt.Sprintf("should take the answer to %v in %v, and none with something wrong", test.src, test.profile.Name), func(t *testing.T) {
			if _, failure := step(t, 1, both, func(a answer) (answer, bool) { return a, false }); failure != "" {
				t.Fatal(failure)
			}
			for _, name := range test.wrong {
				for _, at := range where {
					planted := false
					for seed := uint64(1); seed <= 8 && !planted; seed++ {
						var failure string
						planted, failure = step(t, seed, at, wrongAnswers[name])
						if planted && failure == "" {
							t.Errorf("the pair takes %v of %v with the seed %v", name, at, seed)
						}
						if planted && name == value {
							is.True(t, strings.Contains(failure, "the first failure is integer division by zero") || strings.Contains(failure, "the first failure is s4ql: division by zero"), failure)
						}
					}
					if !planted {
						t.Errorf("%v: %v has nothing to plant", name, at)
					}
				}
			}
		})
	}
}

// raisedText is the text src with NULL for what fails in it, which SQLite runs where a statement that the engine made
// fails in SQLite's own order.
func raisedText(t testing.TB, src string) string {
	t.Helper()
	r, err := stmttest.Raise(src, 0)
	is.NotError(t, err)
	return r.Text(stmttest.RaisedForm{Hard: []int{}})
}
