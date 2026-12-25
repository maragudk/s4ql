package engine_test

import (
	"fmt"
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

func TestPair_invented(t *testing.T) {
	big := []any{strings.Repeat("a", 600), strings.Repeat("a", 600)}
	one := []any{int64(1), int64(1)}
	tests := []struct {
		name string
		src  string
		args []any
		// blind are the invented answers that the oracle takes.
		blind []string
	}{
		{name: "condition between values", src: "select k from t where ? = ? and k = 99 and s || (? || ?) = 'x'", args: append(one[:2:2], big...), blind: []string{"rows", "a division by zero", "an overflow", "a text that is too long", "a refusal of a comparison of equal types"}},
		{name: "division beside a condition between values", src: "select k from t where ? = ? and a / k = 1", args: one, blind: []string{"a division by zero", "an overflow", "a text that is too long", "a refusal of a comparison of equal types"}},
		{name: "join with a sum in a subquery", src: "select t.k from t join u on u.k = t.k where t.a / t.k = 1 and t.k < (select sum(k) from u)", blind: []string{"a division by zero", "an overflow", "a text that is too long", "a refusal", "a refusal of a comparison of equal types"}},
		{name: "join with a sum in a subquery and a long text", src: "select t.k from t join u on u.k = t.k where t.k = 99 and t.k < (select sum(k) from u) and t.s || (? || ?) = 'x'", args: big, blind: []string{"rows", "a text that is too long", "a refusal", "a refusal of a comparison of equal types"}},
		{name: "body", src: "select k from (select k, a, s from t) where a / k = 1", blind: []string{"a division by zero", "an overflow", "a text that is too long", "a refusal", "a refusal of a comparison of equal types"}},
		{name: "body with a long text", src: "select k from (select k, a, s from t) where k = 99 and s || (? || ?) = 'x'", args: big, blind: []string{"rows", "a text that is too long", "a refusal", "a refusal of a comparison of equal types"}},
		{name: "distinct", src: "select distinct a from t where a / k = 1", blind: []string{"a refusal", "a refusal of a comparison of equal types"}},
		{name: "window", src: "select k, row_number() over (order by k) from t where a / k = 1", blind: []string{"a refusal", "a refusal of a comparison of equal types"}},
		{name: "or", src: "select k from t where a / k = 1 or k = 2", blind: []string{"a refusal of a comparison of equal types"}},
		{name: "correlated subquery", src: "select k from t where exists (select 1 from u where u.k = t.k) and a / k = 1", blind: []string{"a refusal of a comparison of equal types"}},
		{name: "correlated subquery with a long text", src: "select k from t where k = 99 and exists (select 1 from u where u.k = t.k and t.s || (? || ?) = 'x')", args: big, blind: []string{"a refusal of a comparison of equal types"}},
		{name: "groups", src: "select a, count(*) from t where a / k = 1 group by a", blind: []string{"a division by zero", "an overflow", "a text that is too long"}},
		{name: "update", src: "update t set a = 1 where ? = ? and a / k = 1", args: one, blind: []string{"a division by zero", "an overflow", "a text that is too long", "a refusal of a comparison of equal types"}},
		{name: "column alone", src: "select k from t where k = 1"},
	}
	for _, test := range tests {
		t.Run("should take only the invented answers that it is blind to for a "+test.name, func(t *testing.T) {
			c := stmttest.Call{Src: test.src, Args: test.args, Query: strings.HasPrefix(test.src, "select")}
			// The statement runs once without an overlay, so that what the oracle refuses is the answer and not
			// the statement.
			is.Equal(t, "", newInventedPair(t).step(c), c.Src)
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
			is.Equal(t, fmt.Sprintf("%q", test.blind), fmt.Sprintf("%q", taken), c.Src)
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
	} {
		is.Equal(t, "", p.step(stmttest.Call{Src: src}))
	}
	return p
}
