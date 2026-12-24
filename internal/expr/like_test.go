package expr_test

import (
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sqlite"
)

// likeOracle gives SQLite's value of x LIKE pattern, with ESCAPE where escape is not nil, or its error.
type likeOracle struct {
	t               testing.TB
	plain, escaping *sqlite.Stmt
}

func newLikeOracle(t testing.TB) *likeOracle {
	o := newOracle(t)
	prepare := func(src string) *sqlite.Stmt {
		s, _, err := o.conn.PrepareFirst(src)
		is.NotError(t, err)
		t.Cleanup(func() { is.NotError(t, s.Finalize()) })
		return s
	}
	return &likeOracle{t: t, plain: prepare("select ? like ?"), escaping: prepare("select ? like ? escape ?")}
}

func (o *likeOracle) like(x, pattern, escape *s4qlpb.Value) (expr.Value, error) {
	o.t.Helper()
	s, args := o.plain, []*s4qlpb.Value{x, pattern}
	if escape != nil {
		s, args = o.escaping, append(args, escape)
	}
	defer func() { _ = s.Reset() }()
	for i, a := range args {
		var err error
		switch a.WhichKind() {
		case s4qlpb.Value_Integer_case:
			err = s.BindInt64(i+1, a.GetInteger())
		case s4qlpb.Value_Real_case:
			err = s.BindDouble(i+1, a.GetReal())
		case s4qlpb.Value_Text_case:
			err = s.BindText(i+1, a.GetText())
		case s4qlpb.Value_Blob_case:
			err = s.BindBlob(i+1, a.GetBlob())
		default:
			err = s.BindNull(i + 1)
		}
		is.NotError(o.t, err)
	}
	if _, err := s.Step(); err != nil {
		return expr.Value{}, err
	}
	if s.ColumnType(0) == sqlite.TypeNull {
		return expr.Value{}, nil
	}
	return expr.IntegerValue(s.ColumnInt64(0)), nil
}

// The facts of SQLite 3.54.1 for LIKE, each asked of SQLite and of [expr.Like].
func TestLike(t *testing.T) {
	one, zero, none := expr.IntegerValue(1), expr.IntegerValue(0), expr.Value{}
	long := func(n int) *s4qlpb.Value { return text(strings.Repeat("a", n)) }
	tests := []struct {
		name               string
		x, pattern, escape *s4qlpb.Value
		want               expr.Value
		err                error
		message            string
	}{
		{name: "should match a text with itself", x: text("abc"), pattern: text("abc"), want: one},
		{name: "should match the whole text and not a part", x: text("abcd"), pattern: text("abc"), want: zero},
		{name: "should not match a text shorter than the pattern", x: text("ab"), pattern: text("abc"), want: zero},
		{name: "should take the cases of an ASCII letter as one", x: text("aZ"), pattern: text("Az"), want: one},
		{name: "should tell the characters beside the letters apart", x: text("@["), pattern: text("`{"), want: zero},
		{name: "should tell the cases of a letter outside ASCII apart", x: text("æ"), pattern: text("Æ"), want: zero},
		{name: "should tell the Kelvin sign and k apart", x: text("\u212a"), pattern: text("k"), want: zero},
		{name: "should match any text with %", x: text("a\nb"), pattern: text("%"), want: one},
		{name: "should match the empty text with %", x: text(""), pattern: text("%"), want: one},
		{name: "should match nothing between two letters with %", x: text("ab"), pattern: text("a%b"), want: one},
		{name: "should match the end of the text with %", x: text("ab"), pattern: text("%ab%"), want: one},
		{name: "should match a newline with _", x: text("a\nb"), pattern: text("a_b"), want: one},
		{name: "should match one character with _ and not none", x: text("ab"), pattern: text("a_b"), want: zero},
		{name: "should match a character of several bytes with one _", x: text("æ"), pattern: text("_"), want: one},
		{name: "should not match a character of several bytes with two _", x: text("😀"), pattern: text("__"), want: zero},
		{name: "should count the _ after a %", x: text("ab"), pattern: text("%___"), want: zero},
		{name: "should count the _ between two %", x: text("ab"), pattern: text("%_%_%"), want: one},
		{name: "should go back to the last %", x: text("aab"), pattern: text("%ab"), want: one},
		{name: "should go back to the last of two %", x: text("xaxbxbc"), pattern: text("%a%bc"), want: one},
		{name: "should match the empty text with the empty pattern", x: text(""), pattern: text(""), want: one},
		{name: "should not match a text with the empty pattern", x: text("a"), pattern: text(""), want: zero},

		{name: "should compare an integer as its text", x: integer(-105), pattern: text("-1_5"), want: one},
		{name: "should compare the smallest integer as its text", x: integer(math.MinInt64), pattern: text("-9223372036854775808"), want: one},
		{name: "should compare a whole real with its point", x: float(1), pattern: text("1.0"), want: one},
		{name: "should compare a large real with its exponent", x: float(1e20), pattern: text("1.0E+20"), want: one},
		{name: "should compare an integer pattern as its text", x: text("10"), pattern: integer(10), want: one},
		{name: "should compare a blob as its bytes", x: blob([]byte("aBc")), pattern: text("abc"), want: one},
		{name: "should take a blob as the pattern", x: text("abc"), pattern: blob([]byte("A%")), want: one},
		{name: "should end a blob at its first NUL", x: blob([]byte("ab\x00c")), pattern: text("ab"), want: one},
		{name: "should end a pattern at its first NUL", x: text("ab"), pattern: blob([]byte("ab\x00%c")), want: one},
		{name: "should take a byte that continues nothing as a character", x: blob([]byte{0x80, 0x81}), pattern: text("__"), want: one},
		{name: "should take every byte that continues a character into it", x: blob([]byte{0xc3, 0xa6, 0xa6, 0xa6}), pattern: text("_"), want: one},
		{name: "should take two characters that are no code points for the same", x: blob([]byte{0xc0}), pattern: blob([]byte{0xed, 0xa0, 0x80}), want: one},

		{name: "should give NULL for NULL", x: null(), pattern: text("a"), want: none},
		{name: "should give NULL for a NULL pattern", x: text("a"), pattern: null(), want: none},
		{name: "should give NULL for a NULL escape", x: text("a"), pattern: text("a"), escape: null(), want: none},

		{name: "should match an escaped % with itself", x: text("a%"), pattern: text(`a\%`), escape: text(`\`), want: one},
		{name: "should not match an escaped % with another character", x: text("ab"), pattern: text(`a\%`), escape: text(`\`), want: zero},
		{name: "should not match an escaped _ with another character", x: text("ab"), pattern: text(`a\_`), escape: text(`\`), want: zero},
		{name: "should match an escaped escape character", x: text(`a\`), pattern: text(`a\\`), escape: text(`\`), want: one},
		{name: "should match an escaped letter with either case", x: text("AB"), pattern: text(`a\b`), escape: text(`\`), want: one},
		{name: "should match an escaped character after a %", x: text("xx_"), pattern: text(`%\_`), escape: text(`\`), want: one},
		{name: "should match nothing with an escape at the end", x: text(`a\`), pattern: text(`a\`), escape: text(`\`), want: zero},
		{name: "should match nothing with an escape at the end after a %", x: text(`a\`), pattern: text(`%\`), escape: text(`\`), want: zero},
		{name: "should take the escape character by its case", x: text("aa"), pattern: text("aA"), escape: text("A"), want: zero},
		{name: "should take a letter as the escape character", x: text("%"), pattern: text("a%"), escape: text("a"), want: one},
		{name: "should take an escape character outside ASCII", x: text("%"), pattern: text("æ%"), escape: text("æ"), want: one},
		{name: "should take an integer as the escape character", x: text("1"), pattern: text("11"), escape: integer(1), want: one},
		{name: "should take % as the escape character and no wildcard", x: text("a%b"), pattern: text("a%%b"), escape: text("%"), want: one},
		{name: "should take _ as the escape character and no wildcard", x: text("aXb"), pattern: text("a_b"), escape: text("_"), want: zero},
		{name: "should take the escape character up to a NUL", x: text("%"), pattern: text(`\%`), escape: blob([]byte("\\\x00x")), want: one},

		{name: "should refuse an empty escape", x: text("a"), pattern: text("a"), escape: text(""), err: expr.ErrLikeEscape, message: "ESCAPE expression must be a single character"},
		{name: "should refuse an escape of two characters", x: text("a"), pattern: text("a"), escape: text("ab"), err: expr.ErrLikeEscape, message: "ESCAPE expression must be a single character"},
		{name: "should refuse an escape of a NUL", x: text("a"), pattern: text("a"), escape: blob([]byte{0}), err: expr.ErrLikeEscape, message: "ESCAPE expression must be a single character"},
		{name: "should refuse an escape of two characters beside NULL", x: null(), pattern: null(), escape: text("ab"), err: expr.ErrLikeEscape, message: "ESCAPE expression must be a single character"},
		{name: "should take a pattern of the longest length", x: long(50_000), pattern: long(50_000), want: one},
		{name: "should refuse a longer pattern", x: text("a"), pattern: long(50_001), err: expr.ErrLikePattern, message: "LIKE or GLOB pattern too complex"},
		{name: "should count the bytes of the pattern and not its characters", x: text("a"), pattern: text(strings.Repeat("æ", 25_001)), err: expr.ErrLikePattern, message: "LIKE or GLOB pattern too complex"},
		{name: "should count the bytes of the pattern after a NUL", x: text("a"), pattern: blob(append([]byte("a\x00"), make([]byte, 50_000)...)), err: expr.ErrLikePattern, message: "LIKE or GLOB pattern too complex"},
		{name: "should refuse a longer pattern beside NULL and before an escape", x: null(), pattern: long(50_001), escape: text("ab"), err: expr.ErrLikePattern, message: "LIKE or GLOB pattern too complex"},
	}
	o := newLikeOracle(t)
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			sqliteValue, sqliteErr := o.like(test.x, test.pattern, test.escape)
			v, err := like(test.x, test.pattern, test.escape)
			if test.err != nil {
				var se *sqlite.Error
				is.True(t, errors.As(sqliteErr, &se), "SQLite's error")
				is.Equal(t, test.message, se.Message)
				is.Equal(t, sqlite.ResultCode(1), se.Code)
				is.Error(t, test.err, err)
				is.Equal(t, none, v)
				return
			}
			is.NotError(t, sqliteErr)
			is.Equal(t, test.want, sqliteValue, "SQLite's value")
			is.NotError(t, err)
			is.Equal(t, test.want, v)
		})
	}

	t.Run("should give SQLite's value for texts, blobs, and numbers drawn at random", func(t *testing.T) {
		r := rand.New(rand.NewPCG(1, 2))
		matched := 0
		for range 100_000 {
			x, pattern, escape := drawLike(r)
			want, sqliteErr := o.like(x, pattern, escape)
			v, err := like(x, pattern, escape)
			what := fmt.Sprintf("%v like %v escape %v", x, pattern, escape)
			is.Equal(t, sqliteErr == nil, err == nil, what)
			is.Equal(t, want, v, what)
			if v == one {
				matched++
			}
		}
		is.True(t, matched > 20_000, fmt.Sprint(matched, " matches"))
	})

	t.Run("should match a pattern of many % without trying the characters of each again for every one before it", func(t *testing.T) {
		// 40 nested searches over 5,000 characters end only if an earlier % is never tried again.
		v, err := like(text(strings.Repeat("a", 5_000)), text(strings.Repeat("%a", 40)+"%b"), nil)
		is.NotError(t, err)
		is.Equal(t, zero, v)
	})

	t.Run("should take the characters of the _ after a % once", func(t *testing.T) {
		// 10^10 steps, were they taken again for every place of the %.
		v, err := like(text(strings.Repeat("a", 500_000)), text("%"+strings.Repeat("_", 49_990)+"b"), nil)
		is.NotError(t, err)
		is.Equal(t, zero, v)
		v, err = like(text(strings.Repeat("a", 500_000)), text("%"+strings.Repeat("_", 49_999)), nil)
		is.NotError(t, err)
		is.Equal(t, one, v)
	})
}

func like(x, pattern, escape *s4qlpb.Value) (expr.Value, error) {
	return expr.Like(valueOf(x), valueOf(pattern), valueOf(escape), escape != nil)
}

// drawLike draws the operands of a LIKE, whose escape is nil half of the time, so that about a third match.
func drawLike(r *rand.Rand) (x, pattern, escape *s4qlpb.Value) {
	pick := func(ss ...string) string { return ss[r.IntN(len(ss))] }
	alphabet := []string{"a", "A", "b", "B", "æ", "Æ", "1", "%", "_", `\`, "\n", "😀"}
	if r.IntN(3) == 0 {
		alphabet = append(alphabet, "\x00", "\x80", "\xc3", "\xc1", "\xed\xa0\x80", "\xff", "\xf8\x88", "\xbf")
	}
	var s, p strings.Builder
	for range r.IntN(9) {
		c := pick(alphabet...)
		s.WriteString(c)
		switch r.IntN(10) {
		case 0:
			p.WriteString("%")
		case 1:
			p.WriteString("_")
		case 2:
			p.WriteString(pick("", "%", "_", `\`, "a") + pick(alphabet...))
		case 3:
			p.WriteString(`\` + c)
		case 4:
			p.WriteString(strings.ToUpper(c))
		case 5:
			p.WriteString("%" + c)
		default:
			p.WriteString(c)
		}
	}
	if r.IntN(3) == 0 {
		p.WriteString(pick("%", "%%", "_", `\`))
	}
	value := func(s string) *s4qlpb.Value {
		if r.IntN(30) == 0 {
			return null()
		}
		return blob([]byte(s))
	}
	x, pattern = value(s.String()), value(p.String())
	if r.IntN(10) == 0 {
		x = integer(r.Int64N(2000) - 1000)
		pattern = text(pick("1", "%", "-", "_", "1%") + pick("%", "_", "__", "5%", ""))
		if r.IntN(2) == 0 {
			x = float(float64(x.GetInteger()) / 8)
		}
	}
	if r.IntN(2) == 0 {
		escape = value(pick(`\`, `\`, `\`, `\`, "a", "%", "_", "æ", "", "ab", "\x80", "\xc3"))
	}
	return x, pattern, escape
}

func TestRealText(t *testing.T) {
	o := newOracle(t)
	s, _, err := o.conn.PrepareFirst("select ? || ''")
	is.NotError(t, err)
	defer func() { is.NotError(t, s.Finalize()) }()
	check := func(f float64) {
		t.Helper()
		is.NotError(t, s.BindDouble(1, f))
		_, err := s.Step()
		is.NotError(t, err)
		is.Equal(t, s.ColumnText(0), expr.RealText(f), fmt.Sprintf("the bits %x", math.Float64bits(f)))
		is.NotError(t, s.Reset())
	}

	t.Run("should give SQLite's text at the edges", func(t *testing.T) {
		for _, f := range []float64{0, math.Copysign(0, -1), 1, -1, 0.1, 49.47, 1e15, 1e16, 1e17, 123456789012345678, 1e-4, 1e-5, 1.5e-5, 1e100, -1e-100,
			math.MaxFloat64, math.SmallestNonzeroFloat64, 0x1p-1022, 0x1p-1023, 0x1p53, 0x1p63, 0x1p64, 0.3, 1.0 / 3, 2.0 / 3, 99999999999999990, 0.99999999999999989} {
			check(f)
			check(-f)
		}
	})

	t.Run("should give SQLite's text for reals drawn at random, by their bits, by few digits, and beside those", func(t *testing.T) {
		r := rand.New(rand.NewPCG(3, 4))
		for range 100_000 {
			f := math.Float64frombits(r.Uint64())
			if !math.IsNaN(f) && !math.IsInf(f, 0) {
				check(f)
			}
			f = float64(r.Int64N(1<<r.IntN(62)+1)) * math.Pow(10, float64(r.IntN(40)-25))
			check(f)
			check(math.Nextafter(f, 0))
		}
	})
}

// LIKE of a row and of arguments, as SQLite 3.54.1 gives it.
func TestBound_Eval_like(t *testing.T) {
	texts := func(s, u string) []*s4qlpb.Value { return textRow(text(s), blob([]byte("Ab")), text(u), null()) }
	numbers := row(integer(10), integer(1), float(1.5), float(math.Copysign(0, -1)))
	args := func(vs ...*s4qlpb.Value) []*s4qlpb.Value { return vs }
	one, zero := expr.IntegerValue(1), expr.IntegerValue(0)
	for _, test := range []struct {
		name   string
		src    string
		row    []*s4qlpb.Value
		args   []*s4qlpb.Value
		sqlite expr.Value
	}{
		{name: "should give 1 for a text that matches", src: "s like t", row: texts("ABC", "a%"), sqlite: one},
		{name: "should give 0 for a text that does not", src: "s like t", row: texts("a%", "ABC"), sqlite: zero},
		{name: "should give 0 for NOT LIKE of a match", src: "s not like t", row: texts("ABC", "a%"), sqlite: zero},
		{name: "should give 1 for NOT LIKE of no match", src: "s not like t", row: texts("a%", "ABC"), sqlite: one},
		{name: "should give NULL for a pattern that is NULL", src: "s like null", row: texts("a", ""), sqlite: expr.Value{}},
		{name: "should give NULL for NOT LIKE of NULL", src: "y not like s", row: texts("a", ""), sqlite: expr.Value{}},
		{name: "should give NULL for an escape character that is NULL", src: "s like 'a' escape ?", row: texts("a", ""), args: args(null()), sqlite: expr.Value{}},
		{name: "should take the escape character", src: "s like t escape '!'", row: texts("a%", "a!%"), sqlite: one},
		{name: "should compute text on either side", src: "lower(s) || 'x' like t || ?", row: texts("AB", "a"), args: args(text("%X")), sqlite: one},
		{name: "should read a blob as text", src: "x like 'aB'", row: texts("", ""), sqlite: one},
		{name: "should read an integer as text", src: "a like '1%'", row: numbers, sqlite: one},
		{name: "should read arithmetic as text", src: "a + b like 11", row: numbers, sqlite: one},
		{name: "should read a real as text", src: "c not like '1._'", row: numbers, sqlite: zero},
		{name: "should read an argument of every type", src: "? like ?", row: numbers, args: args(float(2), blob([]byte("2.0"))), sqlite: one},
	} {
		t.Run(test.name, func(t *testing.T) {
			e, full, err := parseValue(test.src)
			is.NotError(t, err)
			o := newOracle(t)
			sqliteValue, err := o.value(full[e.Span.Start:e.Span.End], test.row, test.args, maxLength)
			is.NotError(t, err)
			is.Equal(t, test.sqlite, sqliteValue, "SQLite's value")
			x, err := expr.Check(e, resolve)
			is.NotError(t, err)
			b, err := x.Bind(test.args, maxLength, expr.Env{})
			is.NotError(t, err)
			v, err := b.Eval(test.row)
			is.NotError(t, err)
			is.Equal(t, test.sqlite, v)
			is.True(t, v.Null() || v.Type() == b.Type(), "the type of the bound expression")
		})
	}

	t.Run("should give the first error of its operands in the order of the text, and its own after them", func(t *testing.T) {
		for _, c := range []struct {
			src  string
			args []*s4qlpb.Value
			err  error
			at   string
		}{
			{"1 / a like 2 / a escape 3 / a", nil, expr.ErrDivisionByZero, "1 / a"},
			{"null like 2 / a escape 3 / a", nil, expr.ErrDivisionByZero, "2 / a"},
			{"a not like null escape 3 / a", nil, expr.ErrDivisionByZero, "3 / a"},
			{"a like ? escape 'ab'", args(text(strings.Repeat("a", 50_001))), expr.ErrLikePattern, "a like ? escape 'ab'"},
			{"a not like 'a' escape 'ab'", nil, expr.ErrLikeEscape, "a not like 'a' escape 'ab'"},
		} {
			e, full, err := parseValue(c.src)
			is.NotError(t, err)
			x, err := expr.Check(e, resolve)
			is.NotError(t, err)
			b, err := x.Bind(c.args, maxLength, expr.Env{})
			is.NotError(t, err)
			_, err = b.Eval(row(integer(0), integer(0), float(0), float(0)))
			var ee *expr.Error
			is.True(t, errors.As(err, &ee), c.src)
			is.True(t, errors.Is(err, c.err), c.src)
			is.Equal(t, c.at, full[ee.Span.Start:ee.Span.End])
		}
	})

	t.Run("should have the type null where an operand is NULL for every row, and else integer", func(t *testing.T) {
		for _, c := range []struct {
			src string
			typ expr.Type
		}{
			{"a like null", expr.TypeNull}, {"null not like a", expr.TypeNull}, {"a like 'a' escape null", expr.TypeNull}, {"a like ?", expr.TypeNull},
			{"a like b", expr.TypeInteger}, {"x not like c escape s", expr.TypeInteger},
		} {
			e, _, err := parseValue(c.src)
			is.NotError(t, err, c.src)
			x, err := expr.Check(e, resolve)
			is.NotError(t, err, c.src)
			b, err := x.Bind(args(null()), maxLength, expr.Env{})
			is.NotError(t, err, c.src)
			is.Equal(t, c.typ, b.Type(), c.src)
		}
	})

	t.Run("should allocate nothing for texts", func(t *testing.T) {
		e, _, err := parseValue("s not like t escape '!'")
		is.NotError(t, err)
		x, err := expr.Check(e, resolve)
		is.NotError(t, err)
		b, err := x.Bind(nil, maxLength, expr.Env{})
		is.NotError(t, err)
		r := texts("a%bcd", "a!%_c%")
		is.Equal(t, 0.0, testing.AllocsPerRun(100, func() { _, _ = b.Eval(r) }))
	})

	t.Run("should give an internal error for a LIKE that the pass does not give", func(t *testing.T) {
		column := stmt.Expression{Kind: stmt.ExprColumn, Column: stmt.Name{Value: "a"}}
		like := func(op stmt.Operator, n int) stmt.Expression {
			return stmt.Expression{Kind: stmt.ExprLike, Operator: op, Operands: slices.Repeat([]stmt.Expression{column}, n)}
		}
		for _, e := range []stmt.Expression{like(stmt.OpLike, 1), like(stmt.OpNotLike, 4), like(stmt.OpIn, 2), {Kind: stmt.ExprNegate, Operands: []stmt.Expression{like(stmt.OpLike, 2)}}} {
			_, err := expr.Check(e, resolve)
			is.True(t, errors.Is(err, expr.ErrInternal), err)
		}
	})
}
