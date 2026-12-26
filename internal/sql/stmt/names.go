package stmt

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"maragu.dev/s4ql/internal/sql/ast"
	"maragu.dev/s4ql/internal/sql/token"
)

// A term of ORDER BY and of GROUP BY can stand for a result column, by its position or by its alias.
// SQLite reads the two clauses in two ways where a name is both an alias and a column of the table:
// ORDER BY takes the alias, and GROUP BY the column. So only the table says what an alias in GROUP BY
// is, and [Select.ResolveGroups] finishes a select with one.

// aliasedGroups is what the pass leaves of a select whose GROUP BY names an alias of its select list.
type aliasedGroups struct {
	r recognizer
	// aliases of the terms: the number of the result column, from 1, by the index of the term.
	aliases map[int]int
	groupsCheck
}

// groupsCheck of a select once its grouping terms are known.
type groupsCheck struct {
	// aggregate reports whether the select has an aggregate or GROUP BY, grouped whether it has
	// GROUP BY, limited whether it has a LIMIT, scalar whether it is a subquery other than of IN, and set
	// whether it is one of IN.
	aggregate, grouped, limited, scalar, set bool
	// order is the offset of ORDER BY.
	order int
}

// AliasedGroups reports whether a term of GROUP BY is an alias of the select list, bare, so that the
// select must be finished by [Select.ResolveGroups] before it runs.
func (s *Select) AliasedGroups() bool {
	return s.aliased != nil
}

// ResolveGroups gives the select with each alias in its GROUP BY resolved, or what is not supported in
// it then. columns says how many tables of its FROM have a column of the name. SQLite takes the
// column before the alias. A name that two tables have stays as it is, for SQLite's error. The select
// itself is not changed.
func (s *Select) ResolveGroups(columns func(Name) int) (resolved *Select, err error) {
	a := s.aliased
	if a == nil {
		return s, nil
	}
	defer func() {
		if v := recover(); v != nil {
			st, ok := v.(stop)
			if !ok {
				panic(v)
			}
			resolved, err = nil, st.err
		}
	}()
	c := *s
	c.aliased = nil
	c.GroupBy = cloneExpressions(s.GroupBy)
	c.Having = cloneExpressions(s.Having)
	c.OrderBy = slices.Clone(s.OrderBy)
	for i := range c.OrderBy {
		c.OrderBy[i].Expression = cloneExpression(c.OrderBy[i].Expression)
	}
	c.Results = slices.Clone(s.Results)
	for i := range c.Results {
		c.Results[i].Value.Expression = cloneExpression(c.Results[i].Value.Expression)
	}
	ambiguous := false
	var keys []Expression
	for i, e := range c.GroupBy {
		if k, ok := a.aliases[i]; ok {
			switch columns(e.Column) {
			case 0:
				e = resultExpression(c.Results[k-1])
			case 1:
			default:
				ambiguous = true
			}
		}
		keys = append(keys, e)
	}
	c.GroupBy = keys
	if !ambiguous && !failsGroups(keys) {
		a.r.checkGroupTerms(keys, c.Results, c.GroupOffsets, c.Having != nil)
		a.r.checkGroups(&c, a.groupsCheck)
	}
	return &c, nil
}

func cloneExpressions(es []Expression) []Expression {
	es = slices.Clone(es)
	for i := range es {
		es[i] = cloneExpression(es[i])
	}
	return es
}

func cloneExpression(e Expression) Expression {
	e.Operands = cloneExpressions(e.Operands)
	return e
}

// resultExpression gives the value of the result column rc as an expression, or none for a literal and a
// parameter.
func resultExpression(rc ResultColumn) Expression {
	if rc.Column == (Name{}) {
		return rc.Value.Expression
	}
	return Expression{Kind: ExprColumn, Column: rc.Column, Span: Span{Start: rc.Column.Offset, End: rc.Column.Offset + len(rc.Column.Raw)}}
}

// integerLiteral gives the value of x, a decimal integer literal without a sign that SQLite reads as
// one of 32 bits, and true.
func integerLiteral(x ast.Expr) (int, ast.Token, bool) {
	l, ok := x.(*ast.Literal)
	if !ok || l.Value.Kind != token.Integer {
		return 0, ast.Token{}, false
	}
	i, err := strconv.ParseInt(l.Value.Text, 10, 32)
	return int(i), l.Value, err == nil
}

// position takes the term x of ORDER BY or GROUP BY, and gives its position, its offset, and true, if x
// is a decimal integer literal, or - and one, which no result column has. SQLite takes the literal in
// other forms too, in parentheses, after a +, or in hex, and only an integer of 32 bits.
func (r *recognizer) position(x ast.Expr) (int, int, bool) {
	u, negative := x.(*ast.Unary)
	if negative {
		if u.Op.Kind != token.Minus {
			return 0, 0, false
		}
		x = u.X
	}
	p, t, ok := integerLiteral(x)
	if !ok {
		return 0, 0, false
	}
	if negative {
		p = -p
		r.accept(u)
		r.take(u.Op)
	}
	r.accept(x)
	r.take(t)
	return p, t.Offset, true
}

// refuseConstant refuses the term x of ORDER BY that is a position in another form, or a value that
// is the same for every row.
func (r *recognizer) refuseConstant(x ast.Expr) {
	if positionInDisguise(x) {
		r.reject("position in ORDER BY other than a decimal number; write the number alone")
	}
	if isConstant(x) {
		r.reject("value in ORDER BY; leave out the term, which orders nothing")
	}
}

// positionInDisguise reports whether SQLite reads x as a position though it is no literal alone.
func positionInDisguise(x ast.Expr) bool {
	for {
		switch e := x.(type) {
		case *ast.Paren:
			x = e.X
			continue
		case *ast.Unary:
			if e.Op.Kind == token.Minus || e.Op.Kind == token.Plus {
				x = e.X
				continue
			}
		case *ast.Literal:
			if e.Value.Kind == token.Integer || e.Value.Kind == token.QNumber {
				// SQLite leaves out the _ between digits.
				digits, base := strings.ReplaceAll(e.Value.Text, "_", ""), 10
				if hex, ok := strings.CutPrefix(asciiLower(digits), "0x"); ok {
					digits, base = hex, 16
				}
				i, err := strconv.ParseInt(digits, base, 64)
				return err == nil && i <= math.MaxInt32
			}
		}
		return false
	}
}

// isConstant reports whether x has one value for every row: it has no name, no subquery, no aggregate,
// and no call of randomblob or random.
func isConstant(x ast.Expr) bool {
	constant := true
	ast.Walk(x, func(n ast.Node) bool {
		switch c := n.(type) {
		case *ast.ColumnRef, *ast.Subquery, *ast.Exists, *ast.Collate:
			constant = false
		case *ast.FuncCall:
			name := asciiLower(dequote(c.Name))
			if name == "randomblob" || name == "random" || isAggregateName(name, len(c.Args)) {
				constant = false
			}
		}
		return constant
	})
	return constant
}

// orderPosition gives the term of ORDER BY, at the offset at, of the result column at the position p of
// the select list, which is columns or results, or * if both are nil.
func orderPosition(p, at int, columns []Name, results []ResultColumn) OrderColumn {
	text := fmt.Sprint(p)
	c := OrderColumn{Name: Name{Raw: text, Value: text, Offset: at}}
	switch {
	case p < 1:
		c.Position = -1
	case p > max(len(columns), len(results)), results != nil && (results[p-1].Star || starBefore(results, p)):
		c.Position = p
	case results != nil:
		c.Result = p
	default:
		c.Name = columns[p-1]
		c.Name.Offset = at
	}
	return c
}

// target of the term c of ORDER BY: what it orders by, as [resultTarget] gives it, or "" where only the
// table tells.
func (c OrderColumn) target(results []ResultColumn) string {
	switch {
	case c.Position != 0:
		return ""
	case c.Result == 0:
		return "column " + c.Name.Fold()
	case starBefore(results, c.Result):
		return ""
	}
	return resultTarget(results, c.Result)
}

// listedAdvice says what to write in place of an expression in the ORDER BY of a statement.
const listedAdvice = "add it to the select list with an alias that is no column, and order by the alias"

// orderAdvice says what to write in place of an expression in an ORDER BY that takes names and positions
// only: of the subquery of EXISTS if exists, of a scalar subquery inside another statement, or of a
// statement.
func (r *recognizer) orderAdvice(exists, limited bool) string {
	switch {
	case exists:
		return "leave out the term, which decides nothing in EXISTS"
	case r.inSubquery() && !limited:
		return "leave out the term, which decides nothing in a subquery without LIMIT"
	case r.inBody:
		return "read the values in a statement of its own, and write them in the list, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments"
	case r.inner.Present():
		return "read the value in a statement of its own, and bind it, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments"
	}
	return listedAdvice
}

// groupPosition gives the grouping term of the result column at the position p, or a value for SQLite's
// error if no result column is there. at is its offset.
func groupPosition(p, at int, results []ResultColumn) Expression {
	if p < 1 || p > len(results) {
		return Expression{Kind: ExprValue, Value: Integer(p), Span: Span{Start: at, End: at + len(fmt.Sprint(max(p, -p)))}}
	}
	return resultExpression(results[p-1])
}

// checkGroupTerms refuses the first of the grouping terms keys, at the offsets, that [recognizer.checkGroupTerm]
// refuses, where having is whether the select has a HAVING.
func (r *recognizer) checkGroupTerms(keys []Expression, results []ResultColumn, offsets []int, having bool) {
	for i, e := range keys {
		r.checkGroupTerm(e, keys[:i], results, len(keys), offsets[i], having)
	}
}

// checkGroupTerm refuses the grouping term e, at the offset at, after the terms keys and out of terms, with the
// select list results.
func (r *recognizer) checkGroupTerm(e Expression, keys []Expression, results []ResultColumn, terms, at int, having bool) {
	refuse := func(what string) {
		panic(stop{&NotSupportedError{What: what, Offset: at}})
	}
	switch {
	case e.Kind == ExprWindow:
		refuse("window function in GROUP BY; leave out the term, since a window function sees the groups")
	case e.Random():
		refuse("randomblob in GROUP BY; group the rows in the application")
	case !e.HasColumn():
		refuse(r.groupValueRefusal(results, terms, having))
	case slices.ContainsFunc(keys, func(key Expression) bool { return r.sameKey(e, key) }):
		// A column in another spelling is taken here: only the tables tell whether its name is ambiguous.
		refuse("column named twice in GROUP BY; leave out the later one")
	}
}

// groupValueRefusal of a grouping term that is one value for every row, out of terms. Alone it makes one group
// of all rows, and none of no rows, unlike an aggregate without GROUP BY.
func (r *recognizer) groupValueRefusal(results []ResultColumn, terms int, having bool) string {
	const (
		what = "value in GROUP BY; "
		one  = "leave out GROUP BY, with any DISTINCT, ORDER BY, and LIMIT above zero, and add count(*) > 0 to HAVING"
	)
	switch {
	case terms > 1:
		return what + "leave out the term, which groups nothing"
	case having, slices.ContainsFunc(results, func(rc ResultColumn) bool {
		_, refusal, _ := forbiddenBesideAggregate(nil, rc, 0, func(Name) bool { return false })
		return refusal != ""
	}):
		// A min or a max of any clause decides which row SQLite takes a column from, also one of HAVING.
		return what + "read the rows of the group in a statement of their own, and compute it in the application"
	case hasAggregate(results):
		return what + one
	case r.inner.Present():
		return what + "read the value in a statement of its own, and bind it, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments"
	case r.inBody:
		return what + "read the values in a statement of its own, and write them in the list, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments"
	}
	return what + "add count(*) to the select list, " + one
}

// failsGroups reports whether SQLite gives an error for the grouping terms keys whatever the table holds: for
// too many of them, a position that no result column has, or an aggregate.
func failsGroups(keys []Expression) bool {
	return len(keys) > maxColumns || slices.ContainsFunc(keys, func(e Expression) bool { return e.Kind == ExprValue || e.HasAggregate() })
}

// checkGroups matches the ORDER BY and the select list of s with its grouping terms, and refuses what
// is not supported of them.
func (r *recognizer) checkGroups(s *Select, c groupsCheck) {
	if failsGroups(s.GroupBy) {
		return
	}
	if c.aggregate {
		r.matchOrder(s, c)
		if c.grouped || s.Having != nil || s.OrderBy != nil {
			r.checkGroupColumns(s)
		}
	}
	if s.Distinct && c.grouped {
		r.distinctGroups(s, c.limited)
	}
}

// matchOrder gives each term of the ORDER BY of s that is a grouping term the number of that term.
func (r *recognizer) matchOrder(s *Select, check groupsCheck) {
	seen := map[int]Expression{}
	for i, c := range s.OrderBy {
		if c.Position != 0 {
			continue
		}
		n := c.Name
		key := c.Expression
		if c.Result > 0 && !key.Present() {
			res := s.Results[c.Result-1]
			n, key = res.Column, res.Value.Expression
		}
		if c.Expression.Present() && r.readsWindow(s, c.Expression) {
			panic(stop{&NotSupportedError{What: WindowAliasInOrder, Offset: c.Expression.Span.Start}})
		}
		if key.HasAggregate() {
			if check.set && !check.limited {
				panic(stop{&NotSupportedError{What: "ORDER BY an aggregate in a subquery of IN without LIMIT; leave out ORDER BY, which decides nothing there", Offset: check.order}})
			}
			if check.scalar && (!check.grouped || !check.limited) {
				at := c.Name.Offset
				if c.Expression.Present() {
					at = key.Span.Start
				}
				panic(stop{&NotSupportedError{What: "ORDER BY an aggregate in a scalar subquery without grouped LIMIT", Offset: at}})
			}
			continue
		}
		if !check.grouped {
			panic(stop{&NotSupportedError{What: "ORDER BY with an aggregate", Offset: check.order}})
		}
		at := c.Name.Offset
		if c.Expression.Present() {
			at = c.Expression.Span.Start
		}
		if n.Raw != "" {
			key = Expression{Kind: ExprColumn, Column: n}
		}
		if !key.HasColumn() && !key.Random() {
			panic(stop{&NotSupportedError{What: "value in ORDER BY; leave out the term, which orders nothing", Offset: at}})
		}
		group := r.matchGroup(s.GroupBy, key)
		if group == 0 {
			what := "ORDER BY other than a GROUP BY column"
			one := key.HasColumn() && !key.Random() && r.allOutside(key)
			switch advice := r.spelledApart(s.GroupBy, key); {
			case advice == "" && !one:
				// An expression of nothing but columns that the select groups by has one value in each group. A
				// parameter in GROUP BY and one in ORDER BY are two.
				if _, outside := columnOutside(key, func(n Name) bool {
					return r.matchGroup(s.GroupBy, Expression{Kind: ExprColumn, Column: n}) > 0
				}); !outside && key.Kind != ExprColumn && key.parameters() == 0 && !key.Random() && !s.Distinct {
					what += "; add the expression to the end of GROUP BY too, which leaves the groups as they are"
				}
			case !check.limited:
				what += "; leave out ORDER BY, which decides nothing in a subquery without LIMIT"
			case one:
				what += "; leave out the term, which has one value for all groups, and end the ORDER BY with the GROUP BY terms that it does not have"
			case slices.Contains([]ExpressionKind{ExprCompare, ExprIsNull, ExprIn, ExprLike}, key.Kind):
				// The calls below take no comparison.
				what += "; " + advice + "; if not, read the rows in a statement of its own without GROUP BY, and choose the group in the application"
			default:
				what += "; " + advice + "; if not, order by min() or max() of the term, which can have several values in a group, and then by the GROUP BY terms"
			}
			panic(stop{&NotSupportedError{What: what, Offset: at}})
		}
		if earlier, ok := seen[group]; ok && r.sameKey(key, earlier) {
			// A term in another spelling is taken here, as [recognizer.checkGroupTerm] says.
			panic(stop{&NotSupportedError{What: namedTwice, Offset: at}})
		}
		seen[group] = key
		s.OrderBy[i].Group = group
	}
}

// namedTwice refuses a term of ORDER BY that orders by what an earlier one orders by.
const namedTwice = "column named twice in ORDER BY; leave out the later one"

// aliasedTerms of the grouping terms of g with the result columns results: the number of the result column
// whose alias each term is, by the index of the term, unless that result column is the column of that
// name.
func aliasedTerms(g *ast.GroupBy, keys []Expression, results []ResultColumn) map[int]int {
	aliases := map[int]int{}
	for i, x := range g.Exprs {
		if _, name := x.(*ast.ColumnRef); !name || keys[i].Column.Qualifier != "" {
			continue
		}
		k := aliasOf(results, keys[i].Column.Fold())
		if k == 0 || results[k-1].Column.Raw != "" && results[k-1].Column.Fold() == keys[i].Column.Fold() {
			continue
		}
		aliases[i] = k
	}
	return aliases
}

// namesAlias reports whether a name in x, outside its subqueries, is an alias of the result columns results,
// and whether one is that of a window function.
func namesAlias(results []ResultColumn, x ast.Expr) (alias, window bool) {
	ast.Walk(x, func(n ast.Node) bool {
		switch c := n.(type) {
		case *ast.ColumnRef:
			if c.Table.Present() {
				return true
			}
			k := aliasOf(results, asciiLower(dequote(c.Column)))
			alias, window = alias || k > 0, window || isWindow(results, k)
		case *ast.Subquery, *ast.Exists:
			return false
		}
		return true
	})
	return alias, window
}
