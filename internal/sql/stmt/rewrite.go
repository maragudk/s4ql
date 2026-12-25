package stmt

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"maragu.dev/s4ql/internal/sql/ast"
	"maragu.dev/s4ql/internal/sql/parser"
	"maragu.dev/s4ql/internal/sql/token"
)

// The refusal of a body beside another table names a rewrite as one statement only for the few forms that
// [rewriter.rewriteBodies] lists, for each of which the rewrite gives the rows of the refused statement for every
// content of the tables. It holds the whole text of that statement, so that nothing is left to read into it.
// Every other form gets [separately], which holds for any statement.
const (
	beside     = "CTE or subquery in FROM beside another table; "
	separately = "no rewrite as one statement is known to give these rows; in one transaction, run its SELECT and a SELECT for each other table as statements of their own, and do the joins and the rest of this statement, such as WHERE, GROUP BY, ORDER BY, and LIMIT, on their rows in the application; the rows of a table after JOIN or LEFT JOIN whose ON is k = v, or k = v and further conditions joined to it by AND, with a column k of that table and a value v of an earlier one, can be read with k IN (?, ?) for those values"
)

// bodyInJoin gives the name of the refusal of a body beside another table in the FROM of core, whose scope is
// that of the recognizer.
func (r *recognizer) bodyInJoin(core *ast.SimpleSelect) string {
	return bodyAdvice(r.src, r.tree, r.tokens, core, r.scope, false)
}

// PlantBodyAdvice is a planted bug: it gives err, the error of [Check] for the text src, with the advice of a
// [rewriter.rewriteBodies] that also takes a body that computes a value of its list, if err refuses a body
// beside another table. After a LEFT JOIN, its rewrite computes the value for a row without a match too, where
// the body gives NULL.
func PlantBodyAdvice(src string, err error) error {
	refused, ok := err.(*NotSupportedError)
	if !ok || refused.What != beside+separately {
		return err
	}
	tree, _, perr := parser.ParseAt(src, 0, len(src))
	if perr != nil || tree == nil {
		return err
	}
	c, ok := tree.Cmd.(*ast.SelectCmd)
	if !ok {
		return err
	}
	core, ok := c.Select.First.(*ast.SimpleSelect)
	if !ok {
		return err
	}
	what := bodyAdvice(src, tree, parser.Tokens(src, tree), core, (*scope)(nil).inner(c.Select), true)
	return &NotSupportedError{What: what, Offset: refused.Offset}
}

// bodyAdvice gives the name of the refusal of a body beside another table in the FROM of core, whose scope is s,
// in the statement of tree, which has the tokens and stands in src. computed is the planted bug of
// [PlantBodyAdvice].
func bodyAdvice(src string, tree *ast.Statement, tokens []ast.Token, core *ast.SimpleSelect, s *scope, computed bool) string {
	c, ok := tree.Cmd.(*ast.SelectCmd)
	if !ok || c.Select.First != ast.SelectCore(core) {
		// A body with a join of its own, which could name what is around it only by the text of both.
		return beside + separately
	}
	w := &rewriter{src: src, sel: c.Select, core: core, scope: s, computed: computed}
	for _, t := range tokens {
		if t.Kind == token.Variable {
			w.parameters = append(w.parameters, t.Offset)
		}
	}
	sql, arguments, ok := w.rewriteBodies()
	if !ok {
		return beside + separately
	}
	names := variables(tokens)
	if misnumbered(names) {
		// Its arguments are in another order than the names say, and the pass has not read those after the body.
		return beside + separately
	}
	digits := len(names) > 0 && !slices.ContainsFunc(names, func(name string) bool { return !isNumber(name[1:]) })
	if digits && sameParameters(names, arguments) != "" {
		// SQLite numbers $1 by its place in the text, and ?1 by its number.
		sql = asNumbers(sql)
	}
	// What else is not supported in the statement is not supported in the rewrite either.
	if s, err := Check(sql); err != nil || s == nil {
		return beside + separately
	}
	what := beside + "write this statement, which gives the same rows, with each column named as its table spells it"
	inOrder := len(arguments) == len(w.parameters)
	for i, n := range arguments {
		inOrder = inOrder && n == i+1
	}
	switch {
	case len(names) > 0 && names[0] != "?":
		// A name has its number from its first place in the text.
		if !digits {
			what += sameParameters(names, arguments)
		}
	case !inOrder:
		what += ", with the arguments in the order " + strings.Trim(strings.ReplaceAll(fmt.Sprint(arguments), " ", ", "), "[]")
	}
	what += "; each JOIN needs a primary key or an index of its table that begins with a column that its ON compares by =, outside OR, with a value or a column of an earlier table"
	if w.core.Limit != nil {
		what += "; LIMIT needs the primary key of each table in ORDER BY"
	}
	return what + ":\n" + sql + "\n"
}

// misnumbered reports whether the parameters of the texts names, in the order of the text, are of several kinds,
// or one is a name of digits that is not its number.
func misnumbered(names []string) bool {
	numbers := map[string]int{}
	for _, name := range names {
		if parameterKind(name) != parameterKind(names[0]) {
			return true
		}
		if _, ok := numbers[name]; !ok {
			numbers[name] = len(numbers) + 1
		}
		if digits := name[1:]; name[0] != '?' && isNumber(digits) && digits != fmt.Sprint(numbers[name]) {
			return true
		}
	}
	return false
}

// asNumbers gives the text sql with ?1 in place of $1, and so on.
func asNumbers(sql string) string {
	var b strings.Builder
	for _, t := range token.Tokens(sql) {
		text := sql[t.Offset : t.Offset+t.Len]
		if t.Kind == token.Variable {
			text = "?" + text[1:]
		}
		b.WriteString(text)
	}
	return b.String()
}

// sameParameters says how to pass the arguments of a statement to its rewrite, which has the parameters of
// the texts names, in the order of the text of the statement, in the given order: "" where each has the number
// that it has in the statement, as one of a number always has.
func sameParameters(names []string, order []int) string {
	if names[0][0] == '?' {
		return ""
	}
	var before, after []string
	add := func(to []string, name string) []string {
		if slices.Contains(to, name) {
			return to
		}
		return append(to, name)
	}
	for _, name := range names {
		before = add(before, name)
	}
	for _, n := range order {
		after = add(after, names[n-1])
	}
	if slices.Equal(before, after) {
		return ""
	}
	return ", with the arguments by name, or by position in the order " + strings.Join(after, ", ")
}

// rewriter of a statement with bodies beside other tables.
type rewriter struct {
	src   string
	sel   *ast.Select
	core  *ast.SimpleSelect
	scope *scope
	// parameters holds the offsets of those of the statement.
	parameters []int
	items      []joinedItem
	edits      []edit
	// computed is the planted bug of [PlantBodyAdvice].
	computed bool
}

// joinedItem is an item of the FROM of a select.
type joinedItem struct {
	// name by which columns name it, as the text writes it, and key that name as SQLite compares it.
	name, key string
	// body of the item, or nil for a table.
	body *plainBody
}

// lists reports whether the item is a body with a list of columns, so that the pass knows its columns.
func (i joinedItem) lists() bool { return i.body != nil && i.body.columns != nil }

// has reports whether the list of the body has the column of the key.
func (i joinedItem) has(key string) bool {
	return slices.ContainsFunc(i.body.columns, func(c bodyColumn) bool { return c.key == key })
}

// plainBody is a body that [rewriter.rewriteBodies] can write as its table: a list of columns of one table under their
// own names, or * alone, with or without a WHERE of [plainCondition].
type plainBody struct {
	table ast.Token
	// key of the name by which the columns of the body can name the table.
	key string
	// columns of the list, or nil for *.
	columns []bodyColumn
	where   ast.Expr
}

type bodyColumn struct {
	key  string
	expr ast.Expr
	// computed is that it is a value and no column of the table, which only the planted bug takes.
	computed bool
}

// piece of a text: that of the statement from one offset to another, or else text.
type piece struct {
	from, to int
	text     string
}

// edit writes the pieces in place of the text of the statement from one offset to another.
type edit struct {
	from, to int
	pieces   []piece
}

// rewriteBodies gives the text of the statement with the table of each body in the place of the body, and the
// number of the argument of the refused statement for each of its parameters. It gives false for any form that
// is not on this list:
//
//   - Each body is the select of a common table expression without a list of names, or a subquery in FROM with
//     an alias, and [rewriter.plainBody] takes it: columns of one table under their own names, or *, and
//     conditions on them that no row makes fail. Each row of such a body is a row of its table that passes
//     the conditions, as often as the table has it, with the same values under the same names.
//   - The joins are JOIN, INNER JOIN, CROSS JOIN, and LEFT JOIN, each with an ON of a [plainCondition] that
//     compares a column of its table by = with one of an earlier table or a constant, and that names no later
//     table. The conditions of a body after LEFT JOIN go into its ON: a row that fails them then matches
//     nothing, as a row that the body does not have. Those of any other body go into WHERE, since no join gives
//     a row of NULLs in place of one of its rows, and a row that the body does not have is in no row of the
//     join, or in none that WHERE keeps. No ON fails for any row.
//   - WHERE is a [plainCondition] too. Any other could compute a value of a row that no body has, and fail for
//     it, since nothing says whether a WHERE is tested before or after an ON.
//   - Each name around the bodies means the same column with the table in place, as [rewriter.owner] says. No
//     name alone is in ORDER BY beside a *, since it is the first column that the * shows under it, and a body
//     can show it under another name than its table. None stands in place of an alias where each body has a *
//     and the pass knows no column, and none in GROUP BY is an alias too.
//   - No other select is in the statement, and WITH holds only the bodies. No window function is in it: one in a
//     body sees the rows of the body, and not those of the join, and the engine refuses one around the bodies by
//     the keys of the tables, which the pass does not know.
//   - ORDER BY has columns, aliases, positions, and aggregates; DISTINCT is without ORDER BY and LIMIT, and
//     LIMIT without DISTINCT, GROUP BY, and aggregates, and with ORDER BY. No column is twice in ORDER BY or
//     GROUP BY, in whatever writing: two terms of GROUP BY are both columns, and at most one of ORDER BY is a
//     value that is computed. The others run or not by the schema of the tables, which the pass does not know.
func (w *rewriter) rewriteBodies() (string, []int, bool) {
	core := w.core
	if len(w.sel.Compounds) > 0 || core.Window != nil || w.windowed() || !w.readItems() || !w.withOnlyBodies() || !w.clausesFit() {
		return "", nil, false
	}
	for i, item := range core.From.Items {
		if body := w.items[i].body; body != nil {
			table := []piece{{text: body.table.Text}}
			if !item.Alias.Present() {
				table = append(table, piece{text: " " + w.word("as") + " " + w.items[i].name})
			}
			w.replace(item.Source.Bounds(), table...)
		}
	}
	if !w.names() || !w.termsDiffer() {
		return "", nil, false
	}
	for i, item := range core.From.Items {
		if i > 0 && !w.finds(i, item.Constraint.(*ast.JoinOn).X) {
			return "", nil, false
		}
	}
	w.moveConditions()
	sql, arguments := w.text(core.Bounds())
	return sql, arguments, true
}

// windowed reports whether the select list or ORDER BY around the bodies has a window function.
func (w *rewriter) windowed() bool {
	return slices.ContainsFunc(w.core.Columns, func(c *ast.ResultColumn) bool { return c.Expr != nil && windowIn(c.Expr) != nil }) ||
		w.core.OrderBy != nil && slices.ContainsFunc(w.core.OrderBy.Terms, func(t *ast.OrderingTerm) bool { return windowIn(t.X) != nil })
}

// readItems of FROM, and report whether each is a table or a body that [rewriter.plainBody] takes, with a name
// of its own, and each join one of the list of [rewriter.rewriteBodies].
func (w *rewriter) readItems() bool {
	for i, item := range w.core.From.Items {
		if item.Indexed != nil {
			return false
		}
		if _, on := item.Constraint.(*ast.JoinOn); on != (i > 0) || i > 0 && !innerOrLeft(item.Join) {
			return false
		}
		joined := joinedItem{}
		var name ast.Token
		switch source := item.Source.(type) {
		case *ast.TableSource:
			if source.Name.Schema.Present() {
				return false
			}
			name = source.Name.Name
			if c, outer := w.scope.find(source.Name); c != nil {
				if c.Columns != nil || c.Not.Present() || c.Materialized.Present() {
					return false
				}
				joined.body = w.plainBody(c.Select, outer)
				if joined.body == nil {
					return false
				}
			}
		case *ast.SubquerySource:
			joined.body = w.plainBody(source.Select, w.scope)
			if joined.body == nil || !item.Alias.Present() {
				return false
			}
		default:
			return false
		}
		if item.Alias.Present() {
			name = item.Alias
		}
		joined.name, joined.key = name.Text, nameKey(name)
		if slices.ContainsFunc(w.items, func(i joinedItem) bool { return i.key == joined.key }) {
			return false
		}
		w.items = append(w.items, joined)
	}
	return true
}

// innerOrLeft reports whether op is JOIN, INNER JOIN, CROSS JOIN, LEFT JOIN, or LEFT OUTER JOIN.
func innerOrLeft(op *ast.JoinOp) bool {
	if op.Comma.Present() {
		return false
	}
	switch len(op.Words) {
	case 0:
		return true
	case 1:
		return hasWord(op, "inner") || hasWord(op, "cross") || hasWord(op, "left")
	}
	return len(op.Words) == 2 && hasWord(op, "left") && hasWord(op, "outer")
}

// plainBody gives the body of the select sel in the scope s, or nil for one that is not on the list of
// [rewriter.rewriteBodies].
func (w *rewriter) plainBody(sel *ast.Select, s *scope) *plainBody {
	core, ok := sel.First.(*ast.SimpleSelect)
	if !ok || sel.With != nil || len(sel.Compounds) > 0 || core.Distinct.Present() || core.GroupBy != nil || core.Having != nil ||
		core.Window != nil || core.OrderBy != nil || core.Limit != nil || core.From == nil || len(core.From.Items) != 1 {
		return nil
	}
	item := core.From.Items[0]
	source, ok := item.Source.(*ast.TableSource)
	if !ok || item.Indexed != nil || item.Constraint != nil || source.Name.Schema.Present() {
		return nil
	}
	// The name must be that of the table in the place of the body too.
	if c, _ := s.find(source.Name); c != nil {
		return nil
	}
	if c, _ := w.scope.find(source.Name); c != nil {
		return nil
	}
	body := &plainBody{table: source.Name.Name, key: nameKey(source.Name.Name)}
	if item.Alias.Present() {
		body.key = nameKey(item.Alias)
	}
	if !core.Columns[0].Star.Present() {
		for _, c := range core.Columns {
			column := bodyColumn{expr: c.Expr}
			ref, ok := c.Expr.(*ast.ColumnRef)
			switch {
			case ok && body.owns(ref) && !c.Alias.Present() && !renamed(nameKey(ref.Column)):
				column.key = nameKey(ref.Column)
			case w.computed && c.Alias.Present() && !ok && windowIn(c.Expr) == nil && body.ownsAll(c.Expr):
				column.key, column.computed = nameKey(c.Alias), true
			default:
				return nil
			}
			if slices.ContainsFunc(body.columns, func(c bodyColumn) bool { return c.key == column.key }) {
				return nil
			}
			body.columns = append(body.columns, column)
		}
	} else if star := core.Columns[0].Table; len(core.Columns) > 1 || star.Present() && nameKey(star) != body.key {
		return nil
	}
	if core.Where != nil {
		body.where = core.Where.X
		if !plainCondition(body.where, body.owns) {
			return nil
		}
	}
	return body
}

// renamed reports whether a body can have a column of the key where its table has another: SQLite names a
// column true or false of a body by its place there, as in column2, or in column2:1 where the body has that
// name already.
func renamed(key string) bool {
	number, ok := strings.CutPrefix(key, "column")
	return key == "true" || key == "false" || ok && number != "" && number[0] >= '0' && number[0] <= '9'
}

// owns reports whether ref is a column of the table of the body.
func (b *plainBody) owns(ref *ast.ColumnRef) bool {
	return !ref.Schema.Present() && !isTrueOrFalse(ref) && (!ref.Table.Present() || nameKey(ref.Table) == b.key)
}

// ownsAll reports whether e names only columns of the table of the body.
func (b *plainBody) ownsAll(e ast.Expr) bool {
	return !slices.ContainsFunc(columnRefs(e), func(ref *ast.ColumnRef) bool { return !b.owns(ref) })
}

// plainCondition reports whether e is a condition that gives the same for a row wherever it stands, and never
// an error: comparisons of a column with a column, a literal, or a parameter, tests of a column for NULL, and a
// column in a list of literals and parameters, joined by AND and OR. column reports whether it takes a column.
func plainCondition(e ast.Expr, column func(ref *ast.ColumnRef) bool) bool {
	is := func(e ast.Expr) bool {
		ref, ok := e.(*ast.ColumnRef)
		return ok && column(ref)
	}
	switch e := e.(type) {
	case *ast.Paren:
		return plainCondition(e.X, column)
	case *ast.Binary:
		switch e.Op.Kind {
		case token.And, token.Or:
			return plainCondition(e.X, column) && plainCondition(e.Y, column)
		case token.EQ, token.NE, token.LT, token.LE, token.GT, token.GE:
			return is(e.X) && (is(e.Y) || isLiteral(e.Y)) || isLiteral(e.X) && is(e.Y)
		}
	case *ast.Is:
		return is(e.X) && isNull(e.Y) && !e.Distinct.Present()
	case *ast.InList:
		return is(e.X) && !slices.ContainsFunc(e.List, func(e ast.Expr) bool { return !isLiteral(e) })
	}
	return false
}

// withOnlyBodies reports whether each common table expression of WITH is a body of an item of FROM. They are
// left out of the rewrite.
func (w *rewriter) withOnlyBodies() bool {
	if w.sel.With == nil {
		return true
	}
	if w.sel.With.Recursive.Present() {
		return false
	}
	for i, c := range w.sel.With.CTEs {
		read := slices.ContainsFunc(w.core.From.Items, func(item *ast.FromItem) bool {
			source, ok := item.Source.(*ast.TableSource)
			return ok && nameKey(source.Name.Name) == nameKey(c.Name)
		})
		if !read || slices.ContainsFunc(w.sel.With.CTEs[:i], func(before *ast.CTE) bool { return nameKey(before.Name) == nameKey(c.Name) }) {
			return false
		}
	}
	return true
}

// clausesFit reports whether the clauses around the bodies are those of the list of [rewriter.rewriteBodies].
func (w *rewriter) clausesFit() bool {
	core := w.core
	if core.Where != nil && !plainCondition(core.Where.X, func(*ast.ColumnRef) bool { return true }) {
		return false
	}
	totals := core.GroupBy != nil || core.Having != nil || aggregatesIn(core)
	distinct := core.Distinct.Kind == token.Distinct
	if distinct && (core.OrderBy != nil || core.Limit != nil || totals) || core.Limit != nil && (core.OrderBy == nil || totals) {
		return false
	}
	if core.OrderBy != nil {
		for _, t := range core.OrderBy.Terms {
			switch e := t.X.(type) {
			case *ast.ColumnRef, *ast.Literal:
			case *ast.FuncCall:
				if core.GroupBy == nil || !aggregateResult(e) {
					return false
				}
			default:
				return false
			}
		}
	}
	return true
}

// owner of the column ref around the bodies: the index of the item of FROM that has it, and whether the rewrite
// must write the name of that item before it; or false where the pass cannot tell that the rewrite has the
// same column for the name, or that the statement has one at all.
//
// A name with a table is a column of that table. One without is, in SQLite, that of the only table that has the
// column, and the table of a body can have columns that the body does not show, or lack one that its list
// names. So the rewrite writes the name of the item before it: the only list that has it, if every item has a
// list, or, if no list has it, the only item without one. Where a list has the name and an item has no list, the
// name can be that of a column of both, which SQLite refuses.
func (w *rewriter) owner(ref *ast.ColumnRef) (int, bool, bool) {
	key := nameKey(ref.Column)
	if ref.Schema.Present() || isTrueOrFalse(ref) || renamed(key) {
		return 0, false, false
	}
	if ref.Table.Present() {
		i := slices.IndexFunc(w.items, func(i joinedItem) bool { return i.key == nameKey(ref.Table) })
		return i, false, i >= 0 && (!w.items[i].lists() || w.items[i].has(key))
	}
	var having, lists, others []int
	for i, item := range w.items {
		switch {
		case !item.lists():
			others = append(others, i)
		case item.has(key):
			having = append(having, i)
			fallthrough
		default:
			lists = append(lists, i)
		}
	}
	switch {
	case len(having) == 1 && len(others) == 0:
		return having[0], true, true
	case len(having) == 0 && len(others) == 1 && len(lists) > 0 && aliasIn(w.core, ref) == nil:
		return others[0], true, true
	}
	return 0, false, false
}

// names of the columns around the bodies: write that of the item before each that needs it, and the columns of
// each list in place of a *, and report whether each has an owner. An alias alone in ORDER BY is the result
// column, before any column of a table.
func (w *rewriter) names() bool {
	aliases := map[*ast.ColumnRef]bool{}
	if w.core.OrderBy != nil {
		for _, t := range w.core.OrderBy.Terms {
			if ref, ok := t.X.(*ast.ColumnRef); ok && aliasIn(w.core, ref) != nil {
				aliases[ref] = true
			}
		}
	}
	fits, listed := true, slices.ContainsFunc(w.items, joinedItem.lists)
	stars := slices.ContainsFunc(w.core.Columns, func(c *ast.ResultColumn) bool { return c.Star.Present() })
	see := func(n ast.Node, column *ast.ResultColumn) {
		ast.Walk(n, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.Select, *ast.InTable:
				fits = false
			case *ast.ColumnRef:
				if aliases[n] {
					return false
				}
				if !listed {
					// Without a list, each item has the columns that it had, but for the names that SQLite changes.
					fits = fits && !renamed(nameKey(n.Column)) && (n.Table.Present() || aliasIn(w.core, n) == nil)
					return false
				}
				i, qualify, ok := w.owner(n)
				if !ok {
					fits = false
					return false
				}
				if of := w.items[i]; of.lists() {
					j := slices.IndexFunc(of.body.columns, func(c bodyColumn) bool { return c.key == nameKey(n.Column) })
					if c := of.body.columns[j]; c.computed {
						value := of.qualified(c.expr)
						if column != nil && column.Expr == n && !column.Alias.Present() {
							value = append(value, piece{text: " as " + n.Column.Text})
						}
						w.replace(n.Bounds(), value...)
						return false
					}
				}
				if qualify {
					// The name of a column that is an expression is its text.
					fits = fits && (column == nil || column.Expr == n || column.Alias.Present())
					w.replace(ast.Span{Start: n.Column.Offset, End: n.Column.Offset}, piece{text: w.items[i].name + "."})
				}
			}
			return fits
		})
	}
	for _, c := range w.core.Columns {
		if c.Star.Present() {
			fits = fits && w.star(c)
			continue
		}
		see(c.Expr, c)
	}
	for _, item := range w.core.From.Items {
		if on, ok := item.Constraint.(*ast.JoinOn); ok {
			see(on.X, nil)
		}
	}
	if w.core.Where != nil {
		see(w.core.Where.X, nil)
	}
	if w.core.GroupBy != nil {
		// Whether such a name is the column or the alias decides what stands outside the group.
		fits = fits && !slices.ContainsFunc(w.core.GroupBy.Exprs, func(e ast.Expr) bool { return aliasIn(w.core, e) != nil })
		see(w.core.GroupBy, nil)
	}
	if w.core.Having != nil {
		see(w.core.Having.X, nil)
	}
	if w.core.OrderBy != nil {
		for _, t := range w.core.OrderBy.Terms {
			ref, ok := t.X.(*ast.ColumnRef)
			fits = fits && (!ok || !stars || ref.Table.Present())
		}
		see(w.core.OrderBy, nil)
	}
	if w.core.Limit != nil {
		see(w.core.Limit, nil)
	}
	return fits
}

// termsDiffer reports whether no term of GROUP BY, and none of ORDER BY, is another one again, in whatever
// writing, as far as the pass can tell: SQLite takes such a term, and s4ql refuses it once it knows the tables.
func (w *rewriter) termsDiffer() bool {
	differ := func(terms []ast.Expr, ordered bool) bool {
		if len(terms) < 2 {
			return true
		}
		seen, computed := map[string]bool{}, false
		for _, e := range terms {
			if l, ok := e.(*ast.Literal); ok {
				// A position.
				n, err := strconv.Atoi(l.Value.Text)
				if err != nil || n < 1 || n > len(w.core.Columns) || slices.ContainsFunc(w.core.Columns[:n], func(c *ast.ResultColumn) bool { return c.Star.Present() }) {
					return false
				}
				e = w.core.Columns[n-1].Expr
			} else if c := aliasIn(w.core, e); ordered && c != nil {
				e = c.Expr
			}
			ref, ok := e.(*ast.ColumnRef)
			if !ok {
				// Two values can be the same one in other words.
				if !ordered || computed {
					return false
				}
				computed = true
				continue
			}
			i, _, ok := w.owner(ref)
			key := fmt.Sprint(i, " ", nameKey(ref.Column))
			if !ok || seen[key] {
				return false
			}
			seen[key] = true
		}
		return true
	}
	var groups, order []ast.Expr
	if w.core.GroupBy != nil {
		groups = w.core.GroupBy.Exprs
	}
	if w.core.OrderBy != nil {
		for _, t := range w.core.OrderBy.Terms {
			order = append(order, t.X)
		}
	}
	return differ(groups, false) && differ(order, true)
}

// star writes the columns of each list that the result column c shows, which is a * or a table.*. It reports
// whether c names items of FROM.
func (w *rewriter) star(c *ast.ResultColumn) bool {
	shown := w.items
	if c.Table.Present() {
		i := slices.IndexFunc(w.items, func(i joinedItem) bool { return i.key == nameKey(c.Table) })
		if i < 0 {
			return false
		}
		shown = w.items[i : i+1]
	}
	if !slices.ContainsFunc(shown, joinedItem.lists) {
		return true
	}
	var columns []piece
	next := func(pieces ...piece) {
		if columns != nil {
			columns = append(columns, piece{text: ", "})
		}
		columns = append(columns, pieces...)
	}
	for _, item := range shown {
		if !item.lists() {
			next(piece{text: item.name + ".*"})
			continue
		}
		for _, c := range item.body.columns {
			value := item.qualified(c.expr)
			if c.computed {
				value = append(value, piece{text: ` as "` + strings.ReplaceAll(c.key, `"`, `""`) + `"`})
			}
			next(value...)
		}
	}
	w.replace(c.Bounds(), columns...)
	return true
}

// qualified gives the text of e, which stands in the body of the item, with the name of the item before each
// column.
func (i joinedItem) qualified(e ast.Expr) []piece {
	var pieces []piece
	at := e.Bounds().Start
	for _, ref := range columnRefs(e) {
		pieces = append(pieces, piece{from: at, to: ref.Bounds().Start}, piece{text: i.name + "."})
		at = ref.Column.Offset
	}
	return append(pieces, piece{from: at, to: e.Bounds().End})
}

// columnRefs of e, in the order of the text.
func columnRefs(e ast.Node) []*ast.ColumnRef {
	var refs []*ast.ColumnRef
	ast.Walk(e, func(n ast.Node) bool {
		if ref, ok := n.(*ast.ColumnRef); ok {
			refs = append(refs, ref)
		}
		return true
	})
	return refs
}

// finds reports whether the condition on of the i-th item is a [plainCondition] on it and earlier items, and
// compares a column of the item by = with one of an earlier item or with a constant, so that a key or an index
// of its table can find its rows.
func (w *rewriter) finds(i int, on ast.Expr) bool {
	earlier := func(ref *ast.ColumnRef) bool {
		of, _, ok := w.owner(ref)
		return ok && of <= i
	}
	if !plainCondition(on, earlier) {
		return false
	}
	var equal func(e ast.Expr) bool
	equal = func(e ast.Expr) bool {
		x, ok := withoutParentheses(e).(*ast.Binary)
		if !ok {
			return false
		}
		if x.Op.Kind == token.And {
			return equal(x.X) || equal(x.Y)
		}
		by := func(x, y ast.Expr) bool {
			ref, ok := x.(*ast.ColumnRef)
			if !ok {
				return false
			}
			if of, _, _ := w.owner(ref); of != i {
				return false
			}
			other, ok := y.(*ast.ColumnRef)
			if !ok {
				return isLiteral(y)
			}
			of, _, _ := w.owner(other)
			return of < i
		}
		return x.Op.Kind == token.EQ && (by(x.X, x.Y) || by(x.Y, x.X))
	}
	return equal(on)
}

// moveConditions of each body: behind the ON of one after LEFT JOIN, and before the WHERE for any other.
func (w *rewriter) moveConditions() {
	and := piece{text: " " + w.word("and") + " "}
	var where []piece
	for i, item := range w.core.From.Items {
		body := w.items[i].body
		if body == nil || body.where == nil {
			continue
		}
		condition := w.items[i].qualified(body.where)
		if isOr(body.where) {
			condition = append(append([]piece{{text: "("}}, condition...), piece{text: ")"})
		}
		if hasWord(item.Join, "left") {
			on := w.within(item.Constraint.(*ast.JoinOn).X)
			w.replace(ast.Span{Start: on.End, End: on.End}, append([]piece{and}, condition...)...)
			continue
		}
		if where != nil {
			where = append(where, and)
		}
		where = append(where, condition...)
	}
	switch {
	case where == nil:
	case w.core.Where != nil:
		around := w.within(w.core.Where.X)
		w.before(around.Start, append(where, and)...)
	default:
		end := w.core.From.Bounds().End
		w.replace(ast.Span{Start: end, End: end}, append([]piece{{text: " " + w.word("where") + " "}}, where...)...)
	}
}

func isOr(e ast.Expr) bool {
	x, ok := e.(*ast.Binary)
	return ok && x.Op.Kind == token.Or
}

// within writes parentheses around e if it is an OR, and gives its span.
func (w *rewriter) within(e ast.Expr) ast.Span {
	at := e.Bounds()
	if isOr(e) {
		w.before(at.Start, piece{text: "("})
		w.replace(ast.Span{Start: at.End, End: at.End}, piece{text: ")"})
	}
	return at
}

// before writes the pieces at the offset, before every other edit there, such as the name of a table that the
// first column gets.
func (w *rewriter) before(offset int, pieces ...piece) {
	w.edits = append([]edit{{from: offset, to: offset, pieces: pieces}}, w.edits...)
}

// word is the keyword in the case of the SELECT of the statement.
func (w *rewriter) word(keyword string) string {
	if w.core.Select.Text == strings.ToUpper(w.core.Select.Text) {
		return strings.ToUpper(keyword)
	}
	return keyword
}

func (w *rewriter) replace(at ast.Span, pieces ...piece) {
	w.edits = append(w.edits, edit{from: at.Start, to: at.End, pieces: pieces})
}

// text of the statement in the span with the edits, and the numbers of the parameters in it, in its order.
func (w *rewriter) text(span ast.Span) (string, []int) {
	slices.SortStableFunc(w.edits, func(a, b edit) int { return a.from - b.from })
	var b strings.Builder
	var arguments []int
	write := func(p piece) {
		text := p.text
		if p.text == "" {
			text = w.src[p.from:p.to]
			i, _ := slices.BinarySearch(w.parameters, p.from)
			for ; i < len(w.parameters) && w.parameters[i] < p.to; i++ {
				arguments = append(arguments, i+1)
			}
		}
		if text == "" {
			return
		}
		if before := b.String(); before != "" && inWord(before[len(before)-1]) && inWord(text[0]) {
			b.WriteByte(' ')
		}
		b.WriteString(text)
	}
	at := span.Start
	for _, e := range w.edits {
		write(piece{from: at, to: e.from})
		for _, p := range e.pieces {
			write(p)
		}
		at = e.to
	}
	write(piece{from: at, to: span.End})
	return b.String(), arguments
}

// inWord reports whether c can be a part of a token that the character beside it belongs to: of a name, a
// number, a parameter, or a text or a name in quotes.
func inWord(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80 || strings.IndexByte("_$?'\"`[]", c) >= 0
}
