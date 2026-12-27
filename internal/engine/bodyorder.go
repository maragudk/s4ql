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
	// repeated are the terms that have the value of an earlier one.
	var repeated []stmt.Expression
	for i, n := range b.agg.GroupRepeated {
		repeated = append(repeated, slices.Repeat(b.agg.GroupBy[i:i+1], n)...)
	}
	terms := len(b.agg.GroupBy)
	// SQLite finds the rows of a group together for 63 terms at most.
	together := terms+len(repeated) < 64
	known := l.equalities(conditions)
	if together {
		if order, ok := l.looped(s, known, conditions, slices.Concat(b.agg.GroupBy, repeated), terms); ok {
			return order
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

// equality is what a condition says of the column at a position: that it is equal to an expression, or NULL.
type equality struct {
	column int
	// reads are the positions of the columns of the expression, and affinity is that of it as SQLite has it, or "" for none.
	reads    []int
	affinity string
	// other is the column that the expression is alone, or -1.
	other int
	// on is the number of the left join whose ON has the condition, from 1, or 0.
	on int
}

// equalities are what SQLite knows of the columns of a select when it looks for an order of its rows.
type equalities struct {
	all []equality
	// affinity gives that of the column at a position.
	affinity func(position int) string
}

// equal adds that the expressions x and y are equal in the rows of the join on, over a table with the columns of, with the
// result columns at the positions that to gives, or -1 for a column that stands for none.
func (q *equalities) equal(x, y stmt.Expression, on int, of map[string]int, to func(position int) int) {
	reads := func(e stmt.Expression) []int {
		positions := expressionPositions(e, of)
		for i, p := range positions {
			positions[i] = to(p)
		}
		return positions
	}
	for _, side := range [][2]stmt.Expression{{x, y}, {y, x}} {
		if side[0].Kind != stmt.ExprColumn || side[1].HasAggregate() || side[1].Kind == stmt.ExprSubquery {
			continue
		}
		e := equality{column: reads(side[0])[0], reads: reads(side[1]), other: -1, on: on}
		if e.column < 0 || slices.Contains(e.reads, -1) {
			continue
		}
		if e.affinity = castAffinity(side[1]); side[1].Kind == stmt.ExprColumn {
			e.other = e.reads[0]
			e.affinity = q.affinity(e.other)
		}
		q.all = append(q.all, e)
	}
}

// castAffinity is the affinity that SQLite gives the expression e, which is no column: that of a CAST, or "".
func castAffinity(e stmt.Expression) string {
	if e.Kind != stmt.ExprCall {
		return ""
	}
	return map[stmt.Function]string{stmt.FuncCastInteger: "INT", stmt.FuncCastReal: "REAL", stmt.FuncCastText: "TEXT", stmt.FuncCastBlob: "BLOB"}[e.Function]
}

// having adds what the expression e of the HAVING of a select says, if it has no column but the terms of its GROUP BY, and no aggregate.
func (q *equalities) having(e stmt.Expression, terms []stmt.Expression, of map[string]int, to func(position int) int) {
	switch {
	case e.Kind == stmt.ExprAnd:
		for _, o := range e.Operands {
			q.having(o, terms, of, to)
		}
	case e.HasAggregate(), slices.ContainsFunc(expressionPositions(e, of), func(p int) bool {
		return !slices.ContainsFunc(terms, func(t stmt.Expression) bool { return t.Kind == stmt.ExprColumn && of[t.Column.Fold()] == p })
	}):
	case e.Kind == stmt.ExprCompare && e.Operator == stmt.OpEqual, e.Kind == stmt.ExprIn && e.Operator == stmt.OpIn && len(e.Operands) == 2 && !e.Operands[1].HasColumn():
		q.equal(e.Operands[0], e.Operands[1], 0, of, to)
	case e.Kind == stmt.ExprIsNull && e.Operator == stmt.OpIsNull && e.Operands[0].Kind == stmt.ExprColumn:
		if p := to(of[e.Operands[0].Column.Fold()]); p >= 0 {
			q.all = append(q.all, equality{column: p, other: -1})
		}
	}
}

// tests adds what the condition c of the text of the join on says.
func (q *equalities) tests(c stmt.Condition, on int, of map[string]int, to func(position int) int) {
	x := c.Expression
	if c.Column != (stmt.Name{}) {
		x = stmt.Expression{Kind: stmt.ExprColumn, Column: c.Column}
	} else if c.TestsValue() {
		x = valueOfTerm(c.Tested)
	}
	switch {
	case c.Operator == stmt.OpEqual && c.Value.Subquery == 0 && c.Tested.Subquery == 0:
		q.equal(x, valueOfTerm(c.Value), on, of, to)
	case c.Operator == stmt.OpIn && len(c.List) == 1 && !c.List[0].Expression.HasColumn():
		q.equal(x, valueOfTerm(c.List[0]), on, of, to)
	case c.Operator == stmt.OpIsNull && x.Kind == stmt.ExprColumn:
		if p := to(of[x.Column.Fold()]); p >= 0 {
			q.all = append(q.all, equality{column: p, other: -1, on: on})
		}
	}
}

// valueOfTerm is the term t as an expression.
func valueOfTerm(t stmt.Term) stmt.Expression {
	switch {
	case t.Expression.Present():
		return t.Expression
	case t.Parameter > 0:
		return stmt.Expression{Kind: stmt.ExprParameter, Parameter: t.Parameter}
	}
	return stmt.Expression{Kind: stmt.ExprValue, Value: t.Value}
}

// affinity is that of the column at the position of the table of the level, as SQLite gives it to the column of a table and, of
// a body, to one that has it from there or from a CAST, or "".
func (l *level) affinity(position int) string {
	in, at := l.bodyOf(position)
	if in == nil {
		return strings.TrimPrefix(l.table.GetColumns()[position].GetType().String(), "TYPE_")
	}
	for in.compound() {
		in = in.in[0]
	}
	if p := in.columnOf(at); p >= 0 {
		return in.affinity(p)
	}
	if results := in.expanded(nameBugs{}).Results; at < len(results) {
		return castAffinity(results[at].Value.Expression)
	}
	return ""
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

// equalities gives what SQLite knows of the columns of the table of the level: from its conditions, from what its HAVING says
// without an aggregate, which SQLite tests before it groups, and from what the levels around it say of its result columns,
// which SQLite tests in it.
func (l *level) equalities(conditions []condition) *equalities {
	q := &equalities{affinity: l.affinity}
	for _, c := range conditions {
		if on := 0; c.position >= 0 && c.op == stmt.OpEqual && c.value != nil && c.constant == nil {
			if c.match {
				on = c.on
			}
			q.all = append(q.all, equality{column: c.position, other: -1, on: on})
		}
	}
	of, same := columnPositions(l.table), func(p int) int { return p }
	add := func(s *stmt.Select, of map[string]int, to func(position int) int) {
		for _, c := range s.Where {
			q.tests(c, 0, of, to)
		}
		for i, j := range s.Joins {
			for _, c := range j.On {
				if on := i + 1; j.Left {
					q.tests(c, on, of, to)
				} else {
					q.tests(c, 0, of, to)
				}
			}
		}
		if l.bugs.groupsKnowWhere {
			return
		}
		for _, h := range s.Having {
			q.having(h, s.GroupBy, of, to)
		}
	}
	add(l.query.Select, of, same)
	if l.bugs.groupsKnowWhere {
		return q
	}
	// to gives the column of the table of the level that a result column of in shows, or -1.
	to := l.columnOf
	for in := l; in.around != nil && !in.query.Select.Limited() && !in.held() && !slices.ContainsFunc(in.query.Select.Results, isWindow); in = in.around {
		out, shows := in.around, to
		if out.compound() {
			continue
		}
		if out.table == nil || in.item > 0 && in.item <= len(out.query.Select.Joins) && out.query.Select.Joins[in.item-1].Left {
			break
		}
		from := in
		read := func(p int) int {
			if body, at := out.bodyOf(p); body == from {
				return shows(at)
			}
			return -1
		}
		s := *out.query.Select
		// The ON of a left join says nothing of the rows before it.
		s.Joins = slices.Clone(s.Joins)
		for i := range s.Joins {
			if s.Joins[i].Left {
				s.Joins[i].On = nil
			}
		}
		add(&s, columnPositions(out.table), read)
		to = func(at int) int {
			if p := out.columnOf(at); p >= 0 {
				return read(p)
			}
			return -1
		}
	}
	return q
}

// one reports whether SQLite knows that the column at the position p of a table has one value for each row of the loops before
// it: the loop over the table is the number loop, from 0, and its columns are those from start on. The ON of a left join leaves
// out no row of an earlier table. SQLite reads an IN of one value as =.
func (q *equalities) one(p, start, loop int) bool {
	numeric := func(affinity string) bool { return affinity == "INT" || affinity == "REAL" }
	same := []int{p}
	for i := 0; i < len(same); i++ {
		affinity := q.affinity(same[i])
		for _, e := range q.all {
			if e.column != same[i] || e.on > 0 && e.on != loop {
				continue
			}
			if !slices.ContainsFunc(e.reads, func(p int) bool { return p >= start }) && (e.affinity == "" || e.affinity == affinity) {
				return true
			}
			if e.other >= 0 && e.on == 0 && !slices.Contains(same, e.other) && (e.affinity == affinity || numeric(e.affinity) && numeric(affinity)) {
				same = append(same, e.other)
			}
		}
	}
	return false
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
// number written on repeat an earlier one. The columns of a table come in the order in which it stores them, those of its primary key
// and then the others. So SQLite knows it where the terms are the first of those of a table, in any order, and where a row of a table
// is a group of its own. A body ends the search: its ORDER BY has to have the terms that are left, one by one.
func (l *level) looped(s *scan, known *equalities, conditions []condition, terms []stmt.Expression, written int) (groupOrder, bool) {
	of := columnPositions(s.table)
	reads := make([][]int, len(terms))
	for i, e := range terms {
		reads[i] = expressionPositions(e, of)
	}
	done := make([]bool, len(terms))
	turned := make([]bool, written)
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
		in := func(p int) bool { return p >= start && p < end }
		given := func(p int) bool { return known.one(p, start, n) }
		for i, e := range terms {
			if e.Kind == stmt.ExprColumn && in(reads[i][0]) && given(reads[i][0]) {
				done[i], rest = true, append(rest, i)
			}
		}
		if streams[n] {
			i := slices.Index(done, false)
			at := slices.IndexFunc(l.in, func(in *level) bool { return s.join == nil || in.item == n })
			if i < 0 || at < 0 || written < len(terms) {
				break
			}
			for _, o := range l.in[at].orderedBy() {
				if i == len(terms) || terms[i].Kind != stmt.ExprColumn || reads[i][0] != start+o.result {
					break
				}
				if !done[i] {
					done[i], turned[i], order = true, o.descending, append(order, i)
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
		return groupOrder{}, false
	}
	return groupOrder{turned: turned, terms: slices.DeleteFunc(append(order, rest...), func(i int) bool { return i >= written })}, true
}
