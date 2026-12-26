package stmt

import (
	"fmt"
	"slices"
	"strings"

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
	alone := func(inner string) {
		if start != item.Source.Bounds().Start {
			return
		}
		if r.inBody {
			r.reject(inner + "write its values in the list" + forEachRow)
		}
		if r.inner.Present() {
			r.reject(inner + "give its value as an argument" + forEachRow)
		}
	}
	switch source := item.Source.(type) {
	case *ast.TableSource:
		c, _ := r.scope.find(source.Name)
		if c != nil {
			alone("CTE in a subquery; run the subquery in a statement of its own, with its CTE before it, and ")
			body = r.bodies[c]
		}
		r.accept(source)
		if c != nil && nameKey(source.Name.Name) != schemaTable {
			table = r.tableName(source.Name)
		} else {
			table = r.readName(source.Name)
		}
	case *ast.SubquerySource:
		alone("subquery in FROM of a subquery; run the outer subquery in a statement of its own, and ")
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
			r.schemaFunction(core.From, i)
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
		r.reject(fmt.Sprintf("join of more than %v tables; join the first %[1]v, and read the others in a second SELECT of the same transaction, by the keys that this one gives", most))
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
					r.reject("RIGHT join after another join; read its table in a SELECT of its own, and the others in a second SELECT of the same transaction, by the keys that this one gives")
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
		if left {
			// Another order of the tables would be another question.
			if r.readsBody(item) {
				r.reject("join without ON; where a CTE or a subquery in FROM on the right of a LEFT JOIN gives at most one row, such as an aggregate without GROUP BY, write ON 1 = 1")
			}
			r.reject("join without ON")
		}
		if items := core.From.Items; j.Body != nil || slices.ContainsFunc(items[:i], r.readsBody) {
			starred := ""
			if slices.ContainsFunc(items[:len(items)-1], r.readsBody) && slices.ContainsFunc(core.Columns, func(c *ast.ResultColumn) bool { return c.Star.Present() && !c.Table.Present() }) {
				starred = ", and write the columns in the order that they have now, each under its name, such as x.k AS k, in place of *"
			}
			r.reject("join without ON; where a CTE or a subquery in FROM gives at most one row, such as an aggregate without GROUP BY, write it last, with ON 1 = 1" + starred)
		}
		r.reject("join without ON")
	}
	return j, depth
}

// readsBody reports whether the item of a FROM is a common table expression or a subquery.
func (r *recognizer) readsBody(item *ast.FromItem) bool {
	switch source := item.Source.(type) {
	case *ast.SubquerySource:
		return true
	case *ast.TableSource:
		c, _ := r.scope.find(source.Name)
		return c != nil
	}
	return false
}

func hasWord(op *ast.JoinOp, text string) bool {
	return op != nil && slices.ContainsFunc(op.Words, func(w ast.Token) bool { return asciiLower(w.Text) == text })
}

// rejectJoinIn refuses the subquery core if it reads more than one table. One that names no table of the
// statement around it gives the same alone. A column of that statement without its table is not told apart
// here, since the tables are not known: the subquery alone then fails for that name. existsCondition is whether
// the subquery is that of EXISTS as a condition, in whose place IN can stand, which takes a join, but where the
// subquery has a function in its list, which can be an aggregate, whose row a 1 in its place loses, or groups or
// an OFFSET, which take the order and the columns that the subquery then does not have.
func (r *recognizer) rejectJoinIn(core *ast.SimpleSelect, existsCondition bool) {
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
	if r.inDefault {
		what = "join in DEFAULT"
	} else if existsCondition && core.GroupBy == nil && core.Having == nil && (core.Limit == nil || !core.Limit.Sep.Present()) &&
		!slices.ContainsFunc(core.Columns, func(c *ast.ResultColumn) bool { return calls(c.Expr) }) && namesOutside(core, nil) {
		what += by + " that names a table outside it; write 1 IN (SELECT 1 FROM ...) in place of EXISTS, and 1 NOT IN (SELECT 1 FROM ...) in place of NOT EXISTS, with the rest of the subquery, each alias of its list that is no column of its tables written out, each column with its table before it, and without any ORDER BY and LIMIT above zero"
	} else if namesOutside(core, nil) && r.inLeft {
		what = noneInLeftOn
	} else if namesOutside(core, nil) {
		what += by + " that names a table outside it; read the rows of the statement around it first, in the same transaction, without any LIMIT, DISTINCT, GROUP BY, or aggregate, run the subquery for each of them with the columns of the row as arguments, and decide and compute with its value in the application"
	} else {
		what += "; run the subquery first as a SELECT of its own in the same transaction, and write a parameter for the value of its only row, NULL without a row, or ? = 1 for EXISTS"
	}
	panic(stop{&NotSupportedError{What: what, Offset: at}})
}

// calls reports whether the expression has a call of a function, also in a subquery, since an aggregate there can
// be one of the select around it.
func calls(e ast.Expr) bool {
	found := false
	ast.Walk(e, func(n ast.Node) bool {
		_, call := n.(*ast.FuncCall)
		found = found || call
		return !found
	})
	return found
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

// rejectNested refuses the parentheses in the items of a FROM. A LEFT JOIN of several tables in parentheses
// gives a row of NULLs for all of them together, which the same joins without the parentheses do not give,
// unless all of them are left joins that no row of NULLs matches. A RIGHT or FULL JOIN in parentheses gives
// NULLs for the tables before it there alone, and without them for every table before it.
func (r *recognizer) rejectNested(items []*ast.FromItem) {
	several := func(item *ast.FromItem) bool {
		nested, _ := item.Source.(*ast.NestedFrom)
		return len(unwrap(nested)) > 1
	}
	// after is that an ON follows several tables in parentheses, and using that a USING does.
	var full, right, rightAfter, leftOf, after, using bool
	// A RIGHT JOIN within the parentheses of a LEFT JOIN waits until they are a SELECT of their own.
	var walk func(items []*ast.FromItem, within bool)
	walk = func(items []*ast.FromItem, within bool) {
		for i, item := range items {
			toLeft, toRight := hasWord(item.Join, "left"), hasWord(item.Join, "right")
			full = full || hasWord(item.Join, "full") || toLeft && toRight
			right = right || toRight && !within
			rightAfter = rightAfter || toRight && !within && (i > 1 || several(items[0]))
			leftOf = leftOf || toLeft && several(item)
			_, on := item.Constraint.(*ast.JoinOn)
			after = after || on && several(item)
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
		r.reject("RIGHT join after another join; read its table in a SELECT of its own, and the others in a second SELECT of the same transaction, by the keys that this one gives")
	case right:
		r.reject("RIGHT join; swap the tables and write LEFT JOIN")
	case leftOf:
		r.reject("LEFT JOIN of a join in parentheses; read the tables in parentheses in a second SELECT of the same transaction, by the keys that this one gives")
	}
	if using {
		// Without the parentheses, it would follow an ON.
		r.reject("USING clause")
	}
	const advice = "join in parentheses; write the tables one after another without them"
	if after {
		r.reject(advice + ", and the ON that follows them after their first table")
	}
	r.reject(advice)
}

func (r *recognizer) reference(x *ast.ColumnRef) Name {
	if !x.Table.Present() {
		return r.name(x.Column)
	}
	// No column of VALUES is one of a table, so SQLite gives `no such column` for it with its table too.
	if !r.qualified && !r.inValues || x.Schema.Present() {
		r.reject("column with the name of a table" + r.withoutTable(x))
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

// withoutTable says to write the column x, which is not supported with the name of its table, without it,
// where that is the same column: where the table is that of [recognizer.own].
func (r *recognizer) withoutTable(x *ast.ColumnRef) string {
	if r.own == "" || x.Schema.Present() || asciiLower(dequote(x.Table)) != r.own {
		return ""
	}
	switch text := asciiLower(x.Column.Text); {
	case strings.HasPrefix(text, "'"), slices.Contains([]string{"current_date", "current_time", "current_timestamp", "true", "false", "cast", "raise"}, text):
		// Alone and without double quotes, it is a value, or begins one.
		return "; write the name of the column alone, in double quotes"
	}
	return "; write the name of the column alone"
}

// tableOf gives the fold of the name by which columns name the only table of from, or "" for another FROM.
func tableOf(from *ast.From) string {
	if from == nil || len(from.Items) != 1 {
		return ""
	}
	source, ok := from.Items[0].Source.(*ast.TableSource)
	switch alias := from.Items[0].Alias; {
	case alias.Present():
		return asciiLower(dequote(alias))
	case !ok:
		return ""
	}
	return asciiLower(dequote(source.Name.Name))
}

func referenceHeight(x *ast.ColumnRef) int {
	if x.Table.Present() {
		return 2
	}
	return 1
}
