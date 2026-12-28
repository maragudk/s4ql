package stmt

import "slices"

// Merge gives one select with the rows of s, whose rows come from the select body, with the
// conditions of body before those of s and the values of body where s names them. Each of the two
// has its whole select list in Results, without a *, so no term of its ORDER BY has a Position, and no
// alias is left in the GROUP BY of s, as [Select.ResolveGroups] says. names are those by which s knows the result
// columns of body, by their position. Every name in s must be one of them, and body must be plain: a
// FROM, a WHERE, and values that each have a column, but for those that s names only alone in its
// select list.
//
// The conditions of ON of the inner joins in body come after those of its WHERE in that of the merged
// select, whose joins then have an empty On. The names of the result columns are lost. The last hidden result columns are not of s: they only
// sort the rows.
//
// SQLite computes a window function over a select of its own, which has the rows of body and, as its result
// columns, each column of body that s names outside of an aggregate and a window. So it computes every one of
// them for every row, also one that an operator of s, such as coalesce, would leave out for a row, or that a
// LIMIT drops. It computes the windows of s with different terms in selects within each other, as [Select.windows]
// says, so that the terms of each but the innermost are result columns of the next select too.
// [Select.Carried] of the merged select has those that body computes.
func (s *Select) Merge(body *Select, names []string) (merged *Select, hidden int) {
	return s.merge(body, names, "", 0)
}

// MergeItem is [Select.Merge] for a select that joins its body, the item of the number of its FROM, from 0, to
// others. Every name in s has the name of its item as its Qualifier, which no two items share, and body reads one table and
// no body. The merged select reads that table under the name of the item. Its conditions come before those of the
// WHERE of s, or, for the right table of a left join, before those of its ON.
func (s *Select) MergeItem(item int, body *Select, names []string) (merged *Select, hidden int) {
	as := s.itemName(item)
	return s.merge(body.Renamed(func(n Name) Name {
		n.Qualifier = as.Value
		return n
	}), names, as.Value, item)
}

// itemName is the name by which the select knows the item of the number of its FROM, from 0: its alias, or the
// name of its table.
func (s *Select) itemName(item int) Name {
	table, alias := s.Table, s.Alias
	if item > 0 {
		table, alias = s.Joins[item-1].Table, s.Joins[item-1].Alias
	}
	if alias != (Name{}) {
		return alias
	}
	return table
}

// Renamed is the select with f of each name of a column in place of the name. The names in its subqueries are
// those of their own tables, and stay.
func (s *Select) Renamed(f func(Name) Name) *Select {
	name := func(n Name) Name {
		if n == (Name{}) {
			return n
		}
		return f(n)
	}
	var expression func(e Expression) Expression
	expression = func(e Expression) Expression {
		if e.Kind == ExprColumn {
			e.Column = name(e.Column)
		}
		e.Operands = slices.Clone(e.Operands)
		for i, o := range e.Operands {
			e.Operands[i] = expression(o)
		}
		return e
	}
	var conditions func(cs []Condition) []Condition
	conditions = func(cs []Condition) []Condition {
		cs = slices.Clone(cs)
		for i := range cs {
			c := &cs[i]
			c.Column, c.Expression = name(c.Column), expression(c.Expression)
			c.Tested.Expression, c.Value.Expression = expression(c.Tested.Expression), expression(c.Value.Expression)
			c.List = slices.Clone(c.List)
			for j := range c.List {
				c.List[j].Expression = expression(c.List[j].Expression)
			}
			c.Sides = slices.Clone(c.Sides)
			for j, side := range c.Sides {
				c.Sides[j] = conditions(side)
			}
		}
		return cs
	}
	out := *s
	out.Columns = slices.Clone(s.Columns)
	for i, n := range out.Columns {
		out.Columns[i] = name(n)
	}
	out.Results = slices.Clone(s.Results)
	for i := range out.Results {
		r := &out.Results[i]
		r.Column, r.Value.Expression = name(r.Column), expression(r.Value.Expression)
	}
	out.Joins = slices.Clone(s.Joins)
	for i := range out.Joins {
		out.Joins[i].On = conditions(out.Joins[i].On)
	}
	out.Where = conditions(s.Where)
	out.GroupBy, out.Having = slices.Clone(s.GroupBy), slices.Clone(s.Having)
	for i, e := range out.GroupBy {
		out.GroupBy[i] = expression(e)
	}
	for i, e := range out.Having {
		out.Having[i] = expression(e)
	}
	out.OrderBy = slices.Clone(s.OrderBy)
	for i := range out.OrderBy {
		c := &out.OrderBy[i]
		c.Expression = expression(c.Expression)
		if c.Result == 0 && c.Position == 0 {
			c.Name = name(c.Name)
		}
	}
	out.GroupExtremum = expression(s.GroupExtremum)
	return &out
}

// merge is [Select.Merge], or, for the name as of an item of the number, [Select.MergeItem].
func (s *Select) merge(body *Select, names []string, as string, item int) (merged *Select, hidden int) {
	m := &merge{body: body, item: asciiLower(as), columns: map[string]int{}, groups: map[string]int{}, places: make([]int, len(s.GroupBy))}
	for i, name := range names {
		if _, ok := m.columns[asciiLower(name)]; !ok {
			m.columns[asciiLower(name)] = i
		}
	}
	out := *s
	switch {
	case as == "":
		out.Table, out.Alias, out.Body, out.Qualified = body.Table, body.Alias, body.Body, body.Qualified
	case item == 0:
		out.Table, out.Alias, out.Body = body.Table, s.itemName(0), nil
	default:
		out.Joins = slices.Clone(s.Joins)
		j := &out.Joins[item-1]
		j.Table, j.Alias, j.Body = body.Table, s.itemName(item), nil
	}
	out.GroupBy, out.GroupOffsets, out.GroupResults, out.GroupReads = nil, nil, nil, nil
	out.GroupRepeated, out.GroupPlaces = nil, nil
	for i, e := range s.GroupBy {
		key := m.expression(e, true)
		at := slices.IndexFunc(out.GroupBy, key.Equal)
		if at < 0 {
			// Two names of one value group by it once.
			at = len(out.GroupBy)
			out.GroupBy = append(out.GroupBy, key)
			out.GroupOffsets = append(out.GroupOffsets, s.GroupOffsets[i])
			out.GroupResults = append(out.GroupResults, s.GroupResults[i])
			out.GroupRepeated = append(out.GroupRepeated, 0)
			place := i
			if s.GroupPlaces != nil {
				place = s.GroupPlaces[i]
			}
			out.GroupPlaces = append(out.GroupPlaces, place)
		} else {
			out.GroupRepeated[at]++
			if s.GroupResults[i] > 0 {
				out.GroupResults[at] = s.GroupResults[i]
			}
		}
		if s.GroupRepeated != nil {
			out.GroupRepeated[at] += s.GroupRepeated[i]
		}
		m.places[i] = at + 1
		if e.Kind == ExprColumn {
			m.groups[m.key(e.Column)] = at + 1
		}
	}
	out.GroupReads = make([]GroupRead, len(out.GroupBy))
	for i, e := range s.GroupBy {
		out.GroupReads[m.places[i]-1] |= m.reads(e)
	}

	out.Results = nil
	for _, r := range s.Results {
		c := ResultColumn{Value: r.Value}
		from, ok := m.from(r.Column)
		switch {
		case r.Column != (Name{}) && !ok:
			c.Column = r.Column
		case r.Column != (Name{}):
			c.Column, c.Value = from.Column, from.Value
			if e := &c.Value.Expression; e.Kind == ExprExists || e.Kind == ExprSubquery {
				e.Subquery = m.subquery(body, e.Subquery)
			} else if e.Present() {
				e.Group = m.groups[m.key(r.Column)]
			}
		case r.Value.Expression.Kind == ExprExists, r.Value.Expression.Kind == ExprSubquery:
			c.Value.Expression.Subquery = m.subquery(s, r.Value.Expression.Subquery)
		default:
			c.Value.Expression = m.expression(r.Value.Expression, false)
		}
		out.Results = append(out.Results, c)
	}

	if as == "" {
		m.conditions(s, &out)
	} else {
		m.joined(s, &out, item)
	}

	out.Having = nil
	for _, e := range s.Having {
		out.Having = append(out.Having, m.sets(s, m.expression(e, false)))
	}
	aggregated := s.GroupBy != nil || s.HasAggregate()
	out.OrderBy = nil
	// every is out with an ORDER BY of each term of s, also of two that sort alike.
	var every Select
	for _, c := range s.OrderBy {
		c.Expression = m.expression(c.Expression, false)
		if c.Group > 0 {
			c.Group = m.places[c.Group-1]
		}
		if from, ok := m.from(c.Name); ok && c.Result == 0 && !c.Expression.Present() {
			if c.Name = from.Column; c.Name == (Name{}) {
				e := from.Value.Expression
				e.Group = c.Group
				c.Result = resultWith(out.Results, e)
				switch {
				case aggregated || s.Distinct:
					c.Expression = e
				case c.Result == 0:
					out.Results = append(out.Results, ResultColumn{Value: from.Value})
					c.Result = len(out.Results)
					hidden++
				}
			}
		}
		every.OrderBy = append(every.OrderBy, c)
		key := out.sortKey(c)
		if i := slices.IndexFunc(out.OrderBy, func(o OrderColumn) bool {
			// Two calls of randomblob are two values.
			return out.sortKey(o).Equal(key) && !key.Random()
		}); i >= 0 {
			out.OrderBy[i].Repeated += 1 + c.Repeated
		} else {
			out.OrderBy = append(out.OrderBy, c)
		}
	}
	every.Results, every.Having = out.Results, out.Having
	if calls := every.Extrema(); s.GroupExtremum.Present() && calls != nil {
		out.GroupExtremum = calls[LastNew(calls)]
	}
	out.Subqueries = m.subqueries
	if s.HasWindow() && as == "" {
		out.Carried = s.carried(&out, func(Name) *merge { return m })
	}
	return &out, hidden
}

// CarryItems gives the [Select.Carried] of merged, which is s with each body of bodies merged into it by
// [Select.MergeItem], by the number of its item, with its names in names.
func (s *Select) CarryItems(merged *Select, bodies map[int]*Select, names map[int][]string) []Carried {
	if !s.HasWindow() {
		return nil
	}
	merges := map[string]*merge{}
	for item, body := range bodies {
		as := s.itemName(item)
		m := &merge{item: asciiLower(as.Value), columns: map[string]int{}, body: body.Renamed(func(n Name) Name {
			n.Qualifier = as.Value
			return n
		})}
		for i, name := range names[item] {
			if _, ok := m.columns[asciiLower(name)]; !ok {
				m.columns[asciiLower(name)] = i
			}
		}
		merges[m.item] = m
	}
	return s.carried(merged, func(n Name) *merge { return merges[asciiLower(n.Qualifier)] })
}

// conditions of the merged select out, of s and of the body in place of its table.
func (m *merge) conditions(s, out *Select) {
	body := m.body
	conditions := m.numbered(body, slices.Concat(body.Where, body.On()))
	out.Where = conditions[:len(body.Where):len(body.Where)]
	out.Joins = slices.Clone(body.Joins)
	conditions = conditions[len(body.Where):]
	for i, j := range body.Joins {
		on := conditions[:len(j.On):len(j.On)]
		if conditions = conditions[len(j.On):]; j.Left {
			out.Joins[i].On = on
			continue
		}
		// The conditions of an inner join filter as those of a WHERE do.
		out.Joins[i].On = nil
		out.Where = append(out.Where, on...)
	}
	for _, c := range m.numbered(s, s.Where) {
		out.Where = append(out.Where, m.condition(c))
	}
}

// joined is [merge.conditions] for the body that is the item of the number of the FROM of s.
func (m *merge) joined(s, out *Select, item int) {
	before := m.numbered(m.body, m.body.Where)
	on := s.On()
	conditions := m.numbered(s, slices.Concat(on, s.Where))
	for i, c := range conditions {
		conditions[i] = m.condition(c)
	}
	out.Joins, out.Where = slices.Clone(out.Joins), conditions[len(on):]
	for i, j := range s.Joins {
		out.Joins[i].On = conditions[:len(j.On):len(j.On)]
		conditions = conditions[len(j.On):]
	}
	if item > 0 && s.Joins[item-1].Left {
		out.Joins[item-1].On = slices.Concat(before, out.Joins[item-1].On)
		return
	}
	out.Where = slices.Concat(before, out.Where)
}

// carried gives the [Select.Carried] of the merged select out of s, in the order in which SQLite computes them:
// that of the select list, then of the ORDER BY, and then of the windows. A grouping term is computed for every row
// all the same. of gives the merge of the body that a name is a column of, or nil for a column of a table.
func (s *Select) carried(out *Select, of func(Name) *merge) []Carried {
	type column struct {
		of *merge
		at int
	}
	var carried []Carried
	// seen are the columns of the bodies that the walk has passed, and values what they are.
	seen, values := map[column]bool{}, []Expression(nil)
	name := func(n Name, result int) {
		m := of(n)
		if m == nil {
			return
		}
		at := m.columns[asciiLower(n.Value)]
		if seen[column{m, at}] {
			return
		}
		seen[column{m, at}] = true
		e := m.expression(Expression{Kind: ExprColumn, Column: n}, false)
		if !e.Present() {
			// The column is a constant or a subquery.
			if e = m.body.Results[at].Value.Constant(); e.Present() {
				carried = append(carried, Carried{Expression: e, Result: result, LengthOnly: true})
			}
			return
		}
		// Each body numbers its subqueries by itself, and SQLite takes no two of them for one value.
		c := Carried{Expression: e, Result: result, LengthOnly: e.Subquery == 0 && slices.ContainsFunc(values, e.Equal)}
		values = append(values, e)
		// The row has the other columns, and the grouping terms are computed anyway.
		if c.LengthOnly || e.Kind != ExprColumn && e.Group == 0 && !slices.ContainsFunc(out.GroupBy, e.Equal) {
			carried = append(carried, c)
		}
	}
	var walk func(Expression)
	walk = func(e Expression) {
		switch e.Kind {
		case ExprAggregate, ExprWindow:
			return
		case ExprColumn:
			name(e.Column, 0)
			return
		}
		for _, o := range e.Operands {
			walk(o)
		}
	}
	// alone gives the number of the result column of out from from on that has the value of n, or 0.
	alone := func(n Name, from int) int {
		m := of(n)
		if m == nil {
			return 0
		}
		if i := resultWith(out.Results[from:], m.expression(Expression{Kind: ExprColumn, Column: n}, false)); i > 0 {
			return from + i
		}
		return 0
	}
	for i, r := range s.Results {
		if r.Column != (Name{}) {
			name(r.Column, i+1)
			continue
		}
		walk(r.Value.Expression)
	}
	for _, c := range s.OrderBy {
		switch {
		case c.Group > 0:
			walk(s.GroupBy[c.Group-1])
		case c.Result == 0 && !c.Expression.Present():
			name(c.Name, alone(c.Name, len(s.Results)))
		}
		walk(c.Expression)
	}
	windows := s.windows()
	for _, w := range windows[:max(len(windows)-1, 0)] {
		for _, term := range w.Operands {
			walk(term)
		}
	}
	return carried
}

// windows of s, each in the select that SQLite computes it in, from the outermost inward: the first one of the
// list, wherever the list has it, then each other one once, in the order of the list and then of the ORDER BY. A term
// of the ORDER BY that names a result column is a copy of its window, which SQLite does not compute with the first.
func (s *Select) windows() []Expression {
	var list, windows []Expression
	for _, r := range s.Results {
		if e := r.Value.Expression; e.Kind == ExprWindow {
			list = append(list, e)
		}
	}
	first := list[:min(len(list), 1)]
	list = slices.DeleteFunc(slices.Clone(list), func(e Expression) bool { return e.Same(first[0]) })
	for _, c := range s.OrderBy {
		if c.Result > 0 {
			if e := s.Results[c.Result-1].Value.Expression; e.Kind == ExprWindow {
				list = append(list, e)
			}
		}
	}
	for _, e := range list {
		if !slices.ContainsFunc(windows, e.Same) {
			windows = append(windows, e)
		}
	}
	return slices.Concat(first, windows)
}

// sortKey is the value that the term c of the ORDER BY of s orders by.
func (s *Select) sortKey(c OrderColumn) Expression {
	n := c.Name
	switch {
	case c.Expression.Present():
		return c.Expression
	case c.Result > 0:
		if r := s.Results[c.Result-1]; r.Column == (Name{}) {
			if !r.Value.Expression.Present() {
				return Expression{Kind: ExprValue, Value: r.Value.Value, Parameter: r.Value.Parameter}
			}
			return r.Value.Expression
		} else {
			n = r.Column
		}
	}
	return Expression{Kind: ExprColumn, Column: n}
}

// resultWith gives the number, from 1, of the last of the results that is the expression e, or 0.
func resultWith(results []ResultColumn, e Expression) int {
	for i, r := range slices.Backward(results) {
		if r.Value.Expression.Present() && r.Value.Expression.Equal(e) {
			return i + 1
		}
	}
	return 0
}

// merge of a select and its body, as [Select.Merge] says.
type merge struct {
	body *Select
	// item is the name, in lower case, of the item of the FROM of the select that the body is, or "" for a body
	// alone, whose columns every name of the select is one of.
	item string
	// columns are the indexes of the result columns of body, by their names in lower case, without the
	// name of the body, which the select can write before them.
	columns map[string]int
	// groups are the numbers of the grouping terms of the merged select, by the names of the columns
	// that the select groups by, and places the same for each of its grouping terms.
	groups map[string]int
	places []int
	// subqueries of the merged select, each numbered where a value or a condition names it.
	subqueries []Select
}

// GroupRead is which columns of a body a grouping term of the select around it reads.
type GroupRead int

const (
	// GroupReadsTerms is set where the term is, or reads, a computed column of the body that is a grouping term.
	GroupReadsTerms GroupRead = 1 << iota
	// GroupReadsOthers is set where it reads any other column.
	GroupReadsOthers
)

// reads of the grouping term e, or an operand of one, of the select around the body. In a join, whose other tables it can
// read too, that is everything.
func (m *merge) reads(e Expression) GroupRead {
	if m.item != "" {
		return GroupReadsTerms | GroupReadsOthers
	}
	if e.Kind == ExprColumn {
		if name := asciiLower(e.Column.Value); m.groups[name] == 0 || m.body.Results[m.columns[name]].Column != (Name{}) {
			return GroupReadsOthers
		}
		return GroupReadsTerms
	}
	var all GroupRead
	for _, o := range e.Operands {
		all |= m.reads(o)
	}
	return all
}

// from gives the result column of the body that the name n of the select is, or false for a column of another item.
func (m *merge) from(n Name) (ResultColumn, bool) {
	if n == (Name{}) || m.item != "" && asciiLower(n.Qualifier) != m.item {
		return ResultColumn{}, false
	}
	return m.body.Results[m.columns[asciiLower(n.Value)]], true
}

// key of the name n of the select in [merge.groups].
func (m *merge) key(n Name) string {
	if m.item == "" {
		return asciiLower(n.Value)
	}
	return n.Fold()
}

// subquery of the number k of the select s: its number in the merged select, which has one of its own
// for each value and each condition.
func (m *merge) subquery(s *Select, k int) int {
	m.subqueries = append(m.subqueries, s.Subqueries[k-1])
	return len(m.subqueries)
}

// sets gives the condition e of the HAVING of the select s with the numbers of the subqueries of IN in the
// merged select.
func (m *merge) sets(s *Select, e Expression) Expression {
	if e.Kind == ExprIn && e.Subquery > 0 {
		e.Subquery = m.subquery(s, e.Subquery)
	}
	e.Operands = slices.Clone(e.Operands)
	for i, o := range e.Operands {
		e.Operands[i] = m.sets(s, o)
	}
	return e
}

// expression e of the select with the values of the body in place of its columns. key reports whether
// it is a grouping term or inside an aggregate, where nothing refers to a grouping term.
func (m *merge) expression(e Expression, key bool) Expression {
	if e.Kind == ExprColumn {
		from, ok := m.from(e.Column)
		if !ok {
			return e
		}
		if from.Column != (Name{}) {
			e.Column = from.Column
			return e
		}
		v := from.Value.Expression
		v.FromBody = true
		if !key {
			v.Group = m.groups[m.key(e.Column)]
		}
		return v
	}
	if e.Group > 0 {
		e.Group = m.places[e.Group-1]
	}
	if e.Operands != nil {
		operands := make([]Expression, len(e.Operands))
		for i, o := range e.Operands {
			operands[i] = m.expression(o, key || e.Kind == ExprAggregate)
		}
		e.Operands = operands
	}
	return e
}

// numbered conditions of the select s, with the numbers of its subqueries in the merged select, in the
// order of those in s, which is that of the text, where ON comes before WHERE.
func (m *merge) numbered(s *Select, conditions []Condition) []Condition {
	var terms []*Term
	var copied func([]Condition) []Condition
	copied = func(cs []Condition) []Condition {
		cs = slices.Clone(cs)
		for i := range cs {
			c := &cs[i]
			for _, t := range []*Term{&c.Tested, &c.Value} {
				if t.Subquery > 0 {
					terms = append(terms, t)
				}
			}
			c.Sides = slices.Clone(c.Sides)
			for j, side := range c.Sides {
				c.Sides[j] = copied(side)
			}
		}
		return cs
	}
	conditions = copied(conditions)
	slices.SortFunc(terms, func(a, b *Term) int { return a.Subquery - b.Subquery })
	for _, t := range terms {
		t.Subquery = m.subquery(s, t.Subquery)
	}
	return conditions
}

// condition c of the select with the values of the body in place of its columns.
func (m *merge) condition(c Condition) Condition {
	return c.with(func(e Expression) Expression { return m.expression(e, true) })
}

// with gives the condition with other expressions in place of its own, its columns alone among them. Its
// operands stay where the text has them, and it tests the one that the recognizer would have it test. An OR
// stays one condition, and so do its sides.
func (c Condition) with(other func(Expression) Expression) Condition {
	if c.Operator == OpOr {
		sides := make([][]Condition, len(c.Sides))
		for i, side := range c.Sides {
			for _, o := range side {
				grouped := o.Grouped
				o = o.with(other)
				o.Grouped = grouped
				sides[i] = append(sides[i], o)
			}
		}
		c.Sides = sides
		return c
	}
	operand := func(t Term) comparand {
		t = t.with(other)
		if t.Expression.Kind == ExprColumn {
			return comparand{column: true, name: t.Expression.Column, term: Term{Span: t.Span}}
		}
		return comparand{term: t}
	}
	tested := operand(Term{Expression: c.Expression})
	switch {
	case c.Column != (Name{}):
		tested = operand(Term{Expression: Expression{Kind: ExprColumn, Column: c.Column, Span: c.Column.span()}})
	case c.TestsValue():
		tested = operand(c.Tested)
	}
	switch c.Operator {
	case OpExists:
		return c
	case OpIsNull, OpIsNotNull:
		if e := tested.term.Expression; e.HasColumn() {
			// A condition tests no expression for NULL, but compares the value of such a test.
			test := Expression{Kind: ExprIsNull, Operator: c.Operator, Operands: []Expression{e}, Span: e.Span}
			return Condition{Expression: test, Operator: OpEqual, Value: Term{Value: Integer(1), Span: e.Span}}
		}
		return conditionOf(c.Operator, tested, comparand{})
	case OpIn, OpNotIn, OpLike, OpNotLike:
		out := conditionOf(c.Operator, tested, comparand{})
		if c.Value.Subquery > 0 {
			out.Value = c.Value
			return out
		}
		for _, t := range c.List {
			out.List = append(out.List, t.with(other))
		}
		return out
	}
	value := operand(c.Value)
	if c.ValueFirst {
		return conditionOf(c.Operator.Swapped(), value, tested)
	}
	return conditionOf(c.Operator, tested, value)
}

// with gives the term with another expression in place of its own. A parameter alone is a plain value.
func (t Term) with(other func(Expression) Expression) Term {
	if t.Expression = other(t.Expression); t.Span == (Span{}) {
		t.Span = t.Expression.Span
	}
	if t.Expression.Kind == ExprParameter {
		t.Parameter, t.Expression = t.Expression.Parameter, Expression{}
	}
	return t
}

// Constant gives the value or the parameter of a term that is one alone as an expression, or none.
func (t Term) Constant() Expression {
	switch {
	case t.Expression.Present() || t.Subquery > 0:
		return Expression{}
	case t.Parameter > 0:
		return Expression{Kind: ExprParameter, Parameter: t.Parameter, Span: t.Span}
	}
	return Expression{Kind: ExprValue, Value: t.Value, Spelling: t.Spelling, Span: t.Span}
}

// span of the name in the text.
func (n Name) span() Span { return Span{Start: n.Offset, End: n.Offset + len(n.Raw)} }

// WithArguments gives the select s, a subquery, with a parameter in place of each column that number gives
// the number of one for. The conditions are then those of the text with a ? there, and number gives 0 for a
// column that stays. The names of the result columns are lost with those of the list that are parameters. No
// column that is a term of the ORDER BY or the GROUP BY alone may become a parameter.
func (s *Select) WithArguments(number func(Name) int) *Select {
	var expression func(e Expression) Expression
	expression = func(e Expression) Expression {
		if e.Kind == ExprColumn {
			if n := number(e.Column); n > 0 {
				return Expression{Kind: ExprParameter, Parameter: n, Span: e.Span}
			}
			return e
		}
		e.Operands = slices.Clone(e.Operands)
		for i, o := range e.Operands {
			e.Operands[i] = expression(o)
		}
		return e
	}
	expressions := func(es []Expression) []Expression {
		es = slices.Clone(es)
		for i, e := range es {
			es[i] = expression(e)
		}
		return es
	}
	conditions := func(cs []Condition) []Condition {
		cs = slices.Clone(cs)
		for i, c := range cs {
			grouped := c.Grouped
			cs[i] = c.with(expression)
			cs[i].Grouped = grouped
		}
		return cs
	}

	out := *s
	if slices.ContainsFunc(s.Columns, func(n Name) bool { return number(n) > 0 }) {
		out.Columns, out.Results = nil, nil
		for _, n := range s.Columns {
			out.Results = append(out.Results, ResultColumn{Column: n})
		}
	}
	out.Results = slices.Clone(out.Results)
	for i, r := range out.Results {
		switch {
		case r.Star:
		case r.Column == (Name{}):
			out.Results[i].Value = r.Value.with(expression)
		case number(r.Column) > 0:
			out.Results[i] = ResultColumn{Alias: r.Alias, Text: r.Column.Value, Value: Term{Parameter: number(r.Column), Span: r.Column.span()}}
		}
	}
	out.Where = conditions(s.Where)
	out.Joins = slices.Clone(s.Joins)
	for i, j := range s.Joins {
		out.Joins[i].On = conditions(j.On)
	}
	out.GroupBy, out.Having = expressions(s.GroupBy), expressions(s.Having)
	out.GroupExtremum = expression(s.GroupExtremum)
	out.OrderBy = slices.Clone(s.OrderBy)
	for i, c := range s.OrderBy {
		out.OrderBy[i].Expression = expression(c.Expression)
	}
	return &out
}

// Extrema gives the calls of min and max of s in the order in which SQLite looks at them, each as often as it does: those
// of the select list, of the ORDER BY, also through the number or the alias of a result column, and of the HAVING.
// The last that is no earlier one by [Expression.Same] decides on the row that stands for a group.
func (s *Select) Extrema() []Expression {
	var calls []Expression
	var walk func(Expression)
	walk = func(e Expression) {
		if e.Kind == ExprAggregate {
			if e.Aggregate == AggMin || e.Aggregate == AggMax {
				calls = append(calls, e)
			}
			return
		}
		operands := e.Operands
		if e.Kind == ExprLike {
			// The pattern comes before the operand that LIKE tests.
			operands = slices.Concat(operands[1:2], operands[:1], operands[2:])
		}
		for _, o := range operands {
			walk(o)
		}
	}
	for _, r := range s.Results {
		walk(r.Value.Expression)
	}
	for _, c := range s.OrderBy {
		walk(s.sortKey(c))
	}
	for _, e := range s.Having {
		walk(e)
	}
	return calls
}

// LastNew gives the index of the last of the expressions that is no earlier one by [Expression.Same], or -1 for none.
func LastNew(expressions []Expression) int {
	for i, e := range slices.Backward(expressions) {
		if !slices.ContainsFunc(expressions[:i], e.Same) {
			return i
		}
	}
	return -1
}
