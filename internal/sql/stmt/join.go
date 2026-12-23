package stmt

import (
	"slices"

	"maragu.dev/s4ql/internal/sql/ast"
	"maragu.dev/s4ql/internal/sql/token"
)

// Join reads Table once for each row of the first table. On holds
// the conditions in text order, with parameters numbered before WHERE.
// Left is set for LEFT JOIN and LEFT OUTER JOIN, which keep a row of the
// first table that no row of Table matches, with NULL for each column of Table.
type Join struct {
	Left         bool
	Table, Alias Name
	On           []Condition
	// Stars holds the offset of the * of each star in the select list, in the order of the text. Only a
	// star of a join can give a column whose name is ambiguous, and SQLite places the error there.
	Stars []int
}

// fromTable reads the i-th of the items of the FROM of core: the name of a table, or of a common table
// expression with its body, or a subquery, which has a body and no name; and its alias.
func (r *recognizer) fromTable(core *ast.SimpleSelect, i int) (Name, Name, *Body) {
	items := core.From.Items
	item := items[i]
	r.accept(item)
	var table Name
	var body *Body
	alone := func(sel *ast.Select, inner string) {
		if r.at() != item.Source.Bounds().Start {
			return
		}
		if r.inner.Present() {
			r.reject(inner)
		}
		if len(items) > 1 {
			r.reject(bodyInJoin(sel, i > 0 && leftJoin(item.Join), core.GroupBy != nil || core.Distinct.Kind == token.Distinct || aggregatesIn(core)))
		}
	}
	switch source := item.Source.(type) {
	case *ast.TableSource:
		c, _ := r.scope.find(source.Name)
		if c != nil {
			alone(c.Select, "CTE in a subquery; run the subquery in a statement of its own, with its CTE before it, and give its value as an argument")
			body = r.bodies[c]
		}
		r.accept(source)
		table = r.tableName(source.Name)
	case *ast.SubquerySource:
		alone(source.Select, "subquery in FROM of a subquery; run the outer subquery in a statement of its own, and give its value as an argument")
		r.accept(source)
		r.take(source.LParen)
		body = &Body{}
		r.body(source.Select, source.RParen, "", body)
		r.take(source.RParen)
	default:
		r.unexpected()
	}
	var alias Name
	if item.Alias.Present() && !r.inner.Present() {
		if item.As.Present() {
			r.take(item.As)
		}
		alias = r.name(item.Alias)
	}
	return table, alias, body
}

// leftJoin reports whether op is LEFT JOIN, in any order of its words.
func leftJoin(op *ast.JoinOp) bool {
	return op != nil && slices.ContainsFunc(op.Words, func(w ast.Token) bool { return asciiLower(w.Text) == "left" })
}

func (r *recognizer) join(core *ast.SimpleSelect) (Join, int) {
	items := core.From.Items
	if len(items) == 1 {
		return Join{}, 0
	}
	item := items[1]
	op := item.Join
	if r.at() != op.Bounds().Start {
		r.unexpected()
	}
	if r.inner.Present() {
		switch r.tree.Cmd.(type) {
		case *ast.Update:
			r.reject("join in UPDATE")
		case *ast.Delete:
			r.reject("join in DELETE")
		}
		r.reject("join in a subquery")
	}
	if op.Comma.Present() {
		r.reject("comma join")
	}
	r.accept(op)
	// SQLite takes the words in any order, and LEFT with RIGHT as FULL.
	word := func(text string) bool {
		return slices.ContainsFunc(op.Words, func(w ast.Token) bool { return asciiLower(w.Text) == text })
	}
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
				r.reject("RIGHT join; swap the tables and write LEFT JOIN")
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
	j.Table, j.Alias, _ = r.fromTable(core, 1)
	switch c := item.Constraint.(type) {
	case *ast.JoinUsing:
		r.reject("USING clause")
	case *ast.JoinOn:
		r.accept(c)
		r.take(c.On)
		j.On, depth = r.conditions(c.X)
		r.checkWhereDepth(j.On, depth)
	default:
		r.reject("join without ON")
	}
	if len(items) > 2 {
		r.reject("join of more than two tables")
	}
	return j, depth
}

func (r *recognizer) reference(x *ast.ColumnRef) Name {
	if !x.Table.Present() {
		return r.name(x.Column)
	}
	if !r.qualified || r.inner.Present() || x.Schema.Present() {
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
