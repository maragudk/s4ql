package expr_test

import (
	"errors"
	"math"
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
		{"should count the bytes of a text", expr.FaultLengthBytes, "length('é')", one, two},
		{"should count the bytes of a blob as without the fault", expr.FaultLengthBytes, "length(x'c3')", one, one},
		{"should give what comes after a position", expr.FaultSubstrZero, "substr('ab', 1)", expr.TextValue("ab"), expr.TextValue("b")},
		{"should count a negative position from the start", expr.FaultSubstrStart, "substr('abc', -1)", expr.TextValue("c"), expr.TextValue("abc")},
		{"should change a letter beyond ASCII", expr.FaultUpperUnicode, "upper('aé')", expr.TextValue("Aé"), expr.TextValue("AÉ")},
		{"should change a letter beyond ASCII to lower case", expr.FaultLowerUnicode, "lower('AÉ')", expr.TextValue("aÉ"), expr.TextValue("aé")},
		{"should write the digits in lower case", expr.FaultHexLower, "hex(x'ab')", expr.TextValue("AB"), expr.TextValue("ab")},
		{"should give NULL for the digits of NULL", expr.FaultHexNull, "hex(cast(b as text))", expr.TextValue(""), none},
		{"should give the digits of an empty text as without the fault", expr.FaultHexNull, "hex('')", expr.TextValue(""), expr.TextValue("")},
		{"should put the right operand first", expr.FaultConcatTurned, "'a' || 'b'", expr.TextValue("ab"), expr.TextValue("ba")},
		{"should give the operand beside a NULL", expr.FaultConcatNull, "'a' || lower(cast(b as text))", none, expr.TextValue("a")},
		{"should trim spaces in place of the set", expr.FaultTrimSpaces, "trim(' x', 'x')", expr.TextValue(" "), expr.TextValue("x")},
		{"should put the replacement before every character", expr.FaultReplaceEmpty, "replace('a', '', 'b')", expr.TextValue("a"), expr.TextValue("bab")},
		{"should round a text", expr.FaultCastRounds, "cast('1.5' as integer)", one, two},
		{"should read a number in hexadecimal", expr.FaultCastHex, "cast('0x2' as integer)", expr.IntegerValue(0), two},
		{"should count the bytes before a text", expr.FaultInstrBytes, "instr('éa', 'a')", two, expr.IntegerValue(3)},
		{"should give a value for NULL", expr.FaultNullArgument, "substr('a', b)", none, expr.TextValue("a")},
		{"should pass over a NULL", expr.FaultExtremeNull, "max(b, a, 2)", none, two},
		{"should give the last of min that is not NULL", expr.FaultExtremeNull, "min(a, 2, b)", none, one},
		{"should round a half to the even integer", expr.FaultRoundEven, "round(2.5)", expr.RealValue(3), expr.RealValue(2)},
		{"should count from the place after the last element", expr.FaultJSONLast, "'[1,2]' -> '$[#-1]'", expr.TextValue("2"), expr.TextValue("1")},
		{"should split a name in quotes at its dot", expr.FaultJSONSplitName, `'{"a.b":1,"a":{"b":2}}' -> '$."a.b"'`, expr.TextValue("1"), expr.TextValue("2")},
		{"should give a JSON null where the path leads to nothing", expr.FaultJSONMissing, "'{}' -> '$.a'", none, expr.TextValue("null")},
		{"should write a space after a comma", expr.FaultJSONSpace, "'[1, 2]' -> '$'", expr.TextValue("[1,2]"), expr.TextValue("[1, 2]")},
		{"should write a number in its shortest spelling", expr.FaultJSONCanonical, "'1.50' -> '$'", expr.TextValue("1.50"), expr.TextValue("1.5")},
		{"should leave an escape in a string", expr.FaultJSONEscaped, `cast('"\u0061"' ->> '$' as text)`, expr.TextValue("a"), expr.TextValue(`\u0061`)},
		{"should give a text for a JSON null", expr.FaultJSONNull, "cast('null' ->> '$' as text)", none, expr.TextValue("null")},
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

	// These faults give SQLite's value, or NULL, where the value right is an error.
	for _, test := range []struct {
		name  string
		fault expr.Fault
		src   string
		right error
		wrong expr.Value
	}{
		{"should take a comma after the last element", expr.FaultJSONComma, "'[1, ]' -> '$[0]'", expr.ErrJSON5, expr.TextValue("1")},
		{"should give the first value of a name that comes twice", expr.FaultJSONFirstName, `'{"a":1,"b":[{"a":2,"a":3}],"a":4}' -> '$'`, expr.ErrJSONDuplicate, expr.TextValue(`{"a":1,"b":[{"a":2}]}`)},
		{"should give NULL for a text that is no JSON", expr.FaultJSONMalformed, "'{' -> '$'", expr.ErrJSONMalformed, none},
		{"should give 1 for true as a text", expr.FaultJSONTrue, "cast('true' ->> '$' as text)", expr.ErrJSONType, expr.TextValue("1")},
		{"should give 0 for false as a real", expr.FaultJSONTrue, "cast('false' ->> '$' as real)", expr.ErrJSONType, expr.RealValue(0)},
		{"should give the largest integer for a larger number", expr.FaultJSONWide, "cast('9223372036854775808' ->> '$' as integer)", expr.ErrJSONType, expr.IntegerValue(math.MaxInt64)},
		{"should cut a fraction off", expr.FaultJSONWide, "cast('-2.5' ->> '$' as integer)", expr.ErrJSONType, expr.IntegerValue(-2)},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := eval(t, test.src, 0)
			is.Error(t, test.right, err)
			v, err := eval(t, test.src, test.fault)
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
