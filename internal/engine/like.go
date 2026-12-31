package engine

import (
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// LIKE and NOT LIKE are a filter: they serve no access, and are tested on each row that the conditions
// before them let through, but for one between values, which is tested once. [expr.Like] says what they
// give. A pattern and an escape character that are the same for every row are checked before any, as every
// value without a column is computed, or in an OR when the first row reaches the condition.
//
// SQLite reads `x like p escape e` as the call like(p, x, e), which decides the order in which it looks
// up the names. The values are computed in the order of the text, as those of every other condition.

// isLike reports whether op is LIKE or NOT LIKE.
func isLike(op stmt.Operator) bool {
	return op == stmt.OpLike || op == stmt.OpNotLike
}

// like reports whether the condition of LIKE or NOT LIKE is true of the row, which neither is where one
// of its operands is NULL. It computes each of them, in the order of the text, and the first error ends
// it.
func (c condition) like(row []*s4qlpb.Value) (bool, error) {
	tested := operand{fixed: c.fixed, value: c.tested, position: c.position, per: c.test}
	x, err := tested.of(row)
	if err != nil {
		return false, err
	}
	var after [2]expr.Value
	for i, e := range c.list {
		if after[i], err = (operand{fixed: true, value: e.value, per: e.per}).of(row); err != nil {
			return false, err
		}
	}
	v, err := c.matcher(x, after[0], after[1], len(c.list) > 1)
	if err != nil {
		return false, fromExpr(err)
	}
	matches, ok := v.Integer()
	return ok && (matches != 0) == (c.op == stmt.OpLike), nil
}

// likeConstants gives the error of LIKE for its pattern or its escape character where that is one value for
// the statement, whatever the rows: one that is computed for each row counts as NULL, which has none.
func (c condition) likeConstants() error {
	var after [2]expr.Value
	for i, e := range c.list {
		if e.per != nil {
			continue
		}
		var err error
		if after[i], err = expr.ValueOf(e.value); err != nil {
			return fromExpr(err)
		}
	}
	_, err := c.matcher(expr.Value{}, after[0], after[1], len(c.list) > 1)
	return fromExpr(err)
}

// operand of LIKE: per computes it for each row, or it is value if it is fixed, or the column at
// position.
type operand struct {
	fixed    bool
	value    *s4qlpb.Value
	position int
	per      *expr.Bound
}

// of gives the operand for the row.
func (o operand) of(row []*s4qlpb.Value) (expr.Value, error) {
	var v expr.Value
	var err error
	switch {
	case o.per != nil:
		v, err = o.per.Eval(row)
	case o.fixed:
		v, err = expr.ValueOf(o.value)
	case o.position < 0 || o.position >= len(row):
		return expr.Value{}, internalError("a condition of the column at %v of a row of %v values", o.position, len(row))
	default:
		v, err = expr.ValueOf(row[o.position])
	}
	if err != nil {
		return expr.Value{}, fromExpr(err)
	}
	return v, nil
}

// likeTypes binds the operands of the condition fc of LIKE or NOT LIKE of the table t into the condition
// c, in the order of the text. They may be of every type, since LIKE reads the text of each.
func (b build) likeTypes(fc Condition, t *s4qlpb.CreateTable, c *condition) error {
	c.matcher = b.env.Matcher()
	if fc.Expression.Present() {
		var err error
		if c.test, err = b.how.kept.bindExpression(t, b.positions(t), fc.Expression, b.args, b.limit, b.env); err != nil {
			return err
		}
	}
	for i, e := range fc.List {
		if _, _, err := b.side(e, t, &c.list[i], &c.list[i].constant); err != nil {
			return err
		}
	}
	return nil
}

// like resolves the names of the condition c of LIKE or NOT LIKE, as [resolver.likeOperands] says.
// missing is the error of the column that it tests, or nil.
func (n *resolver) like(c Condition, missing error) error {
	list := make([]stmt.Expression, len(c.List))
	for i, e := range c.List {
		list[i] = leafOf(e)
	}
	tested := c.Expression
	switch {
	case c.Tested != nil:
		tested = leafOf(c.Tested)
	case !tested.Present():
		return n.likeCall(c.Operator, list[0], func() error { return missing }, list[1:])
	}
	return n.likeOperands(c.Operator, list[0], tested, list[1:])
}

// leafOf the side e of a condition that is no subquery: its expression, a parameter, or a value without a name in
// the place of a literal.
func leafOf(e Expr) stmt.Expression {
	if a, ok := e.(*Arithmetic); ok {
		return a.Expression
	}
	if p, ok := e.(*Parameter); ok {
		return stmt.Expression{Kind: stmt.ExprParameter, Parameter: p.Number}
	}
	return stmt.Expression{Kind: stmt.ExprValue}
}

// likeOperands resolves the names of LIKE or NOT LIKE, op, as SQLite walks them: LIKE is a call, whose
// arguments are the pattern, the operand x before LIKE, and the escape character, and NOT LIKE is NOT of
// it, an operator, which ends the walk with a pending error.
func (n *resolver) likeOperands(op stmt.Operator, pattern, x stmt.Expression, escape []stmt.Expression) error {
	return n.likeCall(op, pattern, func() error { return n.resolve(x) }, escape)
}

// likeCall is [resolver.likeOperands] with x resolved by resolve.
func (n *resolver) likeCall(op stmt.Operator, pattern stmt.Expression, resolve func() error, escape []stmt.Expression) error {
	if op == stmt.OpNotLike && n.pending != nil {
		return n.pending
	}
	err := n.resolve(pattern)
	if err == nil {
		err = resolve()
	}
	if err == nil && len(escape) > 0 {
		err = n.resolve(escape[0])
	}
	switch err {
	case nil:
	case n.aggRefusal:
		return err
	default:
		n.pending = err
	}
	return nil
}
