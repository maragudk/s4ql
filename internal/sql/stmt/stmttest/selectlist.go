package stmttest

import (
	"fmt"
	"math"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// The select list of the piece of work the select list: expressions, comparisons, tests for NULL,
// and EXISTS as result columns, aliases, an ORDER BY of an alias, a select without FROM, and EXISTS
// in the WHERE of a select, an update, and a delete. Every draw is from [Sequence.rSelectList].

// SelectListRefused are texts that the statement pass refuses in the select list, or around it, each
// with the name of a table for %[1]v and of a column for %[2]v.
var SelectListRefused = []string{
	"select %[2]v + 1 n from %[1]v",                                  // alias without AS
	"select %[2]v as 'n' from %[1]v",                                 // single-quoted name
	"select *, %[2]v as n from %[1]v order by n",                     // alias after * in ORDER BY
	"select 1 where 1",                                               // WHERE without FROM
	"select 1 as n order by n",                                       // ORDER BY without FROM
	"select 1 limit 1",                                               // LIMIT without FROM
	"select (%[2]v) from %[1]v",                                      // parentheses
	"select (%[2]v = 1) from %[1]v",                                  // parentheses
	"select count(*) from %[1]v",                                     // function other than lower or hex
	"select distinct %[2]v from %[1]v",                               // DISTINCT or ALL
	"select not exists (select * from %[1]v)",                        // NOT operator
	"select %[2]v = 1 and %[2]v = 2 from %[1]v",                      // AND as a value
	"select %[2]v = 1 or %[2]v = 2 from %[1]v",                       // OR as a value
	"select 1 = 1 = 1",                                               // comparison as an operand
	"select exists (select * from %[1]v) + 1",                        // EXISTS as an operand
	"select %[2]v is 1 from %[1]v",                                   // IS with a value other than NULL
	"select %[2]v in (select %[2]v from %[1]v) from %[1]v",           // IN
	"select (select %[2]v from %[1]v) from %[1]v",                    // subquery
	"select exists (select %[2]v as x from %[1]v)",                   // alias in a subquery
	"select exists (select 1)",                                       // SELECT without FROM
	"select exists (select * from %[1]v where exists (select 1))",    // subquery in a subquery
	"delete from %[1]v returning exists (select * from %[1]v)",       // result column other than a column or *
	"update %[1]v set %[2]v = exists (select * from %[1]v)",          // EXISTS
	"select * from %[1]v order by exists (select * from %[1]v)",      // ordering term other than a column
	"select %[2]v from %[1]v where not exists (select * from %[1]v)", // NOT operator
}

// aliases are the names of the aliases of a select list, besides the names of its columns.
var aliases = []string{"n", "e", "x1", `"n"`, "N", `"two words"`}

// results gives the select list of a select of table, as [Generator.Results] gives it: one for
// [Profile.SelectList] selects in four, and nil for the others, which [Sequence.selectList] gives
// then. One select in eight of those has no FROM, and its values have no column. Otherwise a select
// list has from one to four result columns: * one time in sixteen, a column of the shape three times
// in sixteen, an earlier result column again one time in sixteen, and otherwise a value, as
// [Sequence.listValue] draws it. One result column in two that is not * has an alias, as
// [Sequence.alias] draws it. The select list is kept in listed, for the ORDER BY and the WHERE.
func (q *Sequence) results(table stmt.Name) ([]stmt.ResultColumn, bool) {
	r, p := q.rSelectList, q.profile
	q.listed = nil
	if r.IntN(4) >= p.SelectList {
		return nil, false
	}
	without := r.IntN(8) == 0
	shape := q.shapeOf(table)
	var list []stmt.ResultColumn
	for i := range 1 + r.IntN(4) {
		var rc stmt.ResultColumn
		switch k := r.IntN(16); {
		case without:
			rc.Value = q.listValue(r, table, nil)
		case k == 0:
			rc.Star = true
		case k < 4:
			if q.fault(r, areaSelectList, 16) {
				rc.Column.Raw = q.columns[r.IntN(len(q.columns))]
			} else {
				rc.Column.Raw = q.spell(r, shape[r.IntN(len(shape))].Name.Value)
			}
		case k == 4 && i > 0:
			rc = list[r.IntN(i)]
		default:
			rc.Value = q.listValue(r, table, shape)
		}
		if !rc.Star && r.IntN(2) == 0 {
			rc.Alias.Raw = q.alias(r, shape, list)
		}
		list = append(list, rc)
	}
	if !without {
		q.listed = list
	}
	return list, without
}

// alias of a result column of a select list of the shape whose result columns before it are list:
// one of [aliases], or one time in four the name of a column of the shape, and one time in six the
// alias of an earlier result column; and one time in 48, as a fault of the area, a name longer than
// the length limit, which SQLite refuses.
func (q *Sequence) alias(r Rand, shape []stmt.Column, list []stmt.ResultColumn) string {
	switch {
	case q.fault(r, areaSelectList, 48):
		return strings.Repeat("a", LengthLimit+1)
	case r.IntN(6) == 0 && slices.ContainsFunc(list, func(rc stmt.ResultColumn) bool { return rc.Alias.Raw != "" }):
		for {
			if rc := list[r.IntN(len(list))]; rc.Alias.Raw != "" {
				return rc.Alias.Raw
			}
		}
	case r.IntN(4) == 0:
		return q.spell(r, shape[r.IntN(len(shape))].Name.Value)
	}
	return aliases[r.IntN(len(aliases))]
}

// listValue of a result column of a select of table, whose columns are those of the shape, or none
// for a select without FROM: a literal or a ?, arithmetic, text, a comparison, a test for NULL, or
// EXISTS, each about as often. Arithmetic is of a column of a number, or without a column, and one
// time in three it fails for some rows or for all, of an integer overflow, a division by zero, or a
// real result that is not finite. Text is of a column of text or of a blob, or without a column, and
// one time in six at the edge of the length limit. A comparison compares a column or an expression
// with a value of its type or NULL, or with another column. As faults of the area, an operand is of
// another type than its place takes, which s4ql refuses.
func (q *Sequence) listValue(r Rand, table stmt.Name, shape []stmt.Column) stmt.Term {
	switch r.IntN(6) {
	case 0:
		if r.IntN(4) == 0 {
			return stmt.Term{Value: stmt.Null{}}
		}
		return stmt.Term{Value: q.valueOf(r, Types[1+r.IntN(len(Types)-1)])}
	case 1:
		return stmt.Term{Expression: q.listArithmetic(r, shape)}
	case 2:
		return stmt.Term{Expression: q.listText(r, table, shape)}
	case 3:
		return stmt.Term{Expression: q.listComparison(r, table, shape)}
	case 4:
		op := []stmt.Operator{stmt.OpIsNull, stmt.OpIsNotNull}[r.IntN(2)]
		return stmt.Term{Expression: stmt.Expression{Kind: stmt.ExprIsNull, Operator: op, Operands: []stmt.Expression{q.listOperand(r, table, shape)}}}
	}
	return stmt.Term{Expression: stmt.Expression{Kind: stmt.ExprExists, Subquery: q.existsSelect(r, table)}}
}

// listArithmetic of the shape, or without a column for none: as [Sequence.listValue] says.
func (q *Sequence) listArithmetic(r Rand, shape []stmt.Column) stmt.Expression {
	numbers := append(q.columnsOf(shape, classInteger), q.columnsOf(shape, classReal)...)
	if len(numbers) == 0 || r.IntN(4) == 0 {
		class := []string{classInteger, classReal}[r.IntN(2)]
		if r.IntN(3) == 0 {
			return q.failingConstant(r, class)
		}
		return q.constantOf(r, q.small(r, class), class)
	}
	c := numbers[r.IntN(len(numbers))]
	if q.fault(r, areaSelectList, 8) {
		// A column of text or a blob in arithmetic, where the shape has one.
		if others := append(q.columnsOf(shape, classText), q.columnsOf(shape, classBlob)...); len(others) > 0 {
			c = others[r.IntN(len(others))]
		}
	}
	class := classOf(&c, nil)
	raw := q.spell(r, c.Name.Value)
	x := columnNode(raw)
	switch r.IntN(5) {
	case 0, 1:
		return q.failing(r, shape, class, raw)
	case 2:
		return q.nested(r, operatorNode(stmt.ExprAdd, x, valueNode(q.small(r, class))), class)
	case 3:
		return operatorNode(stmt.ExprMultiply, x, columnNode(q.otherColumn(r, shape, class)))
	}
	return operatorNode(stmt.ExprNegate, x)
}

// failingConstant of the class: an expression without a column that fails, of an integer overflow,
// a division by zero, or a real result that is not finite.
func (q *Sequence) failingConstant(r Rand, class string) stmt.Expression {
	if class == classReal {
		switch r.IntN(3) {
		case 0:
			return operatorNode(stmt.ExprMultiply, valueNode(stmt.Real(1e308)), valueNode(stmt.Real(10)))
		case 1:
			return operatorNode(stmt.ExprDivide, valueNode(stmt.Real(1)), valueNode(stmt.Real(0)))
		}
		return operatorNode(stmt.ExprDivide, valueNode(stmt.Real(2.5)), operatorNode(stmt.ExprSubtract, valueNode(stmt.Real(0.5)), valueNode(stmt.Real(0.5))))
	}
	switch r.IntN(3) {
	case 0:
		return operatorNode(stmt.ExprAdd, valueNode(stmt.Integer(math.MaxInt64)), valueNode(stmt.Integer(1)))
	case 1:
		return operatorNode(stmt.ExprNegate, valueNode(stmt.Integer(math.MinInt64)))
	}
	return operatorNode(stmt.ExprDivide, valueNode(stmt.Integer(7)), operatorNode(stmt.ExprSubtract, valueNode(stmt.Integer(2)), valueNode(stmt.Integer(2))))
}

// listText of a select of table of the shape, or without a column for none: as [Sequence.listValue]
// says.
func (q *Sequence) listText(r Rand, table stmt.Name, shape []stmt.Column) stmt.Expression {
	if r.IntN(6) == 0 {
		if texts := q.columnsOf(shape, classText); len(texts) > 0 && r.IntN(2) == 0 {
			c := texts[r.IntN(len(texts))]
			return q.textEdge(r, columnNode(q.spell(r, c.Name.Value)), q.textsOf(table.Fold(), c.Name.Value))
		}
		return q.textEdgeConstant(r)
	}
	piece := valueNode(stmt.Text(textPieces[r.IntN(len(textPieces))]))
	texts, blobs := q.columnsOf(shape, classText), q.columnsOf(shape, classBlob)
	if q.fault(r, areaSelectList, 8) {
		// A number in a concatenation or in lower.
		texts = append(q.columnsOf(shape, classInteger), q.columnsOf(shape, classReal)...)
	}
	switch {
	case len(blobs) > 0 && r.IntN(4) == 0:
		return hexNode(columnNode(q.spell(r, blobs[r.IntN(len(blobs))].Name.Value)))
	case len(texts) > 0 && r.IntN(4) != 0:
		x := columnNode(q.spell(r, texts[r.IntN(len(texts))].Name.Value))
		switch r.IntN(3) {
		case 0:
			return lowerNode(x)
		case 1:
			return concatNode(x, piece)
		}
		return concatNode(piece, lowerNode(x))
	}
	if r.IntN(2) == 0 {
		return lowerNode(piece)
	}
	return concatNode(piece, valueNode(stmt.Text(textPieces[r.IntN(len(textPieces))])))
}

// listOperand of a comparison or a test for NULL of a select of table of the shape, or without a
// column for none: a column of the shape, arithmetic, text, or a value of any type or NULL.
func (q *Sequence) listOperand(r Rand, table stmt.Name, shape []stmt.Column) stmt.Expression {
	switch n := r.IntN(6); {
	case n < 2 && len(shape) > 0:
		return columnNode(q.spell(r, shape[r.IntN(len(shape))].Name.Value))
	case n == 2:
		return q.listArithmetic(r, shape)
	case n == 3:
		return q.listText(r, table, shape)
	}
	return valueNode(q.anyOrNull(r))
}

// anyOrNull is a value of a type at random, or NULL one time in four.
func (q *Sequence) anyOrNull(r Rand) stmt.Value {
	if r.IntN(4) == 0 {
		return stmt.Null{}
	}
	return q.valueOf(r, Types[1+r.IntN(len(Types)-1)])
}

// listComparison of a select of table of the shape, or without a column for none: a column, or
// arithmetic or text, compared with a value of its type, as [Sequence.conditionValue] draws one for a
// column, or NULL, or with another column of its type; with an operand of another type as a fault.
func (q *Sequence) listComparison(r Rand, table stmt.Name, shape []stmt.Column) stmt.Expression {
	op := comparisons[r.IntN(len(comparisons))]
	compare := func(x, y stmt.Expression) stmt.Expression {
		if r.IntN(4) == 0 {
			x, y = y, x
		}
		return stmt.Expression{Kind: stmt.ExprCompare, Operator: op, Operands: []stmt.Expression{x, y}}
	}
	if len(shape) == 0 || r.IntN(4) == 0 {
		x := q.listOperand(r, table, shape)
		var y stmt.Expression
		switch {
		case x.Kind == stmt.ExprValue || q.fault(r, areaSelectList, 6):
			y = valueNode(q.anyOrNull(r))
		case isText(x):
			y = valueNode(stmt.Text(textPieces[r.IntN(len(textPieces))]))
		default:
			y = valueNode(q.small(r, []string{classInteger, classReal}[r.IntN(2)]))
		}
		return compare(x, y)
	}
	c := shape[r.IntN(len(shape))]
	x := columnNode(q.spell(r, c.Name.Value))
	class := classOf(&c, nil)
	switch n := r.IntN(6); {
	case n == 0:
		return compare(x, columnNode(q.otherColumn(r, shape, class)))
	case n == 1:
		return compare(x, valueNode(stmt.Null{}))
	case q.fault(r, areaSelectList, 6):
		return compare(x, valueNode(q.anyOrNull(r)))
	}
	return compare(x, valueNode(q.conditionValue(r, areaSelectList, table, c.Name.Value, c.Type)))
}

// existsSelect draws the select of an EXISTS of a statement of table, which it adds to the selects of
// the subqueries of the statement, and gives its number there: of table one time in two, and
// otherwise of any name of a table of the sequence, which may name no table or an empty one; with a
// select list of *, a column, or a value; one time in two a WHERE as [Sequence.conditions] draws it,
// one time in eight one that no row passes, and one time in six one that fails for some rows, as
// [Sequence.failing] draws it; and one time in eight an ORDER BY of the key and a LIMIT from 0 to 2,
// or one time in four of those, as a fault of the area, an ORDER BY that lacks the key.
func (q *Sequence) existsSelect(r Rand, table stmt.Name) int {
	name := table
	if table.Raw == "" || r.IntN(2) == 0 {
		name = stmt.Name{Raw: q.tables[r.IntN(len(q.tables))]}
	}
	shape := q.shapeOf(nameOf(name.Raw, 0))
	key := shape[slices.IndexFunc(shape, func(c stmt.Column) bool { return c.PrimaryKey })]
	sel := stmt.Select{Table: name}
	switch r.IntN(4) {
	case 0, 1:
		sel.Results = []stmt.ResultColumn{{Star: true}}
	case 2:
		sel.Results = []stmt.ResultColumn{{Column: stmt.Name{Raw: q.spell(r, shape[r.IntN(len(shape))].Name.Value)}}}
	default:
		var v stmt.Term
		for v.Expression.Kind == 0 || v.Expression.Kind == stmt.ExprExists {
			v = q.listValue(r, name, shape)
		}
		sel.Results = []stmt.ResultColumn{{Value: v}}
	}
	switch n := r.IntN(16); {
	case n < 6:
		sel.Where = q.conditions(r, areaSelectList, nameOf(name.Raw, 0))
	case n < 8:
		sel.Where = []stmt.Condition{{Column: stmt.Name{Raw: q.spell(r, key.Name.Value)}, Operator: stmt.OpIsNull}}
	case n < 10:
		c := shape[r.IntN(len(shape))]
		raw := q.spell(r, c.Name.Value)
		class := classOf(&c, nil)
		if class != classInteger && class != classReal {
			class, raw = classInteger, q.spell(r, key.Name.Value)
			if classOf(&key, nil) != classInteger {
				break
			}
		}
		// The statement pass refuses a value without a column compared with a value, so such a value is
		// compared with the column.
		f := q.failing(r, shape, class, raw)
		if f.HasColumn() {
			sel.Where = []stmt.Condition{{Expression: f, Operator: stmt.OpGreater, Value: stmt.Term{Value: q.small(r, class)}}}
		} else {
			sel.Where = []stmt.Condition{{Column: stmt.Name{Raw: raw}, Operator: stmt.OpLess, Value: stmt.Term{Expression: f}}}
		}
	}
	if r.IntN(8) == 0 {
		sel.Limit.Value = stmt.Integer(r.IntN(3))
		if !q.fault(r, areaSelectList, 4) {
			sel.OrderBy = []stmt.OrderColumn{{Name: stmt.Name{Raw: q.spell(r, key.Name.Value)}, Descending: r.IntN(2) == 0}}
		}
	}
	q.inner = append(q.inner, sel)
	return len(q.inner)
}

// existsWhere gives the conditions cs of a WHERE of a statement of table, with, for one statement in
// [Profile.SelectList], one or two conditions of EXISTS, as [Sequence.existsSelect] draws them, each
// at a place at random among cs; and, one time in twelve as a fault of the area, where the select
// list has an alias that is no name of a column of the shape, a comparison of that alias, which
// s4ql refuses.
func (q *Sequence) existsWhere(table stmt.Name, cs []stmt.Condition) []stmt.Condition {
	r, p := q.rSelectList, q.profile
	shape := q.shapeOf(table)
	for _, rc := range q.listed {
		if rc.Alias.Raw == "" || len(rc.Alias.Raw) > LengthLimit || columnOfShape(shape, nameOf(rc.Alias.Raw, 0).Fold()) != nil || !q.fault(r, areaSelectList, 12) {
			continue
		}
		cs = append(slices.Clone(cs), stmt.Condition{Column: stmt.Name{Raw: rc.Alias.Raw}, Operator: stmt.OpIsNotNull})
		break
	}
	if r.IntN(4) >= p.SelectList {
		return cs
	}
	for range 1 + r.IntN(2) {
		c := stmt.Condition{Operator: stmt.OpExists, Value: stmt.Term{Subquery: q.existsSelect(r, table)}}
		at := r.IntN(len(cs) + 1)
		cs = slices.Insert(slices.Clone(cs), at, c)
	}
	return cs
}

// existsHooks wraps the hooks of the WHERE of a select, an update, and a delete, so that they give
// the conditions of EXISTS that [Sequence.existsWhere] adds.
func (q *Sequence) existsHooks() {
	where, update, del := q.g.Where, q.g.Update, q.g.Delete
	q.g.Where = func(table stmt.Name) []stmt.Condition {
		return q.existsWhere(table, where(table))
	}
	q.g.Update = func(table stmt.Name) ([]stmt.Assignment, []stmt.Condition) {
		set, cs := update(table)
		q.listed = nil
		return set, q.existsWhere(table, cs)
	}
	q.g.Delete = func(table stmt.Name) []stmt.Condition {
		q.listed = nil
		return q.existsWhere(table, del(table))
	}
	order := q.g.Order
	q.g.Order = func(table stmt.Name) ([]stmt.OrderColumn, stmt.Term) {
		columns, limit := order(table)
		return q.aliasOrder(table, columns, limit), limit
	}
}

// aliasOrder gives the ORDER BY columns of a select of table with a LIMIT or none, whose select list
// is listed: one time in two, where an alias of a result column before any * is there, with one or
// two such aliases first, each ascending or descending, and then the columns, but those of a name of
// one of the aliases, and then, if it has a LIMIT and the key is not among them, the key, which
// [Sequence.keyed] gave too; an alias of a column of the key counts as the key.
func (q *Sequence) aliasOrder(table stmt.Name, columns []stmt.OrderColumn, limit stmt.Term) []stmt.OrderColumn {
	r := q.rSelectList
	var named []stmt.ResultColumn
	for _, rc := range q.listed {
		if rc.Star {
			break
		}
		if rc.Alias.Raw != "" && len(rc.Alias.Raw) <= LengthLimit {
			named = append(named, rc)
		}
	}
	var by []stmt.OrderColumn
	if len(named) > 0 && r.IntN(2) == 0 {
		for range 1 + r.IntN(2) {
			rc := named[r.IntN(len(named))]
			by = append(by, stmt.OrderColumn{Name: stmt.Name{Raw: rc.Alias.Raw}, Descending: r.IntN(2) == 0})
		}
	}
	by = append(by, columns...)
	shape := q.shapeOf(table)
	key := shape[slices.IndexFunc(shape, func(c stmt.Column) bool { return c.PrimaryKey })].Name.Value
	if len(by) > len(columns) && limit.Value != nil && !q.fault(r, areaSelectList, 8) {
		// The key at the end, which an alias of an expression with the name of the key does not make.
		by = append(by, stmt.OrderColumn{Name: stmt.Name{Raw: q.spell(r, key)}, Descending: r.IntN(2) == 0})
	}
	// The statement pass refuses a term of ORDER BY that orders by what an earlier one orders by, and
	// one of the name of an alias after *; but for faults of the area, those are left out, and so is
	// the key, at the end, of the name of an alias of an expression.
	var kept []stmt.OrderColumn
	seen := map[string]bool{}
	for i, c := range by {
		id, afterStar := orderIdentity(q.listed, c.Name.Raw)
		switch {
		case (seen[id] || afterStar) && !q.fault(r, areaSelectList, 8):
			continue
		case i == len(by)-1 && len(by) > len(columns) && strings.HasPrefix(id, "alias ") && nameOf(c.Name.Raw, 0).Fold() == key && !q.fault(r, areaSelectList, 4):
			continue
		}
		seen[id] = true
		kept = append(kept, c)
	}
	return kept
}

// orderIdentity of a term of ORDER BY of the name raw of a select whose select list is listed: what it
// orders by, a column by its fold where it is the name of no alias or of an alias of a plain column,
// and otherwise "alias" and the number of the first result column whose alias it is; and whether that
// alias is after a *.
func orderIdentity(listed []stmt.ResultColumn, raw string) (string, bool) {
	fold := nameOf(raw, 0).Fold()
	star := false
	for i, rc := range listed {
		if rc.Star {
			star = true
		}
		if rc.Alias.Raw == "" || len(rc.Alias.Raw) > LengthLimit || nameOf(rc.Alias.Raw, 0).Fold() != fold {
			continue
		}
		if rc.Column.Raw != "" {
			return nameOf(rc.Column.Raw, 0).Fold(), star
		}
		return fmt.Sprint("alias ", i), star
	}
	return fold, false
}
