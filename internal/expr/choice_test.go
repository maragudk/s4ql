package expr_test

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
	"maragu.dev/s4ql/internal/sqlite/fixedrandom"
)

// CASE and the functions that give one of their arguments. A case is an [exprCase] whose tree has one,
// checked by [checker.checkChoice] against SQLite and [reference.choice].

// The facts of SQLite 3.55.0 for CASE and the functions that give one of their arguments, measured through
// the binding, and what s4ql gives for each, as for [TestBound_Eval].
func TestBound_Eval_choice(t *testing.T) {
	r := row(integer(1), null(), float(0.5), null())
	one, two, none := expr.IntegerValue(1), expr.IntegerValue(2), expr.Value{}
	tests := []struct {
		name   string
		src    string
		args   []*s4qlpb.Value
		sqlite expr.Value
		// err is the kind of s4ql's error, or nil if s4ql gives SQLite's value, and at is the text of
		// the operator that fails.
		err error
		at  string
	}{
		{name: "should give the first argument of coalesce that is not NULL", src: "coalesce(b, null, a, 2)", sqlite: one},
		{name: "should give NULL for coalesce of NULLs", src: "coalesce(b, null, d)", sqlite: none},
		{name: "should give the value of its own type for coalesce of several types", src: "coalesce(b, c, a)", sqlite: expr.RealValue(0.5)},
		{name: "should not compute an argument of coalesce after the first that is not NULL", src: "coalesce(b, a, 1 / (a - 1))", sqlite: one},
		{name: "should compute an argument of coalesce before that", src: "coalesce(b, 1 / (a - 1), a)", sqlite: one, err: expr.ErrDivisionByZero, at: "1 / (a - 1)"},
		{name: "should give the second argument of ifnull for NULL", src: "ifnull(b, 2)", sqlite: two},
		{name: "should not compute the second argument of ifnull otherwise", src: "ifnull(a, 1 / (a - 1))", sqlite: one},
		{name: "should give NULL for nullif of equal arguments", src: "nullif(a, 1)", sqlite: none},
		{name: "should give the first argument of nullif otherwise", src: "nullif(a, 2)", sqlite: one},
		{name: "should give the first argument of nullif beside NULL", src: "nullif(a, b)", sqlite: one},
		{name: "should give NULL for nullif of NULL", src: "nullif(b, 1)", sqlite: none},
		{name: "should take 0.0 and -0.0 for equal in nullif", src: "nullif(c - 0.5, -0.0)", sqlite: none},
		{name: "should compute the second argument of nullif also for NULL", src: "nullif(b, 1 / (a - 1))", sqlite: none, err: expr.ErrDivisionByZero, at: "1 / (a - 1)"},
		{name: "should give the value after a true condition of iif", src: "iif(a = 1, 1, 2)", sqlite: one},
		{name: "should give the value of the else of iif for a false condition", src: "iif(a = 2, 1, 2)", sqlite: two},
		{name: "should give the value of the else of iif for a condition that is NULL", src: "iif(b = 1, 1, 2)", sqlite: two},
		{name: "should give NULL for iif without an else", src: "iif(a = 2, 1)", sqlite: none},
		{name: "should give the value after the first true condition of iif of several", src: "if(a = 2, 1, a = 1, 2, a < 5, 1)", sqlite: two},
		{name: "should not compute the value of iif that is not taken", src: "iif(a = 1, 2, 1 / (a - 1))", sqlite: two},
		{name: "should give the value after the first true condition of a CASE", src: "case when a = 2 then 0 when a = 1 then 1 when a < 5 then 2 end", sqlite: one},
		{name: "should give NULL for a CASE without a true condition and without an else", src: "case when b = 1 then 1 end", sqlite: none},
		{name: "should not compute a condition after the first true one", src: "case when a = 1 then 1 when 1 / (a - 1) = 1 then 2 end", sqlite: one},
		{name: "should compute a condition before it", src: "case when 1 / (a - 1) = 1 then 2 when a = 1 then 1 end", sqlite: one, err: expr.ErrDivisionByZero, at: "1 / (a - 1)"},
		{name: "should take the value after the value that the operand of a CASE equals", src: "case a when 2 then 0 when 1 then 1 when 1 then 2 end", sqlite: one},
		{name: "should not match NULL with NULL", src: "case b when null then 1 when b then 1 else 2 end", sqlite: two},
		{name: "should not compute a value to match after the one that is equal", src: "case a when 1 then 1 when 1 / (a - 1) then 2 end", sqlite: one},
		{name: "should compute a value to match also for an operand that is NULL", src: "case b when 1 / (a - 1) then 2 else 1 end", sqlite: one, err: expr.ErrDivisionByZero, at: "1 / (a - 1)"},
		{name: "should hold a condition of several where each is true", src: "case when a = 1 and b is null and c in (0.5, 1.5) then 1 else 2 end", sqlite: one},
		{name: "should not compute a condition after AND once one is false", src: "case when a = 2 and 1 / (a - 1) = 1 then 1 else 2 end", sqlite: two},
		{name: "should not compute a condition after AND once one is NULL", src: "case when b = 2 and 1 / (a - 1) = 1 then 1 else 2 end", sqlite: two},
		{name: "should compute arithmetic of a choice", src: "coalesce(b, 1) + case when a = 1 then 1 else 1.5 end", sqlite: two},
		{name: "should take an argument that is NULL as a value", src: "coalesce(?, ?)", args: []*s4qlpb.Value{null(), text("a")}, sqlite: expr.TextValue("a")},
		{name: "should fail at an operator inside a choice", src: "ifnull(b, 9223372036854775807 + a)", sqlite: expr.RealValue(1 << 63), err: expr.ErrOverflow, at: "9223372036854775807 + a"},
	}
	o := newOracle(t)
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			e, full, err := parse(test.src)
			is.NotError(t, err)
			sqliteValue, err := o.value(full[e.Span.Start:e.Span.End], r, test.args, maxLength)
			is.NotError(t, err)
			is.Equal(t, test.sqlite, sqliteValue, "SQLite's value")

			x, err := expr.Check(e, resolve)
			is.NotError(t, err)
			b, err := x.Bind(test.args, maxLength, expr.Env{})
			is.NotError(t, err)
			v, err := b.Eval(r)
			if test.err == nil {
				is.NotError(t, err)
				is.Equal(t, test.sqlite, v)
				return
			}
			ee, ok := errors.AsType[*expr.Error](err)
			is.True(t, ok, "an *expr.Error")
			is.True(t, errors.Is(err, test.err), "the kind of the error")
			is.Equal(t, test.at, full[ee.Span.Start:ee.Span.End])
		})
	}

	t.Run("should compute the operand of a CASE once", func(t *testing.T) {
		e, _, err := parse("case hex(randomblob(4)) when 'a' then 1 when 'b' then 2 end")
		is.NotError(t, err)
		x, err := expr.Check(e, resolve)
		is.NotError(t, err)
		d := &drawn{}
		b, err := x.Bind(nil, maxLength, expr.Env{Random: d.random})
		is.NotError(t, err)
		_, err = b.Eval(nil)
		is.NotError(t, err)
		is.Equal(t, 1, len(d.lengths))
	})
}

func TestCheck_choice(t *testing.T) {
	const oneType = "; write every value that CASE or the function gives with one type, such as 0.0 instead of 0 beside a real"
	for _, test := range []struct {
		name string
		src  string
		args []*s4qlpb.Value
		what string
		at   string
	}{
		{name: "nullif of two types", src: "nullif(a, c)", what: "an integer compared with a real", at: "nullif"},
		{name: "a value of another type than the operand of its CASE", src: "case a when 1 then 1 when 1.0 then 2 end", what: "an integer compared with a real", at: "1.0"},
		{name: "a comparison of several types in a condition", src: "iif(s = 1, 1, 2)", what: "text compared with an integer", at: "s = 1"},
		{name: "a comparison of a choice of numbers", src: "iif(coalesce(a, 0.5) = 1, 1, 2)", what: "integers and reals compared with an integer" + oneType, at: "coalesce"},
		{name: "a comparison of a choice of several types with NULL", src: "iif(coalesce(a, s) = null, 1, 2)", what: "values of several types compared with NULL" + oneType, at: "coalesce"},
		{name: "a comparison of a choice of an argument", src: "nullif(coalesce(a, ?), 1)", args: []*s4qlpb.Value{text("a")}, what: "values of several types compared with an integer" + oneType, at: "nullif"},
		{name: "a column in arithmetic of a choice", src: "coalesce(a, s) + 1", what: "column of type TEXT in arithmetic", at: "s)"},
		{name: "an argument in a concatenation of a choice", src: "coalesce(s, ?) || 'a'", args: []*s4qlpb.Value{integer(1)}, what: "argument 1 in a concatenation, which is an integer", at: "?"},
		{name: "a length of randomblob of a choice of numbers", src: "randomblob(coalesce(a, 1) * coalesce(a, c + 1))", what: "real as the length of randomblob", at: "coalesce(a, 1)"},
	} {
		t.Run("should refuse "+test.name, func(t *testing.T) {
			e, full, err := parse(test.src)
			is.NotError(t, err)
			x, err := expr.Check(e, resolve)
			if err == nil {
				_, err = x.Bind(test.args, maxLength, expr.Env{Random: fixedrandom.Fill})
			}
			ns, ok := errors.AsType[*stmt.NotSupportedError](err)
			is.True(t, ok, fmt.Sprint("a *stmt.NotSupportedError, and not ", err))
			is.Equal(t, test.what, ns.What)
			is.Equal(t, strings.Index(full, test.at), ns.Offset)
		})
	}
}

// chooses reports whether e has a CASE or a call of a function that gives one of its arguments.
func chooses(e stmt.Expression) bool {
	return e.Chooses() || slices.ContainsFunc(e.Operands, chooses)
}

// checkChoice is [checker.check] for the case c, whose tree e has a CASE or a function that gives one of
// its arguments. s4ql refuses it where [classes.refused] says, whatever the first fault is, and
// otherwise gives what [checker.compare] requires.
func (k *checker) checkChoice(c exprCase, e stmt.Expression, full string, limit int, clock func() time.Time) string {
	refused := (&classes{args: c.args}).refused(e, "")
	x, err := expr.Check(e, resolve)
	var b expr.Bound
	if err == nil {
		b, err = x.Bind(c.args, limit, expr.Env{Now: clock, Random: fixedrandom.Fill})
	}
	if _, ok := errors.AsType[*stmt.NotSupportedError](err); ok != refused {
		return fmt.Sprintf("%v: s4ql gives %v, and the types are refused: %v", c, err, refused)
	}
	if refused {
		k.tally["case: types refused"]++
		return ""
	}
	if long := longLiteral(e, limit); long != nil {
		if ee, ok := errors.AsType[*expr.Error](err); !ok || ee.Kind != expr.ErrTooLong || ee.Op != stmt.ExprValue || ee.Span != long.Span {
			return fmt.Sprintf("%v: the binding gives %v, and not %v at the literal at %v", c, err, expr.ErrTooLong, long.Span.Start)
		}
		k.tally["case: literal longer than the limit"]++
		return ""
	}
	if err != nil {
		return fmt.Sprintf("%v: %v", c, err)
	}
	return k.compare(c, e, full, limit, b)
}

// classes of the values of an expression with the arguments args, by the rule of exact types.
type classes struct {
	args []*s4qlpb.Value
}

// of the values of e: "integer", "real", "text", "blob", and "arithmetic", for arithmetic that is NULL
// for every row, and whether an argument makes every value of e NULL. A NULL alone has none.
func (k *classes) of(e stmt.Expression) (set map[string]bool, null bool) {
	set = map[string]bool{}
	switch e.Kind {
	case stmt.ExprValue:
		switch e.Value.(type) {
		case stmt.Integer:
			set["integer"] = true
		case stmt.Real:
			set["real"] = true
		case stmt.Text:
			set["text"] = true
		case stmt.Blob:
			set["blob"] = true
		}
		return set, len(set) == 0
	case stmt.ExprColumn:
		c, _ := resolve(e.Column)
		set[map[s4qlpb.Type]string{s4qlpb.Type_TYPE_INT: "integer", s4qlpb.Type_TYPE_INTEGER: "integer", s4qlpb.Type_TYPE_REAL: "real", s4qlpb.Type_TYPE_TEXT: "text", s4qlpb.Type_TYPE_BLOB: "blob"}[c.Type]] = true
		return set, false
	case stmt.ExprParameter:
		v := valueOf(k.args[e.Parameter-1])
		if v.Null() {
			return set, true
		}
		set[v.Type().String()] = true
		return set, false
	case stmt.ExprConcat, stmt.ExprCall:
		if e.Chooses() {
			break
		}
		if e.Function == stmt.FuncRandomblob {
			set["blob"] = true
			return set, false
		}
		if e.Function.Computes() {
			return k.ofFunction(e)
		}
		set["text"] = true
		for _, o := range e.Operands {
			_, n := k.of(o)
			null = null || n && e.Function != stmt.FuncHex
		}
		return set, null
	}
	if e.Chooses() {
		null = true
		for _, i := range e.Choices() {
			s, n := k.of(e.Operands[i])
			for c := range s {
				set[c] = true
			}
			null = null && n
		}
		if e.Function == stmt.FuncMin || e.Function == stmt.FuncMax {
			null = slices.ContainsFunc(e.Operands, func(o stmt.Expression) bool { _, n := k.of(o); return n })
		}
		if set["integer"] || set["real"] {
			delete(set, "arithmetic")
		}
		return set, null
	}
	// Arithmetic: real beside a value that is always a real, and otherwise of the types of its operands.
	real := false
	for _, o := range e.Operands {
		s, n := k.of(o)
		null = null || n
		real = real || len(s) == 1 && s["real"]
		for c := range s {
			set[c] = true
		}
	}
	switch {
	case null:
		return map[string]bool{"arithmetic": true}, true
	case real:
		return map[string]bool{"real": true}, false
	}
	return set, false
}

// refused reports whether s4ql refuses e at the place, as [refusalOf] names it, or "" where every type
// may stand: for a value at a place that does not take it, or for a comparison of values that are not
// all of one type.
func (k *classes) refused(e stmt.Expression, place string) bool {
	if e.Kind == stmt.ExprParameter || e.Kind == stmt.ExprColumn {
		takes := map[string][]string{
			"in arithmetic":               {"integer", "real"},
			"in a concatenation":          {"text"},
			"in a call of lower":          {"text"},
			"in a call of hex":            {"text", "blob"},
			"in a call of strftime":       {"text"},
			"as the length of randomblob": {"integer"},
		}[place]
		if rest, ok := strings.CutPrefix(place, "where a function takes "); ok {
			takes = strings.Split(rest, ",")
		}
		set, _ := k.of(e)
		for c := range set {
			if place != "" && !slices.Contains(takes, c) {
				return true
			}
		}
		return false
	}
	compared := func(all ...stmt.Expression) bool {
		first, _ := k.of(all[0])
		for _, o := range all[1:] {
			set, _ := k.of(o)
			if !meet(first, set) {
				return true
			}
		}
		return false
	}
	of := map[int]string{}
	switch {
	case e.Chooses():
		for _, i := range e.Choices() {
			of[i] = place
		}
		switch {
		case e.Function == stmt.FuncNullif && compared(e.Operands...):
			return true
		case e.Function == stmt.FuncMin || e.Function == stmt.FuncMax:
			for i := range e.Operands {
				if compared(e.Operands[i:]...) {
					return true
				}
			}
		case e.Kind == stmt.ExprMatch:
			all := e.Operands[:1:1]
			for i := 1; i+1 < len(e.Operands); i += 2 {
				all = append(all, e.Operands[i])
			}
			if compared(all...) {
				return true
			}
		}
	case e.Kind == stmt.ExprCompare, e.Kind == stmt.ExprIn:
		if compared(e.Operands...) {
			return true
		}
	case e.Kind == stmt.ExprAnd, e.Kind == stmt.ExprIsNull:
	case e.Kind == stmt.ExprConcat:
		of[0], of[1] = "in a concatenation", "in a concatenation"
	case e.Kind == stmt.ExprCall && e.Function == stmt.FuncRandomblob:
		if set, null := k.of(e.Operands[0]); set["real"] && !null {
			return true
		}
		of[0] = "as the length of randomblob"
		if !e.Operands[0].Chooses() && len(e.Operands[0].Operands) > 0 {
			of[0] = "in arithmetic"
		}
	case e.Function.Computes():
		for i, o := range e.Operands {
			of[i] = "where a function takes " + map[stmt.Argument]string{stmt.ArgText: "text", stmt.ArgTextOrBlob: "text,blob", stmt.ArgInteger: "integer",
				stmt.ArgNumber: "integer,real", stmt.ArgAny: "integer,real,text,blob"}[e.Function.Argument(i)]
			if set, null := k.of(o); e.Function.Argument(i) == stmt.ArgInteger && set["real"] && !null {
				return true
			}
			if e.Function.Argument(i) == stmt.ArgInteger && !o.Chooses() && len(o.Operands) > 0 {
				of[i] = "in arithmetic"
			}
		}
		if (e.Function == stmt.FuncSubstr || e.Function == stmt.FuncSubstring) && (place == "in a concatenation" || place == "in a call of lower" || place == "where a function takes text") {
			of[0] = "where a function takes text"
		}
		if e.Function == stmt.FuncInstr && compared(e.Operands...) {
			return true
		}
	case e.Kind == stmt.ExprCall:
		of[0] = "in a call of " + e.Function.String()
	default:
		of[0], of[1] = "in arithmetic", "in arithmetic"
	}
	for i, o := range e.Operands {
		if k.refused(o, of[i]) {
			return true
		}
	}
	return false
}

// meet reports whether values of the classes a and b may be compared.
func meet(a, b map[string]bool) bool {
	number := func(s map[string]bool) bool { return s["integer"] || s["real"] || s["arithmetic"] }
	switch {
	case len(a) > 1 || len(b) > 1:
		return false
	case len(a) == 0 || len(b) == 0:
		return true
	case a["arithmetic"] || b["arithmetic"]:
		return number(a) && number(b)
	}
	for c := range a {
		return b[c]
	}
	return false
}

// choice computes a CASE, a function that gives one of its arguments, or a condition e, by the rules that
// s4ql takes from SQLite, and counts which operand it takes and whether one that it does not take would
// have failed.
func (r *reference) choice(e stmt.Expression) (expr.Value, *refError) {
	isTrue := func(v expr.Value) bool { i, ok := v.Integer(); return ok && i != 0 }
	truth := func(b bool) expr.Value { return expr.IntegerValue(map[bool]int64{true: 1}[b]) }
	name := e.Kind.String()
	switch e.Kind {
	case stmt.ExprCall:
		name = e.Function.String()
	case stmt.ExprMatch:
		name = "CASE of a value"
	}
	n := len(e.Operands)
	// skip counts the operands from first on that are not computed.
	skip := func(operands ...stmt.Expression) {
		for _, o := range operands {
			quiet := *r
			quiet.tally = func(string) {}
			quiet.computed, quiet.models = map[stmt.Span]expr.Value{}, map[stmt.Span]strftimeModel{}
			_, err := quiet.value(o)
			var tooLong func(o stmt.Expression) bool
			tooLong = func(o stmt.Expression) bool {
				// Another error may hide that of a part that SQLite computes.
				_, err := quiet.value(o)
				return err != nil && (err.kind == expr.ErrTooLong || slices.ContainsFunc(o.Operands, tooLong))
			}
			r.untaken = r.untaken || quiet.untaken || tooLong(o)
			if err != nil {
				r.tally(name + ": an operand that is not computed would fail")
			}
		}
	}
	take := func(what string, i int) (expr.Value, *refError) {
		r.tally(name + ": " + what)
		return r.value(e.Operands[i])
	}
	// otherwise is the value of ELSE, at the place i, or NULL.
	otherwise := func(i int) (expr.Value, *refError) {
		if i == n {
			r.tally(name + ": no ELSE")
			return expr.Value{}, nil
		}
		return take("ELSE", i)
	}
	when := func(i int) string { return map[bool]string{true: "the first WHEN", false: "a later WHEN"}[i <= 1] }
	switch {
	case e.Function == stmt.FuncMin || e.Function == stmt.FuncMax:
		return r.extreme(e)
	case e.Function == stmt.FuncNullif:
		x, err := r.value(e.Operands[0])
		if err != nil {
			return expr.Value{}, err
		}
		y, err := r.value(e.Operands[1])
		switch {
		case err != nil:
			return expr.Value{}, err
		case x.Null() || y.Null():
			r.tally("nullif: with NULL")
			return x, nil
		case order(x, y) == 0:
			r.tally("nullif: equal")
			return expr.Value{}, nil
		}
		r.tally("nullif: not equal")
		return x, nil
	case e.Function == stmt.FuncCoalesce || e.Function == stmt.FuncIfnull:
		for i, o := range e.Operands {
			v, err := r.value(o)
			if err != nil {
				return expr.Value{}, err
			}
			if !v.Null() {
				r.tally(name + ": " + map[bool]string{true: "the first argument", false: "a later argument"}[i == 0])
				skip(e.Operands[i+1:]...)
				return v, nil
			}
		}
		r.tally(name + ": every argument NULL")
		return expr.Value{}, nil
	case e.Kind == stmt.ExprMatch:
		x, err := r.value(e.Operands[0])
		if err != nil {
			return expr.Value{}, err
		}
		i := 1
		for ; i+1 < n; i += 2 {
			v, err := r.value(e.Operands[i])
			if err != nil {
				return expr.Value{}, err
			}
			if x.Null() || v.Null() {
				r.tally(name + ": with NULL")
			} else if order(x, v) == 0 {
				skip(e.Operands[i+2:]...)
				return take(when(i), i+1)
			}
			skip(e.Operands[i+1])
		}
		return otherwise(i)
	case e.Chooses():
		i := 0
		for ; i+1 < n; i += 2 {
			v, err := r.value(e.Operands[i])
			if err != nil {
				return expr.Value{}, err
			}
			if v.Null() {
				r.tally(name + ": a condition that is NULL")
			}
			if isTrue(v) {
				skip(e.Operands[i+2:]...)
				return take(when(i), i+1)
			}
			skip(e.Operands[i+1])
		}
		return otherwise(i)
	case e.Kind == stmt.ExprAnd:
		for i, o := range e.Operands {
			v, err := r.value(o)
			if err != nil {
				return expr.Value{}, err
			}
			if !isTrue(v) {
				r.tally("AND: " + map[bool]string{true: "NULL", false: "false"}[v.Null()])
				skip(e.Operands[i+1:]...)
				return truth(false), nil
			}
		}
		r.tally("AND: true")
		return truth(true), nil
	}
	values := make([]expr.Value, n)
	found := false
	for i, o := range e.Operands {
		v, err := r.value(o)
		if err != nil {
			// SQLite stops at the element that is equal.
			r.stopped = r.stopped || found
			return expr.Value{}, err
		}
		found = found || e.Kind == stmt.ExprIn && i > 0 && !v.Null() && !values[0].Null() && order(values[0], v) == 0
		values[i] = v
		text, isText := v.Text()
		b, isBlob := v.Blob()
		if e.Kind == stmt.ExprIn && i > 0 && (isText || isBlob) && expr.InRecordLength(len(text)+len(b), isText) > r.limit {
			return expr.Value{}, &refError{kind: expr.ErrTooLong, node: e}
		}
	}
	x := values[0]
	switch e.Kind {
	case stmt.ExprIsNull:
		return truth(x.Null() == (e.Operator == stmt.OpIsNull)), nil
	case stmt.ExprIn:
		null := x.Null()
		for _, v := range values[1:] {
			switch {
			case v.Null():
				null = true
			case !x.Null() && order(x, v) == 0:
				return truth(e.Operator == stmt.OpIn), nil
			}
		}
		if null {
			return expr.Value{}, nil
		}
		return truth(e.Operator == stmt.OpNotIn), nil
	}
	y := values[1]
	if x.Null() || y.Null() {
		return expr.Value{}, nil
	}
	c := order(x, y)
	return truth(map[stmt.Operator]bool{stmt.OpEqual: c == 0, stmt.OpNotEqual: c != 0, stmt.OpLess: c < 0,
		stmt.OpLessOrEqual: c <= 0, stmt.OpGreater: c > 0, stmt.OpGreaterOrEqual: c >= 0}[e.Operator]), nil
}

// order of x and y, two values of one type, as SQLite compares them: below 0, 0, or above.
func order(x, y expr.Value) int {
	if i, ok := x.Integer(); ok {
		j, _ := y.Integer()
		return cmp.Compare(i, j)
	}
	if f, ok := x.Real(); ok {
		g, _ := y.Real()
		return cmp.Compare(f, g)
	}
	if s, ok := x.Text(); ok {
		t, _ := y.Text()
		return strings.Compare(s, t)
	}
	b, _ := x.Blob()
	c, _ := y.Blob()
	return slices.Compare(b, c)
}

// choiceWriter writes a case whose tree has a CASE or a function that gives one of its arguments, by the
// types of its values: values of few kinds, so that many are equal, and NULL often.
type choiceWriter struct {
	r    *rand.Rand
	b    strings.Builder
	row  []*s4qlpb.Value
	args []*s4qlpb.Value
	// limit of the case, or 0.
	limit int
	// functions reports whether w writes calls of the functions that [stmt.Function.Computes], CAST, min,
	// and max, and values that are edges for them, as [choiceWriter.function] and [choiceWriter.edge] do.
	functions bool
}

// The types of the values that a [choiceWriter] writes, as the columns of [schema] come in pairs.
const (
	writeInteger = iota
	writeReal
	writeText
	writeBlob
)

// next case of w: a CASE or a call at the root, or one time in four below an operator, and one time in
// four with a length limit that some texts reach.
func (w *choiceWriter) next() exprCase {
	w.b.Reset()
	w.args, w.limit = nil, 0
	if w.r.IntN(4) == 0 {
		w.limit = 30 + w.r.IntN(20)
	}
	w.row = make([]*s4qlpb.Value, len(schema))
	for i, t := range []int{writeInteger, writeInteger, writeReal, writeReal, writeText, writeBlob, writeText, writeBlob} {
		w.row[i] = w.value(t)
	}
	t := w.r.IntN(4)
	if w.functions && w.r.IntN(5) > 0 {
		w.function(t, 2)
	} else if w.r.IntN(4) == 0 {
		w.operator(t, 3)
	} else {
		w.choice(t, 3)
	}
	return exprCase{src: w.b.String(), row: w.row, args: w.args, limit: w.limit}
}

func (w *choiceWriter) writes(parts ...any) {
	for _, p := range parts {
		switch p := p.(type) {
		case string:
			w.b.WriteString(p)
		case func():
			p()
		}
	}
}

// bare writes what write does, without the parentheses around the whole of it.
func (w *choiceWriter) bare(write func()) {
	start := w.b.Len()
	write()
	text := w.b.String()
	if e := text[start:]; strings.HasPrefix(e, "(") {
		w.b.Reset()
		w.b.WriteString(text[:start] + e[1:len(e)-1])
	}
}

// value of the type t, or NULL one time in three.
func (w *choiceWriter) value(t int) *s4qlpb.Value {
	if w.r.IntN(3) == 0 {
		return null()
	}
	return w.some(t)
}

// some value of the type t that is not NULL.
func (w *choiceWriter) some(t int) *s4qlpb.Value {
	if w.functions && w.r.IntN(4) > 0 {
		return w.edge(t)
	}
	switch t {
	case writeInteger:
		return integer([]int64{0, 1, 2, -1, 3, math.MaxInt64}[w.r.IntN(6)])
	case writeReal:
		return float([]float64{0, 1, 0.5, math.Copysign(0, -1), 1e308, 2}[w.r.IntN(6)])
	}
	s := []string{"", "a", "A", "b", "é"}[w.r.IntN(5)]
	if w.limit > 0 && w.r.IntN(4) == 0 {
		s = strings.Repeat("B", w.limit-w.r.IntN(5)-w.r.IntN(2)*w.limit/2)
	}
	if t == writeText {
		return text(s)
	}
	return blob([]byte(s))
}

// place of a value that a [choiceWriter] writes: an operand of an operator, whose place decides its
// types; a value that is chosen, which may be NULL too; or a side of a comparison.
type choicePlace int

const (
	asOperand choicePlace = iota
	asChosen
	asCompared
)

// expression of the type t at the place, of at most depth levels, one time in 150 of another type.
func (w *choiceWriter) expression(t, depth int, p choicePlace) {
	if w.r.IntN(150) == 0 {
		t = w.r.IntN(4)
	}
	switch n := w.r.IntN(10); {
	case depth == 0 || n < 5:
		w.leaf(t, p)
	case w.functions && w.r.IntN(2) == 0:
		w.function(t, depth-1)
	case n < 7:
		w.operator(t, depth-1)
	default:
		w.choice(t, depth-1)
	}
}

func (w *choiceWriter) leaf(t int, p choicePlace) {
	switch n := w.r.IntN(12); {
	case n < 2 && p != asOperand:
		w.writes("null")
	case n < 5:
		w.writes("?")
		w.args = append(w.args, w.value(t))
	case n < 9:
		w.writes([][2]string{{"a", "b"}, {"c", "d"}, {"s", "t"}, {"x", "y"}}[t][w.r.IntN(2)])
	default:
		s := valueOf(w.some(t)).String()
		if t == writeReal && !strings.ContainsAny(s, ".e") {
			s += ".0"
		}
		w.writes(s)
	}
}

// operator that gives the type t: of a blob, which has none but randomblob, a CASE or a call.
func (w *choiceWriter) operator(t, depth int) {
	operand := func(t int) func() { return func() { w.expression(t, depth, asOperand) } }
	switch {
	case t == writeBlob:
		w.choice(t, depth)
	case t == writeText && w.r.IntN(2) == 0:
		w.writes("(", operand(t), " || ", operand(t), ")")
	case t == writeText:
		f, of := "lower(", t
		if w.r.IntN(2) == 0 {
			f, of = "hex(", writeText+w.r.IntN(2)
		}
		w.writes(f, func() { w.bare(operand(of)) }, ")")
	default:
		w.writes("(", operand(t), []string{" + ", " - ", " * ", " / "}[w.r.IntN(4)], operand(t), ")")
	}
}

// choice of the type t: one of the functions, or a CASE with an operand or without one.
func (w *choiceWriter) choice(t, depth int) {
	chosen := func() { w.expression(t, depth, asChosen) }
	when := func() { w.condition(depth) }
	kind := w.r.IntN(7)
	if kind < 4 {
		// The pass takes no parentheses around an argument.
		bare := chosen
		chosen = func() { w.bare(bare) }
	}
	switch kind {
	case 0:
		w.writes("coalesce(", chosen)
		for range 1 + w.r.IntN(3) {
			w.writes(", ", chosen)
		}
		w.writes(")")
	case 1:
		w.writes("ifnull(", chosen, ", ", chosen, ")")
	case 2:
		w.writes("nullif(", chosen, ", ", func() { w.bare(func() { w.expression(t, depth, asCompared) }) }, ")")
	case 3:
		w.writes([]string{"iif(", "if("}[w.r.IntN(2)], when, ", ", chosen)
		for range w.r.IntN(2) {
			w.writes(", ", when, ", ", chosen)
		}
		if w.r.IntN(3) > 0 {
			w.writes(", ", chosen)
		}
		w.writes(")")
	default:
		of := w.r.IntN(4)
		matched := func() { w.expression(of, depth, asCompared) }
		w.writes("case")
		if w.r.IntN(2) == 0 {
			w.writes(" ", matched)
			when = matched
		}
		for range 1 + w.r.IntN(3) {
			w.writes(" when ", when, " then ", chosen)
		}
		if w.r.IntN(3) > 0 {
			w.writes(" else ", chosen)
		}
		w.writes(" end")
	}
}

// condition of one test, or two or three with AND.
func (w *choiceWriter) condition(depth int) {
	for i := range 1 + max(0, w.r.IntN(5)-2) {
		if i > 0 {
			w.writes(" and ")
		}
		t := w.r.IntN(4)
		side := func() { w.expression(t, depth, asCompared) }
		switch w.r.IntN(5) {
		case 0:
			// The pass takes no literal and no NULL before IS.
			w.writes([][2]string{{"a", "b"}, {"c", "d"}, {"s", "t"}, {"x", "y"}}[t][w.r.IntN(2)], []string{" is null", " is not null"}[w.r.IntN(2)])
		case 1:
			w.writes(side, []string{" in (", " not in ("}[w.r.IntN(2)], side)
			for range w.r.IntN(3) {
				w.writes(", ", side)
			}
			w.writes(")")
		default:
			w.writes(side, []string{" = ", " <> ", " < ", " <= ", " > ", " >= "}[w.r.IntN(6)], side)
		}
	}
}

// TestDifferential_choice checks CASE and the functions that give one of their arguments against SQLite
// and [reference] with the cases of a [choiceWriter], as [TestDifferential] does.
func TestDifferential_choice(t *testing.T) {
	k := &checker{o: newOracle(t)}
	runs := map[string]map[string]int{}
	var names []string
	for seed := range uint64(8) {
		name := fmt.Sprint("seed ", seed+1)
		names = append(names, name)
		k.tally = map[string]int{}
		w := &choiceWriter{r: rand.New(rand.NewPCG(seed+1, 0xca5e))}
		failures := 0
		for range 3000 {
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
		// A type of another place, or a literal zero as a divisor, which the pass refuses by its text.
		is.True(t, others < 300, fmt.Sprint(others, " cases that the pass refuses"))
		runs[name] = k.tally
	}
	path := filepath.Join("testdata", "reached", t.Name())
	reached := stmttest.Reached{Kinds: path + ".kinds", Counts: path + ".tsv",
		Doc: "What each seed of TestDifferential_choice of the evaluator reaches."}
	failures, err := reached.Check(names, runs)
	is.NotError(t, err)
	for _, failure := range failures {
		t.Error(failure)
	}
}
