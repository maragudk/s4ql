package engine

import (
	"context"
	"maps"
	"slices"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// tying is what is the same in any two rows that a statement returns and that tie in its ORDER BY. It starts at the columns of the
// ORDER BY and those that a condition pins, and grows, until nothing more follows, by three steps. Take any two rows that tie:
//
//   - They have equal values in a unique set of a table, or in what tells the rows of a body apart, as the number of a row_number() and
//     its partition do. Then they come from one row of it, or from none in a left join, and are equal in all its columns. A set with a
//     column that takes NULL counts only where a condition of WHERE or of an inner join lets no NULL of it pass.
//   - They are equal in x, and x = y stands alone or under AND in WHERE or in the ON of an inner join. Each row passes that, so
//     each has in y the value that it has in x, and the two are equal in y. Neither is NULL there.
//   - They come from the same rows of every table before the right one of a left join, whose ON has x = y with y of that table and x
//     before it, or a value for x. The rows of the right table that match are the same for both, since the ON reads nothing else.
//     Either there are none, and both have NULL in y, or each is one of them, and has x there.
//
// Equal is what = says, so 0.0 and -0.0 are equal. The rows that tie can differ in them alone, and [openTies] has those.
type tying struct {
	b      build
	table  *s4qlpb.CreateTable
	orders func(position int) bool
	equal  map[int]bool
	// present are the columns that hold no NULL in a row that comes from their table.
	present map[int]bool
	items   []tyingItem
	// random is whether two equal rows of the bodies can give the select other random values, as [build.draws] says.
	random bool
}

// tyingItem is a table or a body that a select reads, whose columns are those at the positions from up to to.
type tyingItem struct {
	from, to int
	keys     rowKeys
	body     *bodyRead
	// left is whether it is the right of a left join, and random whether the ON of that join gives equal rows other random values.
	left, random bool
	// told is whether two rows that tie have one row of it, and needs the unique indexes that say so.
	told  bool
	needs []string
}

// tying of the rows of the scan s that pass the conditions, where orders reports whether the ORDER BY has the column at a position.
func (b build) tying(ctx context.Context, s *scan, conditions []condition, orders func(position int) bool) (*tying, error) {
	t := &tying{b: b, table: s.table, orders: orders, equal: map[int]bool{}, present: map[int]bool{}}
	at := 0
	add := func(width int) *tyingItem {
		t.items = append(t.items, tyingItem{from: at, to: at + width})
		at += width
		return &t.items[len(t.items)-1]
	}
	switch {
	case s.streams:
		add(len(s.table.GetColumns())).body = &b.level.bodyRead
	case b.joinsBodies(s):
		for i := range b.level.items {
			it := &b.level.items[i]
			if it.from != nil {
				add(it.width()).body = it
				continue
			}
			keys, err := keysOfTables(ctx, b.r, b.how.bugs, it.table)
			if err != nil {
				return nil, err
			}
			add(it.width()).keys = keys
		}
	default:
		keys, err := b.keysOf(ctx, s)
		if err != nil {
			return nil, err
		}
		for _, k := range keys {
			add(k.to - k.from).keys = rowKeys{k}.moved(-k.from)
		}
	}
	for i, l := range s.join.loops() {
		t.items[i+1].left, t.items[i+1].random = l.leftJoin, l.leftJoin && b.drawsOn(i+1)
	}
	t.random = b.draws()
	for position := range s.table.GetColumns() {
		t.equal[position] = orders(position) || b.pins.has(position)
		t.present[position] = b.pins.has(position)
	}
	maps.Copy(t.present, b.withoutNull(conditions))
	for t.grow(conditions) {
	}
	return t, nil
}

// withoutNull gives the columns that have no NULL in a row that passes the conditions. A row passes an OR by one side, so the column
// has none on every side.
func (b build) withoutNull(conditions []condition) map[int]bool {
	present := map[int]bool{}
	for _, c := range conditions {
		switch {
		case c.match:
		case c.sides != nil:
			of := b.withoutNull(c.sides[0])
			for _, side := range c.sides[1:] {
				other := b.withoutNull(side)
				if b.how.bugs.sequenceSideNull {
					// The planted bug takes a column of any side.
					maps.Copy(of, other)
				} else {
					maps.DeleteFunc(of, func(position int, _ bool) bool { return !other[position] })
				}
			}
			maps.Copy(present, of)
		case c.position >= 0 && c.leavesOutNull():
			present[c.position] = true
			if c.paired {
				present[c.pair] = true
			}
		}
	}
	return present
}

// leavesOutNull reports whether the condition on a column passes no row that has NULL there. NOT IN of a subquery without a row does.
func (c condition) leavesOutNull() bool {
	switch c.op {
	case stmt.OpNotIn:
		return len(c.list) > 0
	case stmt.OpEqual, stmt.OpNotEqual, stmt.OpLess, stmt.OpLessOrEqual, stmt.OpGreater, stmt.OpGreaterOrEqual, stmt.OpIsNotNull, stmt.OpIn, stmt.OpLike, stmt.OpNotLike:
		return true
	}
	return false
}

// grow by one round of the steps of [tying], and report whether there was one.
func (t *tying) grow(conditions []condition) bool {
	grown := false
	for i := range t.items {
		it := &t.items[i]
		if it.told || it.left && it.body != nil && !t.matchesAlike(i) {
			// What tells the rows of a body apart can be NULL, as in a row without a match.
			continue
		}
		if it.needs, it.told = t.tells(*it); it.told {
			grown = true
			for position := it.from; position < it.to; position++ {
				t.equal[position] = true
			}
		}
	}
	mark := func(position int) {
		grown = grown || !t.equal[position] || !t.present[position]
		t.equal[position], t.present[position] = true, true
	}
	for _, c := range conditions {
		if c.position < 0 || c.op != stmt.OpEqual && (!t.b.how.bugs.sequenceCompared || !c.paired || c.match) {
			continue
		}
		if !c.match {
			if c.paired && (t.equal[c.position] || t.equal[c.pair]) {
				mark(c.position)
				mark(c.pair)
			}
			continue
		}
		if !t.matchesAlike(c.on) && !t.b.how.bugs.sequenceLeftFree {
			continue
		}
		right := t.items[c.on]
		switch {
		case !c.paired && c.perRow():
		case c.position >= right.from && (!c.paired || c.pair < right.from):
			mark(c.position)
		case c.paired && c.pair >= right.from && c.position < right.from:
			mark(c.pair)
		}
	}
	return grown
}

// alike reports whether one of the items gives a row more than once.
func alike(items []tyingItem) bool {
	return slices.ContainsFunc(items, func(it tyingItem) bool { return it.body != nil && it.body.alike })
}

// matchesAlike reports whether two rows that tie both have a match in the right of the left join at i, or neither: they come from one
// row of each item before it. One that comes twice can have a match once, where the ON is random.
func (t *tying) matchesAlike(i int) bool {
	return t.before(i) && (!t.items[i].random || !alike(t.items[:i]))
}

// before reports whether two rows that tie come from one row of each item before the one at i.
func (t *tying) before(i int) bool {
	return !slices.ContainsFunc(t.items[:i], func(it tyingItem) bool { return !it.told })
}

// apart reports whether two rows that tie come from one row of each item.
func (t *tying) apart() bool {
	switch bugs := t.b.how.bugs; {
	case bugs.orderFirstTable:
		return t.items[0].told
	case bugs.orderAnyTable:
		return slices.ContainsFunc(t.items, func(it tyingItem) bool { return it.told })
	}
	return t.before(len(t.items))
}

// tells reports whether two rows that tie have one row of the item, and gives the unique indexes that it needs for that.
func (t *tying) tells(it tyingItem) (indexes []string, ok bool) {
	if it.body != nil && it.body.one {
		return nil, true
	}
	in := pins{columns: map[int]bool{}, equal: map[int]bool{}, present: map[int]bool{}, bugs: t.b.pins.bugs}
	for position := it.from; position < it.to; position++ {
		in.columns[position-it.from] = t.b.pins.has(position)
		in.equal[position-it.from], in.present[position-it.from] = t.equal[position], t.present[position]
	}
	orders := func(position int) bool { return t.orders(position + it.from) }
	if it.body == nil {
		return it.keys.without(t.b.without).apart(orders, in)
	}
	body := *it.body
	if slices.ContainsFunc(body.ranked, func(s uniqueSet) bool { return in.hold(s, orders) }) {
		return nil, true
	}
	if t.b.without == "" {
		// Those that the rows lose everything with may be needed too.
		defer func() {
			if ok && len(indexes) > 0 {
				indexes = append(indexes, body.lost...)
			}
		}()
	} else if slices.Contains(body.lost, t.b.without) {
		return nil, body.distinct != nil && in.hold(uniqueSet{columns: body.distinct}, orders)
	}
	if body.keys != nil {
		body.keys = body.keys.without(t.b.without)
		if slices.ContainsFunc(body.keys, func(k tableKeys) bool { return len(k.sets) == 0 }) {
			// Without the index, every column of a DISTINCT tells its rows apart, and a set with a column that takes NULL can.
			if body.distinct != nil && in.hold(uniqueSet{columns: body.distinct}, orders) {
				return nil, true
			}
			return body.keys.apart(orders, in)
		}
	}
	if body.keys == nil {
		if indexes, ok := body.nullable.without(t.b.without).apart(orders, in); ok {
			return indexes, true
		}
	}
	return body.apart(orders, in)
}

// without gives the keys that are left without the unique index of the name, or all for an empty one.
func (k rowKeys) without(index string) rowKeys {
	if index == "" {
		return k
	}
	k = slices.Clone(k)
	for i := range k {
		k[i].sets = slices.DeleteFunc(slices.Clone(k[i].sets), func(s uniqueSet) bool { return s.index == index })
		k[i].nullable = slices.DeleteFunc(slices.Clone(k[i].nullable), func(s nullableSet) bool { return s.index == index })
	}
	return k
}

// item that the column at the position is of.
func (t *tying) item(position int) tyingItem {
	return t.items[slices.IndexFunc(t.items, func(it tyingItem) bool { return position < it.to })]
}

// same reports whether two rows that tie have the same value in the column at the position, but for the two zeros.
func (t *tying) same(position int) bool {
	if t.equal[position] && t.b.how.bugs.oneSpelling(t.table.GetColumns()[position].GetType()) {
		return true
	}
	return t.item(position).told
}

// sequence reports whether the ORDER BY o, or none, leaves no two rows of the select over the scan s tied that differ in more than the sign of a zero,
// and gives the unique indexes that say so, of which it can need fewer. d is its DISTINCT, or nil, and total holds the columns of the ORDER BY, as
// [build.ordered] has them. The rows are in one sequence if one of these holds:
//
//   - Each result column is a term of the ORDER BY, or a value for the statement, or computed from columns that [tying] finds the same.
//   - The rows are those of tables and bodies, and two that tie come from one row of each.
//   - They are the groups of a GROUP BY, and two that tie have the same grouping terms. Take one row of each of the two: these tie in
//     the grouping terms that the ORDER BY has, so [tying] says which others are equal in them.
//   - They are those of a DISTINCT, and two that tie are equal in every result column, by the same step from a row of each.
//   - The ORDER BY has a row_number and every term of its PARTITION BY.
//
// Two rows that a UNION ALL gives twice are equal, but have two numbers of a row_number, and two random values. Where one has 0.0 and
// the other -0.0, the statement fails by the data: see [openTies].
func (b build) sequence(ctx context.Context, s *scan, conditions []condition, d *distinct, o *Order, total []core.KeyColumn) (indexes []string, ok bool, err error) {
	if b.level.compound() {
		for position := range s.table.GetColumns() {
			if !positionsIn(total)(position) {
				return nil, false, nil
			}
		}
		return nil, true, nil
	}
	if b.agg != nil && len(b.agg.GroupBy) == 0 {
		// An aggregate of all rows gives one.
		return nil, true, nil
	}
	of := columnPositions(s.table)
	orders := positionsIn(total)
	// grouped are the grouping terms that the ORDER BY has.
	var grouped []bool
	if b.order.grouped {
		held := positionsIn(b.order.columns[:b.order.explicit])
		for _, position := range b.list.group {
			grouped = append(grouped, held(position))
		}
		orders = func(position int) bool {
			for g, e := range b.agg.GroupBy {
				if grouped[g] && e.Kind == stmt.ExprColumn && of[e.Column.Fold()] == position {
					return true
				}
			}
			return false
		}
	}
	if d != nil {
		orders = d.orders
	}
	t, err := b.tying(ctx, s, conditions, orders)
	if err != nil {
		return nil, false, err
	}
	// computed reports whether two rows that tie give e one value.
	computed := func(e stmt.Expression) bool {
		if e.Random() || e.HasSet() {
			return false
		}
		return b.how.bugs.tiedExpression || !slices.ContainsFunc(expressionPositions(e, of), func(position int) bool { return !t.same(position) })
	}
	for _, it := range t.items {
		indexes = append(indexes, it.needs...)
	}
	switch {
	case d != nil:
		ok = !slices.ContainsFunc(d.keys[d.explicit:], func(k distinctKey) bool {
			if k.position < 0 {
				return !computed(d.items[k.item].arithmetic.Expression)
			}
			return !t.equal[k.position]
		})
		return indexes, ok || b.how.bugs.orderDistinctAny && slices.ContainsFunc(t.items, func(it tyingItem) bool { return it.told }), nil
	case b.order.grouped:
		ok = true
		for g, e := range b.agg.GroupBy {
			switch {
			case grouped[g]:
			case e.Kind == stmt.ExprColumn:
				ok = ok && t.equal[of[e.Column.Fold()]]
			default:
				ok = ok && computed(e)
			}
		}
		ok = ok || b.how.bugs.sequenceGroupPart && slices.Contains(grouped, true)
	default:
		ok = b.list.numbersRows(s.table, o, total) || t.apart() && !b.twice(t)
	}
	return indexes, ok || b.shows(s, o, t.same, computed), nil
}

// sequenced is [build.sequence], and records the unique indexes without any one of which it would not hold.
func (b build) sequenced(ctx context.Context, s *scan, conditions []condition, d *distinct, o *Order, total []core.KeyColumn) (bool, error) {
	indexes, ok, err := b.sequence(ctx, s, conditions, d, o, total)
	if err != nil || !ok || b.how.ordered == nil {
		return ok, err
	}
	slices.Sort(indexes)
	for _, index := range slices.Compact(indexes) {
		b.without = index
		if _, ok, err := b.sequence(ctx, s, conditions, d, o, total); err != nil {
			return false, err
		} else if !ok {
			b.how.needs([]string{index})
		}
	}
	return true, nil
}

// stated refuses the select over the scan s, of a LIMIT l or whose rows are those of the statement, unless its ORDER BY o, or none, puts its rows
// in one sequence, as [build.sequence] says, which has the other arguments.
//
// The rows of a statement come in one sequence, since s4ql is deterministic. So one that returns more than one row needs an
// ORDER BY that leaves no two of them tied, but for rows that show the same. That is about the rows of the statement alone: those of a subquery, or of a body, which another
// select reads, need an order for their LIMIT alone.
func (b build) stated(ctx context.Context, s *scan, conditions []condition, d *distinct, o *Order, total []core.KeyColumn, l *Limit) error {
	returns := b.how.returns && b.outermost()
	if l == nil && !returns || b.shuffled() || b.level != nil && b.how.bugs.bodyTiesTaken {
		return nil
	}
	if b.level != nil && b.level.stage != stageChecks {
		// It is decided on the columns that the text of the bodies names. A level that is merged into this one has other expressions.
		return nil
	}
	if ok, err := b.sequenced(ctx, s, conditions, d, o, total); ok || err != nil {
		return err
	}
	compound, streams, join, grouped := b.level.compound(), s.streams, s.join != nil, b.order.grouped
	if l == nil && b.how.bugs.open(compound, d != nil, grouped, join, b.level != nil) {
		return nil
	}
	switch {
	case l == nil && o == nil:
		return &stmt.NotSupportedError{Offset: b.at, What: "SELECT of more than one row without ORDER BY"}
	case l == nil:
		return &stmt.NotSupportedError{Offset: o.Columns[0].offset(), What: "SELECT with an ORDER BY that can tie"}
	case compound && o == nil:
		return &stmt.NotSupportedError{Offset: l.Offset, What: "LIMIT on a compound SELECT without ORDER BY"}
	case compound:
		return &stmt.NotSupportedError{Offset: l.Offset, What: "LIMIT on a compound SELECT whose rows can tie in the ORDER BY"}
	case d != nil && o == nil:
		return &stmt.NotSupportedError{Offset: l.Offset, What: "LIMIT on SELECT DISTINCT without ORDER BY"}
	case d != nil:
		return &stmt.NotSupportedError{Offset: l.Offset, What: "LIMIT on SELECT DISTINCT under an ORDER BY that can tie"}
	case grouped:
		return &stmt.NotSupportedError{Offset: l.Offset, What: "LIMIT without ORDER BY on every GROUP BY column"}
	case streams:
		return &stmt.NotSupportedError{Offset: l.Offset, What: "LIMIT over a CTE or a subquery in FROM whose rows can tie in the ORDER BY"}
	case join && b.level != nil && b.level.unkeyed:
		return &stmt.NotSupportedError{Offset: l.Offset, What: "LIMIT on a join of a CTE or a subquery in FROM whose rows can tie in the ORDER BY"}
	case join:
		return &stmt.NotSupportedError{Offset: l.Offset, What: "LIMIT on a join without ORDER BY on all primary keys"}
	case o == nil:
		return &stmt.NotSupportedError{Offset: l.Offset, What: "LIMIT without ORDER BY"}
	}
	return &stmt.NotSupportedError{Offset: l.Offset, What: "LIMIT under an ORDER BY that can tie"}
}

// outermost reports whether the select that is built is the statement, and no subquery or body of it.
func (b build) outermost() bool {
	return b.first == nil && (b.level == nil || b.level.last)
}

// shuffled reports whether the rows of the select that is built come in a random order.
func (b build) shuffled() bool {
	return b.shuffle != nil && b.outermost()
}

// offset of the term in the text.
func (c OrderColumn) offset() int {
	if c.Expression.Present() {
		return c.Expression.Span.Start
	}
	return c.Column.Offset
}

// draws reports whether two equal rows of the bodies can give the select other random values: whether its select list, its ORDER BY, or
// the ON of a left join calls randomblob, or a subquery there that runs for each row. A call in WHERE or in the ON of an inner join
// says only which rows pass, and two equal rows that pass are the same.
func (b build) draws() bool {
	if b.level == nil || b.level.query == nil || b.how.bugs.sequenceRedrawn {
		return false
	}
	beside := b.level.query.filtering()
	random := b.subs.draws(func(number int) bool { return !beside[number] })
	expressionsOf(b.level.query, func(e stmt.Expression, at clause) { random = random || at != inConditions && e.Random() })
	return random
}

// drawsOn reports whether the ON of the join at i, from 1, of the FROM calls randomblob, or a subquery there that runs for each row.
func (b build) drawsOn(i int) bool {
	if b.level == nil || b.level.query == nil || b.how.bugs.sequenceRedrawn {
		return false
	}
	at := b.level.query.scan()
	for ; at != nil && i > 0; i-- {
		at = at.Inner
	}
	if at == nil {
		return false
	}
	numbers, random := map[int]bool{}, false
	inConditionsOf(at.On, numbers, func(e stmt.Expression) { random = random || e.Random() })
	return random || b.subs.draws(func(number int) bool { return numbers[number] })
}

// filtering gives the numbers of the subqueries in the conditions of the filter of the query.
func (q *Query) filtering() map[int]bool {
	numbers := map[int]bool{}
	for n := q.Root; n != nil; {
		switch at := n.(type) {
		case *Project:
			n = at.Source
		case *Limit:
			n = at.Source
		case *Order:
			n = at.Source
		case *Aggregate:
			n = at.Source
		case *Filter:
			inConditionsOf(at.Conditions, numbers, func(stmt.Expression) {})
			return numbers
		default:
			return numbers
		}
	}
	return numbers
}

// inConditionsOf adds the numbers of the subqueries in the conditions, and gives found each of their expressions.
func inConditionsOf(conditions []Condition, numbers map[int]bool, found func(e stmt.Expression)) {
	var walk func(e stmt.Expression)
	walk = func(e stmt.Expression) {
		if e.Subquery > 0 {
			numbers[e.Subquery] = true
		}
		for _, o := range e.Operands {
			walk(o)
		}
	}
	add := func(e stmt.Expression) {
		found(e)
		walk(e)
	}
	for _, c := range leaves(conditions) {
		add(c.Expression)
		for _, e := range append([]Expr{c.Tested, c.Value}, c.List...) {
			switch e := e.(type) {
			case *Subquery:
				numbers[e.Number] = true
			case *Exists:
				numbers[e.Number] = true
			case *Arithmetic:
				add(e.Expression)
			}
		}
	}
}

// twice reports whether a body gives two rows for one of t that have different numbers of a row_number, or whose random values differ.
func (b build) twice(t *tying) bool {
	return !b.how.bugs.sequenceTwice && alike(t.items) &&
		(t.random || b.list.windowed() && slices.ContainsFunc(b.list.windows, func(w *window) bool { return w.expression.Window.Function == stmt.WindowRowNumber }))
}

// spelled reports whether equal values of the item of the select list, over the rows of the table t, are the same but for the two zeros.
func (b build) spelled(t *s4qlpb.CreateTable, it resultItem) bool {
	class := classInteger
	switch {
	case it.window != nil:
	case it.resultClass != classAny:
		class = it.resultClass
	case it.bound != nil:
		if class = expressionClass(it.arithmetic.Expression, it.bound); class == classAny || class == classNumber {
			// It is NULL in every row.
			return true
		}
	case b.agg == nil && it.position >= 0:
		class = columnClass(t.GetColumns()[it.position].GetType())
	default:
		return false
	}
	return class == classInteger || class == classText || class == classBlob || class == classReal && !b.how.bugs.storedSigned
}

// shows reports whether every result column of the select is a term of the ORDER BY o of which equal values are the same, or has
// one value in all rows that tie, as same says of a column and computed of an expression.
func (b build) shows(s *scan, o *Order, same func(position int) bool, computed func(e stmt.Expression) bool) bool {
	if b.list == nil {
		return b.shown != nil && !slices.ContainsFunc(b.shown, func(position int) bool { return !same(position) })
	}
	of := columnPositions(s.table)
	ordered := func(i int) bool {
		if o == nil || !b.spelled(s.table, b.list.items[i]) {
			return false
		}
		return slices.ContainsFunc(o.Columns, func(c OrderColumn) bool {
			if c.Result == 0 {
				return false
			}
			at := b.list.starts[c.Result-1]
			if at == i {
				return true
			}
			if v, w := b.list.items[at].window, b.list.items[i].window; v != nil && w != nil {
				// A row_number has one order only, so two of one text give a row one number.
				return resolvedExpression(v.expression, of).Equal(resolvedExpression(w.expression, of))
			}
			x, y := b.list.items[at].arithmetic, b.list.items[i].arithmetic
			return x != nil && y != nil && b.agg == nil && b.list.items[i].window == nil && !x.Expression.Random() && resolvedExpression(x.Expression, of).Equal(resolvedExpression(y.Expression, of))
		})
	}
	for i, it := range b.list.items {
		switch {
		case ordered(i):
		case it.window != nil:
			if it.window.expression.Window.Function != stmt.WindowCount {
				return false
			}
		case it.plain != nil:
		case it.lateral() != nil, b.agg != nil:
			return false
		case it.position >= 0:
			if !same(it.position) {
				return false
			}
		case it.arithmetic != nil:
			if !computed(it.arithmetic.Expression) {
				return false
			}
		}
	}
	return true
}
