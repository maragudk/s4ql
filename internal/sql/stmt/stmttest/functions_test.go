package stmttest_test

import (
	"fmt"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

func TestExpressionFailure_functions(t *testing.T) {
	a := func(n int) string { return strings.Repeat("a", n) }
	for _, c := range []struct {
		src   string
		args  []any
		limit int
		// kind of the failure at the text at, or nil where the expression does not fail.
		kind error
		at   string
	}{
		{src: "cast(x'c3a6' as text)"},
		{src: "cast(x'efbfbe' as text)"},
		{src: "cast(x'efbfbfefbfbd' as text)"},
		{src: "cast(x'efbfbeff' as text)", kind: expr.ErrInvalidText, at: "cast"},
		{src: "cast(x'c3' as text)", kind: expr.ErrInvalidText, at: "cast"},
		{src: "cast(x'6100' as text)", kind: expr.ErrInvalidText, at: "cast"},
		{src: "cast(x'c080' as text)", kind: expr.ErrInvalidText, at: "cast"},
		{src: "cast(x'eda080' as text)", kind: expr.ErrInvalidText, at: "cast"},
		{src: "cast(x'f4908080' as text)", kind: expr.ErrInvalidText, at: "cast"},
		{src: "length(cast(? as text))", args: []any{[]byte{0xff}}, kind: expr.ErrInvalidText, at: "cast"},
		{src: "cast('1e308' as real)"},
		{src: "cast('-1e999' as real)", kind: expr.ErrNotFinite, at: "cast"},
		{src: "char(1114112, -1, 55295)"},
		{src: "char(65, 55296)", kind: expr.ErrInvalidText, at: "char"},
		{src: "char(?)", args: []any{nil}, kind: expr.ErrInvalidText, at: "char"},
		{src: "abs(-9223372036854775807)"},
		{src: "abs(-9223372036854775807 - 1)", kind: expr.ErrAbsolute, at: "abs"},
		{src: "abs(cast('-9e18' as real))"},
		{src: strings.Repeat("abs(", 90) + "-5" + strings.Repeat(")", 90)},
		{src: strings.Repeat("abs(", 90) + "-9223372036854775807 - 1" + strings.Repeat(")", 90), kind: expr.ErrAbsolute, at: "abs(-9"},
		// A failure of an argument comes first.
		{src: "upper(cast(x'ff' as text)) || cast(x'ff' as text)", kind: expr.ErrInvalidText, at: "cast(x'ff' as text)) ||"},
		{src: "upper(?)", args: []any{a(49)}, limit: 50},
		{src: "upper(?)", args: []any{a(50)}, limit: 50, kind: expr.ErrTooLong, at: "upper"},
		{src: "substr(?, 1)", args: []any{a(50)}, limit: 50},
		{src: "replace(?, 'a', 'b')", args: []any{a(49)}, limit: 50},
		{src: "replace(?, 'a', 'b')", args: []any{a(50)}, limit: 50, kind: expr.ErrTooLong, at: "replace"},
		{src: "replace(?, '', 'b')", args: []any{a(50)}, limit: 50},
		{src: "replace('aa', ?, ?)", args: []any{nil, a(40)}, limit: 50},
		{src: "replace('aa', 'a', ?)", args: []any{a(25)}, limit: 50},
		{src: "replace('aa', 'a', ?)", args: []any{a(26)}, limit: 50, kind: expr.ErrTooLong, at: "replace"},
		{src: "trim('a', ?)", args: []any{a(4)}, limit: 50},
		{src: "trim('a', ?)", args: []any{a(5)}, limit: 50, kind: expr.ErrTooLong, at: "trim"},
		{src: "char(" + strings.Repeat("128578, ", 11) + "128578, 97, 97)", limit: 50},
		{src: "char(" + strings.Repeat("128578, ", 11) + "128578, 97, 97, 97)", limit: 50, kind: expr.ErrTooLong, at: "char"},
		{src: "'{\"a\":1}' -> '$.a'"},
		{src: "'{a:1}' -> '$.a'", kind: expr.ErrJSON5, at: "'"},
		{src: "'{\"a\":1' -> '$.a'", kind: expr.ErrJSONMalformed, at: "'"},
		{src: "'{\"a\":1,\"a\":1}' -> '$.b'", kind: expr.ErrJSONDuplicate, at: "'"},
		{src: "'[{\"a\\u0000\":1}]' ->> '$.b' is null", kind: expr.ErrJSONName, at: "'"},
		{src: "cast('[\"\\ud83d\"]' ->> '$.b' as text)", kind: expr.ErrJSONSurrogate, at: "'"},
		{src: "cast(? ->> '$.b' as text)", args: []any{nil}},
		{src: "cast(? ->> '$.b' as text)", args: []any{`{"b":null}`}},
		{src: "cast(? ->> '$.b' as integer)", args: []any{`{"b":1.0}`}, kind: expr.ErrJSONType, at: "cast"},
		{src: "cast(? ->> '$.b' as integer)", args: []any{`{"b":9223372036854775808}`}, kind: expr.ErrJSONType, at: "cast"},
		{src: "cast(? ->> '$.b' as integer)", args: []any{`{"b":true}`}},
		{src: "cast(? ->> '$.b' as real)", args: []any{`{"b":true}`}, kind: expr.ErrJSONType, at: "cast"},
		{src: "cast(? ->> '$.b' as real)", args: []any{`{"b":-1e999}`}, kind: expr.ErrNotFinite, at: "cast"},
		{src: "cast(? ->> '$.b' as text)", args: []any{`{"b":[]}`}, kind: expr.ErrJSONType, at: "cast"},
		{src: "cast(? ->> '$.b' as text)", args: []any{`{"b":"\u0000"}`}, kind: expr.ErrInvalidText, at: "cast"},
		{src: "coalesce(cast(? ->> '$.b' as text), '{' -> '$')", args: []any{`{"b":""}`}},
		{src: "upper(cast('{\"b\":1}' ->> '$.b' as text)) || ('{' -> '$')", kind: expr.ErrJSONType, at: "cast"},
	} {
		s, err := stmt.Check("select " + c.src)
		is.NotError(t, err, fmt.Sprint(c.src, c.args))
		got, err := stmttest.ExpressionFailure(s.(*stmt.Select).Results[0].Value.Expression, c.args, c.limit, walkQuery(t))
		is.NotError(t, err, fmt.Sprint(c.src, c.args))
		if c.kind == nil {
			is.True(t, got == nil, fmt.Sprint(c.src, ": ", got))
			continue
		}
		is.NotNil(t, got, c.src)
		is.Equal(t, c.kind, got.Kind, c.src)
		is.Equal(t, strings.Index("select "+c.src, c.at), got.Offset, c.src)
	}
}

func TestArithmeticRefusals_functions(t *testing.T) {
	const refused = "s4ql: not supported: "
	for _, c := range []struct {
		src  string
		args []any
		want string
	}{
		{src: "select length(s), length(b), abs(i), abs(r), typeof(r), cast(b as text) from t"},
		{src: "select length(i) from t", want: "column of type INTEGER in a call of length; write CAST(... AS TEXT) (at offset 14)"},
		{src: "select substr(s, r) from t", want: "column of type REAL in a call of substr; write CAST(... AS INTEGER) (at offset 17)"},
		{src: "select substr(s, max(i / 2.0, 2.5 + 0)) from t", want: "real in a call of substr; write CAST(... AS INTEGER) (at offset 17)"},
		{src: "select length(max(i, i)) from t", want: "column of type INTEGER in a call of length; write CAST(... AS TEXT) around the outermost min, max, or nullif in the argument (at offset 18)"},
		{src: "select upper(b) from t", want: "column of type BLOB in a call of upper; write CAST(... AS TEXT) (at offset 13)"},
		{src: "select abs(s) from t", want: "column of type TEXT in a call of abs; write CAST(... AS REAL) (at offset 11)"},
		{src: "select upper(substr(b, 1)) from t", want: "blob in a call of upper; write CAST(... AS TEXT) (at offset 13)"},
		{src: "select instr(s, b) from t", want: "text and a blob in a call of instr; write CAST(... AS TEXT) for the blob (at offset 7)"},
		{src: "select length(?) from t", args: []any{int64(1)}, want: "argument 1 in a call of length, which is an integer; write CAST(... AS TEXT) (at offset 14)"},
		{src: "select length(?) from t", args: []any{nil}},
		{src: "select k from t where length(s) = s", want: "an expression of type integer compared with the column t.s of type TEXT"},
		{src: "select k from t where substr(b, 1) = b"},
		{src: "update t set r = length(s)", want: "an expression of type integer for the column t.r of type REAL"},
		{src: "update t set r = round(k), i = cast(r as int)"},
	} {
		s, err := stmt.Check(c.src)
		is.NotError(t, err, fmt.Sprint(c.src, c.args))
		got := stmttest.ArithmeticRefusals("t", arithmeticColumns, s, c.args, false, arithmeticColumnsOf, nil)
		got = append(got, stmttest.SelectListRefusals("t", arithmeticColumns, s, c.args, arithmeticColumnsOf)...)
		if c.want == "" {
			is.Equal(t, 0, len(got), fmt.Sprint(c.src, ": ", got))
			continue
		}
		is.True(t, len(got) > 0, c.src)
		is.Equal(t, refused+c.want, got[0], c.src)
	}
}
