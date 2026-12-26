package engine

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"iter"
	"maps"
	"math"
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
// Then the levels run in one of two ways, which [Body.merges] decides from the text, and [Query.streamed] from the columns that a subquery names:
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
	// of is the body in the text, which every place that reads it shares.
	of *stmt.Body
}

// bodyOf the select s, whose body it plans, or nil.
func bodyOf(s *stmt.Select) *Body {
	if s.Body == nil {
		return nil
	}
	b := planBody(s.Body)
	if s.Compound {
		for _, a := range s.Body.Arms {
			q := selectOf(a.Select)
			q.Select = a.Select
			b.Arms = append(b.Arms, Arm{Operator: a.Operator(), Offset: a.Offset, Query: q})
		}
		return b
	}
	b.weigh(s.Body)
	// A select streams its body where an expression would have more than 1,000 columns, literals, and
	// operators, SQLite's limit on the depth of one.
	b.Merged = b.merges(s, 0) && b.fits(s)
	return b
}

// planBody is the plan of the body of, which is not merged.
func planBody(of *stmt.Body) *Body {
	b := &Body{Name: of.Name, Offset: of.Select.Span.Start, Columns: of.Columns, Query: selectOf(of.Select), weight: 1, of: of}
	b.Query.Select = of.Select
	return b
}

// shared is the body in the text if several places share its rows, and nil otherwise.
func (b *Body) shared() *stmt.Body {
	if b.of == nil || !b.of.Shared {
		return nil
	}
	return b.of
}

// merged gives the bodies that the select of the body holds, by the numbers of their items.
func (b *Body) merged() map[int]*Body {
	all := map[int]*Body{0: b.Query.Body}
	for i, in := range b.Query.Items {
		all[i] = in
	}
	maps.DeleteFunc(all, func(_ int, in *Body) bool { return in == nil || !in.Merged })
	return all
}

// weigh the expressions of the body of, and find its constants and tests.
func (b *Body) weigh(of *stmt.Body) {
	for _, in := range b.merged() {
		b.weight = max(b.weight, in.weight)
	}
	largest := 1
	for _, r := range of.Select.Results {
		largest = max(largest, expressionSize(r.Value.Expression))
	}
	b.weight *= largest
	b.special(of)
}

// fits reports whether the select s stays under the limit of an expression with the values of the body in it.
func (b *Body) fits(s *stmt.Select) bool {
	size := 1
	each := func(e stmt.Expression) { size = max(size, expressionSize(e)) }
	for _, r := range s.Results {
		each(r.Value.Expression)
	}
	for _, c := range leavesOf(slices.Concat(s.Where, s.On())) {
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
	return b.weight*size <= 1000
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
	// of reports whether the column is one of the names of a body that the select holds.
	of := func(n stmt.Name, names func(in *Body) map[string]bool) bool {
		for i, in := range b.merged() {
			if oneOf(n, itemName(s.Select, i), names(in)) {
				return true
			}
		}
		return false
	}
	constants, tests := func(in *Body) map[string]bool { return in.constants }, func(in *Body) map[string]bool { return in.tests }
	star := false
	for i, r := range listOf(s.Select) {
		if r.Star {
			star = true
			for i, in := range b.merged() {
				if r.StarTable.Raw == "" || r.StarTable.Fold() == itemName(s.Select, i) {
					maps.Copy(b.constants, in.constants)
					maps.Copy(b.tests, in.tests)
				}
			}
			continue
		}
		e, column := r.Value.Expression, r.Column != (stmt.Name{})
		constant := !column && !e.HasColumn() || of(r.Column, constants)
		test := slices.Contains([]stmt.ExpressionKind{stmt.ExprCompare, stmt.ExprIsNull, stmt.ExprIn, stmt.ExprLike}, e.Kind) || of(r.Column, tests)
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

// merges reports whether the select s can hold the body, which is the item of the number of its FROM: the body has a FROM, and no aggregate, GROUP
// BY, DISTINCT, or LIMIT, and no window function, which sees the rows before the conditions of s. Such a
// body is streamed all the same where the merged select would be one that s4ql does not run or that means
// something else:
//
//   - s names a value of the body that has no column, a literal, a parameter, or EXISTS, elsewhere than
//     alone in its select list, or has DISTINCT or an aggregate beside one,
//   - s has a comparison, a test for NULL, IN, or LIKE of the body in a condition or as an operand, or
//   - s calls an aggregate of randomblob, of which two could become the same call, or
//   - another place of the statement reads the body too, and it computes a value, which it computes once then.
func (b *Body) merges(s *stmt.Select, item int) bool {
	of, as := s.Bodies()[item], itemName(s, item)
	body := of.Select
	if of.Shared && computes(body) {
		return false
	}
	if !plainBody(body) {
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
			return oneOf(o.Column, as, constants) || e.Kind != stmt.ExprAggregate && oneOf(o.Column, as, tests) || in(o)
		})
	}
	compared := func(t stmt.Term) bool {
		return oneOf(t.Expression.Column, as, constants) || oneOf(t.Expression.Column, as, tests) || in(t.Expression)
	}
	for _, c := range leavesOf(s.Where) {
		if oneOf(c.Column, as, constants) || oneOf(c.Column, as, tests) || in(c.Expression) || compared(c.Tested) || compared(c.Value) || slices.ContainsFunc(c.List, compared) {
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
		if oneOf(n, as, constants) || in(c.Expression) {
			return false
		}
	}
	return !slices.ContainsFunc(slices.Concat(s.GroupBy, s.Having), in)
}

// computes reports whether a body in the level can give -0.0 for the column at the position of the rows that the level
// reads.
func (l *level) computes(position int) bool {
	if l.items != nil {
		in, at := l.bodyOf(position)
		return in != nil && in.gives(at)
	}
	return slices.ContainsFunc(l.in, func(in *level) bool { return in.gives(position) })
}

// gives reports whether the result column of the level at the position can be -0.0.
func (l *level) gives(position int) bool {
	if l.compound() {
		return l.computes(position)
	}
	// A column can be read in many places of the level around it, and so on outwards.
	if given, ok := l.zeros[position]; ok {
		return given
	}
	given := true
	if results := l.expanded(nameBugs{}).Results; position < len(results) {
		switch r := results[position]; {
		case r.Column != (stmt.Name{}):
			given = l.signed(stmt.Expression{Kind: stmt.ExprColumn, Column: r.Column})
		case r.Value.Value != nil:
			given = l.signed(stmt.Expression{Kind: stmt.ExprValue, Value: r.Value.Value})
		default:
			given = l.signed(r.Value.Expression)
		}
	}
	if l.zeros == nil {
		l.zeros = map[int]bool{}
	}
	l.zeros[position] = given
	return given
}

// signed reports whether the expression e over the rows that the level reads can be -0.0, as far as its text says: x + y
// is, of two that are, and x + 0.0 never.
func (l *level) signed(e stmt.Expression) bool {
	if e.Chooses() {
		return slices.ContainsFunc(e.Choices(), func(i int) bool { return l.signed(e.Operands[i]) })
	}
	switch e.Kind {
	case stmt.ExprValue:
		v, real := e.Value.(stmt.Real)
		return real && v == 0 && math.Signbit(float64(v))
	case stmt.ExprColumn:
		at, ok := columnPositions(l.table)[e.Column.Fold()]
		if !ok {
			return true
		}
		if in, _ := l.bodyOf(at); in == nil {
			// A column of a table keeps the sign.
			return l.table.GetColumns()[at].GetType() == s4qlpb.Type_TYPE_REAL
		}
		return l.computes(at)
	case stmt.ExprAdd:
		return !slices.ContainsFunc(e.Operands, func(o stmt.Expression) bool { return !l.signed(o) })
	case stmt.ExprAggregate:
		switch e.Aggregate {
		case stmt.AggMin, stmt.AggMax:
			return l.signed(e.Operands[0])
		case stmt.AggSum:
			// It starts at 0.0.
			return false
		}
	case stmt.ExprNegate:
		// It is 0 - x, and no literal.
		return false
	case stmt.ExprSubtract:
		// -0.0 - 1.0 is not.
		v, real := e.Operands[1].Value.(stmt.Real)
		return l.signed(e.Operands[0]) && (!real || v == 0)
	case stmt.ExprCall:
		switch e.Function {
		case stmt.FuncAbs, stmt.FuncRound:
			// SQLite gives 0.0 for either zero, and for what it rounds to one.
			return false
		case stmt.FuncCastReal:
			// That of the text -0.0 is.
			x := e.Operands[0]
			at, ok := columnPositions(l.table)[x.Column.Fold()]
			if x.Kind != stmt.ExprColumn || !ok {
				return true
			}
			t := l.table.GetColumns()[at].GetType()
			return t != s4qlpb.Type_TYPE_INTEGER && t != s4qlpb.Type_TYPE_INT
		}
	}
	return true
}

// oneOf reports whether the column n can be one of the names of the item of a FROM whose name is as. Every name with a colon can,
// since a name that the body has twice gets a number after one.
func oneOf(n stmt.Name, as string, names map[string]bool) bool {
	return n != (stmt.Name{}) && len(names) > 0 && (n.Qualifier == "" || fold(n.Qualifier) == as) && (names[fold(n.Value)] || strings.Contains(n.Value, ":"))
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
	// bodyRead is the body that the level reads in place of a table. Of one that joins bodies, it has what tells
	// the rows of all its items apart, and the types of all their columns, and items has each item, in the order of
	// the text.
	bodyRead
	items []bodyRead
	// item is the number of the item of the level around this one that this one is, and of the body that it is, or nil
	// for an arm of a compound.
	item int
	of   *stmt.Body
	// inside is the number of the bodies in the level that are not merged.
	inside int
	// in are the levels whose rows the level reads: none for one with a table, that of its body, or, for
	// a compound, those of its arms in the order of the text. around is the level that reads this one, if
	// any, and first whether this one is the only one or the first arm there.
	in     []*level
	around *level
	first  bool
	// sorted is whether the level is an arm of a compound for which SQLite sorts its rows: of a UNION, or of one
	// with an ORDER BY, or of a compound that is such an arm.
	sorted bool
	// next is the arm after this one in the text of a compound, or nil, and operator the one between
	// them, at the offset.
	next     *level
	operator string
	// types of the result columns.
	types []columnTypes
	// refused is what is not supported in the GROUP BY of the level, or nil.
	refused *stmt.NotSupportedError
	// streams is whether a subquery of the level names a column of what the level reads, as [Query.streamed] says.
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

	// zeros holds what [level.gives] said of the result columns, by their position.
	zeros map[int]bool

	// stage at which the build of the level stops, and what it has there: the table that the level
	// reads, with its scope, and its select list.
	stage stage
	table *s4qlpb.CreateTable
	list  *resultList
	// columns as SQLite gives them for the statement: with the declared type of the column of the table
	// that each comes from.
	columns []Column
}

// bodyRead is a body as the level around it reads it, or, for an item of a join, a table.
type bodyRead struct {
	// from is the table of the rows that the level reads in place of a table, or nil. unkeyed names what
	// tells its rows apart that it does not show, or is nil, shown are the columns of from that are the
	// rest of that key, and deep is whether a body inside that of the level does not show it either.
	from    *s4qlpb.CreateTable
	unkeyed []keyName
	shown   []uint32
	deep    bool
	// keys are what tells the rows of a body apart by the unique sets of its tables, and those of a level by the ones of
	// its tables or of its body, or nil where the primary key of from alone does, as for the groups of a body.
	keys rowKeys
	// distinct are the columns that the DISTINCT of a body lists, which together tell the rows apart too, or nil
	// where there is none or the rows lack one of them.
	distinct []int
	// alike is whether two rows of from can have the same key, where from has one, as the equal rows of a UNION ALL.
	alike bool
	// within are the types of the columns of from, or nil without a body.
	within []columnTypes
	// one is whether the body has at most one row.
	one bool
	// table of an item of a join that is one, once it is looked up.
	table *s4qlpb.CreateTable
	// body gives the rows of from, or nil while the level is checked, and held holds them, for a body that is computed
	// before the rows around it.
	body *lazy
	held *heldBody
}

// reading gives what the level reads for the item of its FROM, or nil for no level.
func (l *level) reading(item int) *bodyRead {
	switch {
	case l == nil:
		return nil
	case l.items != nil:
		return &l.items[item]
	}
	return &l.bodyRead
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
	root, err := b.prepareLevels(ctx, q)
	if err != nil {
		return nil, err
	}
	if err := b.checkLevels(ctx, root); err != nil {
		return nil, err
	}
	b.unread = nil
	return b.streamLevels(ctx, root)
}

// prepareLevels gives the levels of the query q, up to the stage [stagePrepared].
func (b build) prepareLevels(ctx context.Context, q *Query) (*level, error) {
	root := levelsOf(q)
	if err := b.prepare(ctx, root); err != nil {
		return nil, root.withAliases(err)
	}
	return root, nil
}

// prepare the levels in root, up to the stage [stagePrepared].
func (b build) prepare(ctx context.Context, root *level) error {
	if err := b.unshadow(ctx, root); err != nil {
		return err
	}
	if err := b.tables(ctx, root); err != nil {
		return err
	}
	levels := root.each()
	// Advice on how to write the statement needs its names and each *, which [build.planLevels] replaces by the columns of the tables.
	b.written = levels
	for _, l := range levels {
		if err := l.orderCompound(); err != nil {
			return err
		}
		if err := b.check(ctx, l, stageNames); err != nil {
			return err
		}
		l.columns = slices.Clone(l.list.columns)
		for c := range l.columns {
			of := func(position int) string {
				if in, at := l.bodyOf(position); in != nil {
					return in.declaringArm().columns[at].DeclType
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
			return err
		}
	}
	for _, l := range levels {
		if err := b.check(ctx, l, stagePrepared); err != nil {
			return err
		}
	}
	return nil
}

// checkLevels checks what [stageChecks] says of the levels in root, and the lengths of the arguments that no level
// reads before.
func (b build) checkLevels(ctx context.Context, root *level) error {
	if err := b.unreadLengths(); err != nil {
		return err
	}
	b.unread, b.written = nil, root.each()
	for _, l := range b.written {
		l.combine()
		if err := b.check(ctx, l, stageChecks); err != nil {
			return root.withAliases(err)
		}
		if l.around == nil {
			continue
		}
		l.describe()
		if l.first && l.around.compound() {
			if err := l.around.joinArms(); err != nil {
				return err
			}
		}
	}
	for _, l := range b.written {
		if err := l.checkWritten(); err != nil {
			return root.withAliases(err)
		}
	}
	return nil
}

// checkWritten checks and records what SQLite makes of the aggregates of the level once it has written its bodies into it.
func (l *level) checkWritten() error {
	if err := l.randomTwice(); err != nil {
		return err
	}
	if l.in == nil || l.compound() || !l.query.Select.GroupExtremum.Present() {
		return nil
	}
	calls := l.expanded(l.bugs.nameBugs).Extrema()
	written, small := l.writtenCalls(calls)
	switch last := stmt.LastNew(calls); {
	case small && calls != nil:
		w := newWritten()
		var nulls []string
		// apart and one are the calls that decide if SQLite takes values from the right of a left join that are written
		// alike for two or for one.
		var apart, one int
		var outer []bool
		for i, c := range calls {
			left := 10_000
			nulls = append(nulls, w.nullRows(l, c, &left))
			outer = append(outer, w.outer(l, c, &left))
			earlier, same, alike := false, false, false
			for j := range i {
				if !written[j].Same(written[i]) {
					continue
				}
				alike = true
				earlier = earlier || nulls[j] == nulls[i]
				same = same || !outer[j] && !outer[i] || calls[j].Same(c)
			}
			if !earlier {
				l.stands = c
			}
			if !same {
				apart = i
			}
			if !alike {
				one = i
			}
		}
		if apart != one && l.computesGroups() {
			return &stmt.NotSupportedError{What: "min or max of two values that differ only in the join that they come from, with an expression in GROUP BY and a window function", Offset: calls[apart].Span.Start}
		}
	case last > 0 && l.computesGroups():
		return &stmt.NotSupportedError{What: "min or max of a value with more than 1,000 parts beside another, with an expression in GROUP BY and a window function", Offset: calls[last].Span.Start}
	}
	return nil
}

// computesGroups reports whether the columns of a body in an expression of the GROUP BY are computed from the row that
// stands for a group, for a window function. One can fail for one row of the group and not for another.
func (l *level) computesGroups() bool {
	return l.query.Select.HasWindow() && slices.ContainsFunc(l.query.Select.GroupBy, func(e stmt.Expression) bool { return e.Kind != stmt.ExprColumn })
}

// streamLevels merges the levels in root and builds the source of the rows, once every level is checked.
func (b build) streamLevels(ctx context.Context, root *level) (source, error) {
	bodies := root.bodies()
	segments, err := b.planLevels(ctx, root, false)
	if err != nil {
		return nil, err
	}
	return b.streamPlanned(ctx, root, segments, bodies)
}

// planLevels merges the levels in root into the segments that it gives, and checks what [stagePlanned] says of each, but of the
// one that is the select itself only for whole, since its source gives the same. No row is read, and no subquery runs.
func (b build) planLevels(ctx context.Context, root *level, whole bool) (*level, error) {
	b.written = root.each()
	for _, l := range b.written {
		l.inside = len(slices.DeleteFunc(l.bodies(), func(how string) bool { return how == "merged" }))
	}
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
		if l.last && !whole {
			break
		}
		if err := b.check(ctx, l, stagePlanned); err != nil {
			return nil, root.withAliases(err)
		}
	}
	return segments, nil
}

// streamPlanned builds the source of the rows of the segments that [build.planLevels] gave for root, whose bodies run as
// [level.bodies] said before.
func (b build) streamPlanned(ctx context.Context, root, segments *level, bodies []string) (source, error) {
	b.held, b.written = map[*stmt.Body]*heldBody{}, root.each()
	src, err := b.stream(ctx, segments)
	if err != nil {
		return nil, root.withAliases(err)
	}
	return &named{source: src, as: root.columns, bodies: bodies, joins: slices.ContainsFunc(b.written, func(l *level) bool { return l.items != nil })}, nil
}

// tables looks up those of the level and of the levels in it, in the order in which SQLite does: that of the text of a
// FROM, where a body comes with all that is in it, and from the last arm of a compound to the first.
func (b build) tables(ctx context.Context, l *level) error {
	in := slices.Clone(l.in)
	if l.items == nil {
		slices.Reverse(in)
	}
	n := 0
	for i := range l.items {
		if n < len(in) && in[n].item == i {
			if err := b.tables(ctx, in[n]); err != nil {
				return err
			}
			n++
			continue
		}
		name := l.query.Select.Table
		if i > 0 {
			name = l.query.Select.Joins[i-1].Table
		}
		if t, err := b.r.table(ctx, name.Value); err != nil {
			return err
		} else if t == nil {
			return noSuchTable(name.Value)
		}
	}
	for _, in := range in[n:] {
		if err := b.tables(ctx, in); err != nil {
			return err
		}
	}
	if err := b.check(ctx, l, stageTables); err != nil || !l.first {
		return err
	}
	l.around.bugs = b.how.bugs
	return l.show()
}

// bodies says how each body of the level and of those in it runs, the innermost first, those of each arm of
// a compound after those of the arm before it, and those of each item of a join after those of the item before it.
func (l *level) bodies() []string { return l.bodiesBut(map[*stmt.Body]bool{}) }

// bodiesBut is [level.bodies] without the bodies in counted, which are computed once, for a place before this one, and to which
// it adds the others.
func (l *level) bodiesBut(counted map[*stmt.Body]bool) []string {
	var how []string
	for _, in := range l.in {
		body := l.query.Body
		if l.items != nil {
			body = l.query.Items[in.item]
		}
		once := !l.compound() && !body.Merged && (in.held() || in.item > 0)
		if once && counted[in.of] {
			continue
		}
		counted[in.of] = once
		how = append(how, in.bodiesBut(counted)...)
		switch {
		case l.compound():
		case body.Merged:
			how = append(how, "merged")
		case once:
			how = append(how, "materialized")
		default:
			how = append(how, "streamed")
		}
	}
	return how
}

// levelsOf the query q, which is the statement: its level, with those of its body in it.
func levelsOf(q *Query) *level {
	var next *level
	var of func(q *Query) *level
	of = func(q *Query) *level {
		l := &level{query: q}
		if q.Items != nil {
			l.items = make([]bodyRead, len(q.Items))
			outer := next
			for i, body := range q.Items {
				if body == nil {
					continue
				}
				next = nil
				in := of(body.Query)
				in.around, in.first, in.item, in.of = l, true, i, body.of
				l.in = append(l.in, in)
			}
			next = outer
			return l
		}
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
				l.in[i].of = q.Body.of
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
	for _, l := range slices.Backward(root.each()) {
		if s := l.query.Select; l.compound() {
			for _, arm := range l.in {
				arm.sorted = l.sorted || s.Distinct || s.OrderBy != nil
			}
		}
	}
	return root
}

// each level in and around l, each after those in it, and the arms of a compound from the last to the first,
// which is the order in which SQLite looks up the names of a statement. It looks those of the bodies of a join up in the order of the text.
func (l *level) each() []*level {
	var levels []*level
	in := slices.Clone(l.in)
	if l.items == nil {
		slices.Reverse(in)
	}
	for _, in := range in {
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
	if l.items != nil {
		return l.mergeItems(in, bugs)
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
	q.Joins, q.Subqueries, q.Select, q.Items = len(s.Joins), subqueriesOf(s.Subqueries), s, inner.query.Items
	// The merged level has the table of the level that it holds, by whose names it is written.
	return &level{query: q, bodyRead: inner.bodyRead, items: inner.items, bugs: inner.bugs, table: inner.table, in: inner.in, item: l.item, of: l.of, inside: l.inside, around: l.around, last: l.last, hidden: hidden, sorted: l.sorted}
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
		body, err := b.bodyRows(ctx, i, before, l)
		if err != nil {
			return nil, err
		}
		bodies = append(bodies, body)
	}
	switch {
	case l.items != nil:
		for i, before := range l.in {
			at := &l.items[before.item]
			if at.body = bodies[i]; before.held() || before.item > 0 {
				at.held = b.hold(before, bodies[i])
			}
		}
	case len(bodies) > 1:
		l.body = &lazy{how: b.how, arms: bodies, build: func(context.Context) (source, error) { return l.plant(bodies, b.how.bugs), nil }}
	case bodies != nil:
		l.body = bodies[0]
		if l.in[0].held() {
			l.bodyRead.held = b.hold(l.in[0], bodies[0])
		}
	}
	b.level, b.subs = l, newSubqueries(l.query.Subqueries).plant(b.how.bugs)
	b.env.Set = b.boundSet
	src, err := b.node(ctx, l.query.Root)
	if err != nil || l.hidden == 0 {
		return src, err
	}
	return &shortened{source: src, n: len(src.columns()) - l.hidden}, nil
}

// bodyRows are the rows of the i-th of the levels in the level l, computed when the first of them is asked for.
func (b build) bodyRows(ctx context.Context, i int, before, l *level) (*lazy, error) {
	inner := b
	inner.how = b.how.ofBody(i)
	body := &lazy{how: inner.how, tables: before.textTables(), grouped: before.query.Select.GroupBy != nil, build: func(ctx context.Context) (source, error) { return inner.stream(ctx, before) }}
	body.inside = before.inside
	if bugs := b.how.bugs; bugs.bodyTurned && before.query.Select.OrderBy != nil {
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
	return body, nil
}

// ofBody is the reading of the body that the query streams, or of the arm i of a compound, or one forward where
// r has none for it.
func (r reading) ofBody(i int) reading {
	in := reading{path: r.path, bugs: r.bugs, e: r.e, observe: r.observe}
	switch {
	case i < len(r.items):
		in = r.items[i]
	case i == 0 && r.body != nil:
		in = *r.body
	case i > 0 && i <= len(r.arms):
		in = r.arms[i-1]
	}
	in.usage, in.sets, in.ordered, in.outside, in.aggSubOutside = r.usage, r.sets, r.ordered, r.outside, r.aggSubOutside
	if r.bugs.bodyUncharged || r.bugs.unionUncharged && r.arms != nil {
		in.usage = &core.SpoolUsage{}
	}
	return in
}

// unreadLengths gives SQLite's `string or blob too big` for an argument of [build.unread], which
// SQLite binds as any other.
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
	if l.in == nil || l.compound() || len(random(l.query.Select)) < 2 || l.bugs.bodyRandomTwice {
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
	s := l.listing(results)
	if l.compound() {
		return s, true
	}
	if l.items != nil {
		s = l.ofItems(s)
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
	for _, in := range l.in {
		if !flattened(in.query.Select) {
			continue
		}
		var names []string
		if l.items == nil {
			names = l.columnNames()
		} else {
			for _, c := range l.items[in.item].from.GetColumns() {
				names = append(names, c.GetName())
			}
		}
		list := in.expanded(l.bugs.nameBugs).Results
		for i, r := range list {
			switch v := r.Value; {
			case !named[fold(names[i])]:
				list[i] = stmt.ResultColumn{Value: stmt.Term{Value: stmt.Null{}}}
			case r.Column == (stmt.Name{}) && v.Constant().Present():
				// A body that is not merged can have a constant.
				list[i].Value.Expression = v.Constant()
			}
		}
		body, small := in.written(list)
		if !small {
			return s, false
		}
		if l.items == nil {
			s, _ = s.Merge(body, names)
			continue
		}
		// The names of a join in a join keep those of its tables.
		s, _ = s.MergeItem(in.item, body.Renamed(func(n stmt.Name) stmt.Name {
			if body.Joins != nil {
				n.Value = n.Qualifier + "\x00" + n.Value
			}
			return n
		}), names)
	}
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

// plainBody reports whether the select s, of a body, has a FROM, and no aggregate, GROUP BY, HAVING, DISTINCT,
// LIMIT, or window function. A UNION ALL is one too.
func plainBody(s *stmt.Select) bool {
	return s.HasTable() && !s.HasAggregate() && s.GroupBy == nil && s.Having == nil && !s.Distinct && !s.Limited() && !s.HasWindow()
}

// oneExtremum gives a refusal where SQLite can take the zeros of a group from another row than s4ql. The group
// shows them by its keys, those of the aggregate agg of the list r, of the row of the last call of min or max that
// is no earlier one, and shows a computed key of the first row in its last place. [level.signed] says which keys can
// show both zeros. For those, it refuses:
//
//   - two calls of which SQLite may take one for the other. Where it writes a body into the query, it compares the
//     calls by the texts of the values of the body, and takes no two copies of a subquery for one. s4ql compares
//     them by the names of the columns.
//   - a computed key beside two keys that are one in the same way, or beside a key with a subquery.
//   - a computed key in an arm of a compound whose rows SQLite sorts, since it computes the key again there.
//   - a computed key from the right of a left join that SQLite may run as an inner one, as [written.nullRow] says: it
//     takes the key for a column in the one and not in the other.
//   - beside a window function, for which SQLite groups in a query of its own that gives the columns and the
//     aggregates but no other value: a computed column of a body that stays apart here and not in SQLite, and an
//     expression of one that is a key and of another column, which are of two rows.
func (l *level) oneExtremum(t *s4qlpb.CreateTable, agg *Aggregate, r *resultList) error {
	if l == nil || l.compound() || agg.Extremum == 0 || r.bugs.groupZerosTaken {
		return nil
	}
	if own, _ := l.query.aggregate(); own != agg {
		return nil
	}
	refusal := func(key int) error {
		return &stmt.NotSupportedError{Offset: agg.GroupOffsets[key],
			What: "GROUP BY of a real that can be both 0.0 and -0.0 beside MIN or MAX, of which SQLite shows one by how it runs the statement; add 0.0 to the expression that computes it, as in x * y + 0.0, everywhere the statement has it, and keep its name with AS"}
	}
	of := columnPositions(t)
	w := newWritten()
	// signed is the first key that can show two zeros, and computed the first of them that is no column of a table.
	signed, computed := -1, -1
	// signs are the computed ones, by their numbers.
	signs := map[int]bool{}
	// Before the last stages, a level can still be merged with the one around it.
	last := l.stage == stagePlanned || l.stage == stageAll
	for i, e := range agg.GroupBy {
		if e.Kind == stmt.ExprColumn && t.GetColumns()[of[e.Column.Fold()]].GetType() != s4qlpb.Type_TYPE_REAL {
			continue
		}
		if e.Kind != stmt.ExprColumn {
			if c := expressionClass(e, r.inputs.bound[i]); c != classReal && !c.several() {
				continue
			}
		}
		_, value := w.value(l, e)
		if value.Kind == stmt.ExprValue || value.Kind == stmt.ExprParameter || !l.signed(e) {
			continue
		}
		if signed < 0 {
			signed = i
		}
		if value.Kind == stmt.ExprColumn {
			continue
		}
		signs[i] = true
		if computed < 0 {
			computed = i
		}
		if _, inner := w.nullRow(l, e); inner {
			return refusal(i)
		}
		const mixed = stmt.GroupReadsTerms | stmt.GroupReadsOthers
		if l.sorted || last && l.query.Select.HasWindow() && (e.Kind == stmt.ExprColumn || agg.GroupReads != nil && agg.GroupReads[i] == mixed) {
			return refusal(i)
		}
	}
	if signed < 0 || l.in == nil {
		return nil
	}
	if computed >= 0 {
		var texts []string
		left := 10_000
		for i, e := range agg.GroupBy {
			if signs[i] {
				// The refusal names the last of two keys that are one, which is the one to change beside a window function too.
				computed = i
			}
			text := w.text(l, e)
			if text == "" && len(agg.GroupBy) > 1 || slices.Contains(texts, text) || w.hasSubquery(l, e, &left) {
				return refusal(computed)
			}
			texts = append(texts, text)
		}
	}
	if l.items == nil && len(l.in) > 1 || !slices.ContainsFunc(l.in, func(in *level) bool { return !in.compound() && plainBody(in.query.Select) }) {
		// SQLite, too, compares the calls by the columns of a body that it keeps apart.
		return nil
	}
	s := l.expanded(nameBugs{})
	calls := s.Extrema()
	if l.sorted {
		// SQLite sorts the rows of an arm by its results, which it takes a second time after the rest.
		calls = append(calls, (&stmt.Select{Results: s.Results}).Extrema()...)
	}
	left := 10_000
	if len(calls) == 1 || len(calls) == 2 && !slices.ContainsFunc(calls, func(c stmt.Expression) bool { return strings.Trim(w.nullRows(l, c, &left), "()") != "" }) {
		// The rows of two calls for one value are the same.
		return nil
	}
	// first is the last call whose value no earlier one has, and taken the one that s4ql takes for the last.
	var first, taken int
	texts := make([]string, len(calls))
	before := map[string]bool{}
	for i, c := range calls {
		if texts[i] = w.text(l, c); texts[i] == "" {
			return refusal(signed)
		}
		if !before[texts[i]] {
			first = i
			before[texts[i]] = true
		}
		if c.Span == s.GroupExtremum.Span && calls[taken].Span != c.Span {
			taken = i
		}
	}
	left = 10_000
	for i := first + 1; i < len(calls); i++ {
		if texts[i] != texts[first] && (i <= taken || w.hasSubquery(l, calls[i], &left)) {
			return refusal(signed)
		}
	}
	return nil
}

// computedKeys are the terms of GROUP BY that are a column of a body with a computed value, by their number from
// 0, for the aggregate agg of the level.
func (l *level) computedKeys(agg *Aggregate) map[int]bool {
	keys := map[int]bool{}
	if l == nil || agg.Extremum == 0 {
		return keys
	}
	w := newWritten()
	for i, e := range agg.GroupBy {
		if e.Kind == stmt.ExprColumn && w.computed(l, e) {
			keys[i] = true
		}
	}
	return keys
}

// written looks at expressions with the values of the bodies in place of the columns, where SQLite can write the
// body into a query that aggregates. It never does so with a compound, also with one whose arms a level reads
// after [mergeLevels].
type written struct {
	// selects are the expanded selects of the levels, positions those of their columns, and numbers tell the
	// levels apart.
	selects   map[*level]*stmt.Select
	positions map[*level]map[string]int
	numbers   map[*level]int
	// lefts are what [written.leftJoins] reports.
	lefts map[*level]bool
}

func newWritten() *written {
	return &written{selects: map[*level]*stmt.Select{}, positions: map[*level]map[string]int{}, numbers: map[*level]int{}, lefts: map[*level]bool{}}
}

// position of the column n of the level l.
func (w *written) position(l *level, n stmt.Name) int {
	if w.positions[l] == nil {
		w.positions[l] = columnPositions(l.table)
		w.numbers[l] = len(w.numbers)
	}
	return w.positions[l][n.Fold()]
}

// value of the expression e of the level l: that of a body where e is a column of it, with the level of the body.
func (w *written) value(l *level, e stmt.Expression) (*level, stmt.Expression) {
	for e.Kind == stmt.ExprColumn {
		in, value, ok := w.inside(l, e)
		if !ok {
			break
		}
		l, e = in, value
	}
	return l, e
}

// inside gives the value of the column e of the level l in the body that it comes from, with the level of the body, or
// false for a column of a table or of a body that SQLite never writes into the query.
func (w *written) inside(l *level, e stmt.Expression) (*level, stmt.Expression, bool) {
	if l.items == nil && len(l.in) != 1 {
		return l, e, false
	}
	in, at := l.bodyOf(w.position(l, e.Column))
	if in == nil || in.compound() || !plainBody(in.query.Select) {
		return l, e, false
	}
	if w.selects[in] == nil {
		w.selects[in] = in.expanded(nameBugs{})
	}
	switch r := w.selects[in].Results[at]; {
	case r.Column != (stmt.Name{}):
		e = stmt.Expression{Kind: stmt.ExprColumn, Column: r.Column}
	case r.Value.Expression.Present():
		e = r.Value.Expression
	case r.Value.Parameter > 0:
		e = stmt.Expression{Kind: stmt.ExprParameter, Parameter: r.Value.Parameter}
	default:
		e = stmt.Expression{Kind: stmt.ExprValue, Value: r.Value.Value}
	}
	return in, e, true
}

// computed reports whether the value of the expression e of the level l is no column for SQLite, which takes one of
// a body on the right of a left join for a column still.
func (w *written) computed(l *level, e stmt.Expression) bool {
	for column := e; column.Kind == stmt.ExprColumn; {
		in, value, ok := w.inside(l, column)
		if !ok {
			return false
		}
		if l.items != nil && in.item > 0 && l.query.Select.Joins[in.item-1].Left {
			return false
		}
		l, column = in, value
	}
	return true
}

// nullRow gives the left join whose right side the value of the column e of the level l comes from, or "" for none, and
// whether SQLite can run that join as an inner one. It does so where a condition of the select or of one around it, in
// the WHERE or in the ON of an inner join, is never true of NULL. This does not look at what a condition says: any
// one counts. In a left join a value other than a column is NULL where no row matches, and SQLite takes it
// for another value than the same text elsewhere, a constant too.
func (w *written) nullRow(l *level, e stmt.Expression) (join string, inner bool) {
	filtered := false
	for e.Kind == stmt.ExprColumn {
		in, value, ok := w.inside(l, e)
		if !ok {
			break
		}
		s := l.query.Select
		filtered = filtered || len(s.Where) > 0
		if l.items != nil {
			within := func(j stmt.Join) bool { return !j.Left }
			if in.item > 0 && s.Joins[in.item-1].Left {
				w.position(l, stmt.Name{})
				join += fmt.Sprintf("%v.%v ", w.numbers[l], in.item)
				inner = inner || filtered || slices.ContainsFunc(s.Joins[in.item:], within)
			}
			filtered = filtered || slices.ContainsFunc(s.Joins, within)
		}
		l, e = in, value
	}
	if e.Kind == stmt.ExprColumn {
		return "", false
	}
	return join, inner
}

// nullRows gives what [written.nullRow] does for each part of the expression e of the level l with the values of the
// bodies in place of the columns, and "many" for each once it has looked at the number left of them.
func (w *written) nullRows(l *level, e stmt.Expression, left *int) string {
	if !w.leftJoins(l) {
		return ""
	}
	if *left--; *left < 0 {
		return "many"
	}
	join, _ := w.nullRow(l, e)
	l, e = w.value(l, e)
	for i, o := range e.Operands {
		// A part without a join says nothing, so that two values are one whatever else their bodies join.
		if in := w.nullRows(l, o, left); in != "" {
			join += fmt.Sprintf("%v(%v)", i, in)
		}
		if *left < 0 {
			break
		}
	}
	return join
}

// outer reports whether a part of the expression e of the level l comes from a body on the right of a left join, a column
// too, or whether it has not looked at each part once it has looked at the number left of them. SQLite can keep such a
// body apart, whose columns are two then, whatever they hold.
func (w *written) outer(l *level, e stmt.Expression, left *int) bool {
	if !w.leftJoins(l) {
		return false
	}
	if *left--; *left < 0 {
		return true
	}
	for e.Kind == stmt.ExprColumn {
		in, value, ok := w.inside(l, e)
		if !ok {
			return false
		}
		if l.items != nil && in.item > 0 && l.query.Select.Joins[in.item-1].Left {
			return true
		}
		l, e = in, value
	}
	return slices.ContainsFunc(e.Operands, func(o stmt.Expression) bool { return w.outer(l, o, left) })
}

// leftJoins reports whether the level l, or one in it, joins a body on the right of a left join.
func (w *written) leftJoins(l *level) bool {
	joins, ok := w.lefts[l]
	if !ok {
		joins = l.items != nil && slices.ContainsFunc(l.query.Select.Joins, func(j stmt.Join) bool { return j.Left }) || slices.ContainsFunc(l.in, w.leftJoins)
		w.lefts[l] = joins
	}
	return joins
}

// text is one for two expressions, e of the level l and another, that are the same but for the text of a literal,
// and for two copies of a subquery. It is empty for an expression of more than 1,000 parts, or of more than 64 KiB as
// it is written here, and for one with a value of which [written.nullRow] does not know the join.
func (w *written) text(l *level, e stmt.Expression) string {
	var b strings.Builder
	left := 1000
	var write func(l *level, e stmt.Expression)
	write = func(l *level, e stmt.Expression) {
		if left--; left < 0 {
			return
		}
		join, inner := w.nullRow(l, e)
		if inner {
			left = -1
			return
		}
		l, e = w.value(l, e)
		var literal int
		switch v := e.Value.(type) {
		case stmt.Text:
			literal = len(v)
		case stmt.Blob:
			literal = len(v)
		}
		if b.Len()+literal > 1<<16 {
			left = -1
			return
		}
		if e.Kind == stmt.ExprColumn {
			at := w.position(l, e.Column)
			fmt.Fprintf(&b, "column %v.%v", w.numbers[l], at)
			return
		}
		var of int
		if e.Subquery > 0 {
			w.position(l, stmt.Name{})
			of = w.numbers[l]
		}
		fmt.Fprintf(&b, "%v%v %v %v %v %v %v.%v ", join, int(e.Kind), int(e.Function), e.Aggregate, e.Operator, e.Parameter, of, e.Subquery)
		if f, ok := e.Value.(stmt.Real); ok {
			fmt.Fprintf(&b, "real %x", math.Float64bits(float64(f)))
		} else {
			fmt.Fprintf(&b, "%T %q", e.Value, fmt.Sprint(e.Value))
		}
		b.WriteString("(")
		for _, o := range e.Operands {
			write(l, o)
			b.WriteString(",")
		}
		b.WriteString(")")
	}
	write(l, e)
	if left < 0 || b.Len() > 1<<16 {
		return ""
	}
	sum := sha256.Sum256([]byte(b.String()))
	return string(sum[:])
}

// hasSubquery reports whether a value in the expression e of the level l is a subquery or has one. It reports so,
// too, once it has looked at the number left of values.
func (w *written) hasSubquery(l *level, e stmt.Expression, left *int) bool {
	if *left--; *left < 0 {
		return true
	}
	l, e = w.value(l, e)
	return e.Subquery > 0 || slices.ContainsFunc(e.Operands, func(o stmt.Expression) bool { return w.hasSubquery(l, o, left) })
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
func (l *level) show() error {
	around := l.around
	body, scan := around.query.Body, around.query.scan()
	if around.items != nil {
		body = around.query.Items[l.item]
		for range l.item {
			scan = scan.Inner
		}
	}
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
	at := around.reading(l.item)
	if at.from, err = bodyTable(scan, body, around.compound(), names); err == nil && around.items != nil && at.from.GetTable() == unnamed {
		at.from.SetTable(strings.Repeat(unnamed, l.item+1))
	}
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
// out. No text can hold it, since it is not UTF-8. One of an item of a join has it once for each item up to its own, so
// that no two have the same.
const unnamed = "\xff"

// bodyTable is the table of the rows of the body that the scan reads, whose result columns have the names, and which is
// that of a compound if compound. SQLite names a column TRUE or FALSE by its number, and adds a number to a name that a column before
// it has.
func bodyTable(scan *Scan, body *Body, compound bool, names []string) (*s4qlpb.CreateTable, error) {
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
			if n > 4 && !compound {
				// SQLite goes on with a random number.
				return nil, &stmt.NotSupportedError{What: "more than five columns of one name in a CTE or a subquery in FROM; give each an alias of its own", Offset: body.Offset}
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
//   - the primary key of each table of l, or the first set of its other unique columns that l shows, with the first
//     row_number() where two rows that l reads can be equal, and
//   - every column of a DISTINCT that does not show such a key of each table.
func (l *level) describe() {
	around := l.around.reading(l.item)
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
	if l.around.compound() {
		// The types and the key are those of all arms.
		return
	}
	around.within, around.keys, around.distinct = l.types, nil, nil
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
		around.one = true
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
		at := func(k int) int {
			return slices.IndexFunc(r.items, func(it resultItem) bool { return it.position == k })
		}
		var keys rowKeys
		for _, of := range l.keys {
			keys = append(keys, of.shownBy(at, len(r.items), l.around.bugs))
			if sets := keys[len(keys)-1].sets; len(sets) > 0 {
				for _, k := range sets[0].columns {
					key = append(key, uint32(k))
				}
				continue
			}
			for _, k := range of.sets[0].columns {
				show(keyNameOf(l.table.GetColumns()[k].GetName()), func(i int) bool { return r.items[i].position == k })
			}
		}
		if l.keys == nil {
			primary := l.table.GetPrimaryKey()
			if l.unkeyed != nil {
				hidden, around.deep, primary = slices.Clone(l.unkeyed), true, l.shown
			}
			for _, k := range primary {
				show(keyNameOf(l.table.GetColumns()[k].GetName()), func(i int) bool { return r.items[i].position == int(k) })
			}
		}
		// The arms of a UNION ALL can give a row twice, and DISTINCT and the groups leave one.
		around.alike = l.alike && !l.query.Root.(*Project).Distinct
		if hidden == nil {
			around.keys = keys
		}
		if shown := (tableKeys{sets: []uniqueSet{{columns: l.distinct}}}).shownBy(at, len(r.items), l.around.bugs).sets; l.distinct != nil && shown != nil {
			// The columns of a DISTINCT inside tell the rows apart, without what this level computes of them.
			around.distinct = shown[0].columns
		} else if l.query.Root.(*Project).Distinct {
			for i := range r.items {
				around.distinct = append(around.distinct, i)
			}
		}
		if hidden != nil && l.query.Root.(*Project).Distinct {
			key, hidden = nil, nil
			for i := range r.items {
				key = append(key, uint32(i))
			}
		} else if l.alike {
			// Equal rows get other numbers, of which one is enough.
			for i, c := range r.results {
				if v, ok := c.Value.(*Arithmetic); ok && v.Expression.Window.Function == stmt.WindowRowNumber {
					key, around.alike = append(key, uint32(r.starts[i])), hidden != nil && around.alike
					if around.keys != nil {
						around.keys = append(around.keys, tableKeys{to: len(r.items), sets: []uniqueSet{{columns: []int{r.starts[i]}}}})
					}
					break
				}
			}
		}
	}
	if hidden != nil {
		around.shown, key = key, nil
	}
	t.SetPrimaryKey(key)
	around.unkeyed = hidden
	if n, ok := l.query.Select.Limit.Value.(stmt.Integer); ok && l.query.Select.Limited() && l.query.Select.Limit.Parameter == 0 && n <= 1 {
		around.one = true
	}
	// Every other select gives no more rows than the one row that it reads.
	around.one = around.one || l.items == nil && l.one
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

// onlyNull reports whether the column at position of the body that the level reads has no value but NULL, so that
// it has no type. It is false for a nil level, and for one without a body.
func (l *level) onlyNull(position int) bool {
	return l != nil && l.within != nil && l.within[position] == 0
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
	return typesOfClass(c)
}

// typesOfClass are the types of the values of the class c.
func typesOfClass(c class) columnTypes {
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
func (l *level) total(how reading, by []core.KeyColumn, limit *Limit) error {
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
	return l.tie(how, "LIMIT over a CTE or a subquery in FROM whose rows can tie in the ORDER BY; ", "order by", limit.Offset, l.hides, positionsIn(by))
}

// orderWindow refuses a row_number of the level over the rows of a body, at the offset, whose window does not
// tell them apart. ordered reports whether it has the column k as a term.
func (l *level) orderWindow(how reading, offset int, ordered func(k int) bool) error {
	return l.tie(how, "row_number over a CTE or a subquery in FROM whose rows can tie in the ORDER BY of its window; ", "order its window by", offset,
		// A column comes before an alias in a window.
		func(string, int) bool { return false }, ordered)
}

// apart is [rowKeys.apart] for the rows of the body.
func (r *bodyRead) apart(holds func(position int) bool) (indexes []string, ok bool) {
	if r.keys == nil {
		return nil, r.unkeyed == nil && (uniqueSet{columns: primaryKey(r.from)}).held(holds)
	}
	if r.distinct != nil && (uniqueSet{columns: r.distinct}).held(holds) {
		return nil, true
	}
	return r.keys.apart(holds)
}

// tie refuses, as what at the offset, an order that does not tell the rows of a body apart, and names the
// columns to order by, after the words order. hides is [level.hides] for that order, and ordered reports
// whether it has the column k of the body.
func (l *level) tie(how reading, what, order string, offset int, hides func(name string, k int) bool, ordered func(k int) bool) error {
	if indexes, ok := l.apart(ordered); ok {
		how.needs(indexes)
		return nil
	}
	var rest []string
	// aliased are the names with the alias x, which the statement does not have yet.
	var aliased []string
	nameOf := func(k int) string {
		name := identifier(l.from.GetColumns()[k].GetName())
		if hides(l.from.GetColumns()[k].GetName(), k) {
			// The ORDER BY would take the name for that of the result column.
			scan := l.query.scan()
			switch {
			case scan.Alias.Raw != "":
				name = identifier(scan.Alias.Value) + "." + name
			case scan.Table.Raw != "":
				name = identifier(scan.Table.Value) + "." + name
			default:
				name = "x." + name
				aliased = append(aliased, name)
			}
		}
		return name
	}
	beside := ""
	if l.keys != nil {
		_, rest, beside = l.keys.lacking(ordered, nameOf, true)
	} else {
		for _, k := range slices.Concat(l.shown, l.from.GetPrimaryKey()) {
			if !ordered(int(k)) {
				rest = append(rest, nameOf(int(k)))
			}
		}
	}
	named := ""
	if slices.ContainsFunc(aliased, func(name string) bool { return slices.Contains(rest, name) || strings.Contains(beside, " "+name) }) {
		named = ", with x as the alias of the subquery"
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
		return &stmt.NotSupportedError{Offset: offset, What: what + order + " " + strings.Join(rest, ", ") + " too" + named + beside}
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
	// given counts the rows, for the event of the statement, and inside is the number of the bodies inside it that are not
	// merged.
	given  int64
	inside int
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
// as [level.bodies], and joins is whether a select of the statement joins one.
type named struct {
	source
	as     []Column
	bodies []string
	joins  bool
}

func (n *named) columns() []Column { return n.as }

// passing are the rows of the body that s reads which pass the conditions, in the order of the keys, or
// of the ORDER BY of the build if keys is nil, and at most n of them under a LIMIT. Rows that tie stay
// in the order of the body. An aggregate and a DISTINCT sort the rows themselves.
func (b build) passing(s *scan, conditions []condition, keys []sortKey, n int64) (source, error) {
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
