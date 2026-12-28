package stmttest

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// BodyJoinModel is a join with a common table expression or a subquery in FROM as one of its items, by s4ql's rules: which
// bodies the join holds, and which it reads as rows.
//
// It writes the join again over the tables of the bodies that are merged, with their conditions where s4ql has them, and
// over the rows of the others, which [CompoundModel] gives for each as a statement of its own. What is left is a join of tables,
// which [JoinModel] judges. A body whose directions the engine draws gives its rows in one of several orders, and the
// answer must be that for one of them. The model shares nothing with [stmt.Select.MergeItem].
type BodyJoinModel struct {
	statement *stmt.Select
	args      []any
	query     JoinQuery
	// settled is whether the join takes the rows of its bodies forward, since their order can decide more than that of its own.
	settled bool
	forced  *Access
	table   func(n stmt.Name) JoinTable
	// forward are the common table expressions that run forward for every place that reads them.
	forward map[*stmt.Select]bool
	// items are those of the FROM of the join, and join is the select over them.
	items []*joinedItem
	join  *stmt.Select
	// named is the statement with each column named by its item, as [BodyJoinModel.expanded] gives it.
	named *stmt.Select
	// bodies are those that are read as rows, each once, in the order of the text.
	bodies []*joinedRows
	// refusals are the starts of the messages of the bodies that are refused, and twice that of a term that is named twice, or "".
	refusals []string
	twice    string
}

// joinedItem is an item of the FROM of a join.
type joinedItem struct {
	body *stmt.Body
	// name is that by which the join knows the item.
	name string
	// columns are those that the join can name.
	columns []bodyColumn
	// table is the one that the join reads: that of the text, or that of a merged body, whose select is merged.
	table  JoinTable
	source stmt.Name
	merged *stmt.Select
	// rows are those of a body that is not merged.
	rows *joinedRows
	// hidden is whether a body of a table does not show what tells its rows apart.
	hidden bool
}

// joinedRows are what a body gives that is read as rows.
type joinedRows struct {
	body    *stmt.Body
	columns []TableColumn
	answer  compoundAnswer
	// held is whether they are computed before the first row of the join, and shared whether several places read them.
	held, shared bool
}

// JoinsBodies reports whether the select, or one of its bodies, joins a body.
func JoinsBodies(s *stmt.Select) bool {
	if s.JoinsBody() {
		return true
	}
	return slices.ContainsFunc(s.Bodies(), func(b *stmt.Body) bool {
		return b != nil && (JoinsBodies(b.Select) || slices.ContainsFunc(b.Arms, func(a stmt.Arm) bool { return JoinsBodies(a.Select) }))
	})
}

// hasSets reports whether a select in the body has an IN of a subquery, which [BodyModel] does not hold.
func hasSets(b *stmt.Body) bool {
	if HasSet(b.Select) || b.Select.Body != nil && hasSets(b.Select.Body) {
		return true
	}
	return slices.ContainsFunc(b.Arms, func(a stmt.Arm) bool { return hasSets(&stmt.Body{Select: a.Select}) })
}

// wholeOf gives the select of every column of the body.
func wholeOf(b *stmt.Body) *stmt.Select {
	return &stmt.Select{Table: b.Name, Body: b}
}

// PlanBodyJoin models the select q, which joins a body, as [PlanBody] models one over a body. An error is a statement that it
// does not model.
func PlanBodyJoin(q *stmt.Select, args []any, table func(n stmt.Name) JoinTable, forced *Access, query JoinQuery) (*BodyJoinModel, error) {
	if q.Distinct || HasWindow(q) {
		return nil, errors.New("DISTINCT or a window function around a join of a body")
	}
	b := &BodyJoinModel{statement: q, settled: q.GroupBy != nil || q.HasAggregate() || q.Limited(), args: args, query: query, forced: forced, table: table, forward: forwardBodies(q)}
	s := *q
	s.Joins = slices.Clone(q.Joins)
	joins := append([]stmt.Join{{Table: q.Table, Alias: q.Alias, Body: q.Body}}, s.Joins...)
	for i, j := range joins {
		it := &joinedItem{body: j.Body, source: j.Table}
		if j.Alias.Raw != "" {
			j.Table = j.Alias
		}
		if it.name = j.Table.Value; j.Table.Raw == "" {
			it.name = fmt.Sprint("s4ql_item", i)
			alias := stmt.Name{Raw: it.name, Value: it.name}
			if i == 0 {
				s.Alias = alias
			} else {
				s.Joins[i-1].Alias = alias
			}
		}
		b.items = append(b.items, it)
		if j.Body == nil {
			if it.table = table(j.Table); it.source.Raw != "" {
				it.table = table(it.source)
			}
			if it.table.Columns == nil {
				return nil, errors.New("a table that SQLite does not have")
			}
			for _, c := range it.table.Columns {
				it.columns = append(it.columns, bodyColumn{name: c.Name, value: columnOf(it.name, c.Name)})
			}
			continue
		}
		if JoinsBodies(j.Body.Select) || slices.ContainsFunc(j.Body.Arms, func(a stmt.Arm) bool { return JoinsBodies(a.Select) }) {
			return nil, errors.New("a body that joins a body")
		}
		if err := b.merge(it, table); err != nil {
			return nil, err
		}
	}
	expanded, err := b.expanded(&s)
	if err != nil {
		return nil, err
	}
	b.named = expanded
	for i, it := range b.items {
		if it.body == nil {
			continue
		}
		// The expanded select has no *.
		if it.merged != nil && (!b.holds(expanded, i) || besideStar(&s) && slices.ContainsFunc(it.columns, func(c bodyColumn) bool { return c.constant })) {
			it.merged = nil
		}
		if it.merged != nil {
			it.source, it.table = it.merged.Table, table(it.merged.Table)
			continue
		}
		if err := b.compute(it, i, table); err != nil {
			return nil, err
		}
	}
	b.join, err = b.written(expanded)
	return b, err
}

// merge the selects of the body of the item into one, where they are one over a table, and find the columns of the body.
func (b *BodyJoinModel) merge(it *joinedItem, table func(n stmt.Name) JoinTable) error {
	if Compounds(it.body.Select) {
		return nil
	}
	for s := it.body.Select; s != nil && hasSets(it.body); s = s.Body.Select {
		if HasWindow(s) {
			return errors.New("IN of a subquery beside a window function")
		}
		if s.Body == nil {
			break
		}
	}
	m, err := planBody(wholeOf(it.body), b.args, table, nil, b.query, nil, nil, nil)
	if err != nil {
		return err
	}
	it.columns, it.hidden = m.out, m.hidden
	g := m.segments[0]
	for in := it.body.Select.Body; in != nil; in = in.Select.Body {
		if in.Shared && calculates(in.Select) {
			return nil
		}
	}
	if len(m.segments) == 1 && g.staged < 0 && !g.joined() && g.sel.Table.Raw != "" && !g.windowed() && !g.grouped() && !g.sel.Distinct && !g.sel.Limited() && m.refusal == "" {
		it.merged = g.sel
	}
	return nil
}

// itemColumn is the name that the select of [BodyJoinModel.expanded] has for a column of the item.
func itemColumn(item int, name string) string { return fmt.Sprintf("%v:%v", item, asciiFold(name)) }

// expanded gives the select s with every * written out and each column named by its item.
func (b *BodyJoinModel) expanded(s *stmt.Select) (*stmt.Select, error) {
	for _, it := range b.items {
		if it.body != nil && it.columns == nil {
			names, err := namesOf(it.body)
			if err != nil {
				return nil, err
			}
			for _, n := range names {
				it.columns = append(it.columns, bodyColumn{name: n})
			}
		}
	}
	var columns [][]TableColumn
	for _, it := range b.items {
		var of []TableColumn
		for _, c := range it.columns {
			if ColumnOf(of, stmt.Name{Value: c.name}) >= 0 {
				return nil, errors.New("two columns of one name")
			}
			of = append(of, TableColumn{Name: c.name})
		}
		columns = append(columns, of)
	}
	s = Named(s, columns...)
	out := *s
	places := map[int]int{}
	results := s.Results
	switch {
	case results == nil && s.Columns == nil:
		results = []stmt.ResultColumn{{Star: true}}
	case results == nil:
		for _, n := range s.Columns {
			results = append(results, stmt.ResultColumn{Column: n})
		}
	}
	out.Columns, out.Results = nil, nil
	for i, r := range results {
		if !r.Star {
			out.Results = append(out.Results, r)
			places[i+1] = len(out.Results)
			continue
		}
		for k, it := range b.items {
			if r.StarTable.Raw != "" && asciiFold(r.StarTable.Value) != asciiFold(it.name) {
				continue
			}
			for _, c := range it.columns {
				out.Results = append(out.Results, stmt.ResultColumn{Column: stmt.Name{Raw: Quote(c.name), Value: c.name, Qualifier: b.items[k].name}})
			}
		}
	}
	out.OrderBy = slices.Clone(s.OrderBy)
	for i, o := range out.OrderBy {
		if o.Result > 0 {
			out.OrderBy[i].Result = places[o.Result]
		}
	}
	var failed error
	name := func(n stmt.Name) stmt.Name {
		found := -1
		for i, it := range b.items {
			if n.Qualifier != "" && asciiFold(n.Qualifier) != asciiFold(it.name) || columnAt(it.columns, n) < 0 {
				continue
			}
			if found >= 0 {
				failed = fmt.Errorf("the name %q is ambiguous", n.Raw)
			}
			found = i
		}
		if found < 0 {
			failed = fmt.Errorf("no item has the column %q", n.Raw)
			return n
		}
		n.Qualifier, n.Value = "", itemColumn(found, n.Value)
		return n
	}
	eachName(&out, name, 0)
	b.repeats(&out)
	return &out, failed
}

// repeats finds the first term of GROUP BY, or else of ORDER BY, that is what an earlier one is.
func (b *BodyJoinModel) repeats(s *stmt.Select) {
	for i, g := range s.GroupBy {
		if slices.ContainsFunc(s.GroupBy[:i], g.Equal) {
			b.twice = "column named twice in GROUP BY"
			return
		}
	}
	of := func(o stmt.OrderColumn) stmt.Expression {
		switch {
		case o.Expression.Present():
			return o.Expression
		case o.Result > 0 && s.Results[o.Result-1].Column.Raw != "":
			return columnOf("", s.Results[o.Result-1].Column.Value)
		case o.Result > 0:
			return s.Results[o.Result-1].Value.Expression
		}
		return columnOf("", o.Name.Value)
	}
	for i, o := range s.OrderBy {
		if slices.ContainsFunc(s.OrderBy[:i], func(p stmt.OrderColumn) bool {
			return o.Result > 0 && o.Result == p.Result || of(o).Kind == stmt.ExprColumn && of(p).Kind == stmt.ExprColumn && of(o).Column.Value == of(p).Column.Value
		}) {
			b.twice = "column named twice in ORDER BY"
			return
		}
	}
}

// namesOf the columns of a body with a compound, where the text says them. Those of a compound are those of its first arm.
func namesOf(body *stmt.Body) ([]string, error) {
	s := body.Select
	for s.Compound {
		s = s.Body.Select
	}
	var names []string
	for _, n := range s.Columns {
		names = append(names, n.Value)
	}
	for _, r := range s.Results {
		switch {
		case r.Star && s.Body != nil && s.Joins == nil:
			within, err := namesOf(s.Body)
			if err != nil {
				return nil, err
			}
			names = append(names, within...)
		case r.Star:
			return nil, errors.New("a * of a table in an arm")
		case r.Alias.Raw != "":
			names = append(names, r.Alias.Value)
		case r.Column.Raw != "":
			names = append(names, r.Column.Value)
		default:
			names = append(names, r.Text)
		}
	}
	if names == nil && s.Body != nil && s.Joins == nil {
		var err error
		if names, err = namesOf(s.Body); err != nil {
			return nil, err
		}
	}
	if names == nil {
		return nil, errors.New("a * of a table in an arm")
	}
	if body.Columns != nil && len(body.Columns) != len(names) {
		return nil, errors.New("a list of names of another length")
	}
	for i, n := range body.Columns {
		names[i] = n.Value
	}
	return names, nil
}

// eachName puts f of each name of a column of the select s in its place, and adds shift to the number of each subquery. The
// names in its subqueries are those of their tables.
func eachName(s *stmt.Select, f func(stmt.Name) stmt.Name, shift int) {
	name := func(n stmt.Name) stmt.Name {
		if n.Raw == "" {
			return n
		}
		return f(n)
	}
	var expression func(e stmt.Expression) stmt.Expression
	expression = func(e stmt.Expression) stmt.Expression {
		e.Column, e.Operands = name(e.Column), slices.Clone(e.Operands)
		for i, o := range e.Operands {
			e.Operands[i] = expression(o)
		}
		return e
	}
	term := func(t stmt.Term) stmt.Term {
		if t.Subquery > 0 {
			t.Subquery += shift
		}
		t.Expression = expression(t.Expression)
		return t
	}
	var conditions func(cs []stmt.Condition) []stmt.Condition
	conditions = func(cs []stmt.Condition) []stmt.Condition {
		cs = slices.Clone(cs)
		for i, c := range cs {
			c.Column, c.Expression, c.Tested, c.Value = name(c.Column), expression(c.Expression), term(c.Tested), term(c.Value)
			c.List, c.Sides = slices.Clone(c.List), slices.Clone(c.Sides)
			for k, t := range c.List {
				c.List[k] = term(t)
			}
			for k, side := range c.Sides {
				c.Sides[k] = conditions(side)
			}
			cs[i] = c
		}
		return cs
	}
	s.Where, s.Joins, s.Results, s.GroupBy, s.Having, s.OrderBy = conditions(s.Where), slices.Clone(s.Joins), slices.Clone(s.Results), slices.Clone(s.GroupBy), slices.Clone(s.Having), slices.Clone(s.OrderBy)
	for i := range s.Joins {
		s.Joins[i].On = conditions(s.Joins[i].On)
	}
	for i := range s.Results {
		r := &s.Results[i]
		r.Column, r.Value = name(r.Column), term(r.Value)
	}
	for i, e := range s.GroupBy {
		s.GroupBy[i] = expression(e)
	}
	for i, e := range s.Having {
		s.Having[i] = expression(e)
	}
	for i := range s.OrderBy {
		o := &s.OrderBy[i]
		if o.Expression = expression(o.Expression); o.Result == 0 {
			o.Name = name(o.Name)
		}
	}
}

// computed reports whether the column is no column of the table of a merged body.
func (c bodyColumn) computed() bool { return c.value.Kind != stmt.ExprColumn }

// besideStar reports whether a term of the ORDER BY of s is a result column, by its name or its number, where the list has
// a *, so that only the columns of the tables tell which one.
func besideStar(s *stmt.Select) bool {
	return (s.Results == nil && s.Columns == nil || slices.ContainsFunc(s.Results, func(r stmt.ResultColumn) bool { return r.Star })) &&
		slices.ContainsFunc(s.OrderBy, func(o stmt.OrderColumn) bool { return o.Position != 0 || o.Result > 0 })
}

// holds reports whether the join s can hold the merged select of the item i, by the rule of [mergesBody], and
//
//   - no two items have one name,
//   - no ON names a value that the body computes,
//   - on the right of a left join the body shows columns alone, and has no subquery,
//   - the text tells which names are those of the values that it computes, and
//   - another place of the statement does not read the body too, or the body computes nothing.
//
// The rule of [besideStar] is not among them, since s has no *.
func (b *BodyJoinModel) holds(s *stmt.Select, i int) bool {
	it := b.items[i]
	for k, o := range b.items {
		if slices.ContainsFunc(b.items[:k], func(p *joinedItem) bool { return asciiFold(p.name) == asciiFold(o.name) }) {
			return false
		}
	}
	var from []bodyColumn
	computed := map[string]bool{}
	for _, c := range it.columns {
		c.name = itemColumn(i, c.name)
		from, computed[c.name] = append(from, c), c.computed()
	}
	// The join as a select over the body alone.
	of := *s
	of.Body = it.body
	if !mergesBody(it.body.Select, &of, from) {
		return false
	}
	names := false
	var see func(e stmt.Expression)
	see = func(e stmt.Expression) {
		names = names || computed[e.Column.Value]
		for _, o := range e.Operands {
			see(o)
		}
	}
	for _, c := range Leaves(s.On()) {
		names = names || computed[c.Column.Value]
		see(c.Expression)
		for _, t := range append([]stmt.Term{c.Tested, c.Value}, c.List...) {
			see(t.Expression)
		}
	}
	if names {
		return false
	}
	computes := slices.ContainsFunc(it.columns, bodyColumn.computed)
	if i > 0 && s.Joins[i-1].Left && (computes || len(it.merged.Subqueries) > 0) {
		return false
	}
	return !b.unnamed(it.body) && (!it.body.Shared || !calculates(it.body.Select))
}

// unnamed reports whether the body, or one in it, has a * under a list of names and shows a value that it computes: the
// text does not tell which of the names that is.
func (b *BodyJoinModel) unnamed(of *stmt.Body) bool {
	s := of.Select
	if s.Body != nil && b.unnamed(s.Body) {
		return true
	}
	if of.Columns == nil || s.Results != nil && !slices.ContainsFunc(s.Results, func(r stmt.ResultColumn) bool { return r.Star }) || s.Results == nil && s.Columns != nil {
		return false
	}
	m, err := planBody(s, b.args, b.table, nil, b.query, nil, nil, nil)
	return err != nil || slices.ContainsFunc(m.out, bodyColumn.computed)
}

// calculates reports whether the select s, or a body in it, has a value that is no column, or a subquery.
func calculates(s *stmt.Select) bool {
	value := func(t stmt.Term) bool { return t.Expression.Present() && t.Expression.Kind != stmt.ExprColumn }
	return s.Subqueries != nil || slices.ContainsFunc(s.Bodies(), func(b *stmt.Body) bool {
		return b != nil && (calculates(b.Select) || slices.ContainsFunc(armsOf(b), calculates))
	}) ||
		slices.ContainsFunc(s.Results, func(r stmt.ResultColumn) bool { return !r.Star && r.Column.Raw == "" }) ||
		len(s.Having) > 0 || slices.ContainsFunc(s.GroupBy, func(e stmt.Expression) bool { return e.Kind != stmt.ExprColumn }) ||
		slices.ContainsFunc(s.OrderBy, func(c stmt.OrderColumn) bool { return c.Expression.Present() }) ||
		slices.ContainsFunc(Leaves(slices.Concat(s.Where, s.On())), func(c stmt.Condition) bool {
			return c.Expression.Present() || isLike(c.Operator) || value(c.Tested) || value(c.Value) || slices.ContainsFunc(c.List, value)
		})
}

// compute the rows of the item i, which is a body that is not merged, unless another item reads it too.
func (b *BodyJoinModel) compute(it *joinedItem, i int, table func(n stmt.Name) JoinTable) error {
	if it.body.Shared {
		for _, r := range b.bodies {
			if r.body.Select == it.body.Select {
				it.rows = r
				return nil
			}
		}
	}
	if hasSets(it.body) {
		return errors.New("IN of a subquery in a body that is not merged")
	}
	it.rows = &joinedRows{body: it.body, held: i > 0 || it.body.Shared, shared: it.body.Shared}
	s := wholeOf(it.body)
	m, err := PlanCompound(s, b.args, table, b.forced, b.query)
	if err != nil {
		return err
	}
	m.inner, m.forward = true, b.forward
	if it.rows.answer, err = m.of(s, b.settled); err != nil {
		return err
	}
	b.refusals = append(b.refusals, m.refusals...)
	it.rows.columns = []TableColumn{{Name: "s4ql_seq", Type: "INT", PrimaryKey: true}}
	for c, n := range it.columns {
		of := ""
		for _, o := range it.rows.answer.outcomes {
			for _, row := range o.rows {
				values, err := splitRow(row)
				if err != nil {
					return err
				}
				if values[c] == nil {
					continue
				}
				is := map[bool]string{true: "TEXT", false: "INT"}[isString(values[c])]
				if _, ok := values[c].(int64); !ok && is == "INT" || of != "" && of != is {
					return errors.New("a body with a value that is no integer and no text")
				}
				of = is
			}
		}
		if of == "" {
			of = "INT"
		}
		it.rows.columns = append(it.rows.columns, TableColumn{Name: n.name, Type: of, Nullable: true})
	}
	b.bodies = append(b.bodies, it.rows)
	return nil
}

// forwardBodies gives the selects of the common table expressions of the statement q that run forward in every place that reads them,
// since one of these places takes the rows forward: a select around it there settles, as [bodySegment.settles] says, or numbers
// rows that can be equal. They share their rows. One that is merged into each place that reads it shares none, and is not among them.
func forwardBodies(q *stmt.Select) map[*stmt.Select]bool {
	forward := map[*stmt.Select]bool{}
	var walk func(s *stmt.Select, settled bool)
	walk = func(s *stmt.Select, settled bool) {
		g := bodySegment{sel: s}
		settled = settled || g.settles() || g.numbers() && (s.JoinsBody() || repeats(s))
		for _, b := range s.Bodies() {
			if b == nil {
				continue
			}
			for _, in := range append([]*stmt.Select{b.Select}, armsOf(b)...) {
				if b.Shared && settled && (calculates(in) || !givesOn(in)) {
					forward[in] = true
				}
				walk(in, settled || forward[in])
			}
		}
	}
	for n := -1; n < len(forward); {
		// What one place settles can settle another in a body that it reads.
		n = len(forward)
		walk(q, false)
	}
	return forward
}

// givesOn reports whether the select gives the rows that it reads on, one for each, or those of its arms one after another, so that a
// select can hold it.
func givesOn(s *stmt.Select) bool {
	g := bodySegment{sel: s}
	return !mixes(s) && !g.settles() && !g.windowed() && (s.HasTable() || s.Body != nil)
}

// repeats reports whether a body of the select, at any depth, can give equal rows of a UNION ALL.
func repeats(s *stmt.Select) bool {
	return slices.ContainsFunc(s.Bodies(), func(b *stmt.Body) bool {
		return b != nil && (b.Arms != nil || !b.Select.Distinct && repeats(b.Select))
	})
}

func isString(v any) bool {
	_, ok := v.(string)
	return ok
}

// oneRow reports whether the text of s, or of a body that it reads alone, gives one row at the most.
func oneRow(s *stmt.Select) bool {
	n, ok := s.Limit.Value.(stmt.Integer)
	return s.Limited() && ok && s.Limit.Parameter == 0 && n <= 1 || s.Joins == nil && s.Body != nil && !s.Compound && oneRow(s.Body.Select) ||
		!s.Compound && (s.GroupBy == nil && s.HasAggregate() || s.Body == nil && !s.HasTable())
}

// written gives the join s over the tables that [JoinModel] reads.
func (b *BodyJoinModel) written(s *stmt.Select) (*stmt.Select, error) {
	g := &bodySegment{sel: &stmt.Select{Joins: slices.Clone(s.Joins)}, tables: make([]JoinTable, len(b.items)), staged: -1}
	var from []bodyColumn
	for i, it := range b.items {
		alias := stmt.Name{Raw: Quote(it.name), Value: it.name}
		source := it.source
		if source.Raw == "" {
			source = alias
		}
		if i == 0 {
			g.sel.Table, g.sel.Alias = source, alias
		} else {
			g.sel.Joins[i-1].Table, g.sel.Joins[i-1].Alias, g.sel.Joins[i-1].Body, g.sel.Joins[i-1].On = source, alias, nil, nil
		}
		qualified := func(n stmt.Name) stmt.Name {
			n.Qualifier = it.name
			return n
		}
		var merged stmt.Select
		if it.merged != nil {
			merged = *it.merged
			merged.Results = nil
			for _, c := range it.columns {
				merged.Results = append(merged.Results, stmt.ResultColumn{Value: stmt.Term{Expression: c.value}})
			}
			eachName(&merged, qualified, len(g.sel.Subqueries))
			g.sel.Subqueries = append(g.sel.Subqueries, merged.Subqueries...)
			if i > 0 && s.Joins[i-1].Left {
				g.sel.Joins[i-1].On = merged.Where
			} else {
				g.sel.Where = append(g.sel.Where, merged.Where...)
			}
		}
		for k, c := range it.columns {
			c.value = columnOf(it.name, c.name)
			if it.merged != nil {
				c.value = merged.Results[k].Value.Expression
			}
			c.name = itemColumn(i, c.name)
			from = append(from, c)
		}
	}
	g.offset = len(g.sel.Subqueries)
	_, err := g.add(s, from, false, b.args)
	return g.sel, err
}

// plan the join over the outcomes of the bodies.
func (b *BodyJoinModel) plan(outcomes map[*joinedRows]compoundRows) (*JoinModel, error) {
	var tables []JoinTable
	hidden := false
	for i, it := range b.items {
		if it.rows == nil {
			hidden = hidden || it.hidden
			t := it.table
			t.Pinned = b.pinned(i)
			tables = append(tables, t)
			continue
		}
		source, err := literalRows(it.rows.columns[1:], outcomes[it.rows].rows)
		if err != nil {
			return nil, err
		}
		source = strings.Replace(strings.TrimSuffix(source, " as a"), `column1 as "seq"`, `column1 as "s4ql_seq"`, 1)
		var key []int
		for _, k := range it.rows.answer.key {
			key = append(key, k+1)
		}
		tables = append(tables, JoinTable{Columns: it.rows.columns, Body: &JoinBody{Source: source, Key: key, Hidden: it.rows.answer.hidden, Zeros: it.rows.answer.zeros, Alike: it.rows.answer.alike, One: oneRow(it.body.Select)}, Pinned: b.pinned(i)})
	}
	tables[0].Others = b.table
	m, err := PlanJoin(b.join, b.args, tables, b.forced, b.query)
	if err == nil && hidden && m.limit >= 0 && !m.aggregated() {
		m.Keyed = false
	}
	return m, err
}

// pinned gives the columns of the table that the join reads for the item i that the conditions of the statement itself pin,
// those of its bodies left out.
func (b *BodyJoinModel) pinned(i int) columnSet {
	var tables []JoinTable
	for k, it := range b.items {
		var t JoinTable
		for _, c := range it.columns {
			t.Columns = append(t.Columns, TableColumn{Name: itemColumn(k, c.name)})
		}
		tables = append(tables, t)
	}
	by, it := newJoinModel(b.named, tables).pinned(i), b.items[i]
	pinned := map[int]bool{}
	for k, c := range it.columns {
		switch {
		case !by(k):
		case it.rows != nil:
			pinned[k+1] = true
		case c.value.Kind == stmt.ExprColumn:
			pinned[ColumnOf(it.table.Columns, stmt.Name{Value: c.value.Column.Value})] = true
		}
	}
	return func(position int) bool { return pinned[position] }
}

// choices gives each combination of the outcomes of the bodies.
func (b *BodyJoinModel) choices() ([]map[*joinedRows]compoundRows, error) {
	all := []map[*joinedRows]compoundRows{{}}
	for _, r := range b.bodies {
		var more []map[*joinedRows]compoundRows
		for _, c := range all {
			for _, o := range r.answer.outcomes {
				with := map[*joinedRows]compoundRows{r: o}
				for k, v := range c {
					with[k] = v
				}
				more = append(more, with)
			}
		}
		if all = more; len(all) > 64 {
			return nil, errors.New("bodies with more than 64 outcomes together")
		}
	}
	return all, nil
}

// outcome of the join m over the outcomes of the bodies, in the directions of drawn.
func (b *BodyJoinModel) outcome(m *JoinModel, outcomes map[*joinedRows]compoundRows, drawn []bool) (JoinOutcome, error) {
	if m.Failed != "" {
		return JoinOutcome{Err: m.Failed}, nil
	}
	for _, r := range b.bodies {
		if o := outcomes[r]; r.held && o.err != "" && (!m.Empty || r.shared) {
			return JoinOutcome{Err: o.err}, nil
		}
	}
	if b.items[0].rows != nil && !m.aggregated() {
		// The rows of the body come in its own order. The direction of groups is that of their terms.
		drawn = append([]bool{false}, drawn[1:]...)
	}
	out, err := m.Outcome(drawn)
	if err != nil || out.Err != "" || m.Empty || b.items[0].rows == nil || b.items[0].rows.held {
		return out, err
	}
	if failed := outcomes[b.items[0].rows].err; failed != "" {
		switch {
		case m.aggregated() || m.Order == "sorted":
			out = JoinOutcome{Err: failed}
		case m.limit < 0 || int64(len(out.Rows)) < m.limit:
			out.Err = failed
		}
	}
	return out, nil
}

// refused gives the starts of the messages with which s4ql can refuse the join, which m models.
func (b *BodyJoinModel) refused(m *JoinModel) []string {
	all := slices.Clone(b.refusals)
	if b.twice != "" {
		all = append(all, b.twice)
	}
	if m == nil {
		return all
	}
	if !m.Keyed && !m.aggregated() && slices.ContainsFunc(b.items, func(it *joinedItem) bool {
		return it.merged != nil && it.hidden || it.rows != nil && it.rows.answer.hidden
	}) {
		all = append(all, "LIMIT on a join of a CTE or a subquery in FROM whose rows can tie in the ORDER BY")
	} else if r := m.Refusal(); r != "" && !strings.Contains(r, refusedLookup) {
		all = append(all, r)
	}
	for i, l := range m.loops {
		if m.later() == nil && len(l.access.Pins) == 0 && !m.tables[i+1].Body.one() {
			all = append(all, map[bool]string{true: "left "}[l.Left]+refusedLookup)
		}
	}
	return all
}

// Judge compares the outcome got and its event with the model, as [JoinModel.Judge] does, and counts what the join
// reached.
func (b *BodyJoinModel) Judge(got JoinOutcome, count func(kind string)) (string, error) {
	if count == nil {
		count = func(string) {}
	}
	if refusesGroups(b.statement, got) {
		count("refused: " + GroupsUnsure)
		return "", nil
	}
	choices, err := b.choices()
	if err != nil {
		return "", err
	}
	var first *JoinModel
	if len(choices) > 0 {
		if first, err = b.plan(choices[0]); err != nil {
			return "", err
		}
	}
	if refusals := b.refused(first); refusals != nil || got.Refused != "" {
		at := slices.IndexFunc(refusals, func(r string) bool { return got.Refused != "" && strings.HasPrefix(got.Refused, r) })
		switch {
		case at < 0:
			return fmt.Sprintf("the engine refuses the join of a body with %q, and the rules with one of %q", got.Refused, refusals), nil
		case len(got.Rows) > 0:
			return fmt.Sprintf("the engine refuses the join of a body after the rows %v", got.Rows), nil
		}
		kind, _, _ := strings.Cut(refusals[at], " on ")
		kind, _, _ = strings.Cut(kind, " that names ")
		count("refused by the rules: " + kind)
		return "", nil
	}
	drawn := make([]bool, len(b.items))
	for i, d := range append([]string{got.Event["statement.direction"]}, strings.Split(got.Event["statement.join.direction"], ",")...) {
		if i < len(drawn) {
			drawn[i] = d == "backward"
		}
	}
	failure := ""
	for i, c := range choices {
		m := first
		if i > 0 {
			if m, err = b.plan(c); err != nil {
				return "", err
			}
		}
		want, err := b.outcome(m, c, drawn)
		if err != nil {
			return "", err
		}
		if got.First && len(want.Rows) > 0 {
			want.Rows, want.Err = want.Rows[:1], ""
		}
		if got.Err != want.Err || !slices.Equal(got.Rows, want.Rows) {
			if failure == "" {
				failure = fmt.Sprintf("%v: the engine gives the error %q and the rows %v, and the model the error %q and the rows %v for the join %v", b.difference(m, got, want), got.Err, got.Rows, want.Err, want.Rows, b.how())
			}
			continue
		}
		wrong, err := "", error(nil)
		if got.Err == "" {
			if wrong, err = m.judgeEvent(got); err != nil {
				return "", err
			}
		}
		if wrong == "" {
			wrong = b.judgeEvent(got, m, c)
		}
		if wrong != "" {
			failure = wrong
			continue
		}
		if got.First {
			count("first row of a join of a body")
			return "", nil
		}
		return "", b.kinds(m, want, c, count)
	}
	return failure, nil
}

// how the join reads its items, for a failure.
func (b *BodyJoinModel) how() string {
	var words []string
	for _, it := range b.items {
		words = append(words, it.how())
	}
	return strings.Join(words, ",")
}

func (it *joinedItem) how() string {
	switch {
	case it.body == nil:
		return "table"
	case it.merged != nil:
		return "merged"
	case it.rows.held:
		return "held"
	}
	return "streamed"
}

// difference names how got differs from want, by how the join reads its bodies.
func (b *BodyJoinModel) difference(m *JoinModel, got, want JoinOutcome) string {
	how := "join of merged bodies"
	switch {
	case slices.ContainsFunc(b.bodies, func(r *joinedRows) bool { return r.held }):
		how = "join of a held body"
	case b.bodies != nil:
		how = "join of a streamed body"
	}
	_, what, _ := strings.Cut(m.difference(got, want), " with")
	if what == "" {
		_, what, _ = strings.Cut(m.difference(got, want), " without")
		what = " without" + what
	} else {
		what = " with" + what
	}
	return how + what
}

// judgeEvent compares what the event says of the bodies with the model.
func (b *BodyJoinModel) judgeEvent(got JoinOutcome, m *JoinModel, outcomes map[*joinedRows]compoundRows) string {
	if got.Event == nil {
		return ""
	}
	want := map[string]string{}
	var words []string
	nested, held, rows := false, 0, 0
	seen := map[*joinedRows]bool{}
	for _, it := range b.items {
		if it.body == nil || it.rows != nil && seen[it.rows] {
			continue
		}
		seen[it.rows] = it.rows != nil
		nested = nested || it.body.Select.Body != nil
		how := it.how()
		if how == "held" {
			how = "materialized"
			if !m.Empty || it.rows.shared {
				held++
				rows += len(outcomes[it.rows].rows)
			}
		}
		words = append(words, how)
	}
	if !nested {
		want["statement.bodies"] = strings.Join(words, ",")
	}
	if got.Err == "" && !m.Unsure {
		want["statement.bodies.held_rows"] = ""
		if held > 0 {
			want["statement.bodies.held_rows"] = fmt.Sprint(rows)
		}
	}
	if wrong := differs(want, got.Event); wrong != "" {
		return wrong
	}
	if got.Event["statement.access"] == "" && got.Event["statement.rows_read"] == "" {
		return ""
	}
	read, err := strconv.ParseInt(got.Event["statement.rows_read"], 10, 64)
	if most, sure := b.readsAtMost(); err != nil || sure && read > most {
		return fmt.Sprintf("the event of the join has statement.rows_read %v, and the tables of its bodies, each read once, have %v rows", read, most)
	}
	return ""
}

// readsAtMost gives the most rows that the join reads if it computes each body once, or false where it can read a row more
// often: a join that looks up the rows of a table, a body with a join, and a subquery.
func (b *BodyJoinModel) readsAtMost() (int64, bool) {
	total, sure := int64(0), len(b.join.Subqueries) == 0
	count := func(table stmt.Name) {
		rows, err := b.query("select count(*) from "+table.Raw, nil)
		if err != nil || len(rows) != 1 {
			sure = false
			return
		}
		n, err := strconv.ParseInt(rows[0], 10, 64)
		total, sure = total+n, sure && err == nil
	}
	var within func(s *stmt.Select)
	within = func(s *stmt.Select) {
		switch {
		case s.Joins != nil || len(s.Subqueries) > 0:
			sure = false
		case s.Body != nil:
			within(s.Body.Select)
			for _, a := range s.Body.Arms {
				within(a.Select)
			}
		case s.HasTable():
			count(s.Table)
		}
	}
	seen := map[*joinedRows]bool{}
	for i, it := range b.items {
		switch {
		case it.rows != nil && !seen[it.rows]:
			seen[it.rows] = true
			within(wholeOf(it.body))
		case it.rows == nil && i == 0:
			count(it.source)
		case it.rows == nil:
			return 0, false
		}
	}
	return total, sure
}

// form of the body, as a kind names it.
func (r *joinedRows) form() string {
	s := r.body.Select
	switch {
	case s.Compound:
		return "a compound"
	case HasWindow(s):
		return "a window function"
	case s.GroupBy != nil:
		return "GROUP BY"
	case s.HasAggregate():
		return "an aggregate"
	case s.Distinct:
		return "DISTINCT"
	case s.Limited():
		return "LIMIT"
	case s.Body != nil:
		return "a body in it"
	case !s.HasTable():
		return "no table"
	}
	return "a value"
}

// kinds counts what the join reached, whose rows are those of o.
func (b *BodyJoinModel) kinds(m *JoinModel, o JoinOutcome, outcomes map[*joinedRows]compoundRows, count func(string)) error {
	read := map[*joinedRows]int{}
	for i, it := range b.items {
		left := i > 0 && b.join.Joins[i-1].Left
		side := map[bool]string{true: " on the right of a left join"}[left]
		if it.merged != nil {
			where := map[bool]string{true: " with a condition"}[it.merged.Where != nil]
			count("body merged" + where + side)
		}
		if it.rows == nil {
			continue
		}
		read[it.rows]++
		if it.rows.held {
			count("body held with " + it.rows.form() + side)
		} else {
			count("body streamed with " + it.rows.form())
		}
	}
	for r, n := range read {
		if n > 1 {
			count("body read more than once")
			if len(outcomes[r].rows) > 1 && len(o.Rows) > 0 {
				count("body read more than once with rows")
			}
		}
		if failed := outcomes[r].err; failed != "" && o.Err == failed && r.held {
			count("error of a held body")
		} else if failed != "" && o.Err == failed {
			count("error of a streamed body in a join")
			if len(o.Rows) > 0 {
				count("rows before the error of a streamed body in a join")
			}
		} else if failed != "" {
			count("error of a body that the join does not compute")
		}
	}
	if len(b.items) > 2 {
		count("join of three items or more")
	}
	how := b.how()
	for _, of := range []string{"merged", "held", "streamed"} {
		if strings.Contains(how, of) && len(o.Rows) > 0 {
			count("rows of a join with a body that is " + of)
		}
	}
	if o.Err != "" {
		if !slices.ContainsFunc(b.bodies, func(r *joinedRows) bool { return outcomes[r].err == o.Err }) {
			count("error of the join of a body")
		}
		return nil
	}
	if m.Empty || m.Unsure {
		count("join of a body that reads nothing")
		return nil
	}
	if m.aggregated() {
		count("groups of a join of a body")
		return nil
	}
	if m.limit > 0 && int64(len(o.Rows)) == m.limit {
		count("LIMIT on a join of a body")
	}
	if m.Order != "" {
		count("join of a body in " + m.Order + " order")
	}
	for i, it := range b.items[1:] {
		if m.loops[i].Left && (m.limit < 0 || m.Order == "sorted") {
			n, err := m.unmatched(i + 1)
			if err != nil {
				return err
			}
			if n > 0 {
				of := "a body that is " + it.how()
				if it.body == nil {
					of = "a table after a body"
				}
				count("unmatched rows of a left join of " + of)
			}
		}
		if it.rows == nil {
			continue
		}
		if len(m.loops[i].access.Pins) > 1 {
			count("held rows that several columns find")
		}
		if len(m.loops[i].access.Pins) == 0 {
			count("held body of one row without a condition that finds it")
		}
		if it.rows.form() == "a window function" && len(o.Rows) > 0 {
			count("numbered rows joined to a table")
		}
	}
	return nil
}

// Early reports whether the join fails as soon as it runs, before a row of a table or a body is read.
func (b *BodyJoinModel) Early() bool {
	choices, err := b.choices()
	if err != nil || len(choices) == 0 {
		return false
	}
	m, err := b.plan(choices[0])
	return err == nil && m.Failed != ""
}

// CanFail reports whether the evaluation error e, as [EvaluationOf] reads it, is one that the select s can give where SQLite
// gives another value: s, or a body in it, has the operator of e at the offset. Where that select reads one table and no body,
// and the operator reads its rows, SQLite must show the [Quirk] of e for a row of the table.
func CanFail(s *stmt.Select, e *expr.Error, args []any, query JoinQuery) (bool, error) {
	var roots []stmt.Expression
	for _, site := range expressionSites(s, func(stmt.Expression) bool { return true }) {
		roots = append(roots, site.root)
	}
	for _, c := range Leaves(slices.Concat(s.On(), s.Where)) {
		roots = append(append(roots, c.Tested.Expression), sidesOf(c)...)
	}
	for _, root := range roots {
		for _, n := range Operators(root) {
			if n.Span.Start != e.Span.Start || n.Kind != e.Op && (n.Kind != stmt.ExprNegate || e.Op != stmt.ExprSubtract) {
				continue
			}
			quirk, bound := Quirk(n, e.Kind, args)
			if quirk == "0" {
				continue
			}
			if len(s.Joins) > 0 || s.Body != nil || !s.HasTable() || n.HasAggregate() {
				return true, nil
			}
			from := Quote(s.Table.Value)
			if s.Alias.Raw != "" {
				from += " as " + Quote(s.Alias.Value)
			}
			rows, err := query("select 1 from "+from+" where "+quirk+" limit 1", bound)
			if err != nil || len(rows) > 0 {
				return err == nil, err
			}
		}
	}
	for _, b := range s.Bodies() {
		if b == nil {
			continue
		}
		for _, in := range append([]*stmt.Select{b.Select}, armsOf(b)...) {
			if ok, err := CanFail(in, e, args, query); ok || err != nil {
				return ok, err
			}
		}
	}
	return false, nil
}

// armsOf the body, after its first select.
func armsOf(b *stmt.Body) []*stmt.Select {
	var all []*stmt.Select
	for _, a := range b.Arms {
		all = append(all, a.Select)
	}
	return all
}
