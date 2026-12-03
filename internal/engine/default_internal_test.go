package engine

import (
	"errors"
	"fmt"
	"testing"

	"google.golang.org/protobuf/proto"
	"maragu.dev/is"

	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
)

func TestStoredDefault(t *testing.T) {
	value := func(v stmt.Value) stmt.Expression { return stmt.Expression{Kind: stmt.ExprValue, Value: v} }
	op := func(k stmt.ExpressionKind, operands ...stmt.Expression) stmt.Expression {
		return stmt.Expression{Kind: k, Operands: operands}
	}
	call := func(f stmt.Function, x stmt.Expression) stmt.Expression {
		return stmt.Expression{Kind: stmt.ExprCall, Function: f, Operands: []stmt.Expression{x}}
	}
	// The kind of a literal and its value, written here and not by the library, whose text of a
	// message is not stable.
	text := func(v *s4qlpb.Value) string {
		switch v.WhichKind() {
		case s4qlpb.Value_Integer_case:
			return fmt.Sprint("integer:", v.GetInteger())
		case s4qlpb.Value_Real_case:
			return fmt.Sprint("real:", v.GetReal())
		case s4qlpb.Value_Text_case:
			return fmt.Sprintf("text:%q", v.GetText())
		case s4qlpb.Value_Blob_case:
			return fmt.Sprintf("blob:%q", v.GetBlob())
		}
		return fmt.Sprint("kind:", v.WhichKind())
	}

	t.Run("should write each operator and each function as its value of the commit format, with the operands in their order, and read the same expression back", func(t *testing.T) {
		for _, c := range []struct {
			e    stmt.Expression
			want string
		}{
			{op(stmt.ExprNegate, value(stmt.Integer(1))), "-(integer:1)"},
			{op(stmt.ExprAdd, value(stmt.Integer(1)), value(stmt.Integer(2))), "(integer:1 + integer:2)"},
			{op(stmt.ExprSubtract, value(stmt.Integer(1)), value(stmt.Real(2.5))), "(integer:1 - real:2.5)"},
			{op(stmt.ExprMultiply, value(stmt.Real(1.5)), value(stmt.Integer(2))), "(real:1.5 * integer:2)"},
			{op(stmt.ExprDivide, value(stmt.Integer(7)), value(stmt.Integer(2))), "(integer:7 / integer:2)"},
			{op(stmt.ExprConcat, value(stmt.Text("a")), value(stmt.Text("b"))), `(text:"a" || text:"b")`},
			{call(stmt.FuncLower, value(stmt.Text("A"))), `lower(text:"A")`},
			{call(stmt.FuncHex, value(stmt.Blob{0, 255})), `hex(blob:"\x00\xff")`},
			{op(stmt.ExprSubtract, op(stmt.ExprSubtract, value(stmt.Integer(9)), value(stmt.Integer(10))), value(stmt.Integer(1))), "((integer:9 - integer:10) - integer:1)"},
			{op(stmt.ExprSubtract, value(stmt.Integer(9)), op(stmt.ExprSubtract, value(stmt.Integer(10)), value(stmt.Integer(1)))), "(integer:9 - (integer:10 - integer:1))"},
			{op(stmt.ExprConcat, value(stmt.Text("m_")), call(stmt.FuncLower, call(stmt.FuncHex, value(stmt.Blob{1})))), `(text:"m_" || lower(hex(blob:"\x01")))`},
		} {
			tree, err := storedDefault(c.e)
			is.NotError(t, err)
			is.Equal(t, c.want, TreeText(tree, text))
			back, err := defaultExpression(tree)
			is.NotError(t, err)
			is.Equal(t, fmt.Sprintf("%#v", c.e), fmt.Sprintf("%#v", back), c.want)
			// The tree read back writes the same tree.
			again, err := storedDefault(back)
			is.NotError(t, err)
			is.True(t, proto.Equal(tree, again), c.want)
		}
	})

	t.Run("should have a value of the commit format for each function that the statement pass takes in a default, and for each operator of an expression without a column", func(t *testing.T) {
		is.Equal(t, len(storedFunctions), len(passFunctions))
		is.Equal(t, len(storedOperators), len(passOperators))
		for f := range storedFunctions {
			_, err := stmt.Check("create table t (k int primary key, v text default (" + f.String() + "('a'))) strict, without rowid")
			is.NotError(t, err, f.String())
		}
		for name := range s4qlpb.Operator_value {
			o := s4qlpb.Operator(s4qlpb.Operator_value[name])
			_, ok := passOperators[o]
			is.Equal(t, o != s4qlpb.Operator_OPERATOR_UNSPECIFIED, ok, name)
		}
		for name := range s4qlpb.Function_value {
			f := s4qlpb.Function(s4qlpb.Function_value[name])
			_, ok := passFunctions[f]
			is.Equal(t, f != s4qlpb.Function_FUNCTION_UNSPECIFIED, ok, name)
		}
	})

	t.Run("should fail with an internal error for a node that the pass never gives in a default", func(t *testing.T) {
		for _, e := range []stmt.Expression{
			value(stmt.Null{}),
			op(stmt.ExprAdd, value(stmt.Integer(1)), value(stmt.Null{})),
			{Kind: stmt.ExprColumn, Column: stmt.Name{Raw: "v", Value: "v"}},
			op(stmt.ExprAdd, value(stmt.Integer(1)), stmt.Expression{Kind: stmt.ExprParameter, Parameter: 1}),
			{Kind: stmt.ExprCompare, Operator: stmt.OpEqual, Operands: []stmt.Expression{value(stmt.Integer(1)), value(stmt.Integer(1))}},
			call(stmt.FuncHex+1, value(stmt.Text("a"))),
		} {
			_, err := storedDefault(e)
			is.True(t, errors.Is(err, ErrInternal), fmt.Sprintf("%#v: %v", e, err))
		}
	})
}

func TestDefaultExpression(t *testing.T) {
	literal := func(v int64) *s4qlpb.Expression {
		return s4qlpb.Expression_builder{Literal: s4qlpb.Value_builder{Integer: new(v)}.Build()}.Build()
	}
	operation := func(o s4qlpb.Operator, operands ...*s4qlpb.Expression) *s4qlpb.Expression {
		return s4qlpb.Expression_builder{Operation: s4qlpb.Operation_builder{Operator: new(o), Operands: operands}.Build()}.Build()
	}
	call := func(f s4qlpb.Function, arguments ...*s4qlpb.Expression) *s4qlpb.Expression {
		return s4qlpb.Expression_builder{Call: s4qlpb.Call_builder{Function: new(f), Arguments: arguments}.Build()}.Build()
	}

	t.Run("should fail with an internal error for a tree that the format does not give: an operator or a function that the engine does not know, another number of operands, a NULL, and a node of no kind", func(t *testing.T) {
		for name, e := range map[string]*s4qlpb.Expression{
			"an operator without a value":      operation(s4qlpb.Operator_OPERATOR_UNSPECIFIED, literal(1), literal(2)),
			"an operator of a later version":   operation(s4qlpb.Operator(99), literal(1), literal(2)),
			"a function without a value":       call(s4qlpb.Function_FUNCTION_UNSPECIFIED, literal(1)),
			"a function of a later version":    call(s4qlpb.Function(99), literal(1)),
			"a function inside an operation":   operation(s4qlpb.Operator_OPERATOR_ADD, literal(1), call(s4qlpb.Function(99), literal(1))),
			"a negation of two operands":       operation(s4qlpb.Operator_OPERATOR_NEGATE, literal(1), literal(2)),
			"an addition of one operand":       operation(s4qlpb.Operator_OPERATOR_ADD, literal(1)),
			"an addition of three operands":    operation(s4qlpb.Operator_OPERATOR_ADD, literal(1), literal(2), literal(3)),
			"a call without an argument":       call(s4qlpb.Function_FUNCTION_LOWER),
			"a call of two arguments":          call(s4qlpb.Function_FUNCTION_HEX, literal(1), literal(2)),
			"a NULL inside":                    operation(s4qlpb.Operator_OPERATOR_NEGATE, s4qlpb.Expression_builder{Literal: null()}.Build()),
			"a literal of no kind":             operation(s4qlpb.Operator_OPERATOR_NEGATE, s4qlpb.Expression_builder{Literal: &s4qlpb.Value{}}.Build()),
			"a node of no kind":                {},
			"a node of no kind as an operand":  operation(s4qlpb.Operator_OPERATOR_NEGATE, &s4qlpb.Expression{}),
			"a node of no kind as an argument": call(s4qlpb.Function_FUNCTION_LOWER, &s4qlpb.Expression{}),
		} {
			_, err := defaultExpression(e)
			is.True(t, errors.Is(err, ErrInternal), fmt.Sprint(name, ": ", err))
		}
	})
}
