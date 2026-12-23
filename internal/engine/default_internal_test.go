package engine

import (
	"errors"
	"fmt"
	"math"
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
			{call(stmt.FuncStrftime, value(stmt.Text("%Y-%m-%dT%H:%M:%fZ"))), `strftime(text:"%Y-%m-%dT%H:%M:%fZ")`},
			{call(stmt.FuncRandomblob, value(stmt.Integer(16))), "randomblob(integer:16)"},
			{current(stmt.FuncDate), "date()"},
			{current(stmt.FuncTime), "time()"},
			{current(stmt.FuncDatetime), "datetime()"},
			{op(stmt.ExprSubtract, current(stmt.FuncUnixepoch), value(stmt.Integer(86400))), "(unixepoch() - integer:86400)"},
			{op(stmt.ExprNegate, current(stmt.FuncJulianday)), "-(julianday())"},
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
			}
			_, err := stmt.Check("create table t (k int primary key, v " + typ + " default (" + f.String() + "(" + argument + "))) strict, without rowid")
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
			{Kind: stmt.ExprCompare, Operator: stmt.OpEqual, Operands: []stmt.Expression{value(stmt.Integer(1)), value(stmt.Integer(1))}},
			call(stmt.FuncJulianday+1, value(stmt.Text("a"))),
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

	operators, functions := map[int32]bool{}, map[int32]bool{}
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
// the evaluator, which computes it. For each function of [storedFunctions], with a literal of each
// type as its argument, as the default of a column of each type, the format takes the tree exactly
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
	taken := 0
	for f, function := range storedFunctions {
		for _, a := range arguments {
			x := stmt.Expression{Kind: stmt.ExprCall, Function: f, Operands: []stmt.Expression{{Kind: stmt.ExprValue, Value: a.value}}}
			literal, err := eval(term(stmt.Term{Value: a.value}), nil)
			is.NotError(t, err)
			tree := s4qlpb.Expression_builder{Call: s4qlpb.Call_builder{Function: new(function), Arguments: []*s4qlpb.Expression{
				s4qlpb.Expression_builder{Literal: literal}.Build()}}.Build()}.Build()
			for _, c := range types {
				name := fmt.Sprintf("%v(%v) as the default of a column of type %v", f, a.text, c.name)
				ct := s4qlpb.CreateTable_builder{Table: new("t"), Columns: []*s4qlpb.Column{
					s4qlpb.Column_builder{Name: new("k"), Type: new(s4qlpb.Type_TYPE_INT)}.Build(),
					s4qlpb.Column_builder{Name: new("v"), Type: new(c.typ), Nullable: new(true), Default: tree}.Build(),
				}, PrimaryKey: []uint32{0}}.Build()
				inFormat := format.CheckCreateTable(ct) == nil

				s, err := stmt.Check("create table t (k int primary key, v " + c.name + " default (" + f.String() + "(" + a.text + "))) strict, without rowid")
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
	// lower and strftime of text, hex of text and of a blob, and randomblob of an integer.
	is.Equal(t, 5, taken)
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
