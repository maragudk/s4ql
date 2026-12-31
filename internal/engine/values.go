package engine

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"

	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/sqlerr"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// The expressions of the VALUES of an insert: `values (?, unixepoch(), lower(?))`.
//
// VALUES reads no table, so an expression there names no column, and SQLite gives `no such column` for
// one that does, as [valueNames] says. The insert binds every expression of every row before it
// computes one, so that each refusal comes before anything is computed or written, as [insert.bindValues]
// says. It then computes the expressions of a row when it builds the row, in the order of the text, as
// [insert.computeValues] says. The value takes the place of the expression in the row, so that NOT
// NULL, the length of the record, the key, excluded.c, RETURNING, and the log meet it as they meet the
// value of a literal, and a replay computes nothing.

// boundValue is an expression of VALUES, bound to the arguments, for the column at position.
type boundValue struct {
	position int
	// class of the values of the expression e, for the check of the type of the column.
	class class
	bound *expr.Bound
	e     stmt.Expression
	// long reports whether a literal of the expression is longer than the length limit, which SQLite
	// finds when it computes the row.
	long bool
}

// rowShapes of the rows of v, for the order of SQLite's errors of an insert.
func rowShapes(v *Values, b bugs) []stmt.RowShape {
	shapes := make([]stmt.RowShape, len(v.Rows))
	for i, row := range v.Rows {
		shapes[i] = stmt.ShapeOf(row, func(e Expr) stmt.Expression {
			if a, ok := e.(*Arithmetic); ok {
				return a.Expression
			}
			return stmt.Expression{}
		})
	}
	b.plantShapes(v, shapes)
	return shapes
}

// rowsError of the rows of v: the error that SQLite gives for the numbers of their values before it
// looks for the table, as [stmt.RowsError] gives it, or nil.
func rowsError(v *Values, b bugs) error {
	shapes := rowShapes(v, b)
	if b.insertWidthsFirst {
		// The planted bug.
		for i := range shapes {
			shapes[i].Cast, shapes[i].PerRow = false, false
		}
	}
	if err := stmt.RowsError(shapes); err != nil {
		return err
	}
	return nil
}

// valueNames gives SQLite's error for the names in the rows of v, which VALUES never finds, and for the
// numbers of values that SQLite checks among them, as [stmt.NamesError] says, or nil. The names of a
// row are looked for in the order of the text, one value at a time.
func valueNames(v *Values, b bugs) error {
	names := func(row int) error {
		for _, e := range v.Rows[row] {
			if a, ok := e.(*Arithmetic); ok {
				n := &resolver{lookup: func(name stmt.Name, _ bool) error { return missingColumn(nil, name) }}
				if err := n.all(a.Expression); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if b.insertFirstRowFirst {
		// The planted bug.
		for row := range v.Rows {
			if err := names(row); err != nil {
				return err
			}
		}
	}
	return stmt.NamesError(rowShapes(v, b), names)
}

// expressions reports whether a value of the insert is an expression.
func (i *insert) expressions() bool {
	return slices.ContainsFunc(i.exprs, func(row []Expr) bool { return slices.ContainsFunc(row, isExpression) })
}

// isExpression reports whether e is an expression that the insert computes, and not a literal, a
// parameter, or nil.
func isExpression(e Expr) bool {
	_, ok := e.(*Arithmetic)
	return ok
}

// bindValues binds each expression of VALUES to the arguments, in the order of the text, and fails with
// "not supported" for the first argument of a type that its place does not take, as [bindExpression]
// says. It computes nothing. A literal that is longer than the length limit is no error
// here: SQLite fails when it builds its row, as [insert.computeValues] does.
func (i *insert) bindValues() error {
	if i.values != nil || !i.expressions() {
		return nil
	}
	i.values = make([][]boundValue, len(i.exprs))
	for n, row := range i.exprs {
		env := i.wrong.plantEnv(i.valueEnv, i.e, true)
		for _, position := range i.positions {
			a, ok := row[position].(*Arithmetic)
			if !ok {
				continue
			}
			v := boundValue{position: position, e: i.argumentsOfFirst(n, a.Expression)}
			var err error
			if v.bound, err = i.bindValue(v.e, i.limit, env); isTooBig(err) {
				v.long = true
				v.bound, err = i.bindValue(v.e, math.MaxInt, env)
			}
			if err != nil {
				return err
			}
			v.class = expressionClass(v.e, v.bound)
			i.values[n] = append(i.values[n], v)
		}
	}
	return nil
}

// bindValue of the expression e, which has no column, under the length limit, with env.
func (i *insert) bindValue(e stmt.Expression, limit int, env expr.Env) (*expr.Bound, error) {
	return i.kept.bindExpression(nil, nil, e, i.args, limit, env)
}

// isTooBig reports whether err is SQLite's `string or blob too big`.
func isTooBig(err error) bool {
	e, ok := errors.AsType[*sqlerr.Error](err)
	return ok && e.Code == sqlerr.CodeTooBig
}

// checkValueType of the expression of the n-th row for the column at position: "not supported" for one
// of another class than its column, as the SET of an update refuses it.
func (i *insert) checkValueType(n, position int) error {
	k := slices.IndexFunc(i.values[n], func(v boundValue) bool { return v.position == position })
	if k < 0 {
		return internalError("an expression of VALUES that is not bound")
	}
	if c := i.values[n][k].class; !comparable(columnClass(i.table.GetColumns()[position].GetType()), c) {
		return unmet(fmt.Sprintf("%v for %v", expressionName(c), columnName(i.table, position)))
	}
	return nil
}

// computeValues gives the n-th row of the source with the value of each of its expressions, which it
// computes in the order of the text, or the row itself if it has none. The first that fails fails the
// row: with SQLite's `string or blob too big`, or with an evaluation error of the evaluator. The row of
// the source stays as it is.
func (i *insert) computeValues(n int, row []*s4qlpb.Value) ([]*s4qlpb.Value, error) {
	if i.values == nil || len(i.values[n]) == 0 {
		return row, nil
	}
	row = slices.Clone(row)
	for k, v := range i.values[n] {
		if v.long {
			i.failed = n + 1
			return nil, &stepError{err: tooBig()}
		}
		if first := i.ofFirst(n, k); first != nil {
			// The planted bug.
			row[v.position] = first
			continue
		}
		value, err := v.bound.Eval(nil)
		if err != nil && i.wrong.valuesErrorNull && errors.Is(err, expr.ErrEvaluation) && !errors.Is(err, expr.ErrTooLong) {
			// The planted bug.
			row[v.position] = null()
			continue
		}
		if err != nil {
			i.failed = n + 1
			return nil, fromExpr(err)
		}
		row[v.position] = value.Proto()
		if c := i.table.GetColumns()[v.position]; i.wrong.valuesDefaultForNull && row[v.position].HasNull() && c.GetDefault().HasLiteral() {
			// The planted bug.
			row[v.position] = c.GetDefault().GetLiteral()
		}
	}
	return row, nil
}

// hold the values that the insert has computed for the expressions of the n-th row until
// [insert.takeHeld] takes them, in the order of the rows. They can be far longer than the text of the
// statement, so they are in a spool as the rows of RETURNING are: in memory while they are few, then in
// a temporary database, and against the budget of the statement. An engine without the spool keeps them
// in the row of the source.
func (i *insert) hold(ctx context.Context, n int, row []*s4qlpb.Value) error {
	if i.values == nil || len(i.values[n]) == 0 {
		return nil
	}
	if i.e == nil || i.e.newReturning == nil {
		i.src.data[n] = row
		return nil
	}
	if i.held == nil {
		held, err := i.e.newReturning(i.usage, i.e.returningMemory)
		if err != nil {
			return err
		}
		i.held = held
	}
	values := make([]*s4qlpb.Value, len(i.values[n]))
	for k, v := range i.values[n] {
		values[k] = row[v.position]
	}
	return i.held.Put(ctx, nil, values)
}

// takeHeld gives the n-th row of the source with the values that [insert.hold] holds for it.
func (i *insert) takeHeld(ctx context.Context, n int, row []*s4qlpb.Value) ([]*s4qlpb.Value, error) {
	if i.held == nil || len(i.values[n]) == 0 {
		return row, nil
	}
	values, err := i.held.Next(ctx)
	if err != nil {
		return nil, err
	}
	if len(values) != len(i.values[n]) {
		return nil, internalError("%v values held for the %v expressions of a row", len(values), len(i.values[n]))
	}
	row = slices.Clone(row)
	for k, v := range i.values[n] {
		row[v.position] = values[k]
	}
	return row, nil
}

// discardHeld closes the spool of [insert.hold], or that of the rows of a select, if there is one.
func (i *insert) discardHeld(ctx context.Context) {
	if i.query != nil {
		i.query.discard(ctx)
	}
	if i.held != nil {
		_ = i.held.Close(ctx)
	}
}
