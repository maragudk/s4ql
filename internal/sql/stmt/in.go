package stmt

import (
	"maragu.dev/s4ql/internal/sql/ast"
	"maragu.dev/s4ql/internal/sql/token"
)

// inSubquery reports whether the recognizer reads the select of a subquery.
func (r *recognizer) inSubquery() bool { return r.inner.Present() || r.inBody }

// forEachRow follows what to write in place of a subquery, for one that has a value for each row of the statement
// around it. The pass does not know the columns of a table, so it cannot tell which subquery that is.
const forEachRow = ", or, if it names a column of the statement around it, run it for each row with the values of the row as arguments"

// checkInSelect refuses what no IN of a subquery takes, before the operand of e, with what to write instead.
func (r *recognizer) checkInSelect(e *ast.InSelect) {
	first := "run the subquery as a statement of its own first, and "
	if _, ok := e.X.(*ast.Row); ok {
		if _, ok := e.Select.First.(*ast.Values); ok && len(e.Select.Compounds) == 0 {
			// Named for the row value, as before a list.
			r.unexpected()
		}
		compare := "compare its columns with those of each row, as in (a = ? AND b = ?) OR (a = ? AND b = ?)"
		if e.Not.Present() {
			compare = "compare its columns with those of each row, as in (a <> ? OR b <> ?) AND (a <> ? OR b <> ?)"
		}
		r.reject("row value before IN; " + first + compare)
	}
	switch {
	case r.inSubquery():
		r.nested("IN of a subquery in a subquery; run the inner SELECT as a statement of its own first, and write its values in the list")
	case r.doUpdate:
		r.reject("IN of a subquery" + inUpsert + "and write its values in the list")
	case r.inResult && !r.inHaving:
		r.reject("IN of a subquery as a value; " + first + "write its values in the list" + forEachRow)
	}
	s := e.Select
	if len(s.Compounds) > 0 && s.With == nil {
		r.reject(compoundRefusal(s, e.Not.Present()))
	}
	switch core := s.First.(type) {
	case *ast.Values:
		r.reject("IN of VALUES; write the values in the list, as in x IN (1, 2)")
	case *ast.SimpleSelect:
		if core.From == nil && s.With == nil {
			if core.Where != nil || core.GroupBy != nil || core.Having != nil || core.Limit != nil {
				r.reject("IN of a SELECT without FROM and with WHERE, GROUP BY, HAVING, or LIMIT; decide in the application whether it gives its value, and write the value, if it does, in the list, as in x IN (1)")
			}
			r.reject("IN of a SELECT without FROM; write the value in the list, as in x IN (1)")
		}
	}
}

// compoundRefusal names the compound select s after IN, or NOT IN if not, with what to write instead. x is
// in a union where it is in one of its parts, and that holds for NULL too. For the other operators the
// same rewrite holds only without a NULL.
func compoundRefusal(s *ast.Select, not bool) string {
	last := s.Compounds[len(s.Compounds)-1]
	core, _ := last.Core.(*ast.SimpleSelect)
	union := core != nil && core.OrderBy == nil && core.Limit == nil
	for _, c := range s.Compounds {
		union = union && c.Op.Kind == token.Union
	}
	switch {
	case union && not:
		return "compound SELECT in a subquery of NOT IN; write one NOT IN for each SELECT, joined by AND"
	case union:
		return "compound SELECT in a subquery of IN; write one IN for each SELECT, joined by OR"
	}
	return "compound SELECT in a subquery of IN; run each SELECT as a statement of its own first, combine their rows in the application, and write the values in the list, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments"
}

// inTable refuses e with what to write instead.
func (r *recognizer) inTable(e *ast.InTable) {
	if e.LParen.Present() {
		r.reject("IN of a table-valued function; write its values in the list, as in x IN (?, ?)")
	}
	if r.inSubquery() || r.doUpdate || r.inResult && !r.inHaving {
		// IN of a subquery is refused there too.
		r.reject("IN of a table; run a SELECT of its column as a statement of its own first, and write the values in the list")
	}
	r.reject("IN of a table; write IN (SELECT ... FROM ...) with the column of the table")
}

// inSelect of e, after its operand of the height x: NOT if it has one, IN, and a select in parentheses,
// which [recognizer.selectOf] reads as it reads a statement, but without a subquery of its own. It
// adds the select to the subqueries of the statement, and gives the operator, [OpIn] or [OpNotIn], the
// term that names the select, and the height of the condition as SQLite counts it when it parses, without
// the ON of the select. deep names what is deeper than SQLite's limit there.
func (r *recognizer) inSelect(e *ast.InSelect, x int, deep string) (Operator, Term, int) {
	op := OpIn
	if e.Not.Present() {
		r.take(e.Not)
		op = OpNotIn
	}
	r.take(e.In)
	start := r.take(e.LParen).Offset
	outer := *r
	r.inBody, r.bodyEnd = true, ast.Token{}
	r.qualified, r.hasQualifier = false, false
	r.inResult, r.inHaving, r.inAggWhere, r.whereAggSeen, r.keys = false, false, false, false, nil
	s, height := r.selectOf(e.Select)
	s.Set = true
	r.inBody, r.bodyEnd, r.hasOn = false, outer.bodyEnd, outer.hasOn
	r.qualified, r.hasQualifier = outer.qualified, outer.hasQualifier
	r.inResult, r.inHaving, r.inAggWhere, r.whereAggSeen, r.keys = outer.inResult, outer.inHaving, outer.inAggWhere, outer.whereAggSeen, outer.keys
	total := max(x, height) + 1
	if op == OpNotIn {
		total++
	}
	if total > maxDepth && r.isNext(e.RParen) {
		r.reject(deep)
	}
	r.take(e.RParen)
	r.subqueries = append(r.subqueries, *s)
	r.heights = append(r.heights, max(height, r.whereHeight))
	return op, Term{Subquery: len(r.subqueries), Span: Span{Start: start, End: e.RParen.End()}}, total
}

// checkHavingDepth refuses a subquery of IN in the conditions of a HAVING of the height that SQLite
// counts too deep once it resolves its names, as [recognizer.checkWhereDepth] does for a WHERE.
func (r *recognizer) checkHavingDepth(having []Expression, height int) {
	for _, e := range having {
		if e.Subquery > 0 && height+r.heights[e.Subquery-1] > maxDepth {
			panic(stop{&NotSupportedError{What: "expression deeper than SQLite's limit", Offset: e.Span.Start}})
		}
		r.checkHavingDepth(e.Operands, height)
	}
}
