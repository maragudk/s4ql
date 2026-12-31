package engine

import (
	"cmp"
	"context"
	"slices"

	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// An OR is one condition of the filter that has it, [stmt.OpOr], and holds its sides, each a list of
// conditions that AND joins. It is tested on each row that the access gives and that the conditions before it let through,
// at its place in the text. An OR whose every side bounds one column of a key also serves the access, as [rangesOf] says.
// It serves no lookup of a join, and no condition in it serves anything on its own.
//
// A row goes through it as through SQLite's: the sides from the left, up to the first whose every
// condition is true, and the conditions of a side up to the first that is not true. Nothing after that is
// computed, so its error does not come. That holds for the parts without a column too, which a condition
// outside an OR has computed before any row is read: inside one, an expression without a column and a
// subquery are computed when the first row reaches their condition, and keep their value for the rest of
// the statement, as [build.later] says.

// all reports whether every one of the conditions is true of the row, which it tests in their order, up
// to the first that is not. A condition inside an OR first gets the values that it computes once.
func all(conditions []condition, row []*s4qlpb.Value, limit int) (bool, error) {
	for i := range conditions {
		c := &conditions[i]
		if c.first != nil {
			if err := c.first(); err != nil {
				return false, err
			}
			c.first = nil
		}
		ok, err := c.holds(row, limit)
		if err != nil || !ok {
			return false, err
		}
	}
	return true, nil
}

// either reports whether a side of the OR c is true of the row, up to the first that is.
func (c condition) either(row []*s4qlpb.Value, limit int) (bool, error) {
	if c.bugs != nil {
		return c.bugs.either(c, row, limit)
	}
	for _, side := range c.sides {
		ok, err := all(side, row, limit)
		if err != nil || ok {
			return ok, err
		}
	}
	return false, nil
}

// orTypes of the sides of the OR c, whose plan is fc, of the scan s, as [build.types] checks them. An OR
// whose every condition is between values is one between values itself, and so is an EXISTS in it, whose
// value is one for the statement.
func (b build) orTypes(fc Condition, s *scan, c *condition) error {
	c.once, c.bugs = true, b.how.bugs.ofOr()
	for i, side := range fc.Sides {
		if err := b.types(&Filter{Conditions: side}, s, c.sides[i]); err != nil {
			return err
		}
		for j := range c.sides[i] {
			inside := &c.sides[i][j]
			if !inside.match {
				inside.atStart = textsAtStart(side[j:j+1], c.sides[i][j:j+1])
			}
			exists := inside.op == stmt.OpExists
			c.once = c.once && (inside.once || exists) && !inside.correlated()
			c.inLoop = c.inLoop || inside.inLoop || exists
		}
	}
	return nil
}

// later leaves what the conditions inside the OR c compute once for the first row that reaches them,
// but for their [textsAtStart], whose error comes before any row. [build.compute] adds the subqueries.
func (b build) later(c *condition) error {
	for _, side := range c.sides {
		for i := range side {
			inside := side[i : i+1]
			if inside[0].sides != nil {
				if err := b.later(&inside[0]); err != nil {
					return err
				}
				if inside[0].once {
					inside[0].first = func() error {
						if err := b.test(inside, false); err != nil {
							return err
						}
						return b.settle(inside)
					}
				}
				continue
			}
			if err := evalTexts(inside[0].atStart); err != nil {
				return err
			}
			if c := inside[0]; c.once || c.testedConstant != nil || c.constant != nil || c.list != nil {
				inside[0].first = func() error { return b.constants(inside) }
			}
		}
	}
	return nil
}

// subqueriesLater leaves each subquery of a condition inside an OR of the conditions, whose plans are
// fcs, for the first row that reaches the condition, after its constants. It puts the number of each in
// reads, where [build.compute] puts the place of its read in those of the scan s.
func (b build) subqueriesLater(ctx context.Context, s *scan, fcs []Condition, conditions []condition, reads map[int]int) error {
	for i, fc := range fcs {
		for j, side := range fc.Sides {
			if err := b.sideLater(ctx, s, side, conditions[i].sides[j], reads); err != nil {
				return err
			}
		}
	}
	return nil
}

// sideLater does for the conditions of one side what [build.subqueriesLater] says.
func (b build) sideLater(ctx context.Context, s *scan, fcs []Condition, side []condition, reads map[int]int) error {
	for i, fc := range fcs {
		if fc.Sides != nil {
			if err := b.subqueriesLater(ctx, s, fcs[i:i+1], side[i:i+1], reads); err != nil {
				return err
			}
			continue
		}
		type place struct {
			in     *inner
			offset int
			at     subqueryPlace
		}
		var places []place
		if e, ok := fc.Value.(*Exists); ok {
			in, err := b.subs.existsAt(e, nil)
			if err != nil {
				return err
			}
			places = append(places, place{in: in, at: subqueryPlace{condition: &side[i]}})
		}
		for _, sub := range fc.subqueries() {
			in, err := b.subs.at(sub, nil)
			if err != nil {
				return err
			}
			places = append(places, place{in: in, offset: sub.Offset, at: subqueryPlace{condition: &side[i], tested: Expr(sub) == fc.Tested}})
		}
		places = slices.DeleteFunc(places, func(p place) bool {
			if p.in.lateral == nil {
				return false
			}
			// It runs for each row that reaches it.
			reads[p.in.number] = -1
			return true
		})
		if places == nil {
			continue
		}
		for _, p := range places {
			reads[p.in.number] = -1
			if err := b.atStart(p.in); err != nil {
				return err
			}
			if p.in.filter != nil && p.in.set == nil {
				if err := evalTexts(textsAtStart(p.in.filter.Conditions, p.in.conditions)); err != nil {
					return err
				}
			}
		}
		constants := side[i].first
		side[i].first = func() error {
			if constants != nil {
				if err := constants(); err != nil {
					return err
				}
			}
			for _, p := range places {
				var v *s4qlpb.Value
				var read subqueryRead
				var err error
				switch {
				case p.in.set != nil:
					read, err = b.readSet(ctx, p.in)
				case p.in.exists:
					v, read, err = b.exists(ctx, p.in)
				default:
					v, read, err = b.value(ctx, p.in, p.offset)
				}
				// A subquery that fails before it reads has no access yet.
				read.access = cmp.Or(read.access, "none")
				s.subqueries[reads[p.in.number]] = read
				if err != nil {
					return err
				}
				if p.in.set == nil {
					p.at.set(v)
				}
			}
			return b.settle(side[i : i+1])
		}
	}
	return nil
}

// textsAtStart of the conditions, whose plans are fcs, and of those of their sides: the expressions
// that SQLite computes when a statement starts, whatever a row reaches and also where the table has no
// row, but for two known differences, a CASE and a long list. Those are the sides of a comparison and of
// LIKE, its escape character, and the elements of IN that have a concatenation, of literals and arguments
// alone, also in a CAST or arithmetic, which are no calls in SQLite. SQLite computes these where a row
// reaches them:
//
//   - an expression with another call;
//   - the parts of a LIKE without a column, which is a call itself;
//   - the operand before IN, unless the list has one constant alone, since SQLite reads that as =;
//   - an expression in ON of a left join, but for one in a subquery there, unless WHERE rejects the row
//     of NULLs.
//
// SQLite also computes a CASE without a column at the start, which is not among the expressions here, and
// an element of a list of three or more without a column where a row reaches it, which is.
func textsAtStart(fcs []Condition, conditions []condition) []*expr.Bound {
	var texts []*expr.Bound
	add := func(e Expr, bound *expr.Bound) {
		if a, ok := e.(*Arithmetic); ok && hasConcat(a.Expression) && plain(a.Expression) && bound != nil {
			texts = append(texts, bound)
		}
	}
	for i, fc := range fcs {
		c := &conditions[i]
		for j, side := range fc.Sides {
			texts = append(texts, textsAtStart(side, c.sides[j])...)
		}
		if callsAlone(fc) {
			continue
		}
		if testedAtStart(fc) {
			add(fc.Tested, c.testedConstant)
		}
		add(fc.Value, c.constant)
		for j, e := range fc.List {
			add(e, c.list[j].constant)
		}
	}
	return texts
}

// callsAlone reports whether the condition fc is a LIKE without a column, which SQLite computes as the call
// that it is.
func callsAlone(fc Condition) bool {
	return (fc.Operator == stmt.OpLike || fc.Operator == stmt.OpNotLike) && fc.Tested != nil && !slices.ContainsFunc(fc.List, perRow)
}

// testedAtStart reports whether SQLite computes the left side of the condition fc, one without a column,
// when a statement starts: not that of IN, unless its list has one constant alone.
func testedAtStart(fc Condition) bool {
	return fc.Operator == stmt.OpLike || fc.Operator == stmt.OpNotLike || len(fc.List) == 0 || len(fc.List) == 1 && !perRow(fc.List[0])
}

// perRow reports whether e has a value for each row, as [stmt.Expression.PerRow] says.
func perRow(e Expr) bool {
	a, ok := e.(*Arithmetic)
	return ok && a.Expression.PerRow()
}

// hasConcat reports whether a node of the expression e is a concatenation.
func hasConcat(e stmt.Expression) bool {
	return e.Kind == stmt.ExprConcat || slices.ContainsFunc(e.Operands, hasConcat)
}

// plain reports whether every node of the expression e is a literal, a parameter, a concatenation, a
// CAST, or arithmetic.
func plain(e stmt.Expression) bool {
	switch e.Kind {
	case stmt.ExprValue, stmt.ExprParameter:
		return true
	case stmt.ExprConcat, stmt.ExprNegate, stmt.ExprAdd, stmt.ExprSubtract, stmt.ExprMultiply, stmt.ExprDivide:
	default:
		if e.Function.Cast() == 0 {
			return false
		}
	}
	return !slices.ContainsFunc(e.Operands, func(o stmt.Expression) bool { return !plain(o) })
}

// evalTexts computes the texts for a length above the limit, as [expr.Bound.Long] does. Any other error
// comes where a row reaches it.
func evalTexts(texts []*expr.Bound) error {
	for _, bound := range texts {
		if err := bound.Long(); err != nil {
			return fromExpr(err)
		}
	}
	return nil
}
