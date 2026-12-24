package stmt

import (
	"slices"
	"strconv"
	"strings"

	"maragu.dev/s4ql/internal/sql/ast"
	"maragu.dev/s4ql/internal/sql/sqlerr"
	"maragu.dev/s4ql/internal/sql/token"
)

// Body is the select whose rows the FROM of a [Select] reads in place of those of a table: that of a
// common table expression of a WITH clause, which [Select.Table] names, or a subquery in FROM, whose
// [Select.Table] is the zero Name. Both read the same. The select of a body can have a body of its
// own.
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
// the error of their names.
func (r *recognizer) resolveBodies(sel *ast.Select) {
	r.bodies = map[*ast.CTE]*Body{}
	r.withError = duplicateName(sel)
	reading := map[*ast.CTE]bool{}
	for s := (*scope)(nil); sel != nil; {
		s = s.inner(sel)
		core, ok := sel.First.(*ast.SimpleSelect)
		if !ok || core.From == nil {
			return
		}
		switch source := core.From.Items[0].Source.(type) {
		case *ast.SubquerySource:
			sel = source.Select
		case *ast.TableSource:
			c, outer := s.find(source.Name)
			if c == nil {
				return
			}
			if reading[c] {
				if r.withError == nil {
					r.withError = withError("circular reference: " + unquote(c.Name))
				}
				return
			}
			reading[c] = true
			r.bodies[c] = &Body{}
			s, sel = outer, c.Select
		default:
			return
		}
	}
}

// duplicateName of two common table expressions of one WITH in sel, as SQLite reports it while it
// parses: for the one that it reads first to its end.
func duplicateName(sel *ast.Select) *sqlerr.Error {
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
		return nil
	}
	return withError("duplicate WITH table name: " + unquote(first.Name))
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
	s := r.statementSelect(sel)
	if len(sel.Compounds) > 0 && r.isNext(sel.Compounds[0].Op) {
		if name != "" && names(sel, nil, name) {
			r.reject("CTE that reads itself; read a tree level by level from the application, with the keys of one level in parent IN (?, ?) for the next")
		}
		r.reject("compound SELECT in a CTE or a subquery in FROM; run each SELECT in a statement of its own, and put the rows together in the application")
	}
	body.Select = s
	r.reading = outer
}

// names reports whether a FROM or an IN in the tree has a table of the name, but for the part except, if it is
// not nil.
func names(tree ast.Node, except *ast.CTE, name string) bool {
	found := false
	ast.Walk(tree, func(n ast.Node) bool {
		if c, ok := n.(*ast.CTE); ok && c == except {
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

// bodyInJoin gives the name of the refusal of the body sel, the i-th of the items of the FROM of core,
// beside another table. columns are the names that its common table expression lists, or nil, and s is the
// scope of what sel reads. The advice is a rewrite only where that gives the rows of SQLite, and otherwise
// two statements. around is the scope of core.
func bodyInJoin(core *ast.SimpleSelect, i int, around *scope, sel *ast.Select, columns *ast.ColumnNames, s *scope) string {
	const (
		what   = "CTE or subquery in FROM beside another table; "
		first  = "run its SELECT in a statement of its own, and give what it reads as arguments, as in k IN (?, ?), then put the rows of the two together in the application"
		one    = "run its SELECT in a statement of its own, and give the values of its one row as arguments"
		groups = "join its table to the other, with its WHERE and HAVING, and GROUP BY the primary key of the other, each expression that it groups by, and the columns of the other that any clause names"
		list   = "; write what its list has for each of its columns, also those that * shows, in every clause, with AS and its name in the SELECT, and the value of an alias where anything but a lone term of ORDER BY names one that is no column of the FROM of its SELECT"
	)
	two := "run its SELECT and the rest as two statements, and put their rows together in the application"
	total := core.GroupBy != nil || core.Distinct.Kind == token.Distinct || aggregatesIn(core)
	if total || core.Limit != nil {
		two = "run its SELECT and one of the rows of the other tables as two statements, and join the rows in the application, with the aggregates, GROUP BY, DISTINCT, and LIMIT there too"
	}
	noOne := "no general rewrite as one SELECT gives these rows; " + two
	in := "where no two of its rows have the same value there, leave it out of FROM and write k IN (SELECT that value ...) with its FROM and the clauses after it, and k, with AS and its name in the SELECT, for that value elsewhere; and otherwise " + two
	items := core.From.Items
	// optional is that a row of the join can lack one of the body.
	optional, anyLeft := leftJoin(items[i].Join), false
	// parted is that another item is a body that is no part of one SELECT with this one.
	parted := false
	for j, item := range items {
		anyLeft = anyLeft || leftJoin(item.Join)
		_, using := item.Constraint.(*ast.JoinUsing)
		if using || hasWord(item.Join, "natural") || hasWord(item.Join, "full") || hasWord(item.Join, "right") && len(items) > 2 {
			// The table can have other columns in common with the others than the body has, and its
			// conditions have no one place.
			return what + two
		}
		optional = optional || j > i && hasWord(item.Join, "right")
		if j == i {
			continue
		}
		switch source := item.Source.(type) {
		case *ast.SubquerySource:
			parted = parted || shapeOf(source.Select, nil, around, nil).kind != bodyPlain
		case *ast.TableSource:
			if c, outer := around.find(source.Name); c != nil {
				parted = parted || shapeOf(c.Select, c.Columns, outer, nil).kind != bodyPlain
			}
		}
	}
	shape := shapeOf(sel, columns, s, nil)
	use := shape.usedIn(core, i, optional)
	switch {
	case shape.oneRow && !optional && !anyLeft:
		return what + one
	case shape.kind == bodyRows && !optional && !total && core.Limit == nil && (use.lookup || use.equal):
		return what + first
	case shape.kind == bodyRows, shape.kind == bodyJoined:
		return what + two
	case shape.kind == bodyGrouped && (optional || parted || len(items) > 2 || total):
		return what + two
	case use.equal && !use.lookup && !use.constant && !optional && !anyLeft && use.names == 1 && len(items) == 2:
		if shape.aliased || namesList(sel) {
			// A term that stands for a column of its list has another meaning where the list is one value.
			return what + two
		}
		return what + in
	case use.equal && !use.lookup && !use.constant, optional && use.subquery:
		return what + noOne
	case use.tested, use.null && !optional, use.computed && !use.lookup, use.equal && len(items) > 2, use.position && !optional, use.like && optional, use.aggregateInOn && anyLeft:
		return what + two
	}
	place := "write its table in its place, with its conditions in WHERE"
	switch {
	case shape.kind == bodyGrouped && use.aggregate:
		place = groups + ", with the conditions on an aggregate in HAVING"
	case shape.kind == bodyGrouped:
		place = groups
	case optional:
		place = "write its table in its place, with its conditions in ON"
	}
	if !use.other && !shape.aliased {
		return what + place
	}
	place += list
	if optional && use.null && !use.value {
		place += ", and test a column of the primary key of that table for NULL in place of a value that it computes"
	}
	if optional && use.value {
		place += ", and a value that it computes as CASE WHEN k IS NOT NULL THEN the value END, with a column k of the primary key of that table"
		if use.null {
			place += ", and test k for NULL in its place"
		}
	}
	return what + place
}

// bodyKind is what a body is for one that would write it as a part of the select around it.
type bodyKind int

const (
	// bodyPlain is a list of values, and conditions, over one table.
	bodyPlain bodyKind = iota
	// bodyGrouped has GROUP BY over one table.
	bodyGrouped
	// bodyJoined is over more than one table, a body over another that is not plain, or one with GROUP BY and a
	// column outside it, whose value SQLite can take from the row of a max.
	bodyJoined
	// bodyRows has DISTINCT, LIMIT, an aggregate without GROUP BY, or no FROM.
	bodyRows
)

// bodyColumn is a result column of a body.
type bodyColumn struct {
	// name of the column in lower case, "" for a value without an alias, and "*" for one whose alias names a
	// column before it.
	name string
	// renamed is that it is a column of the table under another name, computed that it is another value, and
	// aggregate that an aggregate is in it.
	renamed, computed, aggregate bool
	// present is that it is NULL in no row of the body, literal that it is a literal or a parameter, and
	// subquery and like that one is in it.
	present, literal, subquery, like bool
}

// bodyShape is what the advice on a body beside another table depends on.
type bodyShape struct {
	kind    bodyKind
	columns []bodyColumn
	// unnamed is that a * shows the columns of a table, whose names the pass does not know.
	unnamed bool
	// whole is that it shows every column of its table under its own name, and nothing else.
	whole bool
	// oneRow is that it has an aggregate without GROUP BY, or no FROM, and nothing that leaves out its row.
	oneRow bool
	// found is that its WHERE compares a column with a constant by =, which can find its rows.
	found bool
	// aliased is that a clause of it other than ORDER BY names an alias of its list, which is a name of nothing
	// or of a column of another table once its clauses are in the select around it.
	aliased bool
}

// shapeOf the body sel, whose common table expression lists the names of columns, which can be nil. s is the
// scope around sel, and seen has the common table expressions around it, since one can read itself where
// nothing has refused that yet.
func shapeOf(sel *ast.Select, columns *ast.ColumnNames, s *scope, seen []*ast.CTE) bodyShape {
	core, ok := sel.First.(*ast.SimpleSelect)
	if !ok || len(sel.Compounds) > 0 {
		return bodyShape{kind: bodyRows}
	}
	s = s.inner(sel)
	inner := bodyShape{unnamed: true, whole: true}
	several := false
	if core.From != nil {
		several = len(core.From.Items) > 1
		switch source := core.From.Items[0].Source.(type) {
		case *ast.SubquerySource:
			inner = shapeOf(source.Select, nil, s, seen)
		case *ast.TableSource:
			if c, outer := s.find(source.Name); c != nil && !slices.Contains(seen, c) {
				inner = shapeOf(c.Select, c.Columns, outer, append(slices.Clip(seen), c))
			}
		case *ast.NestedFrom:
			inner.kind = bodyJoined
		}
	}
	var shape bodyShape
	grouped := core.GroupBy != nil
	single := core.From == nil || !grouped && (core.Having != nil || aggregatesIn(core))
	shape.oneRow = single && core.Having == nil && core.Limit == nil && (core.From != nil || core.Where == nil)
	shape.found = inner.found || core.Where != nil && findsByConstant(core.Where.X)
	shape.aliased = inner.aliased || clausesNameAlias(core)
	switch {
	case single, core.Limit != nil, core.Distinct.Kind == token.Distinct:
		shape.kind = bodyRows
	case several, inner.kind != bodyPlain && (grouped || inner.kind != bodyRows), grouped && namesOutsideGroups(core):
		shape.kind = bodyJoined
	case grouped:
		shape.kind = bodyGrouped
	default:
		shape.kind, shape.oneRow = inner.kind, inner.oneRow && core.Where == nil
	}
	for _, c := range core.Columns {
		if c.Star.Present() {
			shape.columns = append(shape.columns, inner.columns...)
			shape.unnamed = shape.unnamed || inner.unnamed
			continue
		}
		column, source := bodyColumn{}, ""
		if ref, ok := c.Expr.(*ast.ColumnRef); ok && !isTrueOrFalse(ref) {
			source = asciiLower(unquote(ref.Column))
			if i := slices.IndexFunc(inner.columns, func(c bodyColumn) bool { return c.name == source }); i >= 0 {
				column = inner.columns[i]
			}
		} else {
			column = bodyColumn{computed: true, aggregate: aggregateResult(c.Expr), present: isPresent(c.Expr), literal: isLiteral(c.Expr), subquery: hasSubquery(c.Expr), like: isLike(c.Expr)}
		}
		column.name = source
		if c.Alias.Present() {
			column.name = asciiLower(unquote(c.Alias))
			column.renamed = column.renamed || source != "" && source != column.name
		}
		if shape.unnamed && column.computed {
			// SQLite takes the first column of a name, which the * before it can show.
			column.present = false
			if readsName(c.Expr, column.name) {
				column.name = "*"
			}
		}
		shape.columns = append(shape.columns, column)
	}
	shape.whole = len(core.Columns) == 1 && core.Columns[0].Star.Present() && inner.whole && columns == nil
	if columns != nil {
		known := shape.columns
		value := bodyColumn{renamed: true, computed: slices.ContainsFunc(known, func(c bodyColumn) bool { return c.computed }), aggregate: shape.kind == bodyGrouped}
		shape.columns = nil
		for i, n := range columns.Columns {
			// After a * over a table, any of the names can be that of a computed value.
			column := value
			if !shape.unnamed && i < len(known) {
				column = known[i]
				column.renamed = column.renamed || column.name != asciiLower(unquote(n.Name))
			}
			column.name = asciiLower(unquote(n.Name))
			shape.columns = append(shape.columns, column)
		}
		shape.unnamed = false
	}
	return shape
}

// isPresent reports whether the expression e of a select list is NULL in no row, as far as its form says: a
// literal, or a call of coalesce or ifnull with one.
func isPresent(e ast.Expr) bool {
	switch e := e.(type) {
	case *ast.Literal:
		return !isNull(e)
	case *ast.FuncCall:
		name := asciiLower(unquote(e.Name))
		return (name == "coalesce" || name == "ifnull") && slices.ContainsFunc(e.Args, isPresent)
	}
	return false
}

// findsByConstant reports whether one of the conditions of e, joined by AND, compares a column with a literal
// or a parameter by =.
func findsByConstant(e ast.Expr) bool {
	x, ok := withoutParentheses(e).(*ast.Binary)
	if !ok {
		return false
	}
	if x.Op.Kind == token.And {
		return findsByConstant(x.X) || findsByConstant(x.Y)
	}
	_, left := x.X.(*ast.ColumnRef)
	_, right := x.Y.(*ast.ColumnRef)
	return x.Op.Kind == token.EQ && (left && isLiteral(x.Y) || right && isLiteral(x.X))
}

// namesList reports whether GROUP BY or ORDER BY of sel has a term that stands for a column of its list, a
// position or an alias.
func namesList(sel *ast.Select) bool {
	core, ok := sel.First.(*ast.SimpleSelect)
	if !ok {
		return false
	}
	var terms []ast.Expr
	if core.GroupBy != nil {
		terms = append(terms, core.GroupBy.Exprs...)
	}
	if core.OrderBy != nil {
		for _, t := range core.OrderBy.Terms {
			terms = append(terms, t.X)
		}
	}
	return slices.ContainsFunc(terms, func(e ast.Expr) bool { return isLiteral(e) || aliasIn(core, e) != nil })
}

// aliasIn gives the result column of core whose alias is the name e, without a table, or nil.
func aliasIn(core *ast.SimpleSelect, e ast.Node) *ast.ResultColumn {
	ref, ok := e.(*ast.ColumnRef)
	if !ok || ref.Table.Present() {
		return nil
	}
	i := slices.IndexFunc(core.Columns, func(c *ast.ResultColumn) bool {
		return c.Alias.Present() && nameKey(c.Alias) == nameKey(ref.Column)
	})
	if i < 0 {
		return nil
	}
	return core.Columns[i]
}

// clausesNameAlias reports whether WHERE, GROUP BY, or HAVING of core names an alias of its list. An alias
// whose value reads a column of its name is hidden by that column there.
func clausesNameAlias(core *ast.SimpleSelect) bool {
	found := false
	see := func(n ast.Node) {
		ast.Walk(n, func(n ast.Node) bool {
			if _, ok := n.(*ast.Select); ok {
				return false
			}
			c := aliasIn(core, n)
			found = found || c != nil && !readsName(c.Expr, asciiLower(unquote(c.Alias)))
			return !found
		})
	}
	if core.Where != nil {
		see(core.Where)
	}
	if core.GroupBy != nil {
		see(core.GroupBy)
	}
	if core.Having != nil {
		see(core.Having)
	}
	return found
}

// namesOutsideGroups reports whether the list of core, which has GROUP BY, can have a value outside its
// aggregates that differs within a group: one that is no term by its position, and that reads a column which is
// no term. A name in GROUP BY that is also the alias of another value is neither for certain, since the table
// can have a column of that name.
func namesOutsideGroups(core *ast.SimpleSelect) bool {
	columns, positions := map[string]bool{}, map[int]bool{}
	for _, e := range core.GroupBy.Exprs {
		if l, ok := e.(*ast.Literal); ok {
			if n, err := strconv.Atoi(l.Value.Text); err == nil && n >= 1 && n <= len(core.Columns) {
				positions[n-1] = true
				e = core.Columns[n-1].Expr
			}
		} else if c := aliasIn(core, e); c != nil && !readsName(c.Expr, asciiLower(unquote(c.Alias))) {
			continue
		}
		if ref, ok := e.(*ast.ColumnRef); ok {
			columns[nameKey(ref.Column)] = true
		}
	}
	for i, c := range core.Columns {
		if c.Expr == nil {
			return true
		}
		if positions[i] {
			continue
		}
		outside := false
		ast.Walk(c.Expr, func(n ast.Node) bool {
			if e, ok := n.(*ast.FuncCall); ok && aggregateResult(e) {
				return false
			}
			ref, ok := n.(*ast.ColumnRef)
			outside = outside || ok && !columns[nameKey(ref.Column)] && !isTrueOrFalse(ref)
			return !outside
		})
		if outside {
			return true
		}
	}
	return false
}

// hasWindow reports whether a function in sel has OVER, which is refused wherever it is.
func hasWindow(sel *ast.Select) bool {
	found := false
	ast.Walk(sel, func(n ast.Node) bool {
		c, ok := n.(*ast.FuncCall)
		found = found || ok && c.Over != nil
		return !found
	})
	return found
}

// isLiteral reports whether e is a literal or a parameter, also after a sign.
func isLiteral(e ast.Expr) bool {
	if u, ok := e.(*ast.Unary); ok && (u.Op.Kind == token.Minus || u.Op.Kind == token.Plus) {
		e = u.X
	}
	switch e.(type) {
	case *ast.Literal, *ast.Variable:
		return true
	}
	return false
}

// isLike reports whether e is a condition with a LIKE, which no CASE takes as its value.
func isLike(e ast.Expr) bool {
	switch e := withoutParentheses(e).(type) {
	case *ast.Like:
		return true
	case *ast.Binary:
		return (e.Op.Kind == token.And || e.Op.Kind == token.Or) && (isLike(e.X) || isLike(e.Y))
	}
	return false
}

// readsName reports whether a column of the name, in lower case, is in e.
func readsName(e ast.Expr, name string) bool {
	found := false
	ast.Walk(e, func(n ast.Node) bool {
		ref, ok := n.(*ast.ColumnRef)
		found = found || ok && asciiLower(unquote(ref.Column)) == name
		return !found
	})
	return found
}

// bodyUse is how a select names the columns of a body in its FROM.
type bodyUse struct {
	// other is that it names one, itself or by a *, that is no column of the table of that name, or an alias of
	// its own list, which the table can have as a column. value is that one of these is computed, and subquery
	// and like that one of these has one, each outside the ON that joins the body, which reads a row that it has.
	other, value, subquery, like bool
	// computed is that a condition of WHERE or an ON names such a value, aggregate that one names an
	// aggregate, and aggregateInOn that one of an ON does.
	computed, aggregate, aggregateInOn bool
	// null is that a condition tests a value for NULL that is NULL in no row of the body, and tested that one
	// is or tests any other of the values without a comparison, which takes no CASE and no other expression.
	null, tested bool
	// position is that GROUP BY or ORDER BY has a literal of the body as a term, which would be a position
	// in its place.
	position bool
	// lookup is that an equality of two columns names no computed value, so that it can find the rows of a
	// table, constant that one with a constant does, and equal that one of two columns names such a value.
	lookup, constant, equal bool
	// names counts the columns of the body that the select names, and is more than one for a *.
	names int
}

// usedIn gives how the select core names the columns of the body b, the i-th of the items of its FROM.
// optional is that a row of the join can lack one of the body.
func (b bodyShape) usedIn(core *ast.SimpleSelect, i int, optional bool) bodyUse {
	use := bodyUse{constant: b.found}
	items := core.From.Items
	table := ""
	if source, ok := items[i].Source.(*ast.TableSource); ok {
		table = asciiLower(unquote(source.Name.Name))
	}
	if items[i].Alias.Present() {
		table = asciiLower(unquote(items[i].Alias))
	}
	own := false
	see := func(c bodyColumn) {
		use.other = use.other || c.renamed || c.computed
		if own {
			return
		}
		use.value = use.value || c.computed
		use.subquery = use.subquery || c.subquery
		use.like = use.like || c.like
	}
	// named gives the column of the body that e is, or one that is neither computed nor renamed.
	named := func(e ast.Node) bodyColumn {
		ref, ok := e.(*ast.ColumnRef)
		if !ok || ref.Table.Present() && asciiLower(unquote(ref.Table)) != table {
			return bodyColumn{}
		}
		// SQLite takes the first of several columns of a name.
		if i := slices.IndexFunc(b.columns, func(c bodyColumn) bool { return c.name == asciiLower(unquote(ref.Column)) }); i >= 0 {
			return b.columns[i]
		}
		return bodyColumn{}
	}
	for _, c := range core.Columns {
		if c.Star.Present() && (!c.Table.Present() || asciiLower(unquote(c.Table)) == table) {
			use.other = use.other || !b.whole
			use.names += 2
			for _, c := range b.columns {
				see(c)
			}
		}
	}
	// through gives the value of the alias that e is, and otherwise e.
	through := func(e ast.Node) ast.Node {
		c := aliasIn(core, e)
		if c == nil || slices.ContainsFunc(b.columns, func(b bodyColumn) bool { return b.name == asciiLower(unquote(c.Alias)) }) {
			return e
		}
		return c.Expr
	}
	seen := map[string]bool{}
	unaliased := slices.ContainsFunc(b.columns, func(c bodyColumn) bool { return c.computed && c.name == "" })
	join, _ := items[max(i, min(1, len(items)-1))].Constraint.(*ast.JoinOn)
	var names func(n ast.Node)
	names = func(n ast.Node) {
		ast.Walk(n, func(n ast.Node) bool {
			switch n := n.(type) {
			case ast.FromSource:
				return false
			case *ast.JoinOn:
				if n == join && !own {
					own = true
					names(n)
					own = false
					return false
				}
			case *ast.ColumnRef:
				name := asciiLower(unquote(n.Column))
				known := slices.ContainsFunc(b.columns, func(c bodyColumn) bool { return c.name == name })
				if n.Table.Present() && asciiLower(unquote(n.Table)) == table || !n.Table.Present() && (known || b.unnamed) {
					seen[name] = true
				}
				use.other = use.other || !known && aliasIn(core, n) != nil
				// A value without an alias has its text as its name.
				// The text of a value has a sign that no name without quotes has.
				if of := n.Table.Present() && asciiLower(unquote(n.Table)) == table || !n.Table.Present() && strings.ContainsAny(name, " ()+-*/%|<>='"); of && unaliased && !known {
					see(bodyColumn{computed: true})
				}
				see(named(n))
			}
			return true
		})
	}
	names(core)
	use.names += len(seen)
	if core.GroupBy != nil {
		for _, e := range core.GroupBy.Exprs {
			use.position = use.position || named(through(e)).literal
		}
	}
	if core.OrderBy != nil {
		for _, t := range core.OrderBy.Terms {
			use.position = use.position || named(t.X).literal
		}
	}

	// test of the operand e, for NULL or not.
	test := func(e ast.Expr, null bool) {
		c := named(through(e))
		byKey := null && c.present
		use.null = use.null || c.computed && byKey
		use.tested = use.tested || c.computed && !byKey
	}
	// of gives what e names of the computed columns of the body.
	of := func(e ast.Expr) bodyColumn {
		var found bodyColumn
		ast.Walk(e, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.NullTest:
				test(n.X, true)
			case *ast.Is:
				test(n.X, isNull(n.Y))
			case *ast.Binary:
				if n.Op.Kind == token.And || n.Op.Kind == token.Or {
					test(n.X, false)
					test(n.Y, false)
				}
			}
			ast.Walk(through(n), func(n ast.Node) bool {
				c := named(n)
				found.computed, found.aggregate = found.computed || c.computed, found.aggregate || c.aggregate
				return true
			})
			return true
		})
		return found
	}
	isColumn := func(e ast.Expr) bool {
		ref, ok := e.(*ast.ColumnRef)
		return ok && !isTrueOrFalse(ref)
	}
	var read func(e ast.Expr, on, finds bool)
	read = func(e ast.Expr, on, finds bool) {
		e = withoutParentheses(e)
		x, ok := e.(*ast.Binary)
		if ok && x.Op.Kind == token.And {
			read(x.X, on, finds)
			read(x.Y, on, finds)
			return
		}
		test(e, false)
		c := of(e)
		use.computed = use.computed || c.computed
		use.aggregate = use.aggregate || c.aggregate
		use.aggregateInOn = use.aggregateInOn || c.aggregate && on
		if !ok || x.Op.Kind != token.EQ || !finds {
			return
		}
		switch columns := isColumn(x.X) && isColumn(x.Y); {
		case columns && (named(x.X).literal || named(x.Y).literal):
			// The rows of the table after it are then found by the constant.
			use.constant = true
			use.lookup = use.lookup || i == 0 && len(items) == 2 && !optional
		case columns:
			use.equal = use.equal || c.computed
			use.lookup = use.lookup || !c.computed
		case !c.computed:
			use.constant = true
		}
	}
	anyLeft := slices.ContainsFunc(items, func(item *ast.FromItem) bool { return leftJoin(item.Join) })
	for _, item := range items {
		if on, ok := item.Constraint.(*ast.JoinOn); ok {
			read(on.X, true, true)
		}
	}
	if core.Where != nil {
		// WHERE finds no rows of the table after a LEFT JOIN.
		read(core.Where.X, false, !anyLeft)
	}
	return use
}

// aggregatesIn reports whether the select list of core has an aggregate.
func aggregatesIn(core *ast.SimpleSelect) bool {
	return slices.ContainsFunc(core.Columns, func(c *ast.ResultColumn) bool {
		return c.Expr != nil && aggregateResult(c.Expr)
	})
}
