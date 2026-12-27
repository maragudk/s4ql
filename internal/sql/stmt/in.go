package stmt

import (
	"maragu.dev/s4ql/internal/sql/ast"
)

// inSubquery reports whether the recognizer reads the select of a subquery.
func (r *recognizer) inSubquery() bool { return r.inner.Present() || r.inBody }

// checkInSelect refuses what no IN of a subquery takes, before the operand of e.
func (r *recognizer) checkInSelect(e *ast.InSelect) {
	if _, ok := e.X.(*ast.Row); ok {
		if _, ok := e.Select.First.(*ast.Values); ok && len(e.Select.Compounds) == 0 {
			// Named for the row value, as before a list.
			r.unexpected()
		}
		r.reject("row value before IN")
	}
	switch {
	case r.inSubquery():
		r.nested("IN of a subquery in a subquery")
	case r.doUpdate:
		r.reject("IN of a subquery in DO UPDATE")
	case r.inResult && !r.inHaving:
		r.reject("IN of a subquery as a value")
	}
	s := e.Select
	if len(s.Compounds) > 0 && s.With == nil {
		r.reject("compound SELECT in a subquery of IN")
	}
	switch core := s.First.(type) {
	case *ast.Values:
		r.reject("IN of VALUES")
	case *ast.SimpleSelect:
		if core.From == nil && s.With == nil {
			if core.Where != nil || core.GroupBy != nil || core.Having != nil || core.Limit != nil {
				r.reject("IN of a SELECT without FROM and with WHERE, GROUP BY, HAVING, or LIMIT")
			}
			r.reject("IN of a SELECT without FROM")
		}
	}
}

// inTable refuses e.
func (r *recognizer) inTable(e *ast.InTable) {
	if e.LParen.Present() {
		r.reject("IN of a table-valued function")
	}
	r.reject("IN of a table")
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
	r.inResult, r.inHaving, r.inAggWhere, r.whereAggSeen = false, false, false, false
	s, height := r.selectOf(e.Select)
	s.Set = true
	r.inBody, r.bodyEnd, r.hasOn = false, outer.bodyEnd, outer.hasOn
	r.qualified, r.hasQualifier = outer.qualified, outer.hasQualifier
	r.inResult, r.inHaving, r.inAggWhere, r.whereAggSeen = outer.inResult, outer.inHaving, outer.inAggWhere, outer.whereAggSeen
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
