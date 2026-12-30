package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"iter"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// An insert of the rows of a select: `insert into t (a, b) select ...`.
//
// The select runs first, whole, on the state before the statement: [insert.selectRows] computes its rows into a spool
// under the budget of the statement, and only then does the insert write the first of them. So the select never reads a
// row that the statement wrote, also where it reads the table that the insert writes, and an error of the select
// comes before every error of a row. The rows are then inserted, or upserted, in the order in which the select gave
// them: that of its ORDER BY, and otherwise the one in which its scan reads them.
//
// Where that order shows, the select has to state it, or the insert is refused: in the rows of RETURNING, as [build.stated]
// says, and with ON CONFLICT in the rows that the table holds in the end, as [meeting] says.
//
// SQLite does the same where the select reads the table of the insert, and where the statement has a RETURNING. In
// every other statement it inserts each row before it computes the next, so a row that violates a constraint
// wins there over a later one that the select cannot compute.

// selected are the rows that the select of an insert gives.
type selected struct {
	// source of the rows, which starts when its first row is asked for.
	source *lazy
	// positions of the columns that the result columns give, in the order of the select list.
	positions []int
	// template is a row of the table with the literal of the default of each column that the statement leaves out, or
	// NULL without a default, and with nil for every column that is given or computed.
	template []*s4qlpb.Value
	// spool holds the rows once they are computed, or data for an engine without one, and given is their number.
	spool *core.ReadSpool
	data  [][]*s4qlpb.Value
	given int
	// reader is what the select reads, and before the number of rows that it had read before the select.
	reader reader
	before int64
	// bugs planted in the insert, for the tests of this package.
	bugs selectedBugs
}

// buildInsertSelect is [buildSink] of the insert p of the rows of a select. SQLite's errors come in this order: that of
// the text of the select, [Insert.ParseError]; those of the table and of the column list; every other error of the names of the
// select; the number of its result columns; and those of the names of ON CONFLICT and of RETURNING. Then comes `string or
// blob too big` for an argument, and then "not supported": for what the select does not do as a statement, for a
// result column of another type than its column, as [insert.checkSelected] says, and for the rest of the statement.
// Nothing of the select is computed here.
func buildInsertSelect(ctx context.Context, w writer, p *Insert, args []*s4qlpb.Value, b bugs, limit int, env expr.Env, how reading) (sink, error) {
	if p.ParseError != nil {
		return nil, p.ParseError
	}
	t, key, positions, _, missing, err := insertTarget(ctx, w, p, b, how, nil)
	if err != nil {
		return nil, err
	}
	if missing != nil {
		// insertListLast and insertListLate give the error of a missing column late.
		return nil, missing
	}
	if p.Query.WithError != nil {
		return nil, p.Query.WithError
	}
	_, lookups := w.(readOnly)
	r := how.bugs.reader(w)
	q, err := b.plantOrder(p.Query).resolved(ctx, r, how.bugs.nameBugs)
	if err != nil {
		return nil, err
	}
	reads := how
	if how.e != nil && !lookups {
		reads = how.e.reading()
		reads.usage, reads.sets, reads.ordered, reads.names = how.usage, how.sets, how.ordered, how.names
		reads.outside, reads.aggSubOutside = how.outside, how.aggSubOutside
	}
	// The rows of RETURNING come in the order of the select, which then has to be stated as for a statement.
	reads.returns = p.Returning != nil && !how.bugs.selectedReturningOpen
	from := build{r: r, args: args, limit: limit, env: env, how: reads, at: q.At}
	root, err := from.prepareLevels(ctx, q)
	if err != nil {
		return nil, err
	}
	width := len(t.GetColumns())
	switch n := len(root.columns); {
	case p.Columns == nil && n != width:
		return nil, valuesSupplied(p.Table.Value, width, n)
	case p.Columns == nil:
		for i := range width {
			positions = append(positions, i)
		}
	case n != len(p.Columns):
		return nil, valuesForColumns(n, len(p.Columns))
	}
	rb := build{r: w, args: args, limit: limit, env: env, how: how, bugs: b}
	var conflict *namedConflict
	var set []int
	if p.Conflict != nil {
		if conflict, err = rb.namedConflict(ctx, t, p.Conflict); err != nil {
			return nil, err
		}
		set = conflict.positions
	}
	ret, err := buildReturning(ctx, rb, t, p.Returning)
	if err != nil {
		return nil, err
	}
	for _, a := range args {
		if err := checkLength(a, limit); err != nil {
			return nil, err
		}
	}
	i := &insert{w: w, table: t, key: key, src: &values{}, positions: positions, args: args, limit: limit, env: env, ret: ret, planted: b.rowBugs, keyBugs: b.keyBugs, skipUnique: b.skipUnique,
		defaultErrorNull: b.defaultErrorNull, operandsReversed: b.operandsReversed}
	i.query = &selected{positions: positions, reader: w, bugs: b.selectedBugs}
	if lookups {
		// SQLite refuses the write before it computes or compares a value.
		return i, nil
	}
	if err := readsCascaded(ctx, w, t, set, p.Query.Select, how.bugs.foreignKeyBugs); err != nil {
		return nil, err
	}
	if p.Conflict != nil {
		meets, err := meetingOf(ctx, w, t, positions, set, p.Conflict.Offset, &how.bugs)
		if err != nil {
			return nil, err
		}
		meets.ordered = p.Query.Select.OrderBy != nil
		root.meets = meets
	}
	if err := from.checkLevels(ctx, root); err != nil {
		return nil, err
	}
	if err := i.checkSelected(root); err != nil {
		return nil, err
	}
	if err := ret.lengths(rb); err != nil {
		return nil, err
	}
	i.plantPositions(root.columns)
	bodies := root.bodies()
	segments, err := from.planLevels(ctx, root, true)
	if err != nil {
		return nil, err
	}
	i.query.source = &lazy{how: reads, build: func(ctx context.Context) (source, error) { return from.streamPlanned(ctx, root, segments, bodies) }}
	i.query.template = make([]*s4qlpb.Value, width)
	i.defaults = make([]*s4qlpb.Expression, width)
	for position, c := range t.GetColumns() {
		switch {
		case slices.Contains(positions, position):
		case b.selectedDefaultNull && c.GetNullable():
			// The planted bug.
			i.query.template[position] = null()
		case c.GetDefault().HasLiteral():
			i.query.template[position] = c.GetDefault().GetLiteral()
		case c.HasDefault():
			i.defaults[position] = c.GetDefault()
		default:
			i.query.template[position] = null()
		}
	}
	return i.sink(ctx, rb, p, conflict)
}

// readsCascaded refuses the select s of an insert into the table t whose DO UPDATE sets the columns at the positions set, if it reads
// a table whose rows ON UPDATE CASCADE changes with that. SQLite writes each row before it computes the next, which then
// sees what the cascade changed, and s4ql computes all of them first. SQLite does too for a select that reads t itself, so
// that is no reason to refuse.
func readsCascaded(ctx context.Context, w writer, t *s4qlpb.CreateTable, set []int, s *stmt.Select, b foreignKeyBugs) error {
	if len(set) == 0 || b.selectedCascaded {
		return nil
	}
	c, err := newCascades(ctx, w, t, set, foreignKeyBugs{})
	if err != nil || c == nil {
		return err
	}
	reached, err := c.reached(ctx)
	if err != nil {
		return err
	}
	for _, n := range s.Tables() {
		if name := fold(n.Value); reached[name] && name != fold(t.GetTable()) {
			return &stmt.NotSupportedError{Offset: n.Offset, What: "INSERT of a SELECT that reads a table whose rows ON UPDATE CASCADE of its DO UPDATE changes"}
		}
	}
	return nil
}

// meeting says which rows of the select of an insert with ON CONFLICT can meet: have the same values in the columns of a
// unique set of the table. The order in which two such rows are written decides which of them the table holds, so
// it has to be stated: by an ORDER BY that leaves no two rows that meet tied, or only rows that are the same. Every other order
// is that of how the rows were read, also that of the arms of a compound. So where two rows can meet that the ORDER BY does not
// decide on, [build.decides] refuses the insert. That is decided from the text and the schema, as the order under a LIMIT is.
//
// Without ON CONFLICT, two rows that meet fail the insert in every order, and every row is stored as it is. The order then shows
// in the rows of RETURNING, and in which constraint and which row fail first where rows break several.
type meeting struct {
	// sets has the result columns, from 0, that give the columns of each unique set in which rows can meet, but for those
	// whose value is one for every row. It is one set of none where DO UPDATE sets a column of a unique set, since a row can then
	// meet any other.
	sets [][]int
	// offset of the ON CONFLICT.
	offset int
	// ordered is whether the select has an ORDER BY.
	ordered bool
	// reals is whether each result column gives a column of type REAL, whose equal values can be the two zeros.
	reals []bool
}

// meetingOf the rows of a select whose result columns give the columns at the positions of the table t, with an ON CONFLICT at the
// offset that sets the columns set.
func meetingOf(ctx context.Context, r reader, t *s4qlpb.CreateTable, positions, set []int, offset int, bugs *bugs) (*meeting, error) {
	m := &meeting{offset: offset}
	for _, position := range positions {
		m.reals = append(m.reals, t.GetColumns()[position].GetType() == s4qlpb.Type_TYPE_REAL)
	}
	sets, err := uniqueSets(ctx, r, t)
	if err != nil {
		return nil, err
	}
	if bugs.meetsInKey {
		sets = slices.DeleteFunc(slices.Clone(sets), func(u uniqueSet) bool { return !slices.Equal(u.columns, primaryKey(t)) })
	}
	for _, unique := range sets {
		if !bugs.meetsUnmoved && slices.ContainsFunc(unique.columns, func(position int) bool { return slices.Contains(set, position) }) {
			m.sets = [][]int{nil}
			return m, nil
		}
		var results []int
		never := false
		for _, position := range unique.columns {
			if k := slices.Index(positions, position); k >= 0 {
				results = append(results, k)
				continue
			}
			alone, err := apartByDefault(t.GetColumns()[position])
			if err != nil {
				return nil, err
			}
			never = never || alone
		}
		if !never {
			m.sets = append(m.sets, results)
		}
	}
	return m, nil
}

// apartByDefault reports whether no two rows that leave out the column c have one value there: its default is NULL, or
// has all of a long random value.
func apartByDefault(c *s4qlpb.Column) (bool, error) {
	switch {
	case !c.HasDefault():
		return true, nil
	case c.GetDefault().HasLiteral():
		return c.GetDefault().GetLiteral().HasNull(), nil
	}
	e, err := defaultExpression(c.GetDefault())
	random, _ := showsRandom(e)
	return random, err
}

// showsRandom reports whether the value of e has every bit of a randomblob of 8 bytes or more, as `'p_' || lower(hex(randomblob(16)))` does,
// and `length(randomblob(16))` does not, and whether e is sure not to be NULL, which beside such a value takes the bits away.
func showsRandom(e stmt.Expression) (random, present bool) {
	switch {
	case e.Kind == stmt.ExprValue:
		return false, e.Value != stmt.Null{}
	case e.Kind == stmt.ExprConcat:
		present = true
		for _, o := range e.Operands {
			r, p := showsRandom(o)
			random, present = random || r, present && p
		}
		return random && present, present
	case e.Kind != stmt.ExprCall:
		return false, false
	case e.Function == stmt.FuncRandomblob:
		n, ok := e.Operands[0].Value.(stmt.Integer)
		return ok && n >= 8, ok
	case e.Function == stmt.FuncHex:
		random, _ = showsRandom(e.Operands[0])
		return random, true
	case e.Function == stmt.FuncLower, e.Function == stmt.FuncUpper:
		return showsRandom(e.Operands[0])
	}
	return false, false
}

// decides refuses the level that is the select of an insert with ON CONFLICT unless its ORDER BY o decides between every two
// rows that meet, as [meeting] says. The scan s, its conditions, the DISTINCT d, and the columns total of the ORDER BY are those of [build.ordered].
func (b build) decides(ctx context.Context, s *scan, conditions []condition, d *distinct, o *Order, total []core.KeyColumn) error {
	m, ordered := b.level.meets, b.how.ordered
	if m == nil || b.how.bugs.meetsTaken || b.level.one || b.agg != nil && len(b.agg.GroupBy) == 0 {
		return nil
	}
	if b.level.compound() && (b.level.alike && b.how.bugs.meetsArms || !b.level.alike && b.how.bugs.meetsUnion) {
		// The planted bugs.
		return nil
	}
	// An ORDER BY that puts all rows in one sequence decides, whichever meet. Each of the two ways keeps the indexes that it needs.
	var inSequence, forMeeting []string
	b.how.ordered = &inSequence
	sequenced, err := b.sequenced(ctx, s, conditions, d, o, total)
	if err != nil {
		return err
	}
	b.how.ordered = &forMeeting
	decided, err := b.meetsNone(ctx, s, d, o, total)
	if err != nil {
		return err
	}
	b.how.ordered = ordered
	if indexes, ok := eitherNeeds(inSequence, sequenced, forMeeting, decided); ok {
		b.how.needs(indexes)
		return nil
	}
	what := "ON CONFLICT in an INSERT of a SELECT without ORDER BY whose rows can meet"
	if m.ordered {
		what = "ON CONFLICT in an INSERT of a SELECT whose rows can meet and tie in the ORDER BY"
	}
	return &stmt.NotSupportedError{Offset: m.offset, What: what}
}

// meetsNone reports whether no two rows of the level meet and tie in the ORDER BY o, unless they are the same.
func (b build) meetsNone(ctx context.Context, s *scan, d *distinct, o *Order, total []core.KeyColumn) (bool, error) {
	// The columns of a target of ON CONFLICT and of the ORDER BY decide this alone.
	b.pins = pins{off: true}
	var terms []OrderColumn
	if o != nil {
		terms = o.Columns
	}
	for _, set := range b.level.meets.sets {
		if ok, err := b.apart(ctx, s, d, set, terms, total); !ok || err != nil {
			return false, err
		}
	}
	return true, nil
}

// apart reports whether no two rows of the level have the same values in the result columns set and tie in the terms, whose
// columns are total, unless they are the same row in every column.
func (b build) apart(ctx context.Context, s *scan, d *distinct, set []int, terms []OrderColumn, total []core.KeyColumn) (bool, error) {
	r := b.list
	total, terms = slices.Clone(total), slices.Clone(terms)
	if b.agg != nil {
		total = slices.Clone(b.order.columns[:b.order.explicit])
	}
	shown := slices.Clone(set)
	for _, c := range terms {
		if c.Result > 0 {
			shown = append(shown, r.starts[c.Result-1])
		}
	}
	for _, k := range set {
		if it := r.items[k]; b.agg == nil && it.window == nil && it.position >= 0 {
			total = append(total, core.KeyColumn{Position: it.position})
		}
		if n := slices.Index(r.starts, k); n >= 0 && r.results != nil {
			terms = append(terms, OrderColumn{Result: n + 1})
		}
	}
	holds := positionsIn(total)
	// The level has the types of the columns once its checks are through, and the scan has them now.
	typed := *b.level
	typed.table = s.table
	same := true
	for k, it := range r.items {
		if it.plain != nil || it.arithmetic != nil && ofConstants(it.arithmetic.Expression) {
			continue
		}
		held := slices.Contains(shown, k) || b.agg == nil && it.window == nil && it.position >= 0 && holds(it.position)
		same = same && held && (d != nil || b.how.bugs.meetsZeroSame || !typed.meets.reals[k] || !typed.gives(k))
	}
	if same {
		return true, nil
	}
	if b.level.compound() {
		return false, nil
	}
	if b.agg != nil {
		return b.groupsApart(set, holds), nil
	}
	if r.numbersRows(s.table, &Order{Columns: terms}, total) {
		return true, nil
	}
	if b.level.alike {
		// The columns tell the rows of a UNION ALL apart but for those that are the same, and the numbers of these differ, their random
		// values, or the signs of their zeros. A DISTINCT leaves one of the latter.
		if b.draws() {
			return false, nil
		}
		zeros := d == nil && !b.how.bugs.meetsZeroSame
		for k, it := range r.items {
			numbered := it.window != nil && it.window.expression.Window.Function == stmt.WindowRowNumber
			signed := it.plain == nil && typed.meets.reals[k] && typed.gives(k)
			if numbered || zeros && signed {
				return false, nil
			}
		}
	}
	indexes, ok, err := b.tells(ctx, s, holds)
	if ok {
		b.how.needs(indexes)
	}
	if ok || err != nil || d == nil {
		return ok, err
	}
	// The rows of a DISTINCT need less, as under a LIMIT: only what decides the columns that it lists.
	listed := *d
	listed.keys = slices.Clone(d.keys)
	in := func(k distinctKey) bool {
		if k.position < 0 {
			return slices.Contains(set, k.item)
		}
		return slices.ContainsFunc(set, func(i int) bool { return r.items[i].position == k.position })
	}
	slices.SortStableFunc(listed.keys[d.explicit:], func(a, b distinctKey) int {
		return cmp.Compare(map[bool]int{true: 0, false: 1}[in(a)], map[bool]int{true: 0, false: 1}[in(b)])
	})
	for listed.explicit < len(listed.keys) && in(listed.keys[listed.explicit]) {
		listed.explicit++
	}
	var tied *stmt.NotSupportedError
	if err := b.totalDistinct(ctx, s, &listed, &Limit{}); errors.As(err, &tied) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	return true, nil
}

// ofConstants reports whether the expression e has literals, parameters, and calls of them alone, and so one value for every
// row.
func ofConstants(e stmt.Expression) bool {
	switch e.Kind {
	case stmt.ExprSubquery, stmt.ExprExists, stmt.ExprAggregate:
		return false
	}
	return !e.PerRow() && !e.HasSet() && !slices.ContainsFunc(e.Operands, func(o stmt.Expression) bool { return !ofConstants(o) })
}

// groupsApart reports whether every grouping term is one of the result columns set, or has a position that holds.
func (b build) groupsApart(set []int, holds func(position int) bool) bool {
	of := columnPositions(b.level.table)
	for g, e := range b.agg.GroupBy {
		if holds(b.list.group[g]) {
			continue
		}
		if !slices.ContainsFunc(set, func(k int) bool {
			n := slices.Index(b.list.starts, k)
			if n < 0 {
				return false
			}
			c := b.list.results[n]
			if v, ok := c.Value.(*Arithmetic); ok {
				return v.Expression.Group == g+1
			}
			return c.Value == nil && e.Kind == stmt.ExprColumn && of[c.Column.Fold()] == of[e.Column.Fold()]
		}) {
			return false
		}
	}
	return true
}

// selectedOf is the plan of the select s of an insert, as [NewPlan] gives that of a select that is a statement.
func selectedOf(s *stmt.Select) *Query {
	q := selectOf(s)
	q.Select, q.WithError = s, s.WithError()
	return q
}

// checkSelected refuses, from the types alone, a result column of the levels in root that can give a value of another
// type than its column, as an insert of VALUES refuses it. It also refuses WHERE TRUE where a
// column of the tables or the alias of a result column has that name, which SQLite tests there.
func (i *insert) checkSelected(root *level) error {
	for _, l := range root.each() {
		if !l.query.Select.Always || l.compound() {
			continue
		}
		if slices.ContainsFunc(l.table.GetColumns(), func(c *s4qlpb.Column) bool { return fold(displayName(c.GetName())) == "true" }) {
			return &stmt.NotSupportedError{What: "WHERE TRUE on a table with a column named true", Offset: l.query.Select.Span.Start}
		}
		if slices.ContainsFunc(l.query.Select.Results, func(c stmt.ResultColumn) bool { return fold(c.Alias.Value) == "true" }) {
			return &stmt.NotSupportedError{What: "WHERE TRUE beside a result column named true", Offset: l.query.Select.Span.Start}
		}
	}
	if len(root.columns) != len(i.positions) || len(root.list.items) < len(i.positions) {
		return internalError("an insert of %v result columns into %v columns", len(root.columns), len(i.positions))
	}
	of := root.table
	if a, _ := root.query.aggregate(); a != nil {
		// The items have places in the row of a group.
		of = nil
	}
	for k, position := range i.positions {
		typ := i.table.GetColumns()[position].GetType()
		types := root.typesOf(root.list.items[k], of)
		if types == 0 || columnClass(types.column()) == columnClass(typ) {
			continue
		}
		return &stmt.NotSupportedError{Offset: root.query.Select.Span.Start, What: fmt.Sprintf("result column %v of the SELECT, of %v, for %v", k+1, types, columnName(i.table, position))}
	}
	return nil
}

// String of the types c, as a message names them: "integers and reals", or "several types" for those of an expression
// that are not numbers alone.
func (c columnTypes) String() string {
	if c == integers|reals|texts|blobs {
		return "several types"
	}
	var names []string
	for i, name := range []string{"integers", "reals", "texts", "blobs"} {
		if c&(1<<i) != 0 {
			names = append(names, name)
		}
	}
	return strings.Join(names, " and ")
}

// selectRows computes every row of the select, before the insert writes the first, and holds them in the spool of the
// statement. SQLite computes a default that is an expression without randomblob, and the parts of RETURNING without a
// column and a call, once and before that, also where the select gives no row, so those come first here for every
// default. A row whose record is longer than the length limit gets SQLite's `string or blob too big`.
func (i *insert) selectRows(ctx context.Context) (err error) {
	q := i.query
	sealed := false
	defer func() {
		// Also when the select panics.
		if !sealed {
			i.discardHeld(ctx)
		}
	}()
	if err := i.computeFirst(); err != nil {
		return err
	}
	if err := i.ret.before(); err != nil {
		return err
	}
	q.before = q.reader.rowsRead()
	if q.bugs.selectedReadsOwn {
		sealed = true
		return nil
	}
	for row, err := range q.source.rows(ctx) {
		if err != nil && q.bugs.selectedPartial && q.given > 0 {
			// The planted bug.
			break
		}
		if err != nil {
			return err
		}
		if err := i.checkRow(row); err != nil {
			return err
		}
		if err := q.hold(ctx, i, slices.Clone(row)); err != nil {
			return err
		}
	}
	if q.spool != nil {
		if err := q.spool.SealReturning(ctx); err != nil {
			return err
		}
	}
	sealed = true
	return nil
}

// checkRow of the select: its length, and that its values have the types that [insert.checkSelected] found.
func (i *insert) checkRow(row []*s4qlpb.Value) error {
	if len(row) != len(i.positions) {
		return internalError("a row of %v values for %v columns", len(row), len(i.positions))
	}
	for k, position := range i.positions {
		if c := i.table.GetColumns()[position]; !row[k].HasNull() && valueClass(row[k]) != columnClass(c.GetType()) {
			return internalError("%v for the column %v of type %v", kindName(row[k]), c.GetName(), typeName(c.GetType()))
		}
	}
	if sorterLength(nil, row, nil, false, 0) > int64(i.limit) {
		return tooBig()
	}
	return nil
}

// hold the row of the select until [selected.rows] gives it.
func (s *selected) hold(ctx context.Context, i *insert, row []*s4qlpb.Value) error {
	if i.e == nil || i.e.newReturning == nil {
		s.data = append(s.data, row)
		s.given++
		return nil
	}
	if s.spool == nil {
		usage := i.usage
		if s.bugs.selectedUncharged {
			// The planted bug.
			usage = &core.SpoolUsage{}
		}
		spool, err := i.e.newReturning(usage, i.e.returningMemory)
		if err != nil {
			return err
		}
		s.spool = spool
	}
	if err := s.spool.Put(ctx, nil, row); err != nil {
		return err
	}
	s.given++
	return nil
}

// discard the rows.
func (s *selected) discard(ctx context.Context) {
	if s.spool != nil {
		_ = s.spool.Close(ctx)
	}
	s.data = nil
}

// rows of the insert, in the order in which it writes them: those of VALUES, in the order of the text, or those of its
// select, in the order in which it gave them.
func (i *insert) rows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	if i.query == nil {
		return i.src.rows(ctx)
	}
	return i.plantSelected(ctx, func(yield func([]*s4qlpb.Value, error) bool) {
		for n := range i.query.given {
			var row []*s4qlpb.Value
			var err error
			if i.query.spool == nil {
				row = i.query.data[n]
			} else {
				row, err = i.query.spool.Next(ctx)
			}
			if !yield(row, err) || err != nil {
				return
			}
		}
	})
}

// completeSelected gives the n-th row that the insert writes, from the values that the select gave for it: with the
// defaults of the columns that the statement leaves out, computed for each row, and with the NOT NULL of every column
// checked, as [insert.complete] does for a row of VALUES.
func (i *insert) completeSelected(n int, values []*s4qlpb.Value) ([]*s4qlpb.Value, error) {
	template := i.query.template
	if i.first != nil && (n == 0 || i.planted.rowsDefaultOnce) {
		template = i.first
	}
	if len(values) != len(i.positions) {
		return nil, internalError("a row of %v values for %v columns", len(values), len(i.positions))
	}
	row := slices.Clone(template)
	for k, position := range i.positions {
		row[position] = values[k]
	}
	row, err := i.compute(row)
	if err != nil {
		return nil, err
	}
	if i.query.bugs.selectedUnchecked {
		// The planted bug.
		return row, nil
	}
	return row, i.checkNotNull(n, row)
}
