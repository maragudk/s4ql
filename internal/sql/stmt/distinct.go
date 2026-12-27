package stmt

import (
	"slices"

	"maragu.dev/s4ql/internal/sql/ast"
	"maragu.dev/s4ql/internal/sql/token"
)

// distinct takes DISTINCT or ALL after SELECT, and reports whether it is DISTINCT, and the offset then.
// ALL is what a select does without it. DISTINCT compares the rows of the select list, so it is refused where
// that decides nothing: with an aggregate and no GROUP BY, which gives one row, and with a randomblob in the list,
// which makes the rows differ by chance. The list of EXISTS is not computed, so it takes DISTINCT with
// whatever it takes without it. [recognizer.distinctGroups] refuses DISTINCT beside GROUP BY.
func (r *recognizer) distinct(core *ast.SimpleSelect, exists bool) (bool, int) {
	if !core.Distinct.Present() {
		return false, 0
	}
	refuse := func(what string) {
		if r.isNext(core.Distinct) {
			r.reject(what)
		}
	}
	if core.Distinct.Kind == token.Distinct && !exists {
		for _, c := range core.Columns {
			if core.GroupBy == nil && aggregateResult(c.Expr) {
				refuse("DISTINCT with an aggregate")
			}
			if what := distinctWindow(core, c.Expr); what != "" && !r.inSubquery() {
				refuse(what)
			}
			if callsRandomblob(c.Expr) {
				refuse("DISTINCT with randomblob")
			}
		}
	}
	if r.take(core.Distinct).Kind == token.All {
		return false, 0
	}
	return true, core.Distinct.Offset
}

// callsRandomblob reports whether e calls randomblob outside a subquery.
func callsRandomblob(e ast.Expr) bool {
	found := false
	ast.Walk(e, func(n ast.Node) bool {
		switch c := n.(type) {
		case *ast.Subquery, *ast.Exists:
			return false
		case *ast.FuncCall:
			found = found || asciiLower(dequote(c.Name)) == "randomblob"
		}
		return !found
	})
	return found
}

// distinctGroups refuses DISTINCT beside GROUP BY. A list that holds every grouping term has no two equal
// rows, so DISTINCT does nothing there.
func (r *recognizer) distinctGroups(s *Select) {
	var listed []Expression
	for _, c := range s.Results {
		e := c.Value.Expression
		if c.Column != (Name{}) {
			e = Expression{Kind: ExprColumn, Column: c.Column}
		}
		listed = append(listed, e)
	}
	what := "DISTINCT with GROUP BY"
	if slices.ContainsFunc(s.GroupBy, func(key Expression) bool { return r.matchGroup(listed, key) == 0 }) {
		what += " that the select list does not repeat"
	}
	panic(stop{&NotSupportedError{What: what, Offset: s.DistinctAt}})
}

// distinctOrder reads the ORDER BY of the select s with DISTINCT: the names that
// [recognizer.orderColumn] takes, and the expressions that the list repeats, which order by the last
// such result, as SQLite resolves them. SQLite takes any other expression too, and its order then
// depends on which of the equal rows its plan visits first.
func (r *recognizer) distinctOrder(o *ast.OrderBy, s *Select) ([]OrderColumn, int) {
	results := s.Results
	height := 0
	r.accept(o)
	r.take(o.Order)
	r.take(o.By)
	seen := map[string]bool{}
	var columns []OrderColumn
	for i, term := range o.Terms {
		if i > 0 {
			r.take(o.Commas[i-1])
		}
		_, _, literal := integerLiteral(term.X)
		switch x := term.X.(type) {
		case *ast.Unary:
			_, _, literal = integerLiteral(x.X)
			literal = literal && x.Op.Kind == token.Minus
		case *ast.ColumnRef, *ast.Collate, *ast.Paren, *ast.Literal, *ast.Variable, *ast.Subquery, *ast.Exists:
			literal = true
		}
		if literal || positionInDisguise(term.X) {
			columns = append(columns, r.orderColumn(term, seen, s))
			continue
		}
		at := r.at()
		r.accept(term)
		if aggregateResult(term.X) {
			r.reject("ORDER BY an aggregate with DISTINCT")
		}
		if c := windowIn(term.X); c != nil && !r.inSubquery() && !oneRow(r.core) && windowForm(c, r.core) == "" {
			r.reject(distinctByWindow)
		}
		e, h := r.sortExpression(term.X)
		height = max(height, h)
		c := OrderColumn{Expression: e, Descending: r.descending(term)}
		c.Result = r.resultOf(results, e)
		switch {
		case c.Result == 0:
			panic(stop{&NotSupportedError{What: "ORDER BY outside the list of SELECT DISTINCT", Offset: at}})
		case starBefore(results, c.Result):
			panic(stop{&NotSupportedError{What: "ORDER BY an expression after * in the list of SELECT DISTINCT", Offset: at}})
		}
		columns = append(columns, c)
	}
	return columns, height
}

// distinctInCall names DISTINCT or ALL, the token t, in the parentheses of a call of the aggregate of
// the name, or of another function for an empty name.
func distinctInCall(t ast.Token, name string) string {
	switch {
	case t.Kind == token.All:
		return "ALL in a call"
	case name == "sum" || name == "avg":
		return "DISTINCT in sum or avg"
	case name == "total":
		return "DISTINCT in total"
	case name == "group_concat" || name == "string_agg":
		return "DISTINCT in group_concat or string_agg"
	}
	return "DISTINCT in a call"
}
