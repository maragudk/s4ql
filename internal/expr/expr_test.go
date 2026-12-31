package expr_test

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sqlite/fixedrandom"
)

// row of the columns of [schema]: a, b, c, and d as given, s the text '4', and x the blob x'35',
// which SQLite would read as the number 4 and 5, t the text 'Éa', and y the blob x'00FF'.
func row(a, b, c, d *s4qlpb.Value) []*s4qlpb.Value {
	return []*s4qlpb.Value{a, b, c, d, text("4"), blob([]byte("5")), text("Éa"), blob([]byte{0, 0xff})}
}

// zeros is a row of zeros.
var zeros = row(integer(0), integer(0), float(0), float(0))

// The facts of SQLite 3.55.0 that the evaluator rests on, measured through the binding, and what s4ql
// gives for each. A fact is SQLite's answer for the expression with the row and the arguments; s4ql
// gives the same value, or the error of the kind named at the operator whose text is named.
func TestBound_Eval(t *testing.T) {
	const (
		maxInt = math.MaxInt64
		minInt = math.MinInt64
	)
	negZero := math.Copysign(0, -1)
	inf := math.Inf(1)
	tests := []struct {
		name string
		src  string
		row  []*s4qlpb.Value
		args []*s4qlpb.Value
		// sqlite is SQLite's value.
		sqlite expr.Value
		// err is the kind of s4ql's error, or nil if s4ql gives SQLite's value, and at is the text of
		// the operator that fails.
		err error
		at  string
	}{
		{name: "should divide integers to an integer that is truncated toward zero", src: "7 / 2", row: zeros, sqlite: expr.IntegerValue(3)},
		{name: "should truncate a negative quotient toward zero", src: "-7 / 2", row: zeros, sqlite: expr.IntegerValue(-3)},
		{name: "should truncate a quotient by a negative integer toward zero", src: "7 / -2", row: zeros, sqlite: expr.IntegerValue(-3)},
		{name: "should give a positive quotient of two negative integers", src: "-7 / -2", row: zeros, sqlite: expr.IntegerValue(3)},
		{name: "should give an integer for the product of integers", src: "a * b", row: row(integer(-4), integer(5), float(0), float(0)), sqlite: expr.IntegerValue(-20)},
		{name: "should give the smallest integer as a product that just fits", src: "a * b", row: row(integer(-1<<31), integer(1<<32), float(0), float(0)), sqlite: expr.IntegerValue(minInt)},
		{name: "should give the largest integer as a product that is exactly it", src: "a * b", row: row(integer(7), integer(maxInt/7), float(0), float(0)), sqlite: expr.IntegerValue(maxInt)},
		{name: "should give the largest integer as a product of two negative integers", src: "a * b", row: row(integer(-7), integer(-(maxInt / 7)), float(0), float(0)), sqlite: expr.IntegerValue(maxInt)},
		{name: "should divide the smallest integer by a negative integer other than -1", src: "a / b", row: row(integer(minInt), integer(-2), float(0), float(0)), sqlite: expr.IntegerValue(1 << 62)},
		{name: "should truncate the quotient of the smallest integer by a negative integer toward zero", src: "a / -3", row: row(integer(minInt), integer(0), float(0), float(0)), sqlite: expr.IntegerValue(3074457345618258602)},
		{name: "should give the smallest integer as a sum that just fits", src: "a + b", row: row(integer(minInt+1), integer(-1), float(0), float(0)), sqlite: expr.IntegerValue(minInt)},

		{name: "should refuse a sum above the largest integer, which SQLite gives as a real", src: "a + 1", row: row(integer(maxInt), integer(0), float(0), float(0)),
			sqlite: expr.RealValue(0x1p63), err: expr.ErrOverflow, at: "a + 1"},
		{name: "should refuse a difference below the smallest integer, which SQLite gives as a real", src: "a - 1", row: row(integer(minInt), integer(0), float(0), float(0)),
			sqlite: expr.RealValue(-0x1p63), err: expr.ErrOverflow, at: "a - 1"},
		{name: "should refuse a product above the largest integer, which SQLite gives as a real", src: "a * 2", row: row(integer(1<<62), integer(0), float(0), float(0)),
			sqlite: expr.RealValue(0x1p63), err: expr.ErrOverflow, at: "a * 2"},
		{name: "should refuse the product of the smallest integer and -1", src: "a * -1", row: row(integer(minInt), integer(0), float(0), float(0)),
			sqlite: expr.RealValue(0x1p63), err: expr.ErrOverflow, at: "a * -1"},
		{name: "should refuse the quotient of the smallest integer by -1, which SQLite gives as a real", src: "a / -1", row: row(integer(minInt), integer(0), float(0), float(0)),
			sqlite: expr.RealValue(0x1p63), err: expr.ErrOverflow, at: "a / -1"},
		{name: "should refuse the negation of the smallest integer, which SQLite gives as a real", src: "-a", row: row(integer(minInt), integer(0), float(0), float(0)),
			sqlite: expr.RealValue(0x1p63), err: expr.ErrOverflow, at: "-a"},
		{name: "should refuse the smallest integer literal minus 1", src: "-9223372036854775808 - 1", row: zeros,
			sqlite: expr.RealValue(-0x1p63), err: expr.ErrOverflow, at: "-9223372036854775808 - 1"},

		{name: "should refuse an integer division by zero, which SQLite gives as NULL", src: "a / b", row: row(integer(5), integer(0), float(0), float(0)),
			sqlite: expr.Value{}, err: expr.ErrDivisionByZero, at: "a / b"},
		{name: "should refuse a real division by zero", src: "c / d", row: row(integer(0), integer(0), float(5), float(0)),
			sqlite: expr.Value{}, err: expr.ErrDivisionByZero, at: "c / d"},
		{name: "should refuse a real division by negative zero", src: "c / d", row: row(integer(0), integer(0), float(5), float(negZero)),
			sqlite: expr.Value{}, err: expr.ErrDivisionByZero, at: "c / d"},
		{name: "should refuse a division of an integer by the real zero", src: "a / d", row: row(integer(5), integer(0), float(0), float(0)),
			sqlite: expr.Value{}, err: expr.ErrDivisionByZero, at: "a / d"},
		{name: "should refuse a division of a real by the integer zero", src: "c / b", row: row(integer(0), integer(0), float(5), float(0)),
			sqlite: expr.Value{}, err: expr.ErrDivisionByZero, at: "c / b"},
		{name: "should refuse a division of zero by zero", src: "c / ?", row: zeros, args: []*s4qlpb.Value{integer(0)},
			sqlite: expr.Value{}, err: expr.ErrDivisionByZero, at: "c / ?"},

		{name: "should give NULL for a column that is NULL", src: "a + 1", row: row(null(), integer(0), float(0), float(0)), sqlite: expr.Value{}},
		{name: "should give NULL for an argument that is NULL", src: "? * 2.5", row: zeros, args: []*s4qlpb.Value{null()}, sqlite: expr.Value{}},
		{name: "should give NULL for the negation of NULL", src: "-c", row: row(integer(0), integer(0), null(), float(0)), sqlite: expr.Value{}},
		{name: "should give NULL for NULL divided by zero", src: "a / b", row: row(null(), integer(0), float(0), float(0)), sqlite: expr.Value{}},
		{name: "should give NULL for a number divided by NULL", src: "c / ?", row: row(integer(0), integer(0), float(1), float(0)), args: []*s4qlpb.Value{null()}, sqlite: expr.Value{}},
		{name: "should refuse a division by zero beside NULL, where SQLite gives NULL", src: "a + b / ?", row: row(null(), integer(1), float(0), float(0)), args: []*s4qlpb.Value{integer(0)},
			sqlite: expr.Value{}, err: expr.ErrDivisionByZero, at: "b / ?"},
		{name: "should refuse an overflow beside NULL, where SQLite gives NULL", src: "(b + 1) * a", row: row(null(), integer(maxInt), float(0), float(0)),
			sqlite: expr.Value{}, err: expr.ErrOverflow, at: "b + 1"},

		{name: "should refuse a product of reals that is infinite, which SQLite gives as Inf", src: "c * 10", row: row(integer(0), integer(0), float(1e308), float(0)),
			sqlite: expr.RealValue(inf), err: expr.ErrNotFinite, at: "c * 10"},
		{name: "should refuse a sum of reals that is infinite", src: "c + d", row: row(integer(0), integer(0), float(math.MaxFloat64), float(math.MaxFloat64)),
			sqlite: expr.RealValue(inf), err: expr.ErrNotFinite, at: "c + d"},
		{name: "should refuse a difference of reals that is infinite", src: "c - d", row: row(integer(0), integer(0), float(-math.MaxFloat64), float(math.MaxFloat64)),
			sqlite: expr.RealValue(math.Inf(-1)), err: expr.ErrNotFinite, at: "c - d"},
		{name: "should refuse a quotient of reals that is infinite", src: "c / d", row: row(integer(0), integer(0), float(1e308), float(1e-10)),
			sqlite: expr.RealValue(inf), err: expr.ErrNotFinite, at: "c / d"},
		{name: "should refuse the first infinity, where SQLite gives NULL for not a number", src: "c * 10 - c * 10", row: row(integer(0), integer(0), float(1e308), float(0)),
			sqlite: expr.Value{}, err: expr.ErrNotFinite, at: "c * 10"},
		{name: "should give the smallest subnormal real for a quotient that underflows to it", src: "c / d", row: row(integer(0), integer(0), float(math.SmallestNonzeroFloat64), float(1.5)),
			sqlite: expr.RealValue(math.SmallestNonzeroFloat64)},
		{name: "should give a subnormal real that is not zero for a product below the smallest normal real", src: "c * d", row: row(integer(0), integer(0), float(1e-300), float(1e-10)),
			sqlite: expr.RealValue(1e-310)},
		{name: "should give a negative subnormal real for a difference of two normal reals", src: "c - d", row: row(integer(0), integer(0), float(0x1p-1022), float(0x1.0000000000001p-1022)),
			sqlite: expr.RealValue(-0x1p-1074)},
		{name: "should give zero for a product that underflows", src: "c * d", row: row(integer(0), integer(0), float(1e-200), float(1e-200)), sqlite: expr.RealValue(0)},
		{name: "should give negative zero for a negative product that underflows", src: "c * d", row: row(integer(0), integer(0), float(-1e-200), float(1e-200)), sqlite: expr.RealValue(negZero)},

		{name: "should negate the real zero to zero, as SQLite computes 0 - c", src: "-c", row: zeros, sqlite: expr.RealValue(0)},
		{name: "should negate the real negative zero to zero", src: "-c", row: row(integer(0), integer(0), float(negZero), float(0)), sqlite: expr.RealValue(0)},
		{name: "should negate a real", src: "-c", row: row(integer(0), integer(0), float(1.5), float(0)), sqlite: expr.RealValue(-1.5)},
		{name: "should negate the integer zero to zero", src: "-a", row: zeros, sqlite: expr.IntegerValue(0)},
		{name: "should give negative zero for the product of zero and -1", src: "c * -1", row: zeros, sqlite: expr.RealValue(negZero)},
		{name: "should give negative zero for the literal -0.0 times 1", src: "-0.0 * 1", row: zeros, sqlite: expr.RealValue(negZero)},
		{name: "should give negative zero for the sum of two negative zeros", src: "c + d", row: row(integer(0), integer(0), float(negZero), float(negZero)), sqlite: expr.RealValue(negZero)},
		{name: "should give zero for negative zero plus the integer zero", src: "c + a", row: row(integer(0), integer(0), float(negZero), float(0)), sqlite: expr.RealValue(0)},
		{name: "should give zero for a real minus itself", src: "c - c", row: row(integer(0), integer(0), float(-2.5), float(0)), sqlite: expr.RealValue(0)},
		{name: "should give negative zero for negative zero minus zero", src: "c - d", row: row(integer(0), integer(0), float(negZero), float(0)), sqlite: expr.RealValue(negZero)},
		{name: "should give negative zero for zero divided by a negative integer", src: "c / -3", row: zeros, sqlite: expr.RealValue(negZero)},

		{name: "should make the sum of an integer and a real a real", src: "a + 0.5", row: row(integer(3), integer(0), float(0), float(0)), sqlite: expr.RealValue(3.5)},
		{name: "should make the sum of a real and an integer a real", src: "0.5 + a", row: row(integer(3), integer(0), float(0), float(0)), sqlite: expr.RealValue(3.5)},
		{name: "should convert an integer above 2^53 on the left to the nearest even real", src: "a + c", row: row(integer(1<<53+1), integer(0), float(0), float(0)),
			sqlite: expr.RealValue(0x1p53)},
		{name: "should convert an integer above 2^53 on the right to the nearest even real", src: "c + a", row: row(integer(1<<53+3), integer(0), float(0), float(0)),
			sqlite: expr.RealValue(0x1p53 + 4)},
		{name: "should convert the largest integer to 2^63", src: "a * 1.0", row: row(integer(maxInt), integer(0), float(0), float(0)), sqlite: expr.RealValue(0x1p63)},
		{name: "should convert the largest integer before it subtracts 2^63", src: "a - c", row: row(integer(maxInt), integer(0), float(0x1p63), float(0)), sqlite: expr.RealValue(0)},
		{name: "should compute an integer operation before the real one above it", src: "(a + b) * 1.0", row: row(integer(1<<53), integer(1), float(0), float(0)),
			sqlite: expr.RealValue(0x1p53)},
		{name: "should compute the integer operation of two integers that are also above 2^53", src: "a - b + c", row: row(integer(1<<53+1), integer(1<<53), float(0.5), float(0)),
			sqlite: expr.RealValue(1.5)},
		{name: "should give a real for an integer divided by a real", src: "a / c", row: row(integer(7), integer(0), float(2), float(0)), sqlite: expr.RealValue(3.5)},

		{name: "should round the product before the difference, as no fused instruction does", src: "c * d - 1.0", row: row(integer(0), integer(0), float(0.1), float(10)),
			sqlite: expr.RealValue(0)},
		{name: "should round the product of literals before the difference", src: "0.1 * 10.0 - 1.0", row: zeros, sqlite: expr.RealValue(0)},
		{name: "should round the product before the sum, with the sum on the left", src: "? + c * d", row: row(integer(0), integer(0), float(0.1), float(10)),
			args: []*s4qlpb.Value{float(-1)}, sqlite: expr.RealValue(0)},
		{name: "should round the product of an argument and a column before the sum", src: "c + ? * d", row: row(integer(0), integer(0), float(-1), float(3)),
			args: []*s4qlpb.Value{float(1.0 / 3)}, sqlite: expr.RealValue(0)},
	}
	o := newOracle(t)
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			e, full, err := parse(test.src)
			is.NotError(t, err)
			sqliteValue, err := o.value(full[e.Span.Start:e.Span.End], test.row, test.args, maxLength)
			is.NotError(t, err)
			is.Equal(t, test.sqlite, sqliteValue, "SQLite's value")

			x, err := expr.Check(e, resolve)
			is.NotError(t, err)
			b, err := x.Bind(test.args, maxLength, expr.Env{})
			is.NotError(t, err)
			v, err := b.Eval(test.row)
			if test.err == nil {
				is.NotError(t, err)
				is.Equal(t, test.sqlite, v)
				return
			}
			var ee *expr.Error
			is.True(t, errors.As(err, &ee), "an *expr.Error")
			is.True(t, errors.Is(err, test.err), "the kind of the error")
			is.True(t, errors.Is(err, expr.ErrEvaluation))
			is.Equal(t, test.at, full[ee.Span.Start:ee.Span.End])
			is.Equal(t, expr.Value{}, v)
		})
	}
}

// textRow of the columns of [schema]: s, x, t, and y as given, and a, b, c, and d zero.
func textRow(s, x, t, y *s4qlpb.Value) []*s4qlpb.Value {
	return []*s4qlpb.Value{integer(0), integer(0), float(0), float(0), s, x, t, y}
}

// The facts of SQLite 3.55.0 for ||, lower, and hex that the evaluator rests on, measured through the
// binding, and what s4ql gives for each, as for [TestBound_Eval]. With a limit, SQLite runs under
// that length limit, and a case whose kind is [expr.ErrTooLong] is one where SQLite fails with
// `string or blob too big`.
func TestBound_Eval_text(t *testing.T) {
	long := func(n int) *s4qlpb.Value { return text(strings.Repeat("Ab", n/2) + strings.Repeat("C", n%2)) }
	ascii := make([]byte, 127)
	for i := range ascii {
		ascii[i] = byte(i + 1)
	}
	asciiLower := []byte(string(ascii))
	for i, c := range asciiLower {
		if 'A' <= c && c <= 'Z' {
			asciiLower[i] = c + 32
		}
	}
	high := make([]byte, 128)
	for i := range high {
		high[i] = byte(128 + i)
	}
	every := append(append([]byte{0}, ascii...), high...)
	none := textRow(null(), null(), null(), null())
	tests := []struct {
		name   string
		src    string
		row    []*s4qlpb.Value
		args   []*s4qlpb.Value
		limit  int
		sqlite expr.Value
		// err is the kind of s4ql's error, at the text of at; SQLite fails then too, unless
		// sqliteGives, where it gives sqlite.
		err         error
		at          string
		sqliteGives bool
	}{
		{name: "should join two texts, the left first", src: "s || t", row: textRow(text("ab"), null(), text("Éa"), null()), sqlite: expr.TextValue("abÉa")},
		{name: "should join a literal and a column", src: "'a' || s", row: textRow(text("b"), null(), null(), null()), sqlite: expr.TextValue("ab")},
		{name: "should join two arguments", src: "? || ?", row: none, args: []*s4qlpb.Value{text("x"), text("y")}, sqlite: expr.TextValue("xy")},
		{name: "should join a text and the empty text", src: "s || ''", row: textRow(text("x"), null(), null(), null()), sqlite: expr.TextValue("x")},
		{name: "should join two empty texts to the empty text", src: "'' || ''", row: none, sqlite: expr.TextValue("")},
		{name: "should join a quote", src: "s || ''''", row: textRow(text("a"), null(), null(), null()), sqlite: expr.TextValue("a'")},
		{name: "should give NULL for a column on the left that is NULL", src: "s || 'a'", row: none, sqlite: expr.Value{}},
		{name: "should give NULL for a column on the right that is NULL", src: "'a' || s", row: none, sqlite: expr.Value{}},
		{name: "should give NULL for an argument that is NULL", src: "? || s", row: textRow(text("a"), null(), null(), null()), args: []*s4qlpb.Value{null()}, sqlite: expr.Value{}},
		{name: "should give NULL for a concatenation of a NULL concatenation", src: "(s || 'a') || 'b'", row: none, sqlite: expr.Value{}},

		{name: "should change the ASCII capital letters with lower", src: "lower(s)", row: textRow(text("ABC xyz @[`{ MZ"), null(), null(), null()), sqlite: expr.TextValue("abc xyz @[`{ mz")},
		{name: "should leave letters that are not ASCII as they are", src: "lower(s)", row: textRow(text("ÀBCÉé"), null(), null(), null()), sqlite: expr.TextValue("ÀbcÉé")},
		{name: "should leave the Kelvin sign and the dotted capital I, which Unicode makes k and i", src: "lower(s)", row: textRow(text("KİK"), null(), null(), null()), sqlite: expr.TextValue("Kİk")},
		{name: "should change every ASCII byte as SQLite does", src: "lower(?)", row: none, args: []*s4qlpb.Value{text(string(ascii))}, sqlite: expr.TextValue(string(asciiLower))},
		{name: "should leave every byte that is not ASCII, also in text that is not valid UTF-8", src: "lower(?)", row: none, args: []*s4qlpb.Value{text(string(high) + "A")}, sqlite: expr.TextValue(string(high) + "a")},
		{name: "should give the empty text for lower of the empty text", src: "lower('')", row: none, sqlite: expr.TextValue("")},
		{name: "should give NULL for lower of NULL", src: "lower(s)", row: none, sqlite: expr.Value{}},
		{name: "should give NULL for lower of a NULL argument", src: "lower(?)", row: none, args: []*s4qlpb.Value{null()}, sqlite: expr.Value{}},

		{name: "should give the UTF-8 of a text in upper-case digits", src: "hex(s)", row: textRow(text("é"), null(), null(), null()), sqlite: expr.TextValue("C3A9")},
		{name: "should give the bytes of a blob in upper-case digits", src: "hex(x)", row: textRow(null(), blob([]byte{0, 1, 0xab, 0xff}), null(), null()), sqlite: expr.TextValue("0001ABFF")},
		{name: "should give every byte of a blob argument", src: "hex(?)", row: none, args: []*s4qlpb.Value{blob(every)}, sqlite: expr.TextValue(fmt.Sprintf("%X", every))},
		{name: "should give the bytes of a text that is not valid UTF-8 as they are", src: "hex(?)", row: none, args: []*s4qlpb.Value{text("\xff\xfe")}, sqlite: expr.TextValue("FFFE")},
		{name: "should give the bytes of a blob literal", src: "hex(x'00aB')", row: none, sqlite: expr.TextValue("00AB")},
		{name: "should give the empty text for the empty blob", src: "hex(x'')", row: none, sqlite: expr.TextValue("")},
		{name: "should give the empty text for the empty text", src: "hex('')", row: none, sqlite: expr.TextValue("")},
		{name: "should give the empty text for a TEXT column that is NULL, and not NULL", src: "hex(s)", row: none, sqlite: expr.TextValue("")},
		{name: "should give the empty text for a BLOB column that is NULL", src: "hex(y)", row: none, sqlite: expr.TextValue("")},
		{name: "should give the empty text for an argument that is NULL", src: "hex(?)", row: none, args: []*s4qlpb.Value{null()}, sqlite: expr.TextValue("")},
		{name: "should give the empty text for hex of lower of NULL", src: "hex(lower(s || 'a'))", row: none, sqlite: expr.TextValue("")},
		{name: "should give the digits of hex in lower case with lower", src: "'m_' || lower(hex(x))", row: textRow(null(), blob([]byte{0xab, 0xcd, 0x01, 0xef}), null(), null()), sqlite: expr.TextValue("m_abcd01ef")},

		{name: "should join texts as long as the limit", src: "s || t", row: textRow(long(500), null(), long(500), null()), limit: 1000, sqlite: expr.TextValue(long(1000).GetText())},
		{name: "should refuse to join texts longer than the limit, as SQLite does", src: "s || t", row: textRow(long(500), null(), long(501), null()), limit: 1000, err: expr.ErrTooLong, at: "s || t"},
		{name: "should join a text as long as the limit and the empty text", src: "s || ''", row: textRow(long(1000), null(), null(), null()), limit: 1000, sqlite: expr.TextValue(long(1000).GetText())},
		{name: "should give lower of a text one byte shorter than the limit", src: "lower(s)", row: textRow(long(999), null(), null(), null()), limit: 1000, sqlite: expr.TextValue(strings.ToLower(long(999).GetText()))},
		{name: "should refuse lower of a text as long as the limit, for which SQLite allocates a byte more", src: "lower(s)", row: textRow(long(1000), null(), null(), null()), limit: 1000, err: expr.ErrTooLong, at: "lower(s)"},
		{name: "should give hex of a text whose digits are one byte shorter than the limit", src: "hex(s)", row: textRow(long(499), null(), null(), null()), limit: 1000, sqlite: expr.TextValue(fmt.Sprintf("%X", long(499).GetText()))},
		{name: "should refuse hex of a text whose digits are as long as the limit", src: "hex(s)", row: textRow(long(500), null(), null(), null()), limit: 1000, err: expr.ErrTooLong, at: "hex(s)"},
		{name: "should give hex of a text whose digits are as long as an odd limit", src: "hex(s)", row: textRow(long(500), null(), null(), null()), limit: 1001, sqlite: expr.TextValue(fmt.Sprintf("%X", long(500).GetText()))},
		{name: "should refuse hex of a blob whose digits are as long as the limit", src: "hex(x)", row: textRow(null(), blob(make([]byte, 500)), null(), null()), limit: 1000, err: expr.ErrTooLong, at: "hex(x)"},
		{name: "should refuse lower of a concatenation as long as the limit", src: "lower(s || t)", row: textRow(long(500), null(), long(500), null()), limit: 1000, err: expr.ErrTooLong, at: "lower(s || t)"},
		{name: "should refuse a text longer than the limit beside NULL, as SQLite does", src: "? || hex(s)", row: textRow(long(500), null(), null(), null()), args: []*s4qlpb.Value{null()}, limit: 1000,
			err: expr.ErrTooLong, at: "hex(s)"},
		{name: "should join bytes that are not valid UTF-8 as they are", src: "? || ?", row: none, args: []*s4qlpb.Value{text("\xffA"), text("\xc3")}, sqlite: expr.TextValue("\xffA\xc3")},
		{name: "should take a limit below 30 as 30, as SQLite does", src: "s || t", row: textRow(long(15), null(), long(15), null()), limit: 10, sqlite: expr.TextValue(long(15).GetText() + long(15).GetText())},
		{name: "should refuse a text longer than a limit below 30 taken as 30", src: "s || t", row: textRow(long(15), null(), long(16), null()), limit: 10, err: expr.ErrTooLong, at: "s || t"},
		{name: "should refuse a text literal longer than the limit, also beside NULL, as SQLite does", src: "s || '" + strings.Repeat("a", 31) + "'", row: none, limit: 30,
			err: expr.ErrTooLong, at: "'" + strings.Repeat("a", 31) + "'"},
		{name: "should take a text literal as long as the limit", src: "s || '" + strings.Repeat("a", 30) + "'", row: none, limit: 30, sqlite: expr.Value{}},
		{name: "should refuse a blob literal longer than the limit, which SQLite reads as NULL", src: "hex(x'" + strings.Repeat("00", 31) + "')", row: none, limit: 30,
			err: expr.ErrTooLong, at: "x'" + strings.Repeat("00", 31) + "'", sqliteGives: true, sqlite: expr.TextValue("")},
	}
	o := newOracle(t)
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			limit := test.limit
			if limit == 0 {
				limit = maxLength
			}
			e, full, err := parse(test.src)
			is.NotError(t, err)
			sqliteValue, err := o.value(full[e.Span.Start:e.Span.End], test.row, test.args, limit)
			if test.err != nil && !test.sqliteGives {
				is.Equal(t, errTooBig, err, "SQLite's error")
			} else {
				is.NotError(t, err)
				is.Equal(t, test.sqlite, sqliteValue, "SQLite's value")
			}

			x, err := expr.Check(e, resolve)
			is.NotError(t, err)
			b, err := x.Bind(test.args, limit, expr.Env{})
			var v expr.Value
			if err == nil {
				v, err = b.Eval(test.row)
			}
			if test.err == nil {
				is.NotError(t, err)
				is.Equal(t, test.sqlite, v)
				is.True(t, v.Null() || v.Type() == b.Type(), "the type of the bound expression")
				return
			}
			var ee *expr.Error
			is.True(t, errors.As(err, &ee), "an *expr.Error")
			is.True(t, errors.Is(err, test.err), "the kind of the error")
			is.True(t, errors.Is(err, expr.ErrEvaluation))
			is.Equal(t, test.at, full[ee.Span.Start:ee.Span.End])
			n, ok := nodeAt(e, ee.Span)
			is.True(t, ok, "a node at the span")
			is.Equal(t, n.Kind, ee.Op)
			is.Equal(t, n.Function, ee.Function)
			is.Equal(t, expr.Value{}, v)
		})
	}
}

// valuePrefix of the statement that holds a comparison of the tests, as the value of its select list.
const valuePrefix = "select "

// parseValue of src, a comparison or a test for NULL, as the select list of a statement after
// [valuePrefix] reads it: the expression, and the full text.
func parseValue(src string) (stmt.Expression, string, error) {
	full := valuePrefix + src + " from t"
	s, err := stmt.Check(full)
	if err != nil {
		return stmt.Expression{}, "", err
	}
	sel, ok := s.(*stmt.Select)
	if !ok || len(sel.Results) != 1 || !sel.Results[0].Value.Expression.Present() {
		return stmt.Expression{}, "", errNoExpression
	}
	return sel.Results[0].Value.Expression, full, nil
}

// The facts of SQLite 3.55.0 for a comparison and a test for NULL as a value, measured through the
// binding, and what s4ql gives for each, as for [TestBound_Eval]: the integer 1 or 0, or NULL.
func TestBound_Eval_comparison(t *testing.T) {
	const maxInt = math.MaxInt64
	negZero := math.Copysign(0, -1)
	ints := func(a, b int64) []*s4qlpb.Value { return row(integer(a), integer(b), float(0), float(0)) }
	reals := func(c, d float64) []*s4qlpb.Value { return row(integer(0), integer(0), float(c), float(d)) }
	texts := func(s, u string) []*s4qlpb.Value { return textRow(text(s), null(), text(u), null()) }
	blobs := func(x, y []byte) []*s4qlpb.Value { return textRow(null(), blob(x), null(), blob(y)) }
	one, zero := expr.IntegerValue(1), expr.IntegerValue(0)
	tests := []struct {
		name   string
		src    string
		row    []*s4qlpb.Value
		args   []*s4qlpb.Value
		sqlite expr.Value
		// err is the kind of s4ql's error, at the text of at, where SQLite gives sqlite.
		err error
		at  string
	}{
		{name: "should give 1 for = of equal integers", src: "a = b", row: ints(3, 3), sqlite: one},
		{name: "should give 0 for = of different integers", src: "a = b", row: ints(3, 4), sqlite: zero},
		{name: "should read == as =", src: "a == b", row: ints(-1, -1), sqlite: one},
		{name: "should give 1 for != of different integers", src: "a != b", row: ints(3, 4), sqlite: one},
		{name: "should read <> as !=", src: "a <> b", row: ints(3, 3), sqlite: zero},
		{name: "should give 1 for < of a smaller integer", src: "a < b", row: ints(3, 4), sqlite: one},
		{name: "should give 0 for < of equal integers", src: "a < b", row: ints(4, 4), sqlite: zero},
		{name: "should give 1 for <= of equal integers", src: "a <= b", row: ints(4, 4), sqlite: one},
		{name: "should give 0 for <= of a larger integer", src: "a <= b", row: ints(5, 4), sqlite: zero},
		{name: "should give 1 for > of a larger integer", src: "a > b", row: ints(maxInt, maxInt-1), sqlite: one},
		{name: "should give 0 for > of equal integers", src: "a > b", row: ints(4, 4), sqlite: zero},
		{name: "should give 1 for >= of equal integers", src: "a >= b", row: ints(4, 4), sqlite: one},
		{name: "should give 0 for >= of a smaller integer", src: "a >= b", row: ints(math.MinInt64, 4), sqlite: zero},

		{name: "should compare reals by their number", src: "c < d", row: reals(-1.5, 2.25), sqlite: one},
		{name: "should take 0.0 and -0.0 for equal", src: "c = d", row: reals(0, negZero), sqlite: one},
		{name: "should take -0.0 for not less than 0.0", src: "d < c", row: reals(0, negZero), sqlite: zero},
		{name: "should compare a real literal with a real column", src: "c >= 2.5", row: reals(2.5, 0), sqlite: one},

		{name: "should compare text by its bytes, upper case first", src: "s < t", row: texts("B", "a"), sqlite: one},
		{name: "should compare text that is not ASCII by its bytes", src: "s > t", row: texts("é", "z"), sqlite: one},
		{name: "should put the shorter of two texts first where it begins the other", src: "s < t", row: texts("ab", "abc"), sqlite: one},
		{name: "should give 1 for = of equal texts", src: "s = t", row: texts("Éa", "Éa"), sqlite: one},
		{name: "should compare text without folding its case", src: "s = t", row: texts("a", "A"), sqlite: zero},
		{name: "should compare the empty text as the smallest", src: "'' <= s", row: texts("", "x"), sqlite: one},
		{name: "should compare a text argument with a column", src: "? != s", row: texts("a", ""), args: []*s4qlpb.Value{text("a")}, sqlite: zero},

		{name: "should compare blobs by their bytes", src: "x < y", row: blobs([]byte{0}, []byte{0, 0xff}), sqlite: one},
		{name: "should compare a blob of a high byte after one of a low byte", src: "x > y", row: blobs([]byte{0xff}, []byte{0, 0xff}), sqlite: one},
		{name: "should give 1 for = of the empty blob and a blob literal", src: "x = x''", row: blobs([]byte{}, nil), sqlite: one},

		{name: "should give NULL for a column on the left that is NULL", src: "a = b", row: row(null(), integer(1), float(0), float(0)), sqlite: expr.Value{}},
		{name: "should give NULL for a column on the right that is NULL", src: "s < t", row: textRow(text("a"), null(), null(), null()), sqlite: expr.Value{}},
		{name: "should give NULL for a literal NULL on the right", src: "a != null", row: ints(1, 1), sqlite: expr.Value{}},
		{name: "should give NULL for a literal NULL on the left", src: "null >= c", row: reals(1, 1), sqlite: expr.Value{}},
		{name: "should give NULL for NULL = NULL", src: "null = null", row: zeros, sqlite: expr.Value{}},
		{name: "should give NULL for an argument that is NULL", src: "x <= ?", row: blobs([]byte{1}, nil), args: []*s4qlpb.Value{null()}, sqlite: expr.Value{}},
		{name: "should give NULL for arithmetic that is NULL", src: "a + ? > b", row: ints(1, 1), args: []*s4qlpb.Value{null()}, sqlite: expr.Value{}},
		{name: "should give NULL for text that is NULL", src: "lower(s) = t", row: textRow(null(), null(), text("a"), null()), sqlite: expr.Value{}},
		{name: "should compare two arguments of one type", src: "? < ?", row: zeros, args: []*s4qlpb.Value{integer(1), integer(2)}, sqlite: one},
		{name: "should compare two literals", src: "1 = 1", row: zeros, sqlite: one},
		{name: "should compare arithmetic", src: "a * 2 > b - 1", row: ints(2, 4), sqlite: one},
		{name: "should compare a concatenation and hex", src: "s || 'B' = hex(x)", row: textRow(text("0"), blob([]byte{0x0b}), null(), null()), sqlite: one},

		{name: "should give 1 for IS NULL of a column that is NULL", src: "a is null", row: row(null(), integer(0), float(0), float(0)), sqlite: one},
		{name: "should give 0 for IS NULL of an integer", src: "a is null", row: ints(0, 0), sqlite: zero},
		{name: "should give 0 for IS NULL of a real", src: "c is null", row: reals(0, 0), sqlite: zero},
		{name: "should give 0 for IS NULL of the empty text", src: "s is null", row: texts("", ""), sqlite: zero},
		{name: "should give 0 for IS NULL of the empty blob", src: "x is null", row: blobs([]byte{}, nil), sqlite: zero},
		{name: "should give 1 for IS NOT NULL of a blob", src: "y is not null", row: blobs(nil, []byte{1}), sqlite: one},
		{name: "should give 0 for IS NOT NULL of a column that is NULL", src: "t is not null", row: textRow(null(), null(), null(), null()), sqlite: zero},
		{name: "should give 1 for NULL IS NULL", src: "null is null", row: zeros, sqlite: one},
		{name: "should give 0 for NULL IS NOT NULL", src: "null is not null", row: zeros, sqlite: zero},
		{name: "should give 1 for IS NULL of an argument that is NULL", src: "? is null", row: zeros, args: []*s4qlpb.Value{null()}, sqlite: one},
		{name: "should give 1 for IS NOT NULL of a text argument", src: "? is not null", row: zeros, args: []*s4qlpb.Value{text("")}, sqlite: one},
		{name: "should give 1 for IS NULL of arithmetic that is NULL", src: "a + 1 is null", row: row(null(), integer(0), float(0), float(0)), sqlite: one},
		{name: "should give 0 for IS NULL of hex of NULL, which is the empty text", src: "hex(s) is null", row: textRow(null(), null(), null(), null()), sqlite: zero},

		{name: "should refuse an overflow of the left operand, which SQLite gives as a real", src: "a + 1 > b", row: ints(maxInt, 0),
			sqlite: one, err: expr.ErrOverflow, at: "a + 1"},
		{name: "should refuse an overflow of the right operand", src: "b < a + 1", row: ints(maxInt, 0),
			sqlite: one, err: expr.ErrOverflow, at: "a + 1"},
		{name: "should refuse an error of the left operand before one of the right", src: "a + 1 = 1 / b", row: ints(maxInt, 0),
			sqlite: expr.Value{}, err: expr.ErrOverflow, at: "a + 1"},
		{name: "should refuse an error of the right operand also beside NULL", src: "null = 1 / b", row: ints(0, 0),
			sqlite: expr.Value{}, err: expr.ErrDivisionByZero, at: "1 / b"},
		{name: "should refuse an error of the operand of IS NULL", src: "1 / b is null", row: ints(0, 0),
			sqlite: one, err: expr.ErrDivisionByZero, at: "1 / b"},
	}
	o := newOracle(t)
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			e, full, err := parseValue(test.src)
			is.NotError(t, err)
			sqliteValue, err := o.value(full[e.Span.Start:e.Span.End], test.row, test.args, maxLength)
			is.NotError(t, err)
			is.Equal(t, test.sqlite, sqliteValue, "SQLite's value")

			x, err := expr.Check(e, resolve)
			is.NotError(t, err)
			b, err := x.Bind(test.args, maxLength, expr.Env{})
			is.NotError(t, err)
			v, err := b.Eval(test.row)
			if test.err == nil {
				is.NotError(t, err)
				is.Equal(t, test.sqlite, v)
				is.True(t, v.Null() || v.Type() == b.Type(), "the type of the bound expression")
				is.True(t, b.Type() == expr.TypeInteger || b.Type() == expr.TypeNull, "the type of a comparison")
				return
			}
			var ee *expr.Error
			is.True(t, errors.As(err, &ee), "an *expr.Error")
			is.True(t, errors.Is(err, test.err), "the kind of the error")
			is.Equal(t, test.at, full[ee.Span.Start:ee.Span.End])
			is.Equal(t, expr.Value{}, v)
		})
	}
}

// The rule of exact types for a comparison as a value: values of two types are refused, at the
// comparison, before any value is computed, where SQLite would compare them by its order of the
// types or convert one of them.
func TestCheck_comparison(t *testing.T) {
	tests := []struct {
		name string
		src  string
		args []*s4qlpb.Value
		// what is refused, at check if atCheck, and when the arguments are bound otherwise.
		what    string
		atCheck bool
	}{
		{name: "should refuse an INT column compared with a REAL column", src: "a = c", what: "an integer compared with a real", atCheck: true},
		{name: "should refuse an integer literal compared with a REAL column", src: "c < 1", what: "a real compared with an integer", atCheck: true},
		{name: "should refuse a TEXT column compared with an integer", src: "s > 1", what: "text compared with an integer", atCheck: true},
		{name: "should refuse a BLOB column compared with a TEXT column", src: "x = s", what: "a blob compared with text", atCheck: true},
		{name: "should refuse a string literal compared with a BLOB column", src: "'a' != x", what: "text compared with a blob", atCheck: true},
		{name: "should refuse a concatenation of NULL compared with an integer", src: "s || ? = a", args: []*s4qlpb.Value{null()}, what: "text compared with an integer"},
		{name: "should refuse arithmetic of NULL compared with text", src: "a + ? = s", args: []*s4qlpb.Value{null()}, what: "arithmetic of NULL compared with text"},
		{name: "should refuse an integer argument compared with a TEXT column", src: "? = s", args: []*s4qlpb.Value{integer(1)}, what: "an integer compared with text"},
		{name: "should refuse two arguments of two types", src: "? < ?", args: []*s4qlpb.Value{integer(1), float(1)}, what: "an integer compared with a real"},
		{name: "should refuse text compared with a blob argument", src: "lower(s) >= ?", args: []*s4qlpb.Value{blob([]byte("a"))}, what: "text compared with a blob"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			e, _, err := parseValue(test.src)
			is.NotError(t, err)
			x, err := expr.Check(e, resolve)
			if !test.atCheck {
				is.NotError(t, err)
				_, err = x.Bind(test.args, maxLength, expr.Env{})
			}
			var ns *stmt.NotSupportedError
			is.True(t, errors.As(err, &ns), "a *stmt.NotSupportedError")
			is.Equal(t, test.what, ns.What)
			is.Equal(t, len(valuePrefix), ns.Offset)
		})
	}

	t.Run("should take NULL and an argument that is NULL beside every type", func(t *testing.T) {
		for _, src := range []string{"a = null", "null < c", "s != null", "x >= null", "? = s", "x <= ?", "? = ?", "a + ? < c", "lower(?) > s"} {
			e, _, err := parseValue(src)
			is.NotError(t, err, src)
			x, err := expr.Check(e, resolve)
			is.NotError(t, err, src)
			b, err := x.Bind([]*s4qlpb.Value{null(), null()}, maxLength, expr.Env{})
			is.NotError(t, err, src)
			is.Equal(t, expr.TypeNull, b.Type(), src)
		}
	})

	t.Run("should give the type integer for a comparison, and for IS NULL also of NULL", func(t *testing.T) {
		for _, src := range []string{"a = b", "c < 2.5", "s >= t", "x = y", "null is null", "? is not null", "c is null"} {
			e, _, err := parseValue(src)
			is.NotError(t, err, src)
			x, err := expr.Check(e, resolve)
			is.NotError(t, err, src)
			b, err := x.Bind([]*s4qlpb.Value{null()}, maxLength, expr.Env{})
			is.NotError(t, err, src)
			is.Equal(t, expr.TypeInteger, b.Type(), src)
		}
	})
}

// The facts of SQLite 3.55.0 for IN and NOT IN of a list as a value, measured through the binding,
// and what s4ql gives for each, as for [TestBound_Eval_comparison]: the integer 1 or 0, or NULL.
// s4ql computes every element, also after one that is equal, so that it fails for an element where
// SQLite, which stops at the first that is equal, gives a value.
func TestBound_Eval_in(t *testing.T) {
	const maxInt = math.MaxInt64
	negZero := math.Copysign(0, -1)
	ints := func(a, b int64) []*s4qlpb.Value { return row(integer(a), integer(b), float(0), float(0)) }
	reals := func(c, d float64) []*s4qlpb.Value { return row(integer(0), integer(0), float(c), float(d)) }
	texts := func(s, u string) []*s4qlpb.Value { return textRow(text(s), null(), text(u), null()) }
	blobs := func(x, y []byte) []*s4qlpb.Value { return textRow(null(), blob(x), null(), blob(y)) }
	nullA := row(null(), integer(2), float(0), float(0))
	one, zero := expr.IntegerValue(1), expr.IntegerValue(0)
	tests := []struct {
		name   string
		src    string
		row    []*s4qlpb.Value
		args   []*s4qlpb.Value
		sqlite expr.Value
		// err is the kind of s4ql's error, at the text of at, where SQLite gives sqlite.
		err error
		at  string
	}{
		{name: "should give 1 for an integer equal to an element", src: "a in (1, 2, 3)", row: ints(2, 0), sqlite: one},
		{name: "should give 0 for an integer equal to no element", src: "a in (1, 2, 3)", row: ints(4, 0), sqlite: zero},
		{name: "should give 1 for an integer equal to the only element", src: "a in (b)", row: ints(7, 7), sqlite: one},
		{name: "should give 1 for an element there twice", src: "a in (b, b)", row: ints(7, 7), sqlite: one},
		{name: "should give 1 for the largest and smallest integers", src: "a in (b, 9223372036854775807)", row: ints(maxInt, math.MinInt64), sqlite: one},
		{name: "should give 1 for a real equal to an element", src: "c in (1.5, d)", row: reals(-2.25, -2.25), sqlite: one},
		{name: "should take 0.0 and -0.0 for equal", src: "c in (d)", row: reals(0, negZero), sqlite: one},
		{name: "should give 1 for text equal to an element", src: "s in ('a', t)", row: texts("Éa", "Éa"), sqlite: one},
		{name: "should compare text without folding its case", src: "s in ('a', 'b')", row: texts("A", ""), sqlite: zero},
		{name: "should give 1 for a blob equal to an element", src: "x in (y, x'00')", row: blobs([]byte{0}, []byte{1}), sqlite: one},
		{name: "should give 1 for the empty blob equal to an empty blob literal", src: "x in (x'')", row: blobs([]byte{}, nil), sqlite: one},
		{name: "should compare arguments with the column", src: "a in (?, ?)", row: ints(5, 0), args: []*s4qlpb.Value{integer(4), integer(5)}, sqlite: one},
		{name: "should compare arithmetic and text functions", src: "lower(s) in (t || 'x', hex(x))", row: textRow(text("0B"), blob([]byte{0x0b}), text(""), null()), sqlite: zero},
		{name: "should compare lower of a column with hex of a blob", src: "s in (lower(hex(x)))", row: textRow(text("0b"), blob([]byte{0x0b}), null(), null()), sqlite: one},
		{name: "should take a literal before IN", src: "1 in (a, b)", row: ints(0, 1), sqlite: one},

		{name: "should give NULL for NULL before IN", src: "a in (1, 2)", row: nullA, sqlite: expr.Value{}},
		{name: "should give NULL for NULL before IN of NULL", src: "a in (null)", row: nullA, sqlite: expr.Value{}},
		{name: "should give NULL for a literal NULL before IN", src: "null in (a)", row: ints(1, 1), sqlite: expr.Value{}},
		{name: "should give NULL for no equal element and a NULL element", src: "a in (1, null)", row: ints(2, 0), sqlite: expr.Value{}},
		{name: "should give NULL for no equal element and a NULL column", src: "b in (a, 3)", row: nullA, sqlite: expr.Value{}},
		{name: "should give 1 for an equal element beside a NULL element", src: "b in (null, 2)", row: ints(0, 2), sqlite: one},
		{name: "should give NULL for an argument that is NULL", src: "a in (?)", row: ints(1, 1), args: []*s4qlpb.Value{null()}, sqlite: expr.Value{}},
		{name: "should give NULL for arithmetic that is NULL", src: "a in (? + 1)", row: ints(1, 1), args: []*s4qlpb.Value{null()}, sqlite: expr.Value{}},

		{name: "should give 0 for NOT IN of an equal element", src: "a not in (1, 2)", row: ints(2, 0), sqlite: zero},
		{name: "should give 1 for NOT IN of no equal element", src: "a not in (1, 2)", row: ints(3, 0), sqlite: one},
		{name: "should give NULL for NOT IN of no equal element and a NULL element", src: "a not in (1, null)", row: ints(3, 0), sqlite: expr.Value{}},
		{name: "should give 0 for NOT IN of an equal element beside a NULL element", src: "a not in (null, 3)", row: ints(3, 0), sqlite: zero},
		{name: "should give NULL for NULL NOT IN", src: "a not in (1)", row: nullA, sqlite: expr.Value{}},
		{name: "should give 1 for NOT IN of text", src: "s not in (t)", row: texts("a", "b"), sqlite: one},

		{name: "should refuse an overflow before IN", src: "a + 1 in (b)", row: ints(maxInt, 0),
			sqlite: zero, err: expr.ErrOverflow, at: "a + 1"},
		{name: "should refuse an overflow of an element before an equal one", src: "b in (a + 1, 2)", row: ints(maxInt, 2),
			sqlite: one, err: expr.ErrOverflow, at: "a + 1"},
		{name: "should refuse an overflow of an element after an equal one, which SQLite does not compute", src: "b in (2, a + 1)", row: ints(maxInt, 2),
			sqlite: one, err: expr.ErrOverflow, at: "a + 1"},
		{name: "should refuse a division by zero of an element after an equal one", src: "b not in (b, 1 / a)", row: ints(0, 2),
			sqlite: zero, err: expr.ErrDivisionByZero, at: "1 / a"},
		{name: "should refuse the first error of two elements", src: "b in (1 / a, a - 1)", row: ints(0, 2),
			sqlite: expr.Value{}, err: expr.ErrDivisionByZero, at: "1 / a"},
		{name: "should refuse an error of an element beside NULL before IN", src: "a in (1 / b)", row: row(null(), integer(0), float(0), float(0)),
			sqlite: expr.Value{}, err: expr.ErrDivisionByZero, at: "1 / b"},
	}
	o := newOracle(t)
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			e, full, err := parseValue(test.src)
			is.NotError(t, err)
			sqliteValue, err := o.value(full[e.Span.Start:e.Span.End], test.row, test.args, maxLength)
			is.NotError(t, err)
			is.Equal(t, test.sqlite, sqliteValue, "SQLite's value")

			x, err := expr.Check(e, resolve)
			is.NotError(t, err)
			b, err := x.Bind(test.args, maxLength, expr.Env{})
			is.NotError(t, err)
			v, err := b.Eval(test.row)
			if test.err == nil {
				is.NotError(t, err)
				is.Equal(t, test.sqlite, v)
				is.True(t, v.Null() || v.Type() == b.Type(), "the type of the bound expression")
				is.True(t, b.Type() == expr.TypeInteger || b.Type() == expr.TypeNull, "the type of IN")
				return
			}
			var ee *expr.Error
			is.True(t, errors.As(err, &ee), "an *expr.Error")
			is.True(t, errors.Is(err, test.err), "the kind of the error")
			is.Equal(t, test.at, full[ee.Span.Start:ee.Span.End])
			is.Equal(t, expr.Value{}, v)
		})
	}

	t.Run("should compute every element at each evaluation, also after an equal one", func(t *testing.T) {
		e, _, err := parseValue("x in (x, randomblob(2), randomblob(3))")
		is.NotError(t, err)
		x, err := expr.Check(e, resolve)
		is.NotError(t, err)
		var draws []int
		b, err := x.Bind(nil, maxLength, expr.Env{Random: func(p []byte) { draws = append(draws, len(p)) }})
		is.NotError(t, err)
		for range 2 {
			v, err := b.Eval(blobs([]byte{1}, nil))
			is.NotError(t, err)
			is.Equal(t, one, v)
		}
		is.Equal(t, "[2 3 2 3]", fmt.Sprint(draws))
	})
}

// The rule of exact types for IN: an element of another type than the operand before IN is refused
// as the comparison of the two is, with its message, at IN, which is where the operand begins.
func TestCheck_in(t *testing.T) {
	tests := []struct {
		name string
		src  string
		args []*s4qlpb.Value
		// what is refused, at check if atCheck, and when the arguments are bound otherwise.
		what    string
		atCheck bool
	}{
		{name: "should refuse a REAL column in IN of an INT column", src: "a in (1, c)", what: "an integer compared with a real", atCheck: true},
		{name: "should refuse an integer literal in IN of a REAL column", src: "c in (1.5, 1)", what: "a real compared with an integer", atCheck: true},
		{name: "should refuse an integer in IN of text", src: "s in ('1', 1)", what: "text compared with an integer", atCheck: true},
		{name: "should refuse text in IN of a blob", src: "x not in (s)", what: "a blob compared with text", atCheck: true},
		{name: "should refuse the first element of another type in the order of the text", src: "a in (null, s, x)", what: "an integer compared with text", atCheck: true},
		{name: "should refuse a real argument in IN of an integer", src: "a in (?, ?)", args: []*s4qlpb.Value{integer(1), float(1)}, what: "an integer compared with a real"},
		{name: "should refuse an integer argument in IN of text", src: "s in (?)", args: []*s4qlpb.Value{integer(1)}, what: "text compared with an integer"},
		{name: "should refuse arithmetic of NULL in IN of text", src: "s in (a + ?)", args: []*s4qlpb.Value{null()}, what: "text compared with arithmetic of NULL"},
		{name: "should refuse an argument before IN of another type than an element", src: "? in (a)", args: []*s4qlpb.Value{text("1")}, what: "text compared with an integer"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			e, _, err := parseValue(test.src)
			is.NotError(t, err)
			x, err := expr.Check(e, resolve)
			if !test.atCheck {
				is.NotError(t, err)
				_, err = x.Bind(test.args, maxLength, expr.Env{})
			}
			var ns *stmt.NotSupportedError
			is.True(t, errors.As(err, &ns), "a *stmt.NotSupportedError")
			is.Equal(t, test.what, ns.What)
			is.Equal(t, len(valuePrefix), ns.Offset)
		})
	}

	t.Run("should take NULL and an argument that is NULL beside every type, and give the type null where every value is", func(t *testing.T) {
		for _, c := range []struct {
			src string
			typ expr.Type
		}{
			{"a in (null)", expr.TypeNull}, {"null in (c, d)", expr.TypeNull}, {"s not in (?, null)", expr.TypeNull}, {"? in (x)", expr.TypeNull},
			{"a in (null, 1)", expr.TypeInteger}, {"x in (y, ?)", expr.TypeInteger}, {"s in (t)", expr.TypeInteger},
		} {
			e, _, err := parseValue(c.src)
			is.NotError(t, err, c.src)
			x, err := expr.Check(e, resolve)
			is.NotError(t, err, c.src)
			b, err := x.Bind([]*s4qlpb.Value{null(), null()}, maxLength, expr.Env{})
			is.NotError(t, err, c.src)
			is.Equal(t, c.typ, b.Type(), c.src)
		}
	})
}

// parseHaving of src, a condition, as HAVING reads it: the expression, and the full text.
func parseHaving(src string) (stmt.Expression, string, error) {
	full := "select count(*) from t group by a, b, c, d, s, t, x, y having " + src
	s, err := stmt.Check(full)
	if err != nil {
		return stmt.Expression{}, "", err
	}
	having := s.(*stmt.Select).Having
	if len(having) != 1 {
		return stmt.Expression{}, "", errNoExpression
	}
	return having[0], full, nil
}

// OR and AND inside it decide whether a condition is true, as SQLite 3.55.0 decides it for the rows of a
// filter: from the left, no further than it must. The oracle computes the same text as a value, where
// SQLite computes both sides, so only what is true is compared, and the errors are s4ql's own.
func TestBound_Eval_or(t *testing.T) {
	ints := func(a, b int64) []*s4qlpb.Value { return row(integer(a), integer(b), float(0), float(0)) }
	nullA := row(null(), integer(2), float(0), float(0))
	tests := []struct {
		name string
		src  string
		row  []*s4qlpb.Value
		args []*s4qlpb.Value
		true bool
		// err is the kind of s4ql's error, at the text of at.
		err error
		at  string
	}{
		{name: "should be true where the left side is", src: "a = 1 or b = 5", row: ints(1, 2), true: true},
		{name: "should be true where the right side is", src: "a = 5 or b = 2", row: ints(1, 2), true: true},
		{name: "should be true where both sides are", src: "a = 1 or b = 2", row: ints(1, 2), true: true},
		{name: "should not be true where no side is", src: "a = 5 or b = 5", row: ints(1, 2)},
		{name: "should be true where the left side is NULL and the right is true", src: "a = 1 or b = 2", row: nullA, true: true},
		{name: "should be true where the left side is true and the right is NULL", src: "b = 2 or a = 1", row: nullA, true: true},
		{name: "should not be true where the left side is NULL and the right is false", src: "a = 1 or b = 5", row: nullA},
		{name: "should not be true where the left side is false and the right is NULL", src: "b = 5 or a = 1", row: nullA},
		{name: "should not be true where both sides are NULL", src: "a = 1 or a in (2, null)", row: nullA},
		{name: "should be true where a side is IS NULL of NULL", src: "b = 5 or a is null", row: nullA, true: true},
		{name: "should bind AND more tightly on the right", src: "a = 1 or b = 5 and b = 2", row: ints(1, 2), true: true},
		{name: "should bind AND more tightly on the left", src: "b = 5 and b = 2 or a = 1", row: ints(1, 2), true: true},
		{name: "should test an OR in parentheses before the AND around it", src: "a = 5 or (a = 1 or b = 5) and b = 5", row: ints(1, 2)},
		{name: "should take the third side of three", src: "a = 5 or a = 6 or b in (3, 2)", row: ints(1, 2), true: true},
		{name: "should take an argument that is NULL for no answer", src: "a = ? or b = 2", row: ints(1, 2), args: []*s4qlpb.Value{null()}, true: true},

		{name: "should not compute the right side after a true left one", src: "a = 0 or 1 / a = 1", row: ints(0, 2), true: true},
		{name: "should compute the right side after a false left one", src: "a = 1 or 1 / a = 1", row: ints(0, 2), err: expr.ErrDivisionByZero, at: "1 / a"},
		{name: "should compute the right side after a left one that is NULL", src: "a = 1 or 1 / (b - 2) = 1", row: nullA, err: expr.ErrDivisionByZero, at: "1 / (b - 2)"},
		{name: "should fail with the left side also where the right is true", src: "1 / a = 1 or a = 0", row: ints(0, 2), err: expr.ErrDivisionByZero, at: "1 / a"},
		{name: "should compute no more of an AND after its first condition that is false", src: "a = 1 and 1 / a = 1 or b = 2", row: ints(0, 2), true: true},
		{name: "should compute no more of an AND after its first condition that is NULL", src: "a = 1 and 1 / (b - 2) = 1 or b = 2", row: nullA, true: true},
		{name: "should compute the next condition of an AND after a true one", src: "a = 0 and 1 / a = 1 or b = 2", row: ints(0, 2), err: expr.ErrDivisionByZero, at: "1 / a"},
	}
	o := newOracle(t)
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			e, full, err := parseHaving(test.src)
			is.NotError(t, err)
			is.True(t, e.Kind == stmt.ExprOr, "an OR at the root")
			x, err := expr.Check(e, resolve)
			is.NotError(t, err)
			b, err := x.Bind(test.args, maxLength, expr.Env{})
			is.NotError(t, err)
			v, err := b.Eval(test.row)
			if test.err != nil {
				var ee *expr.Error
				is.True(t, errors.As(err, &ee), "an *expr.Error")
				is.True(t, errors.Is(err, test.err), "the kind of the error")
				is.Equal(t, test.at, full[ee.Span.Start:ee.Span.End])
				return
			}
			is.NotError(t, err)
			sqliteValue, err := o.value("("+test.src+") is true", test.row, test.args, maxLength)
			is.NotError(t, err)
			is.Equal(t, test.true, sqliteValue == expr.IntegerValue(1), "SQLite's answer")
			is.Equal(t, test.true, v == expr.IntegerValue(1), v)
			is.True(t, v.Null() || v.Type() == b.Type(), "the type of the bound expression")
		})
	}

	t.Run("should allocate nothing", func(t *testing.T) {
		e, _, err := parseHaving("a = 5 or a = 1 and b in (3, 2)")
		is.NotError(t, err)
		x, err := expr.Check(e, resolve)
		is.NotError(t, err)
		b, err := x.Bind(nil, maxLength, expr.Env{})
		is.NotError(t, err)
		r := ints(1, 2)
		is.Equal(t, 0.0, testing.AllocsPerRun(100, func() { _, _ = b.Eval(r) }))
	})
}

// listSet is the values of a subquery of IN, for the tests.
type listSet struct {
	typ    expr.Type
	values []expr.Value
	null   bool
	err    error
	opened *int
	// arithmetic is set where the values are NULL of arithmetic.
	arithmetic bool
}

func (s listSet) Type() expr.Type { return s.typ }

func (s listSet) Arithmetic() bool { return s.arithmetic }

func (s listSet) Open() error {
	if s.opened != nil {
		*s.opened++
	}
	return s.err
}

func (s listSet) Find(v expr.Value) (found, null, empty bool, err error) {
	return slices.Contains(s.values, v), s.null, len(s.values) == 0 && !s.null, nil
}

// IN and NOT IN of a subquery give what IN of a list of its values gives, which SQLite computes for the
// oracle, and of no value 0 and 1, also for NULL.
func TestBound_Eval_inSubquery(t *testing.T) {
	ints := func(vs ...int64) listSet {
		s := listSet{typ: expr.TypeInteger}
		for _, v := range vs {
			s.values = append(s.values, expr.IntegerValue(v))
		}
		return s
	}
	withNull := func(s listSet) listSet { s.null = true; return s }
	allNull := listSet{typ: expr.TypeNull, null: true}
	one, nullA := row(integer(1), integer(2), float(0), float(0)), row(null(), integer(2), float(0), float(0))
	of := func(set listSet) func(int) (expr.Set, error) {
		return func(int) (expr.Set, error) { return set, nil }
	}
	bind := func(t *testing.T, src string, set func(int) (expr.Set, error)) (expr.Bound, string, error) {
		t.Helper()
		e, full, err := parseHaving(src)
		is.NotError(t, err)
		x, err := expr.Check(e, resolve)
		is.NotError(t, err)
		b, err := x.Bind(nil, maxLength, expr.Env{Set: set})
		return b, full, err
	}

	o := newOracle(t)
	for _, test := range []struct {
		name, left string
		set        listSet
		// list are the values of the set as SQL writes them.
		list string
		row  []*s4qlpb.Value
	}{
		{"should find a value", "a", ints(5, 1), "5, 1", one},
		{"should not find a value", "a", ints(5, 6), "5, 6", one},
		{"should find a value beside a NULL", "a", withNull(ints(1)), "1, null", one},
		{"should be NULL for a value that is not found beside a NULL", "a", withNull(ints(5)), "5, null", one},
		{"should be NULL for NULL", "a", ints(5, 1), "5, 1", nullA},
		{"should be NULL for NULL beside a NULL", "a", withNull(ints(5)), "5, null", nullA},
		{"should be NULL beside NULL alone", "a", allNull, "null", one},
		{"should be 0 or 1 of no value", "a", ints(), "", one},
		{"should be 0 or 1 of no value also for NULL", "a", ints(), "", nullA},
		{"should compute the left side", "a + b", ints(3), "3", one},
	} {
		t.Run(test.name, func(t *testing.T) {
			for _, op := range []string{" in ", " not in "} {
				b, _, err := bind(t, test.left+op+"(select k from t)", of(test.set))
				is.NotError(t, err)
				is.Equal(t, expr.TypeInteger, b.Type())
				v, err := b.Eval(test.row)
				is.NotError(t, err)
				want, err := o.value(test.left+op+"("+test.list+")", test.row, nil, maxLength)
				is.NotError(t, err)
				is.Equal(t, want, v, op)
			}
		})
	}

	t.Run("should open the values before it computes the left side, and give their error", func(t *testing.T) {
		opened, failed := 0, errors.New("the subquery fails")
		b, _, err := bind(t, "1 / (a - 1) in (select k from t)", of(listSet{typ: expr.TypeInteger, err: failed, opened: &opened}))
		is.NotError(t, err)
		_, err = b.Eval(one)
		is.Error(t, failed, err)
		b, _, err = bind(t, "1 / (a - 1) in (select k from t)", of(listSet{typ: expr.TypeInteger, opened: &opened}))
		is.NotError(t, err)
		_, err = b.Eval(one)
		is.Error(t, expr.ErrDivisionByZero, err)
		is.Equal(t, 2, opened)
	})

	t.Run("should not open the values that an OR does not reach", func(t *testing.T) {
		opened := 0
		b, _, err := bind(t, "a = 1 or a in (select k from t)", of(listSet{typ: expr.TypeInteger, opened: &opened}))
		is.NotError(t, err)
		v, err := b.Eval(one)
		is.NotError(t, err)
		is.Equal(t, expr.IntegerValue(1), v)
		is.Equal(t, 0, opened)
	})

	t.Run("should refuse values of another sort at IN, and take those that are all NULL", func(t *testing.T) {
		_, full, err := bind(t, "a in (select s from t)", of(listSet{typ: expr.TypeText}))
		var refused *stmt.NotSupportedError
		is.True(t, errors.As(err, &refused), "a *stmt.NotSupportedError")
		is.Equal(t, "an integer compared with text", refused.What)
		is.Equal(t, strings.Index(full, "a in"), refused.Offset)
		_, _, err = bind(t, "a in (select null from t)", of(allNull))
		is.NotError(t, err)
		sum := of(listSet{typ: expr.TypeNull, null: true, arithmetic: true})
		_, _, err = bind(t, "a in (select ? + 1 from t)", sum)
		is.NotError(t, err)
		_, _, err = bind(t, "lower('x') in (select ? + 1 from t)", sum)
		is.True(t, errors.As(err, &refused), "a *stmt.NotSupportedError")
		is.Equal(t, "text compared with arithmetic of NULL", refused.What)
	})

	t.Run("should give the error of the values that cannot be bound, and an internal one without any", func(t *testing.T) {
		refused := errors.New("the subquery is refused")
		_, _, err := bind(t, "a in (select k from t)", func(number int) (expr.Set, error) {
			is.Equal(t, 1, number)
			return nil, refused
		})
		is.Error(t, refused, err)
		_, _, err = bind(t, "a in (select k from t)", nil)
		is.Equal(t, "s4ql: internal error: IN of a subquery without its values", err.Error())
	})
}

func TestCheck_or(t *testing.T) {
	t.Run("should refuse operands of two types in a side as outside it, before any value is computed", func(t *testing.T) {
		e, full, err := parseHaving("a = 1 or b = 2 and s = a")
		is.NotError(t, err)
		_, err = expr.Check(e, resolve)
		var ns *stmt.NotSupportedError
		is.True(t, errors.As(err, &ns), err)
		is.Equal(t, "text compared with an integer", ns.What)
		is.Equal(t, strings.Index(full, "s = a"), ns.Offset)
	})

	t.Run("should have the type null only where every side is NULL for every row", func(t *testing.T) {
		for src, want := range map[string]expr.Type{
			"a = null or b = null":              expr.TypeNull,
			"a = null or b = 1":                 expr.TypeInteger,
			"a = null and b = null or a = null": expr.TypeNull,
			"a = null and b = 1 or a = null":    expr.TypeInteger,
		} {
			e, _, err := parseHaving(src)
			is.NotError(t, err, src)
			x, err := expr.Check(e, resolve)
			is.NotError(t, err, src)
			got, ok := x.Type()
			is.True(t, ok, src)
			is.Equal(t, want, got, src)
		}
	})

	t.Run("should give an internal error for an OR or an operand that the pass does not give", func(t *testing.T) {
		column := stmt.Expression{Kind: stmt.ExprColumn, Column: stmt.Name{Value: "a"}}
		is0 := stmt.Expression{Kind: stmt.ExprIsNull, Operator: stmt.OpIsNull, Operands: []stmt.Expression{column}}
		for _, c := range []struct {
			e    stmt.Expression
			want string
		}{
			{stmt.Expression{Kind: stmt.ExprOr, Operands: []stmt.Expression{is0}}, "OR with 1 operands at the root"},
			{stmt.Expression{Kind: stmt.ExprOr, Operands: []stmt.Expression{is0, column}}, "a column as a condition"},
			{stmt.Expression{Kind: stmt.ExprOr, Operands: []stmt.Expression{is0, {Kind: stmt.ExprParameter, Parameter: 1}}}, "a parameter as a condition"},
			{stmt.Expression{Kind: stmt.ExprOr, Operands: []stmt.Expression{is0, {Kind: stmt.ExprValue, Value: stmt.Integer(1)}}}, "a literal as a condition"},
			{stmt.Expression{Kind: stmt.ExprOr, Operands: []stmt.Expression{is0, {Kind: stmt.ExprAdd, Operands: []stmt.Expression{column, column}}}}, "+ as a condition"},
			{stmt.Expression{Kind: stmt.ExprNegate, Operands: []stmt.Expression{{Kind: stmt.ExprOr, Operands: []stmt.Expression{is0, is0}}}}, "OR with 2 operands in arithmetic"},
		} {
			_, err := expr.Check(c.e, resolve)
			is.True(t, errors.Is(err, expr.ErrInternal), err)
			is.Equal(t, "s4ql: internal error: "+c.want, err.Error())
		}
	})
}

// nodeAt the span in e: the node of e or of its operands with that span, and whether one has it.
func nodeAt(e stmt.Expression, span stmt.Span) (stmt.Expression, bool) {
	if e.Span == span {
		return e, true
	}
	for _, o := range e.Operands {
		if n, ok := nodeAt(o, span); ok {
			return n, true
		}
	}
	return stmt.Expression{}, false
}

// offsetAt of at in src within [prefix] + src: the sole appearance of at in src when occurrence
// is 0, or its 1-based occurrence-th appearance otherwise.
func offsetAt(t testing.TB, src, at string, occurrence int) int {
	t.Helper()
	is.True(t, at != "", "empty at")
	if occurrence == 0 {
		is.Equal(t, 1, strings.Count(src, at), fmt.Sprintf("%q in %q", at, src))
		return len(prefix) + strings.Index(src, at)
	}
	is.True(t, occurrence > 0, fmt.Sprintf("occurrence %v must be positive", occurrence))
	pos := 0
	for i := range occurrence {
		idx := strings.Index(src[pos:], at)
		is.True(t, idx >= 0, fmt.Sprintf("occurrence %v of %q in %q", i+1, at, src))
		pos += idx
		if i+1 < occurrence {
			pos += len(at)
		}
	}
	return len(prefix) + pos
}

// The facts of SQLite 3.55.0 for the refusals of text and blobs, which SQLite computes as numbers,
// measured through the binding, and s4ql's refusal of each.
func TestCheck(t *testing.T) {
	tests := []struct {
		name   string
		src    string
		args   []*s4qlpb.Value
		sqlite expr.Value
		// what is refused, at the text of at in src (its occurrence-th 1-based appearance, or its
		// sole appearance when occurrence is 0); at check if atCheck, and when the arguments are
		// bound otherwise.
		what       string
		at         string
		occurrence int
		atCheck    bool
	}{
		{name: "should refuse a TEXT column, which SQLite reads as a number", src: "s + 1", sqlite: expr.IntegerValue(5),
			what: "column of type TEXT in arithmetic", at: "s", atCheck: true},
		{name: "should refuse a BLOB column, which SQLite reads as a number", src: "2 * x", sqlite: expr.IntegerValue(10),
			what: "column of type BLOB in arithmetic", at: "x", atCheck: true},
		{name: "should refuse the first of two such columns", src: "a + x - s", sqlite: expr.IntegerValue(2),
			what: "column of type BLOB in arithmetic", at: "x", atCheck: true},
		{name: "should refuse the first of two columns of the same name", src: "s + s", sqlite: expr.IntegerValue(8),
			what: "column of type TEXT in arithmetic", at: "s", occurrence: 1, atCheck: true},
		{name: "should refuse a text argument, which SQLite reads as a number", src: "a + ?", args: []*s4qlpb.Value{text("2.5")}, sqlite: expr.RealValue(3.5),
			what: "argument 1 in arithmetic, which is text", at: "?"},
		{name: "should refuse a blob argument", src: "? - ? * a", args: []*s4qlpb.Value{integer(1), blob([]byte("3"))}, sqlite: expr.IntegerValue(-2),
			what: "argument 2 in arithmetic, which is a blob", at: "?", occurrence: 2},
		{name: "should refuse a column before an argument", src: "? + s", args: []*s4qlpb.Value{text("1")}, sqlite: expr.IntegerValue(5),
			what: "column of type TEXT in arithmetic", at: "s", atCheck: true},

		{name: "should refuse an INT column in a concatenation, which SQLite writes as text", src: "a || 'x'", sqlite: expr.TextValue("1x"),
			what: "column of type INT in a concatenation", at: "a", atCheck: true},
		{name: "should refuse a BLOB column in a concatenation, which SQLite reads as text", src: "s || x", sqlite: expr.TextValue("45"),
			what: "column of type BLOB in a concatenation", at: "x", atCheck: true},
		{name: "should refuse a REAL column as the argument of lower, which SQLite writes as text", src: "lower(c)", sqlite: expr.TextValue("0.0"),
			what: "column of type REAL in a call of lower", at: "c", atCheck: true},
		{name: "should refuse a BLOB column as the argument of lower, which SQLite reads as text", src: "lower(x)", sqlite: expr.TextValue("5"),
			what: "column of type BLOB in a call of lower", at: "x", atCheck: true},
		{name: "should refuse an INTEGER column as the argument of hex, which SQLite writes as text first", src: "hex(b)", sqlite: expr.TextValue("30"),
			what: "column of type INTEGER in a call of hex", at: "b", atCheck: true},
		{name: "should refuse the first such column in the order of the text, inside a call", src: "hex(lower(s || a) || c)", sqlite: expr.TextValue("3431302E30"),
			what: "column of type INT in a concatenation", at: "a", atCheck: true},
		{name: "should refuse an integer argument in a concatenation", src: "? || s", args: []*s4qlpb.Value{integer(7)}, sqlite: expr.TextValue("74"),
			what: "argument 1 in a concatenation, which is an integer", at: "?"},
		{name: "should refuse a real argument in a concatenation", src: "s || ?", args: []*s4qlpb.Value{float(2.5)}, sqlite: expr.TextValue("42.5"),
			what: "argument 1 in a concatenation, which is a real", at: "?"},
		{name: "should refuse a blob argument in a concatenation", src: "s || ?", args: []*s4qlpb.Value{blob([]byte("ab"))}, sqlite: expr.TextValue("4ab"),
			what: "argument 1 in a concatenation, which is a blob", at: "?"},
		{name: "should refuse a blob argument of lower", src: "lower(?)", args: []*s4qlpb.Value{blob([]byte("AB"))}, sqlite: expr.TextValue("ab"),
			what: "argument 1 in a call of lower, which is a blob", at: "?"},
		{name: "should refuse an integer argument of lower", src: "lower(?)", args: []*s4qlpb.Value{integer(-3)}, sqlite: expr.TextValue("-3"),
			what: "argument 1 in a call of lower, which is an integer", at: "?"},
		{name: "should refuse a real argument of hex, which SQLite writes as text first", src: "hex(?)", args: []*s4qlpb.Value{float(1.5)}, sqlite: expr.TextValue("312E35"),
			what: "argument 1 in a call of hex, which is a real", at: "?"},
		{name: "should refuse an integer argument of hex", src: "hex(?)", args: []*s4qlpb.Value{integer(10)}, sqlite: expr.TextValue("3130"),
			what: "argument 1 in a call of hex, which is an integer", at: "?"},
		{name: "should refuse the first of two arguments, the second of which is taken", src: "? || lower(?)", args: []*s4qlpb.Value{integer(1), text("A")}, sqlite: expr.TextValue("1a"),
			what: "argument 1 in a concatenation, which is an integer", at: "?", occurrence: 1},
		{name: "should refuse the second of two arguments, the first of which is taken", src: "? || lower(?)", args: []*s4qlpb.Value{text("a"), integer(1)}, sqlite: expr.TextValue("a1"),
			what: "argument 2 in a call of lower, which is an integer", at: "?", occurrence: 2},

		{name: "should refuse a REAL column as the length of randomblob, whose integer part SQLite takes", src: "randomblob(c)", sqlite: fixed(1),
			what: "column of type REAL as the length of randomblob", at: "c", atCheck: true},
		{name: "should refuse a TEXT column as the length of randomblob, which SQLite reads as a number", src: "hex(randomblob(s))", sqlite: expr.TextValue(fixedHex(4)),
			what: "column of type TEXT as the length of randomblob", at: "s", atCheck: true},
		{name: "should refuse a BLOB column as the length of randomblob, which SQLite reads as a number", src: "randomblob(x)", sqlite: fixed(5),
			what: "column of type BLOB as the length of randomblob", at: "x", atCheck: true},
		{name: "should refuse arithmetic of a real as the length of randomblob", src: "randomblob(a + c)", sqlite: fixed(1),
			what: "real as the length of randomblob", at: "a", occurrence: 2, atCheck: true},
		{name: "should refuse a real argument as the length of randomblob", src: "randomblob(?)", args: []*s4qlpb.Value{float(2.5)}, sqlite: fixed(2),
			what: "argument 1 as the length of randomblob, which is a real", at: "?"},
		{name: "should refuse a text argument as the length of randomblob", src: "randomblob(?)", args: []*s4qlpb.Value{text("16")}, sqlite: fixed(16),
			what: "argument 1 as the length of randomblob, which is text", at: "?"},
		{name: "should refuse a blob argument as the length of randomblob", src: "randomblob(?)", args: []*s4qlpb.Value{blob([]byte("3"))}, sqlite: fixed(3),
			what: "argument 1 as the length of randomblob, which is a blob", at: "?"},
		{name: "should refuse arithmetic of a real argument as the length of randomblob, when it is bound", src: "randomblob(? + 1)", args: []*s4qlpb.Value{float(1.5)}, sqlite: fixed(2),
			what: "real as the length of randomblob", at: "?"},
		{name: "should refuse a text argument in the arithmetic of the length before the real of the whole", src: "randomblob(? + c)", args: []*s4qlpb.Value{text("2")}, sqlite: fixed(2),
			what: "argument 1 in arithmetic, which is text", at: "?"},
	}
	o := newOracle(t)
	r := row(integer(1), integer(0), float(0), float(0))
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			e, full, err := parse(test.src)
			is.NotError(t, err)
			sqliteValue, err := o.value(full[e.Span.Start:e.Span.End], r, test.args, maxLength)
			is.NotError(t, err)
			is.Equal(t, test.sqlite, sqliteValue, "SQLite's value")

			x, err := expr.Check(e, resolve)
			if !test.atCheck {
				is.NotError(t, err)
				_, err = x.Bind(test.args, maxLength, expr.Env{})
			}
			var ns *stmt.NotSupportedError
			is.True(t, errors.As(err, &ns), "a *stmt.NotSupportedError")
			is.True(t, errors.Is(err, stmt.ErrNotSupported))
			is.Equal(t, test.what, ns.What)
			is.Equal(t, offsetAt(t, test.src, test.at, test.occurrence), ns.Offset)
		})
	}

	t.Run("should give the error of resolve inside a call before a refusal of the type of another column", func(t *testing.T) {
		e, _, err := parse("lower(a) || hex(zz)")
		is.NotError(t, err)
		_, err = expr.Check(e, resolve)
		is.Error(t, errNoSuchColumn, err)
	})

	t.Run("should give the error of resolve before a refusal of the type of another column", func(t *testing.T) {
		e, _, err := parse("s + zz")
		is.NotError(t, err)
		_, err = expr.Check(e, resolve)
		is.Error(t, errNoSuchColumn, err)
	})

	t.Run("should give the first error of resolve in the order of the text", func(t *testing.T) {
		e, _, err := parse("(a + yy) * zz")
		is.NotError(t, err)
		var names []string
		_, err = expr.Check(e, func(n stmt.Name) (expr.Column, error) {
			names = append(names, n.Value)
			if n.Value == "a" {
				return expr.Column{Position: 0, Type: s4qlpb.Type_TYPE_INT}, nil
			}
			return expr.Column{}, errors.New("no such column: " + n.Value)
		})
		is.Equal(t, "no such column: yy", err.Error())
		is.EqualSlice(t, []string{"a", "yy"}, names)
	})

	t.Run("should resolve a name in any case and in double quotes", func(t *testing.T) {
		e, _, err := parse(`A * "c"`)
		is.NotError(t, err)
		x, err := expr.Check(e, resolve)
		is.NotError(t, err)
		b, err := x.Bind(nil, maxLength, expr.Env{})
		is.NotError(t, err)
		v, err := b.Eval(row(integer(3), integer(0), float(0.5), float(0)))
		is.NotError(t, err)
		is.Equal(t, expr.RealValue(1.5), v)
	})

	t.Run("should give an internal error that names the fault for a tree that the pass never gives", func(t *testing.T) {
		compared := stmt.Expression{Kind: stmt.ExprCompare, Operator: stmt.OpEqual, Operands: []stmt.Expression{
			{Kind: stmt.ExprValue, Value: stmt.Integer(1)}, {Kind: stmt.ExprValue, Value: stmt.Integer(1)}}}
		column := stmt.Expression{Kind: stmt.ExprColumn, Column: stmt.Name{Value: "a"}}
		text := stmt.Expression{Kind: stmt.ExprValue, Value: stmt.Text("a")}
		for _, c := range []struct {
			e    stmt.Expression
			want string
		}{
			{stmt.Expression{}, "an expression of kind 0"},
			{stmt.Expression{Kind: stmt.ExprValue, Value: stmt.Text("1")}, "a literal of stmt.Text in arithmetic"},
			{stmt.Expression{Kind: stmt.ExprValue, Value: stmt.Null{}}, "a literal of stmt.Null in arithmetic"},
			{stmt.Expression{Kind: stmt.ExprParameter}, "a parameter numbered 0"},
			{stmt.Expression{Kind: stmt.ExprAdd, Operands: []stmt.Expression{column}}, "+ with 1 operands"},
			{stmt.Expression{Kind: stmt.ExprNegate, Operands: []stmt.Expression{column, column}}, "- with 2 operands"},
			{stmt.Expression{Kind: stmt.ExprNegate}, "- with 0 operands"},
			{stmt.Expression{Kind: stmt.ExpressionKind(99)}, "an expression of kind 99"},
			{stmt.Expression{Kind: stmt.ExprConcat, Operands: []stmt.Expression{column}}, "|| with 1 operands"},
			{stmt.Expression{Kind: stmt.ExprCall, Operands: []stmt.Expression{column}}, "a call of function 0 with 1 operands"},
			{stmt.Expression{Kind: stmt.ExprCall, Function: stmt.FuncLower}, "a call of function 1 with 0 operands"},
			{stmt.Expression{Kind: stmt.ExprConcat, Operands: []stmt.Expression{{Kind: stmt.ExprAdd, Operands: []stmt.Expression{column, column}}, text}}, "+ in a concatenation"},
			{stmt.Expression{Kind: stmt.ExprNegate, Operands: []stmt.Expression{{Kind: stmt.ExprConcat, Operands: []stmt.Expression{text, text}}}}, "|| in arithmetic"},
			{stmt.Expression{Kind: stmt.ExprAdd, Operands: []stmt.Expression{column, {Kind: stmt.ExprCall, Function: stmt.FuncHex, Operands: []stmt.Expression{text}}}}, "hex in arithmetic"},
			{stmt.Expression{Kind: stmt.ExprCall, Function: stmt.FuncLower, Operands: []stmt.Expression{{Kind: stmt.ExprNegate, Operands: []stmt.Expression{column}}}}, "- in a call of lower"},
			{stmt.Expression{Kind: stmt.ExprCall, Function: stmt.FuncLower, Operands: []stmt.Expression{{Kind: stmt.ExprValue, Value: stmt.Integer(1)}}}, "a literal of stmt.Integer in a call of lower"},
			{stmt.Expression{Kind: stmt.ExprCall, Function: stmt.FuncLower, Operands: []stmt.Expression{{Kind: stmt.ExprValue, Value: stmt.Blob("a")}}}, "a literal of stmt.Blob in a call of lower"},
			{stmt.Expression{Kind: stmt.ExprCall, Function: stmt.FuncHex, Operands: []stmt.Expression{{Kind: stmt.ExprValue, Value: stmt.Null{}}}}, "a literal of stmt.Null in a call of hex"},
			{stmt.Expression{Kind: stmt.ExprCall, Function: stmt.FuncHex, Operands: []stmt.Expression{{Kind: stmt.ExprValue, Value: stmt.Real(1)}}}, "a literal of stmt.Real in a call of hex"},
			{stmt.Expression{Kind: stmt.ExprConcat, Operands: []stmt.Expression{text, {Kind: stmt.ExprValue, Value: stmt.Blob("a")}}}, "a literal of stmt.Blob in a concatenation"},
			{stmt.Expression{Kind: stmt.ExprValue, Value: stmt.Blob("a")}, "a literal of stmt.Blob in arithmetic"},
			{stmt.Expression{Kind: stmt.ExprCompare, Operator: stmt.OpLess, Operands: []stmt.Expression{column}}, "comparison with 1 operands"},
			{stmt.Expression{Kind: stmt.ExprCompare, Operator: stmt.OpIsNull, Operands: []stmt.Expression{column, column}}, "comparison of the operator 7 at the root"},
			{stmt.Expression{Kind: stmt.ExprIsNull, Operator: stmt.OpEqual, Operands: []stmt.Expression{column}}, "IS NULL of the operator 1 at the root"},
			{stmt.Expression{Kind: stmt.ExprIsNull, Operator: stmt.OpIsNull, Operands: []stmt.Expression{column, column}}, "IS NULL with 2 operands"},
			{stmt.Expression{Kind: stmt.ExprNegate, Operands: []stmt.Expression{{Kind: stmt.ExprIsNull, Operator: stmt.OpIsNull, Operands: []stmt.Expression{column}}}},
				"IS NULL of the operator 7 in arithmetic"},
			{stmt.Expression{Kind: stmt.ExprNegate, Operands: []stmt.Expression{{Kind: stmt.ExprIn, Operator: stmt.OpIn, Operands: []stmt.Expression{column, column}}}},
				"IN of the operator 10 with 2 operands in arithmetic"},
			{stmt.Expression{Kind: stmt.ExprNegate, Operands: []stmt.Expression{{Kind: stmt.ExprLike, Operator: stmt.OpLike, Operands: []stmt.Expression{text, text}}}},
				"LIKE of the operator 13 with 2 operands in arithmetic"},
			{stmt.Expression{Kind: stmt.ExprCompare, Operator: stmt.OpEqual, Operands: []stmt.Expression{column,
				{Kind: stmt.ExprCompare, Operator: stmt.OpEqual, Operands: []stmt.Expression{column, column}}}}, "comparison of the operator 1 in a comparison"},
			{stmt.Expression{Kind: stmt.ExprAdd, Operands: []stmt.Expression{column, {Kind: stmt.ExprValue, Value: stmt.Null{}}}}, "a literal of stmt.Null in arithmetic"},
			{stmt.Expression{Kind: stmt.ExprExists, Subquery: 1}, "an expression of kind 14"},
			{stmt.Expression{Kind: stmt.ExprCall, Function: stmt.FuncDate, Operands: []stmt.Expression{column}}, "a call of function 5 with 1 operands"},
			{stmt.Expression{Kind: stmt.ExprCall, Function: stmt.Function(99), Operands: []stmt.Expression{column}}, "a call of function 99 with 1 operands"},
			{stmt.Expression{Kind: stmt.ExprCall, Function: stmt.Function(99)}, "a call of function 99 with 0 operands"},
			{stmt.Expression{Kind: stmt.ExprCall, Function: stmt.FuncCoalesce, Operands: []stmt.Expression{column}}, "coalesce with 1 operands"},
			{stmt.Expression{Kind: stmt.ExprCall, Function: stmt.FuncIfnull, Operands: []stmt.Expression{column, column, column}}, "ifnull with 3 operands"},
			{stmt.Expression{Kind: stmt.ExprCall, Function: stmt.FuncIif, Operands: []stmt.Expression{column, column}}, "a column as a condition"},
			{stmt.Expression{Kind: stmt.ExprMatch, Operands: []stmt.Expression{column, column}}, "CASE with 2 operands"},
			{stmt.Expression{Kind: stmt.ExprCall, Function: stmt.FuncCoalesce, Operands: []stmt.Expression{compared, column}}, "comparison of the operator 1 at the root"},
			{stmt.Expression{Kind: stmt.ExprCall, Function: stmt.FuncRandomblob, Operands: []stmt.Expression{{Kind: stmt.ExprValue, Value: stmt.Text("1")}}},
				"a literal of stmt.Text as the length of randomblob"},
			{stmt.Expression{Kind: stmt.ExprCall, Function: stmt.FuncRandomblob, Operands: []stmt.Expression{{Kind: stmt.ExprValue, Value: stmt.Real(2)}}},
				"a literal of stmt.Real as the length of randomblob"},
			{stmt.Expression{Kind: stmt.ExprCall, Function: stmt.FuncRandomblob, Operands: []stmt.Expression{{Kind: stmt.ExprCall, Function: stmt.FuncLower, Operands: []stmt.Expression{text}}}},
				"lower as the length of randomblob"},
			{stmt.Expression{Kind: stmt.ExprAdd, Operands: []stmt.Expression{column, {Kind: stmt.ExprCall, Function: stmt.FuncRandomblob, Operands: []stmt.Expression{column}}}},
				"randomblob in arithmetic"},
			{stmt.Expression{Kind: stmt.ExprConcat, Operands: []stmt.Expression{text, {Kind: stmt.ExprCall, Function: stmt.FuncRandomblob, Operands: []stmt.Expression{column}}}},
				"randomblob in a concatenation"},
			{stmt.Expression{Kind: stmt.ExprCall, Function: stmt.FuncLower, Operands: []stmt.Expression{{Kind: stmt.ExprCall, Function: stmt.FuncRandomblob, Operands: []stmt.Expression{column}}}},
				"randomblob in a call of lower"},
		} {
			_, err := expr.Check(c.e, resolve)
			is.True(t, errors.Is(err, expr.ErrInternal), err)
			is.Equal(t, "s4ql: internal error: "+c.want, err.Error())
		}
	})

	t.Run("should take an integer literal below 1 as the length of randomblob, which the pass refuses, and fail with the error of the length when it computes it, without a draw", func(t *testing.T) {
		for _, n := range []int64{0, -1, math.MinInt64} {
			e := stmt.Expression{Kind: stmt.ExprCall, Function: stmt.FuncRandomblob, Operands: []stmt.Expression{{Kind: stmt.ExprValue, Value: stmt.Integer(n)}}}
			x, err := expr.Check(e, resolve)
			is.NotError(t, err)
			d := &drawn{}
			b, err := x.Bind(nil, maxLength, expr.Env{Random: d.random})
			is.NotError(t, err)
			_, err = b.Eval(nil)
			is.True(t, errors.Is(err, expr.ErrRandomLength), err)
			is.Equal(t, 0, len(d.lengths))
		}
	})

	t.Run("should give an internal error that names the fault for a column of no type or at no position", func(t *testing.T) {
		e, _, err := parse("a + 1")
		is.NotError(t, err)
		for _, c := range []struct {
			column expr.Column
			want   string
		}{
			{expr.Column{Position: 0}, "a column of type TYPE_UNSPECIFIED"},
			{expr.Column{Position: -1, Type: s4qlpb.Type_TYPE_INT}, "a column at position -1"},
		} {
			_, err := expr.Check(e, func(stmt.Name) (expr.Column, error) { return c.column, nil })
			is.True(t, errors.Is(err, expr.ErrInternal), err)
			is.Equal(t, "s4ql: internal error: "+c.want, err.Error())
		}
	})
}

func TestProgram_Type(t *testing.T) {
	tests := []struct {
		name string
		src  string
		// typ is the type of the program, 0 if it depends on the arguments, and bound the type with
		// args.
		typ   expr.Type
		args  []*s4qlpb.Value
		bound expr.Type
	}{
		{name: "should give an integer for integer columns and literals", src: "a * (b - 3) / -a", typ: expr.TypeInteger, bound: expr.TypeInteger},
		{name: "should give a real for a real column", src: "a + c", typ: expr.TypeReal, bound: expr.TypeReal},
		{name: "should give a real for a real literal", src: "1.0 * a", typ: expr.TypeReal, bound: expr.TypeReal},
		{name: "should give the type of the operand for a negation", src: "-c", typ: expr.TypeReal, bound: expr.TypeReal},
		{name: "should give the type of a column alone", src: "b", typ: expr.TypeInteger, bound: expr.TypeInteger},
		{name: "should give text for a TEXT column alone", src: "s", typ: expr.TypeText, bound: expr.TypeText},
		{name: "should give a blob for a BLOB column alone", src: "x", typ: expr.TypeBlob, bound: expr.TypeBlob},
		{name: "should give text for a concatenation", src: "s || 'a'", typ: expr.TypeText, bound: expr.TypeText},
		{name: "should give text for lower", src: "lower(s)", typ: expr.TypeText, bound: expr.TypeText},
		{name: "should give text for hex of a blob", src: "hex(x)", typ: expr.TypeText, bound: expr.TypeText},
		{name: "should give text for a concatenation with a text argument", src: "? || s", args: []*s4qlpb.Value{text("a")}, bound: expr.TypeText},
		{name: "should give NULL for a concatenation with a NULL argument", src: "s || ?", args: []*s4qlpb.Value{null()}, bound: expr.TypeNull},
		{name: "should give NULL for lower of a NULL argument", src: "lower(?)", args: []*s4qlpb.Value{null()}, bound: expr.TypeNull},
		{name: "should give text for hex of a NULL argument, which is the empty text", src: "hex(?)", args: []*s4qlpb.Value{null()}, bound: expr.TypeText},
		{name: "should give text for hex of a blob argument", src: "hex(?)", args: []*s4qlpb.Value{blob([]byte{1})}, bound: expr.TypeText},
		{name: "should give text for hex of lower of a NULL argument", src: "hex(lower(? || s))", args: []*s4qlpb.Value{null()}, bound: expr.TypeText},
		{name: "should give the type of an integer argument when it is bound", src: "a + ?", args: []*s4qlpb.Value{integer(1)}, bound: expr.TypeInteger},
		{name: "should give the type of a real argument when it is bound", src: "a + ?", args: []*s4qlpb.Value{float(1)}, bound: expr.TypeReal},
		{name: "should give NULL for a NULL argument", src: "a + -?", args: []*s4qlpb.Value{null()}, bound: expr.TypeNull},
		{name: "should give NULL for a NULL argument beside a real", src: "(c + ?) * 2.5", args: []*s4qlpb.Value{null()}, bound: expr.TypeNull},
		{name: "should give a real for one of two arguments that is a real", src: "? * ?", args: []*s4qlpb.Value{integer(1), float(2)}, bound: expr.TypeReal},
		{name: "should give a blob for randomblob", src: "randomblob(a)", typ: expr.TypeBlob, bound: expr.TypeBlob},
		{name: "should give a blob for randomblob of a NULL argument, which it never gives NULL for", src: "randomblob(-?)", args: []*s4qlpb.Value{null()}, bound: expr.TypeBlob},
		{name: "should give an integer for coalesce of integers and NULL", src: "coalesce(a, null, 1)", typ: expr.TypeInteger, bound: expr.TypeInteger},
		{name: "should give a number for coalesce of an integer and a real", src: "coalesce(a, 1.5)", typ: expr.TypeNumber, bound: expr.TypeNumber},
		{name: "should give several types for a CASE of a text and an integer", src: "case when a = 1 then s else a end", typ: expr.TypeMixed, bound: expr.TypeMixed},
		{name: "should give a number for arithmetic of an integer and a number", src: "a + coalesce(a, 1.5)", typ: expr.TypeNumber, bound: expr.TypeNumber},
		{name: "should give a real for arithmetic of a real and a number", src: "coalesce(a, 1.5) * c", typ: expr.TypeReal, bound: expr.TypeReal},
		{name: "should give the type of the first argument for nullif", src: "nullif(c, null)", typ: expr.TypeReal, bound: expr.TypeReal},
		{name: "should give the type of the other choice beside an argument that is NULL", src: "ifnull(?, x)", args: []*s4qlpb.Value{null()}, bound: expr.TypeBlob},
		{name: "should give NULL for choices that are all NULL", src: "iif(a = 1, ?, null)", args: []*s4qlpb.Value{null()}, bound: expr.TypeNull},
		{name: "should give text for hex of randomblob", src: "hex(randomblob(?))", args: []*s4qlpb.Value{integer(4)}, bound: expr.TypeText},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			e, _, err := parse(test.src)
			is.NotError(t, err)
			x, err := expr.Check(e, resolve)
			is.NotError(t, err)
			typ, ok := x.Type()
			is.Equal(t, test.typ, typ)
			is.Equal(t, test.typ != 0, ok)
			b, err := x.Bind(test.args, maxLength, expr.Env{Random: fixedrandom.Fill})
			is.NotError(t, err)
			is.Equal(t, test.bound, b.Type())
		})
	}
}

func TestCheck_severalTypes(t *testing.T) {
	column := func(typ s4qlpb.Type) func(stmt.Name) (expr.Column, error) {
		return func(stmt.Name) (expr.Column, error) { return expr.Column{Type: typ}, nil }
	}
	t.Run("should read a column of integers and reals as a number", func(t *testing.T) {
		e, _, err := parse("a + 1")
		is.NotError(t, err)
		x, err := expr.Check(e, column(expr.ColumnNumber))
		is.NotError(t, err)
		typ, _ := x.Type()
		is.Equal(t, expr.TypeNumber, typ)
		b, err := x.Bind(nil, maxLength, expr.Env{})
		is.NotError(t, err)
		for _, tc := range []struct {
			value *s4qlpb.Value
			want  expr.Value
		}{{integer(1), expr.IntegerValue(2)}, {float(1.5), expr.RealValue(2.5)}} {
			got, err := b.Eval([]*s4qlpb.Value{tc.value})
			is.NotError(t, err)
			is.Equal(t, tc.want, got)
		}
	})

	t.Run("should read a column of values of several types, and compare and add none of them", func(t *testing.T) {
		e, _, err := parse("coalesce(a, 'none')")
		is.NotError(t, err)
		x, err := expr.Check(e, column(expr.ColumnMixed))
		is.NotError(t, err)
		b, err := x.Bind(nil, maxLength, expr.Env{})
		is.NotError(t, err)
		for _, tc := range []struct {
			value *s4qlpb.Value
			want  expr.Value
		}{{integer(1), expr.IntegerValue(1)}, {text("x"), expr.TextValue("x")}, {null(), expr.TextValue("none")}} {
			got, err := b.Eval([]*s4qlpb.Value{tc.value})
			is.NotError(t, err)
			is.Equal(t, tc.want, got)
		}
		for src, what := range map[string]string{"a + 1": "column of values of several types in arithmetic", "case when a = 'x' then 1 end": "values of several types compared with text"} {
			e, _, err := parse(src)
			is.NotError(t, err)
			_, err = expr.Check(e, column(expr.ColumnMixed))
			var ns *stmt.NotSupportedError
			is.True(t, errors.As(err, &ns), src)
			is.Equal(t, what, ns.What)
		}
	})
}

func TestProgram_Bind(t *testing.T) {
	t.Run("should take the arguments of the whole statement, by the numbers of the parameters", func(t *testing.T) {
		e, _, err := parse("? - ?")
		is.NotError(t, err)
		e.Operands[0].Parameter, e.Operands[1].Parameter = 3, 1
		x, err := expr.Check(e, resolve)
		is.NotError(t, err)
		b, err := x.Bind([]*s4qlpb.Value{integer(10), text("2"), integer(100)}, maxLength, expr.Env{})
		is.NotError(t, err)
		v, err := b.Eval(nil)
		is.NotError(t, err)
		is.Equal(t, expr.IntegerValue(90), v)
	})

	t.Run("should refuse the first of two refused arguments in the order of the text, whatever their kinds", func(t *testing.T) {
		e, full, err := parse("? + ?")
		is.NotError(t, err)
		x, err := expr.Check(e, resolve)
		is.NotError(t, err)
		first := strings.Index(full, "?")
		for _, c := range []struct {
			args []*s4qlpb.Value
			what string
		}{
			{[]*s4qlpb.Value{text("1"), blob([]byte("1"))}, "argument 1 in arithmetic, which is text"},
			{[]*s4qlpb.Value{blob([]byte("1")), text("1")}, "argument 1 in arithmetic, which is a blob"},
		} {
			_, err := x.Bind(c.args, maxLength, expr.Env{})
			var ns *stmt.NotSupportedError
			is.True(t, errors.As(err, &ns), "a *stmt.NotSupportedError")
			is.Equal(t, c.what, ns.What)
			is.Equal(t, first, ns.Offset)
		}
	})

	t.Run("should give an internal error that names the fault for a parameter without an argument, or one of no kind", func(t *testing.T) {
		e, _, err := parse("a + ?")
		is.NotError(t, err)
		x, err := expr.Check(e, resolve)
		is.NotError(t, err)
		for _, c := range []struct {
			args []*s4qlpb.Value
			want string
		}{
			{nil, "parameter 1 of 0 arguments"},
			{[]*s4qlpb.Value{{}}, "argument 1 of no kind"},
		} {
			_, err := x.Bind(c.args, maxLength, expr.Env{})
			is.True(t, errors.Is(err, expr.ErrInternal), err)
			is.Equal(t, "s4ql: internal error: "+c.want, err.Error())
		}
	})

	t.Run("should take an argument that is not finite, whose arithmetic gives an error that the result is not finite or a value", func(t *testing.T) {
		e, full, err := parse("c + ? * d")
		is.NotError(t, err)
		x, err := expr.Check(e, resolve)
		is.NotError(t, err)
		for _, c := range []struct {
			arg, d float64
			at     string
		}{
			{math.NaN(), 1, "? * d"},
			{math.Inf(1), 0, "? * d"},
			{math.Inf(-1), 1, "? * d"},
		} {
			b, err := x.Bind([]*s4qlpb.Value{float(c.arg)}, maxLength, expr.Env{})
			is.NotError(t, err)
			_, err = b.Eval(row(integer(0), integer(0), float(1), float(c.d)))
			var ee *expr.Error
			is.True(t, errors.As(err, &ee), "an *expr.Error")
			is.True(t, errors.Is(err, expr.ErrNotFinite), err)
			is.Equal(t, c.at, full[ee.Span.Start:ee.Span.End])
		}
	})

	t.Run("should give an internal error for a length limit that is not positive", func(t *testing.T) {
		e, _, err := parse("s || 'a'")
		is.NotError(t, err)
		x, err := expr.Check(e, resolve)
		is.NotError(t, err)
		for _, limit := range []int{0, -1} {
			_, err := x.Bind(nil, limit, expr.Env{})
			is.True(t, errors.Is(err, expr.ErrInternal), err)
			is.Equal(t, fmt.Sprint("s4ql: internal error: a length limit of ", limit), err.Error())
		}
	})

	t.Run("should take a length limit from 1 to 29 as 30, as SQLite does", func(t *testing.T) {
		e, _, err := parse("s || 'a'")
		is.NotError(t, err)
		x, err := expr.Check(e, resolve)
		is.NotError(t, err)
		for _, limit := range []int{1, 2, 29, 30} {
			b, err := x.Bind(nil, limit, expr.Env{})
			is.NotError(t, err)
			v, err := b.Eval(textRow(text(strings.Repeat("b", 29)), null(), null(), null()))
			is.NotError(t, err)
			is.Equal(t, expr.TextValue(strings.Repeat("b", 29)+"a"), v)
			_, err = b.Eval(textRow(text(strings.Repeat("b", 30)), null(), null(), null()))
			is.True(t, errors.Is(err, expr.ErrTooLong), err)
		}
	})

	t.Run("should give an internal error for randomblob without random bytes, and not for an expression without it", func(t *testing.T) {
		e, _, err := parse("hex(randomblob(4))")
		is.NotError(t, err)
		x, err := expr.Check(e, resolve)
		is.NotError(t, err)
		_, err = x.Bind(nil, maxLength, expr.Env{Now: time.Now})
		is.True(t, errors.Is(err, expr.ErrInternal), err)
		is.Equal(t, "s4ql: internal error: a call of randomblob without random bytes", err.Error())

		e, _, err = parse("hex(s)")
		is.NotError(t, err)
		x, err = expr.Check(e, resolve)
		is.NotError(t, err)
		_, err = x.Bind(nil, maxLength, expr.Env{})
		is.NotError(t, err)
	})

	t.Run("should give an internal error for the zero Program", func(t *testing.T) {
		_, err := (&expr.Program{}).Bind(nil, maxLength, expr.Env{})
		is.True(t, errors.Is(err, expr.ErrInternal), err)
		is.Equal(t, "s4ql: internal error: a program that is not checked", err.Error())
	})
}

func TestBound_WithRandom(t *testing.T) {
	t.Run("should take the random bytes of the copy alone from the function", func(t *testing.T) {
		e, _, err := parse("hex(randomblob(2))")
		is.NotError(t, err)
		x, err := expr.Check(e, resolve)
		is.NotError(t, err)
		b, err := x.Bind(nil, maxLength, expr.Env{Random: func(p []byte) { p[0] = 1 }})
		is.NotError(t, err)
		v, err := b.WithRandom(func([]byte) {}).Eval(nil)
		is.NotError(t, err)
		is.Equal(t, expr.TextValue("0000"), v)
		v, err = b.Eval(nil)
		is.NotError(t, err)
		is.Equal(t, expr.TextValue("0100"), v)
	})
}

// fixed blob of n bytes, as [fixedrandom.Fill] gives them, and the oracle's randomblob(n).
func fixed(n int) expr.Value {
	b := make([]byte, n)
	fixedrandom.Fill(b)
	return expr.BlobValue(b)
}

// fixedHex of the [fixed] blob of n bytes, in upper-case hexadecimal digits.
func fixedHex(n int) string {
	b, _ := fixed(n).Blob()
	return strings.ToUpper(hex.EncodeToString(b))
}

// drawn are the random bytes of an [expr.Env] that records the length of each draw, and fills it as
// [fixedrandom.Fill] does.
type drawn struct {
	lengths []int
}

func (d *drawn) random(p []byte) {
	d.lengths = append(d.lengths, len(p))
	fixedrandom.Fill(p)
}

func TestBound_Eval_randomblob(t *testing.T) {
	tests := []struct {
		name  string
		src   string
		row   []*s4qlpb.Value
		args  []*s4qlpb.Value
		limit int
		// sqlite is SQLite's value with the fixed randomblob of the oracle, which s4ql gives unless
		// err is its kind, at the text of at; SQLite fails then too where sqlite is the zero Value.
		sqlite expr.Value
		err    error
		at     string
		// draws are the lengths that s4ql draws, in their order.
		draws []int
	}{
		{name: "should give a blob of the length of a literal", src: "randomblob(16)", row: zeros, sqlite: fixed(16), draws: []int{16}},
		{name: "should give a blob of the length of a column", src: "randomblob(a)", row: row(integer(7), null(), null(), null()), sqlite: fixed(7), draws: []int{7}},
		{name: "should give a blob of the length of an argument", src: "randomblob(?)", row: zeros, args: []*s4qlpb.Value{integer(9)}, sqlite: fixed(9), draws: []int{9}},
		{name: "should give a blob of the length of arithmetic", src: "randomblob(-? + b * 2)", row: row(null(), integer(5), null(), null()), args: []*s4qlpb.Value{integer(-1)}, sqlite: fixed(11), draws: []int{11}},
		{name: "should give a blob of one byte", src: "randomblob(1)", row: zeros, sqlite: fixed(1), draws: []int{1}},
		{name: "should give goqite's id", src: "'m_' || lower(hex(randomblob(16)))", row: zeros, sqlite: expr.TextValue("m_" + strings.ToLower(fixedHex(16))), draws: []int{16}},
		{name: "should draw for each call, in the order of the text", src: "hex(randomblob(2)) || hex(randomblob(a))", row: row(integer(3), null(), null(), null()),
			sqlite: expr.TextValue(fixedHex(2) + fixedHex(3)), draws: []int{2, 3}},
		{name: "should give a blob as long as the limit", src: "randomblob(a)", row: row(integer(40), null(), null(), null()), limit: 40, sqlite: fixed(40), draws: []int{40}},
		{name: "should refuse a length of NULL from a column, which SQLite gives one byte for", src: "randomblob(a)", row: row(null(), null(), null(), null()), sqlite: fixed(1),
			err: expr.ErrRandomLength, at: "randomblob(a)"},
		{name: "should refuse a length of NULL from an argument", src: "hex(randomblob(?))", row: zeros, args: []*s4qlpb.Value{null()}, sqlite: expr.TextValue(fixedHex(1)),
			err: expr.ErrRandomLength, at: "randomblob(?)"},
		{name: "should refuse a length of 0", src: "randomblob(a)", row: zeros, sqlite: fixed(1), err: expr.ErrRandomLength, at: "randomblob(a)"},
		{name: "should refuse a negative length", src: "randomblob(-?)", row: zeros, args: []*s4qlpb.Value{integer(3)}, sqlite: fixed(1), err: expr.ErrRandomLength, at: "randomblob(-?)"},
		{name: "should refuse the smallest integer as the length", src: "randomblob(b)", row: row(null(), integer(math.MinInt64), null(), null()), sqlite: fixed(1),
			err: expr.ErrRandomLength, at: "randomblob(b)"},
		{name: "should fail for a length one above the limit, as SQLite does", src: "randomblob(a)", row: row(integer(41), null(), null(), null()), limit: 40,
			err: expr.ErrTooLong, at: "randomblob(a)"},
		{name: "should fail for the largest integer as the length under the largest limit, before it allocates", src: "randomblob(a)",
			row: row(integer(math.MaxInt64), null(), null(), null()), err: expr.ErrTooLong, at: "randomblob(a)"},
		{name: "should fail for a length one above the largest limit, before it allocates", src: "randomblob(a)",
			row: row(integer(1_000_000_001), null(), null(), null()), err: expr.ErrTooLong, at: "randomblob(a)"},
		{name: "should fail for hex of a blob whose hex is longer than the limit, after the draw", src: "hex(randomblob(a))", row: row(integer(20), null(), null(), null()), limit: 40,
			err: expr.ErrTooLong, at: "hex(randomblob(a))", draws: []int{20}},
		{name: "should fail for an overflow in the length before any draw", src: "hex(randomblob(2)) || hex(randomblob(a + 1))", row: row(integer(math.MaxInt64), null(), null(), null()),
			err: expr.ErrOverflow, at: "a + 1", draws: []int{2}},
	}
	o := newOracle(t)
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			limit := test.limit
			if limit == 0 {
				limit = maxLength
			}
			e, full, err := parse(test.src)
			is.NotError(t, err)
			sqliteValue, err := o.value(full[e.Span.Start:e.Span.End], test.row, test.args, limit)
			if test.err != nil && test.sqlite == (expr.Value{}) {
				if test.err == expr.ErrTooLong {
					is.Equal(t, errTooBig, err, "SQLite's error")
				}
			} else {
				is.NotError(t, err)
				is.Equal(t, test.sqlite, sqliteValue, "SQLite's value")
			}

			x, err := expr.Check(e, resolve)
			is.NotError(t, err)
			d := &drawn{}
			b, err := x.Bind(test.args, limit, expr.Env{Random: d.random})
			is.NotError(t, err)
			is.Equal(t, 0, len(d.lengths), "draws of Bind")
			v, err := b.Eval(test.row)
			is.EqualSlice(t, test.draws, d.lengths)
			if test.err == nil {
				is.NotError(t, err)
				is.Equal(t, test.sqlite, v)
				is.Equal(t, b.Type(), v.Type())
				return
			}
			var ee *expr.Error
			is.True(t, errors.As(err, &ee), "an *expr.Error")
			is.True(t, errors.Is(err, test.err), err)
			is.True(t, errors.Is(err, expr.ErrEvaluation))
			is.Equal(t, test.at, full[ee.Span.Start:ee.Span.End])
		})
	}

	t.Run("should draw again at each evaluation, for each row", func(t *testing.T) {
		e, _, err := parse("randomblob(a)")
		is.NotError(t, err)
		x, err := expr.Check(e, resolve)
		is.NotError(t, err)
		d := &drawn{}
		b, err := x.Bind(nil, maxLength, expr.Env{Random: d.random})
		is.NotError(t, err)
		for _, n := range []int64{3, 3, 5} {
			v, err := b.Eval(row(integer(n), null(), null(), null()))
			is.NotError(t, err)
			is.Equal(t, fixed(int(n)), v)
		}
		is.EqualSlice(t, []int{3, 3, 5}, d.lengths)
	})

	t.Run("should give other bytes at each call with the bytes of crypto/rand", func(t *testing.T) {
		e, _, err := parse("hex(randomblob(16)) || hex(randomblob(16))")
		is.NotError(t, err)
		x, err := expr.Check(e, resolve)
		is.NotError(t, err)
		b, err := x.Bind(nil, maxLength, expr.Env{Random: func(p []byte) { _, _ = rand.Read(p) }})
		is.NotError(t, err)
		v, err := b.Eval(zeros)
		is.NotError(t, err)
		w, err := b.Eval(zeros)
		is.NotError(t, err)
		s, _ := v.Text()
		u, _ := w.Text()
		is.Equal(t, 64, len(s))
		is.True(t, s[:32] != s[32:], "two calls")
		is.True(t, s != u, "two evaluations")
	})
}

func TestBound_Eval_faults(t *testing.T) {
	e, _, err := parse("a + c")
	is.NotError(t, err)
	x, err := expr.Check(e, resolve)
	is.NotError(t, err)
	b, err := x.Bind(nil, maxLength, expr.Env{})
	is.NotError(t, err)

	t.Run("should give an internal error that names the fault for a row without the column", func(t *testing.T) {
		_, err := b.Eval([]*s4qlpb.Value{integer(1)})
		is.True(t, errors.Is(err, expr.ErrInternal), err)
		is.Equal(t, "s4ql: internal error: the column at 2 of a row of 1 values", err.Error())
		_, err = b.Eval([]*s4qlpb.Value{integer(1), integer(2)})
		is.Equal(t, "s4ql: internal error: the column at 2 of a row of 2 values", err.Error())
	})

	t.Run("should give an internal error that names the fault for a value of another type than its column", func(t *testing.T) {
		for _, c := range []struct {
			row  []*s4qlpb.Value
			want string
		}{
			{row(float(1), integer(0), float(1), float(0)), "a value of type real in a column of type integer"},
			{row(integer(1), integer(0), integer(1), float(0)), "a value of type integer in a column of type real"},
			{row(text("1"), integer(0), float(1), float(0)), "a value of type text in a column of type integer"},
			{row(&s4qlpb.Value{}, integer(0), float(1), float(0)), "a value of kind not set"},
		} {
			_, err := b.Eval(c.row)
			is.True(t, errors.Is(err, expr.ErrInternal), err)
			is.Equal(t, "s4ql: internal error: "+c.want, err.Error())
		}
	})

	t.Run("should give an internal error that names the fault for a value of another type than its column of text or blob", func(t *testing.T) {
		for _, c := range []struct {
			src  string
			row  []*s4qlpb.Value
			want string
		}{
			{"s || 'a'", textRow(integer(1), null(), null(), null()), "a value of type integer in a column of type text"},
			{"lower(t)", textRow(null(), null(), blob([]byte("a")), null()), "a value of type blob in a column of type text"},
			{"hex(x)", textRow(null(), text("a"), null(), null()), "a value of type text in a column of type blob"},
			{"hex(s)", textRow(&s4qlpb.Value{}, null(), null(), null()), "a value of kind not set"},
			{"hex(s)", []*s4qlpb.Value{integer(0)}, "the column at 4 of a row of 1 values"},
			{"y", textRow(null(), null(), null(), text("a")), "a value of type text in a column of type blob"},
		} {
			e, _, err := parse(c.src)
			is.NotError(t, err)
			x, err := expr.Check(e, resolve)
			is.NotError(t, err)
			b, err := x.Bind(nil, maxLength, expr.Env{})
			is.NotError(t, err)
			_, err = b.Eval(c.row)
			is.True(t, errors.Is(err, expr.ErrInternal), err)
			is.Equal(t, "s4ql: internal error: "+c.want, err.Error(), c.src)
		}
	})

	t.Run("should give an internal error for arithmetic of an operator that no program holds, of integers and of reals", func(t *testing.T) {
		for _, c := range []struct {
			l, r expr.Value
		}{
			{expr.IntegerValue(1), expr.IntegerValue(2)},
			{expr.RealValue(1), expr.IntegerValue(2)},
		} {
			v, err := expr.Arithmetic(stmt.ExprNegate, c.l, c.r)
			is.True(t, errors.Is(err, expr.ErrInternal), err)
			is.True(t, !errors.Is(err, expr.ErrEvaluation), err)
			is.Equal(t, "s4ql: internal error: arithmetic of the operator -", err.Error())
			is.Equal(t, expr.Value{}, v)
		}
	})

	t.Run("should give an internal error for the zero Bound", func(t *testing.T) {
		_, err := expr.Bound{}.Eval(zeros)
		is.True(t, errors.Is(err, expr.ErrInternal), err)
		is.Equal(t, "s4ql: internal error: an expression that is not bound", err.Error())
	})
}

func TestBound_Long(t *testing.T) {
	long := text(strings.Repeat("a", 60))
	for _, test := range []struct {
		src  string
		args []*s4qlpb.Value
		want error
	}{
		{src: "? || 'b'", args: []*s4qlpb.Value{long}},
		{src: "? || ?", args: []*s4qlpb.Value{long, long}, want: expr.ErrTooLong},
		{src: "? || null || ?", args: []*s4qlpb.Value{long, long}},
		{src: "length(? || ?)", args: []*s4qlpb.Value{long, long}, want: expr.ErrTooLong},
		// Past an evaluation error of s4ql's own, which is none of a text that is too long.
		{src: "1 / ? + cast('1' || ? as integer)", args: []*s4qlpb.Value{integer(0), long}},
		{src: "1 / ? + cast(? || ? as integer)", args: []*s4qlpb.Value{integer(0), long, long}, want: expr.ErrTooLong},
		// Such an error in a text whose length is not known then.
		{src: "cast(x'ff' as text) || ?", args: []*s4qlpb.Value{long}},
		{src: "cast(x'ff' as text) || cast(cast(? as integer) as text) || ?", args: []*s4qlpb.Value{long, long}},
		{src: "cast(x'ff' as text) || null || ? || ?", args: []*s4qlpb.Value{long, long}},
		{src: "null || cast(x'ff' as text) || (? || ?)", args: []*s4qlpb.Value{long, long}, want: expr.ErrTooLong},
		{src: "1 / ? + cast(cast(? || ? as text) as real)", args: []*s4qlpb.Value{integer(0), long, long}, want: expr.ErrTooLong},
		{src: "cast(x'ff' as text) || ? || ?", args: []*s4qlpb.Value{long, long}, want: expr.ErrInvalidText},
		{src: "cast(1 / ? as text) || ?", args: []*s4qlpb.Value{integer(0), text(strings.Repeat("a", 80))}, want: expr.ErrDivisionByZero},
		{src: "cast(? as text) || ?", args: []*s4qlpb.Value{blob([]byte(strings.Repeat("\xff", 60))), long}, want: expr.ErrInvalidText},
	} {
		t.Run("should find whether a concatenation is too long in "+test.src, func(t *testing.T) {
			e, _, err := parseValue(strings.ReplaceAll(test.src, "null", "cast(null as text)"))
			is.NotError(t, err)
			x, err := expr.Check(e, resolve)
			is.NotError(t, err)
			b, err := x.Bind(test.args, 100, expr.Env{})
			is.NotError(t, err)
			err = b.Long()
			if test.want == nil {
				is.NotError(t, err)
				return
			}
			is.Error(t, test.want, err)
		})
	}
}

func TestBound_Eval_allocations(t *testing.T) {
	t.Run("should allocate nothing for a row", func(t *testing.T) {
		e, _, err := parse("(a + ? * 3) / (b - 1) + -c * 2.5 - d / 7")
		is.NotError(t, err)
		x, err := expr.Check(e, resolve)
		is.NotError(t, err)
		b, err := x.Bind([]*s4qlpb.Value{integer(4)}, maxLength, expr.Env{})
		is.NotError(t, err)
		r := row(integer(5), integer(3), float(1.5), float(-2))
		var v expr.Value
		allocations := testing.AllocsPerRun(100, func() {
			v, err = b.Eval(r)
		})
		is.NotError(t, err)
		// (5 + 4 * 3) / (3 - 1) is the integer 8.
		want := 8 + -3.75
		want -= -2.0 / 7
		is.Equal(t, expr.RealValue(want), v)
		// The address sanitizer moves values to the heap that the compiler keeps on the stack
		// otherwise: 14 allocations here.
		if !asanEnabled {
			is.Equal(t, 0.0, allocations)
		}
	})

	t.Run("should allocate once for each operation of text that makes new text, and not for one that gives an operand", func(t *testing.T) {
		for _, c := range []struct {
			src         string
			row         []*s4qlpb.Value
			args        []*s4qlpb.Value
			allocations float64
		}{
			{"s || t", textRow(text("ab"), null(), text("c"), null()), nil, 1},
			{"s || ''", textRow(text("ab"), null(), null(), null()), nil, 0},
			{"? || s", textRow(text("ab"), null(), null(), null()), []*s4qlpb.Value{text("")}, 0},
			{"s || t", textRow(null(), null(), text("c"), null()), nil, 0},
			{"lower(s)", textRow(text("aBc"), null(), null(), null()), nil, 1},
			{"lower(s)", textRow(text("abc é"), null(), null(), null()), nil, 0},
			// The characters beside the letters A and Z.
			{"lower(s)", textRow(text("@["), null(), null(), null()), nil, 0},
			{"hex(x)", textRow(null(), blob([]byte{1, 2}), null(), null()), nil, 1},
			{"hex(x)", textRow(null(), blob(make([]byte, 100)), null(), null()), nil, 1},
			{"hex(?)", textRow(null(), null(), null(), null()), []*s4qlpb.Value{text("é")}, 1},
			{"hex(?)", textRow(null(), null(), null(), null()), []*s4qlpb.Value{null()}, 0},
			{"case s when 'b' then t when 'a' then s else 'c' end", textRow(text("a"), null(), text("c"), null()), nil, 0},
			{"iif(s = 'b' and t is null, 'x', coalesce(null, t, s))", textRow(text("a"), null(), text("c"), null()), nil, 0},
			{"nullif(s, t)", textRow(text("a"), null(), text("c"), null()), nil, 0},
			{"hex(x'0102')", textRow(null(), null(), null(), null()), nil, 1},
			{"'m_' || lower(hex(x))", textRow(null(), blob([]byte{1, 0x23}), null(), null()), nil, 2},
			{"'m_' || lower(hex(x))", textRow(null(), blob([]byte{1, 0xab}), null(), null()), nil, 3},
		} {
			e, _, err := parse(c.src)
			is.NotError(t, err)
			x, err := expr.Check(e, resolve)
			is.NotError(t, err)
			b, err := x.Bind(c.args, maxLength, expr.Env{})
			is.NotError(t, err)
			allocations := testing.AllocsPerRun(100, func() {
				_, err = b.Eval(c.row)
			})
			is.NotError(t, err)
			if !asanEnabled {
				is.Equal(t, c.allocations, allocations, c.src)
			}
		}
	})

	t.Run("should allocate nothing to bind an expression without a parameter", func(t *testing.T) {
		e, _, err := parse("(a + 3) / (b - 1) + -c * 2.5 - d / 7")
		is.NotError(t, err)
		x, err := expr.Check(e, resolve)
		is.NotError(t, err)
		var b expr.Bound
		allocations := testing.AllocsPerRun(100, func() {
			b, err = x.Bind(nil, maxLength, expr.Env{})
		})
		is.NotError(t, err)
		is.Equal(t, expr.TypeReal, b.Type())
		if !asanEnabled {
			is.Equal(t, 0.0, allocations)
		}
	})
}

func TestCheckGrouped(t *testing.T) {
	_, err := expr.CheckGrouped(stmt.Expression{}, nil, nil)
	is.True(t, errors.Is(err, expr.ErrInternal))
	is.True(t, strings.Contains(err.Error(), "CheckGrouped without a slot resolver"), err)
}

func TestCheckAggregate(t *testing.T) {
	parseSelect := func(t *testing.T, src string) stmt.Expression {
		t.Helper()
		s, err := stmt.Check("select " + src + " from t")
		is.NotError(t, err, src)
		return s.(*stmt.Select).Results[0].Value.Expression
	}

	t.Run("should evaluate arithmetic, text, comparison, IS NULL, and IN over aggregate slots", func(t *testing.T) {
		slots := map[string]expr.Slot{
			"count(*)": {Position: 0, Type: expr.TypeInteger},
			"min(a)":   {Position: 1, Type: expr.TypeInteger},
			"max(a)":   {Position: 2, Type: expr.TypeInteger},
			"min(c)":   {Position: 3, Type: expr.TypeReal},
			"min(s)":   {Position: 4, Type: expr.TypeText},
			"max(x)":   {Position: 5, Type: expr.TypeBlob},
			"min(n)":   {Position: 6, Type: expr.TypeNull},
		}
		lookup := func(e stmt.Expression) (expr.Slot, error) {
			key := e.Aggregate.String()
			if len(e.Operands) == 1 {
				key += "(" + e.Operands[0].Column.Value + ")"
			}
			s, ok := slots[key]
			if !ok {
				return expr.Slot{}, errors.New("unknown slot " + key)
			}
			return s, nil
		}
		values := []*s4qlpb.Value{integer(3), integer(2), integer(10), float(1.5), text("Hi"), blob([]byte{0x0a, 0xff}), null()}
		empty := []*s4qlpb.Value{integer(0), null(), null(), null(), null(), null(), null()}

		for _, c := range []struct {
			src  string
			row  []*s4qlpb.Value
			args []*s4qlpb.Value
			want string
		}{
			{"count(*) + 1", values, nil, "4"},
			{"max(a) - min(a)", values, nil, "8"},
			{"max(a) - min(a)", empty, nil, "NULL"},
			{"min(c) * 2", values, nil, "3"},
			{"lower(min(s)) || '!'", values, nil, "'hi!'"},
			{"lower(min(s))", empty, nil, "NULL"},
			{"hex(max(x))", values, nil, "'0AFF'"},
			{"hex(max(x))", empty, nil, "''"},
			{"min(a) = max(a)", values, nil, "0"},
			{"min(a) < max(a)", values, nil, "1"},
			{"min(a) is null", values, nil, "0"},
			{"min(a) is null", empty, nil, "1"},
			{"count(*) in (0, 3)", values, nil, "1"},
			{"min(a) + ?", values, []*s4qlpb.Value{integer(5)}, "7"},
			{"min(a) + ?", empty, []*s4qlpb.Value{integer(5)}, "NULL"},
			{"min(n) = 1", values, nil, "NULL"},
			{"min(n) is null", values, nil, "1"},
		} {
			e := parseSelect(t, c.src)
			p, err := expr.CheckAggregate(e, lookup)
			is.NotError(t, err, c.src)
			b, err := p.Bind(c.args, maxLength, expr.Env{})
			is.NotError(t, err, c.src)
			v, err := b.Eval(c.row)
			is.NotError(t, err, c.src)
			is.Equal(t, c.want, v.String(), c.src)
		}
	})

	t.Run("should refuse aggregate slots of incompatible types and preserve NULL sorts from Bound.Slot", func(t *testing.T) {
		// Build Bound.Slot values for arithmetic of NULL and text of NULL.
		numNullProg, err := expr.Check(stmt.Expression{
			Kind:     stmt.ExprAdd,
			Operands: []stmt.Expression{{Kind: stmt.ExprColumn, Column: stmt.Name{Value: "a"}}, {Kind: stmt.ExprParameter, Parameter: 1}},
		}, resolve)
		is.NotError(t, err)
		numNullBound, err := numNullProg.Bind([]*s4qlpb.Value{null()}, maxLength, expr.Env{})
		is.NotError(t, err)

		textNullProg, err := expr.Check(stmt.Expression{
			Kind:     stmt.ExprConcat,
			Operands: []stmt.Expression{{Kind: stmt.ExprColumn, Column: stmt.Name{Value: "s"}}, {Kind: stmt.ExprParameter, Parameter: 1}},
		}, resolve)
		is.NotError(t, err)
		textNullBound, err := textNullProg.Bind([]*s4qlpb.Value{null()}, maxLength, expr.Env{})
		is.NotError(t, err)

		for _, c := range []struct {
			src  string
			slot expr.Slot
			want string
		}{
			{"min(s) + 1", expr.Slot{Position: 0, Type: expr.TypeText}, "s4ql: not supported: aggregate of type text in arithmetic (at offset 7)"},
			{"min(x) + 1", expr.Slot{Position: 0, Type: expr.TypeBlob}, "s4ql: not supported: aggregate of type blob in arithmetic (at offset 7)"},
			{"min(a) || 'x'", expr.Slot{Position: 0, Type: expr.TypeInteger}, "s4ql: not supported: aggregate of type integer in a concatenation (at offset 7)"},
			{"lower(min(x))", expr.Slot{Position: 0, Type: expr.TypeBlob}, "s4ql: not supported: aggregate of type blob in a call of lower (at offset 13)"},
			{"hex(min(a))", expr.Slot{Position: 0, Type: expr.TypeInteger}, "s4ql: not supported: aggregate of type integer in a call of hex (at offset 11)"},
			{"randomblob(min(c))", expr.Slot{Position: 0, Type: expr.TypeReal}, "s4ql: not supported: aggregate of type real as the length of randomblob (at offset 18)"},
			{"min(a) = 'x'", numNullBound.Slot(0), "s4ql: not supported: arithmetic of NULL compared with text (at offset 7)"},
			{"min(s) = 1", textNullBound.Slot(0), "s4ql: not supported: text compared with an integer (at offset 7)"},
		} {
			e := parseSelect(t, c.src)
			_, err := expr.CheckAggregate(e, func(stmt.Expression) (expr.Slot, error) { return c.slot, nil })
			is.True(t, errors.Is(err, stmt.ErrNotSupported), c.src)
			is.Equal(t, c.want, err.Error(), c.src)
		}
	})

	t.Run("should fail with ErrTooLong when any IN or NOT IN list element exceeds SQLite's 1-column record limit", func(t *testing.T) {
		for _, limit := range []int{30, 60, 1000, 10000} {
			hdr := 2 // 1-byte header size + 1-byte serial type
			switch limit {
			case 60:
				// Serial type 126/127 fits in 1 varint byte (n=57 -> rec=59); 128/129 takes 2 (n=58 -> rec=61).
				hdr = 3
			case 1000:
				hdr = 3 // + 2-byte serial type
			case 10000:
				hdr = 4 // + 3-byte serial type
			}
			fit := limit - hdr
			over := fit + 1

			for _, c := range []struct {
				name    string
				src     string
				row     []*s4qlpb.Value
				arg     *s4qlpb.Value
				wantErr bool
			}{
				{"text fits 1-element IN", "min(s) in (?)", []*s4qlpb.Value{text("b")}, text(strings.Repeat("a", fit)), false},
				{"text exceeds 1-element IN", "min(s) in (?)", []*s4qlpb.Value{text("b")}, text(strings.Repeat("a", over)), true},
				{"text exceeds 1-element NOT IN", "min(s) not in (?)", []*s4qlpb.Value{text("b")}, text(strings.Repeat("a", over)), true},
				{"text fits 2-element IN", "min(s) in (?, 'b')", []*s4qlpb.Value{text("b")}, text(strings.Repeat("a", fit)), false},
				{"text exceeds 2-element IN", "min(s) in (?, 'b')", []*s4qlpb.Value{text("b")}, text(strings.Repeat("a", over)), true},
				{"text at exact limit exceeds 2-element IN", "min(s) in (?, 'b')", []*s4qlpb.Value{text("b")}, text(strings.Repeat("a", limit)), true},
				{"text exceeds 2-element NOT IN", "min(s) not in (?, 'b')", []*s4qlpb.Value{text("b")}, text(strings.Repeat("a", over)), true},
				{"text fits 3-element IN", "min(s) in (?, 'b', 'c')", []*s4qlpb.Value{text("b")}, text(strings.Repeat("a", fit)), false},
				{"text exceeds 3-element IN", "min(s) in (?, 'b', 'c')", []*s4qlpb.Value{text("b")}, text(strings.Repeat("a", over)), true},
				{"text at exact limit exceeds 3-element IN", "min(s) in (?, 'b', 'c')", []*s4qlpb.Value{text("b")}, text(strings.Repeat("a", limit)), true},
				{"text exceeds after earlier match", "min(s) in ('b', ?, 'c')", []*s4qlpb.Value{text("b")}, text(strings.Repeat("a", over)), true},
				{"text exceeds with NULL LHS", "min(s) in (?, 'b')", []*s4qlpb.Value{null()}, text(strings.Repeat("a", over)), true},
				{"computed lower(?) exceeds 2-element IN", "min(s) in (lower(?), 'b')", []*s4qlpb.Value{text("b")}, text(strings.Repeat("A", over)), true},
				{"blob fits 1-element IN", "min(x) in (?)", []*s4qlpb.Value{blob([]byte{1})}, blob([]byte(strings.Repeat("a", fit))), false},
				{"blob exceeds 1-element IN", "min(x) in (?)", []*s4qlpb.Value{blob([]byte{1})}, blob([]byte(strings.Repeat("a", over))), true},
				{"blob fits 2-element IN", "min(x) in (?, x'01')", []*s4qlpb.Value{blob([]byte{1})}, blob([]byte(strings.Repeat("a", fit))), false},
				{"blob exceeds 2-element IN", "min(x) in (?, x'01')", []*s4qlpb.Value{blob([]byte{1})}, blob([]byte(strings.Repeat("a", over))), true},
				{"blob fits 3-element IN", "min(x) in (?, x'01', x'02')", []*s4qlpb.Value{blob([]byte{1})}, blob([]byte(strings.Repeat("a", fit))), false},
				{"blob exceeds 3-element IN", "min(x) in (?, x'01', x'02')", []*s4qlpb.Value{blob([]byte{1})}, blob([]byte(strings.Repeat("a", over))), true},
				{"2-element IN with aggregate RHS checks record length", "'b' in (min(s), 'b')", []*s4qlpb.Value{text(strings.Repeat("a", over))}, nil, true},
				{"3-element IN with aggregate RHS checks record length", "'b' in (min(s), 'b', 'c')", []*s4qlpb.Value{text(strings.Repeat("a", over))}, nil, true},
			} {
				e := parseSelect(t, c.src)
				slotType := expr.TypeText
				if strings.Contains(c.src, "min(x)") {
					slotType = expr.TypeBlob
				}
				p, err := expr.CheckAggregate(e, func(stmt.Expression) (expr.Slot, error) {
					return expr.Slot{Position: 0, Type: slotType}, nil
				})
				is.NotError(t, err, c.name)
				var args []*s4qlpb.Value
				if c.arg != nil {
					args = []*s4qlpb.Value{c.arg}
				}
				b, err := p.Bind(args, limit, expr.Env{})
				is.NotError(t, err, c.name)
				_, err = b.Eval(c.row)
				if c.wantErr {
					is.True(t, errors.Is(err, expr.ErrTooLong), fmt.Sprintf("limit=%d %s: got %v", limit, c.name, err))
				} else {
					is.NotError(t, err, fmt.Sprintf("limit=%d %s", limit, c.name))
				}
			}
		}
		// 1-element and 3-element IN with a column RHS still check record length on every element.
		for _, src := range []string{"s in (s || ?)", "s in (?, s, 'c')"} {
			e := parseSelect(t, src)
			p, err := expr.Check(e, resolve)
			is.NotError(t, err, src)
			arg := strings.Repeat("a", 998)
			if strings.Contains(src, "s || ?") {
				arg = strings.Repeat("a", 997)
			}
			b, err := p.Bind([]*s4qlpb.Value{text(arg)}, 1000, expr.Env{})
			is.NotError(t, err, src)
			_, err = b.Eval(textRow(text("b"), null(), text("b"), null()))
			is.True(t, errors.Is(err, expr.ErrTooLong), fmt.Sprintf("%s: %v", src, err))
		}
	})

	t.Run("should reject invalid CheckAggregate inputs with internal errors", func(t *testing.T) {
		e := parseSelect(t, "count(*) + 1")
		_, err := expr.CheckAggregate(e, nil)
		is.True(t, errors.Is(err, expr.ErrInternal))

		_, err = expr.CheckAggregate(e, func(stmt.Expression) (expr.Slot, error) { return expr.Slot{Position: -1, Type: expr.TypeInteger}, nil })
		is.True(t, errors.Is(err, expr.ErrInternal))

		_, err = expr.CheckAggregate(e, func(stmt.Expression) (expr.Slot, error) { return expr.Slot{Position: 0}, nil })
		is.True(t, errors.Is(err, expr.ErrInternal))

		colExpr, _, err := parse("a + 1")
		is.NotError(t, err)
		_, err = expr.CheckAggregate(colExpr, func(stmt.Expression) (expr.Slot, error) { return expr.Slot{Position: 0, Type: expr.TypeInteger}, nil })
		is.True(t, errors.Is(err, expr.ErrInternal))
	})
}

func BenchmarkBound_Eval(b *testing.B) {
	e, _, err := parse("(a + ? * 3) / (b - 1) + -c * 2.5 - d / 7")
	if err != nil {
		b.Fatal(err)
	}
	x, err := expr.Check(e, resolve)
	if err != nil {
		b.Fatal(err)
	}
	bound, err := x.Bind([]*s4qlpb.Value{integer(4)}, maxLength, expr.Env{})
	if err != nil {
		b.Fatal(err)
	}
	r := row(integer(5), integer(3), float(1.5), float(-2))
	for b.Loop() {
		if _, err := bound.Eval(r); err != nil {
			b.Fatal(err)
		}
	}
}

func TestBound_Checked(t *testing.T) {
	literal := strings.Repeat("a", 31)
	e, _, err := parse("'" + literal + "' || ?")
	is.NotError(t, err)
	x, err := expr.Check(e, resolve)
	is.NotError(t, err)
	first, err := x.Bind([]*s4qlpb.Value{text("x")}, maxLength, expr.Env{})
	is.NotError(t, err)
	checked := first.Checked()
	second, err := checked.Bind([]*s4qlpb.Value{text("y")}, maxLength, expr.Env{})
	is.NotError(t, err)
	for _, test := range []struct {
		bound expr.Bound
		want  string
	}{{first, literal + "x"}, {second, literal + "y"}} {
		got, err := test.bound.Eval(nil)
		is.NotError(t, err)
		is.Equal(t, expr.TextValue(test.want), got)
	}
	_, err = checked.Bind([]*s4qlpb.Value{text("y")}, 2, expr.Env{})
	is.True(t, errors.Is(err, expr.ErrTooLong))
}
