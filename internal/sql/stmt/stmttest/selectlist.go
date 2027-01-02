package stmttest

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// The select list of the piece of work the select list: expressions, comparisons, tests for NULL,
// and EXISTS as result columns, aliases, an ORDER BY of an alias, a select without FROM, and EXISTS
// in the WHERE of a select, an update, and a delete. Every draw of the generator is from
// [Sequence.rSelectList]. The rules of its refusals are [SelectListRefusals].

// SelectListRefusals of the select, the update, or the delete s, of the table of the name and of the
// columns, which SQLite prepares, with the arguments args as SQLite binds them, one for each
// parameter: the "not supported" that s4ql's rules give for its select list and its EXISTS, besides
// those of [ArithmeticRefusals], whatever their order. They are, for each value of the select list of
// s and of the select of each EXISTS, the refusals of its operands, as [expressionClass] gives them,
// and of a comparison whose operands are of sorts that do not meet, as [compareRefusals] says, and the
// same of the other clauses that hold expressions, as [clauseRefusals] says; the
// refusals of the WHERE of the select of each EXISTS are among [ArithmeticRefusals]; and a name of the WHERE of s that is no column of its table and so an alias of its
// select list, which SQLite takes and s4ql refuses. columnsOf is as for [ArithmeticRefusals]. With
// another number of arguments than parameters, which SQLite refuses first, there are none.
func SelectListRefusals(table string, columns []TableColumn, s stmt.Statement, args []any, columnsOf func(name string) (string, []TableColumn)) []string {
	if len(args) != s.Parameters() {
		return nil
	}
	return selectListRefusals(table, columns, s, args, columnsOf)
}

// selectListRefusals is [SelectListRefusals] of a statement that can be a part of one with the arguments args.
func selectListRefusals(table string, columns []TableColumn, s stmt.Statement, args []any, columnsOf func(name string) (string, []TableColumn)) []string {
	where, subs := whereOf(s)
	var refusals []string
	var outerAliases map[string]bool
	if sel, ok := s.(*stmt.Select); ok {
		for _, r := range sel.Results {
			if r.Alias != (stmt.Name{}) {
				if outerAliases == nil {
					outerAliases = map[string]bool{}
				}
				outerAliases[r.Alias.Fold()] = true
			}
		}
		refusals = append(refusals, listRefusals(sel.Results, columns, args)...)
		for _, key := range sel.GroupBy {
			if key.Kind == stmt.ExprColumn && ColumnOf(columns, key.Column) < 0 {
				refusals = append(refusals, aliasedGroupRefusal(sel, key.Column)...)
				continue
			}
			for _, n := range expressionNames(key) {
				if ColumnOf(columns, n) < 0 && outerAliases[n.Fold()] {
					refusals = append(refusals, fmt.Sprintf("s4ql: not supported: alias in an expression of GROUP BY (at offset %v)", n.Offset))
				}
			}
			refusals = append(refusals, severalIn("GROUP BY", key, columns, args)...)
		}
		for _, o := range sel.OrderBy {
			e := o.Expression
			if o.Result > 0 {
				e = sel.Results[o.Result-1].Value.Expression
			}
			if !readsJoined(sel, e) {
				refusals = append(refusals, severalIn("ORDER BY", e, columns, args)...)
			}
			if e.Kind == stmt.ExprSubquery && several(termSide(stmt.Term{Subquery: e.Subquery}, columns, subs, args, columnsOf).class) {
				refusals = append(refusals, fmt.Sprintf("s4ql: not supported: values of several types in ORDER BY (at offset %v)", e.Span.Start))
			}
		}
		refusals = append(refusals, clauseRefusals(sel, columns, args)...)
		for _, c := range where {
			if c.Operator == stmt.OpExists {
				continue
			}
			for _, n := range conditionNames(c) {
				if ColumnOf(columns, n) < 0 && outerAliases[n.Fold()] {
					refusals = append(refusals, fmt.Sprintf("s4ql: not supported: alias in WHERE (at offset %v)", n.Offset))
				}
			}
		}
	}
	for _, q := range existsOf(s) {
		_, inner := columnsOf(subs[q-1].Table.Value)
		if inner == nil {
			continue
		}
		sub := subs[q-1]
		refusals = append(refusals, listRefusals(sub.Results, inner, args)...)
	}
	// Aggregate scalar subqueries: check inner result refusals and inner aliases in WHERE.
	for _, q := range subs {
		if !q.HasAggregate() && len(q.GroupBy) == 0 {
			continue
		}
		_, inner := columnsOf(q.Table.Value)
		if inner == nil {
			continue
		}
		refusals = append(refusals, listRefusals(q.Results, inner, args)...)
		refusals = append(refusals, clauseRefusals(&q, inner, args)...)
		var innerAliases map[string]bool
		for _, r := range q.Results {
			if r.Alias != (stmt.Name{}) {
				if innerAliases == nil {
					innerAliases = map[string]bool{}
				}
				innerAliases[r.Alias.Fold()] = true
			}
		}
		for _, c := range q.Where {
			if c.Operator == stmt.OpExists {
				continue
			}
			for _, n := range conditionNames(c) {
				if ColumnOf(inner, n) < 0 && innerAliases[n.Fold()] {
					refusals = append(refusals, fmt.Sprintf("s4ql: not supported: alias in WHERE (at offset %v)", n.Offset))
				}
			}
		}
	}
	return refusals
}

// existsOf the select, the update, or the delete s: the numbers of its subqueries that are of EXISTS,
// in the select list, in the ON of a join, or in the WHERE, also on a side of an OR, in the order of the text.
func existsOf(s stmt.Statement) []int {
	var numbers []int
	if sel, ok := s.(*stmt.Select); ok {
		for _, r := range sel.Results {
			if r.Value.Expression.Kind == stmt.ExprExists {
				numbers = append(numbers, r.Value.Expression.Subquery)
			}
		}
	}
	where, _ := whereOf(s)
	if sel, ok := s.(*stmt.Select); ok {
		where = slices.Concat(sel.On(), where)
	}
	for _, c := range Leaves(where) {
		if c.Operator == stmt.OpExists {
			numbers = append(numbers, c.Value.Subquery)
		}
	}
	return numbers
}

// readsJoined reports whether the expression e of the select s names a column of another item of its FROM than the first, whose columns
// alone the rules of one table know.
func readsJoined(s *stmt.Select, e stmt.Expression) bool {
	first := s.Table
	if s.Alias.Raw != "" {
		first = s.Alias
	}
	return len(s.Joins) > 0 && slices.ContainsFunc(expressionNames(e), func(n stmt.Name) bool {
		return n.Qualifier != "" && (stmt.Name{Value: n.Qualifier}).Fold() != first.Fold()
	})
}

// setsOf gives the numbers of the subqueries of IN of the statement s.
func setsOf(s stmt.Statement) []int {
	var numbers []int
	var walk func(e stmt.Expression)
	walk = func(e stmt.Expression) {
		if e.Kind == stmt.ExprIn && e.Subquery > 0 {
			numbers = append(numbers, e.Subquery)
		}
		for _, o := range e.Operands {
			walk(o)
		}
	}
	where, _ := whereOf(s)
	if sel, ok := s.(*stmt.Select); ok {
		where = slices.Concat(sel.On(), where)
		for _, r := range sel.Results {
			walk(r.Value.Expression)
		}
		for _, e := range slices.Concat(sel.Having, sel.GroupBy) {
			walk(e)
		}
		for _, o := range sel.OrderBy {
			walk(o.Expression)
		}
	}
	for _, c := range Leaves(where) {
		walk(c.Expression)
		walk(c.Value.Expression)
		if c.Operator == stmt.OpIn || c.Operator == stmt.OpNotIn {
			numbers = append(numbers, c.Value.Subquery)
		}
	}
	return numbers
}

// listRefusals of the values of the select list results over the columns, with the arguments args,
// as [SelectListRefusals] gives them.
func listRefusals(results []stmt.ResultColumn, columns []TableColumn, args []any) []string {
	var refusals []string
	for _, r := range results {
		e := r.Value.Expression
		if slices.ContainsFunc(expressionNames(e), func(n stmt.Name) bool { return ColumnOf(columns, n) < 0 }) {
			// A name that SQLite reads as one of another table, which is refused as correlated.
			continue
		}
		switch e.Kind {
		case 0, stmt.ExprExists, stmt.ExprSubquery:
		case stmt.ExprWindow:
			for _, o := range e.Operands {
				if o.Kind != stmt.ExprColumn {
					refusals = append(refusals, listRefusals([]stmt.ResultColumn{{Value: stmt.Term{Expression: o}}}, columns, args)...)
				}
			}
		case stmt.ExprAggregate:
			_, _, refused := aggregateClass(e, columns, args)
			refusals = append(refusals, refused...)
		case stmt.ExprCompare:
			refusals = append(refusals, compareRefusals(e, columns, args)...)
		case stmt.ExprIn:
			refusals = append(refusals, inRefusals(e, columns, args)...)
		case stmt.ExprIsNull, stmt.ExprLike:
			for _, o := range e.Operands {
				_, refused := operandSort(o, columns, args)
				refusals = append(refusals, refused...)
			}
		default:
			_, refused := expressionClass(e, columns, args)
			refusals = append(refusals, refused...)
		}
	}
	return refusals
}

// clauseRefusals of the expressions of the GROUP BY, the HAVING, and the ORDER BY of the select q over the
// columns, with the arguments args, as [listRefusals] gives those of its select list.
func clauseRefusals(q *stmt.Select, columns []TableColumn, args []any) []string {
	var values []stmt.ResultColumn
	var add func(e stmt.Expression)
	add = func(e stmt.Expression) {
		if e.Kind == stmt.ExprAnd || e.Kind == stmt.ExprOr {
			for _, side := range e.Operands {
				add(side)
			}
			return
		}
		if e.Kind != stmt.ExprColumn {
			values = append(values, stmt.ResultColumn{Value: stmt.Term{Expression: e}})
		}
	}
	for _, e := range slices.Concat(q.GroupBy, q.Having) {
		add(e)
	}
	for _, o := range q.OrderBy {
		add(o.Expression)
	}
	return listRefusals(values, columns, args)
}

// compareRefusals of the comparison e over the columns, with the arguments args: the refusals of the
// operands of its operands, and where there are none, s4ql's refusal of operands whose sorts do not
// meet, at the offset of e. The sort of an operand is the class of its values, as
// [operandSort] gives it. A literal NULL and an argument that is NULL meet every sort, arithmetic
// whose every value is NULL every number, and the other sorts only themselves: so an integer never
// meets a real.
func compareRefusals(e stmt.Expression, columns []TableColumn, args []any) []string {
	left, refusals := operandSort(e.Operands[0], columns, args)
	right, more := operandSort(e.Operands[1], columns, args)
	if refusals = append(refusals, more...); len(refusals) > 0 {
		return refusals
	}
	mixed := left == "integers and reals" || left == "values of several types" || right == "integers and reals" || right == "values of several types"
	if mixed {
		return []string{fmt.Sprintf("s4ql: not supported: %v compared with %v (at offset %v)", left, right, e.Span.Start)}
	}
	number := func(s string) bool { return s == "an integer" || s == "a real" || s == "arithmetic of NULL" }
	if left == right || left == "NULL" || right == "NULL" || left == "arithmetic of NULL" && number(right) || right == "arithmetic of NULL" && number(left) {
		return nil
	}
	return []string{fmt.Sprintf("s4ql: not supported: %v compared with %v (at offset %v)", left, right, e.Span.Start)}
}

// inRefusals of IN or NOT IN of a list e over the columns, with the arguments args: the refusals of
// the operands of its operands, the side that it tests and each element, and where there are none,
// s4ql's refusal of the first element, in the order of the text, whose sort does not meet the sort of
// the side, as [compareRefusals] says of the two operands of a comparison, at the offset of e.
func inRefusals(e stmt.Expression, columns []TableColumn, args []any) []string {
	sorts := make([]string, len(e.Operands))
	var refusals []string
	for i, o := range e.Operands {
		var more []string
		sorts[i], more = operandSort(o, columns, args)
		refusals = append(refusals, more...)
	}
	if len(refusals) > 0 {
		return refusals
	}
	for i := range e.Operands[1:] {
		pair := stmt.Expression{Kind: stmt.ExprCompare, Operator: stmt.OpEqual, Operands: []stmt.Expression{e.Operands[0], e.Operands[i+1]}, Span: e.Span}
		if refused := compareRefusals(pair, columns, args); refused != nil {
			return refused
		}
	}
	return nil
}

// operandSort of the operand e of a comparison or of a test for NULL over the columns, with the
// arguments args, as a refusal of a comparison names it: "an integer", "a real", "text", "a blob",
// "arithmetic of NULL" for arithmetic whose every value is NULL, or "NULL" for a literal NULL and an
// argument that is NULL; text, a concatenation or a call, is "text" also where it is NULL. It also
// gives the refusals of the operands of e, as [expressionClass] gives them.
func operandSort(e stmt.Expression, columns []TableColumn, args []any) (string, []string) {
	names := map[string]string{"integer": "an integer", "real": "a real", "text": "text", "blob": "a blob", "null": "arithmetic of NULL",
		"integer or real": "integers and reals", severalKinds: "values of several types"}
	if typedBySets(e) {
		class, refusals := choiceClass(e, "", columns, args)
		if class == "null" && !arithmeticOf(e, class) {
			return "NULL", refusals
		}
		return names[class], refusals
	}
	switch e.Kind {
	case stmt.ExprValue:
		if _, ok := e.Value.(stmt.Null); ok {
			return "NULL", nil
		}
		return names[ArgumentClass(BoundValue(stmt.Term{Value: e.Value}, args))], nil
	case stmt.ExprParameter:
		if args[e.Parameter-1] == nil {
			return "NULL", nil
		}
		return names[ArgumentClass(args[e.Parameter-1])], nil
	case stmt.ExprColumn:
		i := ColumnOf(columns, e.Column)
		if i < 0 {
			return "", nil
		}
		return names[ColumnClass(columns[i].Type)], nil
	case stmt.ExprAggregate:
		_, sort, refusals := aggregateClass(e, columns, args)
		return sort, refusals
	}
	class, refusals := expressionClass(e, columns, args)
	return names[class], refusals
}

// aggregateSubqueryClass gives the class of the result of a grouped or
// aggregate scalar subquery. A plain NULL meets every class, including
// when returned by min or max. Arithmetic of NULL meets numbers only.
func aggregateSubqueryClass(r stmt.ResultColumn, columns []TableColumn, args []any) (class string, anyNull, numNull bool) {
	if r.Column.Raw != "" {
		return ColumnClass(columns[ColumnOf(columns, r.Column)].Type), false, false
	}
	e := r.Value.Expression
	if !e.Present() {
		v := BoundValue(r.Value, args)
		return ArgumentClass(v), v == nil, false
	}
	switch e.Kind {
	case stmt.ExprCompare, stmt.ExprIsNull, stmt.ExprIn:
		return "integer", false, false
	case stmt.ExprAggregate:
		c, sort, _ := aggregateClass(e, columns, args)
		switch sort {
		case "NULL":
			return "null", true, false
		case "arithmetic of NULL":
			return "null", false, true
		}
		return c, false, false
	}
	c, _ := expressionClass(e, columns, args)
	if c == "null" {
		return "null", false, true
	}
	return c, false, false
}

// aggregateClass of the aggregate expression e over columns with args: its class ("integer",
// "real", "text", "blob", "null", or ""), its comparison sort (preserving "NULL" vs "arithmetic
// of NULL"), and any refusals of its argument.
func aggregateClass(e stmt.Expression, columns []TableColumn, args []any) (class, sort string, refusals []string) {
	if e.Aggregate == stmt.AggCountStar {
		return "integer", "an integer", nil
	}
	arg := e.Operands[0]
	argSort, argRefusals := operandSort(arg, columns, args)
	if len(argRefusals) > 0 {
		return "", "", argRefusals
	}
	if e.Aggregate == stmt.AggCount || e.Aggregate == stmt.AggCountDistinct {
		return "integer", "an integer", nil
	}
	classes := map[string]string{
		"an integer":         "integer",
		"a real":             "real",
		"text":               "text",
		"a blob":             "blob",
		"arithmetic of NULL": "null",
		"NULL":               "null",

		"integers and reals":      "integer or real",
		"values of several types": severalKinds,
	}
	argClass := classes[argSort]
	if argClass == severalKinds || argClass == "integer or real" && !e.Aggregate.Adds() {
		return "", "", []string{fmt.Sprintf("s4ql: not supported: values of several types in %v (at offset %v)", e.Aggregate, e.Span.Start)}
	}
	if e.Aggregate.Adds() {
		if argClass == "text" || argClass == "blob" {
			return "", "", []string{fmt.Sprintf("s4ql: not supported: %s in %s (at offset %d)", argClass, e.Aggregate, e.Span.Start)}
		}
		for _, o := range e.CallOrder() {
			sort, refused := operandSort(o, columns, args)
			if refusals = append(refusals, refused...); classes[sort] == severalKinds || classes[sort] == "integer or real" {
				refusals = append(refusals, fmt.Sprintf("s4ql: not supported: values of several types in ORDER BY (at offset %v)", o.Span.Start))
			}
		}
		if refusals != nil {
			return "", "", refusals
		}
		if e.Aggregate != stmt.AggSum {
			return "real", "a real", nil
		}
	}
	return argClass, argSort, nil
}

// SelectListRefused are texts that the statement pass refuses in the select list, or around it, each
// with the name of a table for %[1]v and of a column for %[2]v. Those that say so run.
var SelectListRefused = []string{
	"select %[2]v + 1 n from %[1]v",                                  // alias without AS
	"select %[2]v as 'n' from %[1]v",                                 // single-quoted name
	"select *, %[2]v as n from %[1]v order by n",                     // runs
	"select 1 where 1",                                               // WHERE without FROM
	"select 1 as n order by n",                                       // ORDER BY without FROM
	"select 1 limit 1",                                               // LIMIT without FROM
	"select (%[2]v) from %[1]v",                                      // parentheses
	"select (%[2]v = 1) from %[1]v",                                  // parentheses
	"select quote(%[2]v) from %[1]v",                                 // function that s4ql does not have
	"select distinct %[2]v from %[1]v",                               // runs
	"select not exists (select * from %[1]v)",                        // NOT operator
	"select %[2]v = 1 and %[2]v = 2 from %[1]v",                      // AND as a value
	"select %[2]v = 1 or %[2]v = 2 from %[1]v",                       // OR as a value
	"select 1 = 1 = 1",                                               // comparison as an operand
	"select exists (select * from %[1]v) + 1",                        // EXISTS as an operand
	"select %[2]v is 1 from %[1]v",                                   // IS with a value other than NULL
	"select %[2]v in (select %[2]v from %[1]v) from %[1]v",           // IN
	"select (select %[2]v from %[1]v) from %[1]v",                    // runs
	"select exists (select %[2]v as x from %[1]v)",                   // alias in a subquery
	"select exists (select 1)",                                       // SELECT without FROM
	"select exists (select * from %[1]v where exists (select 1))",    // subquery in a subquery
	"delete from %[1]v returning exists (select * from %[1]v)",       // subquery in RETURNING
	"update %[1]v set %[2]v = exists (select * from %[1]v)",          // EXISTS
	"select * from %[1]v order by exists (select * from %[1]v)",      // subquery in ORDER BY
	"select %[2]v from %[1]v where not exists (select * from %[1]v)", // runs
}

// aliases are the names of the aliases of a select list, besides the names of its columns.
var aliases = []string{"n", "e", "x1", `"n"`, "N", `"two words"`}

// results gives the select list of a select of table, as [Generator.Results] gives it: one for
// [Profile.SelectList] selects in four, and nil for the others, which [Sequence.selectList] gives
// then. One select in eight of those has no FROM, and its values have no column. Otherwise a select
// list has from one to four result columns: * one time in sixteen, a column of the shape three times
// in sixteen, an earlier result column again one time in sixteen, and otherwise a value, as
// [Sequence.listValue] draws it. One result column in two that is not * has an alias, as
// [Sequence.alias] draws it. Two selects in three of a table with a column of a number get, at the
// end, a division that fails at the row of a value that an insert gave the column, as
// [Sequence.divisionAtRow] draws it, with an alias one time in two, kept in atRow, and then one time
// in two no WHERE but its EXISTS, as [Sequence.existsHooks] says. The select list is
// kept in listed, for the ORDER BY and the WHERE.
func (q *Sequence) results(table stmt.Name) ([]stmt.ResultColumn, bool) {
	r, p := q.rSelectList, q.profile
	q.listed, q.divided, q.atRow = nil, false, ""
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
			rc.Value = q.listValue(r, table, nil, false)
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
			rc.Value = q.listValue(r, table, shape, false)
		}
		if !rc.Star && r.IntN(2) == 0 {
			rc.Alias.Raw = q.alias(r, shape, list)
		}
		list = append(list, rc)
	}
	if numbers := append(q.columnsOf(shape, classInteger), q.columnsOf(shape, classReal)...); !without && len(numbers) > 0 && r.IntN(3) != 0 {
		// A value that fails at a row that may come after others, more often than arithmetic draws
		// one.
		if e, ok := q.divisionAtRow(r, table, numbers[r.IntN(len(numbers))]); ok {
			rc := stmt.ResultColumn{Value: stmt.Term{Expression: e}}
			q.divided = true
			if r.IntN(2) == 0 {
				// An alias, which the ORDER BY may sort by, so that the key fails before any row.
				rc.Alias.Raw = q.alias(r, shape, list)
				q.atRow = rc.Alias.Raw
			}
			list = append(list, rc)
		}
	}
	if without {
		q.divided, q.atRow = false, ""
	} else {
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
// for a select without FROM: a literal or a ?, arithmetic, text, a comparison, a test for NULL, or,
// when nested is false, EXISTS, each about as often but arithmetic, twice as often. Arithmetic is of
// a column of a number, or without a column, and about one time in two it fails for some rows or for
// all, of an integer overflow, a division by zero, or a real result that is not finite: also at the
// row of a value that an insert gave the column, which may come after other rows. Text is of a
// column of text or of a blob, or without a column, and one time in six at the edge of the length
// limit. A comparison compares a column or an expression with a value of its type or NULL, or with
// another column. As faults of the area, an operand is of another type than its place takes, which
// s4ql refuses.
func (q *Sequence) listValue(r Rand, table stmt.Name, shape []stmt.Column, nested bool) stmt.Term {
	n := 7
	if nested {
		n = 6
	}
	switch r.IntN(n) {
	case 0:
		if r.IntN(4) == 0 {
			return stmt.Term{Value: stmt.Null{}}
		}
		return stmt.Term{Value: q.valueOf(r, Types[1+r.IntN(len(Types)-1)])}
	case 1, 5:
		return stmt.Term{Expression: q.listArithmetic(r, table, shape)}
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

// listArithmetic of a select of table of the shape, or without a column for none: as
// [Sequence.listValue] says.
func (q *Sequence) listArithmetic(r Rand, table stmt.Name, shape []stmt.Column) stmt.Expression {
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
	switch r.IntN(7) {
	case 0, 1:
		return q.failing(r, shape, class, raw)
	case 5, 6:
		if e, ok := q.divisionAtRow(r, table, c); ok {
			return e
		}
	case 2:
		return q.nested(r, operatorNode(stmt.ExprAdd, x, valueNode(q.small(r, class))), class)
	case 3:
		return operatorNode(stmt.ExprMultiply, x, columnNode(q.otherColumn(r, shape, class)))
	}
	return operatorNode(stmt.ExprNegate, x)
}

// divisionAtRow of the column c, of a number, of table: a division by zero at the row of a value that
// an insert gave the column of table, which may come after other rows, and false where no insert gave
// it one.
func (q *Sequence) divisionAtRow(r Rand, table stmt.Name, c stmt.Column) (stmt.Expression, bool) {
	class := classOf(&c, nil)
	names := []string{c.Name.Value}
	if fold := c.Name.Fold(); fold != c.Name.Value {
		names = append(names, fold)
	}
	// An insert of a list of columns keeps the values of each by its fold, and one without a list by
	// its name.
	var stored []stmt.Value
	for _, name := range names {
		for _, v := range q.stored[[2]string{table.Fold(), name}] {
			// A value far from 0 would overflow the subtraction at other rows than its own.
			switch v := v.(type) {
			case stmt.Integer:
				if class == classInteger && v > -1<<40 && v < 1<<40 {
					stored = append(stored, v)
				}
			case stmt.Real:
				if class == classReal && math.Abs(float64(v)) < 1e300 {
					stored = append(stored, v)
				}
			}
		}
	}
	if len(stored) == 0 {
		return stmt.Expression{}, false
	}
	x := columnNode(q.spell(r, c.Name.Value))
	return operatorNode(stmt.ExprDivide, valueNode(q.small(r, class)), operatorNode(stmt.ExprSubtract, x, valueNode(stored[r.IntN(len(stored))]))), true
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
		return q.listArithmetic(r, table, shape)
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
// select list of *, a column, or a value; three times in eight a WHERE as [Sequence.conditions] draws
// it, one time in eight one that no row passes, and one time in eight one that fails for some rows,
// as [Sequence.failing] draws it; and one time in eight an ORDER BY of the key and a LIMIT from 0 to 2,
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
		sel.Results = []stmt.ResultColumn{{Value: q.listValue(r, name, shape, true)}}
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
// the conditions of EXISTS that [Sequence.existsWhere] adds, and for a select with a division of
// [Sequence.divisionAtRow] one time in two those alone.
func (q *Sequence) existsHooks() {
	where, update, del := q.g.Where, q.g.Update, q.g.Delete
	q.g.Where = func(table stmt.Name) []stmt.Condition {
		cs := where(table)
		if q.divided && q.rSelectList.IntN(2) == 0 {
			// A select with a division that fails at a row reads every row one time in two, so that the
			// row may come after others.
			cs = nil
		}
		return q.existsWhere(table, cs)
	}
	q.g.Update = func(table stmt.Name) ([]stmt.Assignment, []stmt.Condition) {
		set, cs := update(table)
		q.listed, q.divided, q.atRow = nil, false, ""
		return set, q.existsWhere(table, cs)
	}
	q.g.Delete = func(table stmt.Name) []stmt.Condition {
		q.listed, q.divided, q.atRow = nil, false, ""
		return q.existsWhere(table, del(table))
	}
	// Without a hook of the ORDER BY, the generator draws it, and no alias is put in it.
	if order := q.g.Order; order != nil {
		q.g.Order = func(table stmt.Name) ([]stmt.OrderColumn, stmt.Term) {
			columns, limit := order(table)
			return q.aliasOrder(table, columns, limit), limit
		}
	}
}

// aliasOrder gives the ORDER BY columns of a select of table with a LIMIT or none, whose select list
// is listed: one time in two, where there is atRow, that alias first; one time in two, where an alias
// of a result column before any * is there, one or two such aliases next, each ascending or
// descending; and then the columns, but those of a name of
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
	if q.atRow != "" && len(q.atRow) <= LengthLimit && r.IntN(2) == 0 {
		// The alias of a division that fails at a row, so that a key of the sort fails.
		by = append(by, stmt.OrderColumn{Name: stmt.Name{Raw: q.atRow}, Descending: r.IntN(2) == 0})
	}
	if len(named) > 0 && r.IntN(2) == 0 {
		for range 1 + r.IntN(2) {
			rc := named[r.IntN(len(named))]
			by = append(by, stmt.OrderColumn{Name: stmt.Name{Raw: rc.Alias.Raw}, Descending: r.IntN(2) == 0})
		}
	}
	by = append(by, columns...)
	shape := q.shapeOf(table)
	key := shape[slices.IndexFunc(shape, func(c stmt.Column) bool { return c.PrimaryKey })].Name.Fold()
	if len(by) > len(columns) && limit.Value != nil && !q.fault(r, areaSelectList, 8) {
		// The key at the end, which an alias of an expression with the name of the key does not make.
		by = append(by, stmt.OrderColumn{Name: stmt.Name{Raw: q.spell(r, key)}, Descending: r.IntN(2) == 0})
	}
	// The statement pass refuses a term of ORDER BY that orders by what an earlier one orders by, and
	// only the table tells what the name of an alias after * orders by; but for faults of the area,
	// those are left out, and so is the key, at the end, of the name of an alias of an expression.
	var kept []stmt.OrderColumn
	seen := map[string]bool{}
	for i, c := range by {
		id, afterStar := orderIdentity(q.listed, c.Name.Raw)
		switch {
		case (seen[id] || afterStar) && !q.fault(r, areaSelectList, 8):
			continue
		case seen[id] || afterStar:
			// Call.Supported counts an alias after * among the faults, whatever the table says.
			q.refused = true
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

// RowWalk computes, by s4ql's rules of order, where the rows of a select fail, as [FirstFailure]
// does for those of a write: as CASE expressions that a query of SQLite computes for each row, each
// giving the code of the step of the first operator that fails, which [RowWalk.Failure] reads, under
// the length limit of the walk.
type RowWalk struct {
	w walk
}

// NewRowWalk under the length limit of limit bytes, or none where it is 0.
func NewRowWalk(limit int) *RowWalk {
	return &RowWalk{w: walk{limit: limit}}
}

// Where gives a CASE of the conditions where, without subqueries, with the arguments args, for a row:
// the code of the first operator with a column that fails, in the order of [FirstFailure], NULL
// where a condition is not true before any fails, and 0 where every condition holds; and the
// arguments of its parameters.
func (r *RowWalk) Where(where []stmt.Condition, args []any) (string, []any) {
	return r.w.where(where, args)
}

// Values gives a CASE of the expressions es, with the arguments args, for a row: the code of the
// first operator that fails, each expression in turn, and within one its operands before each
// operator, the left before the right, also of an expression without a column, which a result column
// computes for each row; or NULL where none fails. It gives "null" for expressions without operators,
// and the arguments of its parameters.
func (r *RowWalk) Values(es []stmt.Expression, args []any) (string, []any) {
	var text strings.Builder
	var bound []any
	for _, e := range es {
		r.w.operators(e, args, &text, &bound, true)
	}
	if text.Len() == 0 {
		return "null", nil
	}
	return "case" + text.String() + " end", bound
}

// AggregateValues gives a CASE of the outer result expressions es of an aggregate query, with the
// arguments args, evaluated once after all passing rows have been aggregated: like [RowWalk.Values]
// but treating each [stmt.ExprAggregate] as a finalized aggregate value rather than walking its
// arguments (which are evaluated per passing row through [AggregateTerms] and [RowWalk.Values]).
func (r *RowWalk) AggregateValues(es []stmt.Expression, args []any) (string, []any) {
	var text strings.Builder
	var bound []any
	for _, e := range es {
		r.w.operators(e, args, &text, &bound, false)
	}
	if text.Len() == 0 {
		return "null", nil
	}
	return "case" + text.String() + " end", bound
}

// Failure of the code that a CASE of the walk gave.
func (r *RowWalk) Failure(code int) Failure {
	return r.w.failure(code)
}

// ExistsWalk of the select q of an EXISTS, without subqueries of its own, with the arguments args of
// its statement, by s4ql's rules of order, under the length limit of limit bytes, or none where it is
// 0, on the database that query reads, as [FirstFailure] says: whether it finds a row, or the first
// failure. Its expressions without a column come first, once, as [ConstantFailure] computes them.
// Then the rows that the access a reads, forward, in the order of its key, up to the first that its
// WHERE holds for, which ends the walk: on each, its conditions in the order of [FirstFailure]. Its
// select list is never computed, and its ORDER BY changes nothing of what it finds, nor does a LIMIT
// but one of 0, which computes and reads nothing and finds no row.
func ExistsWalk(a *WriteAccess, q *stmt.Select, args []any, limit int, query func(src string, args []any) ([]string, error)) (bool, *Failure, error) {
	if q.Limited() && BoundValue(q.Limit, args) == int64(0) {
		return false, nil, nil
	}
	w := walk{limit: limit}
	if f, err := w.constants(nil, q.Where, args, query); f != nil || err != nil {
		return false, f, err
	}
	if a.Access.None {
		return false, nil, nil
	}
	if KeyOf(a.Columns) == nil {
		return false, nil, errors.New("a table without a primary key")
	}
	read, ok := AccessKey(a.Columns, a.Indexes, a.Access)
	if !ok {
		return false, nil, fmt.Errorf("an access by the index %v, which the table does not have", a.Access.Index)
	}
	var by []string
	for _, c := range read {
		term := Quote(a.Columns[c.Position].Name)
		if c.Descending {
			term += " desc"
		}
		by = append(by, term)
	}
	conditions, conditionArgs := w.where(q.Where, args)
	rangeText, rangeArgs := whereText(a.Range, nil, args)
	rows, err := query("select "+conditions+" from "+Quote(q.Table.Value)+rangeText+" order by "+strings.Join(by, ", "), slices.Concat(conditionArgs, rangeArgs))
	if err != nil {
		return false, nil, err
	}
	for _, row := range rows {
		switch row {
		case "null":
			continue
		case "0":
			return true, nil, nil
		}
		code, err := strconv.Atoi(row)
		if err != nil {
			return false, nil, fmt.Errorf("a row %q of the walk: %w", row, err)
		}
		f := w.failure(code)
		return false, &f, nil
	}
	return false, nil, nil
}

// tieSequence opens every other sequence that has a select list and no aggregates with the table ties, on which two
// rows tie in each sort by an alias, two subqueries of one statement fail in different ways, a value fails at a row after
// the first, and an update or a delete changes what its own EXISTS finds. A random table rarely holds any of them.
func tieSequence(r Rand) []Call {
	if r.IntN(2) != 0 {
		return nil
	}
	pick := func(options ...string) string { return options[r.IntN(len(options))] }
	setup := []string{"create table if not exists ties (k int primary key, a int, b int, s text) strict, without rowid"}
	keys := []int{0, 1, 2, 3, 4, 5}
	shuffle(r, keys)
	for _, k := range keys {
		// The row with the key 1 alone has the least a.
		setup = append(setup, fmt.Sprintf("insert into ties values (%v, %v, %v, %v) on conflict (k) do update set a = excluded.a, b = excluded.b", k+1, min(k, 2), k%2, pick("'x'", "'y'", "null")))
	}
	again := Call{Src: strings.Join(setup, "; "), Statements: len(setup), Each: true}
	var calls, queries []Call
	for _, src := range setup {
		calls = append(calls, Call{Src: src, Supported: true})
		again.Supports = append(again.Supports, true)
	}
	add := func(src string) {
		queries = append(queries, Call{Src: src, Supported: true, Query: strings.HasPrefix(src, "select")})
	}
	for _, term := range []string{"a + 1", "b * 2", "s is null", "a > 1"} {
		add("select k, " + term + " as x from ties" + pick("", " where k > 0", " where b >= 0") + " order by x" + pick("", " desc"))
	}
	several := "b = (select " + pick("k", "a") + " from ties)"
	for _, head := range []string{"select k from ties", "update ties set b = 3", "delete from ties"} {
		divides := "a = (select k from ties where k = 1 and 6 / (k - 1) > 0)"
		switch r.IntN(5) {
		case 0, 1:
			add(head + " where exists (select 1 from ties where 6 / (k - 1) > 0) and " + several)
		case 2, 3:
			add(head + " where " + several + " and " + divides)
		default:
			add(head + " where " + divides + " and " + several)
		}
	}
	// A value that fails at the second or the third row: as a key of the sort, before any row; in the select list, after the
	// rows before it, or never where the LIMIT ends the select there; and in the WHERE of an EXISTS that the first row makes true.
	fails := func() string { return fmt.Sprintf("6 / (k - %v)", 2+r.IntN(2)) }
	add("select k, " + fails() + " as x from ties order by x" + pick("", " desc") + pick("", ", k"))
	add("select k, " + fails() + " as x from ties order by k limit " + pick("1", "3", "4", "5"))
	add("select k from ties where exists (select 1 from ties where " + fails() + " < 0) order by k" + pick("", " desc"))
	shuffle(r, queries)
	calls = append(calls, again)
	calls = append(calls, queries...)
	for _, head := range []string{"update ties set a = 7", "delete from ties"} {
		calls = append(calls, again, Call{Src: head + " where exists (select 1 from ties where a = 0)", Supported: true})
	}
	return append(calls, again)
}
