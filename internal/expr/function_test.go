package expr_test

import (
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// The functions of [stmt.Function.Computes], CAST among them, and min and max of several arguments. A
// case is an [exprCase], checked by [checker.checkChoice] against SQLite and [reference.function].

// The facts of SQLite 3.55.0 for the functions, measured through the binding, and what s4ql gives for
// each, as for [TestBound_Eval].
func TestBound_Eval_function(t *testing.T) {
	i, r, s, none := expr.IntegerValue, expr.RealValue, expr.TextValue, expr.Value{}
	b := func(s string) expr.Value { return expr.BlobValue([]byte(s)) }
	tests := []struct {
		src    string
		sqlite expr.Value
		// err is the kind of s4ql's error where it gives no value, although SQLite does.
		err error
	}{
		{src: "length('héß€😀')", sqlite: i(5)},
		{src: "length(x'c3a9')", sqlite: i(2)},
		{src: "length('')", sqlite: i(0)},
		{src: "octet_length('hé')", sqlite: i(3)},
		{src: "octet_length(x'00ff')", sqlite: i(2)},
		{src: "upper('aßéz')", sqlite: s("AßéZ")},
		{src: "substr('häßlich', 2, 2)", sqlite: s("äß")},
		{src: "substr('häßlich', 4)", sqlite: s("lich")},
		{src: "substr('abc', 0, 2)", sqlite: s("a")},
		{src: "substr('abc', 0)", sqlite: s("abc")},
		{src: "substr('äbc', -2)", sqlite: s("bc")},
		{src: "substr('abc', -5, 3)", sqlite: s("a")},
		{src: "substr('abc', 3, -2)", sqlite: s("ab")},
		{src: "substr('abc', 5, -3)", sqlite: s("bc")},
		{src: "substr('abc', 4)", sqlite: s("")},
		{src: "substr(x'c3a9c3', 2, 1)", sqlite: b("\xa9")},
		{src: "substring('abc', 2, 1)", sqlite: s("b")},
		{src: "substr(x'', 1)", sqlite: b("")},
		{src: "replace('aaaa', 'aa', 'b')", sqlite: s("bb")},
		{src: "replace('abc', '', 'x')", sqlite: s("abc")},
		{src: "replace('abc', '', s)", sqlite: s("abc")},
		{src: "replace('abc', 'b', s)", sqlite: none},
		{src: "trim('  a b ')", sqlite: s("a b")},
		{src: "trim('\ta ')", sqlite: s("\ta")},
		{src: "trim('éxaéx', 'xé')", sqlite: s("a")},
		{src: "trim('abc', '')", sqlite: s("abc")},
		{src: "ltrim('xxax', 'x')", sqlite: s("ax")},
		{src: "rtrim('xaxx', 'x')", sqlite: s("xa")},
		{src: "instr('héllo', 'l')", sqlite: i(3)},
		{src: "instr(x'c3a96c', x'6c')", sqlite: i(3)},
		{src: "instr('abc', '')", sqlite: i(1)},
		{src: "instr('abc', 'd')", sqlite: i(0)},
		{src: "abs(-5)", sqlite: i(5)},
		{src: "abs(-0.5)", sqlite: r(0.5)},
		{src: "round(2.5)", sqlite: r(3)},
		{src: "round(-2.5)", sqlite: r(-3)},
		{src: "round(1.005, 2)", sqlite: r(1)},
		{src: "round(7)", sqlite: r(7)},
		{src: "round(1.25, -1)", sqlite: r(1)},
		{src: "unicode('é')", sqlite: i(233)},
		{src: "unicode('')", sqlite: none},
		{src: "char(72, 233)", sqlite: s("Hé")},
		{src: "char(-1)", sqlite: s("\ufffd")},
		{src: "char(0)", sqlite: s("\x00"), err: expr.ErrInvalidText},
		{src: "typeof(1)", sqlite: s("integer")},
		{src: "typeof(b)", sqlite: s("null")},
		{src: "typeof(null)", sqlite: s("null")},
		{src: "cast('12abc' as integer)", sqlite: i(12)},
		{src: "cast('1.9' as integer)", sqlite: i(1)},
		{src: "cast('1e3' as integer)", sqlite: i(1)},
		{src: "cast('0x10' as integer)", sqlite: i(0)},
		{src: "cast('  -7' as int)", sqlite: i(-7)},
		{src: "cast('9223372036854775808' as integer)", sqlite: i(math.MaxInt64)},
		{src: "cast(-1.9 as integer)", sqlite: i(-1)},
		{src: "cast(1e300 as integer)", sqlite: i(math.MaxInt64)},
		{src: "cast('1.5e1x' as real)", sqlite: r(15)},
		{src: "cast('abc' as real)", sqlite: r(0)},
		{src: "cast('1e999' as real)", sqlite: r(math.Inf(1)), err: expr.ErrNotFinite},
		{src: "cast(1.0 as text)", sqlite: s("1.0")},
		{src: "cast(1e100 as text)", sqlite: s("1.0e+100")},
		{src: "cast(12 as blob)", sqlite: b("12")},
		{src: "cast(x'313233' as integer)", sqlite: i(123)},
		{src: "cast(x'c3a9' as text)", sqlite: s("é")},
		{src: "cast(x'ff' as text)", sqlite: s("\xff"), err: expr.ErrInvalidText},
		{src: "cast(x'6100' as text)", sqlite: s("a\x00"), err: expr.ErrInvalidText},
		{src: "cast(null as text)", sqlite: none},
		{src: "min(3, 1, 2)", sqlite: i(1)},
		{src: "max('a', 'b')", sqlite: s("b")},
		{src: "max(1, null)", sqlite: none},
		{src: "round(0.49999999999999994)", sqlite: r(0)},
		{src: "round(-0.4)", sqlite: r(0)},
		{src: "round(-0.004, 2)", sqlite: r(0)},
		{src: "round(-0.0)", sqlite: r(0)},
		{src: "round(-2.5)", sqlite: r(-3)},
		{src: "round(4503599627370495.5)", sqlite: r(4503599627370496)},
		{src: "round(0.285, 2)", sqlite: r(0.28)},
		{src: "abs(-0.0)", sqlite: r(0)},
		{src: "substr(x'', 1, 1)", sqlite: b("")},
		{src: "substring(x'', 0)", sqlite: b("")},
		{src: "substr('abc', -9223372036854775807 - 1)", sqlite: s("abc")},
		{src: "substr('abc', -9223372036854775807 - 1, 9223372036854775807)", sqlite: s("ab")},
		{src: "substr(x'616263', -9223372036854775807 - 1)", sqlite: b("abc")},
		{src: "cast('inf' as real)", sqlite: r(math.Inf(1)), err: expr.ErrNotFinite},
		{src: "cast(' -INF' as real)", sqlite: r(math.Inf(-1)), err: expr.ErrNotFinite},
		{src: "cast(x'2b496e6600ff' as real)", sqlite: r(math.Inf(1)), err: expr.ErrNotFinite},
		{src: "cast('inf ' as real)", sqlite: r(0)},
		{src: "cast('1e228951821647873' as real)", sqlite: r(10), err: expr.ErrNotFinite},
		{src: "cast(' -1.0e-228951821647873x' as real)", sqlite: r(-0.1), err: expr.ErrNotFinite},
		{src: "cast('0e228951821647873' as real)", sqlite: r(0)},
		{src: "cast('1e-9999999999999' as real)", sqlite: r(0)},
		{src: "cast('1e0000000001' as real)", sqlite: r(10)},
		{src: "cast('infinity' as real)", sqlite: r(0)},
		{src: "cast('- inf' as real)", sqlite: r(0)},
		{src: "cast('nan' as real)", sqlite: r(0)},
		{src: "cast('inf' as integer)", sqlite: i(0)},
		{src: "cast('1e-99999999999' as real)", sqlite: r(0)},
		{src: "min(0.0, -0.0)", sqlite: r(math.Copysign(0, -1))},
		{src: "max(-0.0, 0.0)", sqlite: r(math.Copysign(0, -1))},
	}
	o := newOracle(t)
	columns := row(integer(1), null(), float(0.5), null())
	columns[4] = null()
	for _, test := range tests {
		t.Run(fmt.Sprintf("should give what SQLite gives for %v", test.src), func(t *testing.T) {
			e, full, err := parse(test.src)
			is.NotError(t, err)
			sqliteValue, err := o.value(full[e.Span.Start:e.Span.End], columns, nil, maxLength)
			is.NotError(t, err)
			is.Equal(t, test.sqlite, sqliteValue, "SQLite's value")

			x, err := expr.Check(e, resolve)
			is.NotError(t, err)
			b, err := x.Bind(nil, maxLength, expr.Env{})
			is.NotError(t, err)
			v, err := b.Eval(columns)
			if test.err != nil {
				is.Error(t, test.err, err)
				return
			}
			is.NotError(t, err)
			is.Equal(t, test.sqlite, v)
		})
	}

	t.Run("should fail for abs of the smallest integer, as SQLite does", func(t *testing.T) {
		smallest := row(integer(math.MinInt64), null(), null(), null())
		_, err := o.value("abs(a)", smallest, nil, maxLength)
		is.Error(t, errIntegerOverflow, err)
		e, _, err := parse("abs(a)")
		is.NotError(t, err)
		x, err := expr.Check(e, resolve)
		is.NotError(t, err)
		b, err := x.Bind(nil, maxLength, expr.Env{})
		is.NotError(t, err)
		_, err = b.Eval(smallest)
		is.Error(t, expr.ErrAbsolute, err)
	})

	t.Run("should give bytes that do not change with those of the row", func(t *testing.T) {
		for _, src := range []string{"substr(x, 1, 2)", "cast(x as text)", "cast(x as blob)", "coalesce(substr(x, 1), y)"} {
			e, _, err := parse(src)
			is.NotError(t, err)
			x, err := expr.Check(e, resolve)
			is.NotError(t, err)
			b, err := x.Bind(nil, maxLength, expr.Env{})
			is.NotError(t, err)
			bytes := []byte("abc")
			columns := slices.Clone(columns)
			columns[5] = blob(bytes)
			v, err := b.Eval(columns)
			is.NotError(t, err)
			before := strings.Clone(v.String())
			copy(bytes, "xyz")
			is.Equal(t, before, v.String(), src)
		}
	})
}

func TestCheck_function(t *testing.T) {
	for _, test := range []struct {
		name string
		src  string
		args []*s4qlpb.Value
		what string
		at   string
	}{
		{name: "a column of an integer as text", src: "length(a)", what: "column of type INT in a call of length; write CAST(... AS TEXT)", at: "a)"},
		{name: "a column of a blob as text", src: "upper(x)", what: "column of type BLOB in a call of upper; write CAST(... AS TEXT)", at: "x)"},
		{name: "a column of text as a number", src: "abs(s)", what: "column of type TEXT in a call of abs; write CAST(... AS REAL)", at: "s)"},
		{name: "a column of a real as an integer", src: "substr(s, c)", what: "column of type REAL in a call of substr; write CAST(... AS INTEGER)", at: "c)"},
		{name: "arithmetic of a real as an integer", src: "substr(s, a + 0.5)", what: "real in a call of substr; write CAST(... AS INTEGER)", at: "a +"},
		{name: "a function of a real as an integer", src: "char(abs(c))", what: "real in a call of char; write CAST(... AS INTEGER)", at: "abs"},
		{name: "an argument of a number as text", src: "trim(s, ?)", args: []*s4qlpb.Value{integer(1)}, what: "argument 1 in a call of trim, which is an integer; write CAST(... AS TEXT)", at: "?"},
		{name: "an argument of text as an integer", src: "round(c, ?)", args: []*s4qlpb.Value{text("1")}, what: "argument 1 in a call of round, which is text; write CAST(... AS INTEGER)", at: "?"},
		{name: "a text and a blob of instr", src: "instr(s, x)", what: "text and a blob in a call of instr; write CAST(... AS TEXT) for the blob", at: "instr"},
		{name: "a part of a blob as text", src: "substr(x, 1) || 'a'", what: "blob in a concatenation", at: "substr(x"},
		{name: "values of two types of max", src: "max(a, c)", what: "an integer compared with a real in a call of max; write every argument with one type, such as 0.0 instead of 0 beside a real", at: "max"},
		{name: "values of several types of min", src: "min(coalesce(a, c), 1)", what: "integers and reals in a call of min; write every value that CASE or the function gives with one type, such as 0.0 instead of 0 beside a real", at: "min"},
	} {
		t.Run("should refuse "+test.name, func(t *testing.T) {
			e, full, err := parse(test.src)
			is.NotError(t, err)
			x, err := expr.Check(e, resolve)
			if err == nil {
				_, err = x.Bind(test.args, maxLength, expr.Env{})
			}
			ns, ok := errors.AsType[*stmt.NotSupportedError](err)
			is.True(t, ok, fmt.Sprint("a *stmt.NotSupportedError, and not ", err))
			is.Equal(t, test.what, ns.What)
			is.Equal(t, strings.Index(full, test.at), ns.Offset)
		})
	}
}

// computes reports whether e has a call of a function that [stmt.Function.Computes], or a CAST.
func computes(e stmt.Expression) bool {
	return e.Function.Computes() || slices.ContainsFunc(e.Operands, computes)
}

// storable reports whether s4ql has the text s: valid UTF-8 without the character NUL.
func storable(s string) bool {
	return utf8.ValidString(s) && !strings.Contains(s, "\x00")
}

// call gives SQLite's value of the call or the CAST e of the values args under the length limit, each
// bound to a parameter, or [errTooBig] or [errIntegerOverflow].
func (o *oracle) call(e stmt.Expression, args []expr.Value, limit int) (expr.Value, error) {
	src := e.Function.String() + "(" + strings.TrimSuffix(strings.Repeat("?, ", len(args)), ", ") + ")"
	if typ := e.Function.Cast(); typ != 0 {
		src = fmt.Sprintf("cast(? as %v)", typ)
	}
	values := make([]*s4qlpb.Value, len(args))
	for i, a := range args {
		values[i] = null()
		if n, ok := a.Integer(); ok {
			values[i] = integer(n)
		} else if f, ok := a.Real(); ok {
			values[i] = float(f)
		} else if s, ok := a.Text(); ok {
			values[i] = text(s)
		} else if b, ok := a.Blob(); ok {
			values[i] = blob(b)
		}
	}
	return o.value(src, slices.Repeat([]*s4qlpb.Value{null()}, len(schema)), values, limit)
}

// function is SQLite's value of the call or the CAST e for the values of its operands, or the error that
// SQLite gives for it, or that s4ql gives for a value that it does not have: a real that is not finite,
// and a text that is not [storable].
func (r *reference) function(e stmt.Expression) (expr.Value, *refError) {
	args := make([]expr.Value, len(e.Operands))
	name := e.Function.String()
	if typ := e.Function.Cast(); typ != 0 {
		name = fmt.Sprint("cast as ", typ)
	}
	classes := make([]string, len(args))
	for i, o := range e.Operands {
		v, err := r.value(o)
		if err != nil {
			return expr.Value{}, err
		}
		args[i], classes[i] = v, v.Type().String()
	}
	if e.Function != stmt.FuncChar {
		name += " of " + strings.Join(classes, ", ")
	}
	fail := func(kind error) (expr.Value, *refError) {
		r.tally(name + ": " + strings.TrimPrefix(kind.Error(), "s4ql: "))
		return expr.Value{}, &refError{kind: kind, node: e}
	}
	v, err := r.sqlite(e, args)
	switch {
	case err == errTooBig:
		return fail(expr.ErrTooLong)
	case err == errIntegerOverflow:
		return fail(expr.ErrAbsolute)
	case err != nil:
		panic(err)
	}
	if f, ok := v.Real(); ok && math.IsInf(f, 0) {
		return fail(expr.ErrNotFinite)
	}
	if e.Function.Cast() == stmt.TypeReal && wrapsExponent(args[0]) {
		v, err := fail(expr.ErrNotFinite)
		err.wraps = true
		return v, err
	}
	if s, ok := v.Text(); ok && !storable(s) {
		return fail(expr.ErrInvalidText)
	}
	r.tally(name)
	switch e.Function {
	case stmt.FuncInstr:
		if n, _ := v.Integer(); n > 1 {
			r.tally(name + ": after the first")
		}
	case stmt.FuncReplace, stmt.FuncTrim, stmt.FuncLtrim, stmt.FuncRtrim:
		if !v.Null() && v != args[0] {
			r.tally(name + ": changed")
		}
	}
	return v, nil
}

// extreme is the least or the greatest of the operands of the call e of min or max, or NULL, where all are
// computed.
func (r *reference) extreme(e stmt.Expression) (expr.Value, *refError) {
	name := e.Function.String()
	var best expr.Value
	null := false
	for i, o := range e.Operands {
		v, err := r.value(o)
		if err != nil {
			return expr.Value{}, err
		}
		if null = null || v.Null(); null {
			continue
		}
		c := 0
		if i > 0 {
			c = order(v, best)
		}
		if i == 0 || name == "min" && c <= 0 || name == "max" && c > 0 {
			best = v
		}
	}
	if null {
		r.tally(name + " with null")
		return expr.Value{}, nil
	}
	r.tally(fmt.Sprintf("%v of %v", name, best.Type()))
	return best, nil
}

// ofFunction is [classes.of] for a call or a CAST e of a function that [stmt.Function.Computes].
func (k *classes) ofFunction(e stmt.Expression) (map[string]bool, bool) {
	null := false
	var set map[string]bool
	for i, o := range e.Operands {
		s, n := k.of(o)
		null = null || n && e.Function.GivesNull(i)
		if i == 0 {
			set = s
		}
	}
	if typ := e.Function.Result(); typ != 0 {
		return map[string]bool{map[stmt.Type]string{stmt.TypeInteger: "integer", stmt.TypeReal: "real", stmt.TypeText: "text", stmt.TypeBlob: "blob"}[typ]: true}, null
	}
	if len(set) == 0 && e.Function == stmt.FuncAbs {
		return map[string]bool{"arithmetic": true}, null
	}
	return set, null
}

// edge is a value of the type t that is an edge of a function: a position, a number of digits, a code
// point; a half, and a real at the ends of the integers; a text that starts as a number does, that has
// characters of several bytes, spaces, or a letter of upper case that is not ASCII; and a blob that is
// not UTF-8.
func (w *choiceWriter) edge(t int) *s4qlpb.Value {
	switch t {
	case writeInteger:
		if w.r.IntN(3) > 0 {
			return integer(int64(w.r.IntN(9) - 4))
		}
		edges := []int64{math.MinInt64, math.MinInt64 + 1, math.MaxInt64, math.MinInt32, math.MaxInt32 + 1, 30, 31, 65, 97, 0x7f, 0x80, 0xe9, 0x7ff, 0x800, 0xd7ff, 0xd800, 0xdfff, 0xe000, 0xfffe, 0x10000, 0x10ffff, 0x110000}
		return integer(edges[w.r.IntN(len(edges))])
	case writeReal:
		if w.r.IntN(3) == 0 {
			return float((w.r.Float64() - 0.5) * math.Pow(10, float64(w.r.IntN(40)-12)))
		}
		edges := []float64{0.5, 1.5, 2.5, -0.5, -1.5, -0.25, 1.005, 2.675, 0.05, -0.04, 4503599627370495.5, 4503599627370497, 9223372036854774784, -9223372036854775808, 9223372036854775808, 1e300, -1e300, 5e-324, 1e15, 1e17, 0.1, 100, 123456.789}
		return float(edges[w.r.IntN(len(edges))])
	}
	pieces := []string{"a", "b", "ab", "A", "z", "é", "É", "ß", "€", "😀", " ", "  ", "\t", "\u00a0", "1", "0", "-", "+", ".", "e", "E5", "0x1F", "é", "12", "3.7", "9223372036854775807", "9223372036854775808", "1e400", "'"}
	if t == writeBlob {
		pieces = append(pieces, "\x00", "\xff", "\xc3", "\xa9", "\xe2\x82", "\xf0", "\xed\xa0\x80", "\xc0\x80", "\x80\x80")
	}
	var b strings.Builder
	if w.r.IntN(3) == 0 {
		// A number, with spaces before it and something after it.
		fmt.Fprint(&b, []string{"", " ", "\n\t"}[w.r.IntN(3)], []string{"", "-", "+"}[w.r.IntN(3)], w.r.IntN(200), []string{"", ".5", ".", "e2", "e-1", "e", "x"}[w.r.IntN(7)])
	}
	for range w.r.IntN(5) {
		b.WriteString(pieces[w.r.IntN(len(pieces))])
	}
	if w.limit > 0 && w.r.IntN(6) == 0 {
		for b.Len() < w.limit-w.r.IntN(4) {
			b.WriteString([]string{"a", "b", "ab"}[w.r.IntN(3)])
		}
	}
	s := b.String()
	if w.limit > 0 {
		s = s[:min(len(s), w.limit)]
	}
	if t == writeBlob {
		return blob([]byte(s))
	}
	return text(strings.ToValidUTF8(s, ""))
}

// function writes a call of one of the functions, or a CAST, that gives the type t, or min or max.
func (w *choiceWriter) function(t, depth int) {
	argument := func(t int) func() { return func() { w.bare(func() { w.expression(t, depth, asOperand) }) } }
	name := func(names ...string) string {
		n := names[w.r.IntN(len(names))]
		if w.r.IntN(4) == 0 {
			n = strings.ToUpper(n)
		}
		return n
	}
	either := func() int { return writeText + w.r.IntN(2) }
	more := func(least, most int, write func()) {
		for range least + w.r.IntN(most-least+1) {
			w.writes(", ", write)
		}
	}
	cast := func(names ...string) {
		w.writes(name("cast"), "(", argument(w.r.IntN(4)), " as ", name(names...), ")")
	}
	substr := func(t int) {
		w.writes(name("substr", "substring"), "(", argument(t), ", ", argument(writeInteger))
		more(0, 1, argument(writeInteger))
		w.writes(")")
	}
	if w.r.IntN(8) == 0 {
		w.writes(name("min", "max"), "(", argument(t))
		more(1, 3, argument(t))
		w.writes(")")
		return
	}
	switch t {
	case writeInteger:
		switch w.r.IntN(6) {
		case 0:
			w.writes(name("length", "octet_length"), "(", argument(either()), ")")
		case 1, 2:
			of := either()
			w.writes(name("instr"), "(", argument(of), ", ", argument(of), ")")
		case 3:
			w.writes(name("abs"), "(", argument(writeInteger), ")")
		case 4:
			w.writes(name("unicode"), "(", argument(writeText), ")")
		default:
			cast("integer", "int")
		}
	case writeReal:
		switch w.r.IntN(4) {
		case 0:
			w.writes(name("abs"), "(", argument(writeReal), ")")
		case 1:
			cast("real")
		default:
			w.writes(name("round"), "(", argument(w.r.IntN(2)))
			more(0, 1, argument(writeInteger))
			w.writes(")")
		}
	case writeText:
		switch w.r.IntN(8) {
		case 0:
			w.writes(name("upper"), "(", argument(writeText), ")")
		case 1:
			substr(writeText)
		case 2, 3:
			w.writes(name("replace"), "(", argument(writeText), ", ", argument(writeText), ", ", argument(writeText), ")")
		case 4, 5:
			w.writes(name("trim", "ltrim", "rtrim"), "(", argument(writeText))
			more(0, 1, argument(writeText))
			w.writes(")")
		case 6:
			if w.r.IntN(2) == 0 {
				w.writes(name("char"), "(", argument(writeInteger))
				more(0, 3, argument(writeInteger))
				w.writes(")")
				return
			}
			w.writes(name("typeof"), "(", argument(w.r.IntN(4)), ")")
		default:
			cast("text")
		}
	default:
		if w.r.IntN(3) > 0 {
			substr(writeBlob)
			return
		}
		cast("blob")
	}
}

// TestDifferential_function checks the functions against SQLite and [reference.function] with the cases
// of a [choiceWriter] that writes them, as [TestDifferential] does.
func TestDifferential_function(t *testing.T) {
	k := &checker{o: newOracle(t)}
	runs := map[string]map[string]int{}
	var names []string
	for seed := range uint64(8) {
		name := fmt.Sprint("seed ", seed+1)
		names = append(names, name)
		k.tally = map[string]int{}
		w := &choiceWriter{r: rand.New(rand.NewPCG(seed+1, 0xf17c)), functions: true}
		failures := 0
		for range 5000 {
			if failure := k.check(w.next()); failure != "" {
				t.Error(failure)
				if failures++; failures == 10 {
					t.FailNow()
				}
			}
		}
		others := 0
		for kind, n := range k.tally {
			if strings.HasPrefix(kind, "not a case") {
				others += n
				delete(k.tally, kind)
			}
		}
		// A type of another place, a literal NULL where a function takes none, or a literal zero as a
		// divisor, which the pass refuses by its text.
		is.True(t, others < 700, fmt.Sprint(others, " cases that the pass refuses"))
		runs[name] = k.tally
	}
	path := filepath.Join("testdata", "reached", t.Name())
	reached := stmttest.Reached{Kinds: path + ".kinds", Counts: path + ".tsv",
		Doc: "What each seed of TestDifferential_function of the evaluator reaches."}
	failures, err := reached.Check(names, runs)
	is.NotError(t, err)
	for _, failure := range failures {
		t.Error(failure)
	}
}

// wrapsExponent reports whether the text or blob v begins with a number whose exponent SQLite reads as a small
// one, since its arithmetic has 48 bits. s4ql takes the number for an infinity.
func wrapsExponent(v expr.Value) bool {
	text, ok := v.Text()
	if b, blob := v.Blob(); blob {
		text, ok = string(b), true
	}
	number := regexp.MustCompile(`^[ \t\n\v\f\r]*[+-]?([0-9]+\.?[0-9]*|\.[0-9]+)[eE][+-]?0*([1-9][0-9]{9,})`).FindStringSubmatch(text)
	if !ok || number == nil || strings.Trim(number[1], "0.") == "" {
		return false
	}
	var exponent uint64
	for _, c := range number[2] {
		exponent = exponent*10 + uint64(c-'0') + exponent&(0xff<<32)
	}
	return exponent&(1<<48-1) < 1e9
}
