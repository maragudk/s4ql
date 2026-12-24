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

// besideAggregate refuses a window function in a select with an aggregate and no GROUP BY.
const besideAggregate = "window function beside an aggregate without GROUP BY; leave it out, since there is one row, and apply a LIMIT in the application"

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
		case oneRow(core) && (callsAggregate(c) || readsColumn(c)):
			return "window function over an aggregate without GROUP BY; select the aggregate, and for min or max a column of its row with IS NOT NULL, ORDER BY, and LIMIT 1, each in a statement of its own, in the same transaction, and compute the value and apply a LIMIT in the application"
		case oneRow(core):
			return besideAggregate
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

// readsColumn reports whether an argument or the FILTER of the call c has a column.
func readsColumn(c *ast.FuncCall) bool {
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
	if r.inResult && !r.inSort && !r.inHaving && !r.inAgg {
		if r.core != nil && r.core.Distinct.Kind == token.Distinct {
			r.reject("window function in an expression with DISTINCT; leave out DISTINCT and any LIMIT, select it as a column of its own, and compute with it, drop the duplicates, and order and limit the rows in the application")
		}
		if r.core != nil && r.core.OrderBy != nil {
			r.reject("window function in an expression; select it as a column of its own, and compute with it in the application, which also orders and limits the rows if they come in the order of the expression")
		}
		r.reject("window function in an expression; select it as a column of its own, and compute with it in the application")
	}
	r.reject("window function outside the select list; select it as a column of its own, and filter or compute with it in the application")
}

// WindowCountInOrder refuses count(*) over () as a term of ORDER BY, by its text, its alias, or its position.
const WindowCountInOrder = "count(*) over () in ORDER BY; leave it out, since every row has the same count"

// noWindowOrder refuses the term x of an ORDER BY, which is next, if it has a call over a window. An alias of
// one inside a larger term can be a column too, which only the table tells.
func (r *recognizer) noWindowOrder(x ast.Expr) {
	c, ok := x.(*ast.FuncCall)
	if !ok || !callsWindow(c) || !r.isNext(c.Name) {
		if usesWindow(x) {
			r.reject("expression with a window function in ORDER BY; leave out ORDER BY, with any LIMIT and DISTINCT, select the window function and the other values that ORDER BY reads, and order, limit, and drop duplicates in the application")
		}
		return
	}
	if oneRow(r.core) {
		r.reject(besideAggregate)
	}
	if what := windowForm(c, r.core); what != "" {
		r.reject(what)
	}
	if asciiLower(dequote(c.Name)) == "count" {
		r.reject(WindowCountInOrder)
	}
	if r.core != nil && r.core.GroupBy != nil {
		r.windowPlace(r.core, false, WindowRowNumber)
	}
	r.reject("window function in ORDER BY; select it with an alias, and order by the alias")
}

// usesWindow reports whether x has a call over a window outside every subquery.
func usesWindow(x ast.Expr) bool {
	found := false
	ast.Walk(x, func(n ast.Node) bool {
		c, ok := n.(*ast.FuncCall)
		found = found || ok && callsWindow(c)
		_, inner := n.(*ast.SimpleSelect)
		return !found && !inner
	})
	return found
}

// WindowAliasInOrder refuses a larger term of ORDER BY that names a window function by its alias. Inside a term
// SQLite takes a column of the name first, which only the table tells.
const WindowAliasInOrder = "expression with the alias of a window function in ORDER BY; leave out ORDER BY, with any LIMIT and DISTINCT, select the values that it reads, and order, limit, and drop duplicates in the application, or give the function another alias if the name is that of a column"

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
		r.reject("window function in the list of EXISTS; write 1 in place of it, since the list is not computed")
	case r.inner.Present():
		r.reject("window function in a subquery; read the value in a statement of its own, and bind it")
	case core.From == nil:
		r.reject("window function without FROM; write 1 in place of it")
	case core.GroupBy != nil && f == WindowRowNumber && core.Limit != nil:
		r.reject("row_number with GROUP BY; leave out LIMIT, put the terms of its window in ORDER BY, and number and limit the groups in the application")
	case core.GroupBy != nil && f == WindowRowNumber:
		r.reject("row_number with GROUP BY; put the terms of its window in ORDER BY, and number the groups in the application")
	}
}

// distinctWindow names the DISTINCT of the select core beside the result column x, a call over a window,
// with what to write instead, or gives "" if x is another expression, or a count of groups, which
// [recognizer.distinctGroups] names.
func distinctWindow(core *ast.SimpleSelect, x ast.Expr) string {
	c, ok := x.(*ast.FuncCall)
	if !ok || !callsWindow(c) || windowForm(c, core) != "" {
		return ""
	}
	switch {
	case core.GroupBy != nil:
		return ""
	case oneRow(core):
		return "DISTINCT with a window function beside an aggregate; leave out both, since there is one row, and apply a LIMIT in the application"
	case asciiLower(dequote(c.Name)) != "row_number" && len(core.Columns) == 1 && core.Limit != nil:
		return "DISTINCT with count(*) over () alone; select count(*) without OVER and without LIMIT, and leave the row out in the application if the count is 0 or the LIMIT leaves it out"
	case asciiLower(dequote(c.Name)) != "row_number" && len(core.Columns) == 1:
		return "DISTINCT with count(*) over () alone; select count(*) without OVER, which gives 0 where this gives no row"
	case asciiLower(dequote(c.Name)) != "row_number":
		return "DISTINCT with count(*) over (); leave out the count, and select count(*) in a statement of its own, in the same transaction"
	case !c.Over.Window.Partition.Present():
		return "DISTINCT with row_number; leave out DISTINCT, since no two rows have the same number"
	case core.Limit != nil:
		return "DISTINCT with row_number; leave out DISTINCT and LIMIT, and drop the duplicates and limit the rows in the application"
	}
	return "DISTINCT with row_number; leave out DISTINCT, and drop the duplicates in the application"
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
				r.reject("NULLS FIRST or NULLS LAST in a window; put a term before this one, IS NULL of it for NULLS LAST and IS NOT NULL for NULLS FIRST")
			}
			w.Descending = append(w.Descending, term.Order.Kind == token.Desc)
		}
	}
	r.take(c.Over.RParen)
	return Expression{Kind: ExprWindow, Window: w, Operands: terms, Span: spanOf(c)}
}

// windowTerm reads the term x of the PARTITION BY or the ORDER BY of the window whose call is at the
// offset at. only reports whether it is all of the ORDER BY.
func (r *recognizer) windowTerm(x ast.Expr, at int, only bool) Expression {
	start := r.at()
	e, _ := r.sortExpression(x)
	switch {
	case e.HasAggregate():
		panic(stop{&NotSupportedError{What: "aggregate in a window; write 1 in place of the window function, and select the aggregate as a column of its own, since there is one row, and apply a LIMIT in the application", Offset: at}})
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
