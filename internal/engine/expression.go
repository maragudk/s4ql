package engine

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/sqlerr"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// The expressions of the pieces of work arithmetic and text functions: the operators evaluate the
// expressions of a statement with the evaluator of [expr], in three steps, each where SQLite gives the
// errors of its kind.
//
//   - The names of an expression are looked up where the walk over the statement reaches it, in the
//     order of the text, as SQLite resolves them when it prepares the statement: see [resolver].
//   - Once SQLite would have given every error of the names and of the lengths, each expression is
//     checked against the table and bound to the arguments, and its type is checked against what it
//     is compared with or assigned to, by the rule of exact types: see [bindExpression] and
//     [comparable].
//   - An expression without a column is a constant of one run of the statement: it is computed once,
//     after the checks of the statement that come before its access is chosen, and serves a lookup by
//     the key or a bound of an index as an argument does. An expression with a column is computed for
//     each row that the statement reads or changes, and never serves the access, with every part of it
//     that has no column. A text longer than the length limit gives SQLite's `string or blob too big`
//     where the engine computes it, as [fromExpr] says, which is not always where SQLite's plan
//     computes it.

// isText reports whether the expression e is of text: a concatenation or a call at its root, but of
// unixepoch or julianday, whose operands are text too, as the pass gives them. It is not for a call of
// a function that [stmt.Function.Computes], which has a type of its own.
func isText(e stmt.Expression) bool {
	return e.Kind == stmt.ExprConcat || e.Kind == stmt.ExprCall && e.Function != stmt.FuncUnixepoch && e.Function != stmt.FuncJulianday
}

// resolver of the expressions of one walk of SQLite over the names of a statement, as SQLite resolves
// them when it prepares it: lookup checks a column name (given whether aggregates are allowed at its
// position) and returns nil if resolved, or the error (such as SQLite's `no such column` or
// `misuse of aliased aggregate`). A lookup error ends the walk, except in three places where SQLite
// goes on and the error is pending: inside the argument of a call, whose node walks its argument
// itself and goes on whatever it found; in a test for NULL, which does the same, as a condition and
// as the operand of [stmt.ExprIsNull]; and at an aggregate in a walk where aggregates are not allowed
// (!allowAgg), where SQLite records `misuse of aggregate function <Name>()` and prunes rather than
// aborting, as it does for a count(distinct x, y) in every walk. A later error replaces a pending one,
// a column that the table has and a call go on beside it, and any other node that the walk reaches ends it with the pending error. So
// `hex(nosuch) = nosuch2` gives `no such column: nosuch2`, `hex(nosuch) || s || x = 'a'` gives x,
// and `lower(nosuch) = s and nosuch2 = 1` gives nosuch, at the comparison after it.
// A column of excluded, of DO UPDATE, is a column as any other: the row that the insert proposes
// has the columns of the table, so lookup checks whether the table has its column, and it is
// missing as [missingExcluded] names it.
type resolver struct {
	lookup   func(stmt.Name, bool) error
	allowAgg bool
	// aggRefusal, when non-nil, ends the walk at the first aggregate: in the WHERE of a subquery with an
	// aggregate of outer columns alone, where SQLite takes that for one of the statement around it.
	aggRefusal error
	pending    error
	// set looks the names of the subquery of IN of an expression up, given the pending error, which it
	// gives back where nothing comes before it; nil where no expression has one.
	set func(e stmt.Expression, pending error) error
	// on reports whether the names are those of a condition of ON.
	on bool
	// columns is the number of the first parameter that stands for a column of the statement around the subquery
	// whose names are looked up, or 0. The walk goes on after a column that is found, and ends at a parameter
	// where an error is pending.
	columns int
}

// column reports whether the value e of a condition is a parameter that stands for a column.
func (n *resolver) column(e Expr) bool {
	p, ok := e.(*Parameter)
	return ok && n.columns > 0 && p.Number >= n.columns
}

// constant reports whether SQLite takes the sole element e of IN for a constant: it has no column, no aggregate, and
// no parameter that stands for a column.
func (n *resolver) constant(e stmt.Expression) bool {
	return !e.PerRow() && !e.HasAggregate() && !n.holdsColumn(e)
}

// holdsColumn reports whether e has a parameter that stands for a column.
func (n *resolver) holdsColumn(e stmt.Expression) bool {
	return n.columns > 0 && (e.Kind == stmt.ExprParameter && e.Parameter >= n.columns || slices.ContainsFunc(e.Operands, n.holdsColumn))
}

// placed gives the error err of a name or a call as SQLite places it, which keeps no offset for those
// of ON.
func (n *resolver) placed(err error) error {
	se, ok := errors.AsType[*sqlerr.Error](err)
	if !ok || !n.on {
		return err
	}
	e := *se
	e.Offset = -1
	return &e
}

// columnLookup adapts a column-existence predicate to a [resolver] lookup callback that returns
// [noSuchResultColumn] for any column that found does not report.
func columnLookup(found func(stmt.Name) bool) func(stmt.Name, bool) error {
	return func(name stmt.Name, _ bool) error {
		if found(name) {
			return nil
		}
		return noSuchResultColumn(name)
	}
}

// resolve the names of the expression e: the error that ends the walk, or nil where the walk goes
// on, perhaps with a pending error.
func (n *resolver) resolve(e stmt.Expression) error {
	if e.Grouped && n.pending != nil {
		return n.pending
	}
	switch e.Kind {
	case stmt.ExprColumn:
		return n.placed(n.lookup(e.Column, n.allowAgg))
	case stmt.ExprParameter:
		if n.columns > 0 && e.Parameter >= n.columns {
			return nil
		}
	case stmt.ExprExcluded:
		if err := n.lookup(e.Column, n.allowAgg); err != nil {
			return noSuchResultColumn(missingExcluded(e))
		}
		return nil
	case stmt.ExprAggregate:
		if n.aggRefusal != nil {
			return n.aggRefusal
		}
		saved := n.allowAgg
		if e.Aggregate == stmt.AggCountDistinct && len(e.Operands) > 1 {
			// SQLite knows no function of the name with so many arguments, so it is no aggregate.
			n.pending = n.placed(wrongArgumentCount(e.Name))
		} else if !n.allowAgg {
			n.pending = n.placed(misuseAggregateFunction(e.Name))
		} else {
			n.allowAgg = false
		}
		// SQLite walks the arguments and then the ORDER BY in the call, each up to its first error, but no ORDER BY of a
		// call that stands where no aggregate does.
		order := e.CallOrder()
		args := e.Operands[:len(e.Operands)-len(order)]
		if !saved {
			order = nil
		}
		for _, terms := range [][]stmt.Expression{args, order} {
			for _, o := range terms {
				if err := n.resolve(o); err != nil {
					n.pending = err
					break
				}
			}
		}
		n.allowAgg = saved
		return nil
	case stmt.ExprWindow:
		// SQLite walks PARTITION BY and then ORDER BY, each up to its first error.
		for _, terms := range [][]stmt.Expression{e.PartitionBy(), e.OrderBy()} {
			for _, o := range terms {
				if err := n.resolve(o); err != nil {
					n.pending = err
					break
				}
			}
		}
		return nil
	case stmt.ExprCall, stmt.ExprIsNull:
		if e.Function.Cast() != 0 {
			// SQLite's node of a CAST is no call.
			break
		}
		for _, o := range e.Operands {
			if err := n.resolve(o); err != nil {
				if err == n.aggRefusal {
					return err
				}
				n.pending = err
				break
			}
		}
		return nil
	case stmt.ExprLike:
		return n.likeOperands(e.Operator, e.Operands[1], e.Operands[0], e.Operands[2:])
	}
	if e.Kind == stmt.ExprIn && e.Subquery > 0 {
		// SQLite walks the subquery before the operand on the left.
		if n.set == nil {
			return internalError("IN of a subquery in an expression that takes none")
		}
		if e.Operator == stmt.OpNotIn && n.pending != nil {
			// NOT is a node of its own, which ends the walk.
			return n.pending
		}
		if err := n.set(e, n.pending); err != nil {
			return err
		}
	}
	if n.pending != nil {
		return n.pending
	}
	for i, o := range e.Operands {
		// SQLite inserts a unary + before the sole constant element of
		// IN or NOT IN. That node stops the walk on a pending error.
		if n.pending != nil && e.Kind == stmt.ExprIn && i == 1 && len(e.Operands) == 2 && n.constant(o) {
			return n.pending
		}
		if err := n.resolve(o); err != nil {
			return err
		}
	}
	return nil
}

// missingExcluded is the name of the column of excluded e as SQLite names it where the table does not have it,
// in `no such column: excluded.c`: the values of the two names as the statement writes them, at the
// offset of the first, and without the question about quotes.
func missingExcluded(e stmt.Expression) stmt.Name {
	name := e.Table.Value + "." + e.Column.Value
	return stmt.Name{Value: name, Raw: name, Offset: e.Table.Offset}
}

// all the names of the expression e, as a walk of its own: the error that ends it, also one pending
// at its end, or nil.
func (n *resolver) all(e stmt.Expression) error {
	if err := n.resolve(e); err != nil {
		return err
	}
	return n.pending
}

// leftmostOffset of the expression e: the offset of its first leaf in the text, where SQLite gives
// the offset of an error of a comparison whose left side is e. A negative literal starts at its sign,
// and SQLite gives the offset of the number after it, which is one more where the sign and the number
// have no space between them, as they mostly have. A call or an aggregate is a node with an offset of
// its own, its name, where SQLite stops, and a CAST has none. SQLite reads -> and ->> as calls, whose
// name is the operator.
func leftmostOffset(e stmt.Expression) int {
	for len(e.Operands) > 0 && (e.Kind != stmt.ExprCall || e.Function.Cast() != 0) && e.Kind != stmt.ExprAggregate {
		if e.Kind == stmt.ExprCase {
			// SQLite's node of a CASE has no offset, and nothing on its left without an operand.
			return -1
		}
		e = e.Operands[0]
	}
	if e.Kind == stmt.ExprCall && e.Function.ReadsJSON() {
		return e.Name.Offset
	}
	switch v := e.Value.(type) {
	case stmt.Integer:
		if v < 0 {
			return e.Span.Start + 1
		}
	case stmt.Real:
		if math.Signbit(float64(v)) {
			return e.Span.Start + 1
		}
	}
	return e.Span.Start
}

// argumentLengths of the expression e, with the arguments args: SQLite's error for the first argument
// of its parameters, in the order of the text, that is longer than the limit, as SQLite gives it when
// it binds the argument, before [bindExpression] refuses an argument of a type that its place does
// not take. The zero Expression has no parameter.
func argumentLengths(e stmt.Expression, args []*s4qlpb.Value, limit int) error {
	if e.Kind == stmt.ExprParameter {
		if e.Parameter < 1 || e.Parameter > len(args) {
			return internalError("the parameter %v of a statement with %v arguments", e.Parameter, len(args))
		}
		return checkLength(args[e.Parameter-1], limit)
	}
	for _, o := range e.Operands {
		if err := argumentLengths(o, args, limit); err != nil {
			return err
		}
	}
	return nil
}

// checkedExpression is the program for one expression in a particular row
// layout. An aggregate slot also binds its input when first encountered.
// Repeat those calls in their original order, including their errors.
type checkedExpression struct {
	table      *s4qlpb.CreateTable
	expression stmt.Expression
	grouped    bool
	slots      []stmt.Expression
	program    *expr.Program
}

func (k *keptRun) checked(t *s4qlpb.CreateTable, e stmt.Expression, grouped bool) *checkedExpression {
	if k == nil || k.of == nil {
		return nil
	}
	for i := range k.of.programs {
		p := &k.of.programs[i]
		if p.table == t && p.grouped == grouped && p.expression.Span == e.Span && p.expression.Group == e.Group && p.expression.Equal(e) {
			return p
		}
	}
	return nil
}

func (k *keptRun) bindProgram(p checkedExpression, args []*s4qlpb.Value, limit int, env expr.Env) (*expr.Bound, error) {
	bound, err := p.program.Bind(args, limit, env)
	if err != nil {
		return nil, fromExpr(err)
	}
	if k != nil && k.of == nil {
		p.program = bound.Checked()
		k.add(func(c *choice) { c.programs = append(c.programs, p) })
	}
	return &bound, nil
}

func (b build) bindAggregateExpression(t *s4qlpb.CreateTable, e stmt.Expression, columns map[string]expr.Column, slot func(stmt.Expression) (expr.Slot, error)) (*expr.Bound, error) {
	k := b.how.kept
	if p := k.checked(t, e, true); p != nil {
		for _, term := range p.slots {
			if _, err := slot(term); err != nil {
				return nil, fromExpr(err)
			}
		}
		return k.bindProgram(*p, b.args, b.limit, b.env)
	}
	p := checkedExpression{table: t, expression: e, grouped: true}
	lookup := slot
	if k != nil && k.of == nil {
		lookup = func(term stmt.Expression) (expr.Slot, error) {
			p.slots = append(p.slots, term)
			return slot(term)
		}
	}
	var err error
	if p.program, err = expr.CheckGrouped(e, columns, lookup); err != nil {
		return nil, fromExpr(err)
	}
	return k.bindProgram(p, b.args, b.limit, b.env)
}

// bindExpression checks the expression e, whose every column the table t has, at the positions of, and binds it to the
// arguments args, with the length limit of the database: the [expr.Bound], or "not supported" for the
// first column, in the order of the text, of a type that its place does not take, and then for the
// first such argument, as [expr.Check] and [expr.Program.Bind] refuse them: a TEXT or BLOB column, or
// text or a blob, in arithmetic, and a number in a concatenation or a call, or a blob in a
// concatenation or a call of lower. A literal longer than the limit gives SQLite's `string or blob
// too big`, as [fromExpr] says. A fault of the evaluator is an internal error. Every call of strftime
// of e reads the time of the statement, which now gives, as [expr.Program.Bind] says.
func bindExpression(t *s4qlpb.CreateTable, of map[string]int, e stmt.Expression, args []*s4qlpb.Value, limit int, env expr.Env) (*expr.Bound, error) {
	return (*keptRun)(nil).bindExpression(t, of, e, args, limit, env)
}

func (k *keptRun) bindExpression(t *s4qlpb.CreateTable, of map[string]int, e stmt.Expression, args []*s4qlpb.Value, limit int, env expr.Env) (*expr.Bound, error) {
	if p := k.checked(t, e, false); p != nil {
		return k.bindProgram(*p, args, limit, env)
	}
	columns := t.GetColumns()
	program, err := expr.Check(e, func(name stmt.Name) (expr.Column, error) {
		position, ok := of[name.Fold()]
		if !ok {
			return expr.Column{}, internalError("an expression of the column %v, which the table %v does not have", name.Value, t.GetTable())
		}
		return expr.Column{Position: position, Type: columns[position].GetType()}, nil
	})
	if err != nil {
		return nil, fromExpr(err)
	}
	return k.bindProgram(checkedExpression{table: t, expression: e, program: program}, args, limit, env)
}

// fromExpr gives the error err of the evaluator as the engine gives it: a fault of the evaluator,
// which matches [expr.ErrInternal], as an internal error of the engine; a text longer than the length
// limit, [expr.ErrTooLong], as SQLite's own `string or blob too big`, which SQLite gives when it
// steps the statement, as [stepError] says; one of LIKE, [expr.ErrLikePattern] or [expr.ErrLikeEscape],
// as SQLite's own, which it gives then too; a text that is no JSON, [expr.ErrJSONMalformed], as SQLite's own
// `malformed JSON`, given at the same step; abs of the smallest integer, [expr.ErrAbsolute], as SQLite's
// own `integer overflow`, given at the same step; and every other error, a refusal or an evaluation
// error, as it is.
func fromExpr(err error) error {
	switch {
	case errors.Is(err, expr.ErrInternal):
		return internalError("%v", err)
	case errors.Is(err, expr.ErrTooLong):
		return &stepError{err: tooBig()}
	case errors.Is(err, expr.ErrLikePattern):
		return &stepError{err: likeError("LIKE or GLOB pattern too complex")}
	case errors.Is(err, expr.ErrLikeEscape):
		return &stepError{err: likeError("ESCAPE expression must be a single character")}
	case errors.Is(err, expr.ErrJSONMalformed):
		return &stepError{err: malformedJSON()}
	case errors.Is(err, expr.ErrAbsolute):
		return &stepError{err: integerOverflow()}
	}
	return err
}

// integerOverflow is SQLite's own error for a sum of integers and for abs of the smallest integer.
func integerOverflow() *sqlerr.Error {
	return &sqlerr.Error{Code: sqlerr.CodeError, ExtendedCode: sqlerr.CodeError, Message: "integer overflow", Offset: -1}
}

// class of a value for the rule of exact types: the kind of the values that a side of a comparison
// or an assignment gives, which must be the same on both sides. classAny is the class of NULL, which
// meets every class, and classNumber that of arithmetic whose every value is NULL, which meets every
// class but text and blobs. classNumbers, of integers and reals, and classMixed, of values of several
// types that are not all numbers, are those of a CASE or a function that gives one of several values, and
// meet nothing, not even NULL.
type class int

const (
	classAny class = iota
	classInteger
	classReal
	classText
	classBlob
	classNumber
	classNumbers
	classMixed
)

// several reports whether the values of the class c are of several types.
func (c class) several() bool {
	return c == classNumbers || c == classMixed
}

// unmet is "not supported" for what, which names two sides that do not meet.
func unmet(what string) error {
	return fmt.Errorf("%w: %v", stmt.ErrNotSupported, what)
}

// String of the class c, as a message names it: an expression of the class classNumber is "of type
// null", as the evaluator types it.
func (c class) String() string {
	switch c {
	case classInteger:
		return "integer"
	case classReal:
		return "real"
	case classText:
		return "text"
	case classBlob:
		return "blob"
	case classNumbers:
		return "integer or real"
	case classMixed:
		return "one of several"
	}
	return "null"
}

// columnClass of a column of the type typ: one for INT and INTEGER. A column of a body can have values
// of several types.
func columnClass(typ s4qlpb.Type) class {
	switch typ {
	case s4qlpb.Type_TYPE_INT, s4qlpb.Type_TYPE_INTEGER:
		return classInteger
	case s4qlpb.Type_TYPE_REAL:
		return classReal
	case s4qlpb.Type_TYPE_TEXT:
		return classText
	case s4qlpb.Type_TYPE_BLOB:
		return classBlob
	case expr.ColumnNumber:
		return classNumbers
	case expr.ColumnMixed:
		return classMixed
	}
	return classAny
}

// expressionClass of the expression e, bound as b: the class of the type of b, and for an expression
// whose every value is NULL, because an argument of it is NULL, the class of what it is: classText
// for text, which never meets a number, and classNumber for arithmetic, which never meets text or a
// blob. A column alone has the class of its column. A CASE or a function that gives one of several
// values has the class of all of them, and a function that [stmt.Function.Computes] that of its result,
// as [expr.Bound.Values] says.
func expressionClass(e stmt.Expression, b *expr.Bound) class {
	if e.Chooses() || e.Function.Computes() {
		return valuesClass(b.Values())
	}
	return boundClass(e, b.Type())
}

// slotClass of the aggregate e, whose results have the slot s.
func slotClass(e stmt.Expression, s expr.Slot) class {
	if len(e.Operands) > 0 && (e.Operands[0].Chooses() || e.Operands[0].Function.Computes()) {
		return valuesClass(s.Values())
	}
	return boundClass(e, s.Type)
}

// valuesClass of the type and the arithmetic of [expr.Bound.Values].
func valuesClass(typ expr.Type, arithmetic bool) class {
	switch {
	case typ == expr.TypeMixed:
		return classMixed
	case typ == expr.TypeNull && !arithmetic:
		return classAny
	}
	return boundClass(stmt.Expression{}, typ)
}

// boundClass of an expression or an aggregate slot with the bound type typ.
func boundClass(e stmt.Expression, typ expr.Type) class {
	switch typ {
	case expr.TypeInteger:
		return classInteger
	case expr.TypeReal:
		return classReal
	case expr.TypeText:
		return classText
	case expr.TypeBlob:
		return classBlob
	case expr.TypeNumber:
		return classNumbers
	case expr.TypeMixed:
		return classMixed
	}
	if e.Kind == stmt.ExprAggregate {
		// A min, max, or sum can be bound as NULL. A NULL literal or parameter
		// has no class, while an expression keeps its text or numeric context.
		e = e.Operands[0]
		if e.Kind == stmt.ExprValue || e.Kind == stmt.ExprParameter {
			return classAny
		}
	}
	if isText(e) {
		return classText
	}
	return classNumber
}

// valueClass of the value v.
func valueClass(v *s4qlpb.Value) class {
	switch v.WhichKind() {
	case s4qlpb.Value_Integer_case:
		return classInteger
	case s4qlpb.Value_Real_case:
		return classReal
	case s4qlpb.Value_Text_case:
		return classText
	case s4qlpb.Value_Blob_case:
		return classBlob
	}
	return classAny
}

// comparable reports whether values of the classes a and b may meet in a comparison or an
// assignment: where they are the same, or either is that of NULL, or one is classNumber and the other
// a number. So text and blobs never meet arithmetic, whatever its arguments, also arithmetic whose
// every value is NULL: SQLite converts a number to text or a blob by the affinity of a column, and
// orders a number before text and blobs elsewhere, so the rule refuses them from the types alone. And
// text never meets a number, also text whose every value is NULL: SQLite's `lower(v) > 1` is true for
// every row whose v is not NULL.
func comparable(a, b class) bool {
	number := func(c class) bool { return c == classInteger || c == classReal || c == classNumber }
	if a.several() || b.several() {
		return false
	}
	return a == b || a == classAny || b == classAny || (a == classNumber && number(b)) || (b == classNumber && number(a))
}

// expressionName of an expression of the class c in a message: "an expression of type integer".
func expressionName(c class) string {
	return fmt.Sprint("an expression of type ", c)
}

// valueName of the value v of the plain expression e, a literal or an argument, in a message:
// "an integer literal", "a real literal", "a string literal", "a blob literal", or
// "argument 1, which is text,". Any other expression is an internal error.
func valueName(e Expr, v *s4qlpb.Value) (string, error) {
	switch e := e.(type) {
	case *Parameter:
		if e.column != "" {
			return e.column, nil
		}
		return fmt.Sprintf("argument %v, which is %v,", e.Number, kindName(v)), nil
	case *Null:
		return "NULL", nil
	case *Integer:
		return "an integer literal", nil
	case *Real:
		return "a real literal", nil
	case *Text:
		return "a string literal", nil
	case *Blob:
		return "a blob literal", nil
	}
	return "", internalError("a value of an expression of type %T", e)
}

// columnName of the column at position of the table t in a message: "the column t.a of type INT",
// with the names as the table stores them, or "the column excluded.a of type INT" for a column of the
// row that an upsert proposes, of its combined table, as [excludedName] names it.
func columnName(t *s4qlpb.CreateTable, position int) string {
	c := t.GetColumns()[position]
	if name, ok := strings.CutPrefix(c.GetName(), excludedPrefix); ok {
		return fmt.Sprintf("the column excluded.%v of type %v", name, typeName(c.GetType()))
	}
	if name, col, ok := strings.Cut(c.GetName(), "\x00"); ok {
		if strings.HasPrefix(name, unnamed) {
			return fmt.Sprintf("the column %v of type %v", col, typeName(c.GetType()))
		}
		return fmt.Sprintf("the column %v.%v of type %v", name, col, typeName(c.GetType()))
	}
	if t.GetTable() == unnamed {
		return fmt.Sprintf("the column %v of type %v", c.GetName(), typeName(c.GetType()))
	}
	return fmt.Sprintf("the column %v.%v of type %v", t.GetTable(), c.GetName(), typeName(c.GetType()))
}

// scalar is a value of a side of a comparison of an expression, an integer, a real, text, a blob, or
// NULL, which it compares without an allocation of its own but for a blob.
type scalar struct {
	class class
	i     int64
	f     float64
	s     string
}

// scalarOf the value v of an expression: an integer, a real, text, a blob, which only randomblob
// gives, or NULL.
func scalarOf(v expr.Value) (scalar, error) {
	if i, ok := v.Integer(); ok {
		return scalar{class: classInteger, i: i}, nil
	}
	if f, ok := v.Real(); ok {
		return scalar{class: classReal, f: f}, nil
	}
	if s, ok := v.Text(); ok {
		return scalar{class: classText, s: s}, nil
	}
	if b, ok := v.Blob(); ok {
		return scalar{class: classBlob, s: string(b)}, nil
	}
	if v.Null() {
		return scalar{}, nil
	}
	return scalar{}, internalError("a value of type %v in a comparison of an expression", v.Type())
}

// protoScalar of the value v of a column or of a constant: an integer, a real, text, a blob, or NULL.
// Any other is an internal error, which the checks of the types rule out.
func protoScalar(v *s4qlpb.Value) (scalar, error) {
	switch v.WhichKind() {
	case s4qlpb.Value_Integer_case:
		return scalar{class: classInteger, i: v.GetInteger()}, nil
	case s4qlpb.Value_Real_case:
		return scalar{class: classReal, f: v.GetReal()}, nil
	case s4qlpb.Value_Text_case:
		return scalar{class: classText, s: v.GetText()}, nil
	case s4qlpb.Value_Blob_case:
		return scalar{class: classBlob, s: string(v.GetBlob())}, nil
	case s4qlpb.Value_Null_case:
		return scalar{}, nil
	}
	return scalar{}, internalError("a value of kind %v in a comparison of an expression", v.WhichKind())
}

// compareScalars a and b, which are of one class and not NULL, as SQLite compares them: numbers by
// their number, with 0.0 the same as -0.0, and text and blobs by their bytes, as the collation BINARY
// and memcmp do.
func compareScalars(a, b scalar) (int, error) {
	switch {
	case a.class != b.class:
		return 0, internalError("a comparison of values of the classes %v and %v", a.class, b.class)
	case a.class == classInteger:
		return cmp.Compare(a.i, b.i), nil
	case a.class == classReal:
		return cmp.Compare(a.f, b.f), nil
	case a.class == classText, a.class == classBlob:
		return strings.Compare(a.s, b.s), nil
	}
	return 0, internalError("a comparison of values of class %v", a.class)
}
