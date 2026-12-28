package engine

import (
	"context"
	"iter"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// A common table expression or a subquery in FROM as an item of a join. The level of the join has a [bodyRead] for each
// item, and the levels of its bodies in it, and is checked as [buildBodies] says. Then each body runs in one of three ways,
// which the text and the columns of the tables decide:
//
//   - A plain body is merged into the join, as [Body.mergesInto] says: the join reads its table under the name
//     of the body, and finds the rows by the keys and the indexes of the table, as the join does that one would write by hand.
//   - Any other body that is the first item is streamed, as the body of a select alone is. The loops of the join take
//     its rows as they come, in its own order.
//   - Any other body after the first is computed once, before the first row of the join, and held: a [heldBody].
//     Its rows are found by the values of the columns that the conditions of the join compare with = to those of
//     an item before it or to a constant, and come in the order in which the body gave them.
//
// A common table expression that a statement with such a join reads in several places is held too, where it is not merged,
// so that it is computed once whichever of them reads it. The held rows are under the budget of the statement.

// itemsOf the select s, which joins a body: the plan of each body, or nil for a table.
func itemsOf(s *stmt.Select) []*Body {
	bodies := s.Bodies()
	items := make([]*Body, len(bodies))
	for i, of := range bodies {
		if of == nil {
			continue
		}
		items[i] = planBody(of)
		items[i].weigh(of)
		items[i].Merged = items[i].mergesInto(s, i)
	}
	return items
}

// itemName is the name by which the select s knows the item of the number of its FROM, from 0, folded.
func itemName(s *stmt.Select, item int) string {
	table, alias := s.Table, s.Alias
	if item > 0 {
		table, alias = s.Joins[item-1].Table, s.Joins[item-1].Alias
	}
	if alias != (stmt.Name{}) {
		return fold(alias.Value)
	}
	return fold(table.Value)
}

// mergesInto reports whether the join of the select s can hold the body, which is the item of the number: it reads one
// table, [Body.merges] lets s hold it, and
//
//   - no two items of s have one name, by which the merged select could not name every column,
//   - no ON names a value that the body computes, which would find no rows by a key, and the body does not
//     compute one with randomblob, which would be another in each row of the join, and
//   - on the right of a left join, the body only shows columns, which are NULL in a row without a match as those of the
//     table are, and has no subquery, since its conditions go into the ON.
func (b *Body) mergesInto(s *stmt.Select, item int) bool {
	of := s.Bodies()[item]
	for q := b.Query; ; q = q.Body.Query {
		if q.Joins > 0 {
			return false
		}
		if q.Body == nil {
			break
		}
		if !q.Body.Merged {
			return false
		}
	}
	names := map[string]bool{}
	for i := range len(s.Joins) + 1 {
		name := itemName(s, i)
		if name != "" && names[name] {
			return false
		}
		names[name] = true
	}
	if !b.merges(s, item) || !b.fits(s) {
		return false
	}
	computed, random, sure := b.computed(of)
	if random || !sure {
		return false
	}
	if item > 0 && s.Joins[item-1].Left && (len(computed) > 0 || b.subqueries()) {
		return false
	}
	var named func(e stmt.Expression) bool
	named = func(e stmt.Expression) bool {
		return oneOf(e.Column, itemName(s, item), computed) || slices.ContainsFunc(e.Operands, named)
	}
	return !slices.ContainsFunc(leavesOf(s.On()), func(c stmt.Condition) bool {
		return oneOf(c.Column, itemName(s, item), computed) || named(c.Expression) || named(c.Tested.Expression) || named(c.Value.Expression) ||
			slices.ContainsFunc(c.List, func(t stmt.Term) bool { return named(t.Expression) })
	})
}

// subqueries reports whether the body, or one that is merged into it, has a subquery.
func (b *Body) subqueries() bool {
	return len(b.of.Select.Subqueries) > 0 || b.Query.Body != nil && b.Query.Body.subqueries()
}

// computed gives the names of the result columns of the body of that are no column of its table, and whether one of
// them is random. sure is whether those are all of them, whatever the table.
func (b *Body) computed(of *stmt.Body) (names map[string]bool, random, sure bool) {
	names = map[string]bool{}
	var within map[string]bool
	if in := b.Query.Body; in != nil {
		if within, random, sure = in.computed(in.of); !sure {
			return nil, false, false
		}
	}
	star := false
	for i, r := range listOf(of.Select) {
		if r.Star {
			star = true
			for name := range within {
				names[name] = true
			}
			continue
		}
		random = random || r.Value.Expression.Random()
		if r.Column != (stmt.Name{}) && !oneOf(r.Column, itemName(of.Select, 0), within) {
			continue
		}
		name := r.Alias.Value
		switch {
		case i < len(of.Columns):
			name = of.Columns[i].Value
		case r.Alias == (stmt.Name{}):
			name = r.Text + r.Column.Value
		}
		if f := fold(name); f == "true" || f == "false" {
			// Its name is that of its number, as [bodyTable] says.
			return nil, false, false
		}
		names[fold(name)] = true
	}
	return names, random, !star || of.Columns == nil || len(names) == 0
}

// computes reports whether the select s, or a body in it, computes a value, which can fail, or can be another each time that it is
// computed.
func computes(s *stmt.Select) bool {
	within := func(b *stmt.Body) bool {
		return b != nil && (computes(b.Select) || slices.ContainsFunc(b.Arms, func(a stmt.Arm) bool { return computes(a.Select) }))
	}
	if len(s.Subqueries) > 0 || slices.ContainsFunc(s.Bodies(), within) || slices.ContainsFunc(s.Results, func(r stmt.ResultColumn) bool { return !r.Star && r.Column == (stmt.Name{}) }) ||
		s.Having != nil || slices.ContainsFunc(s.GroupBy, func(e stmt.Expression) bool { return e.Kind != stmt.ExprColumn }) ||
		slices.ContainsFunc(s.OrderBy, func(c stmt.OrderColumn) bool { return c.Expression.Present() }) {
		return true
	}
	computed := func(t stmt.Term) bool { return t.Expression.Present() && t.Expression.Kind != stmt.ExprColumn }
	return slices.ContainsFunc(leavesOf(slices.Concat(s.Where, s.On())), func(c stmt.Condition) bool {
		return c.Expression.Present() || computed(c.Tested) || computed(c.Value) || slices.ContainsFunc(c.List, computed) ||
			c.Operator == stmt.OpLike || c.Operator == stmt.OpNotLike
	})
}

// held reports whether the rows of the level, a body, are held for several places that read it.
func (l *level) held() bool { return l.of != nil && l.of.Shared }

// width is the number of the columns of the item.
func (r *bodyRead) width() int {
	if r.from != nil {
		return len(r.from.GetColumns())
	}
	return len(r.table.GetColumns())
}

// bodyOf gives the level of the body that the column at the position of the table of the level comes from, with its
// position there, or nil for a column of a table.
func (l *level) bodyOf(position int) (*level, int) {
	if l.items == nil {
		if l.in == nil {
			return nil, 0
		}
		return l.in[0], position
	}
	for i := range l.items {
		width := l.items[i].width()
		if position < width {
			at := slices.IndexFunc(l.in, func(in *level) bool { return in.item == i })
			if at < 0 {
				return nil, 0
			}
			return l.in[at], position
		}
		position -= width
	}
	return nil, 0
}

// combine what tells the rows of the items of the level apart, and the types of their columns, once each body is
// described.
func (l *level) combine() {
	if l.items == nil {
		return
	}
	l.within, l.unkeyed, l.alike, l.armed, l.turned, l.keys = nil, false, false, false, false, nil
	for i := range l.items {
		it := &l.items[i]
		if it.from != nil {
			l.within = append(l.within, it.within...)
		} else {
			for _, c := range it.table.GetColumns() {
				l.within = append(l.within, typesOfClass(columnClass(c.GetType())))
			}
		}
		l.armed, l.turned = l.armed || it.armed || i > 0 && it.alike, l.turned || it.turned || l.alike && it.alike
		l.alike = l.alike || it.alike
		l.unkeyed = l.unkeyed || it.unkeyed
	}
}

// passes gives [bodyRead.armed] and [bodyRead.turned] of the rows that the level gives. Groups stand in no order of the join, and the
// rows of a DISTINCT in that in which the first of each came.
func (l *level) passes() (armed, turned bool) {
	s := l.query.Select
	if s.HasAggregate() || s.GroupBy != nil || l.union() != nil || s.Distinct && l.bugs.distinctOrders {
		return false, false
	}
	return l.armed, l.turned
}

// union gives the first arm of a compound that stands after a UNION, or nil.
func (l *level) union() *stmt.Arm {
	if !l.compound() {
		return nil
	}
	arms := l.query.Select.Body.Arms
	if i := slices.IndexFunc(arms, func(a stmt.Arm) bool { return a.Union }); i >= 0 {
		return &arms[i]
	}
	return nil
}

// oneOrder refuses what shows the order of the rows of a join with a UNION ALL. SQLite can write such a join once for each
// arm of the UNION ALL, and then gives the rows of one arm after those of the one before. The level runs one loop within
// the other, so where the UNION ALL is no first item, its rows can come in an order that no path of SQLite's has. The
// order shows in two ways:
//
//   - A LIMIT and a row_number have an order that names what tells the rows apart, but for those that a UNION ALL gives
//     twice. Such rows can differ in the sign of a zero. Those of one item of a join come in one order, since they share
//     the rows of the others. Those of two items do not, and neither do those of a body that left the others out.
//   - A DISTINCT, a GROUP BY, an aggregate, and a UNION take the first of equal rows, or add their reals up. SQLite does
//     not write the join so where one of them reads it, but does in a body that it runs before them. Every item beside
//     that body then comes in its order too.
//
// A sum of integers over such a body is the same in both orders, but can overflow in one alone. It runs, and fails where
// any order of its rows overflows.
func (l *level) oneOrder() error {
	if !l.armed || l.bugs.unionsJoined {
		return nil
	}
	// ties are the columns in which two rows that tie can differ, and within is whether the order comes out of a body.
	var ties []int
	within, at := false, 0
	mark := func(of *bodyRead) {
		within = within || of.armed
		for range of.width() {
			if of.alike && (l.turned || of.armed) && l.signedAt(at) {
				ties = append(ties, at)
			}
			at++
		}
	}
	if l.items == nil {
		mark(&l.bodyRead)
	}
	for i := range l.items {
		mark(&l.items[i])
	}
	refuse := func(offset int, what string) error {
		return &stmt.NotSupportedError{Offset: offset, What: what + " over a join of a UNION ALL whose order shows"}
	}
	s := l.query.Select
	a, _ := l.query.aggregate()
	if ties != nil && l.shows(ties) {
		if l.list != nil {
			for _, w := range l.list.windows {
				if w.expression.Window.Function == stmt.WindowRowNumber {
					return refuse(w.expression.Span.Start, "row_number")
				}
			}
		}
		if s.Limited() && !s.Distinct && a == nil {
			return refuse(s.Limit.Span.Start, "LIMIT")
		}
	}
	if !within {
		return nil
	}
	if arm := l.union(); arm != nil && l.shows(nil) {
		return refuse(arm.Offset, "UNION")
	}
	if s.Distinct && l.shows(nil) {
		return refuse(l.query.Root.(*Project).DistinctAt, "DISTINCT")
	}
	if a == nil {
		return nil
	}
	for i, e := range a.GroupBy {
		// Beside a window function, the row that stands for a group computes the columns of a body.
		if l.computesGroups() && e.Kind != stmt.ExprColumn || l.showsZero(e, nil) {
			return refuse(a.GroupOffsets[i], "GROUP BY")
		}
	}
	for _, e := range aggregateCalls(s) {
		switch e.Aggregate {
		case stmt.AggMin, stmt.AggMax:
			if l.showsZero(e.Operands[0], nil) {
				return refuse(e.Span.Start, "aggregate")
			}
		case stmt.AggSum, stmt.AggAvg:
			if l.hasReal(e.Operands[0]) {
				return refuse(e.Span.Start, "aggregate")
			}
			l.anyOrder = !l.bugs.sumsOneOrder
		}
	}
	return nil
}

// ordering gives the aggregate a of the level with what [level.oneOrder] says of its sums of integers.
func (l *level) ordering(a *aggregate) *aggregate {
	a.anyOrder = l != nil && l.anyOrder
	return a
}

// shows reports whether a result column of the level can show either zero, by the columns of among alone, or by any if
// among is nil.
func (l *level) shows(among []int) bool {
	column := func(at int) bool { return l.signedAt(at) && (among == nil || slices.Contains(among, at)) }
	of := columnPositions(l.table)
	named := func(n stmt.Name) bool {
		at, ok := of[n.Fold()]
		return ok && column(at)
	}
	s := l.query.Select
	all := l.list == nil || s.Results == nil && s.Columns == nil
	for at, c := range l.table.GetColumns() {
		table, _, _ := strings.Cut(c.GetName(), "\x00")
		if column(at) && (all || slices.ContainsFunc(s.Results, func(r stmt.ResultColumn) bool {
			return r.Star && (r.StarTable.Raw == "" || fold(table) == r.StarTable.Fold())
		})) {
			return true
		}
	}
	return slices.ContainsFunc(s.Columns, named) || slices.ContainsFunc(s.Results, func(r stmt.ResultColumn) bool {
		if e := r.Value.Expression; e.Present() {
			return e.Kind != stmt.ExprWindow && l.showsZero(e, among)
		}
		return named(r.Column)
	})
}

// showsZero reports whether the value of e can be either zero, as shows does for a result column.
func (l *level) showsZero(e stmt.Expression, among []int) bool {
	of := columnPositions(l.table)
	var names func(e stmt.Expression) bool
	names = func(e stmt.Expression) bool {
		at, ok := of[e.Column.Fold()]
		// A subquery can give a column of the level.
		return e.Kind == stmt.ExprSubquery || e.Kind == stmt.ExprColumn && ok && slices.Contains(among, at) || slices.ContainsFunc(e.Operands, names)
	}
	return l.hasReal(e) && l.signed(e) && (among == nil || names(e)) || l.bugs.unionsJoinedUnsigned
}

// signedAt reports whether the column at the position can be either zero.
func (l *level) signedAt(position int) bool {
	if l.bugs.unionsJoinedUnsigned {
		return true
	}
	if in, _ := l.bodyOf(position); in == nil {
		return l.table.GetColumns()[position].GetType() == s4qlpb.Type_TYPE_REAL
	}
	return l.within[position]&reals != 0 && l.computes(position)
}

// hasReal reports whether a part of e that its value comes from can be a real.
func (l *level) hasReal(e stmt.Expression) bool {
	if e.Chooses() {
		return slices.ContainsFunc(e.Choices(), func(i int) bool { return l.hasReal(e.Operands[i]) })
	}
	switch e.Kind {
	case stmt.ExprColumn:
		at, ok := columnPositions(l.table)[e.Column.Fold()]
		if !ok {
			return true
		}
		if in, _ := l.bodyOf(at); in == nil {
			return l.table.GetColumns()[at].GetType() == s4qlpb.Type_TYPE_REAL
		}
		return l.within[at]&reals != 0
	case stmt.ExprValue:
		_, real := e.Value.(stmt.Real)
		return real
	case stmt.ExprParameter, stmt.ExprSubquery:
		return true
	case stmt.ExprCall:
		switch e.Function {
		case stmt.FuncCastReal, stmt.FuncJSONValue, stmt.FuncRound, stmt.FuncJulianday:
			return true
		}
	}
	return slices.ContainsFunc(e.Operands, l.hasReal)
}

// totalJoin refuses the limit of a level that joins a body which does not show what tells its rows apart.
func (l *level) totalJoin(limit *Limit) error {
	if limit == nil || l.bugs.bodyTiesTaken {
		return nil
	}
	return &stmt.NotSupportedError{Offset: limit.Offset, What: "LIMIT on a join of a CTE or a subquery in FROM whose rows can tie in the ORDER BY"}
}

// itemNames of the items of the table t of a join, with a NUL between them.
func itemNames(t *s4qlpb.CreateTable, items []bodyRead) string {
	var names []string
	at := 0
	for i := range items {
		name, _, _ := strings.Cut(t.GetColumns()[at].GetName(), "\x00")
		names = append(names, name)
		at += items[i].width()
	}
	return strings.Join(names, "\x00")
}

// ambiguousStar is the error of a star that gives the column of a name that several items of the level have. SQLite writes such a
// column with the schema of its item, which is * for a body, so it tells a table and a body of one name apart, which no
// name in the statement can. The engine refuses those.
func (l *level) ambiguousStar(column stmt.Name) error {
	schema := "main"
	if l != nil && l.items != nil {
		tables, bodies := false, false
		for i, name := range strings.Split(itemNames(l.table, l.items), "\x00") {
			if fold(name) == fold(column.Qualifier) {
				body := l.items[i].from != nil
				tables, bodies = tables || !body, bodies || body
			}
		}
		if tables && bodies {
			return &stmt.NotSupportedError{Offset: column.Offset,
				What: "* over a table and a CTE or a subquery in FROM that are both named " + identifier(column.Qualifier)}
		}
		if bodies {
			schema = "*"
		}
	}
	return ambiguity(schema+"."+column.Qualifier+"."+column.Value, column.Offset)
}

// ofItems is the select s of the level, a join, in which every column has the name of its item before it, and every item
// a name.
func (l *level) ofItems(s *stmt.Select) *stmt.Select {
	of := columnPositions(l.table)
	s = s.Renamed(func(n stmt.Name) stmt.Name {
		at, ok := of[n.Fold()]
		if !ok {
			return n
		}
		table, name, _ := strings.Cut(l.table.GetColumns()[at].GetName(), "\x00")
		return stmt.Name{Qualifier: table, Value: name, Raw: identifier(name), Offset: n.Offset}
	})
	for i, name := range strings.Split(itemNames(l.table, l.items), "\x00") {
		// A subquery without an alias has the name of its table in the merged select.
		if as := (stmt.Name{Value: name, Raw: identifier(name)}); itemName(s, i) != "" {
			continue
		} else if i == 0 {
			s.Alias = as
		} else {
			s.Joins[i-1].Alias = as
		}
	}
	return s
}

// listing is a select of the results alone from the FROM of the level, whose joins have no conditions.
func (l *level) listing(results []stmt.ResultColumn) *stmt.Select {
	from := l.query.Select
	s := &stmt.Select{Table: from.Table, Alias: from.Alias, Body: from.Body, Joins: slices.Clone(from.Joins), Results: results, Subqueries: from.Subqueries}
	for i := range s.Joins {
		s.Joins[i].On = nil
	}
	return s
}

// mergeItems gives the level with the bodies that its join holds merged into it, where in are the segments of the
// levels in it.
func (l *level) mergeItems(in []*level, bugs bugs) *level {
	merged := func(l *level) bool { return false }
	if items := l.query.Items; items != nil {
		merged = func(in *level) bool { return items[in.item].Merged }
	}
	if !slices.ContainsFunc(in, merged) {
		l.in = in
		return l
	}
	s := l.ofItems(l.expanded(bugs.nameBugs))
	names := strings.Split(itemNames(l.table, l.items), "\x00")
	out := &level{items: slices.Clone(l.items), bugs: l.bugs, item: l.item, of: l.of, inside: l.inside, around: l.around, last: l.last}
	out.within, out.unkeyed, out.alike, out.keys, out.sorted = l.within, l.unkeyed, l.alike, l.keys, l.sorted
	out.armed, out.turned, out.anyOrder, out.groups = l.armed, l.turned, l.anyOrder, l.groups
	// alone has the call that decides on the row that stands for a group, and nothing else.
	alone := l.ofItems(l.listing([]stmt.ResultColumn{{Value: stmt.Term{Expression: l.stands}}}))
	before, values, columns := s, map[int]*stmt.Select{}, map[int][]string{}
	for _, inner := range slices.Backward(in) {
		if !merged(inner) {
			out.in = slices.Insert(out.in, 0, inner)
			continue
		}
		body := inner.expanded(bugs.nameBugs)
		var shown []string
		for _, c := range l.items[inner.item].from.GetColumns() {
			shown = append(shown, c.GetName())
		}
		var hidden int
		values[inner.item], columns[inner.item] = body, shown
		on := 0
		if inner.item > 0 {
			on = len(s.Joins[inner.item-1].On)
		}
		s, hidden = s.MergeItem(inner.item, body, shown)
		alone, _ = alone.MergeItem(inner.item, body, shown)
		out.hidden += hidden
		if n := inner.item; bugs.joinedAcross && n > 0 && s.Joins[n-1].Left {
			s = across(s, n, len(s.Joins[n-1].On)-on)
		}
		out.items[inner.item] = bodyRead{table: inner.table}
	}
	if s.Carried = before.CarryItems(s, values, columns); bugs.carriedItemsLost {
		s.Carried = nil
	}
	if l.stands.Present() {
		s.GroupExtremum = alone.Results[0].Value.Expression
	}
	out.query = queryOf(s)
	out.query.Joins, out.query.Subqueries, out.query.Select = len(s.Joins), subqueriesOf(s.Subqueries), s
	out.query.Items = slices.Clone(l.query.Items)
	for _, inner := range in {
		if merged(inner) {
			out.query.Items[inner.item] = nil
		}
	}
	table := s4qlpb.CreateTable_builder{Table: new(l.table.GetTable())}
	for i := range out.items {
		t := out.items[i].table
		if out.items[i].from != nil {
			t = out.items[i].from
		}
		for _, c := range t.GetColumns() {
			table.Columns = append(table.Columns, s4qlpb.Column_builder{Name: new(names[i] + "\x00" + displayName(c.GetName())), Type: new(c.GetType()), Nullable: new(c.GetNullable())}.Build())
		}
	}
	out.table = table.Build()
	return out
}

// heldBody holds the rows of a body, which it computes once, when the first of them is asked for or before the rows of
// the join that reads it.
type heldBody struct {
	*lazy
	table *core.RowTable
	// shared is whether several places of the statement read it.
	shared bool
	// finished is set once the body is computed.
	finished bool
	// number is the position of the row_number of the body for the planted bug joinedWindowLate, and stale whether it is
	// computed from the other state of joinedTwoStates.
	number int
	stale  bool
}

// hold the rows of the level in, which body gives, or those that another place that reads it holds.
func (b build) hold(in *level, body *lazy) *heldBody {
	h := &heldBody{lazy: body, shared: in.held(), number: -1}
	if body.how.bugs.joinedWindowLate {
		h.number = in.numbered()
	}
	if !h.shared {
		return h
	}
	before := b.held[in.of]
	if bugs := body.how.bugs; before != nil && (bugs.joinedTwice || bugs.joinedTwoStates) {
		h.stale = bugs.joinedTwoStates
		return h
	}
	if before == nil {
		b.held[in.of] = h
	}
	return b.held[in.of]
}

// fill computes the body, if it is not computed.
func (h *heldBody) fill(ctx context.Context) error {
	if h.finished {
		return nil
	}
	h.finished = true
	e := h.how.e
	if e == nil || e.newRowTable == nil {
		return internalError("missing row table")
	}
	var err error
	usage := h.how.usage
	if h.how.bugs.joinedUncharged {
		usage = &core.SpoolUsage{}
	}
	if h.table, err = e.newRowTable(usage, e.sortBuffer); err != nil {
		return fromCore(err)
	}
	if h.how.sets != nil {
		*h.how.sets = append(*h.how.sets, h)
	}
	var last []*s4qlpb.Value
	for row, err := range h.rows(ctx) {
		if err != nil {
			return err
		}
		if h.stale {
			// The planted bug.
			if last, row = row, last; row == nil {
				continue
			}
		}
		if err := h.table.Put(ctx, row); err != nil {
			return fromCore(err)
		}
	}
	return nil
}

// begin a scan that needs no row, or nil for a statement without one: it computes the bodies that several places read, as
// SQLite does.
func (s *scan) begin(ctx context.Context) error {
	switch {
	case s == nil:
	case s.join != nil:
		return s.join.loops()[0].fill(ctx, false)
	case s.held != nil && s.held.shared:
		return s.held.fill(ctx)
	}
	return nil
}

// close the rows, which nothing reads after that.
func (h *heldBody) close(ctx context.Context) error { return h.table.Close(ctx) }

// find gives the rows of the scan s that have the values of its access in the columns of its lookup, or every row
// without one.
func (h *heldBody) find(ctx context.Context, s *scan) iter.Seq2[[]*s4qlpb.Value, error] {
	return func(yield func([]*s4qlpb.Value, error) bool) {
		err := h.fill(ctx)
		if err == nil && s.found == nil {
			s.found, err = h.table.Reader(ctx, s.by)
			err = fromCore(err)
		}
		if err != nil {
			yield(nil, err)
			return
		}
		if h.planted() {
			h.misfound(ctx, s)(yield)
			return
		}
		for row, err := range s.found.Rows(ctx, s.access.equal) {
			if err == nil {
				err = ctx.Err()
			}
			if err != nil {
				yield(nil, fromCore(err))
				return
			}
			if !yield(row, nil) {
				return
			}
		}
	}
}
