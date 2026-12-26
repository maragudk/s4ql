package engine

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"maps"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/sqlerr"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// A common table expression and a subquery alone in FROM: a select whose FROM is the rows of another
// select, its body, which can have a body of its own. Each select of such a chain is a level, the
// innermost first.
//
// The levels are checked alone, each over a table that has the result columns of the level before it,
// so that every error and every advice has the names that the text has there. SQLite finds every table
// and expands every * of a statement before it looks up any other name, and takes a body before the
// select around it each time, and so does [buildBodies]: the tables of every level, then the names of
// every level, and then the lengths, the types, and the orders of every level.
//
// Then the levels run in one of two ways, which [merges] decides from the text alone:
//
//   - A plain body is merged into the select around it. The conditions of the body come first, then
//     those of the select, and the columns and the expressions of the body stand where the select names
//     them. The merged select is the statement that one would write by hand, so a condition of
//     the outer select on a key finds its rows by the key.
//   - Any other body is streamed. It runs as the statement that it is, in its own order, and the
//     select around it takes each row as it comes: its conditions filter them, and its ORDER BY,
//     DISTINCT, and GROUP BY sort them in a spool under the budget of the statement. The body starts
//     when its first row is asked for, so a select that asks for none, as one of LIMIT 0, runs
//     nothing of it, and a LIMIT stops it.

// Body is the plan of a common table expression or a subquery in FROM, which the scan of the query
// that has it reads in place of a table.
type Body struct {
	// Name of a common table expression, as WITH declares it, or the zero Name.
	Name stmt.Name
	// Offset of the SELECT of the body in the text.
	Offset int
	// Columns name the result columns of Query by their position, or nil.
	Columns []stmt.Name
	Query   *Query
	// Arms are the other selects of a compound, whose rows come after those of Query, in their order.
	Arms []Arm
	// Merged is whether the query around the body holds it, and otherwise it streams the rows of the
	// body.
	Merged bool
	// weight is the size of the largest expression of a result column of the body, with those of the
	// bodies that are merged into it.
	weight int
	// constants are the names of the result columns that have no column in them, and tests those of the
	// comparisons, tests for NULL, and IN, also where a body that is merged into this one computes them.
	// sure is whether those are all of them, whatever the tables.
	constants, tests map[string]bool
	sure             bool
}

// bodyOf the select s, whose body it plans, or nil.
func bodyOf(s *stmt.Select) *Body {
	if s.Body == nil {
		return nil
	}
	inner := s.Body.Select
	b := &Body{Name: s.Body.Name, Offset: inner.Span.Start, Columns: s.Body.Columns, Query: selectOf(inner), weight: 1}
	b.Query.Select = inner
	if s.Compound {
		for _, a := range s.Body.Arms {
			q := selectOf(a.Select)
			q.Select = a.Select
			b.Arms = append(b.Arms, Arm{Operator: a.Operator(), Offset: a.Offset, Query: q})
		}
		return b
	}
	if in := b.Query.Body; in != nil && in.Merged {
		b.weight = in.weight
	}
	largest := 1
	for _, r := range inner.Results {
		largest = max(largest, expressionSize(r.Value.Expression))
	}
	b.weight *= largest
	size := 1
	each := func(e stmt.Expression) { size = max(size, expressionSize(e)) }
	for _, r := range s.Results {
		each(r.Value.Expression)
	}
	for _, c := range leavesOf(s.Where) {
		each(c.Expression)
		each(c.Tested.Expression)
		each(c.Value.Expression)
		for _, e := range c.List {
			each(e.Expression)
		}
	}
	for _, e := range slices.Concat(s.GroupBy, s.Having) {
		each(e)
	}
	for _, c := range s.OrderBy {
		each(c.Expression)
	}
	b.special(s.Body)
	// A select streams its body where an expression would have more than 1,000 columns, literals, and
	// operators, SQLite's limit on the depth of one.
	b.Merged = b.merges(s) && b.weight*size <= 1000
	return b
}

// leavesOf the conditions, in the order of the text, as [leaves] gives those of a plan.
func leavesOf(conditions []stmt.Condition) []stmt.Condition {
	var ls []stmt.Condition
	for _, c := range conditions {
		if c.Sides == nil {
			ls = append(ls, c)
			continue
		}
		for _, side := range c.Sides {
			ls = append(ls, leavesOf(side)...)
		}
	}
	return ls
}

func expressionSize(e stmt.Expression) int {
	n := 1
	for _, o := range e.Operands {
		n += expressionSize(o)
	}
	return n
}

// special finds the constants and the tests of the body, whose select is in s.
func (b *Body) special(s *stmt.Body) {
	b.constants, b.tests = map[string]bool{}, map[string]bool{}
	within := &Body{}
	if in := b.Query.Body; in != nil && in.Merged {
		within = in
	}
	star := false
	for i, r := range listOf(s.Select) {
		if r.Star {
			star = true
			maps.Copy(b.constants, within.constants)
			maps.Copy(b.tests, within.tests)
			continue
		}
		e, column := r.Value.Expression, r.Column != (stmt.Name{})
		constant := !column && !e.HasColumn() || oneOf(r.Column, within.constants)
		test := slices.Contains([]stmt.ExpressionKind{stmt.ExprCompare, stmt.ExprIsNull, stmt.ExprIn, stmt.ExprLike}, e.Kind) || oneOf(r.Column, within.tests)
		if !constant && !test {
			continue
		}
		name := r.Alias.Value
		switch {
		case i < len(s.Columns):
			name = s.Columns[i].Value
		case r.Alias == (stmt.Name{}):
			name = r.Text + r.Column.Value
		}
		if f := fold(name); f == "true" || f == "false" {
			// Its name is that of its number, as [bodyTable] says.
			return
		}
		if constant {
			b.constants[fold(name)] = true
		} else {
			b.tests[fold(name)] = true
		}
	}
	if star && s.Columns != nil && len(b.constants)+len(b.tests) > 0 {
		// Which name of the list each value has depends on the table.
		return
	}
	b.sure = true
}

// listOf the select s: its select list, whichever of its two forms it has.
func listOf(s *stmt.Select) []stmt.ResultColumn {
	if s.Results != nil {
		return s.Results
	}
	if s.Columns == nil {
		return []stmt.ResultColumn{{Star: true}}
	}
	var results []stmt.ResultColumn
	for _, n := range s.Columns {
		results = append(results, stmt.ResultColumn{Column: n})
	}
	return results
}

// merges reports whether the select s can hold its body: the body has a FROM, and no aggregate, GROUP
// BY, DISTINCT, or LIMIT, and no window function, which sees the rows before the conditions of s. Such a
// body is streamed all the same where the merged select would be one that s4ql does not run or that means
// something else:
//
//   - s names a value of the body that has no column, a literal, a parameter, or EXISTS, elsewhere than
//     alone in its select list, or has DISTINCT or an aggregate beside one,
//   - s has a comparison, a test for NULL, IN, or LIKE of the body in a condition or as an operand, or
//   - s calls an aggregate of randomblob, of which two could become the same call.
func (b *Body) merges(s *stmt.Select) bool {
	body := s.Body.Select
	if !body.HasTable() || body.HasAggregate() || body.GroupBy != nil || body.Having != nil || body.Distinct || body.Limited() || body.HasWindow() {
		return false
	}
	aggregated := s.GroupBy != nil || s.HasAggregate()
	if aggregated && slices.ContainsFunc(collectAggregates(s.Results, s.Having, s.OrderBy), func(t AggregateTerm) bool { return t.Argument.Random() }) {
		return false
	}
	constants, tests, ok := b.constants, b.tests, b.sure
	if !ok {
		return false
	}
	if len(constants)+len(tests) == 0 {
		return true
	}
	if len(constants) > 0 && (s.Distinct || aggregated) {
		return false
	}
	// in reports whether an operand of e is one of them.
	var in func(stmt.Expression) bool
	in = func(e stmt.Expression) bool {
		return slices.ContainsFunc(e.Operands, func(o stmt.Expression) bool {
			return oneOf(o.Column, constants) || e.Kind != stmt.ExprAggregate && oneOf(o.Column, tests) || in(o)
		})
	}
	compared := func(t stmt.Term) bool {
		return oneOf(t.Expression.Column, constants) || oneOf(t.Expression.Column, tests) || in(t.Expression)
	}
	for _, c := range leavesOf(s.Where) {
		if oneOf(c.Column, constants) || oneOf(c.Column, tests) || in(c.Expression) || compared(c.Tested) || compared(c.Value) || slices.ContainsFunc(c.List, compared) {
			return false
		}
	}
	for _, r := range s.Results {
		if in(r.Value.Expression) {
			return false
		}
	}
	starred := slices.ContainsFunc(s.Results, func(r stmt.ResultColumn) bool { return r.Star })
	for _, c := range s.OrderBy {
		if len(constants) > 0 && (c.Position != 0 || c.Result > 0 && starred) {
			// Only the columns of the * tell which result column the term is.
			return false
		}
		n := c.Name
		if c.Result > 0 {
			n = s.Results[c.Result-1].Column
		}
		if oneOf(n, constants) || in(c.Expression) {
			return false
		}
	}
	return !slices.ContainsFunc(slices.Concat(s.GroupBy, s.Having), in)
}

// oneOf reports whether the column n of a body can be one of the names. Every name with a colon can,
// since a name that the body has twice gets a number after one.
func oneOf(n stmt.Name, names map[string]bool) bool {
	return n != (stmt.Name{}) && len(names) > 0 && (names[fold(n.Value)] || strings.Contains(n.Value, ":"))
}

// stage of the build of a level, at which [build.node] stops with [errStage].
type stage int

const (
	// stageAll builds the source of the rows.
	stageAll stage = iota
	// stageTables has the tables.
	stageTables
	// stageNames has looked up every name.
	stageNames
	// stagePrepared has every error that SQLite gives before it has the arguments.
	stagePrepared
	// stageChecks has checked the lengths, the types, and the order under a LIMIT.
	stageChecks
	// stagePlanned has the lookup of a join.
	stagePlanned
)

var errStage = errors.New("engine: the build of a level stops at its stage")

// level of a chain of bodies, or of the selects of a segment of it, which are merged into one.
type level struct {
	query *Query
	// from is the table of the rows that the level reads in place of a table, or nil. unkeyed names what
	// tells its rows apart that it does not show, or is nil, shown are the columns of from that are the
	// rest of that key, and deep is whether a body inside that of the level does not show it either.
	from    *s4qlpb.CreateTable
	unkeyed []keyName
	shown   []uint32
	deep    bool
	// body gives the rows of from, or nil while the level is checked.
	body *lazy
	// in are the levels whose rows the level reads: none for one with a table, that of its body, or, for
	// a compound, those of its arms in the order of the text. around is the level that reads this one, if
	// any, and first whether this one is the only one or the first arm there.
	in     []*level
	around *level
	first  bool
	// next is the arm after this one in the text of a compound, or nil, and operator the one between
	// them, at the offset.
	next     *level
	operator string
	// types of the result columns, and within those of the columns of from, or nil without a body.
	types  []columnTypes
	within []columnTypes
	// refused is what is not supported in the GROUP BY of the level, or nil.
	refused *stmt.NotSupportedError
	// streams is whether a subquery of the level names a column of its body, which is not merged then.
	streams bool
	// last is whether the rows of the level are those of the statement, and hidden the number of its
	// last columns that only sort its rows.
	last   bool
	hidden int
	bugs   bugs
	// stands is the min or max of the text that decides on the row that stands for a group once SQLite has written
	// the bodies into the level, or the zero Expression if it is the one that the plan of the level has.
	stands stmt.Expression
	// planted are the arms with a planted bug of a compound, or nil.
	planted *plantedArms
	// taken is the LIMIT of its body that the planted bugs move to the level, or nil.
	taken *int64
	// counted is the LIMIT around the level by which the planted bug bodyTotalLimited bounds its count(*)
	// over (), or nil.
	counted *int64

	// stage at which the build of the level stops, and what it has there: the table that the level
	// reads, with its scope, and its select list.
	stage stage
	table *s4qlpb.CreateTable
	list  *resultList
	// columns as SQLite gives them for the statement: with the declared type of the column of the table
	// that each comes from.
	columns []Column
}

// reached reports whether the build of the level stops at the stage at, where it has the table t and
// the select list.
func (l *level) reached(at stage, t *s4qlpb.CreateTable, list *resultList) bool {
	if l == nil || l.stage != at {
		return false
	}
	l.table, l.list = t, list
	return true
}

// check the level up to the stage at.
func (b build) check(ctx context.Context, l *level, at stage) error {
	l.stage = at
	b.level, b.subs = l, newSubqueries(l.query.Subqueries).plant(b.how.bugs)
	b.env.Set = b.boundSet
	_, err := b.node(ctx, l.query.Root)
	l.stage = stageAll
	switch err {
	case errStage:
		return nil
	case nil:
		return internalError("a level that was built at the stage %v", at)
	}
	return l.adviceOfArms(err)
}

// buildBodies builds the query q with a body, as the comment above says, with the reading of the query
// itself, which holds those of the bodies that it streams.
func (b build) buildBodies(ctx context.Context, q *Query) (source, error) {
	root := levelsOf(q)
	if err := b.unshadow(ctx, root); err != nil {
		return nil, err
	}
	levels := root.each()
	for _, l := range levels {
		if err := b.check(ctx, l, stageTables); err != nil {
			return nil, err
		}
		if l.first {
			l.around.bugs = b.how.bugs
			if err := l.show(l.around); err != nil {
				return nil, err
			}
		}
	}
	for _, l := range levels {
		if err := l.orderCompound(); err != nil {
			return nil, err
		}
		if err := b.check(ctx, l, stageNames); err != nil {
			return nil, err
		}
		l.columns = slices.Clone(l.list.columns)
		for c := range l.columns {
			of := func(position int) string {
				if l.in != nil {
					return l.in[0].declaringArm().columns[position].DeclType
				}
				return typeName(l.table.GetColumns()[position].GetType())
			}
			l.columns[c].DeclType = ""
			// The value of a window function has a place after the columns of the table.
			if it := l.list.items[c]; it.position >= 0 && it.position < len(l.table.GetColumns()) {
				l.columns[c].DeclType = of(it.position)
			} else if it.scalar {
				l.columns[c].DeclType = it.subquery.declType(l.table, of)
			}
		}
		if l.compound() {
			l.columns = l.namedArm().columns
		}
		if err := l.sameWidth(); err != nil {
			return nil, err
		}
	}
	for _, l := range levels {
		if err := b.check(ctx, l, stagePrepared); err != nil {
			return nil, err
		}
	}
	if err := b.unreadLengths(); err != nil {
		return nil, err
	}
	b.unread = nil
	for _, l := range levels {
		if err := b.check(ctx, l, stageChecks); err != nil {
			return nil, err
		}
		if l.around == nil {
			continue
		}
		l.describe(l.around)
		if l.first && l.around.compound() {
			if err := l.around.joinArms(); err != nil {
				return nil, err
			}
		}
	}
	for _, l := range levels {
		if err := l.randomTwice(); err != nil {
			return nil, err
		}
		if l.in != nil && !l.compound() && l.query.Select.GroupExtremum.Present() {
			calls := l.expanded(l.bugs.nameBugs).Extrema()
			written, small := l.writtenCalls(calls)
			switch last := stmt.LastNew(calls); {
			case small && calls != nil:
				l.stands = calls[stmt.LastNew(written)]
			case last > 0 && l.query.Select.HasWindow() && slices.ContainsFunc(l.query.Select.GroupBy, func(e stmt.Expression) bool { return e.Kind != stmt.ExprColumn }):
				// The columns of the body in an expression of the GROUP BY are computed from the row that the call decides
				// on, and one can fail for one row of the group and not for another.
				return nil, &stmt.NotSupportedError{What: "min or max of a value with more than 1,000 parts beside another, with an expression in GROUP BY and a window function; leave out one", Offset: calls[last].Span.Start}
			}
		}
	}
	bodies := root.bodies()
	segments := mergeLevels(root, b.how.bugs)
	plantBodies(segments, b.how.bugs)
	plantCompounds(segments, b.how.bugs)
	for _, l := range segments.each() {
		// A merged segment is planned again from its text.
		var err error
		if l.query.Subqueries, err = resolvedSubqueries(ctx, b.r, l.query.Subqueries, b.how.bugs.nameBugs); err != nil {
			return nil, err
		}
	}
	for _, l := range segments.each() {
		if l.last {
			break
		}
		if err := b.check(ctx, l, stagePlanned); err != nil {
			return nil, err
		}
	}
	src, err := b.stream(ctx, segments)
	if err != nil {
		return nil, err
	}
	return &named{source: src, as: root.columns, bodies: bodies}, nil
}

// bodies says how each body of the level and of those in it runs, the innermost first, and those of each arm of
// a compound after those of the arm before it.
func (l *level) bodies() []string {
	var how []string
	for _, in := range l.in {
		how = append(how, in.bodies()...)
	}
	switch {
	case l.in == nil || l.compound():
		return how
	case l.query.Body.Merged:
		return append(how, "merged")
	}
	return append(how, "streamed")
}

// levelsOf the query q, which is the statement: its level, with those of its body in it.
func levelsOf(q *Query) *level {
	var next *level
	var of func(q *Query) *level
	of = func(q *Query) *level {
		l := &level{query: q}
		if q.Body == nil {
			return l
		}
		l.in = make([]*level, 1+len(q.Body.Arms))
		for i := len(q.Body.Arms); i >= 0; i-- {
			query := q.Body.Query
			if i > 0 {
				query = q.Body.Arms[i-1].Query
			}
			if !l.compound() {
				// The arms of a compound in it are none of the one that q is in.
				outer := next
				next = nil
				l.in[i] = of(query)
				next = outer
			} else if l.in[i] = of(query); !l.in[i].compound() {
				l.in[i].next, next = next, l.in[i]
			}
			if i > 0 {
				next.operator = q.Body.Arms[i-1].Operator
			}
			l.in[i].around, l.in[i].first = l, i == 0
		}
		return l
	}
	root := of(q)
	root.last = true
	return root
}

// each level in and around l, each after those in it, and the arms of a compound from the last to the first,
// which is the order in which SQLite looks up the names of a statement.
func (l *level) each() []*level {
	var levels []*level
	for _, in := range slices.Backward(l.in) {
		levels = append(levels, in.each()...)
	}
	return append(levels, l)
}

// mergeLevels gives the segments of the level l and those in it: each level that streams its body, with the
// levels that hold it merged into it.
func mergeLevels(l *level, bugs bugs) *level {
	in := make([]*level, len(l.in))
	for i := range l.in {
		in[i] = mergeLevels(l.in[i], bugs)
	}
	if l.query.Body == nil || !l.query.Body.Merged {
		if l.in != nil {
			l.in = in
		}
		return l
	}
	inner := in[0]
	body := inner.expanded(bugs.nameBugs)
	// An inner join that was merged before has its ON there, and no join is without a condition.
	if bugs.bodyConditionDropped && !slices.ContainsFunc(body.Joins, func(j stmt.Join) bool { return len(j.On) == 0 }) {
		body.Where = nil
	}
	s, hidden := l.expanded(bugs.nameBugs).Merge(body, l.columnNames())
	if l.stands.Present() {
		// The names of its operand are those of the body, as in the rest of the select.
		alone := &stmt.Select{Results: []stmt.ResultColumn{{Value: stmt.Term{Expression: l.stands}}}}
		alone, _ = alone.Merge(body, l.columnNames())
		s.GroupExtremum = alone.Results[0].Value.Expression
	}
	plantCarried(s, l.expanded(bugs.nameBugs), body, l.columnNames(), bugs)
	if n := len(s.Where) - len(l.query.Select.Where); bugs.bodyConditionLast {
		s.Where = slices.Concat(s.Where[n:], s.Where[:n])
	}
	q := queryOf(s)
	q.Joins, q.Subqueries, q.Select = len(s.Joins), subqueriesOf(s.Subqueries), s
	// The merged level has the table of the level that it holds, by whose names it is written.
	return &level{query: q, from: inner.from, unkeyed: inner.unkeyed, bugs: inner.bugs, table: inner.table, in: inner.in, last: l.last, hidden: hidden}
}

// extremum is the number, from 1, of the term of a that decides on the row that stands for a group of the level, or 0.
func (l *level) extremum(a *Aggregate) int {
	if l == nil || !l.stands.Present() || l.bugs.carriedGroupWritten {
		return a.Extremum
	}
	stands := l.stands
	for _, e := range aggregateCalls(l.query.Select) {
		if e.Span == stands.Span {
			// The names of its operand are those of the text, as in a.
			stands = e
		}
	}
	if i := aggregateTermIndex(a.Aggregates, aggregateTermOf(stands)); i >= 0 {
		return i + 1
	}
	return a.Extremum
}

// stream the rows of the segment l, which reads those of the segments in it as they come.
func (b build) stream(ctx context.Context, l *level) (source, error) {
	var bodies []*lazy
	for i, before := range l.in {
		inner := b
		inner.how = b.how.ofBody(i)
		body := &lazy{how: inner.how, tables: before.textTables(), grouped: before.query.Select.GroupBy != nil, build: func(ctx context.Context) (source, error) { return inner.stream(ctx, before) }}
		if bugs := b.how.bugs; bugs.bodyTurned && inner.how.backward && before.query.Select.OrderBy != nil {
			body.build = func(ctx context.Context) (source, error) {
				src, err := inner.stream(ctx, before)
				return &turned{source: src}, err
			}
		}
		if b.how.bugs.bodyStarts {
			if err := body.start(ctx); err != nil {
				return nil, err
			}
		}
		bodies = append(bodies, body)
	}
	switch {
	case len(bodies) > 1:
		l.body = &lazy{how: b.how, arms: bodies, build: func(context.Context) (source, error) { return l.plant(bodies, b.how.bugs), nil }}
	case bodies != nil:
		l.body = bodies[0]
	}
	b.level, b.subs = l, newSubqueries(l.query.Subqueries).plant(b.how.bugs)
	b.env.Set = b.boundSet
	src, err := b.node(ctx, l.query.Root)
	if err != nil || l.hidden == 0 {
		return src, err
	}
	return &shortened{source: src, n: len(src.columns()) - l.hidden}, nil
}

// ofBody is the reading of the body that the query streams, or of the arm i of a compound, or one forward where
// r has none for it.
func (r reading) ofBody(i int) reading {
	in := reading{path: r.path, bugs: r.bugs, e: r.e, observe: r.observe}
	switch {
	case i == 0 && r.body != nil:
		in = *r.body
	case i > 0 && i <= len(r.arms):
		in = r.arms[i-1]
	}
	in.usage, in.sets, in.outside, in.aggSubOutside = r.usage, r.sets, r.outside, r.aggSubOutside
	if r.bugs.bodyUncharged || r.bugs.unionUncharged && r.arms != nil {
		in.usage = &core.SpoolUsage{}
	}
	return in
}

// unreadLengths gives SQLite's `string or blob too big` for an argument of a common table expression
// that nothing reads, which SQLite binds as any other.
func (b build) unreadLengths() error {
	for _, n := range b.unread {
		if n < 1 || n > len(b.args) {
			return internalError("the parameter %v of a statement with %v arguments", n, len(b.args))
		}
		if err := checkLength(b.args[n-1], b.limit); err != nil {
			return err
		}
	}
	return nil
}

// flattened reports whether the select has a table, and no aggregate, GROUP BY, DISTINCT, LIMIT, or window function: as a
// body, SQLite writes it into the select around it.
func flattened(s *stmt.Select) bool {
	return s.HasTable() && !s.Compound && !s.HasAggregate() && s.GroupBy == nil && s.Having == nil && !s.Distinct && !s.Limited() && !s.HasWindow()
}

// randomTwice refuses two aggregates of the level that call randomblob and differ only in the names that its body
// gives to one value, as min(randomblob(a)) and min(randomblob(b)) over `select k as a, k as b from t`. SQLite
// compares them with the values of the body in place of the names, by [stmt.Expression.Same], and then computes one
// aggregate for both, as it does for one that the text repeats, which the statement pass refuses.
func (l *level) randomTwice() error {
	random := func(s *stmt.Select) []stmt.Expression {
		return slices.DeleteFunc(aggregateCalls(s), func(e stmt.Expression) bool { return !e.Random() })
	}
	if l.query.Body == nil || l.compound() || len(random(l.query.Select)) < 2 || l.bugs.bodyRandomTwice {
		return nil
	}
	calls, small := l.writtenCalls(random(l.expanded(l.bugs.nameBugs)))
	for i, e := range calls {
		if slices.ContainsFunc(calls[:i], func(c stmt.Expression) bool {
			// The planted bug forgets which of the two the body gives.
			return c.Same(e) || (!small && c.HasColumn() && e.HasColumn() || l.bugs.bodyRandomWritten && c.Operands[0].Equal(e.Operands[0])) && c.Aggregate == e.Aggregate
		}) {
			return &stmt.NotSupportedError{What: "duplicate aggregate with randomblob, over a CTE or a subquery in FROM that gives one value two names", Offset: e.Span.Start}
		}
	}
	return nil
}

// aggregateCalls gives the calls of aggregates in the select list, the HAVING, and the ORDER BY of s, each place in the
// text once.
func aggregateCalls(s *stmt.Select) []stmt.Expression {
	var calls []stmt.Expression
	var walk func(stmt.Expression)
	walk = func(e stmt.Expression) {
		if e.Kind == stmt.ExprAggregate && !slices.ContainsFunc(calls, func(c stmt.Expression) bool { return c.Span == e.Span }) {
			calls = append(calls, e)
		}
		for _, o := range e.Operands {
			walk(o)
		}
	}
	for _, r := range s.Results {
		walk(r.Value.Expression)
	}
	for _, e := range s.Having {
		walk(e)
	}
	for _, c := range s.OrderBy {
		walk(c.Expression)
	}
	return calls
}

// writtenCalls gives the calls of the level with the values of its body in place of their names, and whether each of the
// values has at most 1,000 parts, as [level.written] does.
func (l *level) writtenCalls(calls []stmt.Expression) ([]stmt.Expression, bool) {
	var results []stmt.ResultColumn
	for _, e := range calls {
		results = append(results, stmt.ResultColumn{Value: stmt.Term{Expression: e}})
	}
	s, small := l.written(results)
	written := slices.Clone(calls)
	for i := range written {
		written[i] = s.Results[i].Value.Expression
	}
	return written, small
}

// written is a select of the results alone, which are those of the level, with the values of its body in place of their
// names, and so on inward, as SQLite writes them. It reports whether each value has at most 1,000 parts, without which
// it is not written further.
func (l *level) written(results []stmt.ResultColumn) (*stmt.Select, bool) {
	expanded := l.expanded(l.bugs.nameBugs)
	s := &stmt.Select{Table: expanded.Table, Alias: expanded.Alias, Body: expanded.Body, Results: results, Subqueries: expanded.Subqueries}
	if l.in == nil || l.compound() || !flattened(l.in[0].query.Select) {
		return s, true
	}
	named := map[string]bool{}
	var walk func(e stmt.Expression)
	walk = func(e stmt.Expression) {
		if e.Kind == stmt.ExprColumn {
			named[fold(e.Column.Value)] = true
		}
		for _, o := range e.Operands {
			walk(o)
		}
	}
	for _, r := range results {
		named[fold(r.Column.Value)] = true
		walk(r.Value.Expression)
	}
	names := l.columnNames()
	list := l.in[0].expanded(l.bugs.nameBugs).Results
	for i, r := range list {
		switch v := r.Value; {
		case !named[fold(names[i])]:
			list[i] = stmt.ResultColumn{Value: stmt.Term{Value: stmt.Null{}}}
		case r.Column == (stmt.Name{}) && v.Constant().Present():
			// A body that is not merged can have a constant.
			list[i].Value.Expression = v.Constant()
		}
	}
	body, small := l.in[0].written(list)
	if !small {
		return s, false
	}
	s, _ = s.Merge(body, names)
	return s, !slices.ContainsFunc(s.Results, func(r stmt.ResultColumn) bool { return expressionSize(r.Value.Expression) > 1000 })
}

// expanded is the select of the level with its whole list in [stmt.Select.Results], without a *, with
// each column of the list by the one name that the table of the level has for it, and with each term of the
// ORDER BY resolved in that list.
func (l *level) expanded(bugs nameBugs) *stmt.Select {
	s := *l.query.Select
	of := columnPositions(l.table)
	column := func(at int, offset int) stmt.Name {
		table, name, scoped := strings.Cut(l.table.GetColumns()[at].GetName(), "\x00")
		if !scoped {
			table, name = "", table
		}
		return stmt.Name{Qualifier: table, Value: name, Raw: identifier(name), Offset: offset}
	}
	results := listOf(&s)
	var canonical func(e stmt.Expression) stmt.Expression
	canonical = func(e stmt.Expression) stmt.Expression {
		if e.Kind == stmt.ExprColumn {
			e.Column = column(of[e.Column.Fold()], e.Column.Offset)
		}
		e.Operands = slices.Clone(e.Operands)
		for i, o := range e.Operands {
			e.Operands[i] = canonical(o)
		}
		return e
	}
	s.Columns, s.Results, s.Having = nil, nil, slices.Clone(s.Having)
	for i, e := range s.Having {
		s.Having[i] = canonical(e)
	}
	for _, r := range results {
		switch {
		case r.Star:
			for i, c := range l.table.GetColumns() {
				table, _, _ := strings.Cut(c.GetName(), "\x00")
				if r.StarTable.Raw == "" || fold(table) == r.StarTable.Fold() {
					s.Results = append(s.Results, stmt.ResultColumn{Column: column(i, 0)})
				}
			}
		case r.Column != (stmt.Name{}):
			s.Results = append(s.Results, stmt.ResultColumn{Column: column(of[r.Column.Fold()], r.Column.Offset)})
		default:
			r.Value.Expression = canonical(r.Value.Expression)
			s.Results = append(s.Results, r)
		}
	}
	if o := resolvedOrder(l.query.Root.(*Project), l.query.order(), l.table, true, bugs); o != nil {
		s.OrderBy = slices.Clone(s.OrderBy)
		for i, c := range o.Columns {
			s.OrderBy[i].Expression = canonical(s.OrderBy[i].Expression)
			s.OrderBy[i].Name, s.OrderBy[i].Result, s.OrderBy[i].Position = c.Column, c.Result, c.Position
		}
	}
	return &s
}

// columnNames of the table that the level reads.
func (l *level) columnNames() []string {
	var names []string
	for _, c := range l.table.GetColumns() {
		names = append(names, displayName(c.GetName()))
	}
	return names
}

// show gives the level around l the table of the rows of l, with the names of its columns.
func (l *level) show(around *level) error {
	body := around.query.Body
	names := l.resultNames()
	if n := len(body.Columns); n > 0 && n != len(names) {
		return &sqlerr.Error{Code: sqlerr.CodeError, ExtendedCode: sqlerr.CodeError, Offset: -1,
			Message: fmt.Sprintf("table %s has %d values for %d columns", body.Name.Value, len(names), n)}
	}
	given := slices.Clone(names)
	for i, c := range body.Columns {
		if at := slices.IndexFunc(given, func(n string) bool { return fold(n) == fold(c.Value) }); at >= 0 && around.bugs.bodyListByName {
			i = at
		}
		names[i] = c.Value
	}
	var err error
	around.from, err = bodyTable(around.query, names)
	return err
}

// resultNames of the result columns of the level by which the select around it knows them, once the level
// has its table. SQLite takes an alias, and the name of a column as the text or its table has it, and
// else the text of the expression.
func (l *level) resultNames() []string {
	l = l.namedArm()
	var names []string
	star := func(table stmt.Name) {
		for _, c := range l.table.GetColumns() {
			qualifier, name, ok := strings.Cut(c.GetName(), "\x00")
			if !ok {
				name = c.GetName()
			} else if table.Raw != "" && fold(qualifier) != table.Fold() {
				continue
			}
			names = append(names, name)
		}
	}
	p := l.query.Root.(*Project)
	if p.Star {
		star(stmt.Name{})
	}
	for _, c := range p.Columns {
		names = append(names, c.Value)
	}
	for _, r := range p.Results {
		switch {
		case r.Star:
			star(r.StarTable)
		case r.Alias != (stmt.Name{}):
			names = append(names, r.Alias.Value)
		case r.Value == nil:
			names = append(names, r.Column.Value)
		default:
			names = append(names, r.Text)
		}
	}
	return names
}

// unnamed is the name of the table of a subquery in FROM without an alias, which [columnName] leaves
// out. No text can hold it, since it is not UTF-8.
const unnamed = "\xff"

// bodyTable is the table of the rows of the body of the query q, whose result columns have the names.
// SQLite names a column TRUE or FALSE by its number, and adds a number to a name that a column before
// it has.
func bodyTable(q *Query, names []string) (*s4qlpb.CreateTable, error) {
	scan := q.scan()
	t := s4qlpb.CreateTable_builder{Table: new(unnamed)}
	for _, name := range []stmt.Name{scan.Alias, scan.Table} {
		if name.Raw != "" {
			t.Table = new(name.Value)
		}
	}
	taken := map[string]bool{}
	for i, name := range names {
		if f := fold(name); f == "true" || f == "false" {
			name = fmt.Sprintf("column%d", i+1)
		}
		for n := 1; taken[fold(name)]; n++ {
			if n > 4 && !q.Select.Compound {
				// SQLite goes on with a random number.
				return nil, &stmt.NotSupportedError{What: "more than five columns of one name in a CTE or a subquery in FROM; give each an alias of its own", Offset: q.Body.Offset}
			}
			name = fmt.Sprintf("%s:%d", withoutNumber(name), n)
		}
		taken[fold(name)] = true
		t.Columns = append(t.Columns, s4qlpb.Column_builder{Name: new(name), Type: new(s4qlpb.Type_TYPE_INTEGER), Nullable: new(true)}.Build())
	}
	return t.Build(), nil
}

// withoutNumber gives the name without a colon and the digits after it at its end. As in SQLite, the
// first byte is never one of the digits.
func withoutNumber(name string) string {
	if name == "" {
		return name
	}
	i := len(name) - 1
	for i > 0 && name[i] >= '0' && name[i] <= '9' {
		i--
	}
	if name[i] == ':' {
		return name[:i]
	}
	return name
}

// scan of the query, whose rows its other nodes read, or nil for one without FROM.
func (q *Query) scan() *Scan {
	n := q.Root
	for {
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
			n = at.Source
		case *Scan:
			return at
		default:
			return nil
		}
	}
}

// order is the ORDER BY of the query, or nil for one without.
func (q *Query) order() *Order {
	n := q.Root
	if p, ok := n.(*Project); ok {
		n = p.Source
	}
	if l, ok := n.(*Limit); ok {
		n = l.Source
	}
	o, _ := n.(*Order)
	return o
}

// describe gives the table of the rows of the level l, which the select around it reads, the types of
// its columns, and the columns that tell its rows apart as its primary key, where l shows them:
//
//   - none for one row, of an aggregate without GROUP BY or a select without FROM,
//   - each grouping term,
//   - the primary key of each table of l, and
//   - every column of a DISTINCT that does not show the primary key.
func (l *level) describe(around *level) {
	t := around.from
	r := l.list
	a, _ := l.query.aggregate()
	of := l.table
	if a != nil {
		// The items have places in the row of a group.
		of = nil
	}
	l.types = make([]columnTypes, len(r.items))
	for i := range r.items {
		l.types[i] = l.typesOf(r.items[i], of)
	}
	if around.compound() {
		// The types and the key are those of all arms.
		return
	}
	around.within = l.types
	for i, c := range t.GetColumns() {
		c.SetType(l.types[i].column())
	}
	var key []uint32
	var hidden []keyName
	show := func(name keyName, is func(i int) bool) {
		for i := range r.items {
			if is(i) {
				key = append(key, uint32(i))
				return
			}
		}
		hidden = append(hidden, name)
	}
	switch {
	case l.query.scan() == nil, a != nil && a.GroupBy == nil:
	case a != nil:
		for g, e := range a.GroupBy {
			name := keyName{written: "the expression of its GROUP BY"}
			if e.Kind == stmt.ExprColumn {
				if name = keyNameOf(e.Column.Value); e.Column.Qualifier != "" {
					name.written = identifier(e.Column.Qualifier) + "." + name.written
				}
			}
			show(name, func(i int) bool {
				c := r.results[i]
				if v, ok := c.Value.(*Arithmetic); ok {
					return v.Expression.Group == g+1
				}
				return c.Value == nil && e.Kind == stmt.ExprColumn && l.at(c.Column) == l.at(e.Column)
			})
		}
	default:
		primary := l.table.GetPrimaryKey()
		if l.unkeyed != nil {
			hidden, around.deep, primary = slices.Clone(l.unkeyed), true, l.shown
		}
		for _, k := range primary {
			show(keyNameOf(l.table.GetColumns()[k].GetName()), func(i int) bool { return r.items[i].position == int(k) })
		}
		if hidden != nil && l.query.Root.(*Project).Distinct {
			key, hidden = nil, nil
			for i := range r.items {
				key = append(key, uint32(i))
			}
		}
	}
	if hidden != nil {
		around.shown, key = key, nil
	}
	t.SetPrimaryKey(key)
	around.unkeyed = hidden
}

// keyName is the name of a column that tells the rows of a level apart: as it is, or "" for an
// expression, and as a message writes it.
type keyName struct{ column, written string }

// keyNameOf the column name of a table, or of a join, which a message writes with its table before it.
func keyNameOf(name string) keyName {
	table, column, scoped := strings.Cut(name, "\x00")
	if !scoped {
		return keyName{name, identifier(name)}
	}
	return keyName{column, identifier(table) + "." + identifier(column)}
}

// at gives the position of the column n in the table of the level.
func (l *level) at(n stmt.Name) int {
	return columnPositions(l.table)[n.Fold()]
}

// typesOf the values of the item it of the select list of the level, over the table t, which is nil where the
// items have places in the row of a group.
func (l *level) typesOf(it resultItem, t *s4qlpb.CreateTable) columnTypes {
	c := classInteger
	switch {
	case it.resultClass != classAny:
		c = it.resultClass
	case it.subquery != nil:
	case it.plain != nil:
		c = valueClass(it.value)
	case it.bound != nil:
		c = expressionClass(it.arithmetic.Expression, it.bound)
	case it.position >= 0 && it.position < len(t.GetColumns()):
		if l.within != nil {
			return l.within[it.position]
		}
		c = columnClass(t.GetColumns()[it.position].GetType())
	}
	switch c {
	case classInteger:
		return integers
	case classReal:
		return reals
	case classText:
		return texts
	case classBlob:
		return blobs
	case classNumbers:
		return integers | reals
	case classMixed:
		return integers | reals | texts | blobs
	}
	return 0
}

// oneType refuses values of several types in a column of the table t of a body that the DISTINCT d compares, or
// that the ORDER BY o of the select list names alone, as [resultList.bind] refuses those of an expression.
func oneType(t *s4qlpb.CreateTable, list *resultList, d *distinct, o *Order) error {
	several := func(position int) bool {
		// A window function, whose place is after the columns, gives integers.
		return position >= 0 && position < len(t.GetColumns()) && columnClass(t.GetColumns()[position].GetType()).several()
	}
	if d != nil {
		for _, k := range d.keys {
			if several(k.position) {
				return severalIn("DISTINCT", d.offset)
			}
		}
		return nil
	}
	if o == nil {
		return nil
	}
	of := columnPositions(t)
	for _, c := range o.Columns {
		position, offset := -1, c.Column.Offset
		switch {
		case c.Result > 0:
			i, err := list.item(c.Result)
			if err != nil {
				return err
			}
			position, offset = list.items[i].position, list.results[c.Result-1].Column.Offset
		case c.Column != (stmt.Name{}):
			position = of[c.Column.Fold()]
		}
		if several(position) {
			return severalIn("ORDER BY", offset)
		}
	}
	return nil
}

// total refuses the limit l of the level over the rows of a body whose ORDER BY by does not tell
// them apart. It names the columns to order by as the body shows them, or else what the body has to
// show.
func (l *level) total(by []core.KeyColumn, limit *Limit) error {
	if l.compound() {
		var positions []int
		for _, c := range by {
			positions = append(positions, c.Position)
		}
		if limit == nil || l.bugs.bodyTiesTaken {
			return nil
		}
		return totalCompound(len(l.from.GetColumns()), positions, limit)
	}
	if limit == nil || l.bugs.bodyTiesTaken {
		return nil
	}
	return l.tie("LIMIT over a CTE or a subquery in FROM whose rows can tie in the ORDER BY; ", "order by", limit.Offset, l.hides,
		func(k int) bool {
			return slices.ContainsFunc(by, func(c core.KeyColumn) bool { return c.Position == k })
		})
}

// orderWindow refuses a row_number of the level over the rows of a body, at the offset, whose window does not
// tell them apart. ordered reports whether it has the column k as a term.
func (l *level) orderWindow(offset int, ordered func(k int) bool) error {
	return l.tie("row_number over a CTE or a subquery in FROM whose rows can tie in the ORDER BY of its window; ", "order its window by", offset,
		// A column comes before an alias in a window.
		func(string, int) bool { return false }, ordered)
}

// tie refuses, as what at the offset, an order that does not tell the rows of a body apart, and names the
// columns to order by, after the words order. hides is [level.hides] for that order, and ordered reports
// whether it has the column k of the body.
func (l *level) tie(what, order string, offset int, hides func(name string, k int) bool, ordered func(k int) bool) error {
	var rest []string
	named := ""
	for _, k := range slices.Concat(l.shown, l.from.GetPrimaryKey()) {
		if ordered(int(k)) {
			continue
		}
		name := identifier(l.from.GetColumns()[k].GetName())
		if hides(l.from.GetColumns()[k].GetName(), int(k)) {
			// The ORDER BY would take the name for that of the result column.
			scan := l.query.scan()
			switch {
			case scan.Alias.Raw != "":
				name = identifier(scan.Alias.Value) + "." + name
			case scan.Table.Raw != "":
				name = identifier(scan.Table.Value) + "." + name
			default:
				name, named = "x."+name, ", with x as the alias of the subquery"
			}
		}
		rest = append(rest, name)
	}
	switch {
	case l.unkeyed != nil:
		var names []string
		for _, n := range l.unkeyed {
			names = append(names, n.written)
		}
		what := what + "add " + strings.Join(names, ", ") + " to its list"
		if l.deep {
			what += " and to that of each body inside it that lacks it"
		}
		shown := columnPositions(l.from)
		if l.deep || slices.ContainsFunc(l.unkeyed, func(n keyName) bool {
			// A second column of a name gets another one, and so do these two words.
			name := fold(n.column)
			_, taken := shown[name]
			shown[name] = -1
			return taken || name == "true" || name == "false" || hides(n.column, -1)
		}) {
			what += ", under a name of its own"
		}
		what += ", and " + order + " it"
		if rest != nil {
			what += " and " + strings.Join(rest, ", ")
		}
		return &stmt.NotSupportedError{Offset: offset, What: what + " too" + named}
	case rest != nil:
		return &stmt.NotSupportedError{Offset: offset, What: what + order + " " + strings.Join(rest, ", ") + " too" + named}
	}
	return nil
}

// hides reports whether a result column of the level with another value has the name of the column k of
// its body, or of one that the body does not show, for which k is -1, as its alias, which an ORDER BY
// takes first.
func (l *level) hides(name string, k int) bool {
	starred := false
	for _, r := range l.query.Select.Results {
		starred = starred || r.Star
		// Beside a *, the name with its table is right whichever of the two an ORDER BY takes.
		if r.Alias.Raw != "" && fold(r.Alias.Value) == fold(name) && (starred || r.Column == (stmt.Name{}) || l.at(r.Column) != k) {
			return true
		}
	}
	return false
}

// lazy is the source of the rows of a body, which it builds when the first of them is asked for, so
// that nothing of the body runs before, not a subquery either.
type lazy struct {
	how   reading
	build func(context.Context) (source, error)
	src   source
	// arms are the sources of the arms of a compound, whose rows are its own, or nil.
	arms []*lazy
	// tables are those of the arms in the text of the select, as [level.textTables] gives them.
	tables []string
	// grouped is whether the body has GROUP BY.
	grouped bool
	// given counts the rows, for the event of the statement.
	given int64
}

func (l *lazy) scanned() *scan {
	if l.src == nil {
		return nil
	}
	return l.src.scanned()
}

func (l *lazy) columns() []Column { return nil }

func (l *lazy) rows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	return func(yield func([]*s4qlpb.Value, error) bool) {
		if l.src == nil {
			src, err := l.build(ctx)
			if err != nil {
				yield(nil, err)
				return
			}
			l.src = src
		}
		for row, err := range l.src.rows(ctx) {
			if err == nil {
				l.given++
			}
			if !yield(row, err) || err != nil {
				return
			}
		}
	}
}

// shortened gives the first n columns of its source, whose rest only sort its rows.
type shortened struct {
	source
	n int
}

func (s *shortened) columns() []Column { return s.source.columns()[:s.n] }

func (s *shortened) rows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	return func(yield func([]*s4qlpb.Value, error) bool) {
		for row, err := range s.source.rows(ctx) {
			if err == nil {
				row = row[:s.n:s.n]
			}
			if !yield(row, err) {
				return
			}
		}
	}
}

// named gives the rows of a query with a body, whose columns are as says. bodies says how each body runs,
// merged or streamed, the innermost first.
type named struct {
	source
	as     []Column
	bodies []string
}

func (n *named) columns() []Column { return n.as }

// bodyRows are the rows of the body that s reads which pass the conditions, in the order of the keys, or
// of the ORDER BY of the build if keys is nil, and at most n of them under a LIMIT. Rows that tie stay
// in the order of the body. An aggregate and a DISTINCT sort the rows themselves.
func (b build) bodyRows(s *scan, conditions []condition, keys []sortKey, n int64) (source, error) {
	// SQLite tests a condition between values before it runs the body, and one with a subquery on each
	// row, after an error of the body. It can run the body before an EXISTS that finds nothing, too.
	if slices.ContainsFunc(conditions, func(c condition) bool { return c.once && !c.outcome && !c.inLoop }) {
		s.access = access{none: true}
	}
	var src source = s
	if conditions != nil {
		src = &filter{src: s, conditions: conditions, limit: b.limit}
	}
	if b.level != nil && b.level.taken != nil {
		src = &limit{src: src, n: *b.level.taken}
	}
	if b.agg != nil {
		return src, nil
	}
	if d := b.order.distinct; d != nil {
		if s.access.order = sorted; len(d.keys) == 0 && b.level.query.Select.OrderBy == nil {
			s.access.order = delivered
		}
		return src, nil
	}
	if keys == nil {
		for _, c := range b.order.columns {
			keys = append(keys, sortKey{position: c.Position, descending: c.Descending})
		}
	}
	if keys == nil {
		return src, nil
	}
	s.access.order = sorted
	b.list.keyBy(keys)
	return &spooledGroups{source: src, list: b.list, engine: b.how.e, usage: b.how.usage, explicit: len(keys), limit: b.limit, limited: b.order.limited, n: n}, nil
}
