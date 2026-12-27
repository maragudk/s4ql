package engine

import (
	"context"
	"iter"
	"slices"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// The order of the rows of a select that another select reads.
//
// It shows where the select around it adds the rows up, or gives one of several that are equal, which can be 0.0 or -0.0. The
// readings are settled there, as [reading.settle] says, and the rows then come in the order that SQLite gives them, where no
// index of a table can change that:
//
//   - A DISTINCT gives its rows in the order in which the first of each came: see [level.arrives].
//   - A GROUP BY gives its groups ascending by its terms, but for three cases, which [build.groupsOf] has: where the
//     loops over the tables find the rows of each group together, the groups come as the loops find them; a body whose
//     ORDER BY keeps the rows of each group together gives them its order; and an arm of a compound takes the directions of the
//     ORDER BY of the compound where that has as many terms as the GROUP BY, whatever they are.
//   - A select with a row_number() gives its rows in the order of the window: see [build.windowRows].

// arrives reports whether the rows of the DISTINCT of the level have to come in the order in which the first of each came: the
// level is no statement, and nothing sorts its rows. A count sees no order, but another place that reads a shared body can.
func (l *level) arrives(d *distinct) bool {
	if l == nil || l.last || d.union || d.items == nil || l.query.Select.OrderBy != nil {
		return false
	}
	if l.around.compound() {
		return !l.sorted
	}
	if l.held() {
		return true
	}
	a, _ := l.around.query.aggregate()
	return a == nil || a.GroupBy != nil || slices.ContainsFunc(a.Aggregates, func(t AggregateTerm) bool {
		return t.Aggregate != stmt.AggCountStar && t.Aggregate != stmt.AggCount && t.Aggregate != stmt.AggCountDistinct
	})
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

// orderedResult is a result column that orders the rows of a body, from 0.
type orderedResult struct {
	result     int
	descending bool
}

// orderedBy gives the result columns that the rows of the level come sorted by, up to the first term of its ORDER BY that is
// none.
func (l *level) orderedBy() []orderedResult {
	s := l.query.Select
	var by []orderedResult
	if l.compound() {
		of := columnPositions(l.from)
		for _, c := range s.OrderBy {
			by = append(by, orderedResult{of[c.Name.Fold()], c.Descending})
		}
		for i := range l.from.GetColumns() {
			if (s.Distinct || mixed(s)) && !slices.ContainsFunc(by, func(o orderedResult) bool { return o.result == i }) {
				by = append(by, orderedResult{result: i})
			}
		}
		return by
	}
	for _, c := range s.OrderBy {
		at := -1
		switch {
		case c.Position > 0:
			at = c.Position - 1
		case c.Result > 0 && l.list != nil && c.Result <= len(l.list.starts):
			at = l.list.starts[c.Result-1]
		case !c.Expression.Present():
			at = l.resultNamed(c.Name)
		}
		if at < 0 {
			break
		}
		by = append(by, orderedResult{at, c.Descending})
	}
	return by
}

// groupOrder is the order in which the groups of a body come.
type groupOrder struct {
	// turned is, for each term of the GROUP BY, whether the groups come descending by it, or nil if they do by none.
	turned []bool
	// terms are the numbers of the terms in the order in which they sort, or nil for that of the text.
	terms []int
}

// groupsOf gives the order of the groups of the level. The scan s has the rows that the conditions leave.
func (b build) groupsOf(s *scan, conditions []condition) groupOrder {
	l := b.level
	if l == nil || l.last || b.how.bugs.bodyGroupsAscend {
		return groupOrder{}
	}
	of := columnPositions(s.table)
	// repeated are the terms that have the value of an earlier one.
	var repeated []stmt.Expression
	for i, n := range b.agg.GroupRepeated {
		repeated = append(repeated, slices.Repeat(b.agg.GroupBy[i:i+1], n)...)
	}
	at := func(i int) int {
		if e := b.agg.GroupBy[i]; e.Kind == stmt.ExprColumn {
			return of[e.Column.Fold()]
		}
		return -1
	}
	terms := len(b.agg.GroupBy)
	// SQLite finds the rows of a group together for 63 terms at most.
	together := terms+len(repeated) < 64
	if first := l.firstBody(s); first != nil && together && repeated == nil {
		// SQLite takes a term that = gives one value for sorted, and matches the others with the ORDER BY of the body one by one.
		done, turned := make([]bool, terms), make([]bool, terms)
		for i := range done {
			done[i] = at(i) >= 0 && oneValue(conditions, at(i), 0, 0)
		}
		i := max(slices.Index(done, false), 0)
		for _, o := range first.orderedBy() {
			if i == terms || at(i) != o.result {
				break
			}
			done[i], turned[i] = true, o.descending
			i++
		}
		if !slices.Contains(done, false) {
			return groupOrder{turned: turned}
		}
	}
	if together {
		if by := loopedTerms(s, conditions, slices.Concat(b.agg.GroupBy, repeated)); by != nil {
			return groupOrder{terms: slices.DeleteFunc(by, func(i int) bool { return i >= terms })}
		}
	}
	c := l.around
	if !c.compound() {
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
	if n != terms+len(repeated) {
		return groupOrder{}
	}
	turned := make([]bool, terms)
	for i := range turned {
		place := i
		if repeated != nil {
			place = b.agg.GroupPlaces[i]
		}
		turned[i] = place < len(by) && by[place].Descending
	}
	return groupOrder{turned: turned}
}

// firstBody gives the level of the body that the scan s, or the first loop of its join, reads, or nil.
func (l *level) firstBody(s *scan) *level {
	if s.join == nil {
		if s.streams && len(l.in) == 1 {
			return l.in[0]
		}
		return nil
	}
	if i := slices.IndexFunc(l.in, func(in *level) bool { return in.item == 0 }); i >= 0 && s.join.first().outer.streams {
		return l.in[i]
	}
	return nil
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

// loopedTerms gives the terms of a GROUP BY in the order in which the loops of s over its tables, each forward in its primary key,
// come to their groups, if SQLite can tell that they find the rows of each group together, or nil. The columns of a table
// come in the order in which it stores them, those of its primary key and then the others. So SQLite knows it where the terms
// are the first of those of a table, in any order, and where a row of a table is a group of its own.
func loopedTerms(s *scan, conditions []condition, terms []stmt.Expression) []int {
	of := columnPositions(s.table)
	reads := make([][]int, len(terms))
	for i, e := range terms {
		reads[i] = expressionPositions(e, of)
	}
	done := make([]bool, len(terms))
	var order, rest []int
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
		if streams[n] {
			return nil
		}
		in := func(p int) bool { return p >= start && p < end }
		given := func(p int) bool { return oneValue(conditions, p, start, n) }
		for i, e := range terms {
			if e.Kind == stmt.ExprColumn && in(reads[i][0]) && given(reads[i][0]) {
				done[i], rest = true, append(rest, i)
			}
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
				searched = searched && slices.ContainsFunc(conditions, func(c condition) bool { return c.op == stmt.OpIn && c.position == p && (!c.match || c.on == n) })
				apart = apart && (j < key || !s.table.GetColumns()[p].GetNullable())
				i := slices.IndexFunc(terms, func(e stmt.Expression) bool { return e.Kind == stmt.ExprColumn && of[e.Column.Fold()] == p })
				if i < 0 || done[i] {
					apart = apart && j >= key
					break
				}
				done[i], order = true, append(order, i)
			}
		}
		for i := range terms {
			if apart && !done[i] && !slices.ContainsFunc(reads[i], func(p int) bool { return p >= end }) {
				done[i], rest = true, append(rest, i)
			}
		}
	}
	if slices.Contains(done, false) {
		return nil
	}
	return append(order, rest...)
}
