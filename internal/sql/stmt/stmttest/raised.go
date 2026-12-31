package stmttest

import (
	"errors"
	"fmt"
	"iter"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/sql/ast"
	"maragu.dev/s4ql/internal/sql/parser"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/token"
)

// Raised is a statement written again, from its own text, so that SQLite says where an operator has a value
// that s4ql gives an error for: each operator that can fail stands in a CASE that raises the error of the
// operator, and the conditions of a WHERE stand in one that tests them in the order of the text. It holds
// every statement that the parser reads, whatever its form, because it changes nothing but its operators:
// it is what judges a statement that no model of its own holds.
type Raised struct {
	src   string
	root  *ast.Statement
	limit int
	// Operators of the statement that can fail, in the order in which SQLite computes them for a row.
	Operators []RaisedOperator
	number    map[ast.Node]int
	variables map[ast.Node]int
	// parameters has the number of each name, and largest is the largest number so far.
	parameters map[string]int
	largest    int
	// operands are the literals and the parameters inside an operator.
	operands map[ast.Node]bool
	// around has the select around a body, by the WHERE of the body.
	around map[*ast.Where]around
	// bodies has every body in FROM whose columns are columns alone, and that has no LIMIT.
	bodies map[*ast.SimpleSelect]bool
	// sources has what each column reads from, where the text says it, and tables every one of the statement.
	sources map[*ast.ColumnRef]*source
	tables  []*source
	// conditionsOf are those that AND joins in a WHERE or an ON, each with the sources of its select.
	conditionsOf []scopedCondition
	// joined has the conditions of every ON by the WHERE of their select, whose joins are inner ones, and whereOf that
	// WHERE by each of those ONs.
	joined  map[*ast.Where][]ast.Expr
	whereOf map[*ast.JoinOn]*ast.Where
	// extremes has the one min or max of a select by its WHERE.
	extremes map[*ast.Where]extreme
	// runs has every body in FROM that s4ql can run as a select of its own.
	runs map[*ast.Select]bool
	// returning is set while collect is in a RETURNING.
	returning bool
	// only is the message of the one error that a text raises, or "" for every one.
	only string
	// Tied are the offsets of the sums whose ORDER BY in the call leaves rows tied. The texts have none for them, so that
	// [AnyOrder] finds them.
	Tied map[int]bool
}

// extreme is the column of the one min or max that a select computes over the rows of from, as [extremeOf] gives it.
type extreme struct {
	column *ast.ColumnRef
	from   *ast.FromItem
}

// source is a table in a FROM, or that of a write, by its name and by the name that a column has before its dot. A body
// has no table.
type source struct {
	table, name string
}

// scopedCondition is a condition with the sources of the select, the update, or the delete that it stands in.
type scopedCondition struct {
	x       ast.Expr
	sources []*source
}

// around is the WHERE of a select around a body, and the text of each column of the body that is a column alone.
type around struct {
	where   *ast.Where
	columns map[string]string
	// streamed is set for a body that s4ql runs as a select of its own, and does not merge.
	streamed bool
}

// RaisedOperator is an operator of a [Raised].
type RaisedOperator struct {
	Kind      stmt.ExpressionKind
	Function  stmt.Function
	Aggregate stmt.Aggregate
	// Constant reports whether it has no column, so that SQLite can compute it before it reads a row.
	Constant bool
	// First reports whether s4ql computes it before it reads a row, also for a LIMIT of 0: it has no column, and stands
	// in a WHERE, an ON, or a SET, in no OR, and in no select inside the statement.
	First bool
	// Result reports whether it stands in a result column of the statement, which s4ql computes for a row alone.
	Result bool

	node ast.Node
	// whole is the largest expression that holds it, if that has no column and no subquery, or nil.
	whole ast.Node
}

// raisedCode finds the error that the text of a [Raised] gives: the operator, and the code of [walk.quirkCode].
var raisedCode = regexp.MustCompile(`s4ql code (\d+) (\d+) here(?:: (.*) found)?`)

// rowsCode is the code of a scalar subquery that gives a second row.
const rowsCode = 6

// Raise reads the statement of src, under a limit of bytes for a text, or none where it is 0.
func Raise(src string, limit int) (*Raised, error) {
	root, _, err := parser.Parse(src)
	if err != nil {
		return nil, err
	}
	if root == nil {
		return nil, errors.New("no statement")
	}
	r := &Raised{src: src, root: root, limit: limit, number: map[ast.Node]int{}, variables: map[ast.Node]int{}, parameters: map[string]int{}, operands: map[ast.Node]bool{}, around: map[*ast.Where]around{}, bodies: map[*ast.SimpleSelect]bool{}, sources: map[*ast.ColumnRef]*source{}, joined: map[*ast.Where][]ast.Expr{}, whereOf: map[*ast.JoinOn]*ast.Where{}, extremes: map[*ast.Where]extreme{}, runs: map[*ast.Select]bool{}}
	r.collect(root, nil, false, nil)
	r.bodiesIn()
	r.locate(root, nil)
	switch root.Cmd.(type) {
	case *ast.Insert:
	case *ast.Update, *ast.Delete:
		// Every select in it is one inside the statement.
		r.firsts(root, 1, false, nil)
	default:
		r.firsts(root, 0, false, nil)
	}
	return r, nil
}

// firsts marks the operators below n that are [RaisedOperator.First] and [RaisedOperator.Result]. waits is set where n
// stands in an OR, selects is the number of selects around n, where an update or a delete counts as one, and part is the
// WHERE, the ON, the SET, or the result column of the statement that n stands in, or nil.
func (r *Raised) firsts(n ast.Node, selects int, waits bool, part ast.Node) {
	switch n := n.(type) {
	case *ast.Select:
		selects++
	case *ast.Binary:
		waits = waits || n.Op.Kind == token.Or
	case *ast.Where, *ast.JoinOn, *ast.Assignment, *ast.ResultColumn:
		if part == nil && selects < 2 {
			part = n
		}
	}
	if i, ok := r.number[n]; ok {
		op := &r.Operators[i]
		_, op.Result = part.(*ast.ResultColumn)
		op.First = part != nil && !op.Result && selects < 2 && !waits && op.whole != nil && !draws(op.whole)
	}
	for _, c := range ast.Children(n) {
		r.firsts(c, selects, waits, part)
	}
}

// parameter gives the number that SQLite gives the parameter that is written as text, after those before it: a ? has
// the one after the largest so far, ?3 has 3, and a name has one number at each place.
func (r *Raised) parameter(text string) int {
	n, ok := r.parameters[text]
	if !ok || text == "?" {
		var err error
		if n, err = strconv.Atoi(text[1:]); text[0] != '?' || err != nil {
			n = r.largest + 1
		}
		r.parameters[text] = n
	}
	r.largest = max(r.largest, n)
	return n
}

// locate finds the sources of the columns below n, whose selects around have the sources around, the innermost last.
func (r *Raised) locate(n ast.Node, around [][]*source) {
	within := func(sources ...*source) {
		r.tables = append(r.tables, sources...)
		around = append(slices.Clone(around), sources)
	}
	switch n := n.(type) {
	case *ast.SimpleSelect:
		var sources []*source
		if n.From != nil {
			for _, item := range n.From.Items {
				s := &source{}
				if t, ok := item.Source.(*ast.TableSource); ok {
					s.table = unquoted(t.Name.Name.Text)
				}
				if s.name = s.table; item.Alias.Present() {
					s.name = unquoted(item.Alias.Text)
				}
				sources = append(sources, s)
			}
		}
		within(sources...)
		if c := extremeOf(n); c != nil && n.Where != nil {
			r.extremes[n.Where] = extreme{column: c, from: n.From.Items[0]}
		}
		if on := innerOn(n); on != nil && n.Where != nil {
			r.joined[n.Where] = on
			for _, item := range n.From.Items {
				if on, ok := item.Constraint.(*ast.JoinOn); ok {
					r.whereOf[on] = n.Where
				}
			}
		}
	case *ast.Update:
		within(&source{table: unquoted(n.Table.Name.Name.Text), name: unquoted(n.Table.Name.Name.Text)})
	case *ast.Delete:
		within(&source{table: unquoted(n.Table.Name.Name.Text), name: unquoted(n.Table.Name.Name.Text)})
	case *ast.Where:
		r.tested(n.X, around)
	case *ast.JoinOn:
		r.tested(n.X, around)
	case *ast.ColumnRef:
		for _, sources := range slices.Backward(around) {
			if !n.Table.Present() {
				if len(sources) == 1 {
					r.sources[n] = sources[0]
				}
				break
			}
			if at := slices.IndexFunc(sources, func(s *source) bool { return s.name == unquoted(n.Table.Text) }); at >= 0 {
				r.sources[n] = sources[at]
				break
			}
		}
	}
	for _, c := range ast.Children(n) {
		r.locate(c, around)
	}
}

// tested adds the conditions of x, a WHERE or an ON inside the selects around, to those of r.
func (r *Raised) tested(x ast.Expr, around [][]*source) {
	if len(around) == 0 {
		return
	}
	for _, x := range split(x) {
		r.conditionsOf = append(r.conditionsOf, scopedCondition{x: x, sources: around[len(around)-1]})
	}
}

// collect the operators below n, those of its operands first, and the parameters. whole is the largest
// expression without a column that holds n, inside is set where n is an operand of an expression with one, and or is
// the largest OR that holds n in its select, or nil. In a RETURNING, s4ql computes a part without a column before the
// first row, so there no expression with one holds n.
func (r *Raised) collect(n ast.Node, whole ast.Node, inside bool, or ast.Expr) {
	if _, ok := n.(*ast.Returning); ok {
		r.returning = true
		defer func() { r.returning = false }()
	}
	if _, ok := n.(*ast.Select); ok {
		or = nil
	}
	if b, ok := n.(*ast.Binary); ok && or == nil && b.Op.Kind == token.Or {
		or = b
	}
	_, branch := n.(*ast.When)
	switch x, ok := n.(ast.Expr); {
	case branch:
		// A part of a CASE, which s4ql computes only if it comes to it.
	case !ok:
		whole, inside = nil, false
	case whole == nil && !inside && !tests(x) && !varies(x):
		whole = x
	}
	if v, ok := n.(*ast.Variable); ok {
		r.variables[v] = r.parameter(v.Name.Text)
	}
	for _, c := range ast.Children(n) {
		x, ok := n.(ast.Expr)
		r.collect(c, whole, !r.returning && (inside || ok && whole == nil && !tests(x)), or)
	}
	if op, ok := operatorOf(n); ok {
		r.number[n] = len(r.Operators)
		ast.Walk(n, func(n ast.Node) bool {
			switch n.(type) {
			case *ast.Variable, *ast.Literal:
				r.operands[n] = true
			case *ast.Select:
				return false
			}
			return true
		})
		if whole != nil && or != nil && !joinsTexts(whole) {
			// The first row that reaches a side of an OR has its constants computed, or, where no column stands in the OR
			// outside its subqueries, the statement. SQLite does not take the text of an OR with a correlated one.
			if whole = nil; !names(or) && !draws(or) {
				whole = or
			}
		}
		r.Operators = append(r.Operators, RaisedOperator{Kind: op.Kind, Function: op.Function, Aggregate: op.Aggregate, Constant: !varies(n), node: n, whole: whole})
	}
}

// names reports whether n names a column, or has an aggregate, outside a subquery.
func names(n ast.Node) bool {
	found := false
	ast.Walk(n, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.Select:
			return false
		case *ast.ColumnRef:
			found = true
		case *ast.FuncCall:
			if _, ok := aggregateOf(n); ok {
				found = true
			}
		}
		return !found
	})
	return found
}

// joinsTexts reports whether n has a concatenation.
func joinsTexts(n ast.Node) bool {
	found := false
	ast.Walk(n, func(n ast.Node) bool {
		if b, ok := n.(*ast.Binary); ok && b.Op.Kind == token.Concat {
			found = true
		}
		return !found
	})
	return found
}

// bodiesIn finds the body in the FROM of each select.
func (r *Raised) bodiesIn() {
	ctes, places := map[string]*ast.CTE{}, map[string]int{}
	ast.Walk(r.root, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CTE:
			ctes[strings.ToLower(n.Name.Text)] = n
		case *ast.TableSource:
			places[strings.ToLower(n.Name.Name.Text)]++
		}
		return true
	})
	ast.Walk(r.root, func(n ast.Node) bool {
		sel, ok := n.(*ast.SimpleSelect)
		if !ok || sel.From == nil {
			return true
		}
		if len(sel.From.Items) > 1 {
			for _, item := range sel.From.Items {
				// The rows on the right of a left join come before its ON, so an error in them does too.
				left := item.Join != nil && slices.ContainsFunc(item.Join.Words, func(w ast.Token) bool { return strings.EqualFold(w.Text, "left") })
				switch from := item.Source.(type) {
				case *ast.SubquerySource:
					r.runs[from.Select] = left || apart(from.Select)
				case *ast.TableSource:
					name := strings.ToLower(from.Name.Name.Text)
					if c := ctes[name]; c != nil {
						r.runs[c.Select] = left || places[name] > 1 || apart(c.Select)
					}
				}
			}
			return true
		}
		var body *ast.Select
		switch from := sel.From.Items[0].Source.(type) {
		case *ast.SubquerySource:
			body = from.Select
		case *ast.TableSource:
			if c := ctes[strings.ToLower(from.Name.Name.Text)]; c != nil {
				body = c.Select
				if c.Columns != nil {
					// The names of the columns are not those of the body.
					return true
				}
			}
		}
		if body == nil || body.With != nil || body.Compounds != nil {
			return true
		}
		inner, ok := body.First.(*ast.SimpleSelect)
		if !ok || inner.From == nil {
			return true
		}
		a := around{where: sel.Where, columns: map[string]string{},
			streamed: inner.Distinct.Present() || inner.GroupBy != nil || inner.Having != nil || inner.Limit != nil}
		alone := true
		for _, c := range inner.Columns {
			ast.Walk(c, func(n ast.Node) bool {
				if f, ok := n.(*ast.FuncCall); ok {
					_, aggregate := aggregateOf(f)
					a.streamed = a.streamed || aggregate || f.Over != nil
				}
				return true
			})
			x, ok := c.Expr.(*ast.ColumnRef)
			if !ok {
				alone = false
				continue
			}
			name := x.Column.Text
			if c.Alias.Present() {
				name = c.Alias.Text
			}
			a.columns[unquoted(name)] = r.src[x.Bounds().Start:x.Bounds().End]
		}
		r.runs[body] = a.streamed
		r.bodies[inner] = alone && inner.Limit == nil
		if sel.Where != nil && inner.Where != nil {
			r.around[inner.Where] = a
		}
		return true
	})
}

// apart reports whether s4ql runs the body of a join by itself, and so computes what nothing names. It writes a body
// of one table into the join otherwise.
func apart(body *ast.Select) bool {
	s, ok := body.First.(*ast.SimpleSelect)
	if !ok || body.With != nil || body.Compounds != nil || s.From == nil || len(s.From.Items) > 1 ||
		s.Distinct.Present() || s.GroupBy != nil || s.Having != nil || s.Limit != nil {
		return true
	}
	if _, table := s.From.Items[0].Source.(*ast.TableSource); !table {
		return true
	}
	return slices.ContainsFunc(s.Columns, func(c *ast.ResultColumn) bool {
		found := false
		ast.Walk(c, func(n ast.Node) bool {
			if f, ok := n.(*ast.FuncCall); ok {
				_, aggregate := aggregateOf(f)
				found = found || aggregate || f.Over != nil
			}
			return !found
		})
		return found
	})
}

// unquoted gives the name of the token text in lower case.
func unquoted(text string) string { return strings.ToLower(strings.Trim(text, "\"'`[]")) }

// columnIn gives the name of the column in the reference text, with its quotes and without the table before it.
func columnIn(text string) string {
	start, end := 0, byte(0)
	for i := range len(text) {
		switch c := text[i]; {
		case end != 0:
			if c == end {
				end = 0
			}
		case c == '[':
			end = ']'
		case c == '"' || c == '\'' || c == '`':
			end = c
		case c == '.':
			start = i + 1
		}
	}
	return text[start:]
}

// tests reports whether x is a condition, or what holds one in parentheses, whose sides s4ql computes each on
// its own.
func tests(x ast.Expr) bool {
	switch x := x.(type) {
	case *ast.Paren:
		return tests(x.X)
	case *ast.Binary:
		switch x.Op.Kind {
		case token.And, token.Or, token.EQ, token.NE, token.LT, token.LE, token.GT, token.GE:
			return true
		}
	case *ast.Is, *ast.NullTest, *ast.InList, *ast.InSelect, *ast.Like, *ast.Between:
		return true
	}
	return false
}

// draws reports whether n has a call that gives another value for each row.
func draws(n ast.Node) bool {
	found := false
	ast.Walk(n, func(n ast.Node) bool {
		if c, ok := n.(*ast.FuncCall); ok && strings.HasPrefix(unquoted(c.Name.Text), "random") {
			found = true
		}
		return !found
	})
	return found
}

// varies reports whether n has a column or a subquery, or is an aggregate.
func varies(n ast.Node) bool {
	found := false
	ast.Walk(n, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.ColumnRef, *ast.Subquery, *ast.Exists, *ast.InSelect:
			found = true
		case *ast.FuncCall:
			if _, ok := aggregateOf(n); ok {
				found = true
			}
		}
		return !found
	})
	return found
}

// aggregateOf gives the aggregate that n is, if it is one.
func aggregateOf(n *ast.FuncCall) (stmt.Aggregate, bool) {
	if n.Over != nil {
		return 0, false
	}
	switch unquoted(n.Name.Text) {
	case "sum":
		return stmt.AggSum, true
	case "avg":
		return stmt.AggAvg, true
	case "total":
		return stmt.AggTotal, true
	case "count":
		return stmt.AggCount, true
	case "min":
		return stmt.AggMin, len(n.Args) == 1
	case "max":
		return stmt.AggMax, len(n.Args) == 1
	}
	return 0, false
}

// place names the operand i of an operator in the text that [walk.quirkCode] writes for it.
func place(i int) string { return fmt.Sprintf(`"s4ql operand %v"`, i) }

// operatorOf gives the operator that n is, with [place] for each operand, if it is one that can fail.
func operatorOf(n ast.Node) (stmt.Expression, bool) {
	e := stmt.Expression{Span: stmt.Span{Start: n.Bounds().Start, End: n.Bounds().End}}
	operands := func(n int) (stmt.Expression, bool) {
		for i := range n {
			e.Operands = append(e.Operands, stmt.Expression{Kind: stmt.ExprColumn, Column: stmt.Name{Raw: place(i), Value: strings.Trim(place(i), `"`)}})
		}
		return e, true
	}
	switch n := n.(type) {
	case *ast.Subquery:
		e.Kind = stmt.ExprSubquery
		return e, true
	case *ast.Unary:
		if _, literal := n.X.(*ast.Literal); n.Op.Kind != token.Minus || literal {
			return e, false
		}
		e.Kind = stmt.ExprNegate
		return operands(1)
	case *ast.Binary:
		if n.Op.Kind == token.Ptr {
			e.Kind, e.Function = stmt.ExprCall, stmt.FuncJSON
			if n.Op.Text == "->>" {
				e.Function = stmt.FuncJSONValue
			}
			return operands(2)
		}
		for _, k := range []stmt.ExpressionKind{stmt.ExprAdd, stmt.ExprSubtract, stmt.ExprMultiply, stmt.ExprDivide, stmt.ExprConcat} {
			if n.Op.Text == k.String() {
				e.Kind = k
				return operands(2)
			}
		}
	case *ast.Cast:
		if n.Type == nil || len(n.Type.Names) != 1 {
			return e, false
		}
		name := n.Type.Names[0].Text
		if strings.EqualFold(name, "int") {
			name = "integer"
		}
		for f := stmt.FuncCastInteger; f <= stmt.FuncCastBlob; f++ {
			if strings.EqualFold(f.Cast().String(), name) {
				e.Kind, e.Function = stmt.ExprCall, f
				if of := castJSON(n); of != nil {
					field, _ := operatorOf(of)
					e.Operands = []stmt.Expression{field}
					return e, true
				}
				return operands(1)
			}
		}
	case *ast.FuncCall:
		if n.Over != nil || n.Star.Present() {
			return e, false
		}
		if a, ok := aggregateOf(n); ok {
			e.Kind, e.Aggregate = stmt.ExprAggregate, a
			if !a.Adds() {
				return e, false
			}
			return operands(len(n.Args))
		}
		for f := stmt.FuncLower; f <= stmt.FuncMax; f++ {
			if f.Cast() == 0 && strings.EqualFold(f.String(), unquoted(n.Name.Text)) && !f.Current() && !f.Chooses() {
				e.Kind, e.Function = stmt.ExprCall, f
				return operands(len(n.Args))
			}
		}
	}
	return e, false
}

// castJSON gives the ->> that n is a CAST of, or nil.
func castJSON(n *ast.Cast) *ast.Binary {
	if b, ok := n.X.(*ast.Binary); ok && b.Op.Kind == token.Ptr {
		return b
	}
	return nil
}

// RaisedForm says how [Raised.Text] writes a statement.
type RaisedForm struct {
	// Hard gives the operators that raise their errors, by their place in [Raised.Operators]. The others have
	// the value that SQLite gives them, and NULL where SQLite has an error too. Nil is every operator.
	Hard []int
	// AsPlanned leaves the conditions of a WHERE as they stand, for SQLite to test in the order that it likes.
	AsPlanned bool
	// WhereFirst has the WHERE of a select with inner joins tested before the conditions of their ONs that find no row by a
	// key, as s4ql tests a row of the last table.
	WhereFirst bool
	// Failing has the WHERE of the statement itself keep a row that a condition fails for, where the conditions before it
	// are true. [Raised.Keyed] alone reads it.
	Failing bool
	// Exhausted has EXISTS read every row of its select.
	Exhausted bool
	// Late has SQLite compute an operator without a column for each row that reaches it, where it would else
	// compute it before any row.
	Late bool
	// Once reports whether the text of a select in parentheses runs alone: one that names no column of the select
	// around it, which s4ql runs once, before the rows. Nil is none.
	Once func(src string) bool
	// Keys gives the columns of the key of a table and of each of its indexes, in lower case and in their order. A
	// condition that compares one of them with one value for the statement chooses the rows that an access reads, where
	// an equality pins each column before it, and so guards the conditions before it. Nil is none.
	Keys func(table string) [][]string
	// Any has an EXISTS that a row makes true without an error raise none, since the order in which s4ql reads its
	// rows says whether it reaches one with an error before that. So does the WHERE of a select of one min or max that
	// Keys lets s4ql read by the end of a key, where a row with a value passes it.
	Any bool
	// Likes has a subquery check each LIKE of its WHERE that is in no OR, and whose pattern and escape character have
	// no column, before it reads a row.
	Likes bool
	// Quiet reports whether the text of a select has an error of SQLite. A LIKE whose pattern or escape character has one
	// whatever the rows are is NULL, and a name in an ORDER BY is that of a column of a * where the text with it has none.
	// Nil leaves both as they are.
	Quiet func(src string) bool
	// Escapes has a LIKE give NULL for a row whose escape character is not one character.
	Escapes bool
	// Sorted leaves out the LIMIT of the statement itself, as for one whose rows s4ql sorts before it gives the first.
	Sorted bool
	// Windowed has [Raised.Demands] leave out what [Raised.Windowed] does.
	Windowed bool
	// Totals has SQLite add the integers of each sum in two halves, so that none overflows: a sum that is no integer of
	// 64 bits is NULL. An avg and a total are as in SQLite, for which no order overflows.
	Totals bool

	// failing has the WHERE that is written keep the rows of [RaisedForm.Failing].
	failing bool
	// unrested leaves out the conditions of the ONs of the statement itself that name its last table and find no row by a
	// key, which s4ql tests after the WHERE.
	unrested bool
	// columns are the texts that stand for the columns of a body, by their name in lower case.
	columns map[string]string
	// nulls has an operator that does not raise its error give NULL instead.
	nulls bool
	// behind is what comes after the last result column of the statement.
	behind string
	// last is a condition of a WHERE that is tested after every other of it, which raise nothing, or nil.
	last ast.Expr
	// memo has the text of each node that one text has written, by the node and the form.
	memo map[string]string
}

// soft is f with no operator that raises its error.
func (f RaisedForm) soft() RaisedForm {
	f.Hard = []int{}
	return f
}

// quiet is f with NULL where an operator would raise its error.
func (f RaisedForm) quiet() RaisedForm {
	f = f.soft()
	f.nulls = true
	return f
}

// Text of the statement, whose parameters have numbers.
func (r *Raised) Text(f RaisedForm) string { return r.text(r.root, f) }

// LongLiteral reports whether a text or a blob that stands in the statement is over the length limit.
func (r *Raised) LongLiteral() bool {
	found := false
	ast.Walk(r.root, func(n ast.Node) bool {
		if l, ok := n.(*ast.Literal); ok && r.limit > 0 {
			switch text := l.Value.Text; l.Value.Kind {
			case token.String:
				found = found || len(strings.ReplaceAll(text, "''", "'"))-len("''") > r.limit
			case token.Blob:
				found = found || (len(text)-len("x''"))/2 > r.limit
			}
		}
		return !found
	})
	return found
}

// Alone gives, for the operator at the place i that is part of an expression without a column, the select of
// that expression alone, which s4ql computes once, before it reads a row, or "".
func (r *Raised) Alone(i int) string {
	if r.Operators[i].whole == nil {
		return ""
	}
	return "select " + r.text(r.Operators[i].whole, RaisedForm{Hard: []int{i}})
}

// Dues gives the texts of the statement s, that of r, which each fail where the operator at the place i does for a row
// that s4ql computes it for: in the orders in which s4ql can come to it, in each subquery alone, before a join looks up
// a row, and once for the statement.
func (r *Raised) Dues(i int, s stmt.Statement) []string {
	hard := []int{i}
	texts := []string{r.Text(RaisedForm{Hard: hard}), r.Text(RaisedForm{Hard: hard, Exhausted: true})}
	if sel, ok := s.(*stmt.Select); ok && sel.Body != nil && sel.OrderBy != nil {
		// s4ql sorts what a body gives, also where that is in the order.
		texts = append(texts, r.Text(RaisedForm{Hard: hard, Sorted: true}))
	}
	if !r.Operators[i].Constant {
		texts = append(texts, r.Text(RaisedForm{Hard: hard, AsPlanned: true}))
	}
	if len(r.joined) > 0 {
		texts = append(texts, r.Text(RaisedForm{Hard: hard, WhereFirst: true}))
	}
	texts = append(append(texts, r.Subqueries(i)...), r.Lookups(i)...)
	if r.Operators[i].Kind == stmt.ExprSubquery {
		// One that names nothing around it runs before a row is read, whatever stands beside it.
		texts = append(texts, "select "+r.text(r.Operators[i].node, RaisedForm{Hard: hard}))
	}
	if alone := r.Alone(i); alone != "" {
		texts = append(texts, alone)
	}
	return texts
}

// LikeDues is [Raised.Dues] for the errors of a LIKE, which SQLite gives itself.
func (r *Raised) LikeDues() []string {
	return append(append(r.Queries(), r.LikeLookups()...), r.Text(RaisedForm{Hard: []int{}, Likes: true}))
}

// SortedWhole gives the select src with a unary plus before each column that its ORDER BY names, or gives the number
// of, so that SQLite sorts all of its rows, whatever order it reads them in. It is src if there is none. In an expression, SQLite
// takes a column of the table before an alias of the list, so an alias gives way to the column that it stands for.
func SortedWhole(src string) string {
	root, _, err := parser.Parse(src)
	if err != nil || root == nil {
		return src
	}
	s := (&Raised{root: root}).outer()
	if s == nil || s.OrderBy == nil {
		return src
	}
	for _, term := range slices.Backward(s.OrderBy.Terms) {
		x := term.X
		if l, ok := x.(*ast.Literal); ok && l.Value.Kind == token.Integer {
			// The number of a column of a *, or after one, says nothing here.
			i, err := strconv.Atoi(l.Value.Text)
			if err != nil || i < 1 || i > len(s.Columns) || slices.ContainsFunc(s.Columns[:i], func(c *ast.ResultColumn) bool { return c.Expr == nil }) {
				continue
			}
			x = s.Columns[i-1].Expr
		} else if name, ok := x.(*ast.ColumnRef); ok && !name.Table.Present() {
			if i := slices.IndexFunc(s.Columns, func(c *ast.ResultColumn) bool {
				return c.Alias.Present() && unquoted(c.Alias.Text) == unquoted(name.Column.Text)
			}); i >= 0 {
				x = s.Columns[i].Expr
			}
		}
		if _, ok := x.(*ast.ColumnRef); !ok {
			continue
		}
		at, of := term.X.Bounds(), x.Bounds()
		src = src[:at.Start] + "+" + src[of.Start:of.End] + src[at.End:]
	}
	return src
}

// Used gives those of the arguments args that the text src has a parameter for.
func Used(src string, args []any) []any {
	root, _, err := parser.Parse(src)
	if err != nil {
		return args
	}
	used := 0
	ast.Walk(root, func(n ast.Node) bool {
		if v, ok := n.(*ast.Variable); ok {
			if n, err := strconv.Atoi(v.Name.Text[1:]); err == nil {
				used = max(used, n)
			} else {
				used++
			}
		}
		return true
	})
	return args[:min(used, len(args))]
}

// Subqueries gives the text of every select in parentheses that holds the operator at the place i, each alone,
// the innermost last, and of every body that s4ql runs as a select of its own, which computes also what nothing reads. One that names a column of the select around it does not prepare.
func (r *Raised) Subqueries(i int) []string {
	return r.queries(r.Operators[i].node, RaisedForm{Hard: []int{i}})
}

// Windowed gives the operators, by their place in [Raised.Operators], that s4ql computes for every row before it gives the
// first of a select with a window function: all but those of the result columns that are in no window function and no
// aggregate, and that no term of the ORDER BY names. It computes these for the rows that a LIMIT keeps alone.
func (r *Raised) Windowed() []int {
	late := map[int]bool{}
	if s := r.outer(); s != nil {
		for at, c := range s.Columns {
			if s.OrderBy != nil && slices.ContainsFunc(s.OrderBy.Terms, func(t *ast.OrderingTerm) bool {
				name := r.src[t.X.Bounds().Start:t.X.Bounds().End]
				if strings.Trim(name, "0123456789") == "" {
					return name == fmt.Sprint(at+1)
				}
				return c.Alias.Present() && unquoted(name) == unquoted(c.Alias.Text)
			}) {
				continue
			}
			ast.Walk(c, func(n ast.Node) bool {
				if f, ok := n.(*ast.FuncCall); ok {
					if _, aggregate := aggregateOf(f); aggregate || f.Over != nil {
						return false
					}
				}
				if i, ok := r.number[n]; ok {
					late[i] = true
				}
				return true
			})
		}
	}
	places := []int{}
	for i := range r.Operators {
		if !late[i] {
			places = append(places, i)
		}
	}
	return places
}

// Bodies gives the text of every select, the whole statement first, that holds the operator at the place i, each alone. A body
// computes there what the statement around it reads of one row alone.
func (r *Raised) Bodies(i int) []string {
	var texts []string
	of := r.Operators[i].node.Bounds()
	ast.Walk(r.root, func(n ast.Node) bool {
		b := n.Bounds()
		if of.Start < b.Start || of.End > b.End {
			return false
		}
		if sel, ok := n.(*ast.Select); ok {
			texts = append(texts, r.text(sel, RaisedForm{Hard: []int{i}}))
		}
		return true
	})
	return texts
}

// Queries gives the text of every select in parentheses, each alone.
func (r *Raised) Queries() []string { return r.queries(nil, RaisedForm{Hard: []int{}}) }

// queries in parentheses that hold the node of, or every one if it is nil, each alone but for the WITH of the statement.
func (r *Raised) queries(of ast.Node, f RaisedForm) []string {
	var texts []string
	ast.Walk(r.root, func(n ast.Node) bool {
		if b := n.Bounds(); of != nil && (of.Bounds().Start < b.Start || of.Bounds().End > b.End) {
			return false
		}
		var sel *ast.Select
		switch n := n.(type) {
		case *ast.Subquery:
			sel = n.Select
		case *ast.Exists:
			sel = n.Select
		case *ast.InSelect:
			sel = n.Select
		case *ast.Select:
			if of != nil && r.runs[n] {
				sel = n
			}
		}
		if sel != nil {
			texts = append(texts, r.withBefore(sel, f)+r.text(sel, f))
		}
		return true
	})
	return texts
}

// withBefore gives a WITH of the common table expressions of the statement that come before the select sel, which can name them,
// or "" where there are none, or sel has a WITH of its own.
func (r *Raised) withBefore(sel *ast.Select, f RaisedForm) string {
	var with *ast.With
	switch s := r.root.Cmd.(type) {
	case *ast.SelectCmd:
		with = s.Select.With
	case *ast.Insert:
		with = s.With
	case *ast.Update:
		with = s.With
	case *ast.Delete:
		with = s.With
	}
	if with == nil || sel.With != nil {
		return ""
	}
	var before []string
	for _, c := range with.CTEs {
		if c.Bounds().End <= sel.Bounds().Start {
			before = append(before, r.text(c, f))
		}
	}
	if before == nil {
		return ""
	}
	return "with " + strings.Join(before, ", ") + " "
}

// Lookups gives, for the operator at the place i in a condition of the WHERE or of the ON of an inner join, the select of the tables up to
// the last that the condition names, with the conditions that name none after it: s4ql tests those before it looks up a
// row of the next table.
func (r *Raised) Lookups(i int) []string {
	return r.lookups(RaisedForm{Hard: []int{i}}, func(x ast.Expr, f RaisedForm) bool { return r.fails(x, f) })
}

// LikeLookups is [Raised.Lookups] for each LIKE with an ESCAPE, whose own error SQLite gives.
func (r *Raised) LikeLookups() []string {
	var texts []string
	seen := map[ast.Expr]bool{}
	for {
		var found ast.Expr
		more := r.lookups(RaisedForm{Hard: []int{}, Likes: true}, func(x ast.Expr, _ RaisedForm) bool {
			if found != nil || seen[x] || !escapes(x) {
				return false
			}
			found = x
			return true
		})
		if found == nil {
			return texts
		}
		seen[found] = true
		texts = append(texts, more...)
	}
}

// escapes reports whether x has a LIKE with an ESCAPE.
func escapes(x ast.Expr) bool {
	found := false
	ast.Walk(x, func(n ast.Node) bool {
		if l, ok := n.(*ast.Like); ok && l.EscapeX != nil {
			found = true
		}
		return !found
	})
	return found
}

// lookups gives, for the first condition of the WHERE and of the inner ONs of each join that fails is true for, the select that
// [Raised.Lookups] describes, in the form f.
func (r *Raised) lookups(f RaisedForm, fails func(ast.Expr, RaisedForm) bool) []string {
	var texts []string
	ast.Walk(r.root, func(n ast.Node) bool {
		sel, ok := n.(*ast.SimpleSelect)
		if !ok || sel.From == nil || len(sel.From.Items) < 2 {
			return true
		}
		items := sel.From.Items
		last := func(x ast.Expr) int {
			last, below := 0, map[ast.Node]bool{}
			ast.Walk(x, func(n ast.Node) bool {
				if q, ok := n.(*ast.Select); ok {
					ast.Walk(q, func(n ast.Node) bool { below[n] = true; return true })
				}
				if c, ok := n.(*ast.ColumnRef); ok {
					at := slices.IndexFunc(items, func(i *ast.FromItem) bool {
						name := i.Alias.Text
						if t, ok := i.Source.(*ast.TableSource); ok && name == "" {
							name = t.Name.Name.Text
						}
						return unquoted(name) == unquoted(c.Table.Text)
					})
					if at < 0 && !below[n] {
						at = len(items) - 1
					}
					last = max(last, at)
				}
				return true
			})
			return last
		}
		conditions := innerOn(sel)
		if sel.Where != nil {
			conditions = append(conditions, split(sel.Where.X)...)
		}
		at := slices.IndexFunc(conditions, func(x ast.Expr) bool { return fails(x, f) })
		if at < 0 || last(conditions[at]) == len(items)-1 {
			return true
		}
		upTo := last(conditions[at])
		text := "select 1 from "
		for _, item := range items[:upTo+1] {
			text += r.text(item, f) + " "
		}
		var tests, ofWhere []string
		for n, x := range conditions {
			if last(x) <= upTo {
				if tests = append(tests, "("+r.text(x, f)+")"); n >= len(innerOn(sel)) {
					ofWhere = append(ofWhere, tests[len(tests)-1])
				}
			}
		}
		orders := [][]string{tests}
		if on := tests[:len(tests)-len(ofWhere)]; len(on) > 0 && len(ofWhere) > 0 {
			// Those of the WHERE can come first.
			orders = append(orders, slices.Concat(ofWhere, on))
		}
		for _, tests := range orders {
			texts = append(texts, text+"where (case when "+strings.Join(tests, " then case when ")+" then 1"+strings.Repeat(" end", len(tests))+")")
		}
		return true
	})
	return texts
}

// Only gives r with texts that raise no error but that of message, as s4ql gives it: an operator that has another one
// for a row that is read before has it hide none.
func (r *Raised) Only(message string) *Raised {
	only := *r
	only.only = message
	return &only
}

// Raises reports whether the error of SQLite err is that of the message of [Raised.Only].
func (r *Raised) Raises(err string) bool {
	return err != "" && (err == r.only || r.Raised(err) == r.only)
}

// Raised gives the error of the operator that the text of r raised, as s4ql gives it, whose message is that of
// the error of SQLite, or "" where SQLite has an error of its own. It is the message of an evaluation error, or
// SQLite's own error, with its codes, where that is what s4ql gives too.
func (r *Raised) Raised(message string) string {
	found := raisedCode.FindStringSubmatch(message)
	if found == nil {
		return ""
	}
	i, _ := strconv.Atoi(found[1])
	code, _ := strconv.Atoi(found[2])
	if op := r.Operators[i]; found[3] != "" {
		// SQLite writes the path of its message in quotes.
		return "s4ql: " + strings.ReplaceAll(found[3], "''", "'") + castEnd(op.Function, op.node.Bounds().Start)
	}
	return r.message(i, code)
}

// message of the error of the code, of the operator at the place i.
func (r *Raised) message(i, code int) string {
	op := r.Operators[i]
	span := stmt.Span{Start: op.node.Bounds().Start, End: op.node.Bounds().End}
	switch code {
	case 0:
		return Failure{Kind: expr.ErrTooLong}.Own()
	case absoluteCode, malformedCode:
		return Failure{Kind: codeKind(code)}.Own()
	case rowsCode:
		return fmt.Sprintf("%v (at offset %v)", ErrSubqueryRows, span.Start)
	}
	return (&expr.Error{Kind: codeKind(code), Op: op.Kind, Function: op.Function, Aggregate: op.Aggregate, Span: span}).Error()
}

// text of the node n: its own, with that of each child in its place.
func (r *Raised) text(n ast.Node, f RaisedForm) string {
	if f.memo == nil {
		f.memo = map[string]string{}
	}
	// The functions of a form are the same within one text, but where one is taken out.
	key := fmt.Sprintf("%p %v %v %v %v %v %v %v %v %v %v %v %v %v %v %v %p %p", n, f.Hard == nil, f.Hard, []bool{f.WhereFirst, f.Failing, f.failing, f.unrested}, f.AsPlanned, f.Exhausted, f.Late, f.Any, f.Likes, f.Escapes, f.Sorted, f.Totals, f.nulls, f.Once != nil, f.Quiet != nil, f.behind != "", f.columns, f.last)
	text, ok := f.memo[key]
	if !ok {
		text = r.write(n, f)
		f.memo[key] = text
	}
	return text
}

// write gives the [Raised.text] of n.
func (r *Raised) write(n ast.Node, f RaisedForm) string {
	if f.Late && r.operands[n] {
		f.Late = false
		return "iif(random() is null, null, " + r.text(n, f) + ")"
	}
	switch n := n.(type) {
	case *ast.Variable:
		return fmt.Sprintf("?%v", r.variables[n])
	case *ast.Select:
		f.columns = nil
	case *ast.ColumnRef:
		if text, ok := f.columns[unquoted(n.Column.Text)]; ok {
			return text
		}
		if text := r.src[n.Bounds().Start:n.Bounds().End]; len(text) >= 4 && strings.EqualFold(text[:4], "with") && (len(text) == 4 || strings.HasPrefix(text[4:], ".")) {
			// In parentheses, SQLite would take the name for the start of a CTE.
			return `"` + text[:4] + `"` + text[4:]
		}
	case *ast.ResultColumn:
		if f.behind != "" && n == r.lastColumn() {
			behind := f.behind
			f.behind = ""
			// A FROM can follow a * without a space.
			return r.splice(n, f) + behind + " "
		}
	case *ast.Limit:
		if f.Sorted && n == r.last() {
			return ""
		}
	case *ast.Where:
		if !f.AsPlanned {
			if s := r.outer(); f.Failing && s != nil && n == s.Where {
				f.Failing, f.failing = false, true
			}
			where := r.conditions(split(n.X), false, f, r.guards(n, f))
			if e, ok := r.extremes[n]; ok && f.Any && f.Keys != nil && f.columns == nil && r.fails(n, f) && r.chooses(e.column, f, false) {
				some := f.quiet()
				some.Any = false
				rows := r.conditions(split(n.X), false, some, nil)
				where = "(case when exists (select 1 from " + r.text(e.from, f) + " where " + rows + " and " + r.text(e.column, f) + " is not null) then " + r.conditions(split(n.X), false, f.soft(), r.guards(n, f)) + " else " + where + " end)"
			}
			if on := r.joined[n]; f.WhereFirst && on != nil {
				keys := slices.DeleteFunc(slices.Clone(on), func(x ast.Expr) bool { return r.rank(x, true, f) == 2 })
				rest := slices.DeleteFunc(slices.Clone(on), func(x ast.Expr) bool { return r.rank(x, true, f) < 2 })
				where = "(case when " + r.conditions(keys, true, f, nil) + " then case when " + where + " then " + r.conditions(rest, true, f, nil) + " end end)"
			}
			return "where " + where
		}
	case *ast.Having:
		if !f.AsPlanned {
			// SQLite tests a condition on the columns of GROUP BY alone before those of the WHERE.
			return "having (case when count(*) >= 0 then " + r.text(n.X, f) + " end)"
		}
	case *ast.JoinOn:
		if !f.AsPlanned {
			if f.WhereFirst && r.whereOf[n] != nil {
				return "on 1"
			}
			on := split(n.X)
			if f.unrested && r.outer() != nil && r.whereOf[n] == r.outer().Where {
				on = slices.DeleteFunc(on, func(x ast.Expr) bool { return r.rests(x, f) })
			}
			return "on " + r.conditions(on, true, f, nil)
		}
	case *ast.Binary:
		// SQLite computes the side of an AND or an OR that has a subquery last. A side repeats without an error. An
		// AND is a condition, where a NULL is as good as 0.
		if !f.AsPlanned && n.Op.Kind == token.And {
			return "(case when " + r.text(n.X, f) + " then " + r.text(n.Y, f) + " end)"
		}
		if !f.AsPlanned && n.Op.Kind == token.Or {
			late := f.soft()
			var whens, softs []string
			for _, x := range either(n) {
				whens, softs = append(whens, "when "+r.text(x, f)+" then 1"), append(softs, "("+r.text(x, late)+")")
			}
			return "(case " + strings.Join(whens, " ") + " else " + strings.Join(softs, " or ") + " end)"
		}
	case *ast.InList:
		// s4ql computes every element, also after one that is equal.
		var tests []string
		for _, x := range append([]ast.Expr{n.X}, n.List...) {
			if x != nil && r.fails(x, f) {
				tests = append(tests, "typeof("+r.text(x, f)+") is null")
			}
		}
		if tests != nil {
			return "(case when " + strings.Join(tests, " or ") + " then null else " + r.splice(n, f.soft()) + " end)"
		}
	case *ast.Like:
		if f.Quiet != nil && constant(n) && f.Quiet("select "+r.pattern(n, false)) {
			return "null"
		}
		if f.Escapes && n.EscapeX != nil {
			return "(case when length(cast(" + r.text(n.EscapeX, f) + " as text)) = 1 then " + r.splice(n, f) + " end)"
		}
	case *ast.Exists:
		if f.Exhausted {
			return "((select count(*) from (" + r.text(n.Select, f) + ")) > 0)"
		}
		if f.Any && r.fails(n, f) {
			some := f.quiet()
			some.Any = false
			f.Any = false
			return "(case when " + r.text(n, some) + " then 1 else " + r.text(n, f) + " end)"
		}
	}
	if f.Likes {
		if likes := r.likes(n); likes != nil {
			f.Likes = false
			return "(case when " + strings.Join(likes, " is null and ") + " is null then " + r.text(n, f) + " end)"
		}
	}
	if call, ok := n.(*ast.FuncCall); ok && !f.AsPlanned {
		if a, ok := aggregateOf(call); ok && (a == stmt.AggMin || a == stmt.AggMax) {
			// SQLite reads the greatest value of a column alone by an index, and none of the other rows.
			return strings.ToLower(call.Name.Text) + "(+" + r.text(call.Args[0], f) + ")"
		}
	}
	hard := r.splice(n, f)
	if b, ok := n.(*ast.Binary); ok && b.Op.Kind != token.And && b.Op.Kind != token.Or && (r.failsJSON(b.X, f) || r.failsJSON(b.Y, f)) {
		// SQLite leaves out an operand with a subquery where the other is NULL, and s4ql computes both.
		hard = "(case when typeof(" + r.text(b.X, f) + ") is null or typeof(" + r.text(b.Y, f) + ") is null then null else " + r.splice(n, f.soft()) + " end)"
	}
	if total := r.total(n, f); total != "" {
		return total
	}
	i, ok := r.number[n]
	if !ok {
		return hard
	}
	soft := f.Hard != nil && !slices.Contains(f.Hard, i)
	if r.Operators[i].Function.ReadsJSON() && soft && !f.nulls {
		// SQLite fails for a document that is no JSON, and not for one that only s4ql refuses.
		doc := n.(*ast.Binary).X
		valid := fmt.Sprintf("json_valid((%v), 2) is not 0", r.text(doc, f.soft()))
		if r.fails(doc, f) {
			valid = "typeof(" + r.text(doc, f) + ") is null or " + valid
		}
		return fmt.Sprintf("(case when %v then %v end)", valid, hard)
	}
	q := r.quirk(n, f)
	if q.code == "" {
		return hard
	}
	code, plain, operands := q.code, q.plain, q.operands
	op := r.Operators[i]
	if soft {
		if op.Function == stmt.FuncAbs || f.nulls {
			// SQLite fails for the smallest integer too.
			return fmt.Sprintf("(case when (%v) is null then %v end)", code, hard)
		}
		return hard
	}
	text := "(case"
	if hard != plain {
		text += " when typeof(" + hard + ") is null then null"
	}
	// SQLite could compute what names no column before any row, but no call of random.
	depends := "substr(random(), 1, 0)"
	if op.Kind == stmt.ExprAggregate || op.Kind == stmt.ExprSubquery {
		depends = "substr(typeof(" + plain + "), 1, 0)"
	} else if len(operands) > 0 && varies(n) {
		depends = "substr(typeof(" + operands[0] + "), 1, 0)"
	}
	text += " when (" + code + ") is null then " + plain + " else case (" + code + ")"
	for _, c := range q.codes {
		raise := fmt.Sprintf("json_extract('{}', 's4ql code %v %v here' || %v)", i, c, depends)
		switch {
		case c == kindCode(expr.ErrJSONType):
			found := foundText(op.Function, operands[0], operands[1])
			raise = fmt.Sprintf("json_extract('{}', 's4ql code %v %v here: ' || %v || ' found')", i, c, found)
			if only, ok := strings.CutSuffix(r.only, castEnd(op.Function, n.Bounds().Start)); ok {
				raise = fmt.Sprintf("case when 's4ql: ' || %v = '%v' then %v else %v end", found, strings.ReplaceAll(only, "'", "''"), raise, plain)
			} else if r.only != "" {
				raise = plain
			}
		case r.only != "" && r.message(i, c) != r.only:
			if raise = plain; c == absoluteCode || c == malformedCode {
				raise = "null"
			}
		}
		text += fmt.Sprintf(" when %v then %v", c, raise)
	}
	return text + " end end)"
}

// total gives the text of the node n in the form [RaisedForm.Totals], or "" for one that is no sum or in another form.
func (r *Raised) total(n ast.Node, f RaisedForm) string {
	call, ok := n.(*ast.FuncCall)
	if !ok || !f.Totals {
		return ""
	}
	a, ok := aggregateOf(call)
	if !ok || !a.Adds() || len(call.Args) != 1 {
		return ""
	}
	// In brackets, no name is one that [AnyOrder] finds.
	x, by := "("+r.text(call.Args[0], f)+")", ""
	if call.OrderBy != nil && !r.Tied[n.Bounds().Start] {
		by = " " + r.text(call.OrderBy, f)
	}
	if a != stmt.AggSum {
		return fmt.Sprintf(`[%v](%v%v)`, a, x, by)
	}
	// The halves of a value are its upper 32 bits with its sign, and its lower ones, whose sum carries.
	low := fmt.Sprintf(`[sum](%v & 4294967295)`, x)
	high := fmt.Sprintf(`([sum](%v >> 32) + (%v >> 32))`, x, low)
	return fmt.Sprintf("(case when max(typeof(%[1]v) = 'real') then [total](%[1]v%[4]v) when max(%[1]v) is not null then case when %[2]v between -2147483648 and 2147483647 then (%[2]v << 32) | (%[3]v & 4294967295) end end)", x, high, low, by)
}

// rests reports whether s4ql tests the condition x of an ON of the statement itself after the WHERE: it names the last
// table, and finds no row of it by a key.
func (r *Raised) rests(x ast.Expr, f RaisedForm) bool {
	if r.rank(x, true, f) < 2 {
		return false
	}
	items := r.outer().From.Items
	named := false
	ast.Walk(x, func(n ast.Node) bool {
		c, ok := n.(*ast.ColumnRef)
		if from := r.sources[c]; ok && from != nil {
			last := items[len(items)-1]
			name := last.Alias.Text
			if t, ok := last.Source.(*ast.TableSource); ok && name == "" {
				name = t.Name.Name.Text
			}
			named = named || from.name == unquoted(name)
		}
		_, inner := n.(*ast.Select)
		return !inner
	})
	return named
}

// either gives the conditions that OR joins in x, one within another too.
func either(x ast.Expr) []ast.Expr {
	if b, ok := inside(x).(*ast.Binary); ok && b.Op.Kind == token.Or {
		return append(either(b.X), either(b.Y)...)
	}
	return []ast.Expr{x}
}

// raisedQuirk is what makes an operator of a [Raised] fail.
type raisedQuirk struct {
	// code is the text that is a code where the operator has an error of s4ql and else NULL, or "" for one that never
	// has, and codes are those that it can be.
	code  string
	codes []int
	// plain is the text of the operator, and operands are those of its operands.
	plain    string
	operands []string
}

// codePattern matches each code in the text of [walk.quirkCode].
var codePattern = regexp.MustCompile(`\bthen (\d+)\b`)

// quirk of the operator n. The code repeats the operands, so all have the form of f that raises nothing: the operands
// that do raise come once, before it.
func (r *Raised) quirk(n ast.Node, f RaisedForm) raisedQuirk {
	var operands []string
	soft := f.soft()
	op, _ := operatorOf(n)
	switch n := n.(type) {
	case *ast.Unary:
		operands = []string{r.text(n.X, soft)}
	case *ast.Binary:
		operands = []string{r.text(n.X, soft), r.text(n.Y, soft)}
	case *ast.Cast:
		if of := castJSON(n); of != nil {
			operands = []string{r.text(of.X, soft), r.text(of.Y, soft)}
			break
		}
		operands = []string{r.text(n.X, soft)}
	case *ast.FuncCall:
		for _, a := range n.Args {
			operands = append(operands, r.text(a, soft))
		}
	}
	q := raisedQuirk{plain: r.splice(n, soft), operands: operands}
	var code string
	switch op.Kind {
	case stmt.ExprSubquery:
		q.code, q.codes = fmt.Sprintf("case when (select count(*) from %v) > 1 then %v end", q.plain, rowsCode), []int{rowsCode}
		return q
	case stmt.ExprAggregate:
		if total := r.total(n, f); total != "" {
			q.code, q.codes = fmt.Sprintf("case when %[1]v in (9e999, -9e999) or %[1]v is null and count(%[2]v) > 0 then 3 end", total, operands[0]), []int{3}
			return q
		}
		// A sum or an average that is not finite has the code of a real result that is not.
		q.code, q.codes = fmt.Sprintf("case when %v in (9e999, -9e999) then 3 end", q.plain), []int{3}
		return q
	default:
		if op.Function.ReadsJSON() {
			code = documentCode(place(0))
		} else {
			w := walk{limit: r.limit}
			code, _ = w.quirkCode(op, nil)
		}
	}
	// The text of an operand can have a THEN of its own.
	for _, found := range codePattern.FindAllStringSubmatch(code, -1) {
		if c, err := strconv.Atoi(found[1]); err == nil && !slices.Contains(q.codes, c) {
			q.codes = append(q.codes, c)
		}
	}
	for i, o := range operands {
		code = strings.ReplaceAll(code, place(i), "("+o+")")
	}
	q.code = code
	return q
}

// constant reports whether the pattern and the escape character of n have no column.
func constant(n *ast.Like) bool {
	return !varies(n.Y) && (n.EscapeX == nil || !varies(n.EscapeX))
}

// pattern gives a LIKE of NULL that has the error of the pattern and of the escape character of n, if they have one.
// If late, SQLite computes it no sooner than the row that reaches it.
func (r *Raised) pattern(n *ast.Like, late bool) string {
	f := RaisedForm{Hard: []int{}}
	of := func(x ast.Expr) string {
		if late {
			return "iif(random() is null, null, " + r.text(x, f) + ")"
		}
		return "(" + r.text(x, f) + ")"
	}
	text := "null like " + of(n.Y)
	if n.EscapeX != nil {
		text += " escape " + of(n.EscapeX)
	}
	return "(" + text + ")"
}

// likes gives the [Raised.pattern] of each LIKE that the subquery n checks before its rows, or nil if n is none.
func (r *Raised) likes(n ast.Node) []string {
	var of *ast.Select
	switch n := n.(type) {
	case *ast.Subquery:
		of = n.Select
	case *ast.Exists:
		of = n.Select
	case *ast.InSelect:
		of = n.Select
	}
	if of == nil {
		return nil
	}
	sel, ok := of.First.(*ast.SimpleSelect)
	if !ok || sel.Where == nil {
		return nil
	}
	var likes []string
	for _, x := range split(sel.Where.X) {
		if l, ok := inside(x).(*ast.Like); ok && constant(l) && strings.EqualFold(l.Op.Text, "like") {
			likes = append(likes, r.pattern(l, true))
		}
	}
	return likes
}

// perRow reports whether x can have another value for each row: it has a column, or a subquery that names one of the
// select around it.
func (r *Raised) perRow(x ast.Node, f RaisedForm) bool {
	found := false
	ast.Walk(x, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.Select:
			found = found || f.Once == nil || !f.Once(r.text(n, RaisedForm{Hard: []int{}}))
			return false
		case *ast.Subquery, *ast.Exists:
		case *ast.InSelect:
		default:
			if len(ast.Children(n)) == 0 || !varies(n) {
				found = found || varies(n) || draws(n)
				return false
			}
			if c, ok := n.(*ast.FuncCall); ok {
				_, aggregate := aggregateOf(c)
				found = found || aggregate
			}
		}
		return !found
	})
	return found
}

// comparison reports whether b compares its sides, and has no value where one is NULL.
func comparison(b *ast.Binary) bool {
	switch b.Op.Kind {
	case token.EQ, token.NE, token.LT, token.LE, token.GT, token.GE:
		return true
	}
	return false
}

// ranges gives the text that is true for a row in one of the ranges that the OR x reads by one key, or "" if it reads
// none: each side has a condition of the same column that [Raised.serves].
func (r *Raised) ranges(x ast.Expr, f RaisedForm) string {
	sides := either(x)
	if len(sides) < 2 {
		return ""
	}
	served := make([]map[string][]string, len(sides))
	for i, side := range sides {
		served[i] = map[string][]string{}
		for _, c := range split(side) {
			ast.Walk(c, func(n ast.Node) bool {
				ref, ok := n.(*ast.ColumnRef)
				if ok && r.serves(inside(c), f) {
					name := unquoted(ref.Column.Text)
					served[i][name] = append(served[i][name], "("+r.text(c, f.soft())+")")
				}
				return true
			})
		}
	}
	var texts []string
	for _, name := range slices.Sorted(maps.Keys(served[0])) {
		var ranges []string
		for _, side := range served {
			if side[name] == nil {
				ranges = nil
				break
			}
			ranges = append(ranges, "("+strings.Join(side[name], " and ")+")")
		}
		if ranges != nil {
			texts = append(texts, "("+strings.Join(ranges, " or ")+")")
		}
	}
	return strings.Join(texts, " and ")
}

// serves reports whether x compares a column alone that f serves with a value of the statement or with a list of them, or
// tests one for NULL.
func (r *Raised) serves(x ast.Expr, f RaisedForm) bool {
	var sides [][2]ast.Expr
	switch x := x.(type) {
	case *ast.InList:
		c, ok := x.X.(*ast.ColumnRef)
		return ok && x.Not.Text == "" && f.Keys != nil && r.chooses(c, f, true) && !slices.ContainsFunc(x.List, func(e ast.Expr) bool { return r.perRow(e, f) })
	case *ast.Is:
		if x.Not.Present() || x.Distinct.Present() {
			return false
		}
		sides = [][2]ast.Expr{{x.X, x.Y}}
	case *ast.Binary:
		if comparison(x) && x.Op.Kind != token.NE {
			sides = [][2]ast.Expr{{x.X, x.Y}, {x.Y, x.X}}
		}
	}
	for _, sides := range sides {
		if c, ok := sides[0].(*ast.ColumnRef); ok && f.Keys != nil && r.chooses(c, f, false) && !r.perRow(sides[1], f) {
			return true
		}
	}
	return false
}

// chooses reports whether the column c, or that of a body which it names, can choose the rows that are read. One IN of a
// list can do so for a key, which listed says that c is in: the columns of the key before c are held by others.
func (r *Raised) chooses(c *ast.ColumnRef, f RaisedForm, listed bool) bool {
	column, from := unquoted(c.Column.Text), r.sources[c]
	if f.columns != nil {
		// A column of a body is one of a table in it, and the text does not say of which.
		text := f.columns[column]
		column, from = unquoted(text[strings.LastIndex(text, ".")+1:]), nil
	}
	tables := r.tables
	if from != nil && from.table != "" {
		tables = []*source{from}
	}
	for _, t := range tables {
		for _, key := range f.Keys(t.table) {
			lists := listed
			for _, k := range key {
				if k == column && column != "" {
					return true
				}
				if anywhere := from == nil || from.table == ""; !r.pins(t, k, anywhere, false) {
					if lists || !r.pins(t, k, anywhere, true) {
						break
					}
					lists = true
				}
			}
		}
	}
	return false
}

// pins reports whether a condition compares the column of from, or of any source if anywhere, for equality with what
// has one value for each row of it, or, if listed, with such a list.
func (r *Raised) pins(from *source, column string, anywhere, listed bool) bool {
	pinned := func(x ast.Expr, by ...ast.Node) bool {
		c, ok := x.(*ast.ColumnRef)
		if !ok || unquoted(c.Column.Text) != column || r.sources[c] != from && !anywhere {
			return false
		}
		return !slices.ContainsFunc(by, func(n ast.Node) bool {
			same := false
			ast.Walk(n, func(n ast.Node) bool {
				if other, ok := n.(*ast.ColumnRef); ok {
					same = same || r.sources[other] == nil || r.sources[other] == r.sources[c]
				}
				return !same
			})
			return same
		})
	}
	return slices.ContainsFunc(r.conditionsOf, func(c scopedCondition) bool {
		if !anywhere && !slices.Contains(c.sources, from) {
			// It is one of a subquery, which reads its rows by a value of the select around it.
			return false
		}
		switch x := inside(c.x).(type) {
		case *ast.InList:
			var by []ast.Node
			for _, e := range x.List {
				by = append(by, e)
			}
			return listed && x.Not.Text == "" && pinned(x.X, by...)
		case *ast.Binary:
			return x.Op.Kind == token.EQ && (pinned(x.X, x.Y) || pinned(x.Y, x.X))
		case *ast.Is:
			return !x.Not.Present() && !x.Distinct.Present() && pinned(x.X, x.Y)
		case *ast.NullTest:
			return x.Null.Text == "" && x.Op.Kind == token.IsNull && pinned(x.X)
		}
		return false
	})
}

// outer gives the select that is the statement itself, or nil for another statement and for a compound.
func (r *Raised) outer() *ast.SimpleSelect {
	if c, ok := r.root.Cmd.(*ast.SelectCmd); ok && c.Select.Compounds == nil {
		if s, ok := c.Select.First.(*ast.SimpleSelect); ok {
			return s
		}
	}
	return nil
}

// last gives the LIMIT of the statement itself, or nil.
func (r *Raised) last() *ast.Limit {
	if s := r.outer(); s != nil {
		return s.Limit
	}
	return nil
}

// lastColumn gives the last result column of the statement itself, or nil.
func (r *Raised) lastColumn() *ast.ResultColumn {
	if s := r.outer(); s != nil && len(s.Columns) > 0 {
		return s.Columns[len(s.Columns)-1]
	}
	return nil
}

// Demands gives texts of the statement that each fail only where s4ql must fail, whatever the order in which it reads
// the rows and tests their conditions: one for each condition of its WHERE that can fail, for the rows for which every
// other condition is true, one for each such condition of an ON where no join is a left one, one for the result
// columns of the rows that it gives or the values of its SET, and one for each value that a window function carries out
// of a body in a join, as [Raised.carried] has them. A select that is limited does not read every row, and has
// none unless f is Sorted, which leaves out the LIMIT. f is the form of the rest.
func (r *Raised) Demands(f RaisedForm) []string {
	f.last, f.behind = nil, ""
	within := func(x ast.Node) []int {
		found := []int{}
		ast.Walk(x, func(n ast.Node) bool {
			if i, ok := r.number[n]; ok {
				found = append(found, i)
			}
			return true
		})
		return found
	}
	var tested []ast.Expr
	on := map[ast.Expr]bool{}
	var computed []ast.Node
	joined, grouped := false, false
	of := func(where *ast.Where) {
		if where != nil {
			tested = append(tested, split(where.X)...)
		}
	}
	switch c := r.root.Cmd.(type) {
	case *ast.SelectCmd:
		s := r.outer()
		if s == nil || s.Limit != nil && !f.Sorted {
			return nil
		}
		joined, grouped = s.From != nil && len(s.From.Items) > 1, aggregates(s)
		tested = append(tested, innerOn(s)...)
		for _, x := range tested {
			on[x] = true
		}
		of(s.Where)
		for _, column := range s.Columns {
			computed = append(computed, column)
		}
	case *ast.Update:
		of(c.Where)
		for _, a := range c.Assignments {
			computed = append(computed, a)
		}
	case *ast.Delete:
		of(c.Where)
	}
	var texts []string
	for _, x := range tested {
		// SQLite tests a condition without a column before it reads a row, also one of a join.
		if f.Hard = within(x); len(f.Hard) > 0 && varies(x) {
			f.last, f.behind = x, ""
			if joined {
				// SQLite tests a condition of a join before it reads the tables that it does not name. The value
				// behind the result columns is computed for each row of the join.
				f.behind = ", typeof(" + r.text(x, f) + ")"
				if grouped {
					f.behind = ", count(typeof(" + r.text(x, f) + "))"
				}
			}
			texts = append(texts, r.Text(f))
			if joined && !on[x] && slices.ContainsFunc(tested, func(x ast.Expr) bool { return on[x] && r.rests(x, f) }) {
				f.unrested = true
				texts = append(texts, r.Text(f))
				f.unrested = false
			}
		}
	}
	f.last, f.behind, f.Hard = nil, "", nil
	for _, c := range computed {
		f.Hard = append(f.Hard, within(c)...)
	}
	if f.Windowed {
		all := r.Windowed()
		f.Hard = slices.DeleteFunc(f.Hard, func(i int) bool { return !slices.Contains(all, i) })
	}
	if len(f.Hard) > 0 {
		texts = append(texts, r.Text(f))
	}
	if s := r.outer(); joined && !grouped && !s.Distinct.Present() {
		for c, of := range r.carried(s) {
			if f.Hard = within(of); len(f.Hard) > 0 {
				f.behind = ", typeof(" + r.text(c, f) + ")"
				texts = append(texts, r.Text(f))
			}
		}
	}
	return texts
}

// carried gives each column of a body that a result column of the select s names beside a window function, with the
// value that the body has for it. SQLite computes these for every row of the join, whatever the expression around one
// reads. The body is a subquery in the FROM of s that is written into the join, and not on the right of a left join.
func (r *Raised) carried(s *ast.SimpleSelect) iter.Seq2[*ast.ColumnRef, ast.Expr] {
	return func(yield func(*ast.ColumnRef, ast.Expr) bool) {
		windowed := func(n ast.Node) bool {
			found := false
			ast.Walk(n, func(n ast.Node) bool {
				call, ok := n.(*ast.FuncCall)
				found = found || ok && call.Over != nil
				return !found
			})
			return found
		}
		if !slices.ContainsFunc(s.Columns, func(c *ast.ResultColumn) bool { return windowed(c) }) {
			return
		}
		values := map[string]ast.Expr{}
		for _, item := range s.From.Items {
			body, ok := item.Source.(*ast.SubquerySource)
			if !ok || apart(body.Select) || item.Join != nil && slices.ContainsFunc(item.Join.Words, func(w ast.Token) bool { return strings.EqualFold(w.Text, "left") }) {
				continue
			}
			for _, c := range body.Select.First.(*ast.SimpleSelect).Columns {
				if c.Expr != nil && c.Alias.Present() {
					values[unquoted(item.Alias.Text)+"."+unquoted(c.Alias.Text)] = c.Expr
				}
			}
		}
		for _, c := range s.Columns {
			if c.Expr == nil || windowed(c) {
				continue
			}
			more := true
			ast.Walk(c, func(n ast.Node) bool {
				if ref, ok := n.(*ast.ColumnRef); ok && more {
					if of := values[unquoted(ref.Table.Text)+"."+unquoted(ref.Column.Text)]; of != nil {
						more = yield(ref, of)
					}
				}
				_, inner := n.(*ast.Subquery)
				return more && !inner
			})
			if !more {
				return
			}
		}
	}
}

// aggregates reports whether s has one row for several, by a GROUP BY or an aggregate.
func aggregates(s *ast.SimpleSelect) bool {
	grouped := s.GroupBy != nil
	for _, column := range s.Columns {
		ast.Walk(column, func(n ast.Node) bool {
			if call, ok := n.(*ast.FuncCall); ok && call.Over == nil {
				_, aggregate := aggregateOf(call)
				grouped = grouped || aggregate
			}
			_, inner := n.(*ast.Subquery)
			return !inner
		})
	}
	return grouped
}

// extremeOf gives the column of the one min or max of a column alone that s computes over the rows of one table, and
// nothing else, or nil.
func extremeOf(s *ast.SimpleSelect) *ast.ColumnRef {
	if s.From == nil || len(s.From.Items) != 1 || s.GroupBy != nil || s.Distinct.Text != "" {
		return nil
	}
	if _, ok := s.From.Items[0].Source.(*ast.TableSource); !ok {
		return nil
	}
	var column *ast.ColumnRef
	var of stmt.Aggregate
	others := false
	for _, n := range ast.Children(s) {
		ast.Walk(n, func(n ast.Node) bool {
			call, ok := n.(*ast.FuncCall)
			if !ok {
				_, inner := n.(*ast.Select)
				return !inner
			}
			a, ok := aggregateOf(call)
			if !ok {
				others = others || call.Over != nil
				return true
			}
			if a != stmt.AggMin && a != stmt.AggMax || len(call.Args) != 1 {
				others = true
				return false
			}
			c, ok := call.Args[0].(*ast.ColumnRef)
			if !ok || column != nil && (a != of || unquoted(c.Column.Text) != unquoted(column.Column.Text)) {
				others = true
				return false
			}
			column, of = c, a
			return false
		})
	}
	if others {
		return nil
	}
	return column
}

// innerOn gives the conditions of each ON of s, or none where a join is a left one, whose ON leaves no row out.
func innerOn(s *ast.SimpleSelect) []ast.Expr {
	if s.From == nil {
		return nil
	}
	var all []ast.Expr
	for _, item := range s.From.Items {
		if item.Join != nil && slices.ContainsFunc(item.Join.Words, func(w ast.Token) bool { return strings.EqualFold(w.Text, "left") }) {
			return nil
		}
		if on, ok := item.Constraint.(*ast.JoinOn); ok {
			all = append(all, split(on.X)...)
		}
	}
	return all
}

// Keyed gives the text of a select in the form f with more result columns behind its own, and how many: each term of
// its ORDER BY, and one that is 1 for a row that s4ql fails to compute, and 0 for every other. A result column fails
// where one of its operators does that s4ql computes for every row, and so does a condition where a row stands for no
// other. In the form [RaisedForm.Failing], a row that a condition fails for is there too. The text is "" for a compound and for a statement that is no select.
func (r *Raised) Keyed(f RaisedForm) (text string, columns int) {
	s := r.outer()
	if r.lastColumn() == nil {
		return "", 0
	}
	f.behind = ""
	var behind []string
	if s.OrderBy != nil {
		for _, term := range s.OrderBy.Terms {
			x := term.X
			if l, ok := x.(*ast.Literal); ok {
				// An integer alone is the position of a result column.
				at, err := strconv.Atoi(r.src[l.Bounds().Start:l.Bounds().End])
				if err != nil || at < 1 || at > len(s.Columns) || slices.ContainsFunc(s.Columns[:at], func(c *ast.ResultColumn) bool { return c.Expr == nil }) {
					return "", 0
				}
				behind = append(behind, r.text(s.Columns[at-1].Expr, f))
				continue
			}
			if c, ok := x.(*ast.ColumnRef); ok && !strings.Contains(r.src[c.Bounds().Start:c.Bounds().End], ".") {
				// A name alone is that of the first result column with it, also of one that a * stands for.
				at := slices.IndexFunc(s.Columns, func(result *ast.ResultColumn) bool {
					return result.Alias.Present() && unquoted(result.Alias.Text) == unquoted(c.Column.Text)
				})
				if of := r.starred(s, at, c, f); of != "" {
					behind = append(behind, of)
					continue
				}
				if at >= 0 {
					x = s.Columns[at].Expr
				}
			}
			behind = append(behind, r.text(x, f))
		}
	}
	var computed []ast.Expr
	for _, c := range s.Columns {
		if c.Expr != nil {
			computed = append(computed, c.Expr)
		}
	}
	own := !aggregates(s) && s.Distinct.Text == ""
	f.Failing = f.Failing && own && r.readsTable(s)
	if own {
		computed = append(computed, innerOn(s)...)
		if s.Where != nil {
			computed = append(computed, split(s.Where.X)...)
		}
	}
	failed := "0"
	for _, x := range computed {
		for _, code := range r.failures(x, f) {
			failed += " or (" + code + ") is not null"
		}
	}
	behind = append(behind, failed)
	f.behind = ", " + strings.Join(behind, ", ") + " "
	return r.Text(f), len(behind)
}

// starred gives the column with the name of c that the first * of s with one stands for, by its table, and "" where none
// does. Only those before the result column at the index before count, or all of them if it is negative. A text has no
// schema, so SQLite says by f.Quiet whether a table has the column.
func (r *Raised) starred(s *ast.SimpleSelect, before int, c *ast.ColumnRef, f RaisedForm) string {
	if s.From == nil || f.Quiet == nil {
		return ""
	}
	columns := s.Columns
	if before >= 0 {
		columns = columns[:before]
	}
	for _, result := range columns {
		if result.Expr != nil {
			continue
		}
		for _, item := range s.From.Items {
			name := item.Alias
			if t, ok := item.Source.(*ast.TableSource); ok && !name.Present() {
				name = t.Name.Name
			}
			if !name.Present() || result.Table.Present() && unquoted(result.Table.Text) != unquoted(name.Text) {
				continue
			}
			of := name.Text + "." + c.Column.Text
			f.behind = ", " + of
			if !f.Quiet(r.Text(f)) {
				return of
			}
		}
	}
	return ""
}

// readsTable reports whether s reads one table alone, and no result column of it reads the rows beside its own.
func (r *Raised) readsTable(s *ast.SimpleSelect) bool {
	if s.From == nil || len(s.From.Items) != 1 {
		return false
	}
	if _, ok := s.From.Items[0].Source.(*ast.TableSource); !ok || r.root.Cmd.(*ast.SelectCmd).Select.With != nil {
		return false
	}
	return !slices.ContainsFunc(s.Columns, func(c *ast.ResultColumn) bool {
		found := false
		ast.Walk(c, func(n ast.Node) bool {
			call, ok := n.(*ast.FuncCall)
			found = found || ok && call.Over != nil
			return !found
		})
		return found
	})
}

// failures gives the code of the [Raised.quirk] of each operator of x that s4ql computes whatever the others give.
func (r *Raised) failures(x ast.Node, f RaisedForm) []string {
	var codes []string
	if _, ok := r.number[x]; ok {
		if code := r.quirk(x, f).code; code != "" {
			codes = append(codes, code)
		}
	}
	for _, c := range always(x) {
		codes = append(codes, r.failures(c, f)...)
	}
	return codes
}

// always gives the operands of x that s4ql computes whatever they give, but for those that x has no value for each row
// of.
func always(x ast.Node) []ast.Node {
	switch x := x.(type) {
	case *ast.Paren, *ast.Unary, *ast.Cast, *ast.Is, *ast.NullTest, *ast.InList, *ast.Like:
		return ast.Children(x)
	case *ast.Binary:
		if x.Op.Kind == token.And || x.Op.Kind == token.Or {
			return []ast.Node{x.X}
		}
		return ast.Children(x)
	case *ast.InSelect:
		return []ast.Node{x.X}
	case *ast.FuncCall:
		if _, aggregate := aggregateOf(x); aggregate || x.Over != nil || len(x.Args) == 0 {
			return nil
		}
		if slices.Contains([]string{"coalesce", "ifnull", "if", "iif"}, unquoted(x.Name.Text)) {
			return []ast.Node{x.Args[0]}
		}
		return ast.Children(x)
	}
	return nil
}

// guards gives the conditions around the body of the WHERE w that are tested before those of w, as f says: those that
// have one value for the statement, and, where s4ql merges the body, those that can choose the rows that are read.
func (r *Raised) guards(w *ast.Where, f RaisedForm) []string {
	if f.Once == nil {
		return nil
	}
	f = f.soft()
	var texts []string
	streamed := false
	m, ok := r.around[w]
	f.columns = m.columns
	for ok {
		streamed = streamed || m.streamed
		for _, x := range split(m.where.X) {
			if streamed {
				// The body runs unless a condition without a column and without a subquery is not true.
				if varies(x) {
					continue
				}
			} else if r.rank(x, false, f) == 2 {
				// It chooses the rows that are read only by the ranges of an OR.
				if text := r.ranges(x, f); text != "" {
					texts = append(texts, text)
				}
				continue
			}
			texts = append(texts, "("+r.text(x, f)+")")
		}
		if m, ok = r.around[m.where]; !ok {
			break
		}
		// A column of the next body is one of those of the bodies inside it.
		columns := map[string]string{}
		for name, text := range m.columns {
			if inner, ok := f.columns[unquoted(columnIn(text))]; ok {
				columns[name] = inner
			}
		}
		f.columns = columns
	}
	return texts
}

// fails reports whether an operator in x raises its error in the form f.
func (r *Raised) fails(x ast.Node, f RaisedForm) bool {
	found := false
	ast.Walk(x, func(n ast.Node) bool {
		if i, ok := r.number[n]; ok && (f.Hard == nil || slices.Contains(f.Hard, i)) {
			found = true
		}
		return !found
	})
	return found
}

// failsJSON reports whether a -> or a ->>, or a CAST of one, in x and in no subquery of it raises its error in the form f.
func (r *Raised) failsJSON(x ast.Node, f RaisedForm) bool {
	found := false
	ast.Walk(x, func(n ast.Node) bool {
		if _, ok := n.(*ast.Select); ok {
			return false
		}
		if i, ok := r.number[n]; ok && (f.Hard == nil || slices.Contains(f.Hard, i)) {
			op, _ := operatorOf(n)
			found = found || readsJSON(op)
		}
		return !found
	})
	return found
}

// splice gives the text of n in the statement with that of each child in its place.
func (r *Raised) splice(n ast.Node, f RaisedForm) string {
	var b strings.Builder
	at, children := n.Bounds().Start, ast.Children(n)
	slices.SortFunc(children, func(a, b ast.Node) int { return a.Bounds().Start - b.Bounds().Start })
	for _, c := range children {
		if s := c.Bounds(); s.Start >= at && s.End > s.Start {
			b.WriteString(r.src[at:s.Start])
			if _, order := c.(*ast.OrderBy); !order || !r.Tied[n.Bounds().Start] {
				b.WriteString(r.text(c, f))
			}
			at = s.End
		}
	}
	b.WriteString(r.src[at:n.Bounds().End])
	if s, ok := n.(*ast.SimpleSelect); ok && r.bodies[s] && !f.AsPlanned {
		// SQLite merges no body with a LIMIT, and so tests its conditions before those around it.
		b.WriteString(" limit -1")
	}
	return b.String()
}

// conditions gives the text of all, those of a WHERE or an ON that AND joins, each tested where those before it are true: first the guards, then
// those that have one value for the statement, then those that can choose the rows that are read, as f says, and those
// of an ON that can find the rows of its table by a key, and then the others in the order of the text.
func (r *Raised) conditions(all []ast.Expr, on bool, f RaisedForm, guards []string) string {
	slices.SortStableFunc(all, func(a, b ast.Expr) int { return r.rank(a, on, f) - r.rank(b, on, f) })
	if at := slices.Index(all, f.last); at >= 0 && f.last != nil {
		all = slices.Delete(all, at, at+1)
		if f.behind == "" {
			all = append(all, f.last)
		}
	}
	texts := guards
	failing := f.failing
	f.failing = false
	for _, x := range all {
		// A comparison of a column with a value of the statement that is NULL has s4ql read no row.
		if b, ok := inside(x).(*ast.Binary); ok && f.Once != nil && !on {
			for _, sides := range [][2]ast.Expr{{b.X, b.Y}, {b.Y, b.X}} {
				if _, ok := sides[0].(*ast.ColumnRef); ok && comparison(b) && !r.perRow(sides[1], f) {
					texts = append(texts, "("+r.text(sides[1], f)+") is not null")
				}
			}
		}
	}
	// The ranges of an OR leave rows out before s4ql tests the conditions that choose none.
	var between []string
	chosen := slices.IndexFunc(all, func(x ast.Expr) bool { return r.rank(x, on, f) == 2 })
	if !on && chosen >= 0 {
		for _, x := range all[chosen:] {
			if text := r.ranges(x, f); text != "" {
				between = append(between, text)
			}
		}
	}
	// places has that of each condition among the texts.
	var places []int
	for i, x := range all {
		if i == chosen {
			texts = append(texts, between...)
		}
		form := f
		if f.last != nil && x != f.last {
			form = f.soft()
		}
		places = append(places, len(texts))
		texts = append(texts, "("+r.text(x, form)+")")
	}
	if texts == nil {
		return "1"
	}
	if failing {
		for i, x := range all {
			if codes := r.failures(x, f); codes != nil {
				at := places[i]
				texts[at] = "(" + strings.Join(codes, ") is not null or (") + ") is not null then 1 when " + texts[at]
			}
		}
	}
	return "(case when " + strings.Join(texts, " then case when ") + " then 1" + strings.Repeat(" end", len(texts)) + ")"
}

// split gives the conditions of x that AND joins.
func split(x ast.Expr) []ast.Expr {
	if b, ok := inside(x).(*ast.Binary); ok && b.Op.Kind == token.And {
		return append(split(b.X), split(b.Y)...)
	}
	return []ast.Expr{x}
}

// inside gives x without the parentheses around it.
func inside(x ast.Expr) ast.Expr {
	for {
		p, ok := x.(*ast.Paren)
		if !ok {
			return x
		}
		x = p.X
	}
}

// rank gives the place of the condition x among those of its WHERE, or of its ON if on is set: 0 with one value for
// the statement, 1 where it chooses the rows that are read, and 2 for each row.
func (r *Raised) rank(x ast.Expr, on bool, f RaisedForm) int {
	b, ok := inside(x).(*ast.Binary)
	switch {
	case !r.perRow(x, f):
		return 0
	case !on && r.serves(inside(x), f):
		return 1
	case on && ok && b.Op.Kind == token.EQ && !r.fails(x, RaisedForm{}):
		return 1
	}
	return 2
}

// WithLeaves is s with the conditions of each OR in its place, whose refusals are those that each has alone.
func WithLeaves(s stmt.Statement) stmt.Statement {
	within := func(subqueries []stmt.Select) []stmt.Select {
		all := slices.Clone(subqueries)
		for i, q := range all {
			all[i] = *WithLeaves(&q).(*stmt.Select)
		}
		return all
	}
	switch s := s.(type) {
	case *stmt.Select:
		all := *s
		all.Where, all.Subqueries = Leaves(s.Where), within(s.Subqueries)
		return &all
	case *stmt.Update:
		all := *s
		all.Where, all.Subqueries = Leaves(s.Where), within(s.Subqueries)
		return &all
	case *stmt.Delete:
		all := *s
		all.Where, all.Subqueries = Leaves(s.Where), within(s.Subqueries)
		return &all
	}
	return s
}

// Strays says which of the rows that s4ql gave for a select is wrong, or gives "", from all, the rows that SQLite gives
// for the text of [Raised.Keyed] with so many keys. A row is its values. A row that s4ql fails to compute is none of
// its rows. Under an ORDER BY, whose terms are the keys, no row stands behind one of a later place, and no row is left
// out before the last one, nor one that fails. Rows that tie can come in any order, and both zeros sort alike.
func Strays(rows, all [][]string, keys int) string {
	type sorted struct {
		row, key string
		fails    bool
	}
	var left []sorted
	for _, values := range all {
		at := len(values) - keys
		s := sorted{row: strings.Join(values[:at], ","), fails: keys > 0 && values[len(values)-1] != "0"}
		for _, v := range values[at:max(at, len(values)-1)] {
			if v == "real -0" {
				v = "real 0"
			}
			s.key += v + ","
		}
		left = append(left, s)
	}
	for _, values := range rows {
		row := strings.Join(values, ",")
		at := slices.IndexFunc(left, func(s sorted) bool {
			return s.row == row && !s.fails && (keys < 2 || s.key == left[0].key)
		})
		if at < 0 {
			return fmt.Sprintf("SQLite does not have the row %q there, of %q", row, all)
		}
		left = slices.Delete(left, at, at+1)
	}
	return ""
}
