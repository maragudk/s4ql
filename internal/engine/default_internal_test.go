package engine

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"
	"maragu.dev/is"

	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sqlite/fixedrandom"
)

func TestStoredDefault(t *testing.T) {
	value := func(v stmt.Value) stmt.Expression { return stmt.Expression{Kind: stmt.ExprValue, Value: v} }
	op := func(k stmt.ExpressionKind, operands ...stmt.Expression) stmt.Expression {
		return stmt.Expression{Kind: k, Operands: operands}
	}
	call := func(f stmt.Function, x stmt.Expression) stmt.Expression {
		return stmt.Expression{Kind: stmt.ExprCall, Function: f, Operands: []stmt.Expression{x}}
	}
	current := func(f stmt.Function) stmt.Expression { return stmt.Expression{Kind: stmt.ExprCall, Function: f} }
	calls := func(f stmt.Function, operands ...stmt.Expression) stmt.Expression {
		return stmt.Expression{Kind: stmt.ExprCall, Function: f, Operands: operands}
	}
	compares := func(o stmt.Operator, a, b stmt.Expression) stmt.Expression {
		return stmt.Expression{Kind: stmt.ExprCompare, Operator: o, Operands: []stmt.Expression{a, b}}
	}
	null := value(stmt.Null{})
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
		case s4qlpb.Value_Null_case:
			return "null"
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
			{call(stmt.FuncStrftime, value(stmt.Text("%Y-%m-%dT%H:%M:%fZ"))), `strftime(text:"%Y-%m-%dT%H:%M:%fZ")`},
			{call(stmt.FuncRandomblob, value(stmt.Integer(16))), "randomblob(integer:16)"},
			{current(stmt.FuncDate), "date()"},
			{current(stmt.FuncTime), "time()"},
			{current(stmt.FuncDatetime), "datetime()"},
			{op(stmt.ExprSubtract, current(stmt.FuncUnixepoch), value(stmt.Integer(86400))), "(unixepoch() - integer:86400)"},
			{op(stmt.ExprNegate, current(stmt.FuncJulianday)), "-(julianday())"},
			{calls(stmt.FuncCoalesce, null, value(stmt.Integer(1)), value(stmt.Integer(2))), "coalesce(null, integer:1, integer:2)"},
			{calls(stmt.FuncIfnull, null, value(stmt.Text("a"))), `ifnull(null, text:"a")`},
			{calls(stmt.FuncNullif, value(stmt.Integer(1)), value(stmt.Integer(2))), "nullif(integer:1, integer:2)"},
			{calls(stmt.FuncIif, compares(stmt.OpLess, value(stmt.Integer(1)), value(stmt.Integer(2))), value(stmt.Real(1.5))), "iif(integer:1 < integer:2, real:1.5)"},
			{calls(stmt.FuncIf, compares(stmt.OpGreaterOrEqual, null, value(stmt.Integer(2))), value(stmt.Integer(1)), null), "if(null >= integer:2, integer:1, null)"},
			{op(stmt.ExprCase, compares(stmt.OpEqual, value(stmt.Integer(1)), value(stmt.Integer(2))), value(stmt.Text("a")), compares(stmt.OpNotEqual, value(stmt.Integer(1)), null), null), `case when integer:1 = integer:2 then text:"a" when integer:1 != null then null end`},
			{op(stmt.ExprCase, op(stmt.ExprAnd, compares(stmt.OpLessOrEqual, value(stmt.Integer(1)), value(stmt.Integer(2))), compares(stmt.OpGreater, value(stmt.Integer(3)), value(stmt.Integer(4))), compares(stmt.OpGreater, value(stmt.Integer(5)), value(stmt.Integer(6)))), value(stmt.Integer(1)), value(stmt.Integer(0))), "case when integer:1 <= integer:2 and integer:3 > integer:4 and integer:5 > integer:6 then integer:1 else integer:0 end"},
			{op(stmt.ExprMatch, value(stmt.Integer(1)), value(stmt.Integer(2)), value(stmt.Text("a")), null, value(stmt.Text("b")), value(stmt.Text("c"))), `case integer:1 when integer:2 then text:"a" when null then text:"b" else text:"c" end`},
			{op(stmt.ExprCase, stmt.Expression{Kind: stmt.ExprIn, Operator: stmt.OpIn, Operands: []stmt.Expression{value(stmt.Integer(1)), value(stmt.Integer(2)), null}}, value(stmt.Integer(1)), stmt.Expression{Kind: stmt.ExprIn, Operator: stmt.OpNotIn, Operands: []stmt.Expression{null, value(stmt.Integer(2))}}, value(stmt.Integer(3))), "case when integer:1 IN (integer:2, null) then integer:1 when null NOT IN (integer:2) then integer:3 end"},
			{op(stmt.ExprCase, stmt.Expression{Kind: stmt.ExprIsNull, Operator: stmt.OpIsNull, Operands: []stmt.Expression{op(stmt.ExprNegate, value(stmt.Integer(1)))}}, value(stmt.Integer(1)), stmt.Expression{Kind: stmt.ExprIsNull, Operator: stmt.OpIsNotNull, Operands: []stmt.Expression{op(stmt.ExprNegate, value(stmt.Integer(2)))}}, value(stmt.Integer(3))), "case when -(integer:1) IS NULL then integer:1 when -(integer:2) IS NOT NULL then integer:3 end"},
			{call(stmt.FuncLength, value(stmt.Blob{1})), `length(blob:"\x01")`},
			{call(stmt.FuncUpper, value(stmt.Text("a"))), `upper(text:"a")`},
			{calls(stmt.FuncSubstr, value(stmt.Text("a")), value(stmt.Integer(1))), `substr(text:"a", integer:1)`},
			{calls(stmt.FuncSubstring, value(stmt.Text("a")), value(stmt.Integer(1)), value(stmt.Integer(-2))), `substring(text:"a", integer:1, integer:-2)`},
			{calls(stmt.FuncReplace, value(stmt.Text("a")), value(stmt.Text("b")), value(stmt.Text("c"))), `replace(text:"a", text:"b", text:"c")`},
			{call(stmt.FuncTrim, value(stmt.Text("a"))), `trim(text:"a")`},
			{calls(stmt.FuncLtrim, value(stmt.Text("a")), value(stmt.Text("b"))), `ltrim(text:"a", text:"b")`},
			{calls(stmt.FuncRtrim, value(stmt.Text("a")), value(stmt.Text("b"))), `rtrim(text:"a", text:"b")`},
			{calls(stmt.FuncInstr, value(stmt.Text("a")), value(stmt.Text("b"))), `instr(text:"a", text:"b")`},
			{call(stmt.FuncAbs, value(stmt.Real(-1.5))), "abs(real:-1.5)"},
			{calls(stmt.FuncRound, value(stmt.Real(1.5)), value(stmt.Integer(1))), "round(real:1.5, integer:1)"},
			{call(stmt.FuncUnicode, value(stmt.Text("a"))), `unicode(text:"a")`},
			{calls(stmt.FuncChar, value(stmt.Integer(65)), value(stmt.Integer(66)), value(stmt.Integer(67))), "char(integer:65, integer:66, integer:67)"},
			{call(stmt.FuncTypeof, null), "typeof(null)"},
			{call(stmt.FuncOctetLength, value(stmt.Text("a"))), `octet_length(text:"a")`},
			{call(stmt.FuncCastInteger, value(stmt.Text("1"))), `cast(text:"1" as INTEGER)`},
			{call(stmt.FuncCastReal, null), "cast(null as REAL)"},
			{call(stmt.FuncCastText, value(stmt.Integer(1))), "cast(integer:1 as TEXT)"},
			{call(stmt.FuncCastBlob, value(stmt.Text("a"))), `cast(text:"a" as BLOB)`},
			{calls(stmt.FuncMin, value(stmt.Integer(1)), null, value(stmt.Integer(2))), "min(integer:1, null, integer:2)"},
			{calls(stmt.FuncMax, value(stmt.Real(1)), value(stmt.Real(2))), "max(real:1, real:2)"},
			{op(stmt.ExprConcat, value(stmt.Text("m_")), call(stmt.FuncLower, call(stmt.FuncHex, call(stmt.FuncRandomblob, value(stmt.Integer(16)))))), `(text:"m_" || lower(hex(randomblob(integer:16))))`},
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
			typ, argument := "text", "'a'"
			switch f {
			case stmt.FuncRandomblob:
				typ, argument = "blob", "1"
			case stmt.FuncDate, stmt.FuncTime, stmt.FuncDatetime:
				argument = ""
			case stmt.FuncUnixepoch:
				typ, argument = "int", ""
			case stmt.FuncJulianday:
				typ, argument = "real", ""
			case stmt.FuncCoalesce, stmt.FuncIfnull, stmt.FuncNullif:
				argument = "'a', 'b'"
			case stmt.FuncIif, stmt.FuncIf:
				argument = "1 = 1, 'a'"
			case stmt.FuncLength, stmt.FuncUnicode, stmt.FuncOctetLength, stmt.FuncCastInteger:
				typ = "int"
			case stmt.FuncInstr:
				typ, argument = "int", "'a', 'b'"
			case stmt.FuncSubstr, stmt.FuncSubstring:
				argument = "'a', 1"
			case stmt.FuncReplace:
				argument = "'a', 'b', 'c'"
			case stmt.FuncAbs:
				typ, argument = "int", "1"
			case stmt.FuncRound:
				typ, argument = "real", "1.5"
			case stmt.FuncChar:
				argument = "65"
			case stmt.FuncCastReal:
				typ = "real"
			case stmt.FuncCastBlob:
				typ = "blob"
			case stmt.FuncMin, stmt.FuncMax:
				argument = "'a', 'b'"
			}
			_, err := stmt.Check("create table t (k int primary key, v " + typ + " default (" + f.Call(argument) + ")) strict, without rowid")
			is.NotError(t, err, f.String())
		}
		// Every function of the pass, which numbers them from 1 and names each, is stored exactly where
		// the pass takes it in a default, so that no create table that the pass takes fails at the
		// tree.
		functions := 0
		for f := stmt.Function(1); f.String() != ""; f++ {
			_, ok := storedFunctions[f]
			is.Equal(t, f.InDefault(), ok, f.String())
			functions++
		}
		is.True(t, functions >= len(storedFunctions), "the functions of the pass")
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
			call(stmt.FuncLower, null),
			compares(stmt.OpExists, value(stmt.Integer(1)), value(stmt.Integer(1))),
			calls(stmt.FuncCoalesce, null, op(stmt.ExprNegate, null)),
			call(stmt.Function(99), value(stmt.Text("a"))),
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
			"a call of date with an argument":  call(s4qlpb.Function_FUNCTION_DATE, literal(1)),
			"a call of two arguments":          call(s4qlpb.Function_FUNCTION_HEX, literal(1), literal(2)),
			"a NULL inside":                    operation(s4qlpb.Operator_OPERATOR_NEGATE, s4qlpb.Expression_builder{Literal: null()}.Build()),
			"a literal of no kind":             operation(s4qlpb.Operator_OPERATOR_NEGATE, s4qlpb.Expression_builder{Literal: &s4qlpb.Value{}}.Build()),
			"a node of no kind":                {},
			"a NULL alone":                     s4qlpb.Expression_builder{Literal: null()}.Build(),
			"a NULL inside a call":             call(s4qlpb.Function_FUNCTION_HEX, s4qlpb.Expression_builder{Literal: null()}.Build()),
			"a NULL inside AND":                operation(s4qlpb.Operator_OPERATOR_AND, s4qlpb.Expression_builder{Literal: null()}.Build(), literal(1)),
			"a coalesce of one argument":       call(s4qlpb.Function_FUNCTION_COALESCE, literal(1)),
			"an ifnull of three arguments":     call(s4qlpb.Function_FUNCTION_IFNULL, literal(1), literal(2), literal(3)),
			"a nullif of three arguments":      call(s4qlpb.Function_FUNCTION_NULLIF, literal(1), literal(2), literal(3)),
			"an iif of one argument":           call(s4qlpb.Function_FUNCTION_IIF, literal(1)),
			"a comparison of three operands":   operation(s4qlpb.Operator_OPERATOR_EQUAL, literal(1), literal(2), literal(3)),
			"a test for NULL of two operands":  operation(s4qlpb.Operator_OPERATOR_IS_NULL, literal(1), literal(2)),
			"an IN of no list":                 operation(s4qlpb.Operator_OPERATOR_IN, literal(1)),
			"an AND of one operand":            operation(s4qlpb.Operator_OPERATOR_AND, literal(1)),
			"a CASE of one operand":            operation(s4qlpb.Operator_OPERATOR_CASE, literal(1)),
			"a CASE of a value and one WHEN":   operation(s4qlpb.Operator_OPERATOR_CASE_OF, literal(1), literal(2)),
			"a node of no kind as an operand":  operation(s4qlpb.Operator_OPERATOR_NEGATE, &s4qlpb.Expression{}),
			"a node of no kind as an argument": call(s4qlpb.Function_FUNCTION_LOWER, &s4qlpb.Expression{}),
		} {
			_, err := defaultExpression(e)
			is.True(t, errors.Is(err, ErrInternal), fmt.Sprint(name, ": ", err))
		}
	})
}

// TestDefault_meanings pins what each stored operator and each stored function computes, by its
// number in the commit format: a tree that is stored with a number computes the same value, or
// fails with the same error, in every later version. A change of a line of this test is a change of
// a stored meaning, which takes a new value of the enumeration, and a new line here, instead.
func TestDefault_meanings(t *testing.T) {
	operators, functions := map[int32]bool{}, map[int32]bool{}
	integer := func(v int64) *s4qlpb.Expression {
		return s4qlpb.Expression_builder{Literal: s4qlpb.Value_builder{Integer: new(v)}.Build()}.Build()
	}
	real := func(v float64) *s4qlpb.Expression {
		return s4qlpb.Expression_builder{Literal: s4qlpb.Value_builder{Real: new(v)}.Build()}.Build()
	}
	text := func(v string) *s4qlpb.Expression {
		return s4qlpb.Expression_builder{Literal: s4qlpb.Value_builder{Text: new(v)}.Build()}.Build()
	}
	blob := func(v ...byte) *s4qlpb.Expression {
		return s4qlpb.Expression_builder{Literal: s4qlpb.Value_builder{Blob: append([]byte{}, v...)}.Build()}.Build()
	}
	operation := func(number int32, operands ...*s4qlpb.Expression) *s4qlpb.Expression {
		return s4qlpb.Expression_builder{Operation: s4qlpb.Operation_builder{Operator: new(s4qlpb.Operator(number)), Operands: operands}.Build()}.Build()
	}
	call := func(number int32, arguments ...*s4qlpb.Expression) *s4qlpb.Expression {
		return s4qlpb.Expression_builder{Call: s4qlpb.Call_builder{Function: new(s4qlpb.Function(number)), Arguments: arguments}.Build()}.Build()
	}
	none := s4qlpb.Expression_builder{Literal: null()}.Build()
	fails := operation(5, integer(1), integer(0))
	compared := func(e *s4qlpb.Expression) *s4qlpb.Expression { return operation(7, e, integer(1)) }
	yes, no, unknown := compared(integer(1)), compared(integer(2)), compared(none)
	// truths of the operators of the numbers on the operands: 1 for true and 0 for false or NULL, of each.
	// An operator and its opposite both give 0 where they are NULL.
	truths := func(numbers ...int32) func(...*s4qlpb.Expression) *s4qlpb.Expression {
		return func(operands ...*s4qlpb.Expression) *s4qlpb.Expression {
			var all *s4qlpb.Expression
			for _, n := range numbers {
				o := operation(n, operands...)
				one := operation(18, o, text("1"), text("0"))
				operators[n] = true
				if all == nil {
					all = one
				} else {
					all = operation(6, all, one)
				}
			}
			return all
		}
	}
	const smallest, largest = math.MinInt64, math.MaxInt64
	// The length limit of the computation, under which a text of 1001 bytes is too long.
	const limit = 1000
	long := strings.Repeat("a", limit)

	// The instant of the statement that computes a tree, and one before the year 0 and one after
	// the range of the functions of date and time.
	instant := time.Date(2026, 12, 4, 13, 14, 15, 678_999_999, time.UTC)
	before := time.Date(-5, 3, 1, 1, 2, 3, 0, time.UTC)
	after := time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
	fixed := func(n int) string {
		p := make([]byte, n)
		fixedrandom.Fill(p)
		return fmt.Sprintf("%x", p)
	}

	// compute the tree as an insert computes the default of a column, at the instant at, with the
	// bytes of fixedrandom.Fill: the kind of the value and the value, or the error.
	compute := func(t *testing.T, tree *s4qlpb.Expression, at time.Time) (string, error) {
		t.Helper()
		e, err := defaultExpression(tree)
		is.NotError(t, err)
		bound, err := bindExpression(s4qlpb.CreateTable_builder{Table: new("t")}.Build(), e, nil, limit, expr.Env{Now: func() time.Time { return at }, Random: fixedrandom.Fill})
		is.NotError(t, err)
		v, err := bound.Eval(nil)
		if err != nil {
			return "", err
		}
		switch value := v.Proto(); value.WhichKind() {
		case s4qlpb.Value_Null_case:
			return "null", nil
		case s4qlpb.Value_Integer_case:
			return fmt.Sprint("integer ", value.GetInteger()), nil
		case s4qlpb.Value_Real_case:
			return "real " + strconv.FormatFloat(value.GetReal(), 'g', -1, 64), nil
		case s4qlpb.Value_Text_case:
			return fmt.Sprintf("text %q", value.GetText()), nil
		case s4qlpb.Value_Blob_case:
			return fmt.Sprintf("blob %x", value.GetBlob()), nil
		default:
			return fmt.Sprint("kind ", value.WhichKind()), nil
		}
	}

	for _, c := range []struct {
		name string
		tree *s4qlpb.Expression
		at   time.Time
		want string
		fail error
	}{
		// OPERATOR_NEGATE = 1.
		{name: "-(5)", tree: operation(1, integer(5)), want: "integer -5"},
		{name: "-(1.5)", tree: operation(1, real(1.5)), want: "real -1.5"},
		// A real of -0.0 is stored as 0.0.
		{name: "-(0.0)", tree: operation(1, real(0)), want: "real 0"},
		{name: "-(largest)", tree: operation(1, integer(largest)), want: "integer -9223372036854775807"},
		{name: "-(smallest)", tree: operation(1, integer(smallest)), fail: expr.ErrOverflow},
		// OPERATOR_ADD = 2.
		{name: "1 + 2", tree: operation(2, integer(1), integer(2)), want: "integer 3"},
		{name: "1 + 2.5", tree: operation(2, integer(1), real(2.5)), want: "real 3.5"},
		{name: "2.5 + 1", tree: operation(2, real(2.5), integer(1)), want: "real 3.5"},
		{name: "0.1 + 0.2", tree: operation(2, real(0.1), real(0.2)), want: "real 0.30000000000000004"},
		{name: "largest + 1", tree: operation(2, integer(largest), integer(1)), fail: expr.ErrOverflow},
		{name: "1e308 + 1e308", tree: operation(2, real(1e308), real(1e308)), fail: expr.ErrNotFinite},
		// OPERATOR_SUBTRACT = 3.
		{name: "7 - 4", tree: operation(3, integer(7), integer(4)), want: "integer 3"},
		{name: "4 - 7.5", tree: operation(3, integer(4), real(7.5)), want: "real -3.5"},
		{name: "smallest - 1", tree: operation(3, integer(smallest), integer(1)), fail: expr.ErrOverflow},
		{name: "-1e308 - 1e308", tree: operation(3, real(-1e308), real(1e308)), fail: expr.ErrNotFinite},
		// OPERATOR_MULTIPLY = 4.
		{name: "3 * 4", tree: operation(4, integer(3), integer(4)), want: "integer 12"},
		{name: "1.5 * 2", tree: operation(4, real(1.5), integer(2)), want: "real 3"},
		{name: "4611686018427387904 * 2", tree: operation(4, integer(4611686018427387904), integer(2)), fail: expr.ErrOverflow},
		{name: "smallest * -1", tree: operation(4, integer(smallest), integer(-1)), fail: expr.ErrOverflow},
		{name: "1e308 * 10.0", tree: operation(4, real(1e308), real(10)), fail: expr.ErrNotFinite},
		// OPERATOR_DIVIDE = 5.
		{name: "7 / 2", tree: operation(5, integer(7), integer(2)), want: "integer 3"},
		{name: "-7 / 2", tree: operation(5, integer(-7), integer(2)), want: "integer -3"},
		{name: "7 / -2", tree: operation(5, integer(7), integer(-2)), want: "integer -3"},
		{name: "7 / 2.0", tree: operation(5, integer(7), real(2)), want: "real 3.5"},
		{name: "1 / 0", tree: operation(5, integer(1), integer(0)), fail: expr.ErrDivisionByZero},
		{name: "1.5 / 0.0", tree: operation(5, real(1.5), real(0)), fail: expr.ErrDivisionByZero},
		{name: "1 / 0.0", tree: operation(5, integer(1), real(0)), fail: expr.ErrDivisionByZero},
		{name: "smallest / -1", tree: operation(5, integer(smallest), integer(-1)), fail: expr.ErrOverflow},
		// OPERATOR_CONCATENATE = 6.
		{name: "'a' || 'b'", tree: operation(6, text("a"), text("b")), want: `text "ab"`},
		{name: "'' || 'Å'", tree: operation(6, text(""), text("Å")), want: `text "Å"`},
		{name: "a text of the limit", tree: operation(6, text(long[:limit-1]), text("b")), want: fmt.Sprintf("text %q", long[:limit-1]+"b")},
		{name: "a text over the limit", tree: operation(6, text(long), text("b")), fail: expr.ErrTooLong},
		// FUNCTION_LOWER = 1: the ASCII letters only.
		{name: "lower('AbÅZ@[')", tree: call(1, text("AbÅZ@[")), want: `text "abÅz@["`},
		// FUNCTION_HEX = 2: the bytes in upper-case digits.
		{name: "hex(x'00ff1a')", tree: call(2, blob(0, 0xff, 0x1a)), want: `text "00FF1A"`},
		{name: "hex('aÅ')", tree: call(2, text("aÅ")), want: `text "61C385"`},
		{name: "hex(x'')", tree: call(2, blob()), want: `text ""`},
		{name: "hex of a text over half the limit", tree: call(2, text(long[:limit/2+1])), fail: expr.ErrTooLong},
		// The operands in their order, and a tree of several levels.
		{name: "(9 - 10) - 1", tree: operation(3, operation(3, integer(9), integer(10)), integer(1)), want: "integer -2"},
		{name: "9 - (10 - 1)", tree: operation(3, integer(9), operation(3, integer(10), integer(1))), want: "integer 0"},
		{name: "'m_' || lower(hex(x'ab'))", tree: operation(6, text("m_"), call(1, call(2, blob(0xab)))), want: `text "m_ab"`},
		// FUNCTION_STRFTIME = 3: the instant of the statement, to the millisecond, rounded down, in UTC.
		{name: "goqite's strftime", tree: call(3, text("%Y-%m-%dT%H:%M:%fZ")), want: `text "2026-12-04T13:14:15.678Z"`},
		{name: "strftime('%j %s %% %H')", tree: call(3, text("%j %s %% %H")), want: `text "338 1796390055 % 13"`},
		{name: "strftime('')", tree: call(3, text("")), want: `text ""`},
		{name: "strftime of an unknown specifier", tree: call(3, text("%Y %Q")), want: "null"},
		{name: "strftime of a % at the end", tree: call(3, text("%Y %")), want: "null"},
		{name: "strftime after 9999", tree: call(3, text("%Y")), at: after, fail: expr.ErrTimeRange},
		{name: "strftime of a text as long as the limit", tree: call(3, text(long)), fail: expr.ErrTooLong},
		{name: "strftime of a text one shorter than the limit", tree: call(3, text(long[1:])), want: fmt.Sprintf("text %q", long[1:])},
		{name: "strftime of a format of strftime", tree: call(3, operation(6, text("%"), call(3, text("%m")))), want: "null"},
		// NULL through the functions of text, as SQLite gives it.
		{name: "'a' || NULL", tree: operation(6, text("a"), call(3, text("%Q"))), want: "null"},
		{name: "NULL || 'a'", tree: operation(6, call(3, text("%Q")), text("a")), want: "null"},
		{name: "lower(NULL)", tree: call(1, call(3, text("%Q"))), want: "null"},
		{name: "hex(NULL)", tree: call(2, call(3, text("%Q"))), want: `text ""`},
		{name: "strftime(NULL)", tree: call(3, call(3, text("%Q"))), want: "null"},
		// FUNCTION_RANDOMBLOB = 4: the bytes of the host, here those of fixedrandom.Fill.
		{name: "randomblob(16)", tree: call(4, integer(16)), want: "blob " + fixed(16)},
		{name: "randomblob(1)", tree: call(4, integer(1)), want: "blob " + fixed(1)},
		{name: "randomblob of the limit", tree: call(4, integer(limit)), want: "blob " + fixed(limit)},
		{name: "randomblob over the limit", tree: call(4, integer(limit+1)), fail: expr.ErrTooLong},
		{name: "randomblob(0)", tree: call(4, integer(0)), fail: expr.ErrRandomLength},
		{name: "randomblob(1 - 2)", tree: call(4, operation(3, integer(1), integer(2))), fail: expr.ErrRandomLength},
		{name: "randomblob(smallest)", tree: call(4, integer(smallest)), fail: expr.ErrRandomLength},
		{name: "goqite's id", tree: operation(6, text("m_"), call(1, call(2, call(4, integer(16))))), want: `text "m_` + fixed(16) + `"`},
		{name: "hex(randomblob(4))", tree: call(2, call(4, integer(4))), want: fmt.Sprintf("text %q", strings.ToUpper(fixed(4)))},
		// FUNCTION_DATE = 5, FUNCTION_TIME = 6, FUNCTION_DATETIME = 7, FUNCTION_UNIXEPOCH = 8, and
		// FUNCTION_JULIANDAY = 9: the instant of the statement, in UTC.
		{name: "date()", tree: call(5), want: `text "2026-12-04"`},
		{name: "time()", tree: call(6), want: `text "13:14:15"`},
		{name: "datetime()", tree: call(7), want: `text "2026-12-04 13:14:15"`},
		{name: "unixepoch()", tree: call(8), want: "integer 1796390055"},
		{name: "julianday()", tree: call(9), want: "real 2.461379051570347e+06"},
		{name: "date() before the year 0", tree: call(5), at: before, want: `text "-0005-03-01"`},
		{name: "datetime() before the year 0", tree: call(7), at: before, want: `text "-0005-03-01 01:02:03"`},
		{name: "date() after 9999", tree: call(5), at: after, fail: expr.ErrTimeRange},
		{name: "time() after 9999", tree: call(6), at: after, fail: expr.ErrTimeRange},
		{name: "datetime() after 9999", tree: call(7), at: after, fail: expr.ErrTimeRange},
		{name: "unixepoch() after 9999", tree: call(8), at: after, fail: expr.ErrTimeRange},
		{name: "julianday() after 9999", tree: call(9), at: after, fail: expr.ErrTimeRange},
		{name: "unixepoch() - 86400", tree: operation(3, call(8), integer(86400)), want: "integer 1796303655"},
		// FUNCTION_COALESCE = 10: the first argument that is not NULL, and no argument after it.
		{name: "coalesce(NULL, 2, 1 / 0)", tree: call(10, none, integer(2), fails), want: "integer 2"},
		{name: "coalesce(NULL, NULL)", tree: call(10, none, none), want: "null"},
		{name: "coalesce(NULL, 1 / 0, 2)", tree: call(10, none, fails, integer(2)), fail: expr.ErrDivisionByZero},
		// FUNCTION_IFNULL = 11.
		{name: "ifnull('a', 'b')", tree: call(11, text("a"), text("b")), want: `text "a"`},
		{name: "ifnull(NULL, 'b')", tree: call(11, none, text("b")), want: `text "b"`},
		{name: "ifnull(1, 1 / 0)", tree: call(11, integer(1), fails), want: "integer 1"},
		// FUNCTION_NULLIF = 12: both arguments are computed, and NULL equals nothing.
		{name: "nullif(1, 2)", tree: call(12, integer(1), integer(2)), want: "integer 1"},
		{name: "nullif(2, 2)", tree: call(12, integer(2), integer(2)), want: "null"},
		{name: "nullif(1, NULL)", tree: call(12, integer(1), none), want: "integer 1"},
		{name: "nullif(NULL, 1 / 0)", tree: call(12, none, fails), fail: expr.ErrDivisionByZero},
		{name: "nullif('a', 'A')", tree: call(12, text("a"), text("A")), want: `text "a"`},
		// FUNCTION_IIF = 13 and FUNCTION_IF = 14.
		{name: "iif(1 = 1, 'a', 'b')", tree: call(13, yes, text("a"), text("b")), want: `text "a"`},
		{name: "iif(1 = 2, 1 / 0, 7)", tree: call(13, no, fails, integer(7)), want: "integer 7"},
		{name: "iif(1 = NULL, 'a')", tree: call(13, unknown, text("a")), want: "null"},
		{name: "iif(1 = 2, 'a', 1 = 1, 'b', 'c')", tree: call(13, no, text("a"), yes, text("b"), text("c")), want: `text "b"`},
		{name: "if(1 = 2, 'a', 'b')", tree: call(14, no, text("a"), text("b")), want: `text "b"`},
		{name: "if(1 = 1, 'a')", tree: call(14, yes, text("a")), want: `text "a"`},
		// FUNCTION_LENGTH = 15: the characters of a text, and the bytes of a blob.
		{name: "length('é😀')", tree: call(15, text("é😀")), want: "integer 2"},
		{name: "length(x'c3a9')", tree: call(15, blob(0xc3, 0xa9)), want: "integer 2"},
		// FUNCTION_UPPER = 16: of the letters of ASCII.
		{name: "upper('aZé')", tree: call(16, text("aZé")), want: `text "AZé"`},
		// FUNCTION_SUBSTR = 17 and FUNCTION_SUBSTRING = 18: from 1, or from the end, and a negative length
		// gives what comes before.
		{name: "substr('éabc', 2)", tree: call(17, text("éabc"), integer(2)), want: `text "abc"`},
		{name: "substr('éabc', -3, 2)", tree: call(17, text("éabc"), integer(-3), integer(2)), want: `text "ab"`},
		{name: "substr('éabc', 0, 2)", tree: call(17, text("éabc"), integer(0), integer(2)), want: `text "é"`},
		{name: "substring(x'010203', 3, -2)", tree: call(18, blob(1, 2, 3), integer(3), integer(-2)), want: "blob 0102"},
		{name: "substring(x'', 1)", tree: call(18, blob(), integer(1)), want: "null"},
		// FUNCTION_REPLACE = 19.
		{name: "replace('aaa', 'aa', 'b')", tree: call(19, text("aaa"), text("aa"), text("b")), want: `text "ba"`},
		{name: "replace('aaa', '', 'b')", tree: call(19, text("aaa"), text(""), text("b")), want: `text "aaa"`},
		// FUNCTION_TRIM = 20, FUNCTION_LTRIM = 21, and FUNCTION_RTRIM = 22: spaces, or the characters of a set.
		{name: "trim(' \ta ')", tree: call(20, text(" \ta ")), want: `text "\ta"`},
		{name: "trim('éaxé', 'éa')", tree: call(20, text("éaxé"), text("éa")), want: `text "x"`},
		{name: "ltrim('xax', 'x')", tree: call(21, text("xax"), text("x")), want: `text "ax"`},
		{name: "rtrim('xax', 'x')", tree: call(22, text("xax"), text("x")), want: `text "xa"`},
		// FUNCTION_INSTR = 23: in characters of a text and in bytes of a blob, and 0 for none.
		{name: "instr('éab', 'b')", tree: call(23, text("éab"), text("b")), want: "integer 3"},
		{name: "instr(x'c3a962', x'62')", tree: call(23, blob(0xc3, 0xa9, 0x62), blob(0x62)), want: "integer 3"},
		{name: "instr('a', 'A')", tree: call(23, text("a"), text("A")), want: "integer 0"},
		{name: "instr('a', '')", tree: call(23, text("a"), text("")), want: "integer 1"},
		// FUNCTION_ABS = 24.
		{name: "abs(-2)", tree: call(24, integer(-2)), want: "integer 2"},
		{name: "abs(-2.5)", tree: call(24, real(-2.5)), want: "real 2.5"},
		{name: "abs(-9223372036854775808)", tree: call(24, integer(math.MinInt64)), fail: expr.ErrAbsolute},
		// FUNCTION_ROUND = 25: a real, away from zero at a half, by SQLite's own digits.
		{name: "round(-2.5)", tree: call(25, real(-2.5)), want: "real -3"},
		{name: "round(-1.25, 1)", tree: call(25, real(-1.25), integer(1)), want: "real -1.3"},
		{name: "round(1.005, 2)", tree: call(25, real(1.005), integer(2)), want: "real 1"},
		{name: "round(7)", tree: call(25, integer(7)), want: "real 7"},
		// FUNCTION_UNICODE = 26.
		{name: "unicode('éa')", tree: call(26, text("éa")), want: "integer 233"},
		{name: "unicode('')", tree: call(26, text("")), want: "null"},
		// FUNCTION_CHAR = 27.
		{name: "char(233, 97)", tree: call(27, integer(233), integer(97)), want: `text "éa"`},
		{name: "char(-1)", tree: call(27, integer(-1)), want: "text \"\uFFFD\""},
		{name: "char(0)", tree: call(27, integer(0)), fail: expr.ErrInvalidText},
		// FUNCTION_TYPEOF = 28.
		{name: "typeof(NULL)", tree: call(28, none), want: `text "null"`},
		{name: "typeof(1.0)", tree: call(28, real(1)), want: `text "real"`},
		// FUNCTION_OCTET_LENGTH = 29.
		{name: "octet_length('é😀')", tree: call(29, text("é😀")), want: "integer 6"},
		// FUNCTION_CAST_INTEGER = 30: the prefix that is a decimal integer, and a real without its fraction.
		{name: "cast(' -12.9x' as integer)", tree: call(30, text(" -12.9x")), want: "integer -12"},
		{name: "cast('0x1F' as integer)", tree: call(30, text("0x1F")), want: "integer 0"},
		{name: "cast(-2.9 as integer)", tree: call(30, real(-2.9)), want: "integer -2"},
		{name: "cast(1e300 as integer)", tree: call(30, real(1e300)), want: "integer 9223372036854775807"},
		// FUNCTION_CAST_REAL = 31.
		{name: "cast('-1.5e1x' as real)", tree: call(31, text("-1.5e1x")), want: "real -15"},
		{name: "cast('1e400' as real)", tree: call(31, text("1e400")), fail: expr.ErrNotFinite},
		// FUNCTION_CAST_TEXT = 32: a real with 17 digits at most, and the bytes of a blob.
		{name: "cast(0.1 as text)", tree: call(32, real(0.1)), want: `text "0.1"`},
		{name: "cast(1e15 as text)", tree: call(32, real(1e15)), want: `text "1000000000000000.0"`},
		{name: "cast(1e18 as text)", tree: call(32, real(1e18)), want: `text "1.0e+18"`},
		{name: "cast(x'ff' as text)", tree: call(32, blob(0xff)), fail: expr.ErrInvalidText},
		// FUNCTION_CAST_BLOB = 33.
		{name: "cast(12 as blob)", tree: call(33, integer(12)), want: "blob 3132"},
		{name: "cast(NULL as blob)", tree: call(33, none), want: "null"},
		// FUNCTION_MIN = 34 and FUNCTION_MAX = 35: every argument is computed, and NULL gives NULL.
		{name: "min(2, 1, 3)", tree: call(34, integer(2), integer(1), integer(3)), want: "integer 1"},
		{name: "min(1, NULL)", tree: call(34, integer(1), none), want: "null"},
		{name: "min(NULL, 1 / 0)", tree: call(34, none, fails), fail: expr.ErrDivisionByZero},
		{name: "max('a', 'B')", tree: call(35, text("a"), text("B")), want: `text "a"`},
		// OPERATOR_EQUAL = 7 to OPERATOR_GREATER_OR_EQUAL = 12, each true, and false or NULL.
		{name: "the six comparisons of 1 and 2", tree: truths(7, 8, 9, 10, 11, 12)(integer(1), integer(2)), want: `text "011100"`},
		{name: "the six comparisons of 2 and 2", tree: truths(7, 8, 9, 10, 11, 12)(integer(2), integer(2)), want: `text "100101"`},
		{name: "the six comparisons of 'b' and 'B'", tree: truths(7, 8, 9, 10, 11, 12)(text("b"), text("B")), want: `text "010011"`},
		{name: "the six comparisons of 1 and NULL", tree: truths(7, 8, 9, 10, 11, 12)(integer(1), none), want: `text "000000"`},
		// OPERATOR_IS_NULL = 13 and OPERATOR_IS_NOT_NULL = 14.
		{name: "the tests of NULL for NULL", tree: truths(13, 14)(call(10, none, none)), want: `text "10"`},
		{name: "the tests of 1 for NULL", tree: truths(13, 14)(call(10, none, integer(1))), want: `text "01"`},
		// OPERATOR_IN = 15 and OPERATOR_NOT_IN = 16.
		{name: "2 in and not in (1, 2)", tree: truths(15, 16)(integer(2), integer(1), integer(2)), want: `text "10"`},
		{name: "2 in and not in (1, 3)", tree: truths(15, 16)(integer(2), integer(1), integer(3)), want: `text "01"`},
		{name: "2 in and not in (1, NULL)", tree: truths(15, 16)(integer(2), integer(1), none), want: `text "00"`},
		{name: "2 in and not in (NULL, 2)", tree: truths(15, 16)(integer(2), none, integer(2)), want: `text "10"`},
		// OPERATOR_AND = 17: no operand after the first that is false or NULL.
		{name: "yes and yes and yes", tree: truths(17)(yes, yes, yes), want: `text "1"`},
		{name: "yes and no and an error", tree: truths(17)(yes, no, compared(fails)), want: `text "0"`},
		{name: "yes and an error", tree: truths(17)(yes, compared(fails)), fail: expr.ErrDivisionByZero},
		// OPERATOR_CASE = 18: the first WHEN that is true decides.
		{name: "case when no then 1 / 0 when yes then 2 when yes then 3 else 1 / 0 end", tree: operation(18, no, fails, yes, integer(2), yes, integer(3), fails), want: "integer 2"},
		{name: "case when NULL then 1 end", tree: operation(18, unknown, integer(1)), want: "null"},
		{name: "case when no then 1 else 5 end", tree: operation(18, no, integer(1), integer(5)), want: "integer 5"},
		// OPERATOR_CASE_OF = 19: NULL is equal to nothing.
		{name: "case 2 when 1 then 'a' when 2 then 'b' else 'c' end", tree: operation(19, integer(2), integer(1), text("a"), integer(2), text("b"), text("c")), want: `text "b"`},
		{name: "case NULL when NULL then 'a' else 'c' end", tree: operation(19, none, none, text("a"), text("c")), want: `text "c"`},
		{name: "case 2 when 2 then 1 when 1 / 0 then 3 end", tree: operation(19, integer(2), integer(2), integer(1), fails, integer(3)), want: "integer 1"},
		{name: "case 2 when 1 then 1 end", tree: operation(19, integer(2), integer(1), integer(1)), want: "null"},
	} {
		if o := c.tree.GetOperation(); c.tree.HasOperation() {
			operators[int32(o.GetOperator())] = true
		}
		if f := c.tree.GetCall(); c.tree.HasCall() {
			functions[int32(f.GetFunction())] = true
		}
		at := c.at
		if at.IsZero() {
			at = instant
		}
		got, err := compute(t, c.tree, at)
		if c.fail != nil {
			is.True(t, errors.Is(err, c.fail), fmt.Sprint(c.name, ": ", got, ", ", err))
			continue
		}
		is.NotError(t, err, c.name)
		is.Equal(t, c.want, got, c.name)
	}
	// Each value of the enumerations has its lines above.
	for number, name := range s4qlpb.Operator_name {
		is.Equal(t, number != 0, operators[number], name)
	}
	for number, name := range s4qlpb.Function_name {
		is.Equal(t, number != 0, functions[number], name)
	}
}

// ComputeDefault the tree e of the DEFAULT of a column, which no literal alone is, by the steps of
// [insert.compute] and [bindExpression], written again here: [defaultExpression], then the check,
// the binding under the length limit and with the env of the statement, which gives the time of
// strftime and the bytes of randomblob, and the evaluation of the evaluator. It gives the value, of
// any class, or NULL, or the error of the evaluator before [fromExpr]: an [*expr.Error] for an
// evaluation error and for a text or a blob that is too long, also a literal, and an internal error
// for a tree that the engine does not read. A change of the steps of insert.compute does not show
// here.
func ComputeDefault(e *s4qlpb.Expression, limit int, env expr.Env) (*s4qlpb.Value, error) {
	x, err := defaultExpression(e)
	if err != nil {
		return nil, err
	}
	program, err := expr.Check(x, func(name stmt.Name) (expr.Column, error) {
		return expr.Column{}, internalError("a default of the column %v", name.Value)
	})
	if err != nil {
		return nil, err
	}
	bound, err := program.Bind(nil, limit, env)
	if err != nil {
		return nil, err
	}
	v, err := bound.Eval(nil)
	if err != nil {
		return nil, err
	}
	return v.Proto(), nil
}

// TestDefault_typings holds the three places that know the types of a stored function to each other:
// the signatures of the commit format, which a reader checks a tree by; [stmt.TypeOf] and the
// refusals of the statement pass, which take a default when its table is created; and the check of
// the evaluator, which computes it. For each function of [storedFunctions], with one, two, and three
// literals of each type as its arguments, as the default of a column of each type, the format takes the tree exactly
// where the pass takes the text and the evaluator checks the expression to the type of the column,
// so that no change of one alone lets a default through that another refuses, or refuses one that
// the others take.
func TestDefault_typings(t *testing.T) {
	arguments := []struct {
		text  string
		value stmt.Value
	}{
		{"16", stmt.Integer(16)},
		{"1.5", stmt.Real(1.5)},
		{"'%Y'", stmt.Text("%Y")},
		{"x'01'", stmt.Blob{1}},
	}
	types := []struct {
		name  string
		typ   s4qlpb.Type
		class expr.Type
	}{
		{"int", s4qlpb.Type_TYPE_INT, expr.TypeInteger},
		{"real", s4qlpb.Type_TYPE_REAL, expr.TypeReal},
		{"text", s4qlpb.Type_TYPE_TEXT, expr.TypeText},
		{"blob", s4qlpb.Type_TYPE_BLOB, expr.TypeBlob},
	}
	// The lists of one, two, and three arguments.
	lists := [][]int{{0}, {1}, {2}, {3}}
	for from := 0; len(lists[from]) < 3; from++ {
		for a := range arguments {
			lists = append(lists, append(slices.Clone(lists[from]), a))
		}
	}
	is.Equal(t, 4+16+64, len(lists))
	taken := 0
	for f := range storedFunctions {
		if (stmt.Expression{Kind: stmt.ExprCall, Function: f}).Chooses() {
			continue
		}
		for _, list := range lists {
			var texts []string
			x := stmt.Expression{Kind: stmt.ExprCall, Function: f}
			for _, i := range list {
				texts = append(texts, arguments[i].text)
				x.Operands = append(x.Operands, stmt.Expression{Kind: stmt.ExprValue, Value: arguments[i].value})
			}
			tree, err := storedDefault(x)
			is.NotError(t, err)
			for _, c := range types {
				name := fmt.Sprintf("%v as the default of a column of type %v", f.Call(strings.Join(texts, ", ")), c.name)
				ct := s4qlpb.CreateTable_builder{Table: new("t"), Columns: []*s4qlpb.Column{
					s4qlpb.Column_builder{Name: new("k"), Type: new(s4qlpb.Type_TYPE_INT)}.Build(),
					s4qlpb.Column_builder{Name: new("v"), Type: new(c.typ), Nullable: new(true), Default: tree}.Build(),
				}, PrimaryKey: []uint32{0}}.Build()
				inFormat := format.CheckCreateTable(ct) == nil

				s, err := stmt.Check("create table t (k int primary key, v " + c.name + " default (" + f.Call(strings.Join(texts, ", ")) + ")) strict, without rowid")
				inPass := err == nil && s.(*stmt.CreateTable).Columns[1].Default.Expression.Present()
				if inPass {
					is.Equal(t, fmt.Sprintf("%#v", x), fmt.Sprintf("%#v", withoutSpans(s.(*stmt.CreateTable).Columns[1].Default.Expression)), name)
				}

				program, err := expr.Check(x, func(stmt.Name) (expr.Column, error) { return expr.Column{}, errors.New("a column") })
				inEvaluator := false
				if err == nil {
					typ, ok := program.Type()
					inEvaluator = ok && typ == c.class
				}

				is.Equal(t, inFormat, inPass, name+": the format and the pass")
				is.Equal(t, inFormat, inEvaluator, name+": the format and the evaluator")
				if inFormat {
					taken++
				}
			}
		}
	}
	// lower and strftime of text, hex of text and of a blob, and randomblob of an integer; length and
	// octet_length of both; upper and unicode; substr and substring of both with one integer and with two;
	// replace; the three trims with a set and without; instr of both; abs of both numbers and round of them
	// with an integer and without; char of one to three integers; and typeof and the four casts of each type.
	is.Equal(t, 5+4+2+8+1+6+2+2+4+3+5*4, taken)

	// A function that chooses gives the type of its arguments, where that is one.
	call := func(f stmt.Function, operands []stmt.Expression) stmt.Expression {
		return stmt.Expression{Kind: stmt.ExprCall, Function: f, Operands: operands}
	}
	taken = 0
	for f := range storedFunctions {
		if !(stmt.Expression{Kind: stmt.ExprCall, Function: f}).Chooses() {
			continue
		}
		for _, a := range arguments {
			for _, b := range arguments {
				texts := []string{a.text, b.text}
				operands := []stmt.Expression{{Kind: stmt.ExprValue, Value: a.value}, {Kind: stmt.ExprValue, Value: b.value}}
				if f == stmt.FuncIif || f == stmt.FuncIf {
					texts = append([]string{"1 = 1"}, texts...)
					one := stmt.Expression{Kind: stmt.ExprValue, Value: stmt.Integer(1)}
					operands = append([]stmt.Expression{{Kind: stmt.ExprCompare, Operator: stmt.OpEqual, Operands: []stmt.Expression{one, one}}}, operands...)
				}
				x := call(f, operands)
				tree, err := storedDefault(x)
				is.NotError(t, err)
				for _, c := range types {
					name := fmt.Sprintf("%v(%v) as the default of a column of type %v", f, strings.Join(texts, ", "), c.name)
					ct := s4qlpb.CreateTable_builder{Table: new("t"), Columns: []*s4qlpb.Column{
						s4qlpb.Column_builder{Name: new("k"), Type: new(s4qlpb.Type_TYPE_INT)}.Build(),
						s4qlpb.Column_builder{Name: new("v"), Type: new(c.typ), Nullable: new(true), Default: tree}.Build(),
					}, PrimaryKey: []uint32{0}}.Build()
					inFormat := format.CheckCreateTable(ct) == nil
					_, err := stmt.Check("create table t (k int primary key, v " + c.name + " default (" + f.Call(strings.Join(texts, ", ")) + ")) strict, without rowid")
					is.Equal(t, inFormat, err == nil, fmt.Sprint(name, ": the format and the pass: ", err))
					program, err := expr.Check(x, func(stmt.Name) (expr.Column, error) { return expr.Column{}, errors.New("a column") })
					inEvaluator := false
					if err == nil {
						typ, ok := program.Type()
						inEvaluator = ok && typ == c.class
					}
					is.Equal(t, inFormat, inEvaluator, name+": the format and the evaluator")
					if inFormat {
						taken++
					}
				}
			}
		}
	}
	// Each of the seven functions with two arguments of each of the four types.
	is.Equal(t, 7*4, taken)
}

// withoutSpans is the expression e with the spans of its nodes cleared.
func withoutSpans(e stmt.Expression) stmt.Expression {
	e.Span = stmt.Span{}
	operands := make([]stmt.Expression, len(e.Operands))
	for i, o := range e.Operands {
		operands[i] = withoutSpans(o)
	}
	if e.Operands != nil {
		e.Operands = operands
	}
	return e
}

// TestDefault_bound holds the bounds of the statement pass on the nodes and on the depth of a default
// to those of the commit format, so that every default that the pass takes is one that a commit
// object holds. The pass refuses the nodes itself, and the depth by SQLite's limit on an expression.
func TestDefault_bound(t *testing.T) {
	is.Equal(t, format.MaxExpressionNodes, stmt.MaxDefaultNodes)
	is.Equal(t, format.MaxExpressionDepth, stmt.MaxDefaultDepth)
}
