package stmt

import (
	"fmt"
	"slices"

	"maragu.dev/s4ql/internal/sql/ast"
	"maragu.dev/s4ql/internal/sql/sqlerr"
	"maragu.dev/s4ql/internal/sql/token"
)

// Body is the select whose rows the FROM of a [Select] reads in place of those of a table: that of a
// common table expression of a WITH clause, which [Select.Table] names, or a subquery in FROM, whose
// [Select.Table] is the zero Name. Both read the same. The select of a body can have a body of its
// own. Two selects of a compound can read one common table expression, and then share its Body.
type Body struct {
	// Name of a common table expression, as its WITH writes it, or the zero Name.
	Name Name
	// Columns of the list of names after the name of a common table expression, which name the result
	// columns of the select by their position, or nil without a list. Whether they are as many as the
	// result columns is not decided here, since the list of the select can have a *.
	Columns []Name
	// Select of the body, whose Subqueries are its own, and whose parameters have their numbers in the
	// statement.
	Select *Select
	// Arms are the other selects of a compound, whose rows come after those of Select, in their order.
	// Only the body of a select that is a [Select.Compound] has them.
	Arms []Arm
}

// withError gives the error that SQLite has for the names of the common table expressions of a
// statement.
func withError(message string) *sqlerr.Error {
	return &sqlerr.Error{Code: sqlerr.CodeError, ExtendedCode: sqlerr.CodeError, Message: message, Offset: -1}
}

// WithError of the statement: the error that SQLite gives for the names of its common table
// expressions before it looks for any table, or nil: `duplicate WITH table name` for two of one WITH
// that have one name, whether anything reads them or not, and then `circular reference` for one that
// reads itself, directly or through others. A statement with an error has the numbers of all its
// parameters in [Select.Unread], and nothing else of its text.
func (s *Select) WithError() *sqlerr.Error {
	return s.withError
}

// scope of the common table expressions that a select sees: those of its WITH, and those of the
// selects around it.
type scope struct {
	with  *ast.With
	outer *scope
}

// find the common table expression that the table name t names in the scope, with the scope of its
// select; or nil, where it names a table. SQLite takes the innermost WITH that has the name.
func (s *scope) find(t ast.QualifiedName) (*ast.CTE, *scope) {
	if t.Schema.Present() {
		return nil, nil
	}
	for ; s != nil; s = s.outer {
		for _, c := range s.with.CTEs {
			if nameKey(c.Name) == nameKey(t.Name) {
				return c, s
			}
		}
	}
	return nil, nil
}

// readsWindow reports whether the select sel in the scope s, or a body that it reads, has a window
// function in its list.
func (s *scope) readsWindow(sel *ast.Select) bool {
	reading := map[*ast.Select]bool{}
	for sel != nil && !reading[sel] {
		reading[sel] = true
		s = s.inner(sel)
		core, ok := sel.First.(*ast.SimpleSelect)
		if !ok || core.From == nil {
			return false
		}
		if slices.ContainsFunc(core.Columns, func(c *ast.ResultColumn) bool { return c.Expr != nil && windowIn(c.Expr) != nil }) {
			return true
		}
		sel = nil
		switch source := core.From.Items[0].Source.(type) {
		case *ast.SubquerySource:
			sel = source.Select
		case *ast.TableSource:
			if c, outer := s.find(source.Name); c != nil {
				s, sel = outer, c.Select
			}
		}
	}
	return false
}

// inner scope of the select sel in the scope s.
func (s *scope) inner(sel *ast.Select) *scope {
	if sel.With == nil {
		return s
	}
	return &scope{with: sel.With, outer: s}
}

// nameKey by which SQLite compares the names of common table expressions: without its quotes, of any
// kind, and in ASCII lower case.
func nameKey(t ast.Token) string {
	return asciiLower(unquote(t))
}

// unquote the name t, as SQLite does for a name in quotes of any kind.
func unquote(t ast.Token) string {
	if t.Text[0] == '[' {
		return t.Text[1 : len(t.Text)-1]
	}
	if q := t.Text[0]; q == '"' || q == '\'' || q == '`' {
		b := make([]byte, 0, len(t.Text))
		for i := 1; i < len(t.Text)-1; i++ {
			b = append(b, t.Text[i])
			if t.Text[i] == q {
				i++
			}
		}
		return string(b)
	}
	return t.Text
}

// resolveBodies of the statement sel before the recognizer reads it: which common table expressions
// its FROM reads, directly or through others, each with the [Body] that the recognizer fills, and
// the error of their names. It follows the selects of a compound from the last to the first, as SQLite
// does.
func (r *recognizer) resolveBodies(sel *ast.Select) {
	r.bodies = map[*ast.CTE]*Body{}
	r.withError = duplicateName(sel)
	reading := map[*ast.CTE]bool{}
	// Two arms that read one common table expression, whose two arms read another, and so on, double the
	// selects with each.
	const maxSelects = 1000
	n := 0
	var follow func(s *scope, sel *ast.Select)
	follow = func(s *scope, sel *ast.Select) {
		s = s.inner(sel)
		for i := len(sel.Compounds); i >= 0; i-- {
			if n++; n > maxSelects {
				panic(stop{&NotSupportedError{What: fmt.Sprintf("more than %v SELECTs, each CTE counted once for every SELECT that reads it", maxSelects), Offset: r.tokens[0].Offset}})
			}
			core, ok := coreAt(sel, i).(*ast.SimpleSelect)
			if !ok || core.From == nil {
				continue
			}
			switch source := core.From.Items[0].Source.(type) {
			case *ast.SubquerySource:
				follow(s, source.Select)
			case *ast.TableSource:
				c, outer := s.find(source.Name)
				if c == nil {
					continue
				}
				if reading[c] {
					if r.withError == nil {
						r.withError = withError("circular reference: " + unquote(c.Name))
					}
					return
				}
				if r.bodies[c] == nil {
					r.bodies[c] = &Body{}
				}
				reading[c] = true
				follow(outer, c.Select)
				reading[c] = false
			}
		}
	}
	follow(nil, sel)
}

// duplicateName of two common table expressions of one WITH in sel, as SQLite reports it while it
// parses: for the one that it reads first to its end.
func duplicateName(sel *ast.Select) *sqlerr.Error {
	err, _ := duplicateNameAt(sel)
	return err
}

// duplicateNameAt is [duplicateName] with the offset at which SQLite finds it.
func duplicateNameAt(sel *ast.Select) (*sqlerr.Error, int) {
	var first *ast.CTE
	ast.Walk(sel, func(n ast.Node) bool {
		if w, ok := n.(*ast.With); ok {
			names := map[string]bool{}
			for _, c := range w.CTEs {
				if names[nameKey(c.Name)] && (first == nil || c.RParen.Offset < first.RParen.Offset) {
					first = c
				}
				names[nameKey(c.Name)] = true
			}
		}
		return true
	})
	if first == nil {
		return nil, 0
	}
	return withError("duplicate WITH table name: " + unquote(first.Name)), first.RParen.Offset
}

// with: WITH and its common table expressions, each a name, an optional list of names, AS, and the
// select of a [Body] in parentheses. One that nothing reads is held to the same form, since SQLite
// parses it, and is then only the numbers of its parameters.
func (r *recognizer) with(w *ast.With) {
	r.accept(w)
	r.take(w.With)
	if w.Recursive.Present() {
		r.reject("WITH RECURSIVE; leave out RECURSIVE where no CTE reads itself, and read a tree level by level from the application, with the keys of one level in parent IN (?, ?) for the next")
	}
	for i, c := range w.CTEs {
		if i > 0 {
			r.take(w.Commas[i-1])
		}
		body, read := r.bodies[c]
		if read {
			r.cte(c, body)
			continue
		}
		from, outer := r.parameters, len(r.unreadParameters)
		r.unread(c)
		// Those of a WITH inside it are among them.
		r.unreadParameters = r.unreadParameters[:outer]
		for n := from + 1; n <= r.parameters; n++ {
			r.unreadParameters = append(r.unreadParameters, n)
		}
	}
}

// unread reads the common table expression c, which the statement does not read. Where nothing names
// it either, all that is not supported in it has one name, since leaving it out is the rewrite for
// each. Something can name it where the statement is not supported, such as a second table of a join.
func (r *recognizer) unread(c *ast.CTE) {
	defer func() {
		if v := recover(); v != nil {
			if st, ok := v.(stop); ok && !names(r.tree, c, nameKey(c.Name)) {
				st.err.What = "part of a CTE that nothing reads; leave out the CTE"
			}
			panic(v)
		}
	}()
	r.cte(c, &Body{})
}

func (r *recognizer) cte(c *ast.CTE, body *Body) {
	r.accept(c)
	body.Name = r.name(c.Name)
	if l := c.Columns; l != nil {
		r.accept(l)
		r.take(l.LParen)
		for i, n := range l.Columns {
			if i > 0 {
				r.take(l.Commas[i-1])
			}
			r.accept(n)
			body.Columns = append(body.Columns, r.name(n.Name))
		}
		r.take(l.RParen)
	}
	r.take(c.As)
	if c.Not.Present() || c.Materialized.Present() {
		r.reject("MATERIALIZED; leave out the hint, which changes no row")
	}
	r.take(c.LParen)
	r.body(c.Select, c.RParen, nameKey(c.Name), body)
	r.take(c.RParen)
}

// body of a common table expression named name, or of a subquery in FROM, for which name is "": a
// select as [recognizer.selectOf] reads one that is a statement, up to the closing parenthesis end.
// What the recognizer holds of the select around it is put aside meanwhile.
func (r *recognizer) body(sel *ast.Select, end ast.Token, name string, body *Body) {
	outer := r.reading
	r.reading = reading{bodyEnd: end}
	if v, ok := sel.First.(*ast.Values); ok && sel.With == nil && r.isNext(v.Values) {
		r.reject("VALUES in a CTE or a subquery in FROM; write SELECT with the values of one row, without FROM")
	}
	if len(sel.Compounds) > 0 && name != "" && names(sel, nil, name) {
		panic(stop{&NotSupportedError{Offset: sel.Compounds[0].Op.Offset,
			What: "CTE that reads itself; read a tree level by level from the application, with the keys of one level in parent IN (?, ?) for the next"}})
	}
	body.Select = r.statementSelect(sel)
	r.reading = outer
}

// names reports whether a FROM or an IN in the tree has a table of the name, but for the part except, if it is
// not nil. Without one, a select whose WITH has the name does not count.
func names(tree ast.Node, except *ast.CTE, name string) bool {
	found := false
	ast.Walk(tree, func(n ast.Node) bool {
		if c, ok := n.(*ast.CTE); ok && c == except {
			return false
		}
		if s, ok := n.(*ast.Select); ok && except == nil && s.With != nil && slices.ContainsFunc(s.With.CTEs, func(c *ast.CTE) bool { return nameKey(c.Name) == name }) {
			// The name is that of another common table expression there.
			return false
		}
		var table ast.QualifiedName
		switch n := n.(type) {
		case *ast.TableSource:
			table = n.Name
		case *ast.InTable:
			table = n.Name
		default:
			return !found
		}
		found = found || !table.Schema.Present() && nameKey(table.Name) == name
		return !found
	})
	return found
}

// bodyInJoin gives the name of the refusal of the body sel beside another table, with the rewrite for
// what the body is. windowed reports whether it or a body that it reads has a window function, which sees
// the rows of that body and not those of the join, right whether it is the table after LEFT JOIN, and
// around whether the select around it has DISTINCT, GROUP BY, or an aggregate.
func bodyInJoin(sel *ast.Select, windowed, right, around bool) string {
	const what = "CTE or subquery in FROM beside another table; "
	core, ok := sel.First.(*ast.SimpleSelect)
	grouped := ok && core.GroupBy != nil
	aggregated := ok && aggregatesIn(core)
	switch {
	case !ok || core.From == nil || core.Limit != nil || core.Distinct.Kind == token.Distinct || aggregated && !grouped || len(sel.Compounds) > 0:
		return what + "run its SELECT in a statement of its own, and give what it reads as arguments, as in k IN (?, ?)"
	case windowed, grouped && (right || around), len(core.From.Items) > 1:
		return what + "run its SELECT and the rest as two statements, and put their rows together in the application"
	case grouped:
		return what + "join its table to the other, and GROUP BY the primary key of the other, the columns that it groups by, and those that the SELECT names"
	case right:
		return what + "write its table in its place, with its conditions in ON"
	}
	return what + "write its table in its place, with its conditions in WHERE"
}

// aggregatesIn reports whether the select list of core has an aggregate.
func aggregatesIn(core *ast.SimpleSelect) bool {
	return slices.ContainsFunc(core.Columns, func(c *ast.ResultColumn) bool {
		return c.Expr != nil && aggregateResult(c.Expr)
	})
}
