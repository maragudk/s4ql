package stmt

import (
	"fmt"
	"slices"

	"maragu.dev/s4ql/internal/sql/ast"
)

// Join reads Table once for each row of the tables before it. On holds
// the conditions in text order, with parameters numbered before WHERE.
// Left is set for LEFT JOIN and LEFT OUTER JOIN, which keep a row of the
// tables before it that no row of Table matches, with NULL for each column of Table.
// Body is what the join reads in place of a table, or nil, as [Select.Body] is for the first one.
type Join struct {
	Left         bool
	Table, Alias Name
	Body         *Body
	On           []Condition
}

// Bodies gives what each item of the FROM of the select reads in place of a table, in the order of the text, with
// nil for a table.
func (s *Select) Bodies() []*Body {
	bodies := []*Body{s.Body}
	for _, j := range s.Joins {
		bodies = append(bodies, j.Body)
	}
	return bodies
}

// Tables gives the names of the tables that the select reads, each place in the text once: those of its FROM, of its
// [Select.Bodies], and of its subqueries, at any depth.
func (s *Select) Tables() []Name {
	var tables []Name
	seen := map[*Body]bool{}
	var read func(s *Select)
	read = func(s *Select) {
		names := []Name{s.Table}
		for _, j := range s.Joins {
			names = append(names, j.Table)
		}
		for i, b := range s.Bodies() {
			switch {
			case b == nil && names[i] != Name{}:
				tables = append(tables, names[i])
			case b != nil && !seen[b]:
				seen[b] = true
				read(b.Select)
				for _, a := range b.Arms {
					read(a.Select)
				}
			}
		}
		for i := range s.Subqueries {
			read(&s.Subqueries[i])
		}
	}
	read(s)
	return tables
}

// JoinsBody reports whether the select joins tables, of which one is a body.
func (s *Select) JoinsBody() bool {
	return s.Joins != nil && slices.ContainsFunc(s.Bodies(), func(b *Body) bool { return b != nil })
}

// On gives the conditions of every ON of the select, in the order of the text.
func (s *Select) On() []Condition {
	var on []Condition
	for _, j := range s.Joins {
		on = append(on, j.On...)
	}
	return on
}

// fromTable reads the i-th of the items of the FROM of core: the name of a table, or of a common table
// expression with its body, or a subquery, which has a body and no name; and its alias.
func (r *recognizer) fromTable(core *ast.SimpleSelect, i int) (Name, Name, *Body) {
	items := core.From.Items
	item := items[i]
	r.accept(item)
	var table Name
	var body *Body
	start := r.at()
	alone := func(what string) {
		if start == item.Source.Bounds().Start && r.inSubquery() {
			r.reject(what)
		}
	}
	switch source := item.Source.(type) {
	case *ast.TableSource:
		c, _ := r.scope.find(source.Name)
		if c != nil {
			alone("CTE in a subquery")
			body = r.bodies[c]
		}
		r.accept(source)
		if c != nil && nameKey(source.Name.Name) != schemaTable {
			table = r.tableName(source.Name)
		} else {
			table = r.readName(source.Name)
		}
	case *ast.SubquerySource:
		alone("subquery in FROM of a subquery")
		r.accept(source)
		r.take(source.LParen)
		body = &Body{}
		r.body(source.Select, source.RParen, "", body)
		r.take(source.RParen)
	default:
		switch source := item.Source.(type) {
		case *ast.NestedFrom:
			if r.isNext(source.LParen) {
				r.rejectNested(items)
			}
		case *ast.TableFunction:
			r.schemaFunction(source)
		}
		r.unexpected()
	}
	var alias Name
	if item.Alias.Present() {
		if item.As.Present() {
			r.take(item.As)
		}
		alias = r.name(item.Alias)
	}
	return table, alias, body
}

// joins of the FROM of core after its first table, and the height of each ON as SQLite counts it.
func (r *recognizer) joins(core *ast.SimpleSelect) ([]Join, []int) {
	var joins []Join
	var depths []int
	for i := 1; i < len(core.From.Items); i++ {
		j, depth := r.join(core, i)
		joins, depths = append(joins, j), append(depths, depth)
	}
	return joins, depths
}

// join of the i-th of the items of the FROM of core, which is the table of the number n in it.
func (r *recognizer) join(core *ast.SimpleSelect, i int) (Join, int) {
	item, n := core.From.Items[i], i+1
	op := item.Join
	if r.at() != op.Bounds().Start {
		r.unexpected()
	}
	if op.Comma.Present() {
		if f, ok := item.Source.(*ast.TableFunction); ok && nodeName(f) != nodeNames["TableFunction"] {
			r.reject(nodeName(f))
		}
		r.reject("comma join")
	}
	// SQLite takes 64 tables. A join of that many is more likely a mistake than a question.
	const most = 8
	if n > most {
		r.reject(fmt.Sprintf("join of more than %v tables", most))
	}
	r.accept(op)
	// SQLite takes the words in any order, and LEFT with RIGHT as FULL.
	word := func(text string) bool { return hasWord(op, text) }
	left := word("left")
	for _, w := range op.Words {
		switch asciiLower(w.Text) {
		case "natural":
			r.reject("NATURAL join")
		case "left", "right", "full":
			switch {
			case word("natural"), word("inner"), word("cross"):
				// That word is refused in its turn.
			case word("full"), left && word("right"):
				r.reject("FULL join")
			case !left:
				if n > 2 {
					r.reject("RIGHT join after another join")
				}
				r.reject("RIGHT join")
			}
		case "inner", "cross":
			if len(op.Words) != 1 {
				r.reject("combination of join operators")
			}
		case "outer":
			if !slices.ContainsFunc([]string{"left", "right", "full", "natural", "inner", "cross"}, word) {
				r.reject("join operator")
			}
		default:
			r.reject("join operator")
		}
		r.take(w)
	}
	r.take(op.Join)
	j := Join{Left: left}
	var depth int
	j.Table, j.Alias, j.Body = r.fromTable(core, i)
	switch c := item.Constraint.(type) {
	case *ast.JoinUsing:
		r.reject("USING clause")
	case *ast.JoinOn:
		r.accept(c)
		r.take(c.On)
		around := r.inLeft
		r.inLeft = around || left
		j.On, depth = r.conditions(c.X)
		r.inLeft = around
		r.checkWhereDepth(j.On, depth)
	default:
		r.reject("join without ON")
	}
	return j, depth
}

func hasWord(op *ast.JoinOp, text string) bool {
	return op != nil && slices.ContainsFunc(op.Words, func(w ast.Token) bool { return asciiLower(w.Text) == text })
}

// rejectJoinIn refuses the subquery core if it reads more than one table.
func (r *recognizer) rejectJoinIn(core *ast.SimpleSelect) {
	if core.From == nil {
		return
	}
	nested, _ := core.From.Items[0].Source.(*ast.NestedFrom)
	var at int
	switch {
	case len(core.From.Items) > 1:
		at = core.From.Items[1].Join.Bounds().Start
	case len(unwrap(nested)) > 1:
		at = nested.LParen.Offset
	default:
		return
	}
	what, by := "join in a subquery", ""
	switch r.tree.Cmd.(type) {
	case *ast.Update:
		what, by = "join in UPDATE", " by a subquery"
	case *ast.Delete:
		what, by = "join in DELETE", " by a subquery"
	}
	switch {
	case r.inDefault:
		what = "join in DEFAULT"
	case namesOutside(core, nil):
		what += by + " that names a table outside it"
	}
	panic(stop{&NotSupportedError{What: what, Offset: at}})
}

// namesOutside reports whether a column of the select has a table that is neither in its FROM nor among the
// tables around it that names holds.
func namesOutside(sel ast.Node, names []string) bool {
	names = slices.Clip(names)
	var columns []string
	var inner []ast.Node
	ast.Walk(sel, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.Select:
			if n != sel {
				inner = append(inner, n)
				return false
			}
		case *ast.ColumnRef:
			if n.Table.Present() {
				columns = append(columns, asciiLower(dequote(n.Table)))
			}
		case *ast.FromItem:
			names = append(names, tableNames(n)...)
		}
		return true
	})
	return slices.ContainsFunc(columns, func(table string) bool { return !slices.Contains(names, table) }) ||
		slices.ContainsFunc(inner, func(n ast.Node) bool { return namesOutside(n, names) })
}

// tableNames gives the names that the items of a FROM in n go by, each its alias or its table.
func tableNames(n ast.Node) []string {
	var names []string
	ast.Walk(n, func(n ast.Node) bool {
		if item, ok := n.(*ast.FromItem); ok {
			if source, ok := item.Source.(*ast.TableSource); item.Alias.Present() {
				names = append(names, asciiLower(dequote(item.Alias)))
			} else if ok {
				names = append(names, asciiLower(dequote(source.Name.Name)))
			}
		}
		_, inner := n.(*ast.Select)
		return !inner
	})
	return names
}

// unwrap gives the items in the parentheses of nested, without further parentheses around all of them.
func unwrap(nested *ast.NestedFrom) []*ast.FromItem {
	if nested == nil {
		return nil
	}
	if len(nested.Items) == 1 {
		if within, ok := nested.Items[0].Source.(*ast.NestedFrom); ok {
			return unwrap(within)
		}
	}
	return nested.Items
}

// rejectNested refuses the parentheses in the items of a FROM, by the join in them that has a refusal of its own,
// or else by the parentheses.
func (r *recognizer) rejectNested(items []*ast.FromItem) {
	several := func(item *ast.FromItem) bool {
		nested, _ := item.Source.(*ast.NestedFrom)
		return len(unwrap(nested)) > 1
	}
	// using is that a USING follows several tables in parentheses.
	var full, right, rightAfter, leftOf, using bool
	// A RIGHT JOIN within the parentheses of a LEFT JOIN waits until they are a SELECT of their own.
	var walk func(items []*ast.FromItem, within bool)
	walk = func(items []*ast.FromItem, within bool) {
		for i, item := range items {
			toLeft, toRight := hasWord(item.Join, "left"), hasWord(item.Join, "right")
			full = full || hasWord(item.Join, "full") || toLeft && toRight
			right = right || toRight && !within
			rightAfter = rightAfter || toRight && !within && (i > 1 || several(items[0]))
			leftOf = leftOf || toLeft && several(item)
			_, by := item.Constraint.(*ast.JoinUsing)
			using = using || by && several(item)
			nested, _ := item.Source.(*ast.NestedFrom)
			walk(unwrap(nested), within || toLeft)
		}
	}
	walk(items, false)
	switch {
	case full:
		r.reject("FULL join")
	case rightAfter:
		r.reject("RIGHT join after another join")
	case right:
		r.reject("RIGHT join")
	case leftOf:
		r.reject("LEFT JOIN of a join in parentheses")
	case using:
		r.reject("USING clause")
	}
	r.reject("join in parentheses")
}

func (r *recognizer) reference(x *ast.ColumnRef) Name {
	if !x.Table.Present() {
		return r.name(x.Column)
	}
	// No column of VALUES is one of a table, so SQLite gives `no such column` for it with its table too.
	if !r.qualified && !r.inValues || x.Schema.Present() {
		r.reject("column with the name of a table")
	}
	r.hasQualifier = true
	t := r.name(x.Table)
	r.take(x.Dot2)
	n := r.name(x.Column)
	n.Qualifier = t.Value
	n.Raw = r.src[t.Offset:x.Column.End()]
	n.Offset = t.Offset
	return n
}

func referenceHeight(x *ast.ColumnRef) int {
	if x.Table.Present() {
		return 2
	}
	return 1
}
