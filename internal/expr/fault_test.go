package expr_test

import (
	"errors"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/expr"
)

func TestFault(t *testing.T) {
	r := row(integer(1), null(), float(0.5), null())
	one, two, none := expr.IntegerValue(1), expr.IntegerValue(2), expr.Value{}
	// Each fault changes the value of the expression right to wrong, and changes none of the same expressions
	// that hold nothing of what it decides.
	tests := []struct {
		name         string
		fault        expr.Fault
		src          string
		right, wrong expr.Value
	}{
		{"should give the last argument of coalesce that is not NULL", expr.FaultLastNotNull, "coalesce(b, a, 2, null)", one, two},
		{"should give the last argument of ifnull that is not NULL", expr.FaultLastNotNull, "ifnull(a, 2)", one, two},
		{"should give the second argument of ifnull for a first that is not NULL", expr.FaultIfnullTurned, "ifnull(a, 2)", one, two},
		{"should give the first argument of ifnull for one that is NULL", expr.FaultIfnullTurned, "ifnull(b, 2)", two, none},
		{"should give the second argument of nullif", expr.FaultNullifSecond, "nullif(a, 2)", one, two},
		{"should give the value after the last true condition", expr.FaultLastTrue, "case when a = 1 then 1 when a < 5 then 2 when a = 2 then 0 end", one, two},
		{"should take a condition that is NULL for true", expr.FaultNullTrue, "iif(b = 1, 2, 1)", one, two},
		{"should give 0 without an ELSE", expr.FaultElseZero, "case when a = 2 then 1 end", none, expr.IntegerValue(0)},
		{"should give an empty text without an ELSE", expr.FaultElseZero, "iif(a = 2, 'a')", none, expr.TextValue("")},
		{"should match NULL with NULL", expr.FaultNullsEqual, "case b when null then 2 else 1 end", one, two},
		{"should give a real for an integer after a real", expr.FaultFirstType, "coalesce(b + 0.5, a)", one, expr.RealValue(1)},
	}
	eval := func(t *testing.T, src string, fault expr.Fault) (expr.Value, error) {
		t.Helper()
		e, _, err := parse(src)
		is.NotError(t, err)
		x, err := expr.Check(e, resolve)
		is.NotError(t, err)
		b, err := x.Bind(nil, maxLength, expr.Env{Fault: fault})
		is.NotError(t, err)
		return b.Eval(r)
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			v, err := eval(t, test.src, 0)
			is.NotError(t, err)
			is.Equal(t, test.right, v)
			v, err = eval(t, test.src, test.fault)
			is.NotError(t, err)
			is.Equal(t, test.wrong, v)
		})
	}

	t.Run("should compute an operand that is not taken", func(t *testing.T) {
		const src = "coalesce(a, 1 / (a - 1))"
		v, err := eval(t, src, 0)
		is.NotError(t, err)
		is.Equal(t, one, v)
		_, err = eval(t, src, expr.FaultEager)
		is.True(t, errors.Is(err, expr.ErrDivisionByZero))
	})
}
