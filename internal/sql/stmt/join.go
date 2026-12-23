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

// fromTable gives the table and the alias of the item of from.
func (r *recognizer) fromTable(from *ast.From, item *ast.FromItem) (Name, Name) {
	r.accept(item)
	source, ok := item.Source.(*ast.TableSource)
	if !ok {
		if nested, ok := item.Source.(*ast.NestedFrom); ok && r.isNext(nested.LParen) {
			r.rejectNested(from)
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

// joins of from after its first table, and the height of each ON as SQLite counts it.
func (r *recognizer) joins(from *ast.From) ([]Join, []int) {
	var joins []Join
	var depths []int
	for i, item := range from.Items[1:] {
		j, depth := r.join(from, item, i+2)
		joins, depths = append(joins, j), append(depths, depth)
	}
	return joins, depths
}

// join of the item of from, which is the table of the number n in it.
func (r *recognizer) join(from *ast.From, item *ast.FromItem, n int) (Join, int) {
	op := item.Join
	if r.at() != op.Bounds().Start {
		r.unexpected()
	}
	if op.Comma.Present() {
		r.reject("comma join")
	}
	// SQLite takes 64 tables. A join of that many is more likely a mistake than a question.
	const most = 8
	if n > most {
		r.reject(fmt.Sprintf("join of more than %v tables; join the first %[1]v, and read the others in a second SELECT by the keys that this one gives", most))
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
	j.Table, j.Alias = r.fromTable(from, item)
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

// rejectJoinIn refuses the subquery core if it reads more than one table. One that names no table of the
// statement around it gives the same alone. A column of that statement without its table is not told apart
// here, since the tables are not known: the subquery alone then fails for that name.
func (r *recognizer) rejectJoinIn(core *ast.SimpleSelect) {
	if core.From == nil {
		return
	}
	first := core.From.Items[0]
	nested, _ := first.Source.(*ast.NestedFrom)
	var at int
	switch {
	case len(core.From.Items) > 1:
		at = core.From.Items[1].Join.Bounds().Start
	case len(unwrap(nested)) > 1:
		at = nested.LParen.Offset
	default:
		return
	}
	var own []string
	ast.Walk(core, func(n ast.Node) bool {
		item, ok := n.(*ast.FromItem)
		if !ok {
			return true
		}
		if source, ok := item.Source.(*ast.TableSource); item.Alias.Present() {
			own = append(own, asciiLower(dequote(item.Alias)))
		} else if ok {
			own = append(own, asciiLower(dequote(source.Name.Name)))
		}
		return true
	})
	outside := false
	ast.Walk(core, func(n ast.Node) bool {
		ref, ok := n.(*ast.ColumnRef)
		outside = outside || ok && ref.Table.Present() && !slices.Contains(own, asciiLower(dequote(ref.Table)))
		return !outside
	})
	what, advice := "join in a subquery", "; run the subquery first as a SELECT of its own, and write a parameter for its value, or ? = 1 for EXISTS"
	if outside {
		advice = " that names a table outside it; join the tables of the subquery in the outer SELECT, with GROUP BY for one row of each key"
	}
	write := ""
	switch r.tree.Cmd.(type) {
	case *ast.Update:
		write = "join in UPDATE"
	case *ast.Delete:
		write = "join in DELETE"
	}
	if write != "" {
		what = write
		if outside {
			advice = " by a subquery that names a table outside it; read the keys of the rows first by a SELECT that joins the tables, and write them as parameters"
		}
	}
	panic(stop{&NotSupportedError{What: what + advice, Offset: at}})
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

// rejectNested refuses the parentheses in from. A LEFT JOIN of several tables in parentheses gives a row of
// NULLs for all of them together, which the same joins without the parentheses do not give, unless all of them
// are left joins that no row of NULLs matches.
func (r *recognizer) rejectNested(from *ast.From) {
	left := false
	ast.Walk(from, func(n ast.Node) bool {
		if item, ok := n.(*ast.FromItem); ok && hasWord(item.Join, "left") {
			nested, _ := item.Source.(*ast.NestedFrom)
			left = left || len(unwrap(nested)) > 1
		}
		return !left
	})
	if left {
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
