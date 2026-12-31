package stmttest

import (
	"errors"
	"fmt"
	"iter"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// The rules of the expressions of the pieces of work arithmetic and text functions, for a statement
// that [HasExpression] reports, as s4ql's documents give them: the refusals of its types, which come
// in an order that is the engine's own, so that a rule gives each refusal that may come, and the
// justification of an evaluation error by SQLite's own result of the operator that failed. They are
// independent of the engine and of the evaluator: they read the typed form of the statement, the
// types of the columns, and the arguments, and leave what SQLite computes to a query that the caller
// runs.

// ColumnClass of a column of the declared type typ, by the rule of exact types: "integer" for INT and
// INTEGER, and "real", "text", or "blob" for the others.
func ColumnClass(typ string) string {
	switch typ {
	case "INT", "INTEGER":
		return "integer"
	}
	return strings.ToLower(typ)
}

// ArgumentClass of a value as SQLite binds it: "integer", "real", "text", "blob", or "null".
func ArgumentClass(v any) string {
	switch v.(type) {
	case int64:
		return "integer"
	case float64:
		return "real"
	case string:
		return "text"
	case []byte:
		return "blob"
	}
	return "null"
}

// meets reports whether values of the classes a and b meet by the rule of exact types: where they
// are one class, or either is that of NULL.
func meets(a, b string) bool {
	return !several(a) && !several(b) && (a == b || a == "null" || b == "null")
}

// numeric reports whether no class of the classes is text or a blob, which arithmetic never meets.
func numeric(classes ...string) bool {
	return !slices.Contains(classes, "text") && !slices.Contains(classes, "blob")
}

// columnNamed of the column of the table of the name, as the engine names it in a message, and a
// column of the row that an upsert proposes as excluded.c, as [UpsertClause] names it.
func columnNamed(table string, c TableColumn) string {
	if name, ok := excludedName(c.Name); ok {
		return fmt.Sprintf("the column excluded.%v of type %v", name, c.Type)
	}
	return fmt.Sprintf("the column %v.%v of type %v", table, c.Name, c.Type)
}

// plainName of the literal or the parameter t, with the arguments args, as the engine names it in a
// message, and "NULL" for NULL, which no message names.
func plainName(t stmt.Term, args []any) string {
	switch t.Value.(type) {
	case stmt.Integer:
		return "an integer literal"
	case stmt.Real:
		return "a real literal"
	case stmt.Text:
		return "a string literal"
	case stmt.Blob:
		return "a blob literal"
	case stmt.Null:
		return "NULL"
	}
	if t.Parameter <= 0 || t.Parameter > len(args) {
		return ""
	}
	kind := map[string]string{"integer": "an integer", "real": "a real", "text": "text", "blob": "a blob", "null": "NULL"}[ArgumentClass(args[t.Parameter-1])]
	return fmt.Sprintf("argument %v, which is %v,", t.Parameter, kind)
}

// ArithmeticRefusals of the select, the update, or the delete s with an expression, of the table of
// the name, as the table stores it, and of the columns, in the order of the table, which SQLite
// prepares, with the arguments args as SQLite binds them, one for each parameter: every "not
// supported" that s4ql's rules give for it, whatever their order, which is the engine's own. They are
// the refusals of the values of its conditions and of those of its subqueries that are of another
// class than what they are compared with, by the rule of exact types, of an operand of an expression
// that is a column or an argument of a type that its place does not take, which s4ql refuses as it
// binds the expression, as [expressionClass] gives them, so that a condition or an assignment with
// such an operand has no refusal of the class of its expression, of a subquery with names of s, as
// [CorrelatedRefusals] gives them, of an argument of a LIMIT, of the select or of a subquery, that is no
// integer from 0, as [LimitRefusal] gives it, of a LIMIT whose ORDER BY can tie, as [OrderRule] gives
// it, and, but in a read-only transaction, which refuses the write first, of the values of SET of
// another class than their columns. columnsOf gives the name
// and the columns of the table of a subquery, as for the table of s, or nil columns for a table that
// SQLite does not have, and uniqueOf the unique sets of a table, as for [OrderRule]. A condition of a subquery with a column that its table does not have, which
// is correlated, has no refusal of its types. With another number of arguments than parameters,
// there are none.
func ArithmeticRefusals(table string, columns []TableColumn, s stmt.Statement, args []any, readOnly bool, columnsOf func(name string) (string, []TableColumn), uniqueOf func(table string, columns []TableColumn) []UniqueSet) []string {
	if len(args) != s.Parameters() {
		return nil
	}
	refusals := append(typeRefusals(table, columns, s, args, readOnly, columnsOf), CorrelatedRefusals(s, columns, columnsOf)...)
	if rule := OrderRule(s, args, columnsOf, uniqueOf); rule != "" {
		refusals = append(refusals, rule)
	}
	return refusals
}

// typeRefusals are those of [ArithmeticRefusals] of the values that s compares or sets, and of those of its LIMITs. s
// can be a part of the statement with the arguments args.
func typeRefusals(table string, columns []TableColumn, s stmt.Statement, args []any, readOnly bool, columnsOf func(name string) (string, []TableColumn)) []string {
	where, subs := whereOf(s)
	refusals := whereRefusals(table, columns, where, subs, args, columnsOf)
	for _, q := range subs {
		inner, innerColumns := columnsOf(q.Table.Value)
		refusals = append(refusals, whereRefusals(inner, innerColumns, q.Where, nil, args, columnsOf)...)
		if rule := LimitRefusal(q.Limit.Parameter, args); rule != "" {
			refusals = append(refusals, rule)
		}
	}
	switch s := s.(type) {
	case *stmt.Select:
		if rule := LimitRefusal(s.Limit.Parameter, args); rule != "" {
			refusals = append(refusals, rule)
		}
	case *stmt.Update:
		if !readOnly {
			refusals = append(refusals, setRefusals(table, columns, s.Set, subs, args, columnsOf)...)
		}
	}
	return refusals
}

// IsCorrelatedRefusal reports whether message is one of [CorrelatedRefusals] or [OuterAggregateRefusals].
func IsCorrelatedRefusal(message string) bool {
	return strings.Contains(message, ": alias of the select list in a subquery (at offset ") || strings.Contains(message, "olumn outside a subquery ") || strings.Contains(message, "olumn outside a subquery (at offset ") ||
		strings.Contains(message, ": aggregate of columns outside a subquery alone (at offset ") || strings.Contains(message, " in a correlated subquery (at offset ")
}

// nameRefusal is what s4ql refuses a name for, and the offset of the name.
type nameRefusal struct {
	what   string
	offset int
}

// String of the refusal, as s4ql's message has it.
func (r nameRefusal) String() string {
	return fmt.Sprintf("s4ql: not supported: %v (at offset %v)", r.what, r.offset)
}

// aliasesOf the select list of the select q, folded.
func aliasesOf(q *stmt.Select) map[string]bool {
	aliases := map[string]bool{}
	for _, r := range q.Results {
		if r.Alias != (stmt.Name{}) {
			aliases[r.Alias.Fold()] = true
		}
	}
	return aliases
}

// CorrelatedRefusals of the select, the update, or the delete s, of a table of the columns: what s4ql can refuse
// a subquery for that names what only the statement around it has, which SQLite reads as that. They are an
// alias of the select list of s, and a column of its table in the ORDER BY or alone in the GROUP BY of the
// subquery, in its SELECT DISTINCT, or under the name of an alias of the subquery that another clause of it names. So is
// a column of its table outside the GROUP BY of s, in a subquery of its select list or its HAVING.
// columnsOf is as for [ArithmeticRefusals].
func CorrelatedRefusals(s stmt.Statement, columns []TableColumn, columnsOf func(name string) (string, []TableColumn)) []string {
	outer := outerAliases(s)
	var refusals []string
	_, subs := whereOf(s)
	for _, q := range subs {
		aliases, others := correlatedRefusals(&q, columns, outer, columnsOf)
		for _, r := range slices.Concat(aliases, others) {
			refusals = append(refusals, r.String())
		}
	}
	for _, r := range ungroupedRefusals(s, columns, columnsOf, false) {
		refusals = append(refusals, r.String())
	}
	return refusals
}

// ListRefusal is what s4ql refuses the statement s, of a table of the columns, for before SQLite's error for an aggregate
// in the WHERE, and so for that error: the first correlated subquery of the select list of a select with groups or an
// aggregate, or "". columnsOf is as for [ArithmeticRefusals].
func ListRefusal(s stmt.Statement, columns []TableColumn, columnsOf func(name string) (string, []TableColumn)) string {
	sel, ok := s.(*stmt.Select)
	if !ok {
		return ""
	}
	// A subquery of HAVING is after the WHERE in the text, and its refusal after the error.
	list := *sel
	list.Having = nil
	refusals := ungroupedRefusals(&list, columns, columnsOf, true)
	if len(refusals) == 0 {
		return ""
	}
	return slices.MinFunc(refusals, func(a, b nameRefusal) int { return a.offset - b.offset }).String()
}

// ungroupedRefusals of the statement s, of a table of the columns: those of a correlated subquery of the select list or
// the HAVING of a select with groups or an aggregate, at the first column of that table in it that is in no term of
// GROUP BY; and, with grouped, those of one that names no other column of that table, at the subquery.
func ungroupedRefusals(s stmt.Statement, columns []TableColumn, columnsOf func(name string) (string, []TableColumn), grouped bool) []nameRefusal {
	sel, ok := s.(*stmt.Select)
	if !ok || sel.Body != nil || sel.Joins != nil || sel.GroupBy == nil && !sel.HasAggregate() {
		return nil
	}
	var refusals []nameRefusal
	each := func(number, start int) {
		if number == 0 {
			return
		}
		at, correlated := -1, false
		for _, n := range outsideNames(sel.Subqueries[number-1], columnsOf) {
			position := ColumnOf(columns, n)
			correlated = correlated || position >= 0
			if position < 0 || slices.ContainsFunc(sel.GroupBy, func(g stmt.Expression) bool {
				return slices.ContainsFunc(expressionNames(g), func(of stmt.Name) bool { return ColumnOf(columns, of) == position })
			}) {
				continue
			}
			if at < 0 || n.Offset < at {
				at = n.Offset
			}
		}
		switch {
		case at >= 0 && sel.GroupBy == nil:
			refusals = append(refusals, nameRefusal{"column beside an aggregate in a correlated subquery", at})
		case at >= 0:
			refusals = append(refusals, nameRefusal{"column outside GROUP BY in a correlated subquery", at})
		case correlated && grouped:
			refusals = append(refusals, nameRefusal{"correlated subquery in the select list beside an aggregate or a GROUP BY", start})
		}
	}
	var walk func(e stmt.Expression)
	walk = func(e stmt.Expression) {
		each(e.Subquery, e.Span.Start)
		for _, o := range e.Operands {
			walk(o)
		}
	}
	for _, r := range sel.Results {
		each(r.Value.Subquery, r.Value.Span.Start)
		walk(r.Value.Expression)
	}
	for _, h := range sel.Having {
		walk(h)
	}
	return refusals
}

// outerAliases of the statement s, folded, which its subqueries can name.
func outerAliases(s stmt.Statement) map[string]bool {
	if sel, ok := s.(*stmt.Select); ok {
		return aliasesOf(sel)
	}
	return nil
}

// correlatedRefusals are the [CorrelatedRefusals] of the subquery q alone, of a statement with the columns and the
// aliases outer: those of an alias, and the others.
func correlatedRefusals(q *stmt.Select, columns []TableColumn, outer map[string]bool, columnsOf func(name string) (string, []TableColumn)) (aliases, others []nameRefusal) {
	_, inner := columnsOf(q.Table.Value)
	if inner == nil || q.Joins != nil {
		return nil, nil
	}
	own := aliasesOf(q)
	outside := func(n stmt.Name) bool { return n.Raw != "" && ColumnOf(inner, n) < 0 && !own[n.Fold()] }
	refuse := func(what string, offset int) { others = append(others, nameRefusal{what, offset}) }
	// listed are the names in the select list that the statement alone has, and spans where that list is.
	listed, spans := map[string]bool{}, []stmt.Span{}
	for _, r := range q.Results {
		spans = append(spans, r.Value.Expression.Span)
		for _, n := range expressionNames(r.Value.Expression) {
			listed[n.Fold()] = listed[n.Fold()] || ColumnOf(inner, n) < 0 && ColumnOf(columns, n) >= 0
		}
	}
	q.WithArguments(func(n stmt.Name) int {
		if outside(n) && ColumnOf(columns, n) < 0 && outer[n.Fold()] {
			aliases = append(aliases, nameRefusal{"alias of the select list in a subquery", n.Offset})
		}
		if own[n.Fold()] && listed[n.Fold()] && !slices.ContainsFunc(spans, func(s stmt.Span) bool { return s.Start <= n.Offset && n.Offset < s.End }) {
			refuse("column outside a subquery that has the name of an alias in it", n.Offset)
		}
		return 0
	})
	for _, o := range q.OrderBy {
		if o.Result == 0 && o.Position == 0 && outside(o.Name) {
			refuse("column outside a subquery in its ORDER BY", o.Name.Offset)
		}
	}
	for _, g := range q.GroupBy {
		if g.Kind == stmt.ExprColumn && outside(g.Column) {
			refuse("column outside a subquery in its GROUP BY", g.Column.Offset)
		}
	}
	if q.Distinct && len(q.Columns) == 1 && outside(q.Columns[0]) {
		refuse("DISTINCT of a column outside a subquery", q.DistinctAt)
	}
	return aliases, others
}

// OuterAggregateRefusals of s, as [CorrelatedRefusals] takes it: what s4ql refuses a scalar subquery without a
// GROUP BY for that has an aggregate of columns of the statement around it alone, in its select list or its
// HAVING, which SQLite takes for an aggregate of that statement.
func OuterAggregateRefusals(s stmt.Statement, columns []TableColumn, columnsOf func(name string) (string, []TableColumn)) []string {
	outer := outerAliases(s)
	var refusals []string
	_, subs := whereOf(s)
	for _, q := range subs {
		if r := outerAggregateRefusal(&q, columns, outer, columnsOf); r != nil {
			refusals = append(refusals, r.String())
		}
	}
	return refusals
}

// outerAggregateRefusal is that of [OuterAggregateRefusals] for the subquery q alone, or nil.
func outerAggregateRefusal(q *stmt.Select, columns []TableColumn, outer map[string]bool, columnsOf func(name string) (string, []TableColumn)) *nameRefusal {
	_, inner := columnsOf(q.Table.Value)
	if inner == nil || q.Joins != nil || q.GroupBy != nil {
		return nil
	}
	outside := func(n stmt.Name) bool {
		return ColumnOf(inner, n) < 0 && (ColumnOf(columns, n) >= 0 || outer[n.Fold()])
	}
	alone, first := false, -1
	named := func(names []stmt.Name) {
		for _, n := range names {
			if outside(n) && (first < 0 || n.Offset < first) {
				first = n.Offset
			}
		}
	}
	var walk func(e stmt.Expression)
	walk = func(e stmt.Expression) {
		if e.Kind == stmt.ExprAggregate {
			names := expressionNames(e)
			alone = alone || names != nil && !slices.ContainsFunc(names, func(n stmt.Name) bool { return !outside(n) })
		}
		for _, o := range e.Operands {
			walk(o)
		}
	}
	for _, r := range q.Results {
		named(expressionNames(r.Value.Expression))
		walk(r.Value.Expression)
	}
	listed := first >= 0
	if !listed {
		for _, c := range Leaves(q.Where) {
			named(conditionNames(c))
		}
	}
	for _, h := range q.Having {
		if !listed {
			named(expressionNames(h))
		}
		walk(h)
	}
	if !alone {
		return nil
	}
	return &nameRefusal{"aggregate of columns outside a subquery alone", first}
}

// NameRefusal gives the refusal of a name of the statement s, as [CorrelatedRefusals] takes it, that s4ql gives
// once it has looked every name up, or "": the earliest of an alias in the WHERE of s or of a subquery with an
// aggregate or a GROUP BY, and of one for each subquery. That one is the earliest of what refuses the subquery but
// for the aliases of s in it, and the first of those where nothing else does.
func NameRefusal(s stmt.Statement, columns []TableColumn, columnsOf func(name string) (string, []TableColumn)) string {
	var first *nameRefusal
	earliest := func(first *nameRefusal, rs ...nameRefusal) *nameRefusal {
		for _, r := range rs {
			if first == nil || r.offset < first.offset {
				first = &r
			}
		}
		return first
	}
	// inWhere finds the aliases in the conditions of a select over a table of the columns.
	inWhere := func(where []stmt.Condition, columns []TableColumn, aliases map[string]bool) {
		for _, c := range where {
			if c.Operator == stmt.OpExists {
				continue
			}
			for _, n := range conditionNames(c) {
				if ColumnOf(columns, n) < 0 && aliases[n.Fold()] {
					first = earliest(first, nameRefusal{"alias in WHERE", n.Offset})
				}
			}
		}
	}
	outer := outerAliases(s)
	where, subs := whereOf(s)
	inWhere(where, columns, outer)
	for _, q := range subs {
		if _, inner := columnsOf(q.Table.Value); inner != nil && (q.HasAggregate() || len(q.GroupBy) > 0) {
			inWhere(q.Where, inner, aliasesOf(&q))
		}
		aliases, others := correlatedRefusals(&q, columns, outer, columnsOf)
		if r := outerAggregateRefusal(&q, columns, outer, columnsOf); r != nil {
			others = append(others, *r)
		}
		if others == nil {
			others = aliases
		}
		if r := earliest(nil, others...); r != nil {
			first = earliest(first, *r)
		}
	}
	if first == nil {
		return ""
	}
	return first.String()
}

// MisuseRefusal gives the refusal of [OuterAggregateRefusals] that s4ql gives in place of SQLite's "misuse of
// aggregate function", or "": that of the first subquery with one whose WHERE has an aggregate. SQLite's error stands
// where the WHERE of s has an aggregate before that. A subquery without a refusal misuses its aggregate by another
// error.
func MisuseRefusal(s stmt.Statement, columns []TableColumn, columnsOf func(name string) (string, []TableColumn)) string {
	at, refusal := -1, ""
	misused := func(where []stmt.Condition, refused *nameRefusal) {
		for _, c := range Leaves(where) {
			for e := range aggregateCalls(c.Expression, c.Value.Expression) {
				if at < 0 || e.Span.Start < at {
					at, refusal = e.Span.Start, ""
					if refused != nil {
						refusal = refused.String()
					}
				}
			}
		}
	}
	outer := outerAliases(s)
	where, subs := whereOf(s)
	misused(where, nil)
	for _, q := range subs {
		if r := outerAggregateRefusal(&q, columns, outer, columnsOf); r != nil {
			misused(q.Where, r)
		}
	}
	return refusal
}

// aggregateCalls yields each aggregate in the expressions.
func aggregateCalls(expressions ...stmt.Expression) iter.Seq[stmt.Expression] {
	return func(yield func(stmt.Expression) bool) {
		var walk func(e stmt.Expression) bool
		walk = func(e stmt.Expression) bool {
			return (e.Kind != stmt.ExprAggregate || yield(e)) && !slices.ContainsFunc(e.Operands, func(o stmt.Expression) bool { return !walk(o) })
		}
		for _, e := range expressions {
			if !walk(e) {
				return
			}
		}
	}
}

// LimitRefusal of the argument of the parameter of the number parameter of a LIMIT, of a select or
// of a scalar subquery, among the arguments args, each as SQLite binds it: s4ql's "not supported" for
// one that is no integer from 0, which SQLite would convert, take for no limit, or refuse with
// `datatype mismatch`; or "", also for a LIMIT without a parameter, of the number 0, or a parameter
// out of range of args.
func LimitRefusal(parameter int, args []any) string {
	if parameter <= 0 || parameter > len(args) {
		return ""
	}
	var which string
	switch v := args[parameter-1].(type) {
	case int64:
		if v >= 0 {
			return ""
		}
		which = "a negative integer"
	case nil:
		which = "NULL"
	case float64:
		which = "a real"
	case string:
		which = "text"
	case []byte:
		which = "a blob"
	default:
		return ""
	}
	return fmt.Sprintf("s4ql: not supported: argument %v, which is %v, for LIMIT, which takes an integer from 0", parameter, which)
}

// whereOf the select, the update, or the delete s: its conditions and its subqueries.
func whereOf(s stmt.Statement) ([]stmt.Condition, []stmt.Select) {
	switch s := s.(type) {
	case *stmt.Select:
		return s.Where, s.Subqueries
	case *stmt.Update:
		return s.Where, s.Subqueries
	case *stmt.Delete:
		return s.Where, s.Subqueries
	}
	return nil, nil
}

// whereRefusals of the conditions where, of the table of the name and of the columns, whose
// subqueries are subs, with the arguments args, as [ArithmeticRefusals] gives them.
func whereRefusals(name string, columns []TableColumn, where []stmt.Condition, subs []stmt.Select, args []any, columnsOf func(string) (string, []TableColumn)) []string {
	var refusals []string
	for _, c := range inComparisons(Leaves(where)) {
		if c.Operator == stmt.OpExists {
			continue
		}
		if slices.ContainsFunc(conditionNames(c), func(n stmt.Name) bool { return ColumnOf(columns, n) < 0 }) {
			continue
		}
		var tested, testedName string
		// operands is false where an operand of an expression of the condition is refused, before its
		// class is compared. arithmetic is true where a side is arithmetic, which meets numbers only.
		operands, arithmetic := true, isArithmetic(c.Expression)
		if c.Expression.Present() {
			var refused []string
			tested, refused = expressionClass(c.Expression, columns, args)
			arithmetic = arithmeticOf(c.Expression, tested)
			refusals, operands = append(refusals, refused...), len(refused) == 0
			testedName = "an expression of type " + tested
		} else if c.TestsValue() {
			// A value without a column, such as a parameter or a subquery.
			side := termSide(c.Tested, columns, subs, args, columnsOf)
			refusals = append(refusals, side.refusals...)
			if side.unknown {
				continue
			}
			tested, testedName = side.class, strings.TrimSuffix(side.name, ",")
			operands, arithmetic = len(side.refusals) == 0, side.arithmetic
		} else {
			position := ColumnOf(columns, c.Column)
			tested, testedName = ColumnClass(columns[position].Type), columnNamed(name, columns[position])
		}
		if c.Operator == stmt.OpIsNull || c.Operator == stmt.OpIsNotNull {
			continue
		}
		if isLike(c.Operator) {
			for _, v := range c.List {
				refusals = append(refusals, termSide(v, columns, subs, args, columnsOf).refusals...)
			}
			continue
		}
		var value, valueName string
		switch v := c.Value; {
		case v.Expression.Kind == stmt.ExprColumn && !c.Expression.Present():
			position := ColumnOf(columns, v.Expression.Column)
			value, valueName = ColumnClass(columns[position].Type), columnNamed(name, columns[position])
			if !meets(value, tested) {
				refusals = append(refusals, fmt.Sprintf("s4ql: not supported: %v compared with %v", valueName, testedName))
			}
			continue
		default:
			side := termSide(v, columns, subs, args, columnsOf)
			refusals = append(refusals, side.refusals...)
			if side.unknown {
				continue
			}
			value, valueName = side.class, side.name
			operands, arithmetic = operands && len(side.refusals) == 0, arithmetic || side.arithmetic
		}
		if !operands {
			continue
		}
		if !meets(value, tested) || arithmetic && !numeric(value, tested) {
			refusals = append(refusals, fmt.Sprintf("s4ql: not supported: %v compared with %v", valueName, testedName))
		}
	}
	return refusals
}

// side of a comparison: the class of its values and its name in a message, whether it is arithmetic,
// which meets numbers only, and the refusals of its operands, or of the select list of its subquery.
// unknown is true where its class cannot be told, so that no refusal of the classes is due.
type side struct {
	class, name         string
	arithmetic, unknown bool
	refusals            []string
}

// termSide of the term v: an expression over the columns, a scalar subquery, of subs, whose table
// columnsOf gives, a literal, or a parameter, with the arguments args.
func termSide(v stmt.Term, columns []TableColumn, subs []stmt.Select, args []any, columnsOf func(string) (string, []TableColumn)) side {
	switch {
	case v.Expression.Kind == stmt.ExprColumn && ColumnOf(columns, v.Expression.Column) >= 0:
		// An element of IN, beside an expression.
		class := ColumnClass(columns[ColumnOf(columns, v.Expression.Column)].Type)
		return side{class: class, name: "an expression of type " + class}
	case v.Expression.Present():
		class, refused := expressionClass(v.Expression, columns, args)
		return side{class: class, name: "an expression of type " + class, arithmetic: arithmeticOf(v.Expression, class), refusals: refused}
	case v.Subquery > 0:
		q := subs[v.Subquery-1]
		inner, innerColumns := columnsOf(q.Table.Value)
		if len(innerColumns) == 0 {
			return side{unknown: true}
		}
		if q.HasAggregate() || len(q.GroupBy) > 0 {
			res := q.Results[0]
			if res.Column.Raw != "" && ColumnOf(innerColumns, res.Column) < 0 ||
				slices.ContainsFunc(expressionNames(res.Value.Expression), func(n stmt.Name) bool { return ColumnOf(innerColumns, n) < 0 }) {
				return side{unknown: true}
			}
			if r := listRefusals(q.Results, innerColumns, args); len(r) > 0 {
				return side{unknown: true, refusals: r}
			}
			class, anyNull, numNull := aggregateSubqueryClass(res, innerColumns, args)
			return side{class: class, name: fmt.Sprintf("subquery %v, of an expression of type %v,", v.Subquery, class), arithmetic: numNull, unknown: anyNull}
		}
		position := 0
		switch {
		case q.Columns != nil:
			position = ColumnOf(innerColumns, q.Columns[0])
		case q.Results != nil && q.Results[0].Column.Raw != "":
			position = ColumnOf(innerColumns, q.Results[0].Column)
		case q.Results != nil && !q.Results[0].Star:
			if slices.ContainsFunc(expressionNames(q.Results[0].Value.Expression), func(n stmt.Name) bool { return ColumnOf(innerColumns, n) < 0 }) {
				return side{unknown: true}
			}
			if r := listRefusals(q.Results, innerColumns, args); len(r) > 0 {
				return side{unknown: true, refusals: r}
			}
			class, anyNull, numNull := aggregateSubqueryClass(q.Results[0], innerColumns, args)
			return side{class: class, name: fmt.Sprintf("subquery %v, of an expression of type %v,", v.Subquery, class), arithmetic: numNull, unknown: anyNull}
		}
		if position < 0 {
			return side{unknown: true}
		}
		return side{class: ColumnClass(innerColumns[position].Type), name: fmt.Sprint("subquery ", v.Subquery, ", of ", columnNamed(inner, innerColumns[position]), ",")}
	}
	return side{class: ArgumentClass(BoundValue(v, args)), name: plainName(v, args)}
}

// setRefusals of the assignments set of an update of the table of the name and of the columns, whose
// subqueries are subs, with the arguments args, as [ArithmeticRefusals] gives them.
func setRefusals(name string, columns []TableColumn, set []stmt.Assignment, subs []stmt.Select, args []any, columnsOf func(string) (string, []TableColumn)) []string {
	var refusals []string
	for _, a := range set {
		position := ColumnOf(columns, a.Column)
		if position < 0 {
			continue
		}
		if slices.ContainsFunc(expressionNames(a.Value.Expression), func(n stmt.Name) bool { return ColumnOf(columns, n) < 0 }) {
			continue
		}
		into := columnNamed(name, columns[position])
		var value, valueName string
		switch v := a.Value; {
		case v.Expression.Kind == stmt.ExprColumn:
			from := ColumnOf(columns, v.Expression.Column)
			value, valueName = ColumnClass(columns[from].Type), columnNamed(name, columns[from])
			if value != ColumnClass(columns[position].Type) {
				refusals = append(refusals, fmt.Sprintf("s4ql: not supported: %v for %v", valueName, into))
			}
			continue
		case v.Expression.Present():
			var refused []string
			value, refused = expressionClass(v.Expression, columns, args)
			refusals = append(refusals, refused...)
			if len(refused) > 0 {
				continue
			}
			valueName = "an expression of type " + value
		case v.Subquery > 0:
			side := termSide(v, columns, subs, args, columnsOf)
			refusals = append(refusals, side.refusals...)
			if side.unknown || len(side.refusals) > 0 {
				continue
			}
			value, valueName = side.class, strings.TrimSuffix(side.name, ",")
		default:
			value, valueName = ArgumentClass(BoundValue(v, args)), plainName(v, args)
		}
		if !meets(value, ColumnClass(columns[position].Type)) || arithmeticOf(a.Value.Expression, value) && !numeric(ColumnClass(columns[position].Type)) {
			refusals = append(refusals, fmt.Sprintf("s4ql: not supported: %v for %v", valueName, into))
		}
	}
	return refusals
}

// isArithmetic reports whether e is an arithmetic expression: neither the zero Expression, nor a
// column alone, nor text, a concatenation or a call at its root but of unixepoch or julianday.
func isArithmetic(e stmt.Expression) bool {
	return e.Present() && e.Kind != stmt.ExprColumn && e.Kind != stmt.ExprConcat && (e.Kind != stmt.ExprCall || currentClass(e) != "" && !isText(e))
}

// currentClass of the call e of a function of [stmt.Function.Current]: the class of its values,
// "text", "integer", or "real", which are never NULL, or "" for another expression.
func currentClass(e stmt.Expression) string {
	switch e.Function {
	case stmt.FuncDate, stmt.FuncTime, stmt.FuncDatetime:
		return "text"
	case stmt.FuncUnixepoch:
		return "integer"
	case stmt.FuncJulianday:
		return "real"
	}
	return ""
}

// expressionClass of the expression e over the columns, with the arguments args: the class of its
// values, and the refusals of its operands, each at its offset. Arithmetic is "integer", "real", or
// "null" where an argument that is NULL makes every value NULL, as the documents of the evaluator
// type it, and refuses each column of type TEXT or BLOB and each argument that is text or a blob.
// Text, a concatenation or a call at its root, is "text", also where an argument is NULL, since it
// never meets a number; a concatenation and lower refuse a column of another type than TEXT and an
// argument that is a number or a blob, and hex refuses a column of type INT, INTEGER, or REAL and an
// argument that is a number. randomblob is "blob", with the refusals of its length, as
// [lengthRefusals] gives them. Where there are refusals, the expression has no class, and the class
// is "".
func expressionClass(e stmt.Expression, columns []TableColumn, args []any) (string, []string) {
	if class := currentClass(e); class != "" {
		return class, nil
	}
	if typedBySets(e) {
		return choiceClass(e, "", columns, args)
	}
	if e.Kind == stmt.ExprCall && e.Function == stmt.FuncRandomblob {
		if refusals := lengthRefusals(e.Operands[0], columns, args); len(refusals) > 0 {
			return "", refusals
		}
		return "blob", nil
	}
	if e.Kind == stmt.ExprConcat || e.Kind == stmt.ExprCall {
		if refusals := textRefusals(e, "", columns, args); len(refusals) > 0 {
			return "", refusals
		}
		return "text", nil
	}
	switch e.Kind {
	case stmt.ExprValue:
		return ArgumentClass(BoundValue(stmt.Term{Value: e.Value}, args)), nil
	case stmt.ExprParameter:
		if e.Parameter <= 0 || e.Parameter > len(args) {
			return "", nil
		}
		switch args[e.Parameter-1].(type) {
		case string:
			return "", []string{fmt.Sprintf("s4ql: not supported: argument %v in arithmetic, which is text (at offset %v)", e.Parameter, e.Span.Start)}
		case []byte:
			return "", []string{fmt.Sprintf("s4ql: not supported: argument %v in arithmetic, which is a blob (at offset %v)", e.Parameter, e.Span.Start)}
		}
		return ArgumentClass(args[e.Parameter-1]), nil
	case stmt.ExprColumn:
		i := ColumnOf(columns, e.Column)
		if i < 0 {
			return "", nil
		}
		typ := columns[i].Type
		if c := ColumnClass(typ); c == "text" || c == "blob" {
			return "", []string{fmt.Sprintf("s4ql: not supported: column of type %v in arithmetic (at offset %v)", typ, e.Span.Start)}
		}
		return ColumnClass(typ), nil
	case stmt.ExprAggregate:
		class, _, refusals := aggregateClass(e, columns, args)
		if len(refusals) > 0 {
			return "", refusals
		}
		if class == "text" || class == "blob" {
			return "", []string{fmt.Sprintf("s4ql: not supported: aggregate of type %v in arithmetic (at offset %v)", class, e.Span.Start)}
		}
		return class, nil
	case stmt.ExprNegate:
		return expressionClass(e.Operands[0], columns, args)
	case stmt.ExprSubquery, stmt.ExprWindow:
		return "", nil
	case stmt.ExprIsNull:
		return "integer", nil
	}
	left, refusals := expressionClass(e.Operands[0], columns, args)
	right, more := expressionClass(e.Operands[1], columns, args)
	switch {
	case len(refusals) > 0 || len(more) > 0:
		return "", append(refusals, more...)
	case left == "" || right == "":
		return "", nil
	case left == "null" || right == "null":
		return "null", append(refusals, more...)
	case left == "real" || right == "real":
		return "real", append(refusals, more...)
	}
	return "integer", append(refusals, more...)
}

// textRefusals of the expression e of text, whose place is place: "" for the root, or that of an
// operand of a concatenation or of the argument of a call, as the messages name it, "in a
// concatenation", "in a call of lower", or "in a call of hex". They are the refusals of each column and
// each argument of a type that its place does not take, in the order of the text.
func textRefusals(e stmt.Expression, place string, columns []TableColumn, args []any) []string {
	if typedBySets(e) {
		_, refusals := choiceClass(e, place, columns, args)
		return refusals
	}
	hex := place == "in a call of hex"
	switch e.Kind {
	case stmt.ExprConcat:
		return append(textRefusals(e.Operands[0], "in a concatenation", columns, args), textRefusals(e.Operands[1], "in a concatenation", columns, args)...)
	case stmt.ExprCall:
		if e.Function.Current() {
			return nil
		}
		if e.Function == stmt.FuncRandomblob {
			return lengthRefusals(e.Operands[0], columns, args)
		}
		return textRefusals(e.Operands[0], "in a call of "+e.Function.String(), columns, args)
	case stmt.ExprColumn:
		i := ColumnOf(columns, e.Column)
		if i < 0 {
			return nil
		}
		typ := columns[i].Type
		if c := ColumnClass(typ); c == "text" || hex && c == "blob" {
			return nil
		}
		return []string{fmt.Sprintf("s4ql: not supported: column of type %v %v (at offset %v)", typ, place, e.Span.Start)}
	case stmt.ExprAggregate:
		class, _, refusals := aggregateClass(e, columns, args)
		if len(refusals) > 0 {
			return refusals
		}
		if class == "integer" || class == "real" || (!hex && class == "blob") {
			return []string{fmt.Sprintf("s4ql: not supported: aggregate of type %v %v (at offset %v)", class, place, e.Span.Start)}
		}
		return nil
	case stmt.ExprParameter:
		if e.Parameter <= 0 || e.Parameter > len(args) {
			return nil
		}
		which := map[string]string{"integer": "an integer", "real": "a real", "blob": "a blob"}[ArgumentClass(args[e.Parameter-1])]
		if which == "" || hex && which == "a blob" {
			return nil
		}
		return []string{fmt.Sprintf("s4ql: not supported: argument %v %v, which is %v (at offset %v)", e.Parameter, place, which, e.Span.Start)}
	}
	return nil
}

// lengthRefusals of the expression e, the length of a call of randomblob, which takes an integer: a
// column of another type than INT or INTEGER, an argument that is a real, text, or a blob, and
// arithmetic whose class is real, each as the length of randomblob, or the refusals of the arithmetic.
// A literal that is no integer from 1 the statement pass refuses, and an argument that is NULL gives
// NULL, a length that the evaluator fails.
func lengthRefusals(e stmt.Expression, columns []TableColumn, args []any) []string {
	const place = "as the length of randomblob"
	if typedBySets(e) {
		_, refusals := choiceClass(e, place, columns, args)
		return refusals
	}
	switch e.Kind {
	case stmt.ExprValue:
		return nil
	case stmt.ExprColumn:
		i := ColumnOf(columns, e.Column)
		if i < 0 {
			return nil
		}
		typ := columns[i].Type
		if ColumnClass(typ) == "integer" {
			return nil
		}
		return []string{fmt.Sprintf("s4ql: not supported: column of type %v %v (at offset %v)", typ, place, e.Span.Start)}
	case stmt.ExprAggregate:
		class, _, refusals := aggregateClass(e, columns, args)
		if len(refusals) > 0 {
			return refusals
		}
		if class == "real" || class == "text" || class == "blob" {
			return []string{fmt.Sprintf("s4ql: not supported: aggregate of type %v %v (at offset %v)", class, place, e.Span.Start)}
		}
		return nil
	case stmt.ExprParameter:
		if e.Parameter <= 0 || e.Parameter > len(args) {
			return nil
		}
		which := map[string]string{"real": "a real", "text": "text", "blob": "a blob"}[ArgumentClass(args[e.Parameter-1])]
		if which == "" {
			return nil
		}
		return []string{fmt.Sprintf("s4ql: not supported: argument %v %v, which is %v (at offset %v)", e.Parameter, place, which, e.Span.Start)}
	}
	class, refusals := expressionClass(e, columns, args)
	if class == "real" {
		refusals = append(refusals, fmt.Sprintf("s4ql: not supported: real %v (at offset %v)", place, e.Span.Start))
	}
	return refusals
}

// conditionNames of the condition c: the column that it tests, or the columns of the expression that
// it tests, and the columns of its value, in the order of the text.
func conditionNames(c stmt.Condition) []stmt.Name {
	var names []stmt.Name
	if !c.Expression.Present() && c.Column.Raw != "" {
		names = append(names, c.Column)
	}
	names = append(names, expressionNames(c.Expression)...)
	names = append(names, expressionNames(c.Value.Expression)...)
	for _, e := range c.List {
		names = append(names, expressionNames(e.Expression)...)
	}
	return names
}

// expressionNames of the columns of the expression e, in the order of the text.
func expressionNames(e stmt.Expression) []stmt.Name {
	if e.Kind == stmt.ExprColumn {
		return []stmt.Name{e.Column}
	}
	var names []stmt.Name
	for _, o := range e.Operands {
		names = append(names, expressionNames(o)...)
	}
	return names
}

// ArithmeticRefusal reports whether message is of a kind of refusal that [ArithmeticRefusals] may
// give: of an operand of an expression, of a class, of a subquery with names of the statement, of an argument of
// LIMIT, or of a LIMIT whose ORDER BY can tie.
func ArithmeticRefusal(message string) bool {
	if OrderRefusal(message) {
		return true
	}
	for _, part := range []string{" in arithmetic (at offset ", " in arithmetic, which is ", "s4ql: not supported: an expression of type ",
		" compared with ", " for the column ", "s4ql: not supported: alias of the select list in a subquery", "s4ql: not supported: column outside a subquery in its ", "s4ql: not supported: DISTINCT of a column outside a subquery", ", for LIMIT, which takes an integer from 0",
		" in a concatenation (at offset ", " in a concatenation, which is ", " in a call of lower (at offset ", " in a call of lower, which is ",
		" in a call of hex (at offset ", " in a call of hex, which is ", " in a call of strftime (at offset ", " in a call of strftime, which is ",
		" as the length of randomblob (at offset ", " as the length of randomblob, which is ", " in a call of "} {
		if strings.Contains(message, part) {
			return true
		}
	}
	return false
}

// ArithmeticSite of an arithmetic expression that the evaluator computes, in a statement: its tree,
// Root, and where it is: the result column of the number Result, from 1, of the select list of a
// select, the assignment of SET at the index Set, or the condition at the index Where of the WHERE of
// the statement, if Sub is 0, or of its subquery of the number Sub. Result is 0, and Set or Where is
// -1, where the site is elsewhere.
type ArithmeticSite struct {
	Result, Set, Where, Sub int
	Root                    stmt.Expression
}

// ArithmeticSites of the select, the update, or the delete s, in the order of the text: the select
// list, SET, the WHERE, and the WHERE of each subquery, but a column alone, which is copied or
// compared without the evaluator.
func ArithmeticSites(s stmt.Statement) []ArithmeticSite {
	var sites []ArithmeticSite
	add := func(e stmt.Expression, site ArithmeticSite) {
		if e.Present() && e.Kind != stmt.ExprColumn {
			site.Root = e
			sites = append(sites, site)
		}
	}
	if sel, ok := s.(*stmt.Select); ok {
		for i, r := range sel.Results {
			add(r.Value.Expression, ArithmeticSite{Result: i + 1, Set: -1, Where: -1})
		}
	}
	if u, ok := s.(*stmt.Update); ok {
		for i, a := range u.Set {
			add(a.Value.Expression, ArithmeticSite{Set: i, Where: -1})
		}
	}
	where, subs := whereOf(s)
	for j, c := range where {
		for _, side := range sidesOf(c) {
			add(side, ArithmeticSite{Set: -1, Where: j})
		}
	}
	for k, q := range subs {
		for j, c := range q.Where {
			for _, side := range sidesOf(c) {
				add(side, ArithmeticSite{Set: -1, Where: j, Sub: k + 1})
			}
		}
	}
	return sites
}

// Operators of the expression e: its nodes that compute, the negations, the binary operators, and the
// calls, from the root, in the order of a walk that visits a node before its operands.
func Operators(e stmt.Expression) []stmt.Expression {
	var ops []stmt.Expression
	if len(e.Operands) > 0 {
		ops = append(ops, e)
	}
	for _, o := range e.Operands {
		ops = append(ops, Operators(o)...)
	}
	return ops
}

// EvaluationKinds are the kinds of an evaluation error of the evaluator, but for abs of the smallest
// integer, which fails in SQLite as in s4ql, and so in every query that computes it, and those of [JSONKinds].
var EvaluationKinds = []error{expr.ErrOverflow, expr.ErrDivisionByZero, expr.ErrNotFinite, expr.ErrRandomLength, expr.ErrInvalidText}

// KindsOf the node n of an expression, one of [Operators]: the kinds of evaluation errors that it may give, and
// others that [Quirk] shows for none: those of [JSONKinds] too for one that reads JSON, and [EvaluationKinds].
func KindsOf(n stmt.Expression) []error {
	if readsJSON(n) {
		return slices.Concat(JSONKinds, EvaluationKinds)
	}
	return EvaluationKinds
}

// Quirk of the operator n of arithmetic, of the kind of evaluation error, one of [KindsOf],
// with the arguments args: a condition that SQLite makes true where its own result of n alone, on its
// operands, is the quirk that s4ql refuses with the error: a real from two integers for an overflow,
// NULL from two operands that are not NULL for a division by zero, and an infinity for a real result
// that is not finite; and the arguments of its parameters. SQLite's negation has no quirk but the
// overflow, and any other expression (such as a concatenation, a call, a comparison, or a test for
// NULL) has none, giving "0" and nil, but randomblob: it shows the quirk of [expr.ErrRandomLength]
// where its length is NULL or below 1, for which SQLite gives one byte; no arithmetic shows it.
func Quirk(n stmt.Expression, kind error, args []any) (string, []any) {
	if n.Kind == stmt.ExprCall && n.Function == stmt.FuncRandomblob && kind == expr.ErrRandomLength {
		length, lengthArgs := ExpressionText(n.Operands[0], args)
		// In parentheses, so that it stays one condition beside others.
		return "((" + length + ") is null or (" + length + ") < 1)", slices.Concat(lengthArgs, lengthArgs)
	}
	if n.Kind == stmt.ExprCall {
		for _, q := range functionQuirks(n, args) {
			if q.kind == kind {
				return "(" + q.condition + ") is 1", q.bound
			}
		}
		return "0", nil
	}
	switch n.Kind {
	case stmt.ExprNegate, stmt.ExprAdd, stmt.ExprSubtract, stmt.ExprMultiply, stmt.ExprDivide:
		if kind == expr.ErrRandomLength || kind == expr.ErrInvalidText {
			return "0", nil
		}
	default:
		return "0", nil
	}
	left, leftArgs := ExpressionText(n.Operands[0], args)
	if n.Kind == stmt.ExprNegate {
		if kind != expr.ErrOverflow {
			return "0", nil
		}
		return "typeof(" + left + ") = 'integer' and typeof(-(" + left + ")) = 'real'", append(slices.Clone(leftArgs), leftArgs...)
	}
	right, rightArgs := ExpressionText(n.Operands[1], args)
	value, valueArgs := "("+left+" "+n.Kind.String()+" "+right+")", append(slices.Clone(leftArgs), rightArgs...)
	switch kind {
	case expr.ErrOverflow:
		return "typeof(" + left + ") = 'integer' and typeof(" + right + ") = 'integer' and typeof(" + value + ") = 'real'", slices.Concat(leftArgs, rightArgs, valueArgs)
	case expr.ErrDivisionByZero:
		return left + " is not null and " + right + " is not null and " + value + " is null", slices.Concat(leftArgs, rightArgs, valueArgs)
	}
	return value + " in (9e999, -9e999)", valueArgs
}

// QuirkQuery of the operator n of the site of the statement s, of the kind, with the arguments args: a
// select that gives a row where SQLite shows the quirk of n, as [Quirk] says, for a row of the table
// of the site that every condition of guard holds for, or, where the root of the site has no column
// and no call of randomblob, as [stmt.Expression.PerRow] says, for its one value, which needs no row; but in the select list of a select from a table, which
// computes it only for a row that guard holds for, it needs such a row too; and that the root computes n
// for, as [ComputedWhere] says. The conditions of guard
// are of the table of the site, those of the statement or of the subquery of the site, and a subquery
// among their values is written as the subquery of the statement is, unless subqueries gives the
// value that the engine computed for it, by its number from 1.
func QuirkQuery(s stmt.Statement, site ArithmeticSite, n stmt.Expression, kind error, guard []stmt.Condition, subqueries []stmt.Term, args []any) (string, []any) {
	condition, bound := Quirk(n, kind, args)
	reached, reachedArgs := ComputedWhere(site.Root, n, args)
	condition, bound = condition+reached, append(bound, reachedArgs...)
	if !site.Root.PerRow() && (site.Result == 0 || !s.(*stmt.Select).HasTable()) {
		return "select 1 where " + condition, bound
	}
	table := tableOf(s)
	_, subs := whereOf(s)
	if site.Sub > 0 {
		table, subs = subs[site.Sub-1].Table, nil
	}
	if subqueries != nil && site.Sub == 0 {
		guard = slices.Clone(guard)
		for i, c := range guard {
			if c.Value.Subquery > 0 {
				guard[i].Value = subqueries[c.Value.Subquery-1]
			}
		}
	}
	found, foundArgs := FoundQuery(table, guard, subs, args)
	found = strings.TrimSuffix(found, " limit 1")
	if len(guard) == 0 {
		found += " where "
	} else {
		found += " and "
	}
	return found + condition + " limit 1", append(foundArgs, bound...)
}

// tableOf the select, the update, or the delete s.
func tableOf(s stmt.Statement) stmt.Name {
	switch s := s.(type) {
	case *stmt.Select:
		return s.Table
	case *stmt.Update:
		return s.Table
	case *stmt.Delete:
		return s.Table
	}
	return stmt.Name{}
}

// SiteGuard of the site of the statement s: the conditions that a row holds for where the documented
// rule may evaluate the expression of the site on it, of the table of the site: those before the
// condition of the site in the order of the text, of the WHERE of the statement or of its subquery,
// or, for SET and the select list, every condition of the WHERE. A row that a condition after it
// rules out, as a bound of the access may, is such a row too: the rule does not decide it.
func SiteGuard(s stmt.Statement, site ArithmeticSite) []stmt.Condition {
	where, subs := whereOf(s)
	if site.Sub > 0 {
		where = subs[site.Sub-1].Where
	}
	if site.Set >= 0 || site.Result > 0 {
		return where
	}
	return where[:site.Where]
}

// Justify the evaluation error of the kind at the operator op whose node starts at the offset, of
// the statement s with the arguments args: what is wrong with it, or "". Its operator must be one of
// the statement, and SQLite's result of that operator alone must show the quirk of its kind, as
// [QuirkQuery] gives the query, for a row that the documented rule may evaluate, as [SiteGuard] gives
// its conditions. rows reports whether SQLite gives a row for a query with its arguments, on the
// database that the statement saw, and subqueries are as for [QuirkQuery]. Of two operators of one
// spelling whose nodes start at one offset, as the two + of `a + b + c`, or the negation and the
// subtraction of `-a - b`, which the message of the error does not tell apart, either justifies it.
func Justify(s stmt.Statement, args []any, kind error, op stmt.ExpressionKind, offset int, subqueries []stmt.Term, rows func(src string, args []any) bool) string {
	return JustifyWithin(s, args, kind, op, offset, subqueries, nil, rows)
}

// JustifyWithin is [Justify] for a statement whose access is known: a row of a site of the WHERE of
// the statement s, not of SET, of the select list, or of a subquery, must also be one that every
// condition of access holds for, which are conditions of the table of s with literal values, as of
// the range of the rows that the access of s reads. SET and the select list need no such row, since
// a row that the whole WHERE holds for is one that the access reads. Without conditions, it is
// [Justify].
func JustifyWithin(s stmt.Statement, args []any, kind error, op stmt.ExpressionKind, offset int, subqueries []stmt.Term, access []stmt.Condition, rows func(src string, args []any) bool) string {
	at := false
	for _, site := range ArithmeticSites(s) {
		guard := SiteGuard(s, site)
		if site.Set < 0 && site.Result == 0 && site.Sub == 0 && access != nil {
			guard = slices.Concat(access, guard)
		}
		for _, n := range Operators(site.Root) {
			if n.Span.Start != offset || n.Kind.String() != op.String() {
				continue
			}
			at = true
			if rows(QuirkQuery(s, site, n, kind, guard, subqueries, args)) {
				return ""
			}
		}
	}
	if at {
		return "SQLite's result of its operator justifies it for no row that the rule may evaluate"
	}
	return "is at no operator of the statement"
}

// WriteAccess of an update or a delete to the rows of its table, by which [FirstFailure] walks
// them: the columns of the table, in its order, its indexes, the access that the rules choose for
// the select of its WHERE, as [ChosenAccess] gives it, and Range, conditions of the table with
// literal values that hold for a row exactly where the access reads it, as of the range of its key,
// or nil where it reads every row; and TwoPass, set where an update evaluates the WHERE of every row
// before it changes any, whatever it sets, as one whose subqueries have been replaced by their
// values does.
type WriteAccess struct {
	Columns []TableColumn
	Indexes []TableIndex
	Access  Access
	Range   []stmt.Condition
	TwoPass bool
}

// Failure of an update or a delete, as [FirstFailure] finds it: an evaluation error of the Kind, one
// of [EvaluationKinds], at the operator Op whose node starts at Offset; [expr.ErrTooLong], a text
// longer than the length limit, at the concatenation or the call of the Function there, or, where
// Leaf holds, of the literal or the argument whose node or term starts there; or, where Kind is nil,
// the NOT NULL constraint of the column NotNull, or the -0.0 for the REAL column NegativeZero, each of which an update
// fails on a row that it changes.
type Failure struct {
	Aggregate stmt.Aggregate
	End       int
	Kind      error
	Op        stmt.ExpressionKind
	Function  stmt.Function
	Offset    int
	NotNull   string
	// NegativeZero is the name of a column.
	NegativeZero string
	// Constant reports whether the failure comes once, before any row: of an expression without a
	// column, of a part without a column that DO UPDATE computes before the insert, or of a leaf; Row
	// is "" then.
	Constant bool
	// Leaf reports whether the failure is of a literal or an argument that is too long, which fails
	// before anything is computed, also inside an expression with a column; Op is then
	// [stmt.ExprValue] or [stmt.ExprParameter], and Constant holds too.
	Leaf bool
	// Row is the primary key of the row that failed, as the query of [FirstFailure] gives its value.
	Row string
	// InWhere reports whether it failed in the WHERE of the row, and not in its change.
	InWhere bool
	// Changed is the number of rows that the statement changed before the row that failed.
	Changed int
}

// Own is the error of SQLite's own that the failure f of an expression gives, with its codes, such as
// "1/1: integer overflow", since SQLite fails there too: of a text or a blob that is too long, of
// abs of the smallest integer, and of a document that is no JSON. It is "" for one that is an evaluation error of s4ql alone.
func (f Failure) Own() string {
	switch f.Kind {
	case expr.ErrTooLong:
		return "18/18: string or blob too big"
	case expr.ErrAbsolute:
		return "1/1: integer overflow"
	case expr.ErrJSONMalformed:
		return "1/1: malformed JSON"
	}
	return ""
}

// String of the failure, for a message of a test.
func (f Failure) String() string {
	what := fmt.Sprintf("NOT NULL constraint of the column %v", f.NotNull)
	if f.NegativeZero != "" {
		what = fmt.Sprintf("negative zero for the REAL column %v", f.NegativeZero)
	}
	if f.Op == stmt.ExprAggregate {
		if f.Kind == expr.ErrOverflow {
			return "1/1: integer overflow"
		}
		return (&expr.Error{Kind: f.Kind, Op: f.Op, Aggregate: f.Aggregate, Span: stmt.Span{Start: f.Offset, End: f.End}}).Error()
	}
	if f.Kind != nil {
		what = (&expr.Error{Kind: f.Kind, Op: f.Op, Function: f.Function, Span: stmt.Span{Start: f.Offset}}).Error()
	}
	switch {
	case f.Leaf:
		return fmt.Sprintf("%v: a literal or an argument (at offset %v), before anything is computed", f.Kind, f.Offset)
	case f.Constant:
		return what + ", before any row"
	case f.InWhere:
		return fmt.Sprintf("%v, in the WHERE of the row of the key %v, after %v changed rows", what, f.Row, f.Changed)
	}
	return fmt.Sprintf("%v, in the change of the row of the key %v, after %v changed rows", what, f.Row, f.Changed)
}

// WriteWalk of an update or a delete, as [FirstFailure] gives it.
type WriteWalk struct {
	// First failure in the order of the rules, or nil where the statement fails nowhere.
	First *Failure
	// LongRecord reports whether the new record of a row that an update changes before First, or of
	// any row that it changes where First is nil, may be longer than the length limit: its values,
	// each with the most that SQLite's record spends on its type and length, and the most that it
	// spends on the length of the header, are. The length of a record is checked after NOT NULL, and
	// is not modelled exactly, so a too-long record may fail before First.
	LongRecord bool
}

// FirstFailure of the update or the delete s without a subquery, with the arguments args, by s4ql's
// rules of order as the roadmap states them, on the database that query reads, under the length limit
// of limit bytes, or none where it is 0: the first evaluation error, text that is too long, or NOT NULL
// constraint of an update, in that order, or nil where the statement fails on none of them; and
// whether a record may be longer than the limit, which is not modelled exactly.
// query runs a select with its arguments, without the length limit, and gives its rows, each as its
// values joined by a comma, an integer as its digits and NULL as null, or SQLite's error.
//
// The order is this. First a literal or an argument that is longer than the limit, before anything
// is computed; which of several comes first is not modelled, as SQLite's message names none. Then
// each expression without a column, once, those of SET and then those of
// the WHERE, in the order of the text. Then the rows that the access a reads, forward, in the order of
// its key: the key of its index, followed by the primary key, or the primary key. On each row the
// conditions of the WHERE, in the order of the text, each of its two sides in the order of the text
// and then the comparison, up to the first that is not true. A delete evaluates the WHERE of every
// row first. An update changes its rows in one pass, where it sets no column of the primary key or
// of the index that a reads by, has no RETURNING, and a is not TwoPass: each row that the WHERE
// holds for in the order of the key of the access, before the WHERE of the next row. Otherwise it
// evaluates the WHERE of every row first, and then changes the rows that it holds for in the order of the primary key. To change
// a row, it computes the values of SET in the order of the text, and then checks NOT NULL of the
// columns that it sets, in the order of the table, where a value of SET has a column; where none has,
// a value of SET that is NULL for a column that does not take NULL fails on the first row that the
// WHERE holds for. Then it checks each column of type REAL that it sets for -0.0, in the order of the table. Within an expression, each operator computes its left operand, then its right
// operand, then itself.
//
// An operator fails on a row where SQLite's result of it alone, on its operands, shows the quirk that
// s4ql refuses: a real from two integers, an overflow; a division by an integer or a real 0, a division
// by zero; and NULL or an infinity from two operands that are not NULL otherwise, a real result that
// is not finite. A concatenation and a call with a column fail where SQLite would allocate more than
// the limit for their result, in bytes: a concatenation the length of its result, `lower` that and
// one byte more, and `hex` twice the length of its argument and one byte more; one without a column
// fails so too, as a step of the expressions without a column, before any row, where it is one or
// stands alone, and as a step of its expression on each row, where it is a part of an expression
// with a column. Neither the length of a record nor the uniqueness of a new key is modelled: a row that an update changes may fail them after its
// values are computed, as [WriteWalk.LongRecord] and [Failure.Changed] let a caller judge. A statement
// whose query SQLite fails gives SQLite's error.
//
// Without an access, a nil a, it gives the failure of an expression without a column, which comes
// whatever the access, or [ErrNoAccess] where none fails.
//
// The walk is of a statement that s4ql refuses nothing of. A refusal, as [ArithmeticRefusals] gives
// them, comes before anything is computed or read, so where one is due no failure of the walk comes.
func FirstFailure(a *WriteAccess, s stmt.Statement, args []any, limit int, query func(src string, args []any) ([]string, error)) (WriteWalk, error) {
	var table stmt.Name
	var where []stmt.Condition
	var set []stmt.Assignment
	update, returning := false, false
	switch s := s.(type) {
	case *stmt.Update:
		if s.Subqueries != nil {
			return WriteWalk{}, errors.New("an update with a subquery")
		}
		table, where, set, update, returning = s.Table, s.Where, s.Set, true, s.Returning.Present()
	case *stmt.Delete:
		if s.Subqueries != nil {
			return WriteWalk{}, errors.New("a delete with a subquery")
		}
		table, where = s.Table, s.Where
	default:
		return WriteWalk{}, fmt.Errorf("a statement of type %T, which is no update or delete", s)
	}
	w := walk{limit: limit}
	var out WriteWalk
	var err error
	if out.First, err = w.leaves(set, where, args, query); out.First != nil || err != nil {
		return out, err
	}
	if out.First, err = w.constants(set, where, args, query); out.First != nil || err != nil {
		return out, err
	}
	if a == nil {
		return out, ErrNoAccess
	}
	if a.Access.None {
		return out, nil
	}
	out.First, out.LongRecord, err = w.rows(a, table, where, set, update, returning, args, query)
	return out, err
}

// ConstantFailure of the select, the update, or the delete s, with the arguments args, by s4ql's rules
// of order, under the length limit of limit bytes, or none where it is 0: the first failure among its
// own expressions without a column, those of SET and then those of the WHERE, in the order of the
// text, which are computed once, before the access, before any row, and before any subquery, as
// [FirstFailure] computes them; or nil where none fails. For an IN or NOT IN condition in WHERE, each
// constant text or blob element (literal, parameter, or constant expression) is also checked against
// the 1-column record length limit of [expr.InRecordLength]. s may be a subquery of a statement, whose
// parameters are numbered with those of the statement, and whose constants the statement computes
// with it. A bare literal or argument longer than limit outside IN is not measured here, and the
// constants of a subquery of s are not among them. query is that of [FirstFailure].
func ConstantFailure(s stmt.Statement, args []any, limit int, query func(src string, args []any) ([]string, error)) (*Failure, error) {
	var where []stmt.Condition
	var set []stmt.Assignment
	switch s := s.(type) {
	case *stmt.Select:
		where = s.Where
	case *stmt.Update:
		where, set = s.Where, s.Set
	case *stmt.Delete:
		where = s.Where
	default:
		return nil, fmt.Errorf("a statement of type %T, which is no select, update, or delete", s)
	}
	w := walk{limit: limit}
	return w.constants(set, where, args, query)
}

// UpsertPartsFailure of the upsert s, with the arguments args, by s4ql's rules of order, under the
// length limit of limit bytes, or none where it is 0: the first failure among the parts without a
// column, of the table or of excluded, of the SET and of the WHERE of its DO UPDATE, in the order of the
// text, each whole expression without a column and each largest operator or call without a column of
// an expression with one, followed by the 1-column record length checks ([expr.InRecordLength]) on
// constant elements of IN or NOT IN conditions in the WHERE, all computed before the insert, whether
// or not a row has the key; or nil where none fails, or s has no DO UPDATE. A bare literal or
// argument longer than limit outside IN is not measured here. query is that of [FirstFailure].
func UpsertPartsFailure(s *stmt.Insert, args []any, limit int, query func(src string, args []any) ([]string, error)) (*Failure, error) {
	w := walk{limit: limit}
	return w.computedOnce(s.Conflict.Set, s.Conflict.Where, true, args, query)
}

// rows walks the rows of the access a of the update or the delete of the table, with the conditions
// where, the assignments set, and the arguments args, as [FirstFailure] says, after the expressions
// without a column, and gives the first failure, or nil, and whether a row that it changes before it,
// or any where none fails, may have a record longer than the limit, as [WriteWalk.LongRecord] says.
func (w *walk) rows(a *WriteAccess, table stmt.Name, where []stmt.Condition, set []stmt.Assignment, update, returning bool, args []any,
	query func(string, []any) ([]string, error)) (*Failure, bool, error) {

	key := KeyOf(a.Columns)
	if key == nil {
		return nil, false, errors.New("a table without a primary key")
	}
	read, ok := AccessKey(a.Columns, a.Indexes, a.Access)
	if !ok {
		return nil, false, fmt.Errorf("an access by the index %v, which the table does not have", a.Access.Index)
	}
	positions := make([]int, len(set))
	perRow := false
	for i, as := range set {
		positions[i] = slices.IndexFunc(a.Columns, func(c TableColumn) bool { return stmt.Name{Value: c.Name}.Fold() == as.Column.Fold() })
		if positions[i] < 0 {
			return nil, false, fmt.Errorf("an assignment of the column %v, which the table does not have", as.Column.Value)
		}
		perRow = perRow || as.Value.Expression.PerRow()
	}
	// An update that calls randomblob in its WHERE, also in an element of IN, checks NOT NULL on each
	// row that it changes, as one with a value computed for each row does.
	perRow = perRow || slices.ContainsFunc(where, func(c stmt.Condition) bool {
		return c.Expression.Random() || c.Value.Expression.Random() || slices.ContainsFunc(c.List, func(e stmt.Term) bool { return e.Expression.Random() })
	})
	onePass := update && !returning && !a.TwoPass && !slices.ContainsFunc(positions, func(p int) bool {
		return slices.ContainsFunc(read, func(c IndexKeyColumn) bool { return c.Position == p })
	})
	change, _ := AccessKey(a.Columns, nil, Access{})
	if onePass {
		change = read
	}
	// A value of SET without a column, which is NULL, for a column that does not take NULL, where no
	// value has a column, fails on the first row that the WHERE holds for.
	nullFor := ""
	if update && !perRow {
		for p, c := range a.Columns {
			i := slices.Index(positions, p)
			if i < 0 || c.Nullable && !c.PrimaryKey {
				continue
			}
			text, bound := TermText(set[i].Value, nil, args)
			rows, err := query("select ("+text+") is null", bound)
			if err != nil {
				return nil, false, err
			}
			if len(rows) == 1 && rows[0] == "1" {
				nullFor = c.Name
				break
			}
		}
	}

	conditions, conditionArgs := w.where(where, args)
	changes, changeArgs := "null", []any(nil)
	if update {
		changes, changeArgs = w.set(a.Columns, set, positions, perRow, args)
	}
	rangeText, rangeArgs := whereText(a.Range, nil, args)
	order := func(key []IndexKeyColumn) string {
		var by []string
		for _, c := range key {
			term := Quote(a.Columns[c.Position].Name)
			if c.Descending {
				term += " desc"
			}
			by = append(by, term)
		}
		return strings.Join(by, ", ")
	}
	// Two queries, neither of which puts a whole row in a record, which could be longer than the
	// length limit: the WHERE of each row in the order of the access, and the change of each row that
	// it holds for in the order of the change.
	// The key of a row is the texts of its columns.
	name, primary := Quote(table.Value), quotedList(KeyNames(a.Columns))
	type row struct {
		read          int
		where, change int // 0 for NULL
		matched       bool
		long          bool
		key           string
	}
	parse := func(text string) (int, string, error) {
		code, key, ok := strings.Cut(text, ",")
		if !ok {
			return 0, "", fmt.Errorf("a row %q of the walk", text)
		}
		if code == "null" {
			return 0, key, nil
		}
		n, err := strconv.Atoi(code)
		if err != nil {
			return 0, "", fmt.Errorf("a row %q of the walk: %w", text, err)
		}
		return n, key, nil
	}
	rows, err := query("select "+conditions+", "+primary+" from "+name+rangeText+" order by "+order(read), slices.Concat(conditionArgs, rangeArgs))
	if err != nil {
		return nil, false, err
	}
	var walked []row
	byKey := map[string]int{}
	for i, text := range rows {
		code, k, err := parse(text)
		if err != nil {
			return nil, false, err
		}
		byKey[k] = i
		walked = append(walked, row{read: i, where: code, matched: strings.HasPrefix(text, "0,"), key: k})
	}
	// The rows that the WHERE holds for, in the order of the change, with the code of their change and
	// whether their new record may be longer than the limit.
	var changing []row
	if update {
		record, recordArgs := w.record(a.Columns, set, positions, args)
		rows, err := query("select case when "+conditions+" = 0 then "+changes+" end, case when "+conditions+" = 0 then "+record+" end, "+primary+
			" from "+name+rangeText+" order by "+order(change), slices.Concat(conditionArgs, changeArgs, conditionArgs, recordArgs, rangeArgs))
		if err != nil {
			return nil, false, err
		}
		for _, text := range rows {
			code, rest, err := parse(text)
			if err != nil {
				return nil, false, err
			}
			long, k, ok := strings.Cut(rest, ",")
			if !ok {
				return nil, false, fmt.Errorf("a row %q of the walk", text)
			}
			i, ok := byKey[k]
			if !ok {
				return nil, false, fmt.Errorf("a row of the key %v in the order of the change and not in the order of the access", k)
			}
			if walked[i].matched {
				r := walked[i]
				r.change, r.long = code, long == "1"
				changing = append(changing, r)
			}
		}
	}
	// The first row, in the order of the access, whose WHERE fails or, with nullFor, holds.
	var first *row
	for i, r := range walked {
		if r.where > 0 || nullFor != "" && r.matched {
			first = &walked[i]
			break
		}
	}
	whereFailure := func(changed int) *Failure {
		if first == nil {
			return nil
		}
		if first.matched {
			return &Failure{NotNull: nullFor, Row: first.key, Changed: changed}
		}
		f := w.failure(first.where)
		f.Row, f.InWhere, f.Changed = first.key, true, changed
		return &f
	}
	if !onePass || nullFor != "" {
		if f := whereFailure(0); f != nil {
			return f, false, nil
		}
	}
	changed, long := 0, false
	for _, r := range changing {
		if first != nil && r.read >= first.read {
			continue
		}
		if r.change > 0 {
			f := w.failure(r.change)
			f.Row, f.Changed = r.key, changed
			return &f, long, nil
		}
		changed++
		long = long || r.long
	}
	return whereFailure(changed), long, nil
}

// absoluteCode is the code of a step of a [walk] that is abs of the smallest integer, which is none of
// [EvaluationKinds].
const absoluteCode = 7

// jsonCode is the code of the first of [JSONKinds], and that of each of the others is one more than that before.
const jsonCode = 8

// malformedCode is the code of a document that is no JSON, for which SQLite fails too.
const malformedCode = 15

// stepCodes is the number of codes that a step of a [walk] has.
const stepCodes = 16

// kindCode is the code of the kind, from 1.
func kindCode(kind error) int {
	if i := slices.Index(EvaluationKinds, kind); i >= 0 {
		return i + 1
	}
	if kind == expr.ErrJSONMalformed {
		return malformedCode
	}
	return jsonCode + slices.Index(JSONKinds, kind)
}

// codeKind is the kind of the code, one that [kindCode] gives, or [absoluteCode].
func codeKind(code int) error {
	switch {
	case code == absoluteCode:
		return expr.ErrAbsolute
	case code == malformedCode:
		return expr.ErrJSONMalformed
	case code >= jsonCode:
		return JSONKinds[code-jsonCode]
	}
	return EvaluationKinds[code-1]
}

// ErrNoAccess is the error of [FirstFailure] for a statement without an access whose expressions
// without a column do not fail.
var ErrNoAccess = errors.New("no access to walk the rows by")

// walk of [FirstFailure], under the length limit of limit bytes, or none where it is 0: the steps of
// its queries, each an operator, or a check of NOT NULL or of -0.0 of a column, which a query gives as [stepCodes]
// times its number from 1, plus the [kindCode] of the kind of its quirk, as [walk.quirkCode] gives it, 0 for a text that is too long or for such a check, and [absoluteCode].
type walk struct {
	limit int
	steps []walkStep
}

type walkStep struct {
	op                    stmt.Expression
	notNull, negativeZero string
}

// failure of the code of a step that a query of the walk gave.
func (w *walk) failure(code int) Failure {
	s := w.steps[code/stepCodes-1]
	switch {
	case s.notNull != "":
		return Failure{NotNull: s.notNull}
	case s.negativeZero != "":
		return Failure{NegativeZero: s.negativeZero}
	case code%stepCodes == 0:
		return Failure{Kind: expr.ErrTooLong, Op: s.op.Kind, Function: s.op.Function, Offset: s.op.Span.Start}
	}
	return Failure{Kind: codeKind(code % stepCodes), Op: s.op.Kind, Function: s.op.Function, Offset: s.op.Span.Start}
}

// operators adds a step for each operator of the expression e that may fail, in the order in which
// it is computed, to a CASE of the walk, as its text and arguments: a WHEN for each, which gives the
// code of its step where SQLite's result shows its quirk. For [stmt.ExprIn], it walks the tested
// operand first and then each element's operators followed immediately by the 1-column record length
// check of [expr.InRecordLength] on that element, matching [expr.Bound.Eval]. When intoAgg is false,
// [stmt.ExprAggregate] nodes are treated as finalized aggregate values and their arguments are not
// walked.
func (w *walk) operators(e stmt.Expression, args []any, text *strings.Builder, bound *[]any, intoAgg bool) {
	if e.Chooses() || e.Kind == stmt.ExprAnd {
		w.lazyOperators(e, args, text, bound, intoAgg)
		return
	}
	if len(e.Operands) == 0 || !intoAgg && e.Kind == stmt.ExprAggregate {
		return
	}
	if e.Kind == stmt.ExprIn {
		w.operators(e.Operands[0], args, text, bound, intoAgg)
		for _, o := range e.Operands[1:] {
			w.operators(o, args, text, bound, intoAgg)
			if w.limit > 0 {
				exprText, exprArgs := ExpressionText(o, args)
				w.addInRecord(exprText, exprArgs, e.Span, text, bound)
			}
		}
		return
	}
	for _, o := range e.Operands {
		w.operators(o, args, text, bound, intoAgg)
	}
	code, codeArgs := w.quirkCode(e, args)
	if code == "" {
		return
	}
	w.steps = append(w.steps, walkStep{op: e})
	step := fmt.Sprintf("(%v + %v)", stepCodes*len(w.steps), code)
	text.WriteString(" when " + step + " is not null then " + step)
	*bound = slices.Concat(*bound, codeArgs, codeArgs)
}

// addInRecord appends a WHEN step checking whether the text or blob expression exprText exceeds
// w.limit in SQLite's 1-column ephemeral index record format ([expr.InRecordLength]).
func (w *walk) addInRecord(exprText string, exprArgs []any, span stmt.Span, text *strings.Builder, bound *[]any) {
	pred, predArgs := w.inElementTooLong(exprText, exprArgs)
	w.steps = append(w.steps, walkStep{op: stmt.Expression{Kind: stmt.ExprIn, Span: span}})
	fmt.Fprintf(text, " when %v then %v", pred, stepCodes*len(w.steps))
	*bound = append(*bound, predArgs...)
}

// constants computes each expression without a column of the assignments set and of the conditions
// where, with the arguments args, in the order of [FirstFailure], in one query, and gives the first
// failure among them, or nil.
func (w *walk) constants(set []stmt.Assignment, where []stmt.Condition, args []any, query func(string, []any) ([]string, error)) (*Failure, error) {
	return w.computedOnce(set, where, false, args, query)
}

// computedOnce is [walk.constants], and, if parts, also takes each largest operator or call without a
// column of an expression with one, in the order in which it is computed, as DO UPDATE computes them. Of
// conditions joined by AND, which are no part of their own, that is the first alone.
func (w *walk) computedOnce(set []stmt.Assignment, where []stmt.Condition, parts bool, args []any, query func(string, []any) ([]string, error)) (*Failure, error) {
	var text strings.Builder
	var bound []any
	var add func(e stmt.Expression)
	add = func(e stmt.Expression) {
		switch {
		case !e.Present():
		case !e.PerRow() && e.Kind != stmt.ExprAnd:
			w.operators(e, args, &text, &bound, true)
		case parts:
			for _, o := range e.Operands[:e.Always()] {
				add(o)
			}
		}
	}
	addInElement := func(e stmt.Term) {
		if w.limit <= 0 {
			return
		}
		var exprText string
		var exprArgs []any
		switch {
		case e.Expression.Present():
			if e.Expression.PerRow() {
				return
			}
			exprText, exprArgs = ExpressionText(e.Expression, args)
		default:
			exprText, exprArgs = TermText(e, nil, args)
		}
		w.addInRecord(exprText, exprArgs, e.Span, &text, &bound)
	}
	for _, a := range set {
		add(a.Value.Expression)
	}
	if parts {
		for _, c := range where {
			for _, side := range sidesOf(c) {
				add(side)
			}
		}
		for _, c := range where {
			if isIn(c) {
				for _, e := range c.List {
					addInElement(e)
				}
			}
		}
	} else {
		for _, c := range where {
			if isIn(c) {
				add(c.Expression)
				for _, e := range c.List {
					add(e.Expression)
					addInElement(e)
				}
				continue
			}
			for _, side := range sidesOf(c) {
				add(side)
			}
		}
	}
	return w.first(text.String(), bound, query)
}

// first failure of the steps of the walk, whose WHENs text holds, with the arguments bound, in one
// query: nil where none fails, or there is no step.
func (w *walk) first(text string, bound []any, query func(string, []any) ([]string, error)) (*Failure, error) {
	if text == "" {
		return nil, nil
	}
	rows, err := query("select case"+text+" end", bound)
	if err != nil {
		return nil, err
	}
	if len(rows) != 1 || rows[0] == "null" {
		return nil, nil
	}
	code, err := strconv.Atoi(rows[0])
	if err != nil {
		return nil, fmt.Errorf("a value %q of the walk: %w", rows[0], err)
	}
	f := w.failure(code)
	f.Constant = true
	return &f, nil
}

// ExpressionFailure of the expression e without a column, with the arguments args, by s4ql's rules of
// order, under the length limit of limit bytes, or none where it is 0: the first failure of its
// operators, in the order in which they are computed, as [ConstantFailure] finds it for an expression
// without a column, or nil where none fails. It takes an expression that calls randomblob too, whose
// bytes are new at each call, since the walk reads the length of a blob of randomblob and never its
// bytes, and gives the failure of one computation of e, such as that of a DEFAULT. A literal or an
// argument that is too long is not measured. query is that of [FirstFailure].
func ExpressionFailure(e stmt.Expression, args []any, limit int, query func(src string, args []any) ([]string, error)) (*Failure, error) {
	if e.HasColumn() {
		return nil, errors.New("an expression with a column")
	}
	w := walk{limit: limit}
	var text strings.Builder
	var bound []any
	w.operators(e, args, &text, &bound, true)
	return w.first(text.String(), bound, query)
}

// where gives a CASE of the conditions where, with the arguments args, for a row: the code of the
// step of the first operator with a column (or per-row IN / NOT IN element whose 1-column record
// exceeds the limit) that fails, as [walk] says, in the order of [FirstFailure]; NULL where a
// condition is not true before any fails; and 0 where every condition holds.
func (w *walk) where(where []stmt.Condition, args []any) (string, []any) {
	var text strings.Builder
	var bound []any
	for _, c := range where {
		if isIn(c) {
			if c.Expression.PerRow() {
				w.operators(c.Expression, args, &text, &bound, true)
			}
			for _, e := range c.List {
				if e.Expression.PerRow() {
					w.operators(e.Expression, args, &text, &bound, true)
					if w.limit > 0 {
						exprText, exprArgs := ExpressionText(e.Expression, args)
						w.addInRecord(exprText, exprArgs, e.Span, &text, &bound)
					}
				}
			}
		} else {
			for _, side := range sidesOf(c) {
				if side.PerRow() {
					w.operators(side, args, &text, &bound, true)
				}
			}
		}
		condition, conditionArgs := whereText([]stmt.Condition{c}, nil, args)
		text.WriteString(" when (" + strings.TrimPrefix(condition, " where ") + ") is not 1 then null")
		bound = append(bound, conditionArgs...)
	}
	if text.Len() == 0 {
		return "0", nil
	}
	return "case" + text.String() + " else 0 end", bound
}

// set gives a CASE of the assignments set of an update of the table of the columns, whose primary
// key is the column at the position key, with the arguments args, for a row that it changes: the
// code of the step of the first operator with a column that fails, and then, if perRow, of the first
// column that it sets, at its position of positions, in the order of the table, that gets NULL and
// does not take it, as [walk] says; or NULL.
func (w *walk) set(columns []TableColumn, set []stmt.Assignment, positions []int, perRow bool, args []any) (string, []any) {
	var text strings.Builder
	var bound []any
	for _, a := range set {
		if a.Value.Expression.PerRow() {
			w.operators(a.Value.Expression, args, &text, &bound, true)
		}
	}
	for p, c := range columns {
		i := slices.Index(positions, p)
		if !perRow || i < 0 || c.Nullable && !c.PrimaryKey {
			continue
		}
		value, valueArgs := TermText(set[i].Value, nil, args)
		w.steps = append(w.steps, walkStep{notNull: c.Name})
		fmt.Fprintf(&text, " when (%v) is null then %v", value, stepCodes*len(w.steps))
		bound = append(bound, valueArgs...)
	}
	for p, c := range columns {
		i := slices.Index(positions, p)
		if i < 0 || !strings.EqualFold(c.Type, "REAL") {
			continue
		}
		value, valueArgs := TermText(set[i].Value, nil, args)
		w.steps = append(w.steps, walkStep{negativeZero: c.Name})
		fmt.Fprintf(&text, " when typeof(%[1]v) = 'real' and (%[1]v) = 0.0 and atan2(0.0, %[1]v) > 0.0 then %[2]v", value, stepCodes*len(w.steps))
		bound = slices.Concat(bound, valueArgs, valueArgs, valueArgs)
	}
	if text.Len() == 0 {
		return "null", nil
	}
	return "case" + text.String() + " end", bound
}

// sidesOf the condition c: the expressions of its two sides, in the order of the text, each the zero
// Expression where the side is a column, a literal, or a parameter; for IN or NOT IN of a list, the
// side that it tests and then each element, which the rule computes for a row that reaches IN, every
// one of them.
func sidesOf(c stmt.Condition) []stmt.Expression {
	if isIn(c) {
		sides := []stmt.Expression{c.Expression}
		for _, e := range c.List {
			sides = append(sides, e.Expression)
		}
		return sides
	}
	if c.ValueFirst {
		return []stmt.Expression{c.Value.Expression, c.Expression}
	}
	return []stmt.Expression{c.Expression, c.Value.Expression}
}

// quirkCode of the operator n, with the arguments args: an expression that SQLite gives 1, 2, or 3
// for, the number from 1 of the kind of [EvaluationKinds], where its result of n alone, on its
// operands, shows the quirk that s4ql refuses with that kind, and NULL otherwise, as [FirstFailure]
// says, and the arguments of its parameters. For a concatenation and a call, it gives 0 where the
// value is longer than the limit, as [walk.tooLong] says, and NULL otherwise; and "" where the walk
// has no limit, and for a comparison, a test for NULL, an aggregate, and IN (whose elements
// [walk.operators] checks one by one). randomblob gives 4, of [expr.ErrRandomLength], where its
// length is NULL or below 1, before it gives 0 for a length above the limit, as the evaluator checks
// them.
func (w *walk) quirkCode(n stmt.Expression, args []any) (string, []any) {
	if n.Kind == stmt.ExprCompare || n.Kind == stmt.ExprIsNull || n.Kind == stmt.ExprIn || n.Kind == stmt.ExprAggregate {
		return "", nil
	}
	if n.Kind == stmt.ExprCall && n.Function == stmt.FuncRandomblob {
		length, lengthArgs := ExpressionText(n.Operands[0], args)
		text, bound := "case when ("+length+") is null or ("+length+") < 1 then 4", slices.Concat(lengthArgs, lengthArgs)
		if long, longArgs := w.tooLong(n, args); long != "" {
			text, bound = text+" when "+long+" then 0", slices.Concat(bound, longArgs)
		}
		return text + " end", bound
	}
	if n.Function == stmt.FuncAbs {
		text, bound := ExpressionText(n.Operands[0], args)
		return fmt.Sprintf("case when typeof(%[1]v) = 'integer' and %[1]v < -9223372036854775807 then %[2]v end", text, absoluteCode), slices.Concat(bound, bound)
	}
	if n.Kind == stmt.ExprCall {
		if quirks := functionQuirks(n, args); quirks != nil {
			text, bound := "case", []any(nil)
			for _, q := range quirks {
				text, bound = text+fmt.Sprintf(" when (%v) then %v", q.condition, kindCode(q.kind)), slices.Concat(bound, q.bound)
			}
			if long, longArgs := w.tooLong(n, args); long != "" {
				text, bound = text+" when "+long+" then 0", slices.Concat(bound, longArgs)
			}
			return text + " end", bound
		}
	}
	if n.Kind == stmt.ExprConcat || n.Kind == stmt.ExprCall {
		long, longArgs := w.tooLong(n, args)
		if long == "" {
			return "", nil
		}
		return "case when " + long + " then 0 end", longArgs
	}
	left, leftArgs := ExpressionText(n.Operands[0], args)
	if n.Kind == stmt.ExprNegate {
		return "case when typeof(" + left + ") = 'integer' and typeof(-(" + left + ")) = 'real' then 1 end", slices.Concat(leftArgs, leftArgs)
	}
	right, rightArgs := ExpressionText(n.Operands[1], args)
	value := "(" + left + " " + n.Kind.String() + " " + right + ")"
	valueArgs := slices.Concat(leftArgs, rightArgs)
	text := "case when " + left + " is null or " + right + " is null then null"
	bound := slices.Concat(leftArgs, rightArgs)
	if n.Kind == stmt.ExprDivide {
		text += " when " + right + " = 0 then 2"
		bound = slices.Concat(bound, rightArgs)
	}
	text += " when typeof(" + left + ") = 'integer' and typeof(" + right + ") = 'integer' and typeof(" + value + ") = 'real' then 1" +
		" when " + value + " is null or " + value + " in (9e999, -9e999) then 3 end"
	return text, slices.Concat(bound, leftArgs, rightArgs, valueArgs, valueArgs, valueArgs)
}

// tooLong of the node n, with the arguments args: an expression that SQLite gives 1 for where the
// text or the blob of n is longer than the limit of the walk, in bytes, and 0 or NULL otherwise, and
// the arguments of its parameters; or "" where the walk has no limit, or where n is no concatenation,
// call, literal, or parameter. A concatenation is too long where its result is longer than the limit,
// `randomblob` where its length is, `lower` where its argument is not shorter than it, `hex` where
// twice its argument is not, and
// `strftime` where its text, at the time of the statement that judges it, is not, as SQLite
// allocates a byte more for each; a literal and a parameter where the value is longer.
func (w *walk) tooLong(n stmt.Expression, args []any) (string, []any) {
	if w.limit <= 0 {
		return "", nil
	}
	bytes := func(e stmt.Expression) (string, []any) {
		text, bound := ExpressionText(e, args)
		return "length(cast((" + text + ") as blob))", bound
	}
	limit := fmt.Sprint(w.limit)
	switch n.Kind {
	case stmt.ExprConcat:
		left, leftArgs := bytes(n.Operands[0])
		right, rightArgs := bytes(n.Operands[1])
		return left + " + " + right + " > " + limit, slices.Concat(leftArgs, rightArgs)
	case stmt.ExprCall:
		if n.Function.Current() {
			// The value is a number or a text of at most 20 bytes, and SQLite's lowest length limit is 30.
			return "", nil
		}
		if n.Function.Computes() || n.Function == stmt.FuncMin || n.Function == stmt.FuncMax {
			return functionTooLong(n, limit, args)
		}
		if n.Function == stmt.FuncRandomblob {
			// SQLite asks for the bytes of the blob alone.
			length, lengthArgs := ExpressionText(n.Operands[0], args)
			return "(" + length + ") > " + limit, lengthArgs
		}
		if n.Function == stmt.FuncStrftime {
			// The length of strftime's text depends on its format and its time, which SQLite has
			// for the statement that judges it.
			text, textArgs := bytes(n)
			return text + " + 1 > " + limit, textArgs
		}
		arg, argArgs := bytes(n.Operands[0])
		if n.Function == stmt.FuncHex {
			return "2 * " + arg + " + 1 > " + limit, argArgs
		}
		return arg + " + 1 > " + limit, argArgs
	case stmt.ExprValue, stmt.ExprParameter:
		text, bound := ExpressionText(n, args)
		return "typeof((" + text + ")) in ('text', 'blob') and length(cast((" + text + ") as blob)) > " + limit, slices.Concat(bound, bound)
	}
	return "", nil
}

// inElementTooLong gives a SQLite predicate that is true when the text or blob expression exprText
// exceeds w.limit in SQLite's 1-column ephemeral index record format, as [expr.InRecordLength]
// measures it.
func (w *walk) inElementTooLong(exprText string, exprArgs []any) (string, []any) {
	maxPayload := func(text bool) int {
		m := w.limit
		for m >= 0 && expr.InRecordLength(m, text) > w.limit {
			m--
		}
		return m
	}
	maxText, maxBlob := fmt.Sprint(maxPayload(true)), fmt.Sprint(maxPayload(false))
	pred := "(length(cast((" + exprText + ") as blob)) > case typeof((" + exprText + ")) when 'text' then " + maxText + " when 'blob' then " + maxBlob + " end)"
	return pred, slices.Concat(exprArgs, exprArgs)
}

// leaves gives the failure of the first literal or argument of the assignments set and of the
// conditions where, in the order of the text, with the arguments args, that is a text or a blob
// longer than the limit of the walk, as [walk.tooLong] measures it, or nil, as [FirstFailure] says.
func (w *walk) leaves(set []stmt.Assignment, where []stmt.Condition, args []any, query func(string, []any) ([]string, error)) (*Failure, error) {
	if w.limit <= 0 {
		return nil, nil
	}
	var text strings.Builder
	var bound []any
	var found []Failure
	var add func(e stmt.Expression)
	add = func(e stmt.Expression) {
		if e.Kind != stmt.ExprValue && e.Kind != stmt.ExprParameter {
			for _, o := range e.Operands {
				add(o)
			}
			return
		}
		if long, longArgs := w.tooLong(e, args); long != "" {
			found = append(found, Failure{Kind: expr.ErrTooLong, Op: e.Kind, Offset: e.Span.Start, Constant: true, Leaf: true})
			fmt.Fprintf(&text, " when %v then %v", long, len(found))
			bound = append(bound, longArgs...)
		}
	}
	term := func(t stmt.Term) {
		switch {
		case t.Expression.Present():
			add(t.Expression)
		case t.Value != nil || t.Parameter > 0:
			e := stmt.Expression{Kind: stmt.ExprValue, Value: t.Value, Span: t.Span}
			if t.Parameter > 0 {
				e = stmt.Expression{Kind: stmt.ExprParameter, Parameter: t.Parameter, Span: t.Span}
			}
			add(e)
		}
	}
	for _, a := range set {
		term(a.Value)
	}
	for _, c := range where {
		if c.ValueFirst {
			term(c.Value)
			add(c.Expression)
		} else {
			add(c.Expression)
			term(c.Value)
			for _, e := range c.List {
				term(e)
			}
		}
	}
	if text.Len() == 0 {
		return nil, nil
	}
	rows, err := query("select case"+text.String()+" else 0 end", bound)
	if err != nil {
		return nil, err
	}
	if len(rows) != 1 || rows[0] == "0" {
		return nil, nil
	}
	i, err := strconv.Atoi(rows[0])
	if err != nil {
		return nil, fmt.Errorf("a value %q of the walk: %w", rows[0], err)
	}
	return &found[i-1], nil
}

// record gives an expression that SQLite gives 1 for where the new record of a row that the
// assignments set change, of the table of the columns, at their positions of positions, with the
// arguments args, may be longer than the limit of the walk, and 0 otherwise, as
// [WriteWalk.LongRecord] says, and the arguments of its parameters.
func (w *walk) record(columns []TableColumn, set []stmt.Assignment, positions []int, args []any) (string, []any) {
	if w.limit <= 0 {
		return "0", nil
	}
	// SQLite's record spends at most 9 bytes on the length of its header, and at most 9 on the type
	// and the length of each value, beside the value itself: at most 8 bytes for a number.
	var parts []string
	var bound []any
	for p, c := range columns {
		value, valueArgs := Quote(c.Name), []any(nil)
		if i := slices.Index(positions, p); i >= 0 {
			value, valueArgs = TermText(set[i].Value, nil, args)
		}
		parts = append(parts, fmt.Sprintf("case typeof(%v) when 'null' then 9 when 'integer' then 17 when 'real' then 17 else 9 + length(cast((%v) as blob)) end", value, value))
		bound = slices.Concat(bound, valueArgs, valueArgs)
	}
	return fmt.Sprintf("(9 + %v > %v)", strings.Join(parts, " + "), w.limit), bound
}

// ErrSubqueryRows is the kind of s4ql's evaluation error of a scalar subquery that finds a second
// row, as [EvaluationOf] reads it from its message: an error of the engine, which is no
// [expr.Error], since it is at a subquery and at no operator.
var ErrSubqueryRows = errors.New("s4ql: subquery used as a value gave more than one row")

// evaluationPattern of the message of an evaluation error, as [expr.Error] writes it, or of the
// error of a subquery that finds a second row.
var evaluationPattern = regexp.MustCompile(`^s4ql: (?:(integer overflow|division by zero|real result that is not finite|length of randomblob that is NULL or below 1|text that is not valid UTF-8 or has the character NUL) in ([-+*/]|randomblob|cast|char|sum|avg|total)|(subquery used as a value gave more than one row)) \(at offset (\d+)\)$`)

// EvaluationOf the message of an evaluation error, as [expr.Error] writes it, such as "s4ql: integer
// overflow in + (at offset 17)": the error with its kind, of [EvaluationKinds] or [JSONKinds], its operator, and
// the start of the span of the node of its operator, which the message gives, and true; or nil and
// false for another message. A - is a subtraction or a negation, which the message does not tell
// apart, and is given as [stmt.ExprSubtract]. The message of a subquery that finds a second row,
// such as "s4ql: subquery used as a value gave more than one row (at offset 84)", gives the kind
// [ErrSubqueryRows], no operator, and the offset of the subquery's opening parenthesis.
func EvaluationOf(message string) (*expr.Error, bool) {
	if e, ok := jsonErrorOf(message); ok {
		return e, true
	}
	m := evaluationPattern.FindStringSubmatch(message)
	if m == nil {
		return nil, false
	}
	offset, err := strconv.Atoi(m[4])
	if m[3] != "" {
		return &expr.Error{Kind: ErrSubqueryRows, Span: stmt.Span{Start: offset}}, err == nil
	}
	e := &expr.Error{Op: map[string]stmt.ExpressionKind{"+": stmt.ExprAdd, "-": stmt.ExprSubtract, "*": stmt.ExprMultiply, "/": stmt.ExprDivide, "randomblob": stmt.ExprCall, "cast": stmt.ExprCall, "char": stmt.ExprCall}[m[2]]}
	if m[2] == "sum" || m[2] == "avg" || m[2] == "total" {
		if m[1] != "real result that is not finite" {
			return nil, false
		}
		e.Op = stmt.ExprAggregate
		e.Aggregate = map[string]stmt.Aggregate{"sum": stmt.AggSum, "avg": stmt.AggAvg, "total": stmt.AggTotal}[m[2]]
	}
	if m[2] == "randomblob" {
		e.Function = stmt.FuncRandomblob
	}
	for _, k := range EvaluationKinds {
		if strings.HasSuffix(k.Error(), m[1]) {
			e.Kind = k
		}
	}
	switch {
	case m[2] == "char":
		e.Function = stmt.FuncChar
	case m[2] == "cast" && e.Kind == expr.ErrNotFinite:
		e.Function = stmt.FuncCastReal
	case m[2] == "cast":
		e.Function = stmt.FuncCastText
	}
	e.Span.Start = offset
	return e, err == nil && e.Kind != nil
}
