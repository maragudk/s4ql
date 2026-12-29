package stmttest

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"maragu.dev/s4ql/internal/sql/ast"
	"maragu.dev/s4ql/internal/sql/parser"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// The rule of s4ql for the order in which a sum, an avg, or a total adds the rows of a group, by the text and the types of its
// columns alone: one that can add a real needs an ORDER BY in the call that settles the order of its rows. Whether that
// ties is the question of a LIMIT, which the models of LIMIT answer: [AddingCall.Limit] writes it as one.

// AddingCall is a sum, an avg, or a total in a statement.
type AddingCall struct {
	Aggregate stmt.Aggregate
	// Offset of the call in the text.
	Offset int
	// Ordered is whether it has an ORDER BY.
	Ordered bool
	// Real is whether its argument can be a real, by the types of its columns and of the arguments of the statement.
	Real bool
	// Settled is whether its argument is one of the terms of the ORDER BY or the GROUP BY, or a column that a condition
	// pins, or has no column but such ones and those in a part of it that is such a term, none of them a real, so that rows that tie add the same. So is a call over one table
	// whose primary key is in the terms.
	Settled bool
	// Keyed is whether its argument has columns alone of tables whose primary keys are in the terms, so that rows that tie add the
	// same, also in a join.
	Keyed bool
	// Open is whether it can add a real over a whole table without a term, so that nothing settles the order of its rows.
	Open bool
	// Signed is whether its argument has a column of a term that can be a real, whose two zeros tie.
	Signed bool
	// Limit is a select of the argument over the same rows, under a LIMIT, with an ORDER BY of the columns that the ORDER BY of the
	// call and the GROUP BY have. s4ql refuses it for its order if that of the call can tie. Its parameters are numbered as those
	// of the statement.
	Limit string
	// Rows is Limit with every column of the rows in place of the argument, so that two rows that tie and add the same tie in it.
	Rows string
}

// callOrder draws the ORDER BY in the call of a sum, an avg, or a total of x, with a space before it, by the columns that the rows
// have beside x: key, which tells the rows apart, or "" where none does, and the others, one or more. One in seven leaves the order
// open, or has none.
func callOrder(pick func(...string) string, x, key string, others ...string) string {
	settled := settledOrder(pick, x, key, others...)
	return pick(settled, settled, settled, settled, settled, settled, pick("", " order by "+pick(others...)))
}

// settledOrder is [callOrder] with an order that nothing leaves open. A sum of integers in a profile whose statements a model judges
// has one, or none: where its order can tie, s4ql has it overflow where some order does, and the model where that of SQLite does.
func settledOrder(pick func(...string) string, x, key string, others ...string) string {
	other := pick(others...)
	settled := []string{" order by " + x, " order by " + x + " desc", " order by " + other + ", " + x, " order by " + other + " desc, " + x + " desc"}
	if key != "" {
		settled = append(settled, " order by "+key, " order by "+key+" desc", " order by "+other+", "+key, " order by "+other+" desc, "+key)
	}
	return pick(settled...)
}

// aggregateText of the aggregate call e as SQL writes it, with the ORDER BY in the call, and its operands as write gives them.
func aggregateText(e stmt.Expression, write func(stmt.Expression) string) string {
	if e.Aggregate == stmt.AggCountStar {
		return e.Aggregate.String()
	}
	text := write(e.Operands[0])
	for i, o := range e.CallOrder() {
		text += map[bool]string{true: " order by ", false: ", "}[i == 0] + write(o)
		if e.Descending[i] {
			text += " desc"
		}
	}
	return e.Aggregate.Call(text)
}

// Refusal of the call by s4ql, where nothing settles the order of its rows.
func (c AddingCall) Refusal() string {
	how := "without ORDER BY in the call"
	if c.Ordered {
		how = "under an ORDER BY in the call that can tie"
	}
	return fmt.Sprintf("s4ql: not supported: %v of a REAL %v (at offset %v)", c.Aggregate, how, c.Offset)
}

// openCall matches the message of an [AddingCall.Refusal].
var openCall = regexp.MustCompile(`^s4ql: not supported: (?:sum|avg|total) of a REAL (?:without ORDER BY in the call|under an ORDER BY in the call that can tie) \(at offset \d+\)$`)

// RefusesOrder reports whether message is one of an [AddingCall.Refusal].
func RefusesOrder(message string) bool {
	return openCall.MatchString(message)
}

// addingName finds a text that can have an [AddingCall].
var addingName = regexp.MustCompile(`(?i)\b(?:sum|avg|total)\b`)

// Adds reports whether the text src can have an [AddingCall].
func Adds(src string) bool {
	return addingName.MatchString(src)
}

// AddingCalls gives each sum, avg, and total of the statement s of the text src, with the arguments args.
func AddingCalls(src string, s stmt.Statement, args []any, columnsOf func(name string) (string, []TableColumn)) []AddingCall {
	if !addingName.MatchString(src) {
		return nil
	}
	a := &adding{columnsOf: columnsOf, args: args}
	var sel *stmt.Select
	var subqueries []stmt.Select
	var outer *addedFrom
	table := func(n stmt.Name) *addedFrom {
		return &addedFrom{items: []addedItem{a.table(n, "")}}
	}
	switch s := s.(type) {
	case *stmt.Select:
		sel = s
	case *stmt.Insert:
		sel = s.Select
	case *stmt.Update:
		subqueries, outer = s.Subqueries, table(s.Table)
	case *stmt.Delete:
		subqueries, outer = s.Subqueries, table(s.Table)
	}
	if sel != nil {
		a.read(sel, nil)
	}
	for i := range subqueries {
		a.read(&subqueries[i], outer)
	}
	e := editsOf(src)
	if e == nil {
		return nil
	}
	e.calls(func(n *ast.FuncCall, core *ast.SimpleSelect, with string) {
		i := slices.IndexFunc(a.calls, func(c addedCall) bool { return c.Offset == n.Bounds().Start })
		if i < 0 || core == nil || core.From == nil || len(n.Args) != 1 {
			return
		}
		from := core.From.Bounds()
		if core.Where != nil && !strings.EqualFold(e.text(core.Where.X.Bounds()), "true") {
			from.End = core.Where.Bounds().End
		}
		done := e.done
		e.done = slices.Clone(done)
		e.constant(core, a.calls[i].from)
		text, rows := with+"select "+e.text(n.Args[0].Bounds())+" "+e.text(from), with+"select * "+e.text(from)
		// A part that is a term is as good as a constant, of the class that the text takes there.
		constants := slices.Clone(e.done)
		for _, constant := range []string{"abs(0)", "abs(0) + 0", "lower('')"} {
			for _, part := range a.calls[i].parts {
				e.replace(ast.Span{Start: part.Start, End: part.End}, constant)
			}
			constantly := with + "select " + e.text(n.Args[0].Bounds()) + " " + e.text(from)
			e.done = slices.Clone(constants)
			if _, err := stmt.Check(constantly); err == nil && len(a.calls[i].parts) > 0 {
				text = constantly
				break
			}
		}
		e.done = done
		if by := a.calls[i].by; by != nil {
			text += " order by " + strings.Join(by, ", ")
			rows += " order by " + strings.Join(by, ", ")
		}
		a.calls[i].Limit, a.calls[i].Rows = text+" limit 1", rows+" limit 1"
	})
	calls := make([]AddingCall, 0, len(a.calls))
	for _, c := range a.calls {
		calls = append(calls, c.AddingCall)
	}
	return calls
}

// addedCall is an [AddingCall] with the columns that order its rows, as SQL writes them, and the FROM of its select.
type addedCall struct {
	AddingCall
	by   []string
	from *addedFrom
	// parts are the places in the text of the parts of the argument that are terms and no reals.
	parts []stmt.Span
}

// adding reads the selects of a statement for their [AddingCall]s.
type adding struct {
	columnsOf func(name string) (string, []TableColumn)
	args      []any
	calls     []addedCall
}

// addedColumn is a column of the rows of a table, a body, or a select, and whether it can be a real. class is that of its type, or
// "" for the column of an expression. key is whether it is of the primary key of a table.
type addedColumn struct {
	name  string
	real  bool
	class string
	key   bool
}

// addedItem is one of the items of a FROM, by the name that qualifies its columns.
type addedItem struct {
	name    string
	columns []addedColumn
}

// addedFrom is a FROM, in the select around it.
type addedFrom struct {
	items []addedItem
	outer *addedFrom
}

// find the column n, and a name of it that no other column has, which begins with [ownColumn] unless a select around f has it.
func (f *addedFrom) find(n stmt.Name) (key string, column addedColumn) {
	for depth := 0; f != nil; f, depth = f.outer, depth+1 {
		for i, item := range f.items {
			if n.Qualifier != "" && asciiFold(n.Qualifier) != item.name {
				continue
			}
			for j, c := range item.columns {
				if c.name == asciiFold(n.Value) {
					return fmt.Sprintf("%d.%d.%d", depth, i, j), c
				}
			}
		}
	}
	return "", addedColumn{}
}

// real reports whether the column with the name of [addedFrom.find] can be one.
func (f *addedFrom) real(key string) bool {
	var depth, i, j int
	if _, err := fmt.Sscanf(key, "%d.%d.%d", &depth, &i, &j); err != nil {
		return true
	}
	for range depth {
		f = f.outer
	}
	return f.items[i].columns[j].real
}

// ownColumn begins the names of the columns of a FROM itself in [addedFrom.find].
const ownColumn = "0."

// holdsOwn reports whether e has a column of f itself, and not of a select around it alone.
func (f *addedFrom) holdsOwn(e stmt.Expression) bool {
	found := false
	eachExpression(f.keyed(e), func(e stmt.Expression) {
		found = found || e.Kind == stmt.ExprColumn && strings.HasPrefix(e.Column.Value, ownColumn) || e.Kind == stmt.ExprExcluded
	})
	return found
}

// keyIn reports whether every column of the primary key of the item i, a table, is one of the names of [addedFrom.find].
func (f *addedFrom) keyIn(i int, names []string) bool {
	keyed := false
	for j, c := range f.items[i].columns {
		if !c.key {
			continue
		}
		if !slices.Contains(names, fmt.Sprintf("%v%d.%d", ownColumn, i, j)) {
			return false
		}
		keyed = true
	}
	return keyed
}

// keyedColumns gives the names of the columns of the tables whose primary keys are in names.
func (f *addedFrom) keyedColumns(names []string) []string {
	var keyed []string
	for i, item := range f.items {
		if !f.keyIn(i, names) {
			continue
		}
		for j := range item.columns {
			keyed = append(keyed, fmt.Sprintf("%v%d.%d", ownColumn, i, j))
		}
	}
	return keyed
}

// joinTable gives the table n with its columns.
func (a *adding) joinTable(n stmt.Name) JoinTable {
	_, columns := a.columnsOf(n.Value)
	return JoinTable{Columns: columns}
}

// table gives the item of the table n with the alias.
func (a *adding) table(n stmt.Name, alias string) addedItem {
	item := addedItem{name: asciiFold(cmp.Or(alias, n.Value))}
	_, columns := a.columnsOf(n.Value)
	for _, c := range columns {
		item.columns = append(item.columns, addedColumn{asciiFold(c.Name), ColumnClass(c.Type) == "real", ColumnClass(c.Type), c.PrimaryKey})
	}
	return item
}

// body gives the columns of the rows of b, whose first arm names them.
func (a *adding) body(b *stmt.Body, outer *addedFrom) []addedColumn {
	columns := a.read(b.Select, outer)
	for _, arm := range b.Arms {
		for i, c := range a.read(arm.Select, outer) {
			if i < len(columns) {
				columns[i].real = columns[i].real || c.real
			}
		}
	}
	for i, n := range b.Columns {
		if i < len(columns) {
			columns[i].name = asciiFold(n.Value)
		}
	}
	return columns
}

// read gives the columns of the rows of the select q, and keeps the calls in it and in what it reads.
func (a *adding) read(q *stmt.Select, outer *addedFrom) []addedColumn {
	from := &addedFrom{outer: outer}
	if q.HasTable() || q.Body != nil {
		for i, b := range q.Bodies() {
			table, alias := q.Table, q.Alias
			if i > 0 {
				table, alias = q.Joins[i-1].Table, q.Joins[i-1].Alias
			}
			if b == nil {
				from.items = append(from.items, a.table(table, alias.Value))
				continue
			}
			from.items = append(from.items, addedItem{name: asciiFold(cmp.Or(alias.Value, table.Value)), columns: a.body(b, outer)})
		}
	}
	results := make([][]addedColumn, len(q.Subqueries))
	for i := range q.Subqueries {
		results[i] = a.read(&q.Subqueries[i], from)
	}
	real := func(e stmt.Expression) bool { return a.real(e, from, results) }

	groups := make([]stmt.Expression, 0, len(q.GroupBy))
	for _, e := range q.GroupBy {
		if key, _ := from.find(e.Column); e.Kind != stmt.ExprColumn || key == "" {
			e = aliased(q, e)
		}
		groups = append(groups, e)
	}
	// pinned are the columns of which every row has the same value, that of a condition.
	var pinned []string
	for _, c := range conditionsOfInner(q) {
		if c.Operator != stmt.OpEqual || c.Column.Raw == "" || c.Value.Expression.Random() || c.Value.Subquery > 0 && outside(&q.Subqueries[c.Value.Subquery-1], a.joinTable) {
			continue
		}
		key, column := from.find(c.Column)
		switch value := from.keyed(c.Value.Expression); {
		case column.class == "":
			// A condition of an expression of a body holds no column of its table to one value.
		case !from.holdsOwn(c.Value.Expression):
			pinned = append(pinned, key)
		case value.Kind == stmt.ExprColumn && !strings.HasPrefix(key, ownColumn):
			pinned = append(pinned, value.Column.Value)
		}
	}
	for _, e := range aggregatesOf(q, stmt.Aggregate.Adds) {
		c := addedCall{AddingCall: AddingCall{Aggregate: e.Aggregate, Offset: e.Span.Start, Ordered: e.CallOrder() != nil, Real: real(e.Operands[0])}, from: from}
		argument := from.keyed(e.Operands[0])
		c.Settled = !from.holdsOwn(e.Operands[0]) && !argument.Random() || argument.Kind == stmt.ExprColumn && slices.Contains(pinned, argument.Column.Value)
		var ordered []string
		var parts []stmt.Expression
		for _, term := range slices.Concat(e.CallOrder(), groups) {
			keyed := from.keyed(term)
			if !real(term) && term.Kind != stmt.ExprColumn {
				parts = append(parts, keyed)
			}
			c.Settled = c.Settled || !argument.Random() && keyed.Equal(argument)
			if term.Kind != stmt.ExprColumn || slices.Contains(ordered, keyed.Column.Value) || !from.holdsOwn(term) {
				continue
			}
			ordered = append(ordered, keyed.Column.Value)
			c.Signed = c.Signed || real(term) && holdsColumn(argument, keyed.Column.Value)
			c.by = append(c.by, quotedName(term.Column))
		}
		c.Keyed = !holdsOther(argument, from.keyedColumns(ordered))
		c.parts = from.partsOf(e.Operands[0], parts)
		// A pinned real can still be either zero.
		same := slices.DeleteFunc(slices.Concat(ordered, pinned), func(key string) bool { return from.real(key) })
		c.Settled = c.Settled || !argument.Random() && !holdsOther(withoutParts(argument, parts), same)
		if len(from.items) == 1 && q.Body == nil {
			c.Settled = c.Settled || from.keyIn(0, ordered)
			c.Open = c.Real && !c.Settled && len(q.Where) == 0 && !c.Ordered && len(groups) == 0
		}
		a.calls = append(a.calls, c)
	}

	var out []addedColumn
	star := func(table stmt.Name) {
		for _, item := range from.items {
			if table.Raw == "" || asciiFold(table.Value) == item.name {
				out = append(out, item.columns...)
			}
		}
	}
	if q.Results == nil && q.Columns == nil {
		star(stmt.Name{})
	}
	for _, n := range q.Columns {
		_, c := from.find(n)
		out = append(out, addedColumn{name: asciiFold(n.Value), real: c.real, class: c.class})
	}
	for _, r := range q.Results {
		if r.Star {
			star(r.StarTable)
			continue
		}
		e, name := r.Value.Expression, r.Text
		switch {
		case r.Column.Raw != "":
			e, name = stmt.Expression{Kind: stmt.ExprColumn, Column: r.Column}, r.Column.Value
		case !e.Present() && r.Value.Parameter > 0:
			e = stmt.Expression{Kind: stmt.ExprParameter, Parameter: r.Value.Parameter}
		case !e.Present():
			e = stmt.Expression{Kind: stmt.ExprValue, Value: r.Value.Value}
		}
		c := addedColumn{name: asciiFold(cmp.Or(r.Alias.Value, name)), real: real(e)}
		if e.Kind == stmt.ExprColumn {
			_, of := from.find(e.Column)
			c.class = of.class
		}
		out = append(out, c)
	}
	return out
}

// conditionsOfInner gives the conditions of q that every row passes: those of its WHERE and those of the ONs of its inner joins.
func conditionsOfInner(q *stmt.Select) []stmt.Condition {
	of := slices.Clone(q.Where)
	for _, j := range q.Joins {
		if !j.Left {
			of = append(of, j.On...)
		}
	}
	return of
}

// keyed gives e with each column by the name of [addedFrom.find].
func (f *addedFrom) keyed(e stmt.Expression) stmt.Expression {
	if e.Kind == stmt.ExprColumn {
		if key, _ := f.find(e.Column); key != "" {
			e.Column = stmt.Name{Raw: key, Value: key}
		}
	}
	e.Operands = slices.Clone(e.Operands)
	for i, o := range e.Operands {
		e.Operands[i] = f.keyed(o)
	}
	return e
}

// holdsColumn reports whether e has the column of the name.
func holdsColumn(e stmt.Expression, column string) bool {
	found := false
	eachExpression(e, func(e stmt.Expression) {
		found = found || e.Kind == stmt.ExprColumn && e.Column.Value == column
	})
	return found
}

// withoutParts gives e with NULL for each part of it that is one of parts.
func withoutParts(e stmt.Expression, parts []stmt.Expression) stmt.Expression {
	if slices.ContainsFunc(parts, e.Equal) {
		return stmt.Expression{Kind: stmt.ExprValue, Value: stmt.Null{}}
	}
	e.Operands = slices.Clone(e.Operands)
	for i, o := range e.Operands {
		e.Operands[i] = withoutParts(o, parts)
	}
	return e
}

// partsOf gives the places of the largest parts of e that are one of parts, as [addedFrom.keyed] gives them, but for a column alone.
func (f *addedFrom) partsOf(e stmt.Expression, parts []stmt.Expression) []stmt.Span {
	if slices.ContainsFunc(parts, f.keyed(e).Equal) {
		return []stmt.Span{e.Span}
	}
	var spans []stmt.Span
	for _, o := range e.Operands {
		spans = append(spans, f.partsOf(o, parts)...)
	}
	return spans
}

// holdsOther reports whether e has a column that is none of the names, or what a text does not say the value of.
func holdsOther(e stmt.Expression, columns []string) bool {
	found := e.Random()
	eachExpression(e, func(e stmt.Expression) {
		found = found || e.Kind == stmt.ExprColumn && !slices.Contains(columns, e.Column.Value) || e.Kind == stmt.ExprSubquery || e.Kind == stmt.ExprExcluded
	})
	return found
}

// quotedName is n as SQL writes it.
func quotedName(n stmt.Name) string {
	quoted := func(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }
	if n.Qualifier != "" {
		return quoted(n.Qualifier) + "." + quoted(n.Value)
	}
	return quoted(n.Value)
}

// real reports whether e can be a real over the columns of from. subqueries has the columns of the scalar subqueries.
func (a *adding) real(e stmt.Expression, from *addedFrom, subqueries [][]addedColumn) bool {
	of := func(o stmt.Expression) bool { return a.real(o, from, subqueries) }
	switch e.Kind {
	case stmt.ExprValue:
		_, real := e.Value.(stmt.Real)
		return real
	case stmt.ExprParameter:
		if e.Parameter > len(a.args) {
			return false
		}
		_, real := a.args[e.Parameter-1].(float64)
		return real
	case stmt.ExprColumn:
		_, c := from.find(e.Column)
		return c.real
	case stmt.ExprSubquery:
		return e.Subquery <= len(subqueries) && len(subqueries[e.Subquery-1]) == 1 && subqueries[e.Subquery-1][0].real
	case stmt.ExprNegate, stmt.ExprAdd, stmt.ExprSubtract, stmt.ExprMultiply, stmt.ExprDivide:
		return slices.ContainsFunc(e.Operands, of)
	case stmt.ExprAggregate:
		switch e.Aggregate {
		case stmt.AggAvg, stmt.AggTotal:
			return true
		case stmt.AggSum, stmt.AggMin, stmt.AggMax:
			return of(e.Operands[0])
		}
		return false
	case stmt.ExprCall:
		switch e.Function {
		case stmt.FuncCastReal, stmt.FuncRound, stmt.FuncJulianday:
			return true
		case stmt.FuncAbs:
			return of(e.Operands[0])
		}
	}
	return e.Chooses() && slices.ContainsFunc(e.Choices(), func(i int) bool { return of(e.Operands[i]) })
}

// AnyOrder gives the text src where each sum, avg, and total without an ORDER BY in its call, and each at the offsets
// tied, overflows an integer if it does in some order of its rows, as s4ql has it: beside the call stand the sum of the values
// above 0 and that of those below, which are the largest and the smallest that an order reaches. It gives the same values
// else, and other names of the columns. A text without such a call is as it was.
func AnyOrder(src string, tied map[int]bool) string {
	if !addingName.MatchString(src) {
		return src
	}
	e := editsOf(src)
	if e == nil {
		return src
	}
	changed := false
	e.calls(func(n *ast.FuncCall, _ *ast.SimpleSelect, _ string) {
		if n.OrderBy != nil && !tied[n.Bounds().Start] || strings.Contains(strings.ToLower(e.text(n.Bounds())), "random") {
			return
		}
		call, x := e.text(n.Bounds()), e.text(n.Args[0].Bounds())
		e.replace(n.Bounds(), fmt.Sprintf("iif(sum(max(%[1]v, 0)) + sum(min(%[1]v, 0)) is null, %[2]v, %[2]v)", x, call))
		changed = true
	})
	if !changed {
		return src
	}
	return e.text(ast.Span{End: len(src)})
}

// Reordered gives the text src where each sum, avg, and total adds rows that its ORDER BY leaves tied, or all of them
// without one, from the smallest value to the largest, or from the largest if descending.
func Reordered(src string, descending bool) string {
	e := editsOf(src)
	if e == nil {
		return src
	}
	e.calls(func(n *ast.FuncCall, _ *ast.SimpleSelect, _ string) {
		by := " order by "
		if n.OrderBy != nil {
			by = ", "
		}
		by += e.text(n.Args[0].Bounds())
		if descending {
			by += " desc"
		}
		at := n.RParen.Offset
		e.replace(ast.Span{Start: at, End: at}, by)
	})
	return e.text(ast.Span{End: len(src)})
}

// edits of a text, whose parameters it numbers, so that a part of it can stand twice or alone.
type edits struct {
	src  string
	root *ast.Statement
	done []edit
}

type edit struct {
	at   ast.Span
	text string
}

// editsOf the text src, or nil if it does not parse.
func editsOf(src string) *edits {
	root, _, err := parser.Parse(src)
	if err != nil || root == nil {
		return nil
	}
	e := &edits{src: src, root: root}
	var variables []*ast.Variable
	ast.Walk(root, func(n ast.Node) bool {
		if v, ok := n.(*ast.Variable); ok {
			variables = append(variables, v)
		}
		return true
	})
	slices.SortFunc(variables, func(a, b *ast.Variable) int { return cmp.Compare(a.Bounds().Start, b.Bounds().Start) })
	r := &Raised{parameters: map[string]int{}}
	for _, v := range variables {
		e.replace(v.Bounds(), "?"+strconv.Itoa(r.parameter(v.Name.Text)))
	}
	return e
}

// replace the part at of the text, and what has replaced parts of it.
func (e *edits) replace(at ast.Span, text string) {
	e.done = slices.DeleteFunc(e.done, func(d edit) bool { return at.Start < at.End && d.at.Start >= at.Start && d.at.End <= at.End })
	e.done = append(e.done, edit{at, text})
	slices.SortStableFunc(e.done, func(a, b edit) int { return cmp.Compare(a.at.Start, b.at.Start) })
}

// text of the part at, with what has replaced parts of it.
func (e *edits) text(at ast.Span) string {
	var b strings.Builder
	from := at.Start
	for _, d := range e.done {
		if d.at.Start < from || d.at.End > at.End {
			continue
		}
		b.WriteString(e.src[from:d.at.Start])
		b.WriteString(d.text)
		from = d.at.End
	}
	b.WriteString(e.src[from:at.End])
	return b.String()
}

// constant writes a value of its class for each column that the select core over from has of a select around it, which is one value
// for every row.
func (e *edits) constant(core *ast.SimpleSelect, from *addedFrom) {
	constants := map[string]string{"integer": "0", "real": "0.0", "text": "''", "blob": "x''"}
	unquoted := func(t ast.Token) string { return strings.Trim(t.Text, "\"`[]") }
	ast.Walk(core, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.Select:
			return false
		case *ast.ColumnRef:
			key, c := from.find(stmt.Name{Qualifier: unquoted(n.Table), Value: unquoted(n.Column)})
			if value := constants[c.class]; key != "" && !strings.HasPrefix(key, ownColumn) && value != "" {
				e.replace(n.Bounds(), value)
			}
		}
		return true
	})
}

// calls has visit see each sum, avg, and total that is no window function, has one argument, and has no name in brackets, which only a
// text that [Raised.Text] wrote has, the innermost first, with
// the select that it is in, and the WITH before that select that names the common table expressions in its scope.
func (e *edits) calls(visit func(n *ast.FuncCall, core *ast.SimpleSelect, with string)) {
	var walk func(n ast.Node, core *ast.SimpleSelect, ctes []string)
	walk = func(n ast.Node, core *ast.SimpleSelect, ctes []string) {
		switch n := n.(type) {
		case *ast.Select:
			if n.With != nil {
				ctes = slices.Clone(ctes)
				for _, c := range n.With.CTEs {
					walk(c.Select, nil, ctes)
					ctes = append(ctes, e.text(c.Bounds()))
				}
			}
			for _, c := range ast.Children(n) {
				if _, ok := c.(*ast.With); !ok {
					walk(c, nil, ctes)
				}
			}
			return
		case *ast.SimpleSelect:
			core = n
		}
		for _, c := range ast.Children(n) {
			walk(c, core, ctes)
		}
		call, ok := n.(*ast.FuncCall)
		if !ok || call.Over != nil || len(call.Args) != 1 || call.Distinct.Present() || !slices.Contains([]string{"sum", "avg", "total"}, unquoted(call.Name.Text)) || strings.HasPrefix(call.Name.Text, "[") {
			return
		}
		with := ""
		if len(ctes) > 0 {
			with = "with " + strings.Join(ctes, ", ") + " "
		}
		visit(call, core, with)
	}
	walk(e.root, nil, nil)
}
