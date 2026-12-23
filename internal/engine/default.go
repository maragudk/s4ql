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

// storedOperators are the operators of an expression of a default as a commit object has them, by
// the kind of the node of the statement pass. What each computes never changes; see above.
var storedOperators = map[stmt.ExpressionKind]s4qlpb.Operator{
	stmt.ExprNegate:   s4qlpb.Operator_OPERATOR_NEGATE,
	stmt.ExprAdd:      s4qlpb.Operator_OPERATOR_ADD,
	stmt.ExprSubtract: s4qlpb.Operator_OPERATOR_SUBTRACT,
	stmt.ExprMultiply: s4qlpb.Operator_OPERATOR_MULTIPLY,
	stmt.ExprDivide:   s4qlpb.Operator_OPERATOR_DIVIDE,
	stmt.ExprConcat:   s4qlpb.Operator_OPERATOR_CONCATENATE,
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
}

// passOperators and passFunctions are [storedOperators] and [storedFunctions] the other way around.
var (
	passOperators = func() map[s4qlpb.Operator]stmt.ExpressionKind {
		inverted := map[s4qlpb.Operator]stmt.ExpressionKind{}
		for kind, operator := range storedOperators {
			inverted[operator] = kind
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
// default, such as a column, a parameter, or a NULL.
func storedDefault(e stmt.Expression) (*s4qlpb.Expression, error) {
	if e.Kind == stmt.ExprValue {
		if _, null := e.Value.(stmt.Null); null {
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
		operand, err := storedDefault(o)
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
	operator, ok := storedOperators[e.Kind]
	if !ok {
		return nil, internalError("a default with a node of the kind %v, which a commit object has no value for", int(e.Kind))
	}
	return s4qlpb.Expression_builder{Operation: s4qlpb.Operation_builder{Operator: new(operator), Operands: operands}.Build()}.Build(), nil
}

// defaultExpression of the tree e of the DEFAULT of a column, which is no literal alone: the
// expression of the statement pass that [storedDefault] wrote it from, without its spans, for the
// evaluator. A table holds only a tree that [storedDefault] gives, so every other tree is an internal
// error: one with an operator or a function that the engine does not know, with another number of
// operands or arguments than it takes, or with a NULL.
func defaultExpression(e *s4qlpb.Expression) (stmt.Expression, error) {
	operands := func(stored []*s4qlpb.Expression) ([]stmt.Expression, error) {
		operands := make([]stmt.Expression, len(stored))
		for i, o := range stored {
			operand, err := defaultExpression(o)
			if err != nil {
				return nil, err
			}
			operands[i] = operand
		}
		return operands, nil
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
		default:
			return stmt.Expression{}, internalError("a literal of the kind %v inside the expression of a default", l.WhichKind())
		}
		return stmt.Expression{Kind: stmt.ExprValue, Value: v}, nil
	case s4qlpb.Expression_Operation_case:
		kind, ok := passOperators[e.GetOperation().GetOperator()]
		if !ok {
			return stmt.Expression{}, internalError("a default with the operator %v", e.GetOperation().GetOperator())
		}
		of, err := operands(e.GetOperation().GetOperands())
		if err != nil {
			return stmt.Expression{}, err
		}
		want := 2
		if kind == stmt.ExprNegate {
			want = 1
		}
		if len(of) != want {
			return stmt.Expression{}, internalError("a default with %v operands of the operator %v", len(of), e.GetOperation().GetOperator())
		}
		return stmt.Expression{Kind: kind, Operands: of}, nil
	case s4qlpb.Expression_Call_case:
		f, ok := passFunctions[e.GetCall().GetFunction()]
		if !ok {
			return stmt.Expression{}, internalError("a default that calls the function %v", e.GetCall().GetFunction())
		}
		of, err := operands(e.GetCall().GetArguments())
		if err != nil {
			return stmt.Expression{}, err
		}
		want := 1
		if f.Current() {
			want, of = 0, nil
		}
		if len(e.GetCall().GetArguments()) != want {
			return stmt.Expression{}, internalError("a default with %v arguments of the function %v", len(e.GetCall().GetArguments()), e.GetCall().GetFunction())
		}
		return stmt.Expression{Kind: stmt.ExprCall, Function: f, Operands: of}, nil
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
	// nullable reports whether the default may give NULL, as one that calls strftime may.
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
// each row. A value has the type of its column, or is NULL where the expression calls strftime, which gives NULL for a format that
// SQLite gives NULL for, and which the NOT NULL of the row then judges; one of another type, and NULL
// of an expression without strftime, is an internal error.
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
			bound.nullable = callsStrftime(e)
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

// callsStrftime reports whether e or an operand below it is a call of strftime, the one function
// that gives NULL of itself.
func callsStrftime(e stmt.Expression) bool {
	if e.Kind == stmt.ExprCall && e.Function == stmt.FuncStrftime {
		return true
	}
	return slices.ContainsFunc(e.Operands, callsStrftime)
}

// defaultError of the error err of the default of the column at position, as [fromExpr] gives it: an
// evaluation error as a [*DefaultError], and every other error as it is.
func (i *insert) defaultError(position int, err error) error {
	if ee, ok := errors.AsType[*expr.Error](err); ok {
		return &DefaultError{Table: i.table.GetTable(), Column: i.table.GetColumns()[position].GetName(), Err: ee}
	}
	return err
}
