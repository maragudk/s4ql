package stmt

import (
	"fmt"
	"slices"

	"maragu.dev/s4ql/internal/sql/ast"
)

// maxJoinTables is how many tables a select can join. The engine runs each join after the first as it runs
// the second, so the generated checks draw mostly three and four tables, and up to this many now and then.
const maxJoinTables = 8

// Join reads Table once for each row of the tables before it. On holds
// the conditions in text order, with parameters numbered before WHERE.
// Left is set for LEFT JOIN and LEFT OUTER JOIN, which keep a row of the
// tables before it that no row of Table matches, with NULL for each column of Table.
type Join struct {
	Left         bool
	Table, Alias Name
	On           []Condition
}

// On gives the conditions of every ON of the select, in the order of the text.
func (s *Select) On() []Condition {
	var on []Condition
	for _, j := range s.Joins {
		on = append(on, j.On...)
	}
	return on
}

func (r *recognizer) fromTable(item *ast.FromItem) (Name, Name) {
	r.accept(item)
	source, ok := item.Source.(*ast.TableSource)
	if !ok {
		if nested, ok := item.Source.(*ast.NestedFrom); ok && r.isNext(nested.LParen) {
			r.rejectNested(item, nested)
		}
		r.unexpected()
	}
	r.accept(source)
	table := r.tableName(source.Name)
	var alias Name
	if item.Alias.Present() && !r.inner.Present() {
		if item.As.Present() {
			r.take(item.As)
		}
		alias = r.name(item.Alias)
	}
	return table, alias
}

// joins of the items after the first, and the height of each ON as SQLite counts it.
func (r *recognizer) joins(items []*ast.FromItem) ([]Join, []int) {
	var joins []Join
	var depths []int
	for i, item := range items[1:] {
		j, depth := r.join(item, i+2)
		joins, depths = append(joins, j), append(depths, depth)
	}
	return joins, depths
}

// join of the item, which is the table of the number n in FROM.
func (r *recognizer) join(item *ast.FromItem, n int) (Join, int) {
	op := item.Join
	if r.at() != op.Bounds().Start {
		r.unexpected()
	}
	if r.inner.Present() {
		r.rejectInner()
	}
	if op.Comma.Present() {
		r.reject("comma join")
	}
	if n > maxJoinTables {
		r.reject(fmt.Sprintf("join of more than %v tables; join the first %[1]v, and read the others in a second SELECT by the keys that this one gives", maxJoinTables))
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
					r.reject("RIGHT join after another join; read its table in a SELECT of its own, and the others in a second SELECT by the keys that this one gives")
				}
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
	j.Table, j.Alias = r.fromTable(item)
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
	return j, depth
}

func hasWord(op *ast.JoinOp, text string) bool {
	return op != nil && slices.ContainsFunc(op.Words, func(w ast.Token) bool { return asciiLower(w.Text) == text })
}

// rejectInner refuses a join in a subquery. No subquery names a column of the statement around it, so it
// gives the same alone.
func (r *recognizer) rejectInner() {
	what := "join in a subquery"
	switch r.tree.Cmd.(type) {
	case *ast.Update:
		what = "join in UPDATE"
	case *ast.Delete:
		what = "join in DELETE"
	}
	r.reject(what + "; run the subquery first as a SELECT of its own, and write a parameter for its value, or ? = 1 for EXISTS")
}

// rejectNested refuses the tables in parentheses of the item. A LEFT JOIN of several of them gives a row
// of NULLs for all of them together, which no order of joins without parentheses gives.
func (r *recognizer) rejectNested(item *ast.FromItem, nested *ast.NestedFrom) {
	if r.inner.Present() {
		r.rejectInner()
	}
	for len(nested.Items) == 1 {
		within, ok := nested.Items[0].Source.(*ast.NestedFrom)
		if !ok {
			break
		}
		nested = within
	}
	if hasWord(item.Join, "left") && len(nested.Items) > 1 {
		r.reject("LEFT JOIN of a join in parentheses; read the tables in parentheses in a second SELECT by the keys that this one gives")
	}
	r.reject("join in parentheses; write the tables one after another without them, and the ON that follows them after their first table")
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
