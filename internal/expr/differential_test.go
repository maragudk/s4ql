package expr_test

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"math/big"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
	"maragu.dev/s4ql/internal/sql/token"
	"maragu.dev/s4ql/internal/sqlite"
	"maragu.dev/s4ql/internal/sqlite/clockvfs"
	"maragu.dev/s4ql/internal/sqlite/fixedrandom"
)

// The check of the evaluator against SQLite. An expression is the value of the assignment of
// `update t set k = ...`, which [stmt.Check] reads into the tree that the engine gives the
// evaluator, over a row of the columns of [schema] and the arguments of its parameters. For each,
// s4ql's answer is compared with SQLite's and with that of [reference], which computes it apart from
// the evaluator, with exact arithmetic: s4ql must give SQLite's value, of the same type and bit for
// bit, or an error that the reference justifies, and SQLite's answer for the operation that fails
// must show the quirk that s4ql refuses.

// schema of the row of every expression of the tests: the columns by name, at their positions.
var schema = []struct {
	name string
	typ  s4qlpb.Type
}{
	{"a", s4qlpb.Type_TYPE_INT}, {"b", s4qlpb.Type_TYPE_INTEGER}, {"c", s4qlpb.Type_TYPE_REAL}, {"d", s4qlpb.Type_TYPE_REAL},
	{"s", s4qlpb.Type_TYPE_TEXT}, {"x", s4qlpb.Type_TYPE_BLOB}, {"t", s4qlpb.Type_TYPE_TEXT}, {"y", s4qlpb.Type_TYPE_BLOB},
}

// maxLength is SQLite's default length limit, and its largest.
const maxLength = 1_000_000_000

// prefix of the statement that holds an expression of the tests, as the value of its assignment.
const prefix = "update t set k = "

// exprCase of the tests: the text of an expression, without [prefix], the row, which holds a value
// for each column of [schema], the arguments of its parameters, the length limit, or 0 for
// [maxLength], and the time of the statement, at which both s4ql and SQLite compute strftime, as a
// Julian day number times 86,400,000.
type exprCase struct {
	src   string
	row   []*s4qlpb.Value
	args  []*s4qlpb.Value
	limit int
	at    int64
}

// String of the case, for a message of a failure, with long texts shortened.
func (c exprCase) String() string {
	return fmt.Sprintf("%q with the row %v, the arguments %v, the limit %v, and the time %v", short(c.src), values(c.row), values(c.args), c.limit, c.at)
}

// short of the text s, for a message: s, or its first 200 bytes and its length.
func short(s string) string {
	if len(s) <= 200 {
		return s
	}
	return fmt.Sprintf("%v... (%v bytes)", s[:200], len(s))
}

// values as text, for a message: each as [expr.Value.String] writes it, with long texts and blobs
// shortened.
func values(vs []*s4qlpb.Value) string {
	texts := make([]string, len(vs))
	for i, v := range vs {
		texts[i] = short(valueOf(v).String())
	}
	return "[" + strings.Join(texts, ", ") + "]"
}

// valueOf v, an integer, a real, text, a blob, or NULL, as an [expr.Value].
func valueOf(v *s4qlpb.Value) expr.Value {
	switch v.WhichKind() {
	case s4qlpb.Value_Integer_case:
		return expr.IntegerValue(v.GetInteger())
	case s4qlpb.Value_Real_case:
		return expr.RealValue(v.GetReal())
	case s4qlpb.Value_Text_case:
		return expr.TextValue(v.GetText())
	case s4qlpb.Value_Blob_case:
		return expr.BlobValue(v.GetBlob())
	}
	return expr.Value{}
}

// integer, real, text, blob, and null values of a row or an argument.
func integer(i int64) *s4qlpb.Value {
	v := &s4qlpb.Value{}
	v.SetInteger(i)
	return v
}

func float(f float64) *s4qlpb.Value {
	v := &s4qlpb.Value{}
	v.SetReal(f)
	return v
}

func text(s string) *s4qlpb.Value {
	v := &s4qlpb.Value{}
	v.SetText(s)
	return v
}

func blob(b []byte) *s4qlpb.Value {
	v := &s4qlpb.Value{}
	v.SetBlob(b)
	return v
}

func null() *s4qlpb.Value {
	v := &s4qlpb.Value{}
	v.SetNull(&s4qlpb.Null{})
	return v
}

// errNoExpression is the error of [parse] for a statement that is not an assignment of an
// expression alone, without an aggregate, which an update does not take.
var errNoExpression = errors.New("not an update of one assignment of an expression")

// parse the text of an expression: its tree, as [stmt.Check] reads it as the value of the
// assignment of `update t set k = ...`, and the text of the statement, which its spans are of.
func parse(src string) (stmt.Expression, string, error) {
	full := prefix + src
	s, err := stmt.Check(full)
	if err != nil {
		return stmt.Expression{}, "", err
	}
	u, ok := s.(*stmt.Update)
	if !ok || len(u.Set) != 1 || u.Set[0].Value.Expression.HasAggregate() || u.Where != nil || u.Returning.Present() || u.Subqueries != nil || u.Table.Value != "t" ||
		u.Set[0].Column.Value != "k" || !u.Set[0].Value.Expression.Present() {
		return stmt.Expression{}, "", errNoExpression
	}
	return u.Set[0].Value.Expression, full, nil
}

// errNoSuchColumn is the error of [resolve] for a name that is not a column of [schema].
var errNoSuchColumn = errors.New("no such column")

// resolve the name n to its column of [schema].
func resolve(n stmt.Name) (expr.Column, error) {
	for i, c := range schema {
		if n.Fold() == c.name {
			return expr.Column{Position: i, Type: c.typ}, nil
		}
	}
	return expr.Column{}, errNoSuchColumn
}

// oracle asks SQLite for the value of an expression, with 'now' at the time of its clock.
type oracle struct {
	conn *sqlite.Conn
	vfs  *clockvfs.VFS
	// specs holds SQLite's text of each specifier of strftime alone, by the instant and the byte after
	// the %, as [oracle.specifier] gives them.
	specs map[int64]map[byte]string
}

// newOracle on a database in memory, through a VFS whose clock [oracle.setClock] sets, which the
// test closes, with the randomblob of [sqlite.Conn.AddTestRandomblob], whose bytes are those that
// [fixedrandom.Fill] gives s4ql.
func newOracle(t testing.TB) *oracle {
	t.Helper()
	vfs, err := clockvfs.New(time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := sqlite.OpenVFS(":memory:", vfs.Name())
	if err != nil {
		if closeErr := vfs.Close(); closeErr != nil {
			t.Error(closeErr)
		}
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := conn.Close(); err != nil {
			t.Error(err)
			return
		}
		if err := vfs.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := conn.AddTestRandomblob(); err != nil {
		t.Fatal(err)
	}
	return &oracle{conn: conn, vfs: vfs, specs: map[int64]map[byte]string{}}
}

// setClock of SQLite to the instant jd, a Julian day number times 86,400,000, which 'now' gives from
// the next step of a statement.
func (o *oracle) setClock(jd int64) {
	o.vfs.Set(instant(jd))
}

// specifier gives, for the instant jd, SQLite's text of the specifier %c of strftime alone, under no
// limit, or "" where SQLite gives NULL. It leaves the clock at jd.
func (o *oracle) specifier(jd int64) func(c byte) string {
	texts := o.specs[jd]
	if texts == nil {
		texts = map[byte]string{}
		o.specs[jd] = texts
	}
	return func(c byte) string {
		s, ok := texts[c]
		if !ok {
			row := []*s4qlpb.Value{null(), null(), null(), null(), text("%" + string([]byte{c})), null(), null(), null()}
			o.setClock(jd)
			v, err := o.value("strftime(s, 'now')", row, nil, maxLength)
			if err != nil {
				panic(err)
			}
			s, _ = v.Text()
			texts[c] = s
		}
		return s
	}
}

// errIntegerOverflow is the error of [oracle.value] where SQLite fails with `integer overflow`, as abs
// of the smallest integer does.
var errIntegerOverflow = errors.New("integer overflow")

// errTooBig is the error of [oracle.value] where SQLite fails with SQLITE_TOOBIG, `string or blob
// too big`.
var errTooBig = errors.New("string or blob too big")

// plainParameters gives the text src with a plain ? for each parameter with a number or a name, whose numbers
// would be those of the parameters that [oracle.value] binds the row to.
func plainParameters(src string) string {
	var b strings.Builder
	for _, tk := range token.Tokens(src) {
		if tk.Kind == token.Variable {
			b.WriteString("?")
			continue
		}
		b.WriteString(tk.Text(src))
	}
	return b.String()
}

// value that SQLite gives the expression of the text src over the row of the columns of [schema],
// with args bound to its parameters, in the order of the text, under the length limit: an integer, a
// real, which may be infinite, text, a blob, or NULL; or [errTooBig] where SQLite fails with
// SQLITE_TOOBIG. The columns are those of a common table expression, which have no affinity, so that
// each has the value of the row as it is.
func (o *oracle) value(src string, row, args []*s4qlpb.Value, limit int) (expr.Value, error) {
	src = plainParameters(src)
	names := make([]string, len(schema))
	params := make([]string, len(schema))
	for i, c := range schema {
		names[i], params[i] = c.name, fmt.Sprint("?", i+1)
	}
	// The result column has a name, since SQLite fails with `string or blob too big` for a column
	// whose name, the text of its expression, is longer than the limit.
	q := fmt.Sprintf("with v(%v) as (select %v) select %v as r from v", strings.Join(names, ", "), strings.Join(params, ", "), src)
	if err := o.conn.SetLengthLimit(limit); err != nil {
		return expr.Value{}, err
	}
	defer func() {
		_ = o.conn.SetLengthLimit(maxLength)
	}()
	s, err := o.conn.Prepare(q)
	if err != nil {
		return expr.Value{}, fmt.Errorf("prepare %q: %w", q, err)
	}
	defer func() {
		_ = s.Finalize()
	}()
	for i, v := range append(row[:len(row):len(row)], args...) {
		if err := bind(s, i+1, v); err != nil {
			return expr.Value{}, err
		}
	}
	ok, err := s.Step()
	if se, isSQLite := errors.AsType[*sqlite.Error](err); isSQLite && se.Code == 18 {
		return expr.Value{}, errTooBig
	} else if isSQLite && se.Code == 1 && se.Message == "integer overflow" {
		return expr.Value{}, errIntegerOverflow
	}
	if err != nil || !ok {
		return expr.Value{}, fmt.Errorf("step %q: %v, %w", q, ok, err)
	}
	switch s.ColumnType(0) {
	case sqlite.TypeInteger:
		return expr.IntegerValue(s.ColumnInt64(0)), nil
	case sqlite.TypeFloat:
		return expr.RealValue(s.ColumnDouble(0)), nil
	case sqlite.TypeText:
		return expr.TextValue(s.ColumnText(0)), nil
	case sqlite.TypeBlob:
		return expr.BlobValue(s.ColumnBlob(0)), nil
	case sqlite.TypeNull:
		return expr.Value{}, nil
	}
	return expr.Value{}, fmt.Errorf("%q gives a value of type %v", q, s.ColumnType(0))
}

// bind v to the parameter i of s.
func bind(s *sqlite.Stmt, i int, v *s4qlpb.Value) error {
	switch v.WhichKind() {
	case s4qlpb.Value_Integer_case:
		return s.BindInt64(i, v.GetInteger())
	case s4qlpb.Value_Real_case:
		return s.BindDouble(i, v.GetReal())
	case s4qlpb.Value_Text_case:
		return s.BindText(i, v.GetText())
	case s4qlpb.Value_Blob_case:
		return s.BindBlob(i, v.GetBlob())
	}
	return s.BindNull(i)
}

// refError of [reference]: the kind of the error, as [expr.Error] has it, and the node that fails.
type refError struct {
	kind error
	node stmt.Expression
	// wraps is whether SQLite gives a finite value for a CAST, since [wrapsExponent].
	wraps bool
}

// reference computes the value of an expression apart from the evaluator, by the rules that s4ql
// takes from SQLite: integers with math/big, exactly, which shows an overflow; reals as the real
// nearest to the exact result, which math/big computes, with the sign of a zero as IEEE 754 gives
// it; an integer operand of a real operation converted to the nearest real by math/big; - as 0
// minus its operand, as SQLite computes it; and text by the rules of [reference.text]. It counts
// what each node reaches with tally.
type reference struct {
	row, args []*s4qlpb.Value
	limit     int
	tally     func(kind string)
	// computed holds the value of each node that has one, by its span, which no two nodes of a tree
	// share.
	computed map[stmt.Span]expr.Value
	// at is the time of the statement, as a Julian day number times 86,400,000, and spec gives SQLite's
	// text of each specifier of strftime alone at that time, as [oracle.specifier] does.
	at   int64
	spec func(c byte) string
	// untaken reports whether an operand that is not taken makes a text longer than the limit.
	untaken bool
	// stopped reports whether the error is that of an element of IN after one that is equal.
	stopped bool
	// models holds the outcome of [modelStrftime] of each call of strftime that has one, by its span.
	models map[stmt.Span]strftimeModel
	// sqlite gives SQLite's value of the call or the CAST e of the arguments args, which
	// [stmt.Function.Computes], as [oracle.call] does.
	sqlite func(e stmt.Expression, args []expr.Value) (expr.Value, error)
}

// value of the node e: its value, or the error of the first of its nodes that fails, its operands
// before itself and the left before the right.
func (r *reference) value(e stmt.Expression) (expr.Value, *refError) {
	v, err := r.compute(e)
	if err == nil {
		r.computed[e.Span] = v
	}
	return v, err
}

func (r *reference) compute(e stmt.Expression) (expr.Value, *refError) {
	switch e.Kind {
	case stmt.ExprValue:
		switch v := e.Value.(type) {
		case stmt.Integer:
			return expr.IntegerValue(int64(v)), nil
		case stmt.Real:
			return expr.RealValue(float64(v)), nil
		case stmt.Text:
			return expr.TextValue(string(v)), nil
		case stmt.Blob:
			return expr.BlobValue(v), nil
		case stmt.Null:
			return expr.Value{}, nil
		}
		panic(fmt.Sprintf("a literal %#v", e.Value))
	case stmt.ExprParameter:
		return valueOf(r.args[e.Parameter-1]), nil
	case stmt.ExprColumn:
		c, err := resolve(e.Column)
		if err != nil {
			panic(err)
		}
		return valueOf(r.row[c.Position]), nil
	case stmt.ExprNegate:
		v, err := r.value(e.Operands[0])
		if err != nil {
			return expr.Value{}, err
		}
		if v.Null() {
			r.tally("- of null")
			return v, nil
		}
		if i, ok := v.Integer(); ok {
			n := new(big.Int).Neg(big.NewInt(i))
			if !n.IsInt64() {
				r.tally("- of integer: integer overflow")
				return expr.Value{}, &refError{kind: expr.ErrOverflow, node: e}
			}
			r.tally("- of integer")
			return expr.IntegerValue(n.Int64()), nil
		}
		f, _ := v.Real()
		if f == 0 {
			r.tally("- of real zero")
			return expr.RealValue(0), nil
		}
		r.tally("- of real")
		return expr.RealValue(-f), nil
	case stmt.ExprCase, stmt.ExprMatch, stmt.ExprAnd, stmt.ExprCompare, stmt.ExprIsNull, stmt.ExprIn:
		return r.choice(e)
	case stmt.ExprConcat, stmt.ExprCall:
		if e.Chooses() {
			return r.choice(e)
		}
		if e.Function.Computes() {
			return r.function(e)
		}
		if e.Function.Current() {
			return r.current(e)
		}
		return r.text(e)
	}
	l, err := r.value(e.Operands[0])
	if err != nil {
		return expr.Value{}, err
	}
	rv, err := r.value(e.Operands[1])
	if err != nil {
		if l.Null() {
			r.tally("an error on the right of null")
		}
		return expr.Value{}, err
	}
	op := e.Kind.String()
	pair := fmt.Sprintf("%v %v %v", l.Type(), op, rv.Type())
	if l.Null() || rv.Null() {
		r.tally(op + " with null")
		return expr.Value{}, nil
	}
	fail := func(kind error) (expr.Value, *refError) {
		r.tally(fmt.Sprintf("%v: %v", pair, strings.TrimPrefix(kind.Error(), "s4ql: ")))
		return expr.Value{}, &refError{kind: kind, node: e}
	}
	x, xInt := l.Integer()
	y, yInt := rv.Integer()
	if xInt && yInt {
		a, b := big.NewInt(x), big.NewInt(y)
		c := new(big.Int)
		switch e.Kind {
		case stmt.ExprAdd:
			c.Add(a, b)
		case stmt.ExprSubtract:
			c.Sub(a, b)
		case stmt.ExprMultiply:
			c.Mul(a, b)
		case stmt.ExprDivide:
			if b.Sign() == 0 {
				return fail(expr.ErrDivisionByZero)
			}
			// Quo truncates toward zero, as SQLite's integer division does.
			c.Quo(a, b)
		}
		if !c.IsInt64() {
			return fail(expr.ErrOverflow)
		}
		r.tally(pair)
		switch {
		case c.Int64() == math.MaxInt64:
			r.tally(pair + ": exactly the largest integer")
		case c.Int64() == math.MinInt64:
			r.tally(pair + ": exactly the smallest integer")
		}
		if e.Kind == stmt.ExprDivide && x == math.MinInt64 && y < -1 {
			r.tally("the smallest integer / a negative integer other than -1")
		}
		return expr.IntegerValue(c.Int64()), nil
	}
	fx, fy := r.float(l, "left"), r.float(rv, "right")
	if e.Kind == stmt.ExprDivide && fy == 0 {
		return fail(expr.ErrDivisionByZero)
	}
	a, b := new(big.Float).SetFloat64(fx), new(big.Float).SetFloat64(fy)
	// Exact for +, -, and *, whose results never need more bits, and enough that rounding the
	// quotient again to a float64 gives the nearest one.
	c := new(big.Float).SetPrec(2200)
	switch e.Kind {
	case stmt.ExprAdd:
		c.Add(a, b)
	case stmt.ExprSubtract:
		c.Sub(a, b)
	case stmt.ExprMultiply:
		c.Mul(a, b)
	case stmt.ExprDivide:
		c.Quo(a, b)
	}
	f, _ := c.Float64()
	if math.IsInf(f, 0) {
		return fail(expr.ErrNotFinite)
	}
	if c.Sign() == 0 {
		// An exact zero: of a sum, -0 only for -0 + -0 and -0 - 0, and of a product or a quotient,
		// negative if one operand is negative.
		negative := math.Signbit(fx) != math.Signbit(fy)
		switch e.Kind {
		case stmt.ExprAdd:
			negative = math.Signbit(fx) && math.Signbit(fy)
		case stmt.ExprSubtract:
			negative = math.Signbit(fx) && !math.Signbit(fy)
		}
		f = math.Copysign(0, map[bool]float64{true: -1, false: 1}[negative])
	}
	r.tally(pair)
	if f != 0 && math.Abs(f) < 0x1p-1022 {
		r.tally(pair + ": subnormal, not zero")
	}
	r.fused(e, f)
	return expr.RealValue(f), nil
}

// text of the concatenation or the call e, by the rules that s4ql takes from SQLite: || joins the
// bytes of its operands, and is NULL if one is NULL; lower changes the bytes A to Z to a to z, as
// [unicode.ToLower] changes them, and leaves every other byte, and NULL, as it is; hex writes each
// byte of a text or a blob in two digits, as [hex.EncodeToString] does, in upper case, and is the
// empty text for NULL; randomblob is the blob of [fixedrandom.Fill] of its length, an
// [expr.ErrRandomLength] for a length that is NULL or below 1, and an [expr.ErrTooLong] for one
// above the limit. SQLite refuses to make a text longer than the limit, and asks for one byte more
// than lower and hex give, for the NUL at its end. Both operands of || are computed, the left first,
// before it joins them.
func (r *reference) text(e stmt.Expression) (expr.Value, *refError) {
	l, err := r.value(e.Operands[0])
	if err != nil {
		return expr.Value{}, err
	}
	bytesOf := func(v expr.Value) []byte {
		if t, ok := v.Text(); ok {
			return []byte(t)
		}
		if b, ok := v.Blob(); ok {
			return b
		}
		if v.Null() {
			return nil
		}
		panic(fmt.Sprintf("%v in a text expression", v))
	}
	name := e.Function.String()
	if e.Kind == stmt.ExprConcat {
		name = "||"
	}
	// size is the length of what SQLite allocates for the result, which it refuses where it is larger
	// than the limit.
	fits := func(size int) *refError {
		switch {
		case size > r.limit:
			r.tally(name + ": text longer than the length limit")
			return &refError{kind: expr.ErrTooLong, node: e}
		case size == r.limit:
			r.tally(name + ": at the limit")
		}
		return nil
	}
	switch e.Function {
	case stmt.FuncLower:
		if l.Null() {
			r.tally("lower of null")
			return expr.Value{}, nil
		}
		b := bytesOf(l)
		if err := fits(len(b) + 1); err != nil {
			return expr.Value{}, err
		}
		changed, ascii := false, true
		for i, c := range b {
			if c >= utf8.RuneSelf {
				ascii = false
				continue
			}
			if lc := byte(unicode.ToLower(rune(c))); lc != c {
				b[i], changed = lc, true
			}
		}
		r.tally(fmt.Sprintf("lower of text, ASCII %v, changed %v", ascii, changed))
		if t, _ := l.Text(); strings.ContainsFunc(t, func(c rune) bool { return c >= utf8.RuneSelf && unicode.ToLower(c) != c }) {
			r.tally("lower of a letter that is not ASCII and has a lower case in Unicode")
		}
		return expr.TextValue(string(b)), nil
	case stmt.FuncHex:
		kind := "text"
		switch {
		case l.Null():
			kind = "null"
		case l.Type() == expr.TypeBlob:
			kind = "a blob"
		}
		b := bytesOf(l)
		if len(b) == 0 && !l.Null() {
			kind += " that is empty"
		}
		r.tally("hex of " + kind)
		if err := fits(2*len(b) + 1); err != nil {
			return expr.Value{}, err
		}
		return expr.TextValue(strings.ToUpper(hex.EncodeToString(b))), nil
	case stmt.FuncStrftime:
		return r.strftime(e, l)
	case stmt.FuncRandomblob:
		n, ok := l.Integer()
		switch {
		case l.Null():
			r.tally("randomblob of null")
			return expr.Value{}, &refError{kind: expr.ErrRandomLength, node: e}
		case !ok:
			panic(fmt.Sprintf("%v as the length of randomblob", l))
		case n < 1:
			r.tally("randomblob of a length below 1")
			return expr.Value{}, &refError{kind: expr.ErrRandomLength, node: e}
		}
		// SQLite asks for the bytes of the blob alone, with no byte for a NUL.
		if err := fits(int(n)); err != nil {
			return expr.Value{}, err
		}
		r.tally("randomblob of a length from 1")
		b := make([]byte, n)
		fixedrandom.Fill(b)
		return expr.BlobValue(b), nil
	}
	rv, err := r.value(e.Operands[1])
	if err != nil {
		if l.Null() {
			r.tally("||: an error on the right of null")
		}
		return expr.Value{}, err
	}
	if l.Null() || rv.Null() {
		r.tally("|| with null")
		return expr.Value{}, nil
	}
	a, b := bytesOf(l), bytesOf(rv)
	if err := fits(len(a) + len(b)); err != nil {
		return expr.Value{}, err
	}
	switch {
	case len(a) == 0 && len(b) == 0:
		r.tally("|| of two empty texts")
	case len(a) == 0 || len(b) == 0:
		r.tally("|| with an empty text")
	default:
		r.tally("|| of two texts")
	}
	return expr.TextValue(string(append(a, b...))), nil
}

// current value of the call e of date, time, datetime, unixepoch, or julianday, from Go's calendar: a
// date with the year in four digits after its sign, the time of day in whole seconds, both, the seconds
// since the Unix epoch, rounded down, or the real nearest to the Julian day number; or an
// [expr.ErrTimeRange] outside SQLite's range.
func (r *reference) current(e stmt.Expression) (expr.Value, *refError) {
	name := e.Function.String()
	if r.at < 1 || r.at > 464269060799999 {
		r.tally(name + ": time outside the range")
		return expr.Value{}, &refError{kind: expr.ErrTimeRange, node: e}
	}
	at := instant(r.at)
	r.tally(fmt.Sprintf("%v, year below 0 %v", name, at.Year() < 0))
	date := fmt.Sprintf("%04d-%v", at.Year(), at.Format("01-02"))
	if at.Year() < 0 {
		date = fmt.Sprintf("-%04d-%v", -at.Year(), at.Format("01-02"))
	}
	switch e.Function {
	case stmt.FuncDate:
		return expr.TextValue(date), nil
	case stmt.FuncTime:
		return expr.TextValue(at.Format(time.TimeOnly)), nil
	case stmt.FuncDatetime:
		return expr.TextValue(date + " " + at.Format(time.TimeOnly)), nil
	case stmt.FuncUnixepoch:
		return expr.IntegerValue(at.Unix()), nil
	}
	f, _ := new(big.Rat).SetFrac64(r.at, 86_400_000).Float64()
	return expr.RealValue(f), nil
}

// strftime of the call e of the format l, at the time of the statement: NULL for a format that is
// NULL; an [expr.ErrTimeRange] for a time outside SQLite's range, from 1 to 464269060799999; and
// otherwise what [modelStrftime] gives from SQLite's text of each specifier alone, with an
// [expr.ErrTooLong] where SQLite's buffer fails with an allocator that gives no more than it is asked
// for.
func (r *reference) strftime(e stmt.Expression, l expr.Value) (expr.Value, *refError) {
	if l.Null() {
		r.tally("strftime of null")
		return expr.Value{}, nil
	}
	if r.at < 1 || r.at > 464269060799999 {
		r.tally("strftime: time outside the range")
		return expr.Value{}, &refError{kind: expr.ErrTimeRange, node: e}
	}
	format, _ := l.Text()
	m := modelStrftime(format, r.limit, r.spec)
	r.models[e.Span] = m
	if strings.Contains(strings.ReplaceAll(format, "%%", ""), "%J") && r.at%84375 == 0 && r.at > 1_000_000*86_400_000 {
		r.tally("strftime: %J at a tie")
	}
	switch {
	case m.null:
		r.tally("strftime: NULL")
		return expr.Value{}, nil
	case m.strict && !m.rounded:
		r.tally("strftime: fails where SQLite's allocator gives room")
		return expr.Value{}, &refError{kind: expr.ErrTooLong, node: e}
	case m.strict && len(m.text) < r.limit:
		r.tally("strftime: fails for the room of %f or %J")
		return expr.Value{}, &refError{kind: expr.ErrTooLong, node: e}
	case m.strict:
		r.tally("strftime: text longer than the length limit")
		return expr.Value{}, &refError{kind: expr.ErrTooLong, node: e}
	}
	r.tally("strftime of text")
	return expr.TextValue(m.text), nil
}

// float of v, an integer or a real, for an operation of reals: the real itself, or the real nearest
// to the integer, the even one of two that are as near, which side counts as a conversion.
func (r *reference) float(v expr.Value, side string) float64 {
	if f, ok := v.Real(); ok {
		return f
	}
	i, _ := v.Integer()
	f, accuracy := new(big.Float).SetInt64(i).Float64()
	r.tally("integer converted to real on the " + side)
	if accuracy != big.Exact {
		r.tally("integer converted to real inexactly")
	}
	return f
}

// fused counts, for a sum or a difference e with the real result f of which an operand is a
// product of reals, whether one instruction that fused the two would give another result, which
// SQLite never gives.
func (r *reference) fused(e stmt.Expression, f float64) {
	if e.Kind != stmt.ExprAdd && e.Kind != stmt.ExprSubtract {
		return
	}
	for k, m := range e.Operands {
		other := e.Operands[1-k]
		if m.Kind != stmt.ExprMultiply {
			continue
		}
		x, okX := r.computed[m.Operands[0].Span].Real()
		y, okY := r.computed[m.Operands[1].Span].Real()
		z, okZ := r.computed[other.Span].Real()
		if !okX || !okY || !okZ {
			continue
		}
		switch {
		case e.Kind == stmt.ExprSubtract && k == 0:
			z = -z
		case e.Kind == stmt.ExprSubtract:
			x = -x
		}
		if g := math.FMA(x, y, z); math.Float64bits(g) != math.Float64bits(f) && !math.IsInf(g, 0) {
			r.tally("a fused multiply and add would differ")
		}
	}
}

// parametersOf e: the numbers of its parameters, in the order of the text.
func parametersOf(e stmt.Expression) []int {
	if e.Kind == stmt.ExprParameter {
		return []int{e.Parameter}
	}
	var ps []int
	for _, o := range e.Operands {
		ps = append(ps, parametersOf(o)...)
	}
	return ps
}

// argumentsOf the parameters of e, which are numbered in the statement, from args, the arguments of
// the statement, in the order of the text of e, as SQLite numbers the parameters of e alone.
func argumentsOf(e stmt.Expression, args []*s4qlpb.Value) []*s4qlpb.Value {
	var as []*s4qlpb.Value
	for _, n := range parametersOf(e) {
		as = append(as, args[n-1])
	}
	return as
}

// refusalOf the case c with the tree e: the refusal that s4ql must give, at [expr.Check] for the
// first column in the order of the text of a type that its place does not take, or else at
// [expr.Program.Bind] for the first parameter whose argument is of such a type; and whether it comes
// at the check. Arithmetic takes integers and reals, ||, lower, and strftime take text, hex takes
// text and blobs, and the length of randomblob integers, and NULL from an argument meets each; a
// column alone takes every type. A length of randomblob of arithmetic whose type is real is refused
// too, after the arguments before it in the order of the nodes, at the check for an expression
// without a parameter and at the binding otherwise.
func refusalOf(e stmt.Expression, c exprCase) (*stmt.NotSupportedError, bool) {
	var column, argument *stmt.NotSupportedError
	// typeOf the operand of arithmetic e, as the evaluator types it: "null" if an operand is a
	// parameter of NULL, else "real" if one is a real, and "integer" otherwise.
	var typeOf func(e stmt.Expression) string
	typeOf = func(e stmt.Expression) string {
		switch e.Kind {
		case stmt.ExprValue:
			if _, ok := e.Value.(stmt.Real); ok {
				return "real"
			}
			return "integer"
		case stmt.ExprColumn:
			if col, _ := resolve(e.Column); col.Type == s4qlpb.Type_TYPE_REAL {
				return "real"
			}
			return "integer"
		case stmt.ExprParameter:
			switch c.args[e.Parameter-1].WhichKind() {
			case s4qlpb.Value_Null_case:
				return "null"
			case s4qlpb.Value_Real_case:
				return "real"
			}
			return "integer"
		case stmt.ExprCall:
			if e.Function == stmt.FuncJulianday {
				return "real"
			}
			return "integer"
		}
		types := []string{}
		for _, o := range e.Operands {
			types = append(types, typeOf(o))
		}
		switch {
		case slices.Contains(types, "null"):
			return "null"
		case slices.Contains(types, "real"):
			return "real"
		}
		return "integer"
	}
	var walk func(e stmt.Expression, place string)
	walk = func(e stmt.Expression, place string) {
		takes := map[string][]string{
			"in arithmetic":               {"INT", "INTEGER", "REAL", "an integer", "a real"},
			"in a concatenation":          {"TEXT", "text"},
			"in a call of lower":          {"TEXT", "text"},
			"in a call of hex":            {"TEXT", "BLOB", "text", "a blob"},
			"in a call of strftime":       {"TEXT", "text"},
			"as the length of randomblob": {"INT", "INTEGER", "an integer"},
		}[place]
		switch e.Kind {
		case stmt.ExprColumn:
			col, _ := resolve(e.Column)
			t := strings.TrimPrefix(col.Type.String(), "TYPE_")
			if column == nil && place != "" && !slices.Contains(takes, t) {
				column = &stmt.NotSupportedError{What: fmt.Sprintf("column of type %v %v", t, place), Offset: e.Span.Start}
			}
		case stmt.ExprParameter:
			var which string
			switch c.args[e.Parameter-1].WhichKind() {
			case s4qlpb.Value_Integer_case:
				which = "an integer"
			case s4qlpb.Value_Real_case:
				which = "a real"
			case s4qlpb.Value_Text_case:
				which = "text"
			case s4qlpb.Value_Blob_case:
				which = "a blob"
			}
			if place == "" {
				place, takes = "in arithmetic", []string{"an integer", "a real"}
			}
			if argument == nil && which != "" && !slices.Contains(takes, which) {
				argument = &stmt.NotSupportedError{What: fmt.Sprintf("argument %v %v, which is %v", e.Parameter, place, which), Offset: e.Span.Start}
			}
		}
		place = "in arithmetic"
		switch {
		case e.Kind == stmt.ExprConcat:
			place = "in a concatenation"
		case e.Kind == stmt.ExprCall && e.Function == stmt.FuncRandomblob:
			place = "as the length of randomblob"
		case e.Kind == stmt.ExprCall:
			place = "in a call of " + e.Function.String()
		}
		for _, o := range e.Operands {
			walk(o, place)
		}
		if e.Kind == stmt.ExprCall && e.Function == stmt.FuncRandomblob && argument == nil && column == nil {
			if length := e.Operands[0]; typeOf(length) == "real" {
				argument = &stmt.NotSupportedError{What: "real as the length of randomblob", Offset: length.Span.Start}
			}
		}
	}
	walk(e, "")
	if column != nil {
		return column, true
	}
	return argument, len(parametersOf(e)) == 0 && argument != nil
}

// checker of cases: the oracle, and the tally of what the cases reach.
type checker struct {
	o     *oracle
	tally map[string]int
}

// check the case c, and give what fails, or "" if nothing does. The tree of c is that of [parse],
// which must take it, and its columns must be those of [schema], and its arguments as many as its
// parameters; for a case that is none of these, check gives "" and counts it as "not a case", which
// only the fuzz test gives.
func (k *checker) check(c exprCase) string {
	e, full, err := parse(c.src)
	if err != nil {
		k.tally["not a case: "+err.Error()]++
		return ""
	}
	for _, n := range parametersOf(e) {
		if n > len(c.args) {
			k.tally["not a case: too few arguments"]++
			return ""
		}
	}
	unknown := false
	walkColumns(e, func(n stmt.Name) {
		if _, err := resolve(n); err != nil {
			unknown = true
		}
	})
	if unknown {
		x, err := expr.Check(e, resolve)
		if !errors.Is(err, errNoSuchColumn) {
			return fmt.Sprintf("%v: the check gives %v and %v, and not the error of resolve", c, x, err)
		}
		k.tally["not a case: no such column"]++
		return ""
	}
	// SQLite's 'now' and s4ql's time of the statement are the time of the case.
	k.o.setClock(c.at)
	clock := clockAt(instant(c.at))

	limit := c.limit
	if limit == 0 {
		limit = maxLength
	}
	for _, v := range slices.Concat(c.row, c.args) {
		if len(v.GetText()) > limit || len(v.GetBlob()) > limit {
			// SQLite refuses to bind it.
			k.tally["not a case: a value longer than the limit"]++
			return ""
		}
	}
	if chooses(e) || computes(e) {
		return k.checkChoice(c, e, full, limit, clock)
	}
	refusal, atCheck := refusalOf(e, c)
	x, err := expr.Check(e, resolve)
	if atCheck {
		var ns *stmt.NotSupportedError
		if !errors.As(err, &ns) || *ns != *refusal || !errors.Is(err, stmt.ErrNotSupported) {
			return fmt.Sprintf("%v: the check gives %v, and not %v", c, err, refusal)
		}
		k.tally["case: refused, "+refusal.What]++
		return ""
	}
	if err != nil {
		return fmt.Sprintf("%v: the check gives %v", c, err)
	}
	b, err := x.Bind(c.args, limit, expr.Env{Now: clock, Random: fixedrandom.Fill})
	if refusal != nil {
		var ns *stmt.NotSupportedError
		if !errors.As(err, &ns) || *ns != *refusal || !errors.Is(err, stmt.ErrNotSupported) {
			return fmt.Sprintf("%v: the binding gives %v, and not %v", c, err, refusal)
		}
		kind := refusal.What
		if rest, ok := strings.CutPrefix(kind, "argument "); ok {
			// The kind without the number of the argument.
			kind = "argument " + rest[strings.Index(rest, " ")+1:]
		}
		k.tally["case: refused, "+kind]++
		return ""
	}
	if long := longLiteral(e, limit); long != nil {
		// SQLite fails for a text literal longer than the limit, and reads a blob literal as NULL.
		var ee *expr.Error
		if !errors.As(err, &ee) || ee.Kind != expr.ErrTooLong || ee.Op != stmt.ExprValue || ee.Span != long.Span {
			return fmt.Sprintf("%v: the binding gives %v, and not %v at the literal at %v", c, err, expr.ErrTooLong, long.Span.Start)
		}
		quirk, err := k.o.value(full[long.Span.Start:long.Span.End], nil, nil, limit)
		_, isText := long.Value.(stmt.Text)
		if isText && err != errTooBig || !isText && (err != nil || !quirk.Null()) {
			return fmt.Sprintf("%v: SQLite gives %v and %v for the literal at %v", c, short(quirk.String()), err, long.Span.Start)
		}
		k.tally[fmt.Sprintf("case: literal longer than the limit, text %v", isText)]++
		return ""
	}
	if err != nil {
		return fmt.Sprintf("%v: the binding gives %v", c, err)
	}
	if typ, ok := x.Type(); ok != (len(parametersOf(e)) == 0) || ok && typ != b.Type() {
		return fmt.Sprintf("%v: the program has the type %v, %v, and the bound one %v", c, typ, ok, b.Type())
	}
	return k.compare(c, e, full, limit, b)
}

// compare the value of b, the tree e of the case c in the statement full, bound to its arguments, with
// that of [reference] and of SQLite under the limit, and give what differs, or "".
func (k *checker) compare(c exprCase, e stmt.Expression, full string, limit int, b expr.Bound) string {
	got, gotErr := b.Eval(c.row)

	ref := &reference{row: c.row, args: c.args, limit: limit, tally: func(kind string) { k.tally[kind]++ }, computed: map[stmt.Span]expr.Value{},
		at: c.at, spec: k.o.specifier(c.at), models: map[stmt.Span]strftimeModel{},
		sqlite: func(e stmt.Expression, args []expr.Value) (expr.Value, error) { return k.o.call(e, args, limit) }}
	want, wantErr := ref.value(e)
	if wantErr != nil {
		var ee *expr.Error
		node := wantErr.node
		if !errors.As(gotErr, &ee) || ee.Kind != wantErr.kind || ee.Span != node.Span || ee.Op != node.Kind || ee.Function != node.Function ||
			!errors.Is(gotErr, expr.ErrEvaluation) || !errors.Is(gotErr, wantErr.kind) {
			return fmt.Sprintf("%v: s4ql gives %v and %v, where %v is due at %q", c, short(got.String()), gotErr, wantErr.kind, short(full[node.Span.Start:node.Span.End]))
		}
		// SQLite's answer for the operation that fails shows the quirk that s4ql refuses: a real
		// from integer operands for an overflow, NULL from operands that are not NULL for a
		// division by zero, an infinity for a real result that is not finite, and NULL for a time
		// outside the range, but for a call without 'now' after 9999. For a text longer than
		// the limit, SQLite fails, for the operation and for the whole expression, which computes
		// every operand of every operation; but for strftime where SQLite's allocator alone gives it
		// the room, where SQLite gives the text.
		quirk, err := k.o.value(full[node.Span.Start:node.Span.End], c.row, argumentsOf(node, c.args), limit)
		if m, ok := ref.models[node.Span]; ok && wantErr.kind == expr.ErrTooLong && !m.rounded {
			if err != nil || quirk != expr.TextValue(m.text) {
				return fmt.Sprintf("%v: SQLite gives %v and %v for %q, where its allocator gives room for the text %q", c, short(quirk.String()), err, short(full[node.Span.Start:node.Span.End]), short(m.text))
			}
			k.tally["case: strftime fails where SQLite's allocator gives room"]++
			return ""
		}
		oneArgAfter9999 := wantErr.kind == expr.ErrTimeRange && c.at > 464269060799999 && !hasNow(full, node)
		if node.Kind == stmt.ExprIn {
			// SQLite fails only where it keeps the elements in an index, which its planner chooses.
			k.tally["case: element of IN longer than the record limit"]++
			return ""
		}
		if wantErr.kind == expr.ErrTooLong {
			whole, wholeErr := k.o.value(full[e.Span.Start:e.Span.End], c.row, argumentsOf(e, c.args), limit)
			if err == errTooBig && wholeErr == nil && ref.stopped {
				k.tally["case: an element of IN after an equal one fails"]++
				return ""
			}
			if err != errTooBig || wholeErr != errTooBig {
				return fmt.Sprintf("%v: SQLite gives %v and %v for %q, and %v and %v for the whole, which fails with %v in s4ql", c,
					short(quirk.String()), err, short(full[node.Span.Start:node.Span.End]), short(whole.String()), wholeErr, wantErr.kind)
			}
		} else if wantErr.kind == expr.ErrAbsolute {
			if err != errIntegerOverflow {
				return fmt.Sprintf("%v: SQLite gives %v and %v for %q", c, quirk, err, short(full[node.Span.Start:node.Span.End]))
			}
		} else if err != nil && (!oneArgAfter9999 || err != errTooBig) {
			// After 9999, SQLite computes strftime(format) from a date of no time at all, and its text
			// may be too long.
			return fmt.Sprintf("%v: %v", c, err)
		}
		f, isReal := quirk.Real()
		var shown bool
		switch wantErr.kind {
		case expr.ErrOverflow:
			shown = isReal
		case expr.ErrDivisionByZero:
			shown = quirk.Null()
		case expr.ErrNotFinite:
			shown = isReal && (math.IsInf(f, 0) || wantErr.wraps)
		case expr.ErrTooLong, expr.ErrAbsolute:
			shown = true
		case expr.ErrInvalidText:
			s, isText := quirk.Text()
			shown = isText && !storable(s)
		case expr.ErrTimeRange:
			_, isText := quirk.Text()
			shown = quirk.Null() || oneArgAfter9999 && (err == errTooBig || isText || node.Function.Current())
		case expr.ErrRandomLength:
			b, isBlob := quirk.Blob()
			shown = isBlob && len(b) == 1
		}
		if !shown {
			return fmt.Sprintf("%v: SQLite gives %v for %q, which fails with %v in s4ql", c, quirk, full[node.Span.Start:node.Span.End], wantErr.kind)
		}
		k.tally[fmt.Sprintf("case: %v", strings.TrimPrefix(wantErr.kind.Error(), "s4ql: "))]++
		return ""
	}
	sqliteValue, err := k.o.value(full[e.Span.Start:e.Span.End], c.row, argumentsOf(e, c.args), limit)
	if err == errTooBig && ref.untaken {
		// SQLite computes a constant part of an operand before it tests what decides whether it is taken.
		k.tally["case: SQLite fails for an operand that is not taken"]++
		sqliteValue, err = k.o.value(full[e.Span.Start:e.Span.End], c.row, argumentsOf(e, c.args), maxLength)
	}
	if err != nil {
		return fmt.Sprintf("%v: %v", c, err)
	}
	if sqliteValue != want {
		return fmt.Sprintf("%v: SQLite gives %v, and the reference %v", c, short(sqliteValue.String()), short(want.String()))
	}
	if gotErr != nil || got != want {
		return fmt.Sprintf("%v: s4ql gives %v and %v, and SQLite %v", c, short(got.String()), gotErr, short(want.String()))
	}
	several := b.Type() == expr.TypeMixed || b.Type() == expr.TypeNumber && (got.Type() == expr.TypeInteger || got.Type() == expr.TypeReal)
	if !got.Null() && got.Type() != b.Type() && !several {
		return fmt.Sprintf("%v: s4ql gives %v of the type %v", c, got, b.Type())
	}
	kind := "case: " + got.Type().String()
	if f, ok := got.Real(); ok && f == 0 {
		kind += map[bool]string{true: " -0.0", false: " 0.0"}[math.Signbit(f)]
	}
	k.tally[kind]++
	if e.Kind == stmt.ExprColumn {
		k.tally["case: column alone"]++
	}
	if depth(e) > 900 {
		k.tally["case: deeper than 900"]++
	}
	return ""
}

// hasNow reports whether the call node of a function of date and time in full has the argument 'now'.
func hasNow(full string, node stmt.Expression) bool {
	start := node.Span.Start
	if !node.Function.Current() {
		start = node.Operands[0].Span.End
	}
	return slices.ContainsFunc(token.Tokens(full[start:node.Span.End]), func(tk token.Token) bool { return tk.Kind == token.String })
}

// longLiteral of e: the first literal in the order of the text that is a text or a blob longer than
// limit, or nil.
func longLiteral(e stmt.Expression, limit int) *stmt.Expression {
	switch v := e.Value.(type) {
	case stmt.Text:
		if len(v) > limit {
			return &e
		}
	case stmt.Blob:
		if len(v) > limit {
			return &e
		}
	}
	for _, o := range e.Operands {
		if l := longLiteral(o, limit); l != nil {
			return l
		}
	}
	return nil
}

// depth of e, as the pass counts it: 1 for a leaf, and one more than its deepest operand for an
// operator or a call.
func depth(e stmt.Expression) int {
	d := 0
	for _, o := range e.Operands {
		d = max(d, depth(o))
	}
	return d + 1
}

// walkColumns of e, the names of its columns in the order of the text.
func walkColumns(e stmt.Expression, f func(stmt.Name)) {
	if e.Kind == stmt.ExprColumn {
		f(e.Column)
	}
	for _, o := range e.Operands {
		walkColumns(o, f)
	}
}

// The number of seeds of [TestDifferential], and of cases of each: 3,600 of every kind but strftime
// and randomblob, 720 of strftime, which are every sixth of those, and 540 of randomblob, which are
// every ninth case; and after them the cases of [generator.currentCase].
const (
	differentialSeeds        = 8
	differentialCases        = 4860
	differentialCurrentCases = 600
)

// TestDifferential checks the evaluator against SQLite and [reference] with the cases of
// [generator], each seed a run of its own, and checks that the runs reach the kinds of
// testdata/reached/TestDifferential.kinds, as [stmttest.Reached] says: each operator with each pair
// of the types of its operands, each error of each, NULL, both sides of the conversion of an integer
// to a real, and a fused instruction that would give another result.
func TestDifferential(t *testing.T) {
	k := &checker{o: newOracle(t)}
	runs := map[string]map[string]int{}
	var names []string
	for seed := uint64(1); seed <= differentialSeeds; seed++ {
		name := fmt.Sprint("seed ", seed)
		names = append(names, name)
		k.tally = map[string]int{}
		g := newGenerator(seed)
		failures := 0
		for i := range differentialCases + differentialCurrentCases {
			next := g.next
			if i >= differentialCases {
				next = g.currentCase
			}
			if failure := k.check(next()); failure != "" {
				t.Error(failure)
				if failures++; failures == 10 {
					t.FailNow()
				}
			}
		}
		for kind, n := range k.tally {
			if strings.HasPrefix(kind, "not a case") {
				t.Errorf("%v gives %v cases that are %v", name, n, kind)
			}
		}
		runs[name] = k.tally
	}
	path := filepath.Join("testdata", "reached", t.Name())
	reached := stmttest.Reached{Kinds: path + ".kinds", Counts: path + ".tsv",
		Doc: "What each seed of TestDifferential of the evaluator reaches."}
	failures, err := reached.Check(names, runs)
	is.NotError(t, err)
	for _, failure := range failures {
		t.Error(failure)
	}
}

// FuzzExpr checks the evaluator against SQLite and [reference], as [TestDifferential] does, for the
// text of an expression, the values of the columns of the row and the arguments, which [decode]
// reads, and the length limit, which is 0 for [maxLength], and otherwise from 30, SQLite's least,
// to 4,000 bytes, and the time of the statement, a Julian day number times 86,400,000, which is at
// itself from -999 to 10 milliseconds after the last instant that SQLite takes, and otherwise an
// instant that it takes. A text that is not an expression over [schema] alone is no case, and
// neither is a value longer than the limit, nor a text with more than eight calls of hex. A parameter
// with a number or a name is checked as a plain ?. A text that
// names randomblob has a limit of 4,000 bytes where it would have the default. The seeds
// are cases of [generator], but its deep trees, and the inputs in testdata/fuzz/FuzzExpr.
func FuzzExpr(f *testing.F) {
	g := newGenerator(1)
	for range 300 {
		c := g.next()
		if len(c.src) > 2000 {
			// The deep trees, which are slow to mutate.
			continue
		}
		limit := uint16(0)
		if c.limit > 0 {
			limit = uint16(1 + c.limit - 30)
		}
		f.Add(c.src, encode(c.row), encode(c.args), limit, c.at)
	}
	w := &choiceWriter{r: rand.New(rand.NewPCG(1, 0xf022))}
	for range 100 {
		if c := w.next(); len(c.src) < 1000 {
			limit := uint16(0)
			if c.limit > 0 {
				limit = uint16(1 + c.limit - 30)
			}
			f.Add(c.src, encode(c.row), encode(c.args), limit, c.at)
		}
	}
	fw := &choiceWriter{r: rand.New(rand.NewPCG(1, 0xf023)), functions: true}
	for range 300 {
		if c := fw.next(); len(c.src) < 1000 {
			f.Add(c.src, encode(c.row), encode(c.args), uint16(max(0, 1+c.limit-30)), c.at)
		}
	}
	for range 60 {
		c := g.currentCase()
		f.Add(c.src, encode(c.row), encode(c.args), uint16(max(0, 1+c.limit-30)), c.at)
	}
	f.Add("cast('1e0000000001' as real)", encode([]*s4qlpb.Value{null(), null(), null(), null(), null(), null()}), []byte(nil), uint16(0), int64(0))
	f.Add("cast('1e-228951821647873' as real)", encode([]*s4qlpb.Value{null(), null(), null(), null(), null(), null()}), []byte(nil), uint16(0), int64(0))
	f.Add("'m_' || lower(hex(x))", encode([]*s4qlpb.Value{null(), null(), null(), null(), null(), blob([]byte("\x00\x01\xfeZ"))}), []byte(nil), uint16(0), int64(0))
	f.Add("hex(? || s)", []byte(nil), encode([]*s4qlpb.Value{text("aÀ")}), uint16(0), int64(0))
	f.Add("lower(strftime(s || ?, 'now'))", []byte(nil), encode([]*s4qlpb.Value{text("%Y")}), uint16(0), int64(212663059284375))
	f.Add("'m_' || lower(hex(randomblob(16)))", []byte(nil), []byte(nil), uint16(0), int64(0))
	f.Add("hex(randomblob(a + ?))", encode([]*s4qlpb.Value{integer(-1)}), encode([]*s4qlpb.Value{integer(1)}), uint16(1), int64(0))
	f.Add("randomblob(-b)", encode([]*s4qlpb.Value{null(), integer(-31)}), []byte(nil), uint16(1), int64(0))
	f.Add("randomblob(?)", []byte(nil), encode([]*s4qlpb.Value{null()}), uint16(0), int64(0))
	f.Add("randomblob(a * 2)", encode([]*s4qlpb.Value{integer(math.MaxInt64 / 2)}), []byte(nil), uint16(0), int64(0))
	f.Add("randomblob(c + 1)", []byte(nil), []byte(nil), uint16(0), int64(0))
	f.Fuzz(func(t *testing.T, src string, row, args []byte, limit uint16, at int64) {
		const last = 464269060799999
		c := exprCase{src: src, row: make([]*s4qlpb.Value, len(schema)), args: decode(args), at: at}
		if at < -999 || at > last+10 {
			c.at = 1 + (at%last+last)%last
		}
		values := decode(row)
		for i := range schema {
			var v *s4qlpb.Value
			if i < len(values) {
				v = values[i]
			}
			c.row[i] = columnOf(i, v)
		}
		if e, _, err := parse(src); err == nil {
			for len(c.args) < min(1000, slices.Max(append(parametersOf(e), 0))) {
				c.args = append(c.args, integer(1))
			}
		}
		if limit > 0 {
			c.limit = 30 + (int(limit)-1)%3971
		}
		if strings.Count(strings.ToLower(src), "hex") > 8 {
			// hex doubles the length of its argument, so that nine of them make gigabytes of a
			// short text under the default limit, three times over.
			return
		}
		if lower := strings.ToLower(src); (strings.Contains(lower, "randomblob") || strings.Contains(lower, "replace")) && c.limit == 0 {
			// A length of randomblob from a column or an argument may be a gigabyte under the default
			// limit, and so may what several calls of replace make.
			c.limit = 4000
		}
		k := &checker{o: newOracle(t), tally: map[string]int{}}
		if failure := k.check(c); failure != "" {
			t.Error(failure)
		}
	})
}

// encode the values vs for [FuzzExpr]: for each, a byte of its kind, and eight bytes of an integer
// or a real, or two of the length of a text or a blob and its bytes.
func encode(vs []*s4qlpb.Value) []byte {
	var b []byte
	for _, v := range vs {
		var kind byte
		var bits uint64
		var bytes []byte
		switch v.WhichKind() {
		case s4qlpb.Value_Integer_case:
			kind, bits = 1, uint64(v.GetInteger())
		case s4qlpb.Value_Real_case:
			kind, bits = 2, math.Float64bits(v.GetReal())
		case s4qlpb.Value_Text_case:
			kind, bytes = 3, []byte(v.GetText())
		case s4qlpb.Value_Blob_case:
			kind, bytes = 4, v.GetBlob()
		}
		b = append(b, kind)
		if kind == 3 || kind == 4 {
			b = append(binary.LittleEndian.AppendUint16(b, uint16(len(bytes))), bytes...)
			continue
		}
		b = binary.LittleEndian.AppendUint64(b, bits)
	}
	return b
}

// decode the values of [encode]: NULL, an integer, a real, a text, or a blob, by the first byte
// modulo 5, with a real that is not finite as 0.0, and a text as valid UTF-8 without the character
// NUL, which no row or argument holds. The bytes of a text or a blob end where b ends.
func decode(b []byte) []*s4qlpb.Value {
	var vs []*s4qlpb.Value
	for len(b) > 0 {
		kind := b[0] % 5
		b = b[1:]
		if kind == 3 || kind == 4 {
			if len(b) < 2 {
				break
			}
			n := min(int(binary.LittleEndian.Uint16(b)), len(b)-2)
			bytes := b[2 : 2+n]
			b = b[2+n:]
			if kind == 3 {
				vs = append(vs, text(strings.ReplaceAll(strings.ToValidUTF8(string(bytes), "�"), "\x00", "")))
			} else {
				vs = append(vs, blob(bytes))
			}
			continue
		}
		if len(b) < 8 {
			break
		}
		bits := binary.LittleEndian.Uint64(b)
		b = b[8:]
		switch kind {
		case 0:
			vs = append(vs, null())
		case 1:
			vs = append(vs, integer(int64(bits)))
		default:
			f := math.Float64frombits(bits)
			if math.IsInf(f, 0) || math.IsNaN(f) {
				f = 0
			}
			vs = append(vs, float(f))
		}
	}
	return vs
}

// columnOf the value v, or nil, for the column at the position i of [schema], which holds only NULL
// and values of its type: v if it is NULL or of the type; for a column of a number, an integer or a
// real of the bits of v otherwise, or 0 for nil; and for a column of type TEXT or BLOB, the text '4'
// or the blob x'35' otherwise.
func columnOf(i int, v *s4qlpb.Value) *s4qlpb.Value {
	switch typ := schema[i].typ; {
	case v.HasNull(), typ == s4qlpb.Type_TYPE_TEXT && v.HasText(), typ == s4qlpb.Type_TYPE_BLOB && v.HasBlob():
		return v
	case typ == s4qlpb.Type_TYPE_TEXT:
		return text("4")
	case typ == s4qlpb.Type_TYPE_BLOB:
		return blob([]byte("5"))
	}
	var bits uint64
	switch v.WhichKind() {
	case s4qlpb.Value_Integer_case:
		bits = uint64(v.GetInteger())
	case s4qlpb.Value_Real_case:
		bits = math.Float64bits(v.GetReal())
	}
	if schema[i].typ == s4qlpb.Type_TYPE_REAL {
		f := math.Float64frombits(bits)
		if math.IsInf(f, 0) || math.IsNaN(f) {
			f = 0
		}
		return float(f)
	}
	return integer(int64(bits))
}
