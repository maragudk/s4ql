package expr_test

import (
	"fmt"
	"math"
	"testing"

	"google.golang.org/protobuf/proto"
	"maragu.dev/is"

	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
)

func TestBound_Eval_openZero(t *testing.T) {
	// evaluate the expression of the text over a row of the REAL columns a and b and the INT column i.
	evaluate := func(t *testing.T, src string, row ...*s4qlpb.Value) (expr.Value, error) {
		t.Helper()
		s, err := stmt.Check("update t set a = " + src)
		is.NotError(t, err, src)
		p, err := expr.Check(s.(*stmt.Update).Set[0].Value.Expression, func(n stmt.Name) (expr.Column, error) {
			switch n.Value {
			case "i":
				return expr.Column{Position: 2, Type: s4qlpb.Type_TYPE_INT}, nil
			case "b":
				return expr.Column{Position: 1, Type: s4qlpb.Type_TYPE_REAL}, nil
			}
			return expr.Column{Position: 0, Type: s4qlpb.Type_TYPE_REAL}, nil
		})
		is.NotError(t, err, src)
		b, err := p.Bind(nil, 1_000_000, expr.Env{})
		is.NotError(t, err, src)
		return b.Eval(row)
	}

	t.Run("should give an open zero only where the sign of one that the expression reads shows", func(t *testing.T) {
		tests := []struct{ src, want string }{
			{"a * 1.0", "0 or -0"},
			{"a * -1", "0 or -0"},
			{"a - 0.0", "0 or -0"},
			{"a + b", "0 or -0"},
			{"max(a, b)", "0 or -0"},
			{"coalesce(null, a * 2)", "0 or -0"},
			{"case when i = 1 then a * 1.0 else 2.5 end", "0 or -0"},
			{"case when i = 2 then a * 1.0 else 2.5 end", "2.5"},
			{"a + 0.0", "0"},
			{"-a", "0"},
			{"abs(a)", "0"},
			{"a * a", "0"},
			{"a - a", "0"},
			{"a + 1.5", "1.5"},
			{"cast(a as text)", "'0.0'"},
			{"cast(a as integer)", "0"},
			{"typeof(a)", "'real'"},
			{"case when a = 0.0 then 'y' else 'n' end", "'y'"},
			{"iif(a = b, 1, 0)", "1"},
			{"iif(a in (0.0), 1, 0)", "1"},
			{"nullif(a, 0.0)", "NULL"},
		}
		for _, test := range tests {
			v, err := evaluate(t, test.src, expr.OpenZero(), expr.OpenZero(), integer(1))
			is.NotError(t, err, test.src)
			is.Equal(t, test.want, v.String(), test.src)
			is.Equal(t, test.want == "0 or -0", expr.IsOpenZero(v.Proto()), test.src)
		}
	})

	t.Run("should take two copies of one open zero for one sign, and two open zeros for two", func(t *testing.T) {
		z := expr.OpenZero()
		v, err := evaluate(t, "a - b", z, z, integer(1))
		is.NotError(t, err)
		is.Equal(t, "0", v.String())
		v, err = evaluate(t, "a - b", z, expr.OpenZero(), integer(1))
		is.NotError(t, err)
		is.True(t, expr.IsOpenZero(v.Proto()))
		v, err = evaluate(t, "b", z, z, integer(1))
		is.NotError(t, err)
		same, err := expr.ValueOf(z)
		is.NotError(t, err)
		is.True(t, v == same)
	})

	t.Run("should be a real that is equal to 0.0, and stay open in an encoded value", func(t *testing.T) {
		z := expr.OpenZero()
		is.True(t, z.HasReal() && math.Float64bits(z.GetReal()) == 0)
		data, err := proto.Marshal(z)
		is.NotError(t, err)
		decoded := &s4qlpb.Value{}
		is.NotError(t, proto.Unmarshal(data, decoded))
		is.True(t, expr.IsOpenZero(decoded))
		v, err := expr.ValueOf(decoded)
		is.NotError(t, err)
		of, err := expr.ValueOf(z)
		is.NotError(t, err)
		is.True(t, v == of)
		f, ok := v.Real()
		is.True(t, ok && math.Float64bits(f) == 0)
		is.True(t, !expr.IsOpenZero(float(0)) && !expr.IsOpenZero(integer(0)) && !expr.IsOpenZero(null()))
	})

	t.Run("should give the error of an expression that reads an open zero", func(t *testing.T) {
		_, err := evaluate(t, "1.5 / a", expr.OpenZero(), float(1), integer(1))
		is.Error(t, expr.ErrDivisionByZero, err)
	})

	t.Run("should take every zero of an expression of many open zeros for an open one", func(t *testing.T) {
		src := "c0"
		row := []*s4qlpb.Value{expr.OpenZero()}
		for i := 1; i < 40; i++ {
			src += fmt.Sprintf(" + c%v", i)
			row = append(row, expr.OpenZero())
		}
		s, err := stmt.Check("update t set a = " + src)
		is.NotError(t, err)
		p, err := expr.Check(s.(*stmt.Update).Set[0].Value.Expression, func(n stmt.Name) (expr.Column, error) {
			var i int
			_, err := fmt.Sscanf(n.Value, "c%d", &i)
			return expr.Column{Position: i, Type: s4qlpb.Type_TYPE_REAL}, err
		})
		is.NotError(t, err)
		b, err := p.Bind(nil, 1_000_000, expr.Env{})
		is.NotError(t, err)
		v, err := b.Eval(row)
		is.NotError(t, err)
		is.True(t, expr.IsOpenZero(v.Proto()))
	})
}
