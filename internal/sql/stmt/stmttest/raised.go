package stmttest

import (
	"errors"
	"fmt"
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
}

// RaisedOperator is an operator of a [Raised].
type RaisedOperator struct {
	Kind      stmt.ExpressionKind
	Function  stmt.Function
	Aggregate stmt.Aggregate

	node ast.Node
	// whole is the largest expression that holds it, if that has no column and no subquery, or nil.
	whole ast.Node
}

// raisedCode finds the error that the text of a [Raised] gives: the operator, and the code of [walk.quirkCode].
var raisedCode = regexp.MustCompile(`s4ql code (\d+) (\d+) here`)

// aggregateCode is the code of a sum or an average that is not finite.
const aggregateCode = 3

// Raise reads the statement of src, under a limit of bytes for a text, or none where it is 0.
func Raise(src string, limit int) (*Raised, error) {
	root, _, err := parser.Parse(src)
	if err != nil {
		return nil, err
	}
	if root == nil {
		return nil, errors.New("no statement")
	}
	r := &Raised{src: src, root: root, limit: limit, number: map[ast.Node]int{}, variables: map[ast.Node]int{}}
	r.collect(root, nil)
	return r, nil
}

// collect the operators below n, those of its operands first, and the parameters.
func (r *Raised) collect(n ast.Node, whole ast.Node) {
	if _, ok := n.(ast.Expr); !ok {
		whole = nil
	} else if b, ok := n.(*ast.Binary); whole == nil && !(ok && (b.Op.Kind == token.And || b.Op.Kind == token.Or)) && !varies(n) {
		whole = n
	}
	if v, ok := n.(*ast.Variable); ok {
		r.variables[v] = len(r.variables) + 1
	}
	for _, c := range ast.Children(n) {
		r.collect(c, whole)
	}
	if op, ok := operatorOf(n); ok {
		r.number[n] = len(r.Operators)
		r.Operators = append(r.Operators, RaisedOperator{Kind: op.Kind, Function: op.Function, Aggregate: op.Aggregate, node: n, whole: whole})
	}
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
	switch strings.ToLower(n.Name.Text) {
	case "sum":
		return stmt.AggSum, true
	case "avg":
		return stmt.AggAvg, true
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
	case *ast.Unary:
		if _, literal := n.X.(*ast.Literal); n.Op.Kind != token.Minus || literal {
			return e, false
		}
		e.Kind = stmt.ExprNegate
		return operands(1)
	case *ast.Binary:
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
		for f := stmt.FuncCastInteger; f <= stmt.FuncCastBlob; f++ {
			if strings.EqualFold(f.Cast().String(), n.Type.Names[0].Text) {
				e.Kind, e.Function = stmt.ExprCall, f
				return operands(1)
			}
		}
	case *ast.FuncCall:
		if n.Over != nil || n.Star.Present() {
			return e, false
		}
		if a, ok := aggregateOf(n); ok {
			e.Kind, e.Aggregate = stmt.ExprAggregate, a
			if a != stmt.AggSum && a != stmt.AggAvg {
				return e, false
			}
			return operands(len(n.Args))
		}
		for f := stmt.FuncLower; f <= stmt.FuncMax; f++ {
			if f.Cast() == 0 && strings.EqualFold(f.String(), n.Name.Text) && !f.Current() && !f.Chooses() {
				e.Kind, e.Function = stmt.ExprCall, f
				return operands(len(n.Args))
			}
		}
	}
	return e, false
}

// RaisedForm says how [Raised.Text] writes a statement.
type RaisedForm struct {
	// Hard gives the operators that raise their errors, by their place in [Raised.Operators]. The others have
	// the value that SQLite gives them, and NULL where SQLite has an error too. Nil is every operator.
	Hard []int
	// AsPlanned leaves the conditions of a WHERE as they stand, for SQLite to test in the order that it likes.
	AsPlanned bool
	// Exhausted has EXISTS read every row of its select.
	Exhausted bool
}

// Text of the statement, whose parameters have numbers.
func (r *Raised) Text(f RaisedForm) string { return r.text(r.root, f) }

// Alone gives, for the operator at the place i that is part of an expression without a column, the select of
// that expression alone, which s4ql computes once, before it reads a row, or "".
func (r *Raised) Alone(i int) string {
	if r.Operators[i].whole == nil {
		return ""
	}
	return "select " + r.text(r.Operators[i].whole, RaisedForm{Hard: []int{i}})
}

// Subqueries gives the text of every select in parentheses that holds the operator at the place i, each alone,
// the innermost last. One that names a column of the select around it does not prepare.
func (r *Raised) Subqueries(i int) []string {
	var texts []string
	at := r.Operators[i].node.Bounds()
	ast.Walk(r.root, func(n ast.Node) bool {
		b := n.Bounds()
		if at.Start < b.Start || at.End > b.End {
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
		}
		if sel != nil {
			texts = append(texts, r.text(sel, RaisedForm{Hard: []int{i}}))
		}
		return true
	})
	return texts
}

// Raised gives the error of the operator that the text of r raised, whose message is that of the error of
// SQLite, or nil where SQLite has an error of its own.
func (r *Raised) Raised(message string) *expr.Error {
	found := raisedCode.FindStringSubmatch(message)
	if found == nil {
		return nil
	}
	i, _ := strconv.Atoi(found[1])
	code, _ := strconv.Atoi(found[2])
	op := r.Operators[i]
	e := &expr.Error{Op: op.Kind, Function: op.Function, Aggregate: op.Aggregate, Span: stmt.Span{Start: op.node.Bounds().Start, End: op.node.Bounds().End}}
	switch code {
	case 0:
		e.Kind = expr.ErrTooLong
	case absoluteCode:
		e.Kind = expr.ErrAbsolute
	default:
		e.Kind = EvaluationKinds[code-1]
	}
	return e
}

// text of the node n: its own, with that of each child in its place.
func (r *Raised) text(n ast.Node, f RaisedForm) string {
	switch n := n.(type) {
	case *ast.Variable:
		return fmt.Sprintf("?%v", r.variables[n])
	case *ast.Where:
		if !f.AsPlanned {
			return "where " + r.conditions(n.X, f)
		}
	case *ast.Exists:
		if f.Exhausted {
			return "((select count(*) from (" + r.text(n.Select, f) + ")) > 0)"
		}
	}
	hard := r.splice(n, f)
	i, ok := r.number[n]
	if !ok {
		return hard
	}
	// The tests of the operator repeat its operands, so they have those that raise nothing, and the
	// operands that do come once, before it.
	soft := RaisedForm{Hard: []int{}, AsPlanned: f.AsPlanned, Exhausted: f.Exhausted}
	op, _ := operatorOf(n)
	var operands []string
	switch n := n.(type) {
	case *ast.Unary:
		operands = []string{r.text(n.X, soft)}
	case *ast.Binary:
		operands = []string{r.text(n.X, soft), r.text(n.Y, soft)}
	case *ast.Cast:
		operands = []string{r.text(n.X, soft)}
	case *ast.FuncCall:
		for _, a := range n.Args {
			operands = append(operands, r.text(a, soft))
		}
	}
	plain := r.splice(n, soft)
	code := ""
	if op.Kind == stmt.ExprAggregate {
		code = fmt.Sprintf("case when abs(%v) = 9e999 then %v end", plain, aggregateCode)
	} else {
		w := walk{limit: r.limit}
		code, _ = w.quirkCode(op, nil)
		for i, o := range operands {
			code = strings.ReplaceAll(code, place(i), "("+o+")")
		}
	}
	if code == "" {
		return hard
	}
	if f.Hard != nil && !slices.Contains(f.Hard, i) {
		if op.Function == stmt.FuncAbs {
			// SQLite fails too.
			return fmt.Sprintf("(case when (%v) is null then %v end)", code, hard)
		}
		return hard
	}
	text := "(case"
	if hard != plain {
		text += " when typeof(" + hard + ") is null then null"
	}
	// SQLite could compute what names no column before any row.
	depends := "''"
	if op.Kind == stmt.ExprAggregate {
		depends = "substr(typeof(" + plain + "), 1, 0)"
	} else if len(operands) > 0 {
		depends = "substr(typeof(" + operands[0] + "), 1, 0)"
	}
	text += " when (" + code + ") is null then " + plain + " else case (" + code + ")"
	for c := range absoluteCode + 1 {
		if !strings.Contains(code, fmt.Sprintf("then %v", c)) {
			continue
		}
		text += fmt.Sprintf(" when %v then json_extract('{}', 's4ql code %v %v here' || %v)", c, i, c, depends)
	}
	return text + " end end)"
}

// splice gives the text of n in the statement with that of each child in its place.
func (r *Raised) splice(n ast.Node, f RaisedForm) string {
	var b strings.Builder
	at, children := n.Bounds().Start, ast.Children(n)
	slices.SortFunc(children, func(a, b ast.Node) int { return a.Bounds().Start - b.Bounds().Start })
	for _, c := range children {
		if s := c.Bounds(); s.Start >= at && s.End > s.Start {
			b.WriteString(r.src[at:s.Start])
			b.WriteString(r.text(c, f))
			at = s.End
		}
	}
	b.WriteString(r.src[at:n.Bounds().End])
	return b.String()
}

// conditions of a WHERE that AND joins, each tested where those before it are true: first those that have one
// value for the statement, and then the others in the order of the text.
func (r *Raised) conditions(x ast.Expr, f RaisedForm) string {
	var all []ast.Expr
	var split func(x ast.Expr)
	split = func(x ast.Expr) {
		inside := x
		for {
			p, ok := inside.(*ast.Paren)
			if !ok {
				break
			}
			inside = p.X
		}
		if b, ok := inside.(*ast.Binary); ok && b.Op.Kind == token.And {
			split(b.X)
			split(b.Y)
			return
		}
		all = append(all, x)
	}
	split(x)
	slices.SortStableFunc(all, func(a, b ast.Expr) int {
		rank := func(x ast.Expr) int { return map[bool]int{true: 1}[varies(x)] }
		return rank(a) - rank(b)
	})
	var texts []string
	for _, x := range all {
		texts = append(texts, "("+r.text(x, f)+")")
	}
	return "(case when " + strings.Join(texts, " then case when ") + " then 1" + strings.Repeat(" end", len(texts)) + ")"
}
