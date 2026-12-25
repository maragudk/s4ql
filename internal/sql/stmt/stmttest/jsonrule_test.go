package stmttest_test

import (
	"errors"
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
