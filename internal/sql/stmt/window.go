package stmt

import (
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/sql/ast"
	"maragu.dev/s4ql/internal/sql/token"
)

// Two window functions are supported, each as a whole result column of the select list of a statement
// with FROM: count(*) over (), and row_number() over a window of an ORDER BY and an optional PARTITION
// BY. SQLite takes them in ORDER BY too, and refuses them everywhere else with `misuse of window
// function`. The pass refuses every other form and place, and says what to write instead.

// WindowFunction of an [ExprWindow]. The zero value is none.
type WindowFunction int

// The functions of an [ExprWindow].
const (
	// WindowCount is count(*) over (), the number of the rows that the select has before its LIMIT.
	WindowCount WindowFunction = iota + 1
	// WindowRowNumber is row_number() over (...), the number of the row in its partition, from 1, in
	// the order of the window.
	WindowRowNumber
)

// String of the function as the text calls it, or "" for none.
func (f WindowFunction) String() string {
	switch f {
	case WindowCount:
		return "count(*) over ()"
	case WindowRowNumber:
		return "row_number"
	}
	return ""
}

// Window of an [ExprWindow], whose operands are the terms of PARTITION BY and then those of ORDER BY.
// Each is a deterministic expression with a column.
type Window struct {
	Function WindowFunction
	// Partitions is the number of the operands that are terms of PARTITION BY.
	Partitions int
	// Descending reports for each term of ORDER BY whether it says DESC.
	Descending []bool
}

// PartitionBy gives the terms of PARTITION BY of the [ExprWindow] e, or none.
func (e Expression) PartitionBy() []Expression {
	return e.Operands[:e.Window.Partitions]
}

// OrderBy gives the terms of ORDER BY of the [ExprWindow] e, or none.
func (e Expression) OrderBy() []Expression {
	return e.Operands[e.Window.Partitions:]
}

// equal reports whether w and other have one function and divide and order their operands alike.
func (w Window) equal(other Window) bool {
	return w.Function == other.Function && w.Partitions == other.Partitions && slices.Equal(w.Descending, other.Descending)
}

// isWindowName reports whether name, in ASCII lower case, is a function of SQLite that takes OVER and
// is no aggregate.
func isWindowName(name string) bool {
	switch name {
	case "row_number", "rank", "dense_rank", "percent_rank", "cume_dist", "ntile", "lag", "lead", "first_value", "last_value", "nth_value":
		return true
	}
	return false
}

// callsWindow reports whether c calls a function over a window, or one that takes nothing else.
func callsWindow(c *ast.FuncCall) bool {
	return c.Over != nil || isWindowName(asciiLower(dequote(c.Name)))
}

// rowOfAggregate says how to read the row that SQLite takes a column from beside a min or a max.
const rowOfAggregate = "its row with LIMIT 1 and ORDER BY x DESC for max(x), or, with x IS NULL in the list under an alias that is no column, ORDER BY the alias, x for min(x), then the primary key, which picks one of the rows that tie, and where no row stands for NULL"

// besideAggregate refuses a window function in the select core, or in one without a column of its own if nil,
// which has an aggregate and no GROUP BY.
func besideAggregate(core *ast.SimpleSelect) string {
	if listsColumn(core) {
		// SQLite takes the column from the row of a min or a max.
		return "window function and a column beside an aggregate without GROUP BY; leave out the window function, since there is one row, select the aggregate, and for min or max the columns of " + rowOfAggregate + ", each in a statement of its own, in the same transaction, and apply a LIMIT in the application"
	}
	return "window function beside an aggregate without GROUP BY; leave it out, since there is one row, or, where a UNION or a SELECT around it needs the column, write its value for that row, such as 1 for count(*) over (), and apply a LIMIT in the application"
}

// listsColumn reports whether the select core, or none if nil, lists * or a column outside every aggregate.
func listsColumn(core *ast.SimpleSelect) bool {
	return core != nil && slices.ContainsFunc(core.Columns, func(c *ast.ResultColumn) bool { return c.Star.Present() || bareColumn(c.Expr) })
}

// bareColumn reports whether x has a column outside every aggregate, window function, and subquery.
func bareColumn(x ast.Expr) bool {
	found := false
	ast.Walk(x, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.ColumnRef:
			found = true
		case *ast.FuncCall:
			return !callsWindow(n) && !isAggregateName(asciiLower(dequote(n.Name)), len(n.Args))
		case *ast.SimpleSelect:
			return false
		}
		return !found
	})
	return found
}

// inFrom says what the subquery in FROM has that a SELECT around it reads a window function from.
const inFrom = "in a subquery in FROM, with the primary key or the terms of GROUP BY, each value that the rest reads, and an alias for each column that is no name, and "

// apart says how to read a window function from a SELECT around the one that has it, and to do there what
// the refused one, core, does.
func apart(core *ast.SimpleSelect, do string) string {
	last := "ends with that key"
	if core.Distinct.Kind == token.Distinct {
		last = "has its whole list"
	}
	return "put the SELECT, without DISTINCT, ORDER BY, and LIMIT, " + inFrom + do + ", with those clauses, in a SELECT around it, whose ORDER BY " + last + " if it has a LIMIT"
}

// numberGroups says how to number the groups that a subquery in FROM gives.
const numberGroups = "number its rows, by an ORDER BY of the window that ends with those terms, "

// numberedGroups refuses a row_number of groups that an expression or a condition reads.
const numberedGroups = "row_number with GROUP BY; put the SELECT, without what reads the window function, ORDER BY, and LIMIT, " + inFrom +
	numberGroups + "in a SELECT around it, which is in a subquery in FROM too, and write what reads the number, with those clauses, in a SELECT around that, whose ORDER BY has an alias for each expression, and ends with those terms if it has a LIMIT"

// windowInReturning refuses a window function in a RETURNING, an error in SQLite too.
const windowInReturning = "window function in RETURNING; leave it out, and count or number the rows that come back in the application"

// windowForm names the call c over a window with what to write instead, or gives "" for the two forms
// that are supported. core is the select that has it, or nil outside a select.
func windowForm(c *ast.FuncCall, core *ast.SimpleSelect) string {
	name := asciiLower(dequote(c.Name))
	aggregate := isAggregateName(name, len(c.Args))
	// supported is an aggregate that a statement of its own takes.
	supported := slices.Contains([]string{"count", "min", "max", "sum", "avg"}, name)
	grouped, limited := core != nil && core.GroupBy != nil, core != nil && core.Limit != nil
	other := func() string {
		switch {
		case oneRow(core) && (callsAggregate(c) || callReadsColumn(c)):
			return "window function over an aggregate without GROUP BY; select the aggregate, and for min or max a column of " + rowOfAggregate + ", each in a statement of its own, in the same transaction, and compute the value and apply a LIMIT in the application"
		case oneRow(core):
			return besideAggregate(core)
		case limited:
			// The window sees the rows that the LIMIT leaves out.
			return "window function other than row_number and count(*) over (); leave out LIMIT, select the rows with the terms of the window in ORDER BY, and compute the value and limit the rows in the application"
		}
		return "window function other than row_number and count(*) over (); select the rows with the terms of the window in ORDER BY, and compute the value in the application"
	}
	switch {
	case isWindowName(name) && name != "row_number", strings.HasPrefix(name, "json") && strings.Contains(name, "_group_"):
		return other()
	case !aggregate && name != "row_number":
		return "OVER after a function that is no window function; leave out OVER"
	case c.Over == nil:
		return "row_number without OVER; write row_number() over (order by ...), with the columns of the primary key as the last terms"
	case aggregate && (c.Filter != nil || name != "count" || len(c.Args) > 0 || c.Over.Window != nil && (c.Over.Window.Partition.Present() || c.Over.Window.OrderBy != nil || c.Over.Window.Frame != nil)) && (grouped || oneRow(core)):
		switch {
		case !grouped:
			return other()
		case limited:
			return "aggregate over a window with GROUP BY; leave out LIMIT, and compute the value and limit the groups in the application"
		}
		return "aggregate over a window with GROUP BY; compute the value in the application, from the groups that come back"
	case c.Over.Name.Present() || c.Over.Window != nil && c.Over.Window.Base.Present():
		return "named window; write its PARTITION BY, ORDER BY, and frame in the parentheses of OVER"
	case c.Filter != nil && aggregate && (!supported || c.Over.Window != nil && (c.Over.Window.OrderBy != nil || c.Over.Window.Frame != nil)):
		return other()
	case c.Filter != nil && aggregate && c.Over.Window != nil && c.Over.Window.Partition.Present():
		return "FILTER beside a PARTITION BY; write the condition in the WHERE of a statement of its own, in the same transaction, with the terms of PARTITION BY in GROUP BY, and take a partition that it does not give as one without values"
	case c.Filter != nil:
		return "FILTER beside OVER; write the condition in the WHERE of a statement of its own"
	}
	w := c.Over.Window
	if w == nil {
		w = &ast.Window{}
	}
	if name == "row_number" {
		switch {
		case w.Frame != nil:
			return "window frame of row_number; leave it out, since it decides nothing"
		case w.OrderBy == nil:
			return "row_number without ORDER BY in its window; add an ORDER BY with the columns of the primary key"
		case c.Star.Present():
			return "* in row_number; write row_number()"
		}
		return ""
	}
	switch {
	case w.OrderBy != nil || w.Frame != nil || !supported:
		return other()
	case name != "count" || len(c.Args) > 0 || w.Partition.Present():
		return "aggregate over a window; select it in a statement of its own, in the same transaction, with the terms of PARTITION BY in GROUP BY"
	}
	return ""
}

// oneRow reports whether the select core has an aggregate and no GROUP BY, so that a window function sees
// one row.
func oneRow(core *ast.SimpleSelect) bool {
	return core != nil && core.GroupBy == nil && slices.ContainsFunc(core.Columns, func(c *ast.ResultColumn) bool { return callsAggregate(c) })
}

// callsAggregate reports whether n has an aggregate that is not over a window, outside every subquery.
func callsAggregate(n ast.Node) bool {
	found := false
	ast.Walk(n, func(n ast.Node) bool {
		c, ok := n.(*ast.FuncCall)
		found = found || ok && c.Over == nil && isAggregateName(asciiLower(dequote(c.Name)), len(c.Args))
		_, inner := n.(*ast.SimpleSelect)
		return !found && !inner
	})
	return found
}

// callReadsColumn reports whether an argument or the FILTER of the call c has a column.
func callReadsColumn(c *ast.FuncCall) bool {
	found := false
	column := func(n ast.Node) bool {
		_, ok := n.(*ast.ColumnRef)
		found = found || ok
		return !found
	}
	for _, x := range c.Args {
		ast.Walk(x, column)
	}
	if c.Filter != nil {
		ast.Walk(c.Filter, column)
	}
	return found
}

// noWindow refuses the call c, whose name is next, if it is over a window: it stands where the pass
// takes none.
func (r *recognizer) noWindow(c *ast.FuncCall) {
	if r.inDefault || !callsWindow(c) || !r.isNext(c.Name) {
		return
	}
	if what := windowForm(c, r.core); what != "" {
		r.reject(what)
	}
	if r.inReturning {
		r.reject(windowInReturning)
	}
	const what = "window function outside the select list; "
	listed := r.inResult && !r.inSort && !r.inHaving && !r.inAgg
	switch {
	case r.core != nil && listed:
		r.noWindowInSubquery(true)
	case r.core == nil || r.inSubquery():
		// A subquery in FROM cannot stand there.
		r.reject(what + "select it as a column in a statement of its own, and write what it gives as arguments")
	case !r.inHaving || r.inAgg:
		r.reject(what + "select it, with an alias, beside the primary key and what the rest of the SELECT reads, in a subquery in FROM, and write the SELECT, with the alias in its place, around it")
	}
	// The window sees the groups.
	switch {
	case oneRow(r.core) && listsColumn(r.core):
		r.reject(besideAggregate(r.core))
	case oneRow(r.core) && callsAggregate(c):
		r.reject(aggregateInWindow)
	case oneRow(r.core):
		r.reject("window function beside an aggregate without GROUP BY; write 1 in place of it, since there is one row, and apply a LIMIT in the application")
	case r.core.GroupBy != nil && asciiLower(dequote(c.Name)) == "row_number":
		r.reject(numberedGroups)
	case listed:
		r.reject("window function in an expression; " + apart(r.core, "compute the expression"))
	}
	r.reject(what + apart(r.core, "write what reads it"))
}

// WindowCountInOrder refuses count(*) over () as a term of ORDER BY, by its text, its alias, or its position.
const WindowCountInOrder = "count(*) over () in ORDER BY; leave it out, since every row has the same count, and with a LIMIT order by columns that tell the rows apart, such as a primary key"

// noWindowOrder refuses the term x of an ORDER BY, which is next, if it has a call over a window. An alias of
// one inside a larger term can be a column too, which only the table tells.
func (r *recognizer) noWindowOrder(x ast.Expr) {
	c, ok := x.(*ast.FuncCall)
	if !ok || !callsWindow(c) || !r.isNext(c.Name) {
		if c := windowIn(x); c != nil {
			if oneRow(r.core) {
				r.reject(besideAggregate(r.core))
			}
			if what := windowForm(c, r.core); what != "" {
				r.reject(what)
			}
			r.noWindowInSubquery(true)
			if r.core != nil && r.core.Distinct.Kind == token.Distinct {
				r.reject(distinctByWindow)
			}
			if r.core != nil && r.core.GroupBy != nil && asciiLower(dequote(c.Name)) == "row_number" {
				r.reject(numberedGroups)
			}
			r.reject("expression with a window function in ORDER BY; " + sortedApart)
		}
		return
	}
	if oneRow(r.core) {
		r.reject(besideAggregate(r.core))
	}
	if what := windowForm(c, r.core); what != "" {
		r.reject(what)
	}
	if asciiLower(dequote(c.Name)) == "count" {
		r.reject(WindowCountInOrder)
	}
	r.noWindowInSubquery(true)
	if r.core != nil && r.core.Distinct.Kind == token.Distinct {
		r.reject(distinctByWindow)
	}
	if r.core != nil && r.core.GroupBy != nil {
		r.windowPlace(r.core, false, WindowRowNumber)
	}
	r.reject("window function in ORDER BY; select it with an alias, and order by the alias")
}

// windowIn gives the first call over a window in x outside every subquery, or nil.
func windowIn(x ast.Expr) *ast.FuncCall {
	var found *ast.FuncCall
	ast.Walk(x, func(n ast.Node) bool {
		if c, ok := n.(*ast.FuncCall); ok && found == nil && callsWindow(c) {
			found = c
		}
		_, inner := n.(*ast.SimpleSelect)
		return found == nil && !inner
	})
	return found
}

// WindowAliasInOrder refuses a larger term of ORDER BY that names a window function by its alias. Inside a term
// SQLite takes a column of the name first, which only the table tells.
const WindowAliasInOrder = "expression with the alias of a window function in ORDER BY; " + sortedApart + ", or give the function another alias if the name is that of a column"

// sortedApart says how to order by an expression that reads a window function.
const sortedApart = "put the SELECT, without ORDER BY and LIMIT, " + inFrom + "in a SELECT around it select the expression with an alias, order by the alias and then by that key, and write any LIMIT"

// isWindow reports whether the result column of the number k, from 1, or 0 for none, is a window function.
func isWindow(results []ResultColumn, k int) bool {
	return k > 0 && results[k-1].Value.Expression.Kind == ExprWindow
}

// readsWindow reports whether the term e of the ORDER BY of the select s with GROUP BY has the alias of a window
// function outside every aggregate and grouping term, where a column cannot stand.
func (r *recognizer) readsWindow(s *Select, e Expression) bool {
	switch {
	case e.Kind == ExprAggregate || r.matchGroup(s.GroupBy, e) > 0:
		return false
	case e.Kind == ExprColumn:
		return e.Column.Qualifier == "" && isWindow(s.Results, aliasOf(s.Results, e.Column.Fold()))
	}
	return slices.ContainsFunc(e.Operands, func(o Expression) bool { return r.readsWindow(s, o) })
}

// isWindowCount reports whether the result column of the number k, from 1, or 0 for none, is count(*)
// over (), and no * stands before it, whose columns SQLite takes first for a name in ORDER BY.
func isWindowCount(results []ResultColumn, k int) bool {
	return k > 0 && !starBefore(results, k) && results[k-1].Value.Expression.Window.Function == WindowCount
}

// windowPlace refuses a window function of a form that is supported in the select core, which is next,
// by the clauses beside it, or in a RETURNING, which has no core.
func (r *recognizer) windowPlace(core *ast.SimpleSelect, exists bool, f WindowFunction) {
	switch {
	case r.inReturning:
		r.reject(windowInReturning)
	case r.inner.Present() && exists:
		const place = "window function in the list of EXISTS"
		const list = place + "; "
		if (r.inCompound || oneRow(core) || core.GroupBy != nil) && countsOutside(r.existsOf) {
			r.reject(aggregateOutsideExists)
		}
		switch {
		case (oneRow(core) || core.GroupBy != nil) && callsUnknown(r.existsOf), core.GroupBy != nil && namesOwnAlias(core):
			r.reject(place)
		case r.inCompound || limitsToNone(core.Limit) || oneRow(core) && core.Having != nil:
			r.reject(list + decideFirst + "write ? = 1" + ifItGives + unlessOutside(r.existsOf))
		case oneRow(core):
			r.reject(list + "write 1 = 1 in place of the EXISTS, since an aggregate without GROUP BY always gives a row" + unlessOutside(r.existsOf))
		case core.GroupBy != nil:
			r.reject(list + "write (SELECT count(*) FROM ... GROUP BY g HAVING ... ORDER BY g LIMIT 1) IS NOT NULL in place of the EXISTS, or, in the select list, select that subquery alone, with an alias, in a subquery in FROM, and write x.v IS NOT NULL in the SELECT around it, or, where the subquery has a column of the statement around it, read its rows for each row of that first, and write the primary keys of the rows for which it gives one in the list of an IN" + unlessOutside(r.existsOf))
		}
		r.reject(list + "write 1 in place of it, since the list is not computed, and leave out any LIMIT")
	case r.inSubquery():
		r.noWindowInSubquery(false)
	case core.From == nil:
		r.reject("window function without FROM; write 1 in place of it")
	case core.GroupBy != nil && f == WindowRowNumber:
		r.reject("row_number with GROUP BY; put the SELECT, without the window function, ORDER BY, and LIMIT, " + inFrom + numberGroups + "with those clauses, in a SELECT around it, whose ORDER BY ends with those terms too if it has a LIMIT")
	}
}

// noWindowInSubquery refuses a window function in a subquery that is a value or the values of IN. read
// reports whether an expression or ORDER BY reads the function there.
func (r *recognizer) noWindowInSubquery(read bool) {
	alone := " a statement of its own, with the primary key or the terms of GROUP BY at the end of its ORDER BY if it has a LIMIT, "
	if read {
		alone += "where a SELECT around a subquery in FROM reads the window function, "
	}
	switch {
	case r.inBody:
		r.reject("window function in a subquery of IN; first run the subquery as" + alone + "and write its values in the list" + forEachRow)
	case r.inner.Present():
		r.reject("window function in a subquery; read the value in" + alone + "and bind it" + forEachRow)
	}
}

// distinctByWindow refuses a window function in the ORDER BY of a select with DISTINCT. SQLite computes the
// windows, keeps of each set of duplicates the first row in the order of the first window that has one, and
// then sorts by what that row has. Where no window has an order, its plan decides which row it keeps.
const distinctByWindow = "window function in the ORDER BY of SELECT DISTINCT; put the SELECT, without DISTINCT, ORDER BY, and LIMIT, in a subquery in FROM, " +
	"with an alias for each value of the list and each value that the ORDER BY reads, and row_number() OVER (PARTITION BY the list ORDER BY t) AS first, " +
	"where t is the terms of the first window that has some, those of its PARTITION BY before the others, and then the primary key, " +
	"and in a SELECT around it write WHERE first = 1, and the ORDER BY with an alias for each expression, then t, and any LIMIT; " +
	"with GROUP BY, read all this from the groups in a subquery in FROM, where its terms stand for the primary key"

// distinctWindow names the DISTINCT of the select core beside the result column x, a call over a window,
// with what to write instead, or gives "" if x is another expression, or a count of groups, which
// [recognizer.distinctGroups] names.
func distinctWindow(core *ast.SimpleSelect, x ast.Expr) string {
	c, ok := x.(*ast.FuncCall)
	if !ok || !callsWindow(c) || windowForm(c, core) != "" {
		return ""
	}
	numbers := asciiLower(dequote(c.Name)) == "row_number"
	switch {
	case !oneRow(core) && core.OrderBy != nil && slices.ContainsFunc(core.OrderBy.Terms, func(t *ast.OrderingTerm) bool { return windowIn(t.X) != nil }) && (!numbers || c.Over.Window.Partition.Present()):
		return distinctByWindow + "; compute a window function of the list in a subquery inside it, whose window is then the first"
	case core.GroupBy != nil && numbers && c.Over.Window.Partition.Present():
		return "DISTINCT with row_number and GROUP BY; put the groups in a subquery in FROM, number them in a SELECT around it, which is in a subquery in FROM too, and write DISTINCT, ORDER BY, and LIMIT in a SELECT around that, whose ORDER BY has its whole list if it has a LIMIT"
	case core.GroupBy != nil:
		return ""
	case oneRow(core):
		return "DISTINCT with a window function beside an aggregate; leave out both, since there is one row, or, where a UNION or a SELECT around it needs the column, write the value of the window function for that row, such as 1 for count(*) over (), and apply a LIMIT in the application"
	case numbers && !c.Over.Window.Partition.Present():
		return "DISTINCT with row_number; leave out DISTINCT, since no two rows have the same number"
	}
	return "DISTINCT with a window function; put the SELECT, without DISTINCT, ORDER BY, and LIMIT, " + inFrom + "write DISTINCT and those clauses in a SELECT around it, whose ORDER BY has its whole list if it has a LIMIT"
}

// window reads the call c over a window, the whole value of a result column of the select core, which
// is the subquery of EXISTS if exists.
func (r *recognizer) window(core *ast.SimpleSelect, exists bool, c *ast.FuncCall) Expression {
	if what := quotingName(c.Name); what != "" {
		r.reject(what)
	}
	if what := windowForm(c, r.core); what != "" {
		r.reject(what)
	}
	w := Window{Function: WindowCount}
	if asciiLower(dequote(c.Name)) == "row_number" {
		w.Function = WindowRowNumber
	}
	r.windowPlace(core, exists, w.Function)
	at := r.at()
	r.accept(c)
	r.take(c.Name)
	r.take(c.LParen)
	switch {
	case w.Function == WindowCount && !c.Star.Present():
		r.reject("count without *; write count(*) over ()")
	case w.Function == WindowCount:
		r.take(c.Star)
	case c.Distinct.Present() && r.isNext(c.Distinct):
		r.reject(distinctInCall(c.Distinct, ""))
	case len(c.Args) > 0:
		r.reject("wrong number of arguments")
	}
	r.take(c.RParen)
	r.accept(c.Over)
	r.take(c.Over.Over)
	r.take(c.Over.LParen)
	var terms []Expression
	if o := c.Over.Window; o != nil && w.Function == WindowRowNumber {
		r.accept(o)
		if o.Partition.Present() {
			r.take(o.Partition)
			r.take(o.PartitionBy)
			for i, x := range o.PartitionExprs {
				if i > 0 {
					r.take(o.PartitionCommas[i-1])
				}
				terms = append(terms, r.windowTerm(x, at, false))
			}
			w.Partitions = len(terms)
		}
		r.accept(o.OrderBy)
		r.take(o.OrderBy.Order)
		r.take(o.OrderBy.By)
		for i, term := range o.OrderBy.Terms {
			if i > 0 {
				r.take(o.OrderBy.Commas[i-1])
			}
			r.accept(term)
			terms = append(terms, r.windowTerm(term.X, at, len(o.OrderBy.Terms) == 1))
			if term.Order.Present() {
				r.take(term.Order)
			}
			if term.Nulls.Present() && r.isNext(term.Nulls) {
				r.reject(nullsInWindow(terms[len(terms)-1], term.Order.Kind == token.Desc, isWord(term.Which, "last")))
			}
			w.Descending = append(w.Descending, term.Order.Kind == token.Desc)
		}
	}
	r.take(c.Over.RParen)
	return Expression{Kind: ExprWindow, Window: w, Operands: terms, Span: spanOf(c)}
}

// nullsInWindow refuses NULLS FIRST, or NULLS LAST if last, after the term e of the ORDER BY of a window, with what
// to write instead. No condition takes IS NULL after it.
func nullsInWindow(e Expression, descending, last bool) string {
	const name = "NULLS FIRST or NULLS LAST in a window; "
	switch {
	case descending == last:
		return name + "leave it out, since NULL sorts first in ascending order and last in descending order without it"
	case e.Kind == ExprIsNull:
		return name + "leave it out, since IS NULL and IS NOT NULL never give NULL"
	case e.Kind == ExprLike:
		return name + "put a term before this one, (the text || the pattern) IS NULL for NULLS LAST and IS NOT NULL for NULLS FIRST, with the escape character, if there is one, after another ||, and CAST(... AS TEXT) around what is no text"
	case e.Kind == ExprCompare || e.Kind == ExprIn:
		return name + "put a term before this one, CASE WHEN the condition THEN 0 WHEN its opposite THEN 0 ELSE 1 END for NULLS LAST, and with ELSE -1 for NULLS FIRST"
	}
	return name + "put a term before this one, IS NULL of it for NULLS LAST and IS NOT NULL for NULLS FIRST"
}

// aggregateInWindow refuses a window with an aggregate in a select without GROUP BY, which can be its only one.
const aggregateInWindow = "aggregate in a window; write 1 in place of the window function, and select the aggregate as a column of its own, since there is one row, and apply a LIMIT in the application"

// windowTerm reads the term x of the PARTITION BY or the ORDER BY of the window whose call is at the
// offset at. only reports whether it is all of the ORDER BY.
func (r *recognizer) windowTerm(x ast.Expr, at int, only bool) Expression {
	start := r.at()
	e, _ := r.sortExpression(x)
	switch {
	case e.HasAggregate():
		panic(stop{&NotSupportedError{What: aggregateInWindow, Offset: at}})
	case e.Random() && r.core.Limit != nil:
		panic(stop{&NotSupportedError{What: "randomblob in a window; leave out LIMIT, select the value as a column, and number and limit the rows in the application", Offset: start}})
	case e.Random():
		panic(stop{&NotSupportedError{What: "randomblob in a window; select the value as a column, and number the rows in the application", Offset: start}})
	case !e.HasColumn() && only:
		panic(stop{&NotSupportedError{What: "constant as the ORDER BY of a window; write the columns of the primary key in its place", Offset: start}})
	case !e.HasColumn():
		// SQLite reads an integer there as a constant too, and not as the position of a result column.
		panic(stop{&NotSupportedError{What: "constant in a window; leave it out, since it orders and separates no rows", Offset: start}})
	}
	return e
}
