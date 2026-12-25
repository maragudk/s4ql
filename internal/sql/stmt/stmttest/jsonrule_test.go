package stmttest_test

import (
	"errors"
	"fmt"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

func TestEvaluationOf_json(t *testing.T) {
	t.Run("should read the kind, the operator, and the offset that the evaluator's error has", func(t *testing.T) {
		kinds := map[error]bool{}
		for _, src := range []string{
			`'{a:1}' -> '$'`, `cast('{a:1}' ->> '$' as text)`, `'{"a":1,"a":1}' -> '$'`, `'["\ud83d"]' ->> '$' is null`, `'{"\u0000":1}' -> '$'`,
			`cast('{}' ->> '$' as integer)`, `cast('[[]]' ->> '$[0]' as real)`, `cast('1' ->> '$' as text)`, `cast('9223372036854775808' ->> '$' as integer)`, `cast('1.5' ->> '$' as integer)`,
			`cast('{"a b":true}' ->> '$."a b"' as text)`, `cast('"x"' ->> '$' as real)`,
		} {
			s, err := stmt.Check("select " + src)
			is.NotError(t, err, src)
			x, err := expr.Check(s.(*stmt.Select).Results[0].Value.Expression, nil)
			is.NotError(t, err, src)
			b, err := x.Bind(nil, 1000, expr.Env{})
			is.NotError(t, err, src)
			_, err = b.Eval(nil)
			want, ok := errors.AsType[*expr.Error](err)
			is.True(t, ok, src)
			got, ok := stmttest.EvaluationOf(err.Error())
			is.True(t, ok, src+": "+err.Error())
			is.Equal(t, want.Kind, got.Kind, src)
			is.Equal(t, want.Op, got.Op, src)
			is.Equal(t, want.Function, got.Function, src)
			is.Equal(t, want.Span.Start, got.Span.Start, src)
			kinds[got.Kind] = true
		}
		is.Equal(t, len(stmttest.JSONKinds), len(kinds))
	})
}

func TestStandIn(t *testing.T) {
	// texts of the expressions and values of a join, or of what stands for it.
	texts := func(src string, standIn bool) []string {
		s, err := stmt.Check(src)
		is.NotError(t, err)
		if standIn {
			stmttest.StandIn(s)
		}
		var all []string
		sel := s.(*stmt.Select)
		for _, r := range sel.Results {
			if r.Value.Expression.Present() {
				text, _ := stmttest.ExpressionText(r.Value.Expression, nil)
				all = append(all, text)
			}
		}
		for _, c := range sel.Joins[0].On {
			if c.Expression.Present() {
				text, _ := stmttest.ExpressionText(c.Expression, nil)
				all = append(all, text, fmt.Sprint(c.Value.Value))
			}
		}
		return all
	}
	for _, test := range []struct{ name, src, as string }{
		{"a -> by a concatenation", "select x.d -> '$.a' from x join y on y.k = x.k", "select x.d || '$.a' from x join y on y.k = x.k"},
		{"a CAST to TEXT by one", "select cast(x.d ->> '$.a' as text) from x join y on y.k = x.k", "select x.d || '$.a' from x join y on y.k = x.k"},
		{"a CAST to a number by a length", "select x.k from x join y on y.k = x.k and cast(x.d ->> '$.a' as real) > 1.5", "select x.k from x join y on y.k = x.k and length(x.d || '$.a') > 1"},
		{"nothing of another expression", "select cast(x.d as int), lower(x.d) from x join y on y.k = x.k", "select cast(x.d as int), lower(x.d) from x join y on y.k = x.k"},
	} {
		t.Run("should replace "+test.name, func(t *testing.T) {
			is.EqualSlice(t, texts(test.as, false), texts(test.src, true))
		})
	}
}
