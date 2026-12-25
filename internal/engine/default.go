package engine

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// The DEFAULT of a column that is an expression: `default ('m_' || lower(hex(x'00ff')))`.
//
// A CREATE TABLE writes the expression of the statement pass into the table as the tree of the commit
// format, an [*s4qlpb.Expression], as [storedDefault] gives it; a default that is a literal is the
// literal at the root of the tree. The text of the default is not kept. An insert that leaves the
// column out reads the tree back as the expression of the pass, as [defaultExpression] gives it, and
// computes it with the evaluator that computes every other expression of a statement, for each row
// that it builds, as [insert.compute] says. So a second instance, which has only the tree, computes
// it as the first does: the same value, or for randomblob and the functions of date and time the value
// of its own random bytes and its own clock.
//
// A stored operator or function never changes its meaning: what a value of [s4qlpb.Operator] or of
// [s4qlpb.Function] gives for its operands, and where it gives an error, is fixed for every tree that
// is stored with it. The evaluator computes the stored values, so a change of what it gives for one of
// the kinds and functions below, or of where it fails, is a change of a stored meaning, and needs a
// new value of the enumeration, with a line of its own here, beside the old one, which keeps what it
// computes.

// passOperator is an operator of the statement pass: the kind of its node, and for a comparison, a test
// for NULL, and IN the operator that the node has.
type passOperator struct {
	kind stmt.ExpressionKind
	op   stmt.Operator
}

// storedOperators are the operators of an expression of a default as a commit object has them, by
// the operator of the statement pass. What each computes never changes; see above.
var storedOperators = map[passOperator]s4qlpb.Operator{
	{kind: stmt.ExprNegate}:                             s4qlpb.Operator_OPERATOR_NEGATE,
	{kind: stmt.ExprAdd}:                                s4qlpb.Operator_OPERATOR_ADD,
	{kind: stmt.ExprSubtract}:                           s4qlpb.Operator_OPERATOR_SUBTRACT,
	{kind: stmt.ExprMultiply}:                           s4qlpb.Operator_OPERATOR_MULTIPLY,
	{kind: stmt.ExprDivide}:                             s4qlpb.Operator_OPERATOR_DIVIDE,
	{kind: stmt.ExprConcat}:                             s4qlpb.Operator_OPERATOR_CONCATENATE,
	{kind: stmt.ExprCompare, op: stmt.OpEqual}:          s4qlpb.Operator_OPERATOR_EQUAL,
	{kind: stmt.ExprCompare, op: stmt.OpNotEqual}:       s4qlpb.Operator_OPERATOR_NOT_EQUAL,
	{kind: stmt.ExprCompare, op: stmt.OpLess}:           s4qlpb.Operator_OPERATOR_LESS,
	{kind: stmt.ExprCompare, op: stmt.OpLessOrEqual}:    s4qlpb.Operator_OPERATOR_LESS_OR_EQUAL,
	{kind: stmt.ExprCompare, op: stmt.OpGreater}:        s4qlpb.Operator_OPERATOR_GREATER,
	{kind: stmt.ExprCompare, op: stmt.OpGreaterOrEqual}: s4qlpb.Operator_OPERATOR_GREATER_OR_EQUAL,
	{kind: stmt.ExprIsNull, op: stmt.OpIsNull}:          s4qlpb.Operator_OPERATOR_IS_NULL,
	{kind: stmt.ExprIsNull, op: stmt.OpIsNotNull}:       s4qlpb.Operator_OPERATOR_IS_NOT_NULL,
	{kind: stmt.ExprIn, op: stmt.OpIn}:                  s4qlpb.Operator_OPERATOR_IN,
	{kind: stmt.ExprIn, op: stmt.OpNotIn}:               s4qlpb.Operator_OPERATOR_NOT_IN,
	{kind: stmt.ExprAnd}:                                s4qlpb.Operator_OPERATOR_AND,
	{kind: stmt.ExprCase}:                               s4qlpb.Operator_OPERATOR_CASE,
	{kind: stmt.ExprMatch}:                              s4qlpb.Operator_OPERATOR_CASE_OF,
}

// storedFunctions are the functions of an expression of a default as a commit object has them, by
// the function of the statement pass. A function that the pass takes in a default, as
// [stmt.Function.InDefault] says, is here. What each computes never changes; see above. strftime
// and the functions of [stmt.Function.Current] read the time of the statement that computes the
// default, and randomblob draws new bytes at each computation, from the [expr.Env] of the statement.
var storedFunctions = map[stmt.Function]s4qlpb.Function{
	stmt.FuncLower:      s4qlpb.Function_FUNCTION_LOWER,
	stmt.FuncHex:        s4qlpb.Function_FUNCTION_HEX,
	stmt.FuncStrftime:   s4qlpb.Function_FUNCTION_STRFTIME,
	stmt.FuncRandomblob: s4qlpb.Function_FUNCTION_RANDOMBLOB,
	stmt.FuncDate:       s4qlpb.Function_FUNCTION_DATE,
	stmt.FuncTime:       s4qlpb.Function_FUNCTION_TIME,
	stmt.FuncDatetime:   s4qlpb.Function_FUNCTION_DATETIME,
	stmt.FuncUnixepoch:  s4qlpb.Function_FUNCTION_UNIXEPOCH,
	stmt.FuncJulianday:  s4qlpb.Function_FUNCTION_JULIANDAY,
	stmt.FuncCoalesce:   s4qlpb.Function_FUNCTION_COALESCE,
	stmt.FuncIfnull:     s4qlpb.Function_FUNCTION_IFNULL,
	stmt.FuncNullif:     s4qlpb.Function_FUNCTION_NULLIF,
	stmt.FuncIif:        s4qlpb.Function_FUNCTION_IIF,
	stmt.FuncIf:         s4qlpb.Function_FUNCTION_IF,

	stmt.FuncLength:      s4qlpb.Function_FUNCTION_LENGTH,
	stmt.FuncUpper:       s4qlpb.Function_FUNCTION_UPPER,
	stmt.FuncSubstr:      s4qlpb.Function_FUNCTION_SUBSTR,
	stmt.FuncSubstring:   s4qlpb.Function_FUNCTION_SUBSTRING,
	stmt.FuncReplace:     s4qlpb.Function_FUNCTION_REPLACE,
	stmt.FuncTrim:        s4qlpb.Function_FUNCTION_TRIM,
	stmt.FuncLtrim:       s4qlpb.Function_FUNCTION_LTRIM,
	stmt.FuncRtrim:       s4qlpb.Function_FUNCTION_RTRIM,
	stmt.FuncInstr:       s4qlpb.Function_FUNCTION_INSTR,
	stmt.FuncAbs:         s4qlpb.Function_FUNCTION_ABS,
	stmt.FuncRound:       s4qlpb.Function_FUNCTION_ROUND,
	stmt.FuncUnicode:     s4qlpb.Function_FUNCTION_UNICODE,
	stmt.FuncChar:        s4qlpb.Function_FUNCTION_CHAR,
	stmt.FuncTypeof:      s4qlpb.Function_FUNCTION_TYPEOF,
	stmt.FuncOctetLength: s4qlpb.Function_FUNCTION_OCTET_LENGTH,
	stmt.FuncCastInteger: s4qlpb.Function_FUNCTION_CAST_INTEGER,
	stmt.FuncCastReal:    s4qlpb.Function_FUNCTION_CAST_REAL,
	stmt.FuncCastText:    s4qlpb.Function_FUNCTION_CAST_TEXT,
	stmt.FuncCastBlob:    s4qlpb.Function_FUNCTION_CAST_BLOB,
	stmt.FuncMin:         s4qlpb.Function_FUNCTION_MIN,
	stmt.FuncMax:         s4qlpb.Function_FUNCTION_MAX,
}

// passOperators and passFunctions are [storedOperators] and [storedFunctions] the other way around.
var (
	passOperators = func() map[s4qlpb.Operator]passOperator {
		inverted := map[s4qlpb.Operator]passOperator{}
		for of, operator := range storedOperators {
			inverted[operator] = of
		}
		return inverted
	}()
	passFunctions = func() map[s4qlpb.Function]stmt.Function {
		inverted := map[s4qlpb.Function]stmt.Function{}
		for f, function := range storedFunctions {
			inverted[function] = f
		}
		return inverted
	}()
)

// storedDefault of the expression e of the DEFAULT of a column, as the statement pass gives it: the
// tree that a commit object holds for it, with a literal, an operation, or a call for each node, in
// the order of the operands. It is an internal error for a node that the pass never gives in a
// default, such as a column, a parameter, or a NULL that is neither a value that a CASE or a function may
// give nor compared.
func storedDefault(e stmt.Expression) (*s4qlpb.Expression, error) {
	return storedNode(e, false)
}

// takesNull reports whether an operand of e may be the literal NULL: of a CASE, a function that gives
// one of its arguments, a comparison, a test for NULL, IN, typeof, or a cast.
func takesNull(e stmt.Expression) bool {
	return e.Chooses() || e.Function == stmt.FuncTypeof || e.Function.Cast() != 0 || e.Kind == stmt.ExprCompare || e.Kind == stmt.ExprIsNull || e.Kind == stmt.ExprIn
}

// storedNode is [storedDefault] of an expression that may be the literal NULL, if null is set.
func storedNode(e stmt.Expression, null bool) (*s4qlpb.Expression, error) {
	if e.Kind == stmt.ExprValue {
		if _, isNull := e.Value.(stmt.Null); isNull && !null {
			return nil, internalError("a NULL inside the expression of a default")
		}
		v, err := eval(term(stmt.Term{Value: e.Value}), nil)
		if err != nil {
			return nil, err
		}
		return s4qlpb.Expression_builder{Literal: v}.Build(), nil
	}
	operands := make([]*s4qlpb.Expression, len(e.Operands))
	for i, o := range e.Operands {
		operand, err := storedNode(o, takesNull(e))
		if err != nil {
			return nil, err
		}
		operands[i] = operand
	}
	if e.Kind == stmt.ExprCall {
		f, ok := storedFunctions[e.Function]
		if !ok {
			return nil, internalError("a default that calls the function %v, which a commit object has no value for", e.Function)
		}
		return s4qlpb.Expression_builder{Call: s4qlpb.Call_builder{Function: new(f), Arguments: operands}.Build()}.Build(), nil
	}
	operator, ok := storedOperators[passOperator{kind: e.Kind, op: e.Operator}]
	if !ok {
		return nil, internalError("a default with a node of the kind %v, which a commit object has no value for", int(e.Kind))
	}
	return s4qlpb.Expression_builder{Operation: s4qlpb.Operation_builder{Operator: new(operator), Operands: operands}.Build()}.Build(), nil
}

// defaultExpression of the tree e of the DEFAULT of a column, which is no literal alone: the
// expression of the statement pass that [storedDefault] wrote it from, without its spans, for the
// evaluator. A table holds only a tree that [storedDefault] gives, so every other tree is an internal
// error: one with an operator or a function that the engine does not know, with another number of
// operands or arguments than it takes, or with a NULL where [takesNull] has none.
func defaultExpression(e *s4qlpb.Expression) (stmt.Expression, error) {
	x, err := passNode(e)
	if _, null := x.Value.(stmt.Null); err == nil && null {
		return stmt.Expression{}, internalError("a NULL as the expression of a default")
	}
	return x, err
}

// passNode is [defaultExpression] of a node, which may be the literal NULL.
func passNode(e *s4qlpb.Expression) (stmt.Expression, error) {
	operands := func(stored []*s4qlpb.Expression) ([]stmt.Expression, error) {
		operands := make([]stmt.Expression, len(stored))
		for i, o := range stored {
			operand, err := passNode(o)
			if err != nil {
				return nil, err
			}
			operands[i] = operand
		}
		return operands, nil
	}
	// whole is the node x if it has a number of operands that the pass gives it, and no NULL where it
	// takes none.
	whole := func(x stmt.Expression, of fmt.Stringer) (stmt.Expression, error) {
		n, least, most := len(x.Operands), 2, 2
		switch {
		case x.Function.Current():
			least, most = 0, 0
		case x.Function.Computes():
			if least, most = x.Function.Arguments(); most == 0 {
				most = n
			}
		case x.Kind == stmt.ExprNegate, x.Kind == stmt.ExprIsNull, x.Kind == stmt.ExprCall && !x.Chooses():
			least, most = 1, 1
		case x.Kind == stmt.ExprMatch:
			least, most = 3, n
		case x.Function == stmt.FuncIfnull, x.Function == stmt.FuncNullif:
		case x.Chooses(), x.Kind == stmt.ExprAnd, x.Kind == stmt.ExprIn:
			most = n
		}
		if n < least || n > most {
			return stmt.Expression{}, internalError("a default with %v operands of %v", n, of)
		}
		if n == 0 {
			// As the pass gives it.
			x.Operands = nil
		}
		for _, o := range x.Operands {
			if _, null := o.Value.(stmt.Null); null && !takesNull(x) {
				return stmt.Expression{}, internalError("a NULL as an operand of %v in the expression of a default", of)
			}
		}
		return x, nil
	}
	switch e.WhichKind() {
	case s4qlpb.Expression_Literal_case:
		var v stmt.Value
		switch l := e.GetLiteral(); l.WhichKind() {
		case s4qlpb.Value_Integer_case:
			v = stmt.Integer(l.GetInteger())
		case s4qlpb.Value_Real_case:
			v = stmt.Real(l.GetReal())
		case s4qlpb.Value_Text_case:
			v = stmt.Text(l.GetText())
		case s4qlpb.Value_Blob_case:
			v = stmt.Blob(l.GetBlob())
		case s4qlpb.Value_Null_case:
			v = stmt.Null{}
		default:
			return stmt.Expression{}, internalError("a literal of the kind %v inside the expression of a default", l.WhichKind())
		}
		return stmt.Expression{Kind: stmt.ExprValue, Value: v}, nil
	case s4qlpb.Expression_Operation_case:
		operator, ok := passOperators[e.GetOperation().GetOperator()]
		if !ok {
			return stmt.Expression{}, internalError("a default with the operator %v", e.GetOperation().GetOperator())
		}
		of, err := operands(e.GetOperation().GetOperands())
		if err != nil {
			return stmt.Expression{}, err
		}
		return whole(stmt.Expression{Kind: operator.kind, Operator: operator.op, Operands: of}, e.GetOperation().GetOperator())
	case s4qlpb.Expression_Call_case:
		f, ok := passFunctions[e.GetCall().GetFunction()]
		if !ok {
			return stmt.Expression{}, internalError("a default that calls the function %v", e.GetCall().GetFunction())
		}
		of, err := operands(e.GetCall().GetArguments())
		if err != nil {
			return stmt.Expression{}, err
		}
		return whole(stmt.Expression{Kind: stmt.ExprCall, Function: f, Operands: of}, e.GetCall().GetFunction())
	}
	return stmt.Expression{}, internalError("a default with a node of the kind %v", e.WhichKind())
}

// DefaultError is the evaluation error of the DEFAULT of a column that an insert leaves out, such as
// "s4ql: integer overflow in + in the DEFAULT of the column t.v". It names the operator or the
// function and the column, and no offset, since the expression is in no text of the statement that
// fails. It matches
// [expr.ErrEvaluation] and the kind of its error with [errors.Is], as the [*expr.Error] that it wraps
// does.
type DefaultError struct {
	// Table and Column of the default, by their names as the table stores them.
	Table, Column string
	// Err is the error of the evaluator, whose span is in no text.
	Err *expr.Error
}

func (e *DefaultError) Error() string {
	// The message of the evaluator, which names the kind and the operator or the function, without
	// the offset at its end.
	what := strings.TrimSuffix(e.Err.Error(), fmt.Sprintf(" (at offset %v)", e.Err.Span.Start))
	return fmt.Sprintf("%v in the DEFAULT of the column %v.%v", what, e.Table, e.Column)
}

func (e *DefaultError) Unwrap() error {
	return e.Err
}

// defaultTable keys the defaults of one table separately from the
// subqueries in [Engine.kept].
type defaultTable string

// boundDefault is the default of a column, bound for the evaluator once a row has needed it.
type boundDefault struct {
	*expr.Bound
	// nullable reports whether the default may give NULL, as [givesNull] says.
	nullable bool
}

// computes reports whether the insert has a default to compute: a column that its statement leaves
// out and whose default is an expression.
func (i *insert) computes() bool {
	return slices.ContainsFunc(i.defaults, func(d *s4qlpb.Expression) bool { return d != nil })
}

// computeFirst computes the expressions and then the defaults of the first row and keeps the row for
// [insert.complete]. It runs before the insert writes a row. Every row leaves out the same columns, so a
// default that fails whatever its row fails here, and only one that depends on its random bytes can fail
// for a later row.
func (i *insert) computeFirst() error {
	if i.first != nil || !i.computes() && !i.expressions() {
		return nil
	}
	if i.query != nil {
		first, err := i.compute(i.query.template)
		i.first = first
		return err
	}
	first, err := i.computeValues(0, i.src.data[0])
	if err != nil {
		return err
	}
	if first, err = i.compute(first); err != nil {
		return err
	}
	i.first = first
	return nil
}

// compute gives the row with the default of each column that has no value yet, one that the statement
// leaves out and whose default is an expression, in the order of the table, or the row itself if there
// is none. It runs when the row is built: once for each row, and never for a column that the statement
// gives a value, NULL among them. The expression is computed as every other expression of a statement
// is, by [bindExpression] and the evaluator, under the length limit of the database and with the
// [expr.Env] of the statement, so it fails with what the same expression gives in a statement:
// SQLite's `string or blob too big` for a text or a blob that is too long, as [fromExpr] says, and an
// evaluation error, as a [*DefaultError], for an overflow, a division by zero, a real that is not
// finite, a time outside the range of the functions of date and time, or a length of randomblob below
// 1. Those functions see the time of the statement, the same in every row and in every other
// expression of the statement, and randomblob draws anew at each computation, for each column and
// each row. A value has the type of its column, or is NULL where the expression has a node that
// gives NULL of itself, as [givesNull] says, which the NOT NULL of the row then judges; one of another type, and NULL of any other expression, is
// an internal error.
//
// It runs after every refusal of the statement and before the NOT NULL of the row, as SQLite computes
// the values of a row before it checks them; see [insert.check]. The row of the source stays as it
// is, so the values computed for a row are dropped once the row is written.
func (i *insert) compute(row []*s4qlpb.Value) ([]*s4qlpb.Value, error) {
	if !i.computes() {
		return row, nil
	}
	columns := i.table.GetColumns()
	if len(row) != len(columns) || len(i.defaults) != len(columns) {
		return nil, internalError("an insert of %v values with %v defaults into %v columns", len(row), len(i.defaults), len(columns))
	}
	if i.bound == nil {
		i.bound = make([]boundDefault, len(columns))
	}
	row = slices.Clone(row)
	for position, d := range i.defaults {
		if d == nil || row[position] != nil {
			continue
		}
		bound := &i.bound[position]
		if bound.Bound == nil {
			if i.keepDefaults != nil {
				// The planted bug clears defaults only on local CREATE or DROP.
				key := defaultTable(stmt.Name{Value: i.table.GetTable()}.Fold())
				table, _ := i.keepDefaults.kept.LoadOrStore(key, new(sync.Map))
				name := stmt.Name{Value: columns[position].GetName()}.Fold()
				tree, _ := table.(*sync.Map).LoadOrStore(name, d)
				d = tree.(*s4qlpb.Expression)
			}
			e, err := defaultExpression(d)
			if err != nil {
				return nil, err
			}
			if i.operandsReversed {
				// The planted bug.
				e = reversedOperands(e)
			}
			if i.plantedForms != nil {
				e = i.plantedForms(e)
			}
			if bound.Bound, err = bindExpression(i.table, e, nil, i.limit, i.env); err != nil {
				return nil, i.defaultError(position, err)
			}
			bound.nullable = givesNull(e)
		}
		v, err := bound.Eval(nil)
		if err != nil && i.defaultErrorNull && errors.Is(err, expr.ErrEvaluation) && !errors.Is(err, expr.ErrTooLong) {
			// The planted bug: NULL in place of the evaluation error.
			row[position] = null()
			continue
		}
		if err != nil {
			return nil, i.defaultError(position, fromExpr(err))
		}
		value := v.Proto()
		if value.HasNull() && !bound.nullable || !value.HasNull() && columnClass(columns[position].GetType()) != valueClass(value) {
			return nil, internalError("the default of the column %v, of the type %v, gives a value of the kind %v", columns[position].GetName(), columns[position].GetType(), value.WhichKind())
		}
		row[position] = value
	}
	return row, nil
}

// givesNull reports whether e or an operand below it is one of those that give NULL of themselves: a
// call of strftime, of unicode, for the empty text, or of substr, for the empty blob, a CASE, a function
// that gives one of its arguments, or a literal NULL.
func givesNull(e stmt.Expression) bool {
	switch e.Function {
	case stmt.FuncStrftime, stmt.FuncUnicode, stmt.FuncSubstr, stmt.FuncSubstring:
		return true
	}
	if _, null := e.Value.(stmt.Null); null || e.Chooses() {
		return true
	}
	return slices.ContainsFunc(e.Operands, givesNull)
}

// defaultError of the error err of the default of the column at position, as [fromExpr] gives it: an
// evaluation error as a [*DefaultError], and every other error as it is.
func (i *insert) defaultError(position int, err error) error {
	if ee, ok := errors.AsType[*expr.Error](err); ok {
		return &DefaultError{Table: i.table.GetTable(), Column: i.table.GetColumns()[position].GetName(), Err: ee}
	}
	return err
}
