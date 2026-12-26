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
				refuse("DISTINCT with an aggregate; leave out DISTINCT")
			}
			if what := distinctWindow(core, c.Expr); what != "" && !r.inSubquery() {
				refuse(what)
			}
			if callsRandomblob(c.Expr) {
				if r.inSubquery() {
					refuse("DISTINCT with randomblob; " + r.readAlone())
				}
				if core.Limit != nil {
					refuse("DISTINCT with randomblob; leave out DISTINCT and LIMIT, and drop the duplicates and limit the rows in the application")
				}
				refuse("DISTINCT with randomblob; leave out DISTINCT, and drop the duplicates in the application")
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

// distinctGroups refuses DISTINCT beside GROUP BY, with what to write instead. A list that holds every
// grouping term has no two equal rows, so DISTINCT does nothing. Without an aggregate, a window function, and HAVING, the
// groups are the rows of DISTINCT, split further by the terms that the list leaves out.
func (r *recognizer) distinctGroups(s *Select, limited bool) {
	var listed []Expression
	for _, c := range s.Results {
		e := c.Value.Expression
		if c.Column != (Name{}) {
			e = Expression{Kind: ExprColumn, Column: c.Column}
		}
		listed = append(listed, e)
	}
	// A subquery used as a value has one column, which without an aggregate only GROUP BY lets be a value or
	// have an alias.
	bare := !r.inner.Present() || len(s.Results) == 1 && s.Results[0].Column != (Name{}) && s.Results[0].Alias == (Name{}) && s.Results[0].Column.Qualifier == ""
	what := "DISTINCT with GROUP BY; leave out DISTINCT"
	for _, key := range s.GroupBy {
		if r.matchGroup(listed, key) > 0 {
			continue
		}
		switch {
		case bare && !s.HasAggregate() && !slices.ContainsFunc(s.Results, func(c ResultColumn) bool { return c.Value.Expression.Kind == ExprWindow }) && s.Having == nil && !slices.ContainsFunc(s.OrderBy, func(c OrderColumn) bool { return c.Expression.HasAggregate() }):
			what = "DISTINCT with GROUP BY; leave out GROUP BY"
		case r.inBody && !limited:
			what = "DISTINCT with GROUP BY that the select list does not repeat; leave out DISTINCT, which decides nothing in a subquery of IN without LIMIT"
		case r.inSubquery():
			// DISTINCT cannot go: a second row, also one with the value of the first, is an error in a scalar
			// subquery, and counts towards LIMIT in one of IN.
			what = "DISTINCT with GROUP BY that the select list does not repeat; " + r.readAlone()
		case limited:
			what = "DISTINCT with GROUP BY that the select list does not repeat; leave out DISTINCT and LIMIT, and drop the duplicates and limit the rows in the application"
		default:
			what = "DISTINCT with GROUP BY that the select list does not repeat; leave out DISTINCT, and drop the duplicates in the application"
		}
		break
	}
	panic(stop{&NotSupportedError{What: what, Offset: s.DistinctAt}})
}

// distinctOrder reads the ORDER BY of the select s with DISTINCT: the names that
// [recognizer.orderColumn] takes, and the expressions that the list repeats, which order by the last
// such result, as SQLite resolves them. SQLite takes any other expression too, and its order then
// depends on which of the equal rows its plan visits first.
func (r *recognizer) distinctOrder(o *ast.OrderBy, s *Select, limited bool) ([]OrderColumn, int) {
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
			columns = append(columns, r.orderColumn(term, seen, s, "write it without parentheses"))
			continue
		}
		at := r.at()
		r.accept(term)
		if aggregateResult(term.X) {
			r.reject("ORDER BY an aggregate with DISTINCT; write GROUP BY in place of DISTINCT")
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
			var listed []Expression
			for _, c := range results {
				listed = append(listed, c.Value.Expression)
			}
			advice := r.distinctAdvice(s, e, len(o.Terms) == 1, limited)
			if apart := r.spelledApart(listed, e); apart != "" && limited {
				advice = apart + "; if not, " + advice
			}
			panic(stop{&NotSupportedError{What: "ORDER BY outside the list of SELECT DISTINCT; " + advice, Offset: at}})
		case starBefore(results, c.Result):
			panic(stop{&NotSupportedError{What: "ORDER BY an expression after * in the list of SELECT DISTINCT; write the expression before the *", Offset: at}})
		}
		columns = append(columns, c)
	}
	return columns, height
}

// distinctAdvice says what to write in place of an ORDER BY of the expression e outside the list of the
// select s with DISTINCT, where alone is whether it is the only term, and limited whether there is a
// LIMIT. A scalar subquery has one column, so it takes no other: its groups need that column in their
// ORDER BY too.
func (r *recognizer) distinctAdvice(s *Select, e Expression, alone, limited bool) string {
	varies := s.Results == nil || slices.ContainsFunc(s.Results, func(c ResultColumn) bool {
		return c.Star || c.Column != (Name{}) || c.Value.Expression.PerRow()
	})
	switch {
	case !varies:
		return "leave out ORDER BY, which decides nothing for one row"
	case r.inSubquery() && !limited:
		return "leave out ORDER BY, which decides nothing in a subquery without LIMIT"
	case r.inSubquery() && (r.inBody || !alone || s.Columns == nil || !e.HasColumn() || slices.Contains([]ExpressionKind{ExprCompare, ExprIsNull, ExprIn, ExprLike}, e.Kind)):
		// The least values of two terms can be of two rows, the groups have no *, and min takes no comparison.
		// The least value of a term can also be of another row than SQLite takes, and IN has a list to write.
		return r.readAlone()
	case r.inSubquery():
		return "write GROUP BY in place of DISTINCT and ORDER BY min() of the term and then the column of the list"
	}
	add := "add the term to the list, before any *, with an alias to order by"
	if readsAlias(s.Results, e) {
		add = "add the term, with the expression in place of each alias that is no column, to the list, before any *, with an alias to order by"
	}
	if limited {
		return add + ", leave out LIMIT, and drop the duplicates and limit the rows in the application"
	}
	return add + ", and drop the duplicates in the application"
}

// readsAlias reports whether a name in e is an alias of the result columns results.
func readsAlias(results []ResultColumn, e Expression) bool {
	return e.Kind == ExprColumn && e.Column.Qualifier == "" && aliasOf(results, e.Column.Fold()) > 0 || slices.ContainsFunc(e.Operands, func(o Expression) bool { return readsAlias(results, o) })
}

// distinctInCall names DISTINCT or ALL, the token t, in the parentheses of a call of the aggregate of
// the name, or of another function for an empty name, with what to write instead.
func distinctInCall(t ast.Token, name string) string {
	const read = "select the values with SELECT DISTINCT, beside any GROUP BY terms, and "
	switch {
	case t.Kind == token.All:
		return "ALL in a call; leave out ALL"
	case name == "sum" || name == "avg":
		return "DISTINCT in sum or avg; " + read + "add or average those that are not NULL in the application"
	case name == "total":
		return "DISTINCT in total; " + read + "add those that are not NULL in the application"
	case name == "group_concat" || name == "string_agg":
		return "DISTINCT in group_concat or string_agg; " + read + "join those that are not NULL in the application"
	}
	return "DISTINCT in a call; leave out DISTINCT"
}

// readAlone says what to write in place of the subquery that is read.
func (r *recognizer) readAlone() string {
	if r.inBody {
		return "read the values in a statement of its own, and write them in the list, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments"
	}
	return "read the value in a statement of its own, and bind it, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments"
}
