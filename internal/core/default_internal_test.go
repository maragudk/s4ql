package core

import (
	"encoding/hex"
	"fmt"
	"math"
	"math/rand/v2"
	"strings"
	"testing"
	"unicode/utf8"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"maragu.dev/is"

	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/s4qlpb"
)

func TestDefaultSQL(t *testing.T) {
	integer := func(i int64) *s4qlpb.Value { return s4qlpb.Value_builder{Integer: new(i)}.Build() }
	realValue := func(r float64) *s4qlpb.Value { return s4qlpb.Value_builder{Real: new(r)}.Build() }
	text := func(s string) *s4qlpb.Value { return s4qlpb.Value_builder{Text: new(s)}.Build() }
	blob := func(b []byte) *s4qlpb.Value { return s4qlpb.Value_builder{Blob: b}.Build() }
	null := s4qlpb.Value_builder{Null: &s4qlpb.Null{}}.Build()
	literal := func(v *s4qlpb.Value) *s4qlpb.Expression { return s4qlpb.Expression_builder{Literal: v}.Build() }
	operation := func(operator s4qlpb.Operator, operands ...*s4qlpb.Expression) *s4qlpb.Expression {
		return s4qlpb.Expression_builder{Operation: s4qlpb.Operation_builder{Operator: &operator, Operands: operands}.Build()}.Build()
	}
	call := func(function s4qlpb.Function, arguments ...*s4qlpb.Expression) *s4qlpb.Expression {
		return s4qlpb.Expression_builder{Call: s4qlpb.Call_builder{Function: &function, Arguments: arguments}.Build()}.Build()
	}
	// written is the text of the default e, which is always written.
	written := func(e *s4qlpb.Expression) string {
		sql, err := defaultSQL(e)
		is.NotError(t, err)
		return sql
	}
	// stored is the text of a default that is a tree, from the hexadecimal of its bytes.
	stored := func(hexadecimal string) string { return "abs(-9223372036854775808) || x'" + hexadecimal + "'" }

	t.Run("should write a default that is a tree as a call that SQLite cannot compute and a blob of its bytes of the commit format, and read it back for a column of its type only", func(t *testing.T) {
		id := operation(s4qlpb.Operator_OPERATOR_CONCATENATE, literal(text("m_")), call(s4qlpb.Function_FUNCTION_LOWER, call(s4qlpb.Function_FUNCTION_HEX, literal(blob([]byte{0x00, 0xff})))))
		for _, test := range []struct {
			e   *s4qlpb.Expression
			typ s4qlpb.Type
			sql string
		}{
			// 1 + 2: an operation (field 2) of the operator 2 with two operands, each a literal (field 1)
			// that is an integer (field 1, in zigzag).
			{operation(s4qlpb.Operator_OPERATOR_ADD, literal(integer(1)), literal(integer(2))), s4qlpb.Type_TYPE_INT, stored("120e080212040a02080212040a020804")},
			{operation(s4qlpb.Operator_OPERATOR_ADD, literal(integer(2)), literal(integer(1))), s4qlpb.Type_TYPE_INTEGER, stored("120e080212040a02080412040a020802")},
			{operation(s4qlpb.Operator_OPERATOR_NEGATE, literal(realValue(math.Copysign(0, -1)))), s4qlpb.Type_TYPE_REAL, ""},
			{id, s4qlpb.Type_TYPE_TEXT, ""},
			{call(s4qlpb.Function_FUNCTION_HEX, literal(text("it's"))), s4qlpb.Type_TYPE_TEXT, ""},
		} {
			sql := written(test.e)
			if test.sql != "" {
				is.Equal(t, test.sql, sql)
			}
			is.True(t, strings.HasPrefix(sql, "abs(-9223372036854775808) || x'") && strings.HasSuffix(sql, "'"), sql)
			is.Equal(t, sql, strings.ToLower(sql))
			declared, err := declaredDefault(test.e)
			is.NotError(t, err)
			is.Equal(t, "("+sql+")", declared)

			got, ok := parseDefault(sql, test.typ)
			is.True(t, ok, sql)
			is.True(t, proto.Equal(test.e, got), sql)
			for _, other := range []s4qlpb.Type{s4qlpb.Type_TYPE_INT, s4qlpb.Type_TYPE_INTEGER, s4qlpb.Type_TYPE_REAL, s4qlpb.Type_TYPE_TEXT, s4qlpb.Type_TYPE_BLOB, s4qlpb.Type_TYPE_UNSPECIFIED} {
				integers := func(typ s4qlpb.Type) bool { return typ == s4qlpb.Type_TYPE_INT || typ == s4qlpb.Type_TYPE_INTEGER }
				_, ok := parseDefault(sql, other)
				is.Equal(t, other == test.typ || integers(other) && integers(test.typ), ok, sql, typeNames[other])
			}
		}

		// The operands keep their order.
		got, ok := parseDefault(stored("120e080312040a02080e12040a020808"), s4qlpb.Type_TYPE_INT)
		is.True(t, ok)
		is.Equal(t, s4qlpb.Operator_OPERATOR_SUBTRACT, got.GetOperation().GetOperator())
		is.Equal(t, int64(7), got.GetOperation().GetOperands()[0].GetLiteral().GetInteger())
		is.Equal(t, int64(4), got.GetOperation().GetOperands()[1].GetLiteral().GetInteger())
	})

	t.Run("should not read a default of the form of a tree that it does not write", func(t *testing.T) {
		sum := "120e080212040a02080212040a020804"
		_, ok := parseDefault(stored(sum), s4qlpb.Type_TYPE_INT)
		is.True(t, ok)
		for name, sql := range map[string]string{
			"uppercase hexadecimal":               stored(strings.ToUpper(sum)),
			"an uppercase X":                      "abs(-9223372036854775808) || X'" + sum + "'",
			"an uppercase name":                   "ABS(-9223372036854775808) || x'" + sum + "'",
			"another integer":                     "abs(-9223372036854775807) || x'" + sum + "'",
			"a space less":                        "abs(-9223372036854775808) ||x'" + sum + "'",
			"a space more":                        "abs( -9223372036854775808) || x'" + sum + "'",
			"parentheses around it":               "(" + stored(sum) + ")",
			"the blob alone":                      "x'" + sum + "'",
			"the blob first":                      "x'" + sum + "' || abs(-9223372036854775808)",
			"no bytes":                            stored(""),
			"no closing quote":                    "abs(-9223372036854775808) || x'",
			"half a byte":                         stored(sum[:len(sum)-1]),
			"what is not hexadecimal":             stored("zz"),
			"bytes that are not Protocol Buffers": stored("0a05"),
			"a second blob after it":              stored(sum) + " || x'" + sum + "'",
			"text in place of a blob":             "abs(-9223372036854775808) || '" + sum + "'",
			"a function of the cache's own":       "s4ql_default(x'" + sum + "')",
		} {
			_, ok := parseDefault(sql, s4qlpb.Type_TYPE_INT)
			is.True(t, !ok, name, sql)
		}

		// Bytes that are an expression for any reader of Protocol Buffers, and no default that this
		// package writes for a column of type INT.
		one, two := literal(integer(1)), literal(integer(2))
		unknownField := operation(s4qlpb.Operator_OPERATOR_ADD, one, two)
		unknownField.ProtoReflect().SetUnknown([]byte{0x20, 0x01})
		for name, e := range map[string]*s4qlpb.Expression{
			"a literal alone, which is declared as the literal": one,
			"NULL alone": literal(null),
			"an operator that this version does not know":          operation(s4qlpb.Operator(99), one, two),
			"a function that this version does not know":           call(s4qlpb.Function(99), one),
			"a field that this version does not know":              unknownField,
			"an operand of a type that the operator does not take": operation(s4qlpb.Operator_OPERATOR_ADD, one, literal(text("1"))),
			"a tree of another type than the column":               call(s4qlpb.Function_FUNCTION_HEX, literal(text("1"))),
		} {
			b, err := proto.MarshalOptions{Deterministic: true}.Marshal(e)
			is.NotError(t, err)
			_, ok := parseDefault(stored(hex.EncodeToString(b)), s4qlpb.Type_TYPE_INT)
			is.True(t, !ok, name)
		}

		// The same tree with its two fields in the other order, the operands before the operator, is
		// the same expression in other bytes, and not what this package writes.
		other, err := hex.DecodeString("120e12040a02080212040a0208040802")
		is.NotError(t, err)
		e := &s4qlpb.Expression{}
		is.NotError(t, proto.Unmarshal(other, e))
		is.True(t, proto.Equal(operation(s4qlpb.Operator_OPERATOR_ADD, one, two), e), "the other encoding is another tree")
		_, ok = parseDefault(stored(hex.EncodeToString(other)), s4qlpb.Type_TYPE_INT)
		is.True(t, !ok, "another encoding of the same tree")
	})

	t.Run("should not read a default that is deeper than a commit object holds", func(t *testing.T) {
		one := literal(integer(1))
		// The bytes of a tree of n negations, written from the inside out without a call for each
		// level.
		negations := func(n int) []byte {
			b, err := proto.MarshalOptions{Deterministic: true}.Marshal(one)
			is.NotError(t, err)
			for range n {
				negation := protowire.AppendVarint([]byte{0x08, byte(s4qlpb.Operator_OPERATOR_NEGATE), 0x12}, uint64(len(b)))
				negation = append(negation, b...)
				b = append(protowire.AppendVarint([]byte{0x12}, uint64(len(negation))), negation...)
			}
			return b
		}
		_, ok := parseDefault(stored(hex.EncodeToString(negations(format.MaxExpressionDepth-1))), s4qlpb.Type_TYPE_INT)
		is.True(t, ok, "a tree as deep as the limit")
		// A node deeper than the limit, and a tree that is nested deeper than Protocol Buffers decodes,
		// which is refused before anything goes down it.
		for _, n := range []int{format.MaxExpressionDepth, 2 * format.MaxExpressionDepth} {
			_, ok = parseDefault(stored(hex.EncodeToString(negations(n))), s4qlpb.Type_TYPE_INT)
			is.True(t, !ok, fmt.Sprint("a tree of ", n, " negations"))
		}
		// Two negations written so are the bytes that this package writes for them.
		twice, err := proto.MarshalOptions{Deterministic: true}.Marshal(operation(s4qlpb.Operator_OPERATOR_NEGATE, operation(s4qlpb.Operator_OPERATOR_NEGATE, one)))
		is.NotError(t, err)
		is.Equal(t, hex.EncodeToString(twice), hex.EncodeToString(negations(2)))
	})

	t.Run("should write each value in its one form, and read that form back as the value for a column of its type, and as NULL for null", func(t *testing.T) {
		for _, test := range []struct {
			v   *s4qlpb.Value
			typ s4qlpb.Type
			sql string
		}{
			{integer(0), s4qlpb.Type_TYPE_INT, "0"},
			{integer(-1), s4qlpb.Type_TYPE_INTEGER, "-1"},
			{integer(math.MinInt64), s4qlpb.Type_TYPE_INT, "-9223372036854775808"},
			{integer(math.MaxInt64), s4qlpb.Type_TYPE_INT, "9223372036854775807"},
			{realValue(0), s4qlpb.Type_TYPE_REAL, "0e+00"},
			{realValue(1), s4qlpb.Type_TYPE_REAL, "1e+00"},
			{realValue(-1.5), s4qlpb.Type_TYPE_REAL, "-1.5e+00"},
			{realValue(0.1), s4qlpb.Type_TYPE_REAL, "1e-01"},
			{realValue(math.SmallestNonzeroFloat64), s4qlpb.Type_TYPE_REAL, "5e-324"},
			{realValue(-math.MaxFloat64), s4qlpb.Type_TYPE_REAL, "-1.7976931348623157e+308"},
			{text(""), s4qlpb.Type_TYPE_TEXT, "''"},
			{text("it's"), s4qlpb.Type_TYPE_TEXT, "'it''s'"},
			{text("''"), s4qlpb.Type_TYPE_TEXT, "''''''"},
			{text("null"), s4qlpb.Type_TYPE_TEXT, "'null'"},
			{text("a\nb\"c"), s4qlpb.Type_TYPE_TEXT, "'a\nb\"c'"},
			{blob([]byte{}), s4qlpb.Type_TYPE_BLOB, "x''"},
			{blob([]byte{0, 0xab, 0xff}), s4qlpb.Type_TYPE_BLOB, "x'00abff'"},
			{null, s4qlpb.Type_TYPE_INT, "null"},
			{null, s4qlpb.Type_TYPE_REAL, "null"},
			{null, s4qlpb.Type_TYPE_TEXT, "null"},
			{null, s4qlpb.Type_TYPE_BLOB, "null"},
		} {
			is.Equal(t, test.sql, written(literal(test.v)))
			got, ok := parseDefault(test.sql, test.typ)
			is.True(t, ok, test.sql)
			is.True(t, proto.Equal(literal(test.v), got), test.sql)
		}
	})

	t.Run("should read back every value that it writes, bit for bit, and only for a column of the value's type", func(t *testing.T) {
		r := rand.New(rand.NewPCG(1, 20261120))
		kinds := map[s4qlpb.Type]func() *s4qlpb.Value{
			s4qlpb.Type_TYPE_INT:     func() *s4qlpb.Value { return integer(int64(r.Uint64())) },
			s4qlpb.Type_TYPE_INTEGER: func() *s4qlpb.Value { return integer(int64(r.Uint64() >> r.IntN(64))) },
			s4qlpb.Type_TYPE_REAL: func() *s4qlpb.Value {
				for {
					f := math.Float64frombits(r.Uint64())
					if r.IntN(4) == 0 {
						f = math.Ldexp(r.Float64(), -1074+r.IntN(2100))
					}
					if !math.IsNaN(f) && !math.IsInf(f, 0) && !(f == 0 && math.Signbit(f)) {
						return realValue(f)
					}
				}
			},
			s4qlpb.Type_TYPE_TEXT: func() *s4qlpb.Value {
				var b strings.Builder
				for range r.IntN(20) {
					c := rune(1 + r.IntN(utf8.MaxRune))
					if r.IntN(3) == 0 {
						c = rune("'\"x\n\\"[r.IntN(5)])
					}
					if utf8.ValidRune(c) {
						b.WriteRune(c)
					}
				}
				return text(b.String())
			},
			s4qlpb.Type_TYPE_BLOB: func() *s4qlpb.Value {
				b := make([]byte, r.IntN(20))
				for i := range b {
					b[i] = byte(r.IntN(256))
				}
				return blob(b)
			},
		}
		for range 20_000 {
			for typ, value := range kinds {
				v := value()
				sql := written(literal(v))
				got, ok := parseDefault(sql, typ)
				is.True(t, ok, sql)
				is.True(t, proto.Equal(literal(v), got), sql)
				is.True(t, v.WhichKind() != s4qlpb.Value_Real_case || math.Float64bits(v.GetReal()) == math.Float64bits(got.GetLiteral().GetReal()), sql)
				for other := range kinds {
					// INT and INTEGER hold the same values.
					same := other == typ || v.HasInteger() && (other == s4qlpb.Type_TYPE_INT || other == s4qlpb.Type_TYPE_INTEGER)
					if _, ok := parseDefault(sql, other); ok && !same {
						t.Fatalf("%v is read as a default of type %v, and was written for %v", sql, other, typ)
					}
				}
			}
		}
	})

	t.Run("should not read a text that it does not write for a column of the type", func(t *testing.T) {
		for typ, refused := range map[s4qlpb.Type][]string{
			s4qlpb.Type_TYPE_INT:     {"", "+1", "01", "00012", "- 1", "-0", "1.0", "1e0", "0x10", "1_000", "9223372036854775808", "-9223372036854775809", "'1'", "x'01'", "NULL", "Null", " null", "null ", "(1)", " 1", "1 ", "true", "current_time", `"1"`},
			s4qlpb.Type_TYPE_INTEGER: {"+0", "1.", "1e+00", "١"},
			s4qlpb.Type_TYPE_REAL: {"1", "1.0", "1.5", "0.5", "5e-1", "1E+00", "1e+0", "1e00", "+1e+00", "-0e+00", "0e-00", "NaN", "nan", "Inf", "+Inf", "-Inf", "1e+999", "1e-400", "0x1p-2",
				"1_0e+00", "'1e+00'", "1e+00 ", "10e+00", "1.50e+00", "1.7976931348623159e+308"},
			s4qlpb.Type_TYPE_TEXT: {"", "'", "a", "'a", "a'", "'a'b'", "'''", `"a"`, "X'61'", "x'61'", "1", "null'", "'it's'", "N'a'", "'\x00'", "'\xff'", "'a'' "},
			s4qlpb.Type_TYPE_BLOB: {"", "x'", "x'0'", "X'00'", "x'AB'", "x'0g'", "x'00", "x 'aa'", "''", "'ab'", "0", "x''x''"},
		} {
			for _, sql := range refused {
				_, ok := parseDefault(sql, typ)
				is.True(t, !ok, typeNames[typ], sql)
			}
		}
		_, ok := parseDefault("null", s4qlpb.Type_TYPE_UNSPECIFIED)
		is.True(t, ok, "null")
		for _, sql := range []string{"1", "1e+00", "'a'", "x'01'"} {
			_, ok = parseDefault(sql, s4qlpb.Type_TYPE_UNSPECIFIED)
			is.True(t, !ok, "a default of an unknown type", sql)
		}
	})
}

func TestWithoutNegativeZero(t *testing.T) {
	t.Run("should give the table it is handed when no default is -0.0, and a copy with 0.0 where one is", func(t *testing.T) {
		literal := func(v *s4qlpb.Value) *s4qlpb.Expression { return s4qlpb.Expression_builder{Literal: v}.Build() }
		column := func(typ s4qlpb.Type, e *s4qlpb.Expression) *s4qlpb.Column {
			return s4qlpb.Column_builder{Name: new("c"), Type: new(typ), Default: e}.Build()
		}
		zero := s4qlpb.Value_builder{Real: new(0.0)}.Build()
		// The operand -0.0 of an operation is no default that is -0.0, and stays.
		negated := s4qlpb.Expression_builder{Operation: s4qlpb.Operation_builder{Operator: new(s4qlpb.Operator_OPERATOR_NEGATE), Operands: []*s4qlpb.Expression{
			literal(s4qlpb.Value_builder{Real: new(math.Copysign(0, -1))}.Build()),
		}}.Build()}.Build()
		ct := s4qlpb.CreateTable_builder{Table: new("t"), Columns: []*s4qlpb.Column{
			column(s4qlpb.Type_TYPE_REAL, literal(zero)), column(s4qlpb.Type_TYPE_REAL, nil), column(s4qlpb.Type_TYPE_INT, literal(s4qlpb.Value_builder{Integer: new(int64(0))}.Build())),
			column(s4qlpb.Type_TYPE_REAL, negated),
		}, PrimaryKey: []uint32{0}}.Build()
		is.True(t, !ct.GetColumns()[1].HasDefault(), "the column without a default has one")
		is.True(t, withoutNegativeZero(ct) == ct, "a table without -0.0 is copied")

		ct.GetColumns()[1].SetDefault(literal(s4qlpb.Value_builder{Real: new(math.Copysign(0, -1))}.Build()))
		got := withoutNegativeZero(ct)
		is.True(t, got != ct, "the table with -0.0 is changed in place")
		is.True(t, math.Signbit(ct.GetColumns()[1].GetDefault().GetLiteral().GetReal()), "the table that was handed in changed")
		is.True(t, !math.Signbit(got.GetColumns()[1].GetDefault().GetLiteral().GetReal()), "the copy holds -0.0")
		ct.GetColumns()[1].SetDefault(literal(zero))
		is.True(t, proto.Equal(ct, got), "the copy differs in another way")
	})
}
