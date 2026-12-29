package engine

import (
	"context"
	"fmt"
	"iter"
	"math"
	"slices"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// The order of the rows of a select that another select reads.
//
// It shows where a select around it gives one of several values that are equal, which can be 0.0 or -0.0, numbers rows that are
// equal, or stops at a LIMIT, as [level.settled] says. The rows then come in the order that SQLite gives them, where no index of a
// table can change that:
//
//   - A DISTINCT gives its rows in the order in which the first of each came: see [level.arrives].
//   - A GROUP BY gives its groups ascending by its terms, but for three cases, which [build.groupsOf] has: where the
//     loops over the tables find the rows of each group together, the groups come as the loops find them; a body whose
//     ORDER BY keeps the rows of each group together gives them its order, if SQLite is sure to see that; and an arm of a compound takes the directions of the
//     ORDER BY of the compound where that has as many terms as the GROUP BY, whatever they are, unless a window function stands
//     beside the groups.
//   - A select with a row_number() gives its rows in the order of the window: see [build.windowRows].

// arrives reports whether the rows of the DISTINCT of the level have to come in the order in which the first of each came: the
// level is no statement, something around it sees their order, and nothing sorts its rows. A count sees no order, but another place
// that reads a shared body can.
func (l *level) arrives(d *distinct) bool {
	if l == nil || l.last || !l.settled() || d.union || d.items == nil || l.query.Select.OrderBy != nil {
		return false
	}
	if l.around.compound() {
		return !l.sorted
	}
	if l.held() {
		return true
	}
	a, _ := l.around.query.aggregate()
	return a == nil || a.GroupBy != nil || slices.ContainsFunc(a.Aggregates, AggregateTerm.readsOrder)
}

// settled reports whether the order of the rows of the level can decide more than the order of the rows of the statement: for a LIMIT
// of its own, for a level around it, as [Query.settles] says, or for another place of the text that reads a shared body, this one or one around it.
func (l *level) settled() bool {
	if _, _, limited := l.query.settles(); limited || l.held() {
		return true
	}
	for in := l.around; in != nil; in = in.around {
		if settles, numbers, limited := in.query.settles(); settles || limited || in.held() || numbers && in.query.repeats() {
			return true
		}
	}
	return false
}

// repeats reports whether the query reads rows that can be equal in every column, and so tie in the window of
// a row_number(): those of a UNION ALL in a body at any depth, also in one that a join reads.
func (q *Query) repeats() bool {
	return slices.ContainsFunc(append(slices.Clone(q.Items), q.Body), func(b *Body) bool {
		if b == nil || b.Arms != nil {
			return b != nil
		}
		p, ok := b.Query.Root.(*Project)
		return (!ok || !p.Distinct) && b.Query.repeats()
	})
}

// settles reports what of the query makes the order of the rows that it reads decide more than the order of
// those that it gives:
//
//   - settles: an aggregate, whose min or max gives one of the values that are equal by the order of the
//     rows, 0.0 or -0.0, as GROUP BY does; and a DISTINCT, which a UNION is too;
//   - numbers: a row_number(), which rows that are equal in every column get in the order in which they come;
//   - limited: a LIMIT, which leaves out rows before their values are computed, or before they are read, and
//     with them their errors. Its ORDER BY can tie rows that show the same and do not all fail.
func (q *Query) settles() (settles, numbers, limited bool) {
	p, ok := q.Root.(*Project)
	if !ok {
		return false, false, false
	}
	a, _ := q.aggregate()
	_, limited = p.Source.(*Limit)
	numbers = slices.ContainsFunc(p.Results, func(c ResultColumn) bool {
		v, ok := c.Value.(*Arithmetic)
		return ok && v.Expression.Kind == stmt.ExprWindow && v.Expression.Window.Function == stmt.WindowRowNumber
	})
	return a != nil || p.Distinct, numbers, limited
}

// arrivalRows are the rows of a DISTINCT, each with the number of its arrival after it, in that order and without it.
func (r *distinctRows) arrivalRows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	first := rowSequence(readSpool(ctx, r.source, r.engine, r.usage, r.dirs, r.put))
	return readSpool(ctx, first, r.engine, r.usage, []bool{false}, func(ctx context.Context, s *core.ReadSpool, row []*s4qlpb.Value, _ int64) error {
		n := len(row) - 1
		return s.Put(ctx, row[n:], row[:n:n])
	})
}

// rowSequence is a source of rows alone.
type rowSequence iter.Seq2[[]*s4qlpb.Value, error]

func (rowSequence) scanned() *scan { return nil }

func (rowSequence) columns() []Column { return nil }

func (r rowSequence) rows(context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	return iter.Seq2[[]*s4qlpb.Value, error](r)
}

// orderedResult is a term that orders the rows of a body.
type orderedResult struct {
	// results are the result columns that it can be, from 0.
	results    []int
	descending bool
	// unsure is whether SQLite may take the rows for not sorted by the one that a term of a GROUP BY names: where two show one column, it goes
	// by one of them, and where a window function sorts the rows, it can drop the ORDER BY.
	unsure bool
}

// orderedBy gives the result columns that the rows of the level come sorted by, up to the first term of its ORDER BY that is
// none.
func (l *level) orderedBy() []orderedResult {
	s := l.query.Select
	var by []orderedResult
	if l.compound() {
		of := columnPositions(l.from)
		for _, c := range s.OrderBy {
			by = append(by, orderedResult{results: []int{of[c.Name.Fold()]}, descending: c.Descending})
		}
		for i := range l.from.GetColumns() {
			if (s.Distinct || mixed(s)) && !slices.ContainsFunc(by, func(o orderedResult) bool { return o.results[0] == i }) {
				by = append(by, orderedResult{results: []int{i}})
			}
		}
		return by
	}
	for _, c := range s.OrderBy {
		var at []int
		switch {
		case c.Position > 0:
			at = []int{c.Position - 1}
		case c.Result > 0 && l.list != nil && c.Result <= len(l.list.starts) && (c.Expression.Present() || c.Name.Raw == fmt.Sprint(c.Result)):
			// The name of a position is its number.
			at = []int{l.list.starts[c.Result-1]}
		case !c.Expression.Present():
			aliased, showing := l.resultsNamed(c.Name)
			at = slices.Concat(aliased, showing)
		}
		if at == nil {
			break
		}
		p := l.columnOf(at[0])
		for i := range l.expanded(nameBugs{}).Results {
			if p >= 0 && l.columnOf(i) == p && !slices.Contains(at, i) {
				at = append(at, i)
			}
		}
		by = append(by, orderedResult{results: at, descending: c.Descending, unsure: len(at) > 1 || s.HasWindow()})
	}
	return by
}

// groupOrder is the order in which the groups of a body come.
type groupOrder struct {
	// turned is, for each term of the GROUP BY, whether the groups come descending by it, or nil if they do by none.
	turned []bool
	// terms are the numbers of the terms in the order in which they sort, or nil for that of the text.
	terms []int
	// single is how many of the first terms after those that order the groups have one value in all of them.
	single int
}

// groupOutcome is the order of the groups where SQLite knows that some columns have one value, of which the terms are fixed.
type groupOutcome struct {
	order groupOrder
	// matched and together are those of [level.looped]: where not together, SQLite sorts the groups.
	matched  int
	together bool
	fixed    func(term int) bool
}

// one reports whether the term has one value in all groups.
func (o groupOutcome) one(term int) bool {
	return o.fixed(term) || slices.Contains(o.order.terms[o.matched:o.matched+o.order.single], term)
}

// agrees reports whether the order of o is also that of the outcome in, by which some terms have one value, in all groups or for each value of
// the terms that order its own.
func (o groupOutcome) agrees(in groupOutcome) bool {
	left := func(o groupOutcome) (terms []int) {
		for n, i := range o.order.terms[:o.matched] {
			follows := slices.Contains(in.order.terms[in.matched:], i) &&
				!slices.ContainsFunc(in.order.terms[:in.matched], func(first int) bool { return !slices.Contains(o.order.terms[:n], first) })
			if !in.one(i) && !follows {
				terms = append(terms, i)
			}
		}
		return terms
	}
	terms := left(o)
	return slices.Equal(terms, left(in)) && !slices.ContainsFunc(terms, func(i int) bool { return o.order.turned[i] != in.order.turned[i] })
}

// groupsOf gives the order of the groups of the level. The scan s has the rows that the conditions leave.
//
// Over a body with an ORDER BY no index gives another order, so the order has to be that of SQLite. It sorts the groups by the terms
// unless it can tell that the rows of each group come together, for which it leaves out the terms that it knows to have
// one value. What it knows beyond `column = constant` follows from its ways to rewrite a statement, and a small change to the text changes it.
// So certain reports whether the order does not hang on that: where it does and shows, [level.uncertain] has the level refused.
func (b build) groupsOf(s *scan, conditions []condition) (order groupOrder, certain bool) {
	l := b.level
	if l == nil || l.last || b.how.bugs.bodyGroupsAscend {
		return groupOrder{}, true
	}
	place := func(i int) int {
		if b.agg.GroupPlaces != nil {
			return b.agg.GroupPlaces[i]
		}
		return i
	}
	if l.groups != nil {
		order.turned = make([]bool, len(b.agg.GroupBy))
		at := map[int]int{}
		for i := range b.agg.GroupBy {
			at[place(i)], order.turned[i] = i, place(i) < len(l.groups.turned) && l.groups.turned[place(i)]
		}
		for _, p := range l.groups.terms {
			// A term that has the value of an earlier one is gone.
			if i, ok := at[p]; ok {
				order.terms = append(order.terms, i)
			}
		}
		return order, true
	}
	// repeated are the terms that have the value of an earlier one.
	var repeated []stmt.Expression
	for i, n := range b.agg.GroupRepeated {
		repeated = append(repeated, slices.Repeat(b.agg.GroupBy[i:i+1], n)...)
	}
	terms := len(b.agg.GroupBy)
	sorted := l.sortedGroups(b.agg, terms+len(repeated))
	if terms+len(repeated) >= 64 {
		// SQLite finds the rows of a group together for 63 terms at most.
		return sorted, true
	}
	// mostFixed is the most columns of which every set is tried.
	const mostFixed = 8
	body, joined := l.orderedLoop(s)
	if body < 0 {
		known := func(p, start, loop int) bool {
			return oneValue(conditions, p, start, loop) || l.computed(p, start, loop)
		}
		if order, _, ok := l.looped(s, known, conditions, slices.Concat(b.agg.GroupBy, repeated), terms, true); ok {
			return order, true
		}
		return sorted, true
	}
	sure, maybe := l.fixed(s, b.agg.GroupBy, body)
	// first is where the columns of the second loop start. A term from there on that an outcome takes as given has one value for each row of
	// the loops before it, and is sure to have one in all groups only by a constant in the WHERE.
	first := len(s.table.GetColumns())
	if s.join != nil && !l.bugs.groupsRowConstant {
		first = s.join.loops()[0].width()
	}
	if l.bugs.groupsKnowNothing {
		sure = nil
	}
	var outcomes []groupOutcome
	for set := range 2 << min(len(maybe), mostFixed) {
		// The first bit is whether SQLite takes the rows for sorted by the terms of which that is not sure.
		trusted, set := set&1 == 0, set>>1
		given := func(p, _, _ int) bool {
			i := slices.Index(maybe, p)
			return slices.Contains(sure, p) || i >= 0 && set&(1<<i) != 0
		}
		has := func(i int) bool {
			e := b.agg.GroupBy[i]
			return e.Kind == stmt.ExprColumn && given(columnPositions(s.table)[e.Column.Fold()], 0, 0)
		}
		o := groupOutcome{fixed: func(i int) bool {
			if !has(i) {
				return false
			}
			p := columnPositions(s.table)[b.agg.GroupBy[i].Column.Fold()]
			return p < first || slices.Contains(sure, p)
		}}
		o.order, o.matched, o.together = l.looped(s, given, conditions, b.agg.GroupBy, terms, trusted)
		for i, n := range b.agg.GroupRepeated {
			// A term with two names stands twice, and SQLite passes over the second only if it knows the value.
			o.together = o.together && (n == 0 || has(i))
		}
		outcomes = append(outcomes, o)
		if l.bugs.groupsKnowWhere {
			break
		}
	}
	order, certain = sorted, true
	if at := slices.IndexFunc(outcomes, func(o groupOutcome) bool { return o.together && !o.order.sorts(sorted, o.matched, o.one) }); at >= 0 {
		// The order of one outcome has to be that of each other one.
		taken := outcomes[at]
		order = taken.order
		certain = !slices.ContainsFunc(outcomes, func(o groupOutcome) bool {
			if o.together {
				return !taken.agrees(o)
			}
			return !order.sorts(sorted, taken.matched, o.fixed)
		})
	}
	certain = certain && len(maybe) <= mostFixed && !joined || l.bugs.groupsKnowWhere
	if l.stage == stageChecks {
		l.groups = &groupOrder{terms: slices.Clone(order.terms)}
		for i := range l.groups.terms {
			l.groups.terms[i] = place(order.terms[i])
		}
		for i, turned := range order.turned {
			for place(i) >= len(l.groups.turned) {
				l.groups.turned = append(l.groups.turned, false)
			}
			l.groups.turned[place(i)] = turned
		}
	}
	return order, certain
}

// uncertain gives the refusal of the level where the order of its groups shows and [build.groupsOf] is not certain of it, or nil.
func (l *level) uncertain() error {
	if !l.backward && (!l.unsure || !l.showsGroups()) {
		return nil
	}
	a, _ := l.query.aggregate()
	return &stmt.NotSupportedError{Offset: a.GroupOffsets[0], What: "GROUP BY over a CTE or a subquery in FROM with ORDER BY whose order shows and is not certain"}
}

// showsGroups reports whether the levels around the level can show the order of its groups, as [Query.settles] says of each. A
// count does not, nor the largest or the smallest of values that are no reals.
func (l *level) showsGroups() bool {
	if o := l.query.order(); o != nil {
		// The limit of a body keeps SQLite from dropping its ORDER BY, and one by every term leaves no two groups in a tie.
		_, _, limited := l.query.settles()
		by := map[int]bool{}
		for _, c := range o.Columns {
			by[c.Group] = c.Group > 0
		}
		delete(by, 0)
		if a, _ := l.query.aggregate(); limited && len(by) == len(a.GroupBy) {
			return false
		}
	}
	if l.held() {
		return true
	}
	for in := l; in.around != nil; in = in.around {
		out := in.around
		if a, _ := out.query.aggregate(); a != nil && !out.compound() {
			return a.GroupBy != nil || out.readsOrder(a)
		}
		if settles, numbers, limited := out.query.settles(); settles || numbers || limited {
			return true
		}
	}
	return false
}

// readsOrder reports whether an aggregate of a, which the level computes, depends on the order of the rows that it takes up. The
// largest and the smallest of a column without reals do not, and the row that they keep shows only in a term that can be a zero of
// either sign.
func (l *level) readsOrder(a *Aggregate) bool {
	of := columnPositions(l.table)
	exact := func(e stmt.Expression) bool {
		if e.Kind != stmt.ExprColumn {
			return false
		}
		p := of[e.Column.Fold()]
		body, result := l.bodyOf(p)
		if body == nil {
			return typesOfClass(columnClass(l.table.GetColumns()[p].GetType()))&reals == 0
		}
		return body.types != nil && body.types[result]&reals == 0
	}
	return a.Extremum > 0 && slices.ContainsFunc(a.GroupBy, func(e stmt.Expression) bool { return !exact(e) }) ||
		slices.ContainsFunc(a.Aggregates, func(t AggregateTerm) bool {
			return t.readsOrder() && !exact(t.Argument)
		})
}

// readsBackward reports whether SQLite can read a body of the level from its last row to its first, so that a group takes up its rows
// in the other order: where the groups are to come in the other direction than the ORDER BY of the body has, and SQLite holds its
// rows, as it does in a join and for a common table expression that it reads twice.
func (l *level) readsBackward(agg *Aggregate) bool {
	if !l.readsOrder(agg) || l.bugs.groupsReadForward {
		return false
	}
	of := columnPositions(l.table)
	backward := func(term int, descending bool) bool {
		e := agg.GroupBy[term]
		if e.Kind != stmt.ExprColumn {
			return false
		}
		in, at := l.bodyOf(of[e.Column.Fold()])
		if in == nil {
			return false
		}
		// SQLite runs the first body of a FROM beside the select, and holds the rows of one after a cross or a left join.
		held := in.item > 0
		for from := in; from != nil; from = from.in[0] {
			held = held || from.of != nil && from.of.Repeated
			if !from.rewritten() || from.items != nil || from.in == nil {
				break
			}
		}
		from, shows := in.arrivesFrom()
		if from.joinsOrdered() {
			return true
		}
		by := from.orderedBy()
		return held && len(by) > 0 && by[0].descending != descending && slices.Contains(by[0].results, shows(at))
	}
	// The groups come ascending, or by the directions of an ORDER BY of as many terms, place by place.
	turned := l.sortedGroups(agg, len(agg.GroupBy)).turned
	if o := l.query.order(); o != nil && len(o.Columns) == len(agg.GroupBy) && l.turnsGroups() {
		turned = make([]bool, len(agg.GroupBy))
		for i, c := range o.Columns {
			turned[i] = c.Descending
		}
	}
	for i := range agg.GroupBy {
		if backward(i, turned != nil && turned[i]) {
			return true
		}
	}
	return false
}

// joinsOrdered reports whether the level is a join that SQLite writes into the one around it, with a body that has an ORDER BY.
func (l *level) joinsOrdered() bool {
	return l.items != nil && l.rewritten() && slices.ContainsFunc(l.in, func(in *level) bool {
		body, _ := in.arrivesFrom()
		return body.joinsOrdered() || len(body.orderedBy()) > 0
	})
}

// leads reports whether an EXISTS of the level, or of a body between it and the ordered one that it reads, can come before the rows of
// that. SQLite makes a join of an EXISTS and picks its place.
func (l *level) leads(item int) bool {
	for in := l; ; item = 0 {
		if slices.ContainsFunc(slices.Concat(in.query.Select.Where, in.query.Select.On()), func(c stmt.Condition) bool { return c.Operator == stmt.OpExists && !c.Not }) && !l.bugs.groupsExistsLast {
			return true
		}
		in = in.in[slices.IndexFunc(in.in, func(b *level) bool { return in.items == nil || b.item == item })]
		if !in.rewritten() || in.items != nil || in.in == nil {
			return false
		}
	}
}

// readsOrder reports whether the aggregate depends on the order of the rows that it takes up. What adds them does not: see
// callorder.go.
func (t AggregateTerm) readsOrder() bool {
	return t.Aggregate == stmt.AggMin || t.Aggregate == stmt.AggMax
}

// sortedGroups gives the order of the groups of the level where SQLite sorts them, by the terms of agg, of which the text has written.
func (l *level) sortedGroups(agg *Aggregate, written int) groupOrder {
	c := l.around
	if !c.compound() || !l.turnsGroups() {
		return groupOrder{}
	}
	for c.around.compound() {
		c = c.around
	}
	by, n := c.query.Select.OrderBy, len(c.query.Select.OrderBy)
	if c.query.Select.Distinct || mixed(c.query.Select) {
		// SQLite sorts the arms by the other columns too.
		n = len(c.from.GetColumns())
	}
	if n != written {
		return groupOrder{}
	}
	turned := make([]bool, len(agg.GroupBy))
	for i := range turned {
		place := i
		if written > len(turned) {
			place = agg.GroupPlaces[i]
		}
		turned[i] = place < len(by) && by[place].Descending
	}
	return groupOrder{turned: turned}
}

// sorts reports whether the order g, whose first terms, matched, order the groups, is that of the sort by. The terms after them have one
// value for each value of those, and one that is fixed has one in all.
func (g groupOrder) sorts(by groupOrder, matched int, fixed func(term int) bool) bool {
	last := -1
	for _, i := range g.terms[:matched] {
		if fixed(i) {
			continue
		}
		if i < last || g.turned[i] != (by.turned != nil && by.turned[i]) {
			return false
		}
		last = i
	}
	return !slices.ContainsFunc(g.terms[matched:], func(i int) bool { return i < last && !fixed(i) })
}

// orderedLoop gives the number of the first loop of s over a body, from 0, if the body has an ORDER BY, or -1. joined reports whether
// SQLite can have another first loop: where the body is a join that it writes into the level and that has such a body, where the body has
// no ORDER BY and one after it does, and beside an EXISTS.
func (l *level) orderedLoop(s *scan) (n int, joined bool) {
	item := 0
	if s.join != nil {
		if !s.join.loops()[0].outer.streams {
			n = 1 + slices.IndexFunc(s.join.loops(), func(j *nestedLoop) bool { return j.inner.streams })
			if n == 0 {
				return -1, false
			}
		}
		item = n
	} else if !s.streams {
		return -1, false
	}
	at := slices.IndexFunc(l.in, func(in *level) bool { return s.join == nil || in.item == item })
	if at < 0 || l.readsArms() {
		return -1, false
	}
	from, _ := l.in[at].arrivesFrom()
	if from.joinsOrdered() {
		return n, true
	}
	if len(from.orderedBy()) > 0 {
		return n, l.leads(item)
	}
	if from.rewritten() {
		// SQLite writes this body into the level, so one after it can be the first of an order.
		for _, in := range l.in {
			if later, _ := in.arrivesFrom(); s.join != nil && in.item > item && (len(later.orderedBy()) > 0 || later.items != nil) {
				return in.item, true
			}
		}
	}
	return -1, false
}

// readsArms reports whether the level reads the rows of a UNION ALL, one arm after the other. SQLite knows no order of them, whatever the
// first arm has.
func (l *level) readsArms() bool { return l.items == nil && len(l.in) > 1 && !l.bugs.groupsTakeArm }

// turnsGroups reports whether the ORDER BY of what the groups of the level stand in can give them its directions. SQLite makes the groups
// beside a window function in a select of their own, which has none.
func (l *level) turnsGroups() bool { return !l.query.Select.HasWindow() || l.bugs.groupsTurnWindow }

// rewritten reports whether the level only gives on the rows of what it reads, so that SQLite writes it into the level around it.
func (l *level) rewritten() bool {
	s := l.query.Select
	return !l.compound() && s.OrderBy == nil && s.GroupBy == nil && !s.HasAggregate() && !s.HasWindow() && !s.Distinct && !s.Limited()
}

// arrivesFrom gives the level that orders the rows of l: l, or the one body that it only gives on. shows gives the result column of that
// one that a result column of l is, or -1.
func (l *level) arrivesFrom() (from *level, shows func(result int) int) {
	from, shows = l, func(result int) int { return result }
	for from.rewritten() && from.items == nil && from.in != nil && !from.readsArms() && !l.bugs.groupsLoseBody {
		in, before := from, shows
		from, shows = in.in[0], func(result int) int {
			if at := before(result); at >= 0 {
				return in.columnOf(at)
			}
			return -1
		}
	}
	return from, shows
}

// oneValue reports whether the conditions leave one value in the column at the position p of a table, for each row of the
// loops before it: the loop over the table is the number loop, from 0, and its columns are those from start on. The ON of a
// left join leaves out no row of an earlier table. SQLite reads an IN of one value as =.
func oneValue(conditions []condition, p, start, loop int) bool {
	return slices.ContainsFunc(conditions, func(c condition) bool {
		if c.match && c.on != loop {
			return false
		}
		switch c.op {
		case stmt.OpEqual:
			return c.position == p && (c.value != nil || c.paired && c.pair < start) || c.paired && c.pair == p && c.position < start
		case stmt.OpIn:
			return c.position == p && len(c.list) == 1 && len(c.points) == 1
		case stmt.OpIsNull:
			return c.position == p
		}
		return false
	})
}

// computed reports what [oneValue] does of a column that a condition of the level says to be equal to an expression.
func (l *level) computed(p, start, loop int) bool {
	of, q := columnPositions(l.table), l.query.Select
	is := func(c stmt.Condition) bool {
		return c.Operator == stmt.OpEqual && c.Column != (stmt.Name{}) && of[c.Column.Fold()] == p && c.Value.Expression.HasColumn() &&
			!slices.ContainsFunc(expressionPositions(c.Value.Expression, of), func(q int) bool { return q >= start })
	}
	return slices.ContainsFunc(q.Where, is) || loop > 0 && loop <= len(q.Joins) && slices.ContainsFunc(q.Joins[loop-1].On, is)
}

// fixed gives the columns of s that have one value for SQLite: those that the WHERE of the level compares with a literal or a parameter,
// where no other equality of the statement has them, no left join can leave them NULL, and [level.traced] finds them. And it gives
// those that may have one for each row of the loops before theirs, as far as the equalities of the level and of the levels around it say. Both are the
// columns of the terms and of the keys of the loops before the number body alone.
func (l *level) fixed(s *scan, terms []stmt.Expression, body int) (sure, maybe []int) {
	starts := []int{0}
	for _, j := range s.join.loops() {
		starts = append(starts, j.width())
	}
	loop := func(p int) int {
		n := 0
		for n+1 < len(starts) && starts[n+1] <= p {
			n++
		}
		return n
	}
	said := l.said(nil, func(p int) int { return p })
	// shows gives the column of the table of the level that a result column of in shows, or -1.
	shows, depth := l.columnOf, 0
	for in := l; in.around != nil; in = in.around {
		out, inner, from := in.around, shows, in
		if out.compound() {
			continue
		}
		if out.table == nil {
			break
		}
		depth++
		// A column that is none of the level has a number below 0.
		outside := func(p int) int { return -depth<<20 - p }
		read := func(p int) int {
			if body, at := out.bodyOf(p); body == from {
				if q := inner(at); q >= 0 {
					return q
				}
			}
			return outside(p)
		}
		said = append(said, out.said(from, read)...)
		shows = func(at int) int {
			if p := out.columnOf(at); p >= 0 {
				return read(p)
			}
			return -1
		}
	}
	of := columnPositions(s.table)
	for _, c := range l.query.Select.Where {
		if c.Operator != stmt.OpEqual || c.Column == (stmt.Name{}) || c.Value.Expression.Present() || c.Value.Subquery > 0 {
			continue
		}
		p, times := of[c.Column.Fold()], 0
		for _, columns := range said {
			if slices.Contains(columns, p) {
				times++
			}
		}
		if n := loop(p); times == 1 && l.traced(p) && (n == 0 || !l.query.Select.Joins[n-1].Left) {
			sure = append(sure, p)
		}
	}
	for more := true; more; {
		more = false
		for _, columns := range said {
			for _, p := range columns {
				if !slices.Contains(maybe, p) && !slices.ContainsFunc(columns, func(q int) bool {
					return q != p && !slices.Contains(maybe, q) && (p < 0 || q < 0 || loop(q) >= loop(p))
				}) {
					maybe, more = append(maybe, p), true
				}
			}
		}
	}
	return sure, slices.DeleteFunc(maybe, func(p int) bool {
		return p < 0 || slices.Contains(sure, p) || !slices.ContainsFunc(terms, func(e stmt.Expression) bool { return e.Kind == stmt.ExprColumn && of[e.Column.Fold()] == p }) &&
			(loop(p) >= body || !slices.Contains(s.table.GetPrimaryKey(), uint32(p)))
	})
}

// traced reports whether the column at the position p of what the level reads is a column too once SQLite has written into the level
// each body that only gives on its rows, and no expression.
func (l *level) traced(p int) bool {
	in, at := l.bodyOf(p)
	if in == nil || !in.rewritten() {
		return true
	}
	p = in.columnOf(at)
	return p >= 0 && in.traced(p)
}

// said gives the equalities of the level, by the positions that to gives for the columns of what it reads, and those that
// [level.passed] gives of the bodies that it reads, without the body but.
func (l *level) said(but *level, to func(position int) int) [][]int {
	said := l.equalities(to)
	for _, in := range l.in {
		if in == but {
			continue
		}
		start := 0
		if l.items != nil {
			for i := range in.item {
				start += l.items[i].width()
			}
		}
		said = append(said, in.passed(func(at int) int { return to(start + at) })...)
	}
	return said
}

// columnOf gives the position of the column of the table of the level that its result column at the position is alone, or -1.
func (l *level) columnOf(at int) int {
	results := l.expanded(nameBugs{}).Results
	if at >= len(results) {
		return -1
	}
	name := results[at].Column
	if e := results[at].Value.Expression; e.Kind == stmt.ExprColumn {
		name = e.Column
	}
	if p, ok := columnPositions(l.table)[name.Fold()]; ok && name != (stmt.Name{}) {
		return p
	}
	return -1
}

// passed gives, by the positions that to gives for the result columns of l, what [level.equalities] says of l and of the bodies in it, for
// each that only gives on the rows of its body. A result column without a column has one value, and two that show one column are equal.
func (l *level) passed(to func(result int) int) [][]int {
	if !l.rewritten() {
		return nil
	}
	var said [][]int
	showing := map[int]int{}
	for i, r := range l.expanded(nameBugs{}).Results {
		p := l.columnOf(i)
		first, ok := showing[p]
		switch {
		case p < 0 && !r.Value.Expression.HasColumn():
			said = append(said, []int{to(i)})
		case p >= 0 && ok:
			said = append(said, []int{first, to(i)})
		case p >= 0:
			showing[p] = to(i)
		}
	}
	shown := func(p int) int {
		if at, ok := showing[p]; ok {
			return at
		}
		return hidden
	}
	said = append(said, l.equalities(shown)...)
	if l.items == nil && l.in != nil {
		said = append(said, l.in[0].passed(shown)...)
	}
	return said
}

// hidden stands for a column that a body does not show, for [level.equalities].
const hidden = math.MinInt

// equalities gives the columns of each equality, IS NULL, and IN in the WHERE, the ONs, and the HAVING of the level, by the positions that to gives
// for them, without one that is [hidden], which counts for known. An IN counts for a list of one value.
func (l *level) equalities(to func(position int) int) [][]int {
	of := columnPositions(l.table)
	var said [][]int
	add := func(es ...stmt.Expression) {
		var columns []int
		for _, e := range es {
			for _, p := range expressionPositions(e, of) {
				if q := to(p); q != hidden && !slices.Contains(columns, q) {
					columns = append(columns, q)
				}
			}
		}
		// An equality of a column and an expression over it, as in x = x + 0, says nothing of it.
		sides := 0
		for _, e := range es {
			if e.HasColumn() {
				sides++
			}
		}
		if columns != nil && (len(columns) > 1 || sides < 2) {
			said = append(said, columns)
		}
	}
	var inside func(e stmt.Expression)
	inside = func(e stmt.Expression) {
		switch {
		case e.Kind == stmt.ExprAnd, e.Kind == stmt.ExprOr:
			for _, o := range e.Operands {
				inside(o)
			}
		case e.Operator == stmt.OpEqual, e.Operator == stmt.OpIn && len(e.Operands) <= 2, e.Operator == stmt.OpIsNull:
			add(e.Operands...)
		}
	}
	var conditions func(cs []stmt.Condition)
	conditions = func(cs []stmt.Condition) {
		for _, c := range cs {
			switch c.Operator {
			case stmt.OpOr:
				for _, side := range c.Sides {
					conditions(side)
				}
			case stmt.OpExists:
				// SQLite makes a join of it, whose table can have the value of a column.
				if c.Not {
					continue
				}
				within, outer := &l.query.Select.Subqueries[c.Value.Subquery-1], add
				table := within.Alias
				if table.Raw == "" {
					table = within.Table
				}
				var alone func(e stmt.Expression)
				alone = func(e stmt.Expression) {
					if e.Kind == stmt.ExprColumn && (e.Column.Qualifier == "" || fold(e.Column.Qualifier) != fold(table.Value)) {
						p, ok := of[e.Column.Fold()]
						if !ok {
							p, ok = of[fold(e.Column.Value)]
						}
						if ok && to(p) != hidden {
							said = append(said, []int{to(p)})
						}
					}
					for _, o := range e.Operands {
						alone(o)
					}
				}
				add = func(es ...stmt.Expression) {
					for _, e := range es {
						alone(e)
					}
				}
				conditions(within.Where)
				add = outer
			case stmt.OpEqual, stmt.OpIn, stmt.OpIsNull:
				if c.Operator == stmt.OpIn && len(c.List) != 1 {
					// A list of more values is no equality.
					continue
				}
				es := []stmt.Expression{c.Expression, c.Tested.Expression, c.Value.Expression}
				if c.Column != (stmt.Name{}) {
					es = append(es, stmt.Expression{Kind: stmt.ExprColumn, Column: c.Column})
				}
				for _, t := range c.List {
					es = append(es, t.Expression)
				}
				add(es...)
			}
		}
	}
	conditions(l.query.Select.Where)
	for _, j := range l.query.Select.Joins {
		conditions(j.On)
	}
	for _, h := range l.query.Select.Having {
		inside(h)
	}
	return said
}

// orderGroups gives the sort of the access a of a table the order of the groups.
func (a *access) orderGroups(o orderBy, groups groupOrder) {
	if a.order == sorted && o.explicit == 0 && len(a.by) == len(o.columns) {
		a.by = groups.of(a.by)
	}
}

// of gives the columns by of the terms of the GROUP BY in the order g.
func (g groupOrder) of(by []core.KeyColumn) []core.KeyColumn {
	by = slices.Clone(by)
	for i, t := range g.turned {
		by[i].Descending = t
	}
	if g.terms == nil {
		return by
	}
	var sorts []core.KeyColumn
	for _, t := range g.terms {
		sorts = append(sorts, by[t])
	}
	return sorts
}

// looped gives the order in which the loops of s over what the level reads, each table forward in its primary key and each body in
// its order, come to the groups of the terms, if SQLite can tell that they find the rows of each group together. The terms from the
// number written on repeat an earlier one. given reports whether SQLite knows that the column at the position p of a table, of the loop
// that begins at the position start, has one value for each row of the loops before. matched is how many of the terms in the order
// come from the loops, before those that they leave no choice. trusted is whether SQLite takes the rows for sorted by an [orderedResult] that is unsure. The columns of a table come in the order in which it stores them, those of its primary key
// and then the others. So SQLite knows it where the terms are the first of those of a table, in any order, and where a row of a table
// is a group of its own. A body ends the search: its ORDER BY has to have the terms that are left, one by one.
func (l *level) looped(s *scan, known func(p, start, loop int) bool, conditions []condition, terms []stmt.Expression, written int, trusted bool) (order groupOrder, matched int, ok bool) {
	of := columnPositions(s.table)
	reads := make([][]int, len(terms))
	for i, e := range terms {
		reads[i] = expressionPositions(e, of)
	}
	done := make([]bool, len(terms))
	turned := make([]bool, written)
	var by, rest []int
	// single is how many of the first of rest came before every one of by.
	single := 0
	starts, streams := []int{0}, []bool{s.streams}
	if s.join != nil {
		streams[0] = s.join.loops()[0].outer.streams
		for _, l := range s.join.loops() {
			starts, streams = append(starts, l.width()), append(streams, l.inner.streams)
		}
	}
	// apart is whether each row of the loops up to now is told apart from every other by the terms.
	apart := true
	for n := 0; n < len(starts) && apart && slices.Contains(done, false); n++ {
		start, end := starts[n], len(s.table.GetColumns())
		if n+1 < len(starts) {
			end = starts[n+1]
		}
		in := func(p int) bool { return p >= start && p < end }
		given := func(p int) bool { return known(p, start, n) }
		for i, e := range terms {
			if e.Kind == stmt.ExprColumn && in(reads[i][0]) && given(reads[i][0]) {
				done[i], rest = true, append(rest, i)
				if len(by) == 0 {
					single = len(rest)
				}
			}
		}
		if streams[n] {
			i := slices.Index(done, false)
			at := slices.IndexFunc(l.in, func(in *level) bool { return s.join == nil || in.item == n })
			if i < 0 || at < 0 || l.readsArms() {
				break
			}
			from, shows := l.in[at].arrivesFrom()
			for _, o := range from.orderedBy() {
				if i == len(terms) || terms[i].Kind != stmt.ExprColumn || !in(reads[i][0]) || !slices.Contains(o.results, shows(reads[i][0]-start)) || o.unsure && !trusted {
					break
				}
				if !done[i] {
					done[i], turned[i], by = true, o.descending, append(by, i)
				}
				i++
			}
			break
		}
		var stored []int
		for _, k := range s.table.GetPrimaryKey() {
			if in(int(k)) {
				stored = append(stored, int(k))
			}
		}
		key := len(stored)
		if slices.ContainsFunc(stored, func(p int) bool { return !given(p) }) {
			for p := start; p < end; p++ {
				if !slices.Contains(stored[:key], p) {
					stored = append(stored, p)
				}
			}
			// The search takes the first columns of the key that are given, or in a list.
			searched := true
			for j, p := range stored {
				if searched = searched && j < key; searched && given(p) {
					continue
				}
				searched = searched && slices.ContainsFunc(conditions, func(c condition) bool {
					return c.op == stmt.OpIn && c.position == p && (!c.match || c.on == n) && (c.listed() || c.set != nil && c.set.lateral == nil)
				})
				apart = apart && (j < key || !s.table.GetColumns()[p].GetNullable())
				i := slices.IndexFunc(terms, func(e stmt.Expression) bool { return e.Kind == stmt.ExprColumn && of[e.Column.Fold()] == p })
				if i < 0 || done[i] {
					apart = apart && j >= key
					break
				}
				done[i], by = true, append(by, i)
			}
		}
		for i := range terms {
			if apart && !done[i] && !slices.ContainsFunc(reads[i], func(p int) bool { return p >= end }) {
				done[i], rest = true, append(rest, i)
				if len(by) == 0 {
					single = len(rest)
				}
			}
		}
	}
	if slices.Contains(done, false) {
		return groupOrder{}, 0, false
	}
	repeats := func(i int) bool { return i >= written }
	by = slices.DeleteFunc(by, repeats)
	single = len(slices.DeleteFunc(slices.Clone(rest[:single]), repeats))
	return groupOrder{turned: turned, single: single, terms: append(by, slices.DeleteFunc(rest, repeats)...)}, len(by), true
}
