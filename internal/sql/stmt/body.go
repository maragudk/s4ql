package stmt

import (
	"slices"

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
// two statements.
func bodyInJoin(core *ast.SimpleSelect, i int, sel *ast.Select, columns *ast.ColumnNames, s *scope) string {
	const (
		what   = "CTE or subquery in FROM beside another table; "
		two    = "run its SELECT and the rest as two statements, and put their rows together in the application"
		noOne  = "no one SELECT that s4ql runs gives these rows; " + two
		first  = "run its SELECT in a statement of its own, and give what it reads as arguments, as in k IN (?, ?), then put the rows of the two together in the application"
		groups = "join its table to the other, and GROUP BY the primary key of the other, the columns that it groups by, and those that the SELECT names"
	)
	items := core.From.Items
	// optional is that a row of the join can lack one of the body.
	optional, anyLeft := leftJoin(items[i].Join), false
	for j, item := range items {
		anyLeft = anyLeft || leftJoin(item.Join)
		_, using := item.Constraint.(*ast.JoinUsing)
		if using || hasWord(item.Join, "natural") || hasWord(item.Join, "full") || hasWord(item.Join, "right") && len(items) > 2 {
			// The table can have other columns in common with the others than the body has, and its
			// conditions have no one place.
			return what + two
		}
		optional = optional || j > i && hasWord(item.Join, "right")
	}
	shape := shapeOf(sel, columns, s, nil)
	use := shape.usedIn(core, i, anyLeft)
	star := ""
	if !shape.whole && slices.ContainsFunc(core.Columns, func(c *ast.ResultColumn) bool { return c.Star.Present() }) {
		star = ", and name the columns that it shows in place of *"
	}
	switch {
	case shape.kind == bodyRows && !optional:
		return what + first
	case shape.kind == bodyRows, shape.kind == bodyJoined:
		return what + two
	case shape.kind == bodyGrouped && (optional || len(items) > 2 || core.GroupBy != nil || core.Distinct.Kind == token.Distinct || aggregatesIn(core)):
		return what + two
	case use.joins, optional && shape.subquery:
		return what + noOne
	case use.tested, use.null && !optional, use.computed && !use.lookup, use.aggregateInOn && anyLeft:
		return what + two
	case shape.kind == bodyGrouped && use.aggregate:
		return what + groups + ", with the conditions on an aggregate in HAVING" + star
	case shape.kind == bodyGrouped:
		return what + groups + star
	case optional && shape.computes():
		null := ""
		if use.null {
			null = ", and test k for NULL in its place"
		}
		return what + "write its table in its place, with its conditions in ON, and each value that it computes as CASE WHEN k IS NOT NULL THEN the value END, with a column k of the primary key of that table" + null + star
	case optional:
		return what + "write its table in its place, with its conditions in ON" + star
	}
	return what + "write its table in its place, with its conditions in WHERE" + star
}

// bodyKind is what a body is for one that would write it as a part of the select around it.
type bodyKind int

const (
	// bodyPlain is a list of values, and conditions, over one table.
	bodyPlain bodyKind = iota
	// bodyGrouped has GROUP BY over one table.
	bodyGrouped
	// bodyJoined is over more than one table, or a body over another that is not plain.
	bodyJoined
	// bodyRows has DISTINCT, LIMIT, an aggregate without GROUP BY, or no FROM.
	bodyRows
)

// bodyColumn is a result column of a body.
type bodyColumn struct {
	// name of the column in lower case.
	name string
	// computed is that it is a value other than a column of a table, and aggregate that an aggregate is in it.
	computed, aggregate bool
	// present is that it is NULL in no row of the body.
	present bool
}

// bodyShape is what the advice on a body beside another table depends on.
type bodyShape struct {
	kind    bodyKind
	columns []bodyColumn
	// unnamed is that a * shows the columns of a table, whose names the pass does not know.
	unnamed bool
	// whole is that it shows every column of its table under its own name, and nothing else.
	whole bool
	// subquery is that a result column has one.
	subquery bool
}

// shapeOf the body sel, whose common table expression lists the names of columns, which can be nil. s is the
// scope around sel, and seen has the common table expressions around it, since one can read itself where
// nothing has refused that yet.
func shapeOf(sel *ast.Select, columns *ast.ColumnNames, s *scope, seen []*ast.CTE) bodyShape {
	core, ok := sel.First.(*ast.SimpleSelect)
	if !ok || len(sel.Compounds) > 0 || core.From == nil {
		return bodyShape{kind: bodyRows}
	}
	s = s.inner(sel)
	inner := bodyShape{unnamed: true, whole: true}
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
	shape := bodyShape{kind: bodyPlain, subquery: inner.subquery}
	switch grouped := core.GroupBy != nil; {
	case core.Limit != nil, core.Distinct.Kind == token.Distinct, !grouped && (core.Having != nil || aggregatesIn(core)):
		shape.kind = bodyRows
	case len(core.From.Items) > 1, inner.kind != bodyPlain && (grouped || inner.kind != bodyRows):
		shape.kind = bodyJoined
	case grouped:
		shape.kind = bodyGrouped
	default:
		shape.kind = inner.kind
	}
	for _, c := range core.Columns {
		if c.Star.Present() {
			shape.columns = append(shape.columns, inner.columns...)
			shape.unnamed = shape.unnamed || inner.unnamed
			continue
		}
		var column bodyColumn
		if ref, ok := c.Expr.(*ast.ColumnRef); ok && !isTrueOrFalse(ref) {
			column.name = asciiLower(dequote(ref.Column))
			if i := slices.IndexFunc(inner.columns, func(c bodyColumn) bool { return c.name == column.name }); i >= 0 {
				column = inner.columns[i]
			}
		} else {
			column = bodyColumn{computed: true, aggregate: aggregateResult(c.Expr), present: isPresent(c.Expr)}
			shape.subquery = shape.subquery || hasSubquery(c.Expr)
		}
		if c.Alias.Present() {
			column.name = asciiLower(dequote(c.Alias))
		}
		shape.columns = append(shape.columns, column)
	}
	shape.whole = len(core.Columns) == 1 && core.Columns[0].Star.Present() && inner.whole && columns == nil
	if columns != nil {
		computes, known := shape.computes(), shape.columns
		shape.columns = nil
		for i, n := range columns.Columns {
			// After a * over a table, any of the names can be that of a computed value.
			column := bodyColumn{computed: computes, aggregate: computes && shape.kind == bodyGrouped}
			if !shape.unnamed && i < len(known) {
				column = known[i]
			}
			column.name = asciiLower(dequote(n.Name))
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
		name := asciiLower(dequote(e.Name))
		return (name == "coalesce" || name == "ifnull") && slices.ContainsFunc(e.Args, isPresent)
	}
	return false
}

// computes reports whether a result column is a value other than a column of a table.
func (b bodyShape) computes() bool {
	return slices.ContainsFunc(b.columns, func(c bodyColumn) bool { return c.computed })
}

// bodyUse is how the conditions of a join name the values that a body computes.
type bodyUse struct {
	// computed is that one names such a value, aggregate that it names an aggregate, and aggregateInOn that
	// one of an ON does.
	computed, aggregate, aggregateInOn bool
	// null is that one tests a value for NULL that is NULL in no row of the body, and tested that one is or
	// tests any other of the values without a comparison, which takes no CASE and no other expression.
	null, tested bool
	// lookup is that an equality of two columns names none, so that it can find the rows of a table.
	lookup bool
	// joins is that the only equality of columns has such a value on a side, where no equality with
	// a constant could find the rows of a table either.
	joins bool
}

// usedIn gives how the ONs and the WHERE of core name the values that the body b computes, the i-th of the
// items of its FROM. anyLeft is that a LEFT JOIN is among them, so that WHERE finds no rows.
func (b bodyShape) usedIn(core *ast.SimpleSelect, i int, anyLeft bool) bodyUse {
	var use bodyUse
	item := core.From.Items[i]
	table := ""
	if source, ok := item.Source.(*ast.TableSource); ok {
		table = asciiLower(dequote(source.Name.Name))
	}
	if item.Alias.Present() {
		table = asciiLower(dequote(item.Alias))
	}
	// named gives the computed column of the body that e is, if any.
	named := func(e ast.Node) (bodyColumn, bool) {
		ref, ok := e.(*ast.ColumnRef)
		if !ok || ref.Table.Present() && asciiLower(dequote(ref.Table)) != table {
			return bodyColumn{}, false
		}
		i := slices.IndexFunc(b.columns, func(c bodyColumn) bool { return c.computed && c.name == asciiLower(dequote(ref.Column)) })
		if i < 0 {
			return bodyColumn{}, false
		}
		return b.columns[i], true
	}
	// test of the operand e, for NULL or not.
	test := func(e ast.Expr, null bool) {
		c, ok := named(e)
		byKey := null && c.present
		use.null = use.null || ok && byKey
		use.tested = use.tested || ok && !byKey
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
			if c, ok := named(n); ok {
				found.computed, found.aggregate = true, found.aggregate || c.aggregate
			}
			return true
		})
		return found
	}
	isColumn := func(e ast.Expr) bool {
		ref, ok := e.(*ast.ColumnRef)
		return ok && !isTrueOrFalse(ref)
	}
	var constant, equal bool
	var read func(e ast.Expr, on bool)
	read = func(e ast.Expr, on bool) {
		x, ok := e.(*ast.Binary)
		if ok && x.Op.Kind == token.And {
			read(x.X, on)
			read(x.Y, on)
			return
		}
		test(e, false)
		c := of(e)
		use.computed = use.computed || c.computed
		use.aggregate = use.aggregate || c.aggregate
		use.aggregateInOn = use.aggregateInOn || c.aggregate && on
		if !ok || x.Op.Kind != token.EQ || !on && anyLeft {
			return
		}
		columns := isColumn(x.X) && isColumn(x.Y)
		equal = equal || columns && c.computed
		use.lookup = use.lookup || columns && !c.computed
		constant = constant || !columns && !c.computed
	}
	for _, item := range core.From.Items {
		if on, ok := item.Constraint.(*ast.JoinOn); ok {
			read(on.X, true)
		}
	}
	if core.Where != nil {
		read(core.Where.X, false)
	}
	use.joins = equal && !use.lookup && !constant
	return use
}

// aggregatesIn reports whether the select list of core has an aggregate.
func aggregatesIn(core *ast.SimpleSelect) bool {
	return slices.ContainsFunc(core.Columns, func(c *ast.ResultColumn) bool {
		return c.Expr != nil && aggregateResult(c.Expr)
	})
}
