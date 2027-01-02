package engine

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"iter"
	"math"
	"slices"
	"strings"
	"time"

	"google.golang.org/protobuf/proto"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/sqlerr"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// The operators that execute a plan. A [source] hands its rows to the operator above it, one at a
// time, through a push-style iterator: the operator above ranges over the rows, and ends the source
// by breaking out of the loop. A [sink] runs a statement that changes the database, and reports the
// number of rows that it changed.
//
// Operators are built from a plan by [buildQuery] and [buildSink], in the transaction that runs them,
// and read and change the database only through the transaction's [reader] or [writer].
//
// They build only the plans that a statement of [stmt.Check] gives. A plan of another shape, such as
// an insert of several rows or into a table whose key is several columns, fails with an internal
// error, because what SQLite gives for it has not been compared with SQLite.

// Column of the rows that an operator gives: its name, and its declared type, which is empty for a
// column that is not a column of a table.
type Column struct {
	Name     string
	DeclType string
}

// rowSource of rows, which have no names of columns.
type rowSource interface {
	// rows, which end at the first error.
	rows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error]
}

// source of rows with named columns.
type source interface {
	rowSource
	// columns of each row.
	columns() []Column
	// scanned is the scan that reads the rows of the table that the rows of the source come from, or
	// nil for rows of no table, of a select without FROM.
	scanned() *scan
}

// sink of a statement that changes the database.
type sink interface {
	// check what the statement would write, before it writes anything: "not supported" for what
	// s4ql does not support, where SQLite would run the statement or fail it while it steps it.
	check(ctx context.Context) error
	// run the statement, and give the number of rows that it changed.
	run(ctx context.Context) (int64, error)
}

// replayer is a sink whose run may change its rows in another order than SQLite, where the order
// decides nothing but which error the statement gives when more than one of its rows fails. A run
// that fails with an error for which replays reports true is taken back to the state before the
// statement, and replay runs the statement again on that state in SQLite's order, for SQLite's
// error, as [runSink] says. So the order costs a second run only where a row fails.
type replayer interface {
	sink
	// mayReplay reports, before the run, whether a run that fails may need a replay, so that the
	// state before the statement can be kept for it.
	mayReplay() bool
	// replays reports whether a run that failed with err needs a replay, which it does only where
	// mayReplay reports true.
	replays(err error) bool
	// replay the statement in SQLite's order, on the state before its run, and give SQLite's error:
	// that of the row that SQLite changes first and that fails, or that of the conditions of a row
	// after it. It gives an error of the storage or of the context as it meets it, [errStopped] where
	// the planted bug evalStops stops it, and nil only for a fault of the engine.
	replay(ctx context.Context) (int64, error)
}

// scan gives the rows of a table as its access reads them: every row in the order of the primary
// key, or the rows that the access finds by the primary key or by an index, in the order of its key,
// or in the reverse of either, or, for an access whose rows are sorted, in the order of its ORDER
// BY. It ends with the error of the context when the context ends: it looks at the context before
// each row, and the cache stops a sort of the rows of the access, in which it reads every row
// before it gives the first, when the context ends during it.
type scan struct {
	join     *nestedLoop
	distinct *distinct
	// reuse allows the table cursor to overwrite a row on its next step. The
	// consumer must copy any value that it keeps beyond that step.
	reuse bool
	// ahead is how many rows a read of the storage may take at once.
	ahead ahead
	// streams is whether the rows are those of a body, which body gives unless the names of the scan
	// are only checked. The scan has no access then but one of no row.
	streams bool
	body    *lazy
	// shuffled is whether the rows of the select over the scan come in a random order.
	shuffled bool
	// held are the rows of a body that is computed once, in place of body, by the positions of the columns by which the
	// scan finds rows of it, and found the reader that does.
	held  *heldBody
	by    []int
	found *core.RowReader
	r     reader
	table *s4qlpb.CreateTable
	// access is how the scan reads the rows of the table.
	access access
	// subqueries holds what each subquery of the statement read, scalar or of EXISTS, in the order of
	// the text, once it is computed, for the event of the statement.
	subqueries []subqueryRead
	// windows counts the rows that the window functions of the statement see, or is nil without one.
	windows *windowCounts
}

func (s *scan) scanned() *scan {
	return s
}

func (s *scan) columns() []Column {
	return tableColumns(s.table)
}

// tableColumns of the table t: each column, in the order of the table, with its name and its declared
// type.
func tableColumns(t *s4qlpb.CreateTable) []Column {
	cs := make([]Column, len(t.GetColumns()))
	for i, c := range t.GetColumns() {
		cs[i] = Column{Name: displayName(c.GetName()), DeclType: typeName(c.GetType())}
	}
	return cs
}

func (s *scan) rows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	if s.runsThrough() {
		return passRows(ctx, s)
	}
	return cursorRows(s.cursor(ctx))
}

// runsThrough reports whether the rows are those of a body as it gives them.
func (s *scan) runsThrough() bool {
	return !s.access.none && s.held == nil && s.streams
}

// below is the body, for a scan for which runsThrough is true.
func (s *scan) below() source { return s.body }

func (s *scan) pass(ctx context.Context) (passing, error) {
	return rowWork(func(row []*s4qlpb.Value) ([]*s4qlpb.Value, verdict, error) { return row, goOn, nil }), ctx.Err()
}

// cursor over the rows of a scan for which runsThrough is false: those that s.held finds, or those of a table, which an
// access of no row reads too.
func (s *scan) cursor(ctx context.Context) cursor {
	if s.held != nil && !s.access.none {
		return &heldLookup{ctx: ctx, s: s}
	}
	return &scanCursor{ctx: ctx, s: s}
}

// values gives rows of constants.
type values struct {
	data [][]*s4qlpb.Value
}

func (v *values) rows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	return func(yield func([]*s4qlpb.Value, error) bool) {
		for _, row := range v.data {
			if err := ctx.Err(); err != nil {
				yield(nil, err)
				return
			}
			if !yield(row, nil) {
				return
			}
		}
	}
}

// project gives the columns of each row of its source at the positions, in their order: none if
// it has no positions.
type project struct {
	src       source
	positions []int
	// named are the columns of the rows.
	named []Column
	// reuse lets it overwrite the slice of the row that it gave last, as [lend] says.
	reuse bool
}

func (p *project) scanned() *scan {
	return p.src.scanned()
}

func (p *project) columns() []Column {
	return p.named
}

func (p *project) rows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	return passRows(ctx, p)
}

func (p *project) below() source { return p.src }

func (p *project) pass(context.Context) (passing, error) {
	var lent []*s4qlpb.Value
	return rowWork(func(row []*s4qlpb.Value) ([]*s4qlpb.Value, verdict, error) {
		out, err := picked(lent, row, p.positions)
		if p.reuse {
			lent = out
		}
		return out, goOn, err
	}), nil
}

// lend lets the scans below src overwrite the row that they gave last once the next one is asked for, and the joins and the lists
// their rows, as far as the operators between them and src keep no row either. Whoever reads the rows of src keeps none of their
// values when it asks for the next one. a is how far whoever reads them lets the scans read ahead. The rows of a body are not
// lent, but what it reads can be read ahead.
func lend(src source, a ahead) {
	switch s := src.(type) {
	case *named:
		lend(s.source, a)
	case *filter:
		if s.bugs == nil {
			lend(s.src, a)
		}
	case *project:
		s.reuse = true
		lend(s.src, a)
	case *resultRows:
		s.reuse = true
		lend(s.src, a)
	case *limit:
		lend(s.src, a.below(s))
	case *directRows:
		lend(&s.scan, a)
	case *nestedLoop:
		if s.keepsOuter() {
			return
		}
		s.reuse = true
		if s.inner.access.point != nil {
			// The lookup has one row at most, so it reads none that nobody takes, and each pair takes an outer row.
			lend(&s.inner, everyRow)
		} else {
			lend(&s.inner, a)
			if a.left != nil {
				// The pairs of one outer row can be all that the LIMIT takes.
				a = oneByOne
			}
		}
		lend(s.below(), a)
	case *aggregate:
		readAhead(s, a)
	case *scan:
		if !s.streams && s.held == nil {
			s.reuse, s.ahead = true, a
		} else {
			readAhead(s, a)
		}
	}
}

// readAhead tells the groupings below src that lent the rows which they read, also those in bodies, how far whoever reads the rows of
// src lets them read ahead. It lends no row of src.
func readAhead(src source, a ahead) {
	switch s := src.(type) {
	case *named:
		readAhead(s.source, a)
	case *shortened:
		readAhead(s.source, a)
	case *windowInput:
		readAhead(s.source, a)
	case *filter:
		readAhead(s.src, a)
	case *project:
		readAhead(s.src, a)
	case *resultRows:
		readAhead(s.src, a)
	case *limit:
		readAhead(s.src, a.below(s))
	case *nestedLoop:
		if a.left == nil {
			readAhead(s.below(), a)
		}
	case *aggregate:
		// A LIMIT above counts groups, and says nothing of the rows of one.
		if s.early && a.left == nil {
			lend(s.src, a)
		}
	case *scan:
		if s.streams && s.held == nil && s.body != nil {
			readAhead(s.body, a)
		}
	case *lazy:
		// It has no source before its first row.
		s.ahead = a
		for _, arm := range s.arms {
			readAhead(arm, a)
		}
		if s.src != nil {
			readAhead(s.src, a)
		}
	}
}

// ahead is how many rows a scan may take from the storage at once, as [core.Cursor.ReadAhead] says. A row that is read ahead and that
// nobody takes costs its pages, and a failure to read it would come without need. So a scan below a LIMIT reads none, nor one
// whose reading can end early for another reason that the statement states, such as at the first group.
type ahead struct {
	// first is the number for the first call of the storage, or 0 for one row in every call.
	first int
	// left is how many rows the LIMIT above the scan takes yet, or nil without one.
	left *int64
	// past is whether the scans read past a LIMIT, for the planted bug readsPastLimit.
	past bool
}

var (
	// everyRow is for a source of which every row is read, unless one fails.
	everyRow = ahead{first: core.MaxReadAhead}
	// oneByOne is for a source whose reading ends at a row that no operator can tell before it is read.
	oneByOne = ahead{}
)

// below is how far the source of the LIMIT l may read ahead where the rows of l may be read as a says.
func (a ahead) below(l *limit) ahead {
	switch {
	case a.past:
		return a
	case a.left != nil || a.first == 0:
		// It knows one LIMIT at most.
		return oneByOne
	}
	a.left = &l.left
	return a
}

// room gives a slice of n values: of, which the caller gives again for the next row, where it has as many, or else a new one.
func room(of []*s4qlpb.Value, n int) []*s4qlpb.Value {
	if of == nil || cap(of) < n {
		return make([]*s4qlpb.Value, n)
	}
	return of[:n]
}

// picked gives the values of the row at the positions, in their order, in the [room] of out.
func picked(out, row []*s4qlpb.Value, positions []int) ([]*s4qlpb.Value, error) {
	out = room(out, len(positions))
	for i, position := range positions {
		if err := asked(row[position], position); err != nil {
			return nil, err
		}
		out[i] = row[position]
	}
	return out, nil
}

// aggInput is one bound aggregate term computed by an [aggregate] operator: count(*), count(x),
// count(distinct x), min(x), max(x), sum(x), or avg(x). For the 1-argument forms, exactly one of
// col (>= 0), bound, or val supplies the argument value for each row.
type aggInput struct {
	agg   stmt.Aggregate
	span  stmt.Span
	col   int
	val   *s4qlpb.Value
	bound *expr.Bound
	// random is whether the argument calls randomblob, which only the planted bug bodyRandomOnce reads.
	random bool
	// typ is the type of the argument of a sum, an avg, or a total, and order the ORDER BY in its call.
	typ   expr.Type
	order callOrder
}

// eval computes the argument of a 1-argument aggregate on row.
func (a aggInput) eval(row []*s4qlpb.Value) (*s4qlpb.Value, error) {
	switch {
	case a.col >= 0:
		if a.col >= len(row) {
			return nil, internalError("the column at %v of a row of %v values", a.col, len(row))
		}
		return row[a.col], asked(row[a.col], a.col)
	case a.bound != nil:
		v, err := a.bound.Eval(row)
		if err != nil {
			return nil, fromExpr(err)
		}
		return v.Proto(), nil
	case a.val != nil:
		return a.val, nil
	}
	return nil, internalError("an aggregate argument without a source")
}

// cloneValue returns an owned copy of v whose text or blob bytes do not alias v's backing storage,
// so a value kept across rows of an aggregate scan outlives the row it came from. NULL is copied
// too: a source may give each row in the same values. A value that holds a blob never holds nil, so a
// blob of no bytes stays a blob.
func cloneValue(v *s4qlpb.Value) *s4qlpb.Value {
	return cloneInto(&s4qlpb.Value{}, v)
}

// cloneInto makes c, which is empty, the [cloneValue] of v, and gives it, or what stands for v where c cannot.
func cloneInto(c, v *s4qlpb.Value) *s4qlpb.Value {
	switch v.WhichKind() {
	case s4qlpb.Value_Integer_case:
		c.SetInteger(v.GetInteger())
	case s4qlpb.Value_Real_case:
		if expr.IsOpenZero(v) {
			return proto.CloneOf(v)
		}
		c.SetReal(v.GetReal())
	case s4qlpb.Value_Text_case:
		c.SetText(strings.Clone(v.GetText()))
	case s4qlpb.Value_Blob_case:
		c.SetBlob(bytes.Clone(v.GetBlob()))
	case s4qlpb.Value_Null_case:
		c.SetNull(&s4qlpb.Null{})
	default:
		return v
	}
	return c
}

// cloneValues gives [cloneValue] of each of the values, in a slice that holds nothing else.
func cloneValues(values []*s4qlpb.Value) []*s4qlpb.Value {
	out := make([]*s4qlpb.Value, len(values))
	for i, v := range values {
		out[i] = cloneValue(v)
	}
	return out
}

// cloneRecord gives [cloneValue] of each of the values of the key and of the row, in slices that hold nothing else. They
// share their memory, as they come and go together, and a value that is in both is there once.
func cloneRecord(key, row []*s4qlpb.Value) (ownKey, ownRow []*s4qlpb.Value) {
	n := len(key)
	out := make([]*s4qlpb.Value, n+len(row))
	shared := 0
	for i, v := range key {
		if slices.Contains(row, v) {
			shared++
			continue
		}
		out[i] = v
	}
	values := make([]s4qlpb.Value, len(out)-shared)
	next := func(v *s4qlpb.Value) *s4qlpb.Value {
		c := &values[0]
		values = values[1:]
		return cloneInto(c, v)
	}
	for i, v := range row {
		out[n+i] = next(v)
	}
	for i, v := range key {
		if out[i] != nil {
			out[i] = next(v)
		} else {
			out[i] = out[n+slices.Index(row, v)]
		}
	}
	return out[:n:n], out[n:]
}

// havingConditions separates the tests before the scan, after WHERE on
// each input row, and after the aggregates on each finished group.
type havingConditions struct {
	constant, row, group []*expr.Bound
}

func (a *aggregate) passesHaving(conditions []*expr.Bound, row []*s4qlpb.Value) (bool, error) {
	for _, condition := range conditions {
		v, err := condition.Eval(row)
		if err != nil {
			return false, fromExpr(err)
		}
		if a.bugs.groupHavingNull && len(a.group) > 0 && v.Null() {
			// The planted bug: only a definite false rejects a group.
			continue
		}
		if n, ok := v.Integer(); !ok || n == 0 {
			return false, nil
		}
	}
	return true, nil
}

// aggregate computes one row per nonempty group, or one row even over
// empty input without GROUP BY. The group key follows the aggregate slots.
type aggregate struct {
	src      source
	terms    []aggInput
	group    []int
	extremum int // one-based min/max selecting the representative row, or zero
	having   havingConditions
	where    *filter
	// inputs give the rows, each with the number of its failure after its keys, as [groupInputs.failed] gives it,
	// or are nil. A group has that of the row that stands for it.
	inputs *groupInputs
	// repeated checks the length of the rows of a group by columns that names one of them more than once, or is nil.
	repeated *groupInputs
	// firstRow makes it give the first row of each group, as [firstRows] says.
	firstRow bool
	// signed is whether the rows of a group of firstRow can have 0.0 and -0.0.
	signed bool
	// one is whether the first row that passes has the value of its min or max, as [endOf] says.
	one bool
	// early is whether it lends its rows, and the reading of its groups can end before the last one.
	early bool
	// seen tells the values of its count(distinct x) that it has counted, or is nil without one.
	seen *seenValues
	// sorted has its sums add in the order of their calls, or is nil without one.
	sorted *orderedSums
	// bugs planted in the engine, for the tests of this package.
	bugs bugs
}

// aggregate detects boundaries before evaluating WHERE so that a LIMIT
// can stop at the next key without computing anything from the next group.
func (r *resultList) aggregate(src source, bugs bugs) *aggregate {
	a := &aggregate{src: src, terms: r.aggTerms, group: r.group, extremum: r.extremum, repeated: r.repeated, having: r.having, bugs: bugs}
	if f, ok := src.(*filter); ok && len(r.group) > 0 {
		a.src, a.where = f.src, f
	}
	if bugs.groupCarry && len(a.group) > 0 {
		// The planted bug: advance the key one input too soon.
		a.src = &advancedKeys{source: a.src}
	}
	return a
}

func (a *aggregate) sameGroup(key, row []*s4qlpb.Value) (bool, error) {
	for i, pos := range a.group {
		// The planted bugs compare NULLs as in a predicate, or normalize
		// bytes before comparing keys that use binary collation.
		switch {
		case a.bugs.groupSignedZero && key[i].HasReal() && row[pos].HasReal() && math.Float64bits(key[i].GetReal()) != math.Float64bits(row[pos].GetReal()):
			// The planted bug compares real keys by representation.
			return false, nil
		case (a.bugs.groupNull || a.bugs.groupNullTail && i > 0) && key[i].HasNull():
			return false, nil
		case a.bugs.groupFoldText && key[i].HasText() && row[pos].HasText() && strings.EqualFold(key[i].GetText(), row[pos].GetText()):
			continue
		case a.bugs.groupTrimBlob && key[i].HasBlob() && row[pos].HasBlob() && bytes.Equal(bytes.TrimRight(key[i].GetBlob(), "\x00"), bytes.TrimRight(row[pos].GetBlob(), "\x00")):
			continue
		}
		// Integers and reals group by numeric value. Compare them
		// without rounding a large integer to float64.
		x, y := key[i], row[pos]
		if x.HasReal() && y.HasInteger() {
			x, y = y, x
		}
		if x.HasInteger() && y.HasReal() {
			f := y.GetReal()
			if f < -0x1p63 || f >= 0x1p63 || float64(int64(f)) != f || int64(f) != x.GetInteger() {
				return false, nil
			}
			continue
		}
		c, err := compareKey(key[i], row[pos])
		if err != nil || c != 0 {
			return false, err
		}
	}
	return true, nil
}

func (a *aggregate) scanned() *scan {
	return a.src.scanned()
}

func (a *aggregate) columns() []Column {
	cols := make([]Column, len(a.terms))
	for i, term := range a.terms {
		cols[i] = Column{Name: term.agg.String()}
	}
	if len(a.group) > 0 {
		src := a.src.columns()
		for _, pos := range a.group {
			cols = append(cols, src[pos])
		}
	}
	return cols
}

func (a *aggregate) rows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	return passRows(ctx, a)
}

func (a *aggregate) below() source { return a.src }

func (a *aggregate) pass(ctx context.Context) (passing, error) {
	if a.firstRow {
		return &firstRows{a: a}, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if ok, err := a.passesHaving(a.having.constant, nil); err != nil {
		return nil, err
	} else if !ok {
		return nil, a.src.scanned().begin(ctx)
	}
	if err := a.seen.open(); err != nil {
		return nil, err
	}
	g := &grouping{a: a, ctx: ctx, counts: make([]int64, len(a.terms)), bests: make([]*s4qlpb.Value, len(a.terms)), skip: a.bugs.groupDropFirst && len(a.group) > 0}
	if slices.ContainsFunc(a.terms, func(t aggInput) bool { return t.agg.Adds() }) {
		g.sums = make([]sum, len(a.terms))
	}
	if a.bugs.maxDropLast {
		g.prevBests = make([]*s4qlpb.Value, len(a.terms))
	}
	return g, nil
}

// grouping is the work of an [aggregate] that computes its groups. It holds one group, and gives it at the first row of
// the next one, or after the last row.
type grouping struct {
	a   *aggregate
	ctx context.Context
	// key of the group, or nil until a row of it has passed, and rows is the number of those that have.
	key  []*s4qlpb.Value
	rows int64
	// given is whether the group has been given, or left out by HAVING. The row that ended it then
	// begins the next one, in the same call or in the next.
	given bool
	// counts, sums, and bests are by the index of the term. sums is nil if no term adds.
	counts []int64
	sums   []sum
	bests  []*s4qlpb.Value
	// failure is that of the row that stands for the group, as [aggregate.inputs] says.
	failure int64
	// The rest is of planted bugs.
	prevBests, firstOut, scratch []*s4qlpb.Value
	blobBufs                     [][]byte
	skip                         bool
}

// begin the next group.
func (g *grouping) begin() error {
	if err := first(g.a.seen.reset(g.ctx), g.a.sorted.reset(g.ctx)); err != nil {
		return err
	}
	clear(g.counts)
	clear(g.sums)
	clear(g.bests)
	clear(g.prevBests)
	g.key, g.rows, g.given, g.firstOut = nil, 0, false, nil
	return nil
}

func (g *grouping) end(err error) ([]*s4qlpb.Value, verdict, error) {
	if err != nil {
		return nil, goOn, err
	}
	if g.a.bugs.groupDropLast && len(g.a.group) > 0 {
		// The planted bug: finish only when a new key arrives.
		return nil, goOn, nil
	}
	out, err := g.finish()
	return out, goOn, err
}

func (g *grouping) close() {
	_ = g.a.sorted.reset(g.ctx)
	_ = g.a.seen.close(g.ctx)
}

// finish the group: its row, or nil for one that is left out.
func (g *grouping) finish() ([]*s4qlpb.Value, error) {
	a := g.a
	if err := g.ctx.Err(); err != nil {
		return nil, err
	}
	if (a.bugs.countNoEmptyRow || len(a.group) > 0) && g.rows == 0 {
		// The planted bug: no row over an empty input.
		return nil, nil
	}
	if g.skip {
		// The planted bug: lose the first completed group.
		g.skip = false
		return nil, nil
	}
	out := make([]*s4qlpb.Value, len(a.terms))
	for i, term := range a.terms {
		switch term.agg {
		case stmt.AggCountStar:
			n := g.counts[i]
			if a.bugs.countDropLast && n > 0 {
				// The planted bug: the last row is left out.
				n--
			}
			out[i] = s4qlpb.Value_builder{Integer: new(n)}.Build()
		case stmt.AggCount:
			out[i] = s4qlpb.Value_builder{Integer: new(g.counts[i])}.Build()
		case stmt.AggCountDistinct:
			out[i] = s4qlpb.Value_builder{Integer: new(a.seen.count(i, g.counts[i]))}.Build()
		case stmt.AggSum, stmt.AggAvg, stmt.AggTotal:
			if err := a.sorted.finish(g.ctx, i, &g.sums[i]); err != nil {
				return nil, err
			}
			if term.agg == stmt.AggSum {
				if a.bugs.sumFinalOverflow {
					// The planted bug: ignore intermediate overflows that cancel.
					g.sums[i].overflow = g.counts[i] != 0
				}
				if a.bugs.sumEmptyZero && g.rows == 0 && term.col >= 0 {
					// The planted bug: start an empty column sum at a typed zero.
					g.sums[i].count = 1
					g.sums[i].approx = a.src.columns()[term.col].DeclType == "REAL"
				}
			} else if term.agg == stmt.AggAvg && a.bugs.avgCountsNull && g.sums[i].count > 0 {
				// The planted bug: divide by all passing rows.
				g.sums[i].count = g.rows
			}
			v, err := g.sums[i].result(term, &a.bugs)
			if err != nil {
				return nil, err
			}
			out[i] = v
		case stmt.AggMin, stmt.AggMax:
			best := g.bests[i]
			if a.bugs.maxDropLast && term.agg == stmt.AggMax && g.rows > 0 {
				// The planted bug: the last row is left out of max.
				best = g.prevBests[i]
			}
			if best == nil {
				out[i] = s4qlpb.Value_builder{Null: &s4qlpb.Null{}}.Build()
			} else {
				out[i] = best
			}
		}
	}
	if a.bugs.bodyRandomOnce {
		// The planted bug: one draw serves the aggregates that differ in their arguments.
		for i, term := range a.terms {
			if j := slices.IndexFunc(a.terms[:i], func(t aggInput) bool { return t.random && term.random && t.agg == term.agg }); j >= 0 {
				out[i] = out[j]
			}
		}
	}
	if g.firstOut != nil && g.rows >= 2 {
		out = append(out, g.firstOut...)
	}

	out = append(out, g.key...)
	if a.bugs.openZeroEager && slices.ContainsFunc(out, expr.IsOpenZero) {
		// The planted bug fails where nothing shows which zero it is.
		return nil, checkOpenZero(out)
	}
	ok, err := a.passesHaving(a.having.group, out)
	if err != nil {
		return nil, err
	}
	// The planted bug fails for a group that HAVING leaves out.
	if !ok && (!a.bugs.carriedBeforeHaving || g.failure == 0) {
		return nil, nil
	}
	if g.failure > 0 {
		return nil, a.inputs.failures[g.failure-1]
	}
	// The values go before the row, which can take room of the same budget.
	if err := first(a.seen.reset(g.ctx), a.sorted.reset(g.ctx)); err != nil {
		return nil, err
	}
	return out, nil
}

func (g *grouping) row(row []*s4qlpb.Value) ([]*s4qlpb.Value, verdict, error) {
	a := g.a
	keyRow := row
	if a.bugs.groupCarry && len(a.group) > 0 {
		row, keyRow = row[:len(row)/2], row[len(row)/2:]
	}
	if g.key != nil {
		if !g.given {
			same, err := a.sameGroup(g.key, keyRow)
			if err != nil {
				return nil, goOn, err
			}
			if !same {
				out, err := g.finish()
				if err != nil {
					return nil, goOn, err
				}
				if g.given = true; out != nil {
					return out, again, nil
				}
			}
		}
		if g.given {
			if err := g.begin(); err != nil {
				return nil, goOn, err
			}
		}
	}
	if a.where != nil {
		ok, err := a.where.holds(row)
		if err != nil {
			return nil, goOn, err
		}
		if !ok {
			return nil, goOn, nil
		}
	}
	if ok, err := a.passesHaving(a.having.row, row); err != nil {
		return nil, goOn, err
	} else if !ok {
		return nil, goOn, nil
	}
	if a.repeated != nil {
		if err := a.repeated.checkStored(row); err != nil {
			return nil, goOn, err
		}
	}
	if a.bugs.groupLastKey {
		// The planted bug copies the key again on every input.
		g.key = nil
	}
	if g.key == nil {
		for _, pos := range a.group {
			if err := asked(keyRow[pos], pos); err != nil {
				return nil, goOn, err
			}
			if a.bugs.aliasGroup {
				// The planted bug holds a key from the scan buffer.
				g.key = append(g.key, keyRow[pos])
			} else {
				g.key = append(g.key, cloneValue(keyRow[pos]))
			}
		}
		if a.inputs != nil {
			g.failure = keyRow[len(keyRow)-1].GetInteger()
		}
	} else {
		for i, pos := range a.group {
			g.key[i] = a.bugs.meet(g.key[i], keyRow[pos], a.bugs.groupZeroFirst)
		}
	}
	// Only the key values can be observed outside aggregates.
	// The last min/max replaces the representative on improvement,
	// and on every NULL until it sees its first non-NULL.
	won := a.extremum != 0 && (g.bests[a.extremum-1] == nil)
	g.rows++
	if a.bugs.carriedGroupEvery && a.inputs != nil {
		// The planted bug fails with any row of the group.
		g.failure = max(g.failure, keyRow[len(keyRow)-1].GetInteger())
	}
	evalRow := row
	if a.bugs.aggNoCopyWinner {
		// The planted bug: reuse a single row buffer across scan iterations without cloning winners.
		if g.scratch == nil {
			g.scratch = make([]*s4qlpb.Value, len(row))
			g.blobBufs = make([][]byte, len(row))
			for j := range g.scratch {
				g.scratch[j] = &s4qlpb.Value{}
			}
		}
		for j := range row {
			overwriteValue(g.scratch[j], row[j], &g.blobBufs[j])
		}
		evalRow = g.scratch
	}
	for i, term := range a.terms {
		switch term.agg {
		case stmt.AggCountStar:
			g.counts[i]++
		case stmt.AggCount, stmt.AggSum, stmt.AggAvg, stmt.AggTotal:
			// SQLite computes the terms of the ORDER BY in the call before the argument.
			key, err := a.sorted.keyOf(i, term, evalRow)
			if err != nil {
				return nil, goOn, err
			}
			v, err := term.eval(evalRow)
			if err != nil {
				return nil, goOn, err
			}
			switch {
			case term.agg == stmt.AggCount:
				if !v.HasNull() || a.bugs.countArgCountsNull {
					g.counts[i]++
				}
			case term.agg == stmt.AggSum && (a.bugs.sumWrap || a.bugs.sumFinalOverflow) && v.HasInteger():
				g.sums[i].addWrapping(v.GetInteger(), &g.counts[i])
			default:
				held := false
				if key != nil {
					if held, err = a.sorted.add(g.ctx, i, term, key, v); err != nil {
						return nil, goOn, err
					}
				}
				switch {
				case held:
				case term.order.settled || a.bugs.sumsOneOrder:
					// The planted bug sumsOneOrder has the order in which the rows come decide on an overflow.
					g.sums[i].add(v)
				default:
					g.sums[i].addInAnyOrder(v)
				}
			}
		case stmt.AggCountDistinct:
			v, err := term.eval(evalRow)
			if err != nil {
				return nil, goOn, err
			}
			isNew, err := a.seen.add(g.ctx, i, term, v)
			if err != nil {
				return nil, goOn, err
			}
			if isNew {
				g.counts[i]++
			}
		case stmt.AggMin, stmt.AggMax:
			if a.bugs.maxDropLast && term.agg == stmt.AggMax {
				g.prevBests[i] = g.bests[i]
			}
			v, err := term.eval(evalRow)
			if err != nil {
				return nil, goOn, err
			}
			if v.HasNull() {
				if a.bugs.minTakesNull && term.agg == stmt.AggMin {
					// The planted bug: min takes NULL as smaller than every non-NULL value.
					g.bests[i] = cloneValue(v)
				}
				continue
			}
			if g.bests[i] == nil {
				if a.bugs.aggNoCopyWinner {
					g.bests[i] = v
				} else {
					g.bests[i] = cloneValue(v)
				}
				continue
			}
			if a.bugs.minTakesNull && term.agg == stmt.AggMin && g.bests[i].HasNull() {
				continue
			}
			var c int
			if a.bugs.maxByLength && term.agg == stmt.AggMax && (v.HasText() && g.bests[i].HasText() || v.HasBlob() && g.bests[i].HasBlob()) {
				// The planted bug: compare text or blobs by length first.
				c = compareByLength(v, g.bests[i])
			} else {
				c, err = compare(v, g.bests[i])
				if err != nil {
					return nil, goOn, err
				}
			}
			if c == 0 {
				g.bests[i] = a.bugs.meet(g.bests[i], v, a.bugs.extremumZeroFirst)
				continue
			}
			if term.agg == stmt.AggMin && c < 0 || term.agg == stmt.AggMax && c > 0 {
				won = won || i == a.extremum-1
				if a.bugs.aggNoCopyWinner {
					g.bests[i] = v
				} else {
					g.bests[i] = cloneValue(v)
				}
			}
		}
	}
	// The planted bugs keep the failure of the first row, and that of any row.
	if won && a.inputs != nil && !a.bugs.carriedGroupFirst && !a.bugs.carriedGroupEvery {
		g.failure = keyRow[len(keyRow)-1].GetInteger()
	}
	// The planted bug maxByLength compares every row, also where the first from the end of a key has the max.
	if a.one && !a.bugs.maxByLength {
		return nil, enough, nil
	}
	if a.bugs.aggExprFromFirst && len(a.group) == 0 && g.rows == 1 {
		// The planted bug: snapshot the first row's aggregate values for outer expressions.
		g.firstOut = make([]*s4qlpb.Value, len(a.terms))
		for i, term := range a.terms {
			switch term.agg {
			case stmt.AggCountStar, stmt.AggCount, stmt.AggCountDistinct:
				g.firstOut[i] = s4qlpb.Value_builder{Integer: new(g.counts[i])}.Build()
			case stmt.AggSum, stmt.AggAvg, stmt.AggTotal:
				var err error
				if g.firstOut[i], err = g.sums[i].result(term, &a.bugs); err != nil {
					return nil, goOn, err
				}
			case stmt.AggMin, stmt.AggMax:
				if g.bests[i] == nil {
					g.firstOut[i] = s4qlpb.Value_builder{Null: &s4qlpb.Null{}}.Build()
				} else {
					g.firstOut[i] = cloneValue(g.bests[i])
				}
			}
		}
	}
	return nil, goOn, nil
}

// filter gives the rows of its source for which every one of its conditions is true, in the order
// of the source.
type filter struct {
	src        source
	conditions []condition
	limit      int
	// again computes the subqueries of the conditions again, and the access of the scan for their
	// values, for the planted bug ownChanges, or is nil.
	again func(ctx context.Context) error
	// bugs planted in the rows that it gives, or nil: see [bugs.repeated].
	bugs *bugs
	// crossed are the bugs planted in the conditions of a row.
	crossed crossedBugs
}

// condition of a [filter] on a row: the value at position compared with value by op, or tested for
// NULL, with a value of nil.
//
// With an expression, test computes the side that the condition tests, in place of the value at
// position, and per computes the value, in place of value, for each row; a condition with either is
// computed, as [condition.computed] says, and serves no access, as [bounds] says. constant computes
// value once for each run of the statement, as [build.constants] does, before the access is chosen.
type condition struct {
	position int
	op       stmt.Operator
	value    *s4qlpb.Value
	// valueFirst reports whether the statement writes the value on the left, as [Condition] says;
	// op is the operator turned round then. It is read only by the planted bug unturnedBound and by
	// tests: op is never to be turned round again from it.
	valueFirst bool
	// test, per, and constant are the expressions of the condition, each nil where it has none.
	test, per, constant *expr.Bound
	// paired reports whether the value of the condition is the column alone at pair of the row, as in
	// `a = b`, in place of value.
	paired bool
	pair   int
	// fixed reports whether the condition tests a value without a column, [Condition.Tested], which has
	// one value for each run of the statement: tested, which testedConstant computes if it is an
	// expression. position is -1 then.
	fixed          bool
	tested         *s4qlpb.Value
	testedConstant *expr.Bound
	// once reports whether the condition is one between values: what it tests is fixed, and so is
	// everything that it is compared with. It holds for every row or for none, which outcome says once
	// [build.settle] has tested it, before the access is chosen. inLoop reports whether it has a subquery,
	// so that SQLite tests it on each row, after the conditions before it in the text.
	once, outcome, inLoop bool
	// on is the number of the join whose ON has the condition, from 1, or 0. match reports whether that is a
	// left join, whose ON leaves out no row.
	on    int
	match bool
	// bugs planted in the conditions of arithmetic, for the tests of this package: see [bugs].
	nullCompares, errorSkipsRow, unserved bool
	// list of IN and NOT IN: for each element, in the order of the text, the condition `x = element`
	// that [elements] gives, with the value of the element, or the column or the expression that
	// computes it for each row. The side that the condition tests is its own, position or test, which
	// it computes once for each row. For LIKE and NOT LIKE it holds the pattern and then the escape
	// character, if there is one, in the same way. Nil for every other operator.
	list []condition
	// points holds the values of the list, as [distinctOf] gives them, once [build.constants] has computed
	// it, where the condition tests a column and no element is computed for each row; nil otherwise.
	// listNull is whether the list has a NULL then.
	points   []*s4qlpb.Value
	listNull bool
	// unlisted is whether an IN inside an OR, as [servingOf] gives it, fails for a value of its list that is too long.
	unlisted bool
	// equals is whether every side of an OR, as [servingSides] gives it, is one = of the same column.
	equals bool
	// set of IN and NOT IN of a subquery, or nil. The list is nil then.
	set *inSet
	// not is set for NOT EXISTS.
	not bool
	// lateral and testedLateral give, for each row, the value of the condition and what it tests, where that
	// is a correlated subquery; nil otherwise. One of IN is in set.
	lateral, testedLateral *lateral
	// subqueries is set where both sides are scalar subqueries, of which one at least is correlated.
	subqueries bool
	// matcher gives LIKE for [stmt.OpLike] and [stmt.OpNotLike].
	matcher expr.LikeFunc
	// sides of [stmt.OpOr], each the conditions that AND joins, in the order of the text; nil for every
	// other operator. position is -1 then, and of the rest the condition has once, outcome, inLoop, on, match,
	// first, and bugs only.
	sides [][]condition
	// first computes what a condition inside an OR computes once, for the first row that reaches it, as
	// [build.later] says; nil once it has, and for every other condition.
	first func() error
	// bugs planted in an OR, for the tests of this package, or nil: see [bugs.either].
	bugs *bugs
	// atStart holds the [textsAtStart] of a condition inside an OR.
	atStart []*expr.Bound
}

// perRow reports whether the condition has a side that is computed for each row, or compares two
// columns of the row, or is IN, NOT IN, LIKE, or NOT LIKE, or tests a value without a column, or is an
// OR. None of these serves an access but IN, as [condition.serves] says.
func (c condition) perRow() bool {
	// With the planted bug constantsServeNothing, unserved is set for a constant.
	return c.fixed || c.test != nil || c.per != nil || c.paired || c.unserved || c.list != nil || c.set != nil || c.sides != nil || c.correlated()
}

// correlated reports whether the condition has a correlated subquery.
func (c condition) correlated() bool {
	return c.lateral != nil || c.testedLateral != nil || c.set != nil && c.set.lateral != nil
}

// serves reports whether the condition may serve the access on its own: one that is not computed for each row, or
// an IN of a list as [condition.listed] says.
func (c condition) serves() bool {
	return !c.perRow() || c.op == stmt.OpIn && c.listed()
}

// listed reports whether the condition is IN or NOT IN of a list that tests a column, and of which no
// element is computed for each row.
func (c condition) listed() bool {
	return c.list != nil && !isLike(c.op) && c.position >= 0 && c.test == nil && !slices.ContainsFunc(c.list, condition.perRow)
}

// bounds of the conditions: those that may serve the access, which are those that compare a column
// with a value of one run of the statement, or with a list of them, or test it for NULL, and each OR, of which
// [servingSides] says what serves. A condition that is computed for each row is left to the filter.
func bounds(conditions []condition) []condition {
	if !slices.ContainsFunc(conditions, func(c condition) bool { return !c.serves() && c.sides == nil }) {
		return conditions
	}
	var bs []condition
	for _, c := range conditions {
		if c.serves() || c.sides != nil {
			bs = append(bs, c)
		}
	}
	return bs
}

func (f *filter) columns() []Column {
	return f.src.columns()
}

func (f *filter) scanned() *scan {
	return f.src.scanned()
}

func (f *filter) rows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	return f.bugs.repeated(f, passRows(ctx, f))
}

func (f *filter) below() source { return f.src }

func (f *filter) pass(context.Context) (passing, error) {
	return rowWork(func(row []*s4qlpb.Value) ([]*s4qlpb.Value, verdict, error) {
		ok, err := f.holds(row)
		if err != nil && f.crossed.failedRowGiven {
			// The planted bug.
			return row, goOn, err
		}
		if err != nil || !ok {
			return nil, goOn, err
		}
		return row, goOn, nil
	}), nil
}

// holds reports whether every condition is true of the row.
func (f *filter) holds(row []*s4qlpb.Value) (bool, error) {
	if f.crossed != (crossedBugs{}) {
		return f.crossed.holds(f, row)
	}
	return all(f.conditions, row, f.limit)
}

// holds reports whether the condition is true of the row. A comparison with NULL on either side is
// neither true nor false, as in SQLite, and gives false, as a WHERE leaves the row out for both. A
// test for NULL is always true or false.
func (c *condition) holds(row []*s4qlpb.Value, limit int) (bool, error) {
	if c.once {
		return c.outcome, nil
	}
	if c.sides != nil {
		return c.either(row, limit)
	}
	if c.op == stmt.OpExists {
		// The value of EXISTS, 1 or 0, which the statement computes once, or, for a correlated subquery, for
		// each row.
		if c.lateral != nil {
			v, err := c.lateral.value(row)
			if err != nil {
				return false, err
			}
			if c.not && c.lateral.checked.how.bugs.lateralNullExists && c.lateral.nullArgument(row) {
				return false, nil
			}
			return existing(v, c.not), nil
		}
		return c.exists(), nil
	}
	if isLike(c.op) {
		return c.like(row)
	}
	if c.list != nil || c.set != nil {
		return c.in(row, limit)
	}
	if c.testedLateral != nil && (c.op == stmt.OpIsNull || c.op == stmt.OpIsNotNull) {
		v, err := c.testedLateral.value(row)
		return err == nil && v.HasNull() == (c.op == stmt.OpIsNull), err
	}
	if c.test != nil || c.per != nil || c.fixed || c.lateral != nil {
		ok, err := c.computed(row)
		if err != nil && c.errorSkipsRow && errors.Is(err, expr.ErrEvaluation) {
			// The planted bug: the row is left out.
			return false, nil
		}
		return ok, err
	}
	if c.position < 0 || c.position >= len(row) {
		return false, internalError("a condition of the column at %v of a row of %v values", c.position, len(row))
	}
	// The rows share the condition, so its value stays as it is.
	v, value := row[c.position], c.value
	if c.paired {
		if c.pair < 0 || c.pair >= len(row) {
			return false, internalError("a condition of the column at %v of a row of %v values", c.pair, len(row))
		}
		value = row[c.pair]
		if err := asked(value, c.pair); err != nil {
			return false, err
		}
		if c.nullCompares && (v.HasNull() || value.HasNull()) && c.op != stmt.OpIsNull && c.op != stmt.OpIsNotNull {
			// The planted bug.
			return true, nil
		}
	}
	if err := asked(v, c.position); err != nil {
		return false, err
	}
	switch c.op {
	case stmt.OpIsNull:
		return v.HasNull(), nil
	case stmt.OpIsNotNull:
		return !v.HasNull(), nil
	}
	if v.HasNull() || value.HasNull() {
		return false, nil
	}
	n, err := compare(v, value)
	if err != nil {
		return false, err
	}
	switch c.op {
	case stmt.OpEqual:
		return n == 0, nil
	case stmt.OpNotEqual:
		return n != 0, nil
	case stmt.OpLess:
		return n < 0, nil
	case stmt.OpLessOrEqual:
		return n <= 0, nil
	case stmt.OpGreater:
		return n > 0, nil
	case stmt.OpGreaterOrEqual:
		return n >= 0, nil
	}
	return false, internalError("a condition with the operator %v", int(c.op))
}

// exists reports whether the EXISTS or the NOT EXISTS of the value 1 or 0 is true. No value is true of neither.
func (c *condition) exists() bool { return existing(c.value, c.not) }

// existing is [condition.exists] of the value v of an EXISTS, or a NOT EXISTS with not.
func existing(v *s4qlpb.Value, not bool) bool { return v.HasInteger() && (v.GetInteger() == 1) == !not }

// computed reports whether the condition, whose side that it tests or whose value is computed for
// each row, is true of the row. It computes both sides, in the order of the text, also where the
// first is NULL, so that an error of the second comes, as an operator of arithmetic computes both its
// operands; the first error ends it. A side that is NULL makes the comparison neither true nor false,
// and it gives false. The types of the two sides are one, which the checks of the statement made
// sure of. A test for NULL has one side. One beside a correlated subquery is computed as [condition.beside] says.
func (c condition) computed(row []*s4qlpb.Value) (bool, error) {
	var tested, value scalar
	var err error
	if c.lateral != nil || c.testedLateral != nil {
		if tested, value, err = c.beside(row); err != nil {
			return false, err
		}
		return c.compares(tested, value)
	}
	if c.test != nil && (c.op == stmt.OpIsNull || c.op == stmt.OpIsNotNull) {
		v, err := c.test.Eval(row)
		if err != nil {
			return false, fromExpr(err)
		}
		return v.Null() == (c.op == stmt.OpIsNull), nil
	}
	if c.valueFirst {
		if value, err = c.valueOf(row); err != nil {
			return false, err
		}
	}
	if c.test != nil {
		v, err := c.test.Eval(row)
		if err != nil {
			return false, fromExpr(err)
		}
		if tested, err = scalarOf(v); err != nil {
			return false, err
		}
	}
	if !c.valueFirst {
		if value, err = c.valueOf(row); err != nil {
			return false, err
		}
	}
	if c.test == nil {
		if tested, err = c.testedOf(row); err != nil {
			return false, err
		}
	}
	return c.compares(tested, value)
}

// beside gives the sides of a comparison with a correlated subquery for the row. As SQLite does, it computes the
// other side first, or, of two subqueries, the first in the text, and leaves the second side NULL where the first
// is, without a run of its subquery.
func (c condition) beside(row []*s4qlpb.Value) (tested, value scalar, err error) {
	if c.testedLateral != nil && !c.subqueries {
		if value, err = c.valueOf(row); err == nil && value.class != classAny {
			tested, err = c.testedOf(row)
		}
		return tested, value, err
	}
	if c.test != nil {
		v, err := c.test.Eval(row)
		if err != nil {
			return tested, value, fromExpr(err)
		}
		if tested, err = scalarOf(v); err != nil {
			return tested, value, err
		}
	} else if tested, err = c.testedOf(row); err != nil {
		return tested, value, err
	}
	if tested.class != classAny {
		value, err = c.valueOf(row)
	}
	return tested, value, err
}

// compares reports whether the comparison of the condition is true of the two sides.
func (c condition) compares(tested, value scalar) (bool, error) {
	if tested.class == classAny || value.class == classAny {
		// With the planted bug nullCompares, true.
		return c.nullCompares, nil
	}
	n, err := compareScalars(tested, value)
	if err != nil {
		return false, err
	}
	switch c.op {
	case stmt.OpEqual:
		return n == 0, nil
	case stmt.OpNotEqual:
		return n != 0, nil
	case stmt.OpLess:
		return n < 0, nil
	case stmt.OpLessOrEqual:
		return n <= 0, nil
	case stmt.OpGreater:
		return n > 0, nil
	case stmt.OpGreaterOrEqual:
		return n >= 0, nil
	}
	return false, internalError("a computed condition with the operator %v", int(c.op))
}

// in reports whether the condition of IN or NOT IN is true of the row. It computes the side that it
// tests, and then looks its value up in points, where that side is a column and the elements are
// computed once, or computes every element, in the order of the text, also after one that is equal and beside a NULL, so that
// the error of any of them comes, as the evaluator computes IN; the first error ends it. Any text or
// blob element computed here whose 1-column record exceeds limit fails with SQLite's `string or blob
// too big`. IN is true where the side equals an element, as = compares them, and NOT IN where
// it equals none and neither it nor an element is NULL. Otherwise IN is false or NULL, and a WHERE
// leaves the row out for both. The types of the side and of each element are one, which the checks
// of the statement made sure of.
func (c condition) in(row []*s4qlpb.Value, limit int) (bool, error) {
	var tested scalar
	var err error
	if c.test != nil {
		var v expr.Value
		if v, err = c.test.Eval(row); err != nil {
			return false, fromExpr(err)
		}
		tested, err = scalarOf(v)
	} else {
		tested, err = c.testedOf(row)
	}
	if err != nil {
		return false, err
	}
	if c.set != nil {
		if c.set.lateral != nil {
			return c.set.lateral.holds(tested, row)
		}
		return c.set.holds(tested)
	}
	found, null := false, tested.class == classAny
	list := c.list
	if c.points != nil {
		// The elements are computed, so their order decides nothing, and a long list is searched.
		if !null {
			if _, found = slices.BinarySearchFunc(c.points, row[c.position], func(a, b *s4qlpb.Value) int {
				n, e := compare(a, b)
				err = cmp.Or(err, e)
				return n
			}); err != nil {
				return false, err
			}
		}
		null, list = null || c.listNull, nil
	}
	for _, e := range list {
		v, err := e.element(row)
		if err != nil {
			return false, err
		}
		if limit > 0 && (v.class == classText || v.class == classBlob) && expr.InRecordLength(len(v.s), v.class == classText) > limit {
			return false, &stepError{err: tooBig()}
		}
		switch {
		case v.class == classAny:
			null = true
		case !found && tested.class != classAny:
			n, err := compareScalars(tested, v)
			if err != nil {
				return false, err
			}
			found = n == 0
		}
	}
	if c.op == stmt.OpIn {
		return found, nil
	}
	return !found && !null, nil
}

// testedOf the row: the value of the side that the condition tests, where it is no expression that is
// computed for each row: the one value of a side without a column, or else that of its column.
func (c condition) testedOf(row []*s4qlpb.Value) (scalar, error) {
	if c.testedLateral != nil {
		v, err := c.testedLateral.value(row)
		if err != nil {
			return scalar{}, err
		}
		return protoScalar(v)
	}
	if c.fixed {
		return protoScalar(c.tested)
	}
	if c.position < 0 || c.position >= len(row) {
		return scalar{}, internalError("a condition of the column at %v of a row of %v values", c.position, len(row))
	}
	return protoScalar(row[c.position])
}

// settle tests each of the conditions that is one between values and has a subquery, once the values of
// the subqueries are computed, so that it has its outcome before any row is read. [build.constants] has
// tested those without a subquery. In a [readOnly] transaction it tests none, as nothing is computed
// there. An OR between values is not tested, and so computes nothing, where the statement reads nothing,
// or where another condition leaves no row that SQLite tests before it: one before it in the text, or
// one without a subquery, for an OR with one that is not in ON of a left join.
func (b build) settle(conditions []condition) error {
	return b.test(conditions, true)
}

// test each of the conditions between values that has a subquery, if inLoop, or that has none, for its
// outcome.
func (b build) test(conditions []condition, inLoop bool) error {
	if _, lookups := b.r.(readOnly); lookups {
		return nil
	}
	// reached reports whether the conditions that SQLite tests before the one at i leave it a row, which
	// one of ON of a left join always does for one outside that ON. In ON of a left join a condition with a
	// subquery is tested after those before it in the text alone.
	reached := func(i int) bool {
		for j, o := range conditions {
			before := j < i && (inLoop || !o.inLoop) || inLoop && !o.inLoop && !conditions[i].match
			never := o.once && !o.outcome || conditions[i].match && o.op == stmt.OpExists && o.value != nil && !o.exists()
			if before && never && (!o.match || o.on == conditions[i].on) {
				return false
			}
		}
		return true
	}
	for i := range conditions {
		c := &conditions[i]
		if !c.once || c.inLoop != inLoop {
			continue
		}
		var err error
		switch {
		case c.sides != nil:
			switch {
			case b.none:
				c.outcome = true
			case reached(i):
				c.outcome, err = c.either(nil, b.limit)
			}
		case c.op == stmt.OpIsNull:
			c.outcome = c.tested.HasNull()
		case c.op == stmt.OpIsNotNull:
			c.outcome = !c.tested.HasNull()
		case isLike(c.op):
			c.outcome, err = c.like(nil)
		case c.list != nil || c.set != nil:
			c.outcome, err = c.in(nil, b.limit)
		default:
			c.outcome, err = c.computed(nil)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// emptied reports whether a condition between values leaves no row of the conditions, in the order in
// which the rows are tested, so that none has to be read. SQLite tests one without a subquery before
// it opens the table. One with a subquery it tests on each row, so the error of a condition before it
// comes first, and the rows are read where such a condition computes a value of the row.
func emptied(conditions []condition) bool {
	computes := false
	for _, c := range conditions {
		if !c.once {
			computes = computes || c.computes()
		} else if !c.outcome && (!c.inLoop || !computes) {
			return true
		}
	}
	return false
}

// computes reports whether the condition may fail for a row, because it computes a value for it, or one
// for the first row that reaches it.
func (c condition) computes() bool {
	return c.test != nil || c.per != nil || c.list != nil || c.first != nil || c.correlated() ||
		slices.ContainsFunc(c.sides, func(side []condition) bool { return slices.ContainsFunc(side, condition.computes) })
}

// element of IN or NOT IN, the condition e of [condition.list], for the row: the column at its pair,
// or the value that it computes, or its value.
func (e condition) element(row []*s4qlpb.Value) (scalar, error) {
	if !e.paired {
		return e.valueOf(row)
	}
	if e.pair < 0 || e.pair >= len(row) {
		return scalar{}, internalError("an element of IN of the column at %v of a row of %v values", e.pair, len(row))
	}
	return protoScalar(row[e.pair])
}

// elements of the condition fc of IN or NOT IN: the condition `x = element` of each element, in the
// order of the text, which the walk, the values, the types, and the constants of a condition check
// and compute as those of a comparison, so that each element meets the refusals and the errors that
// the comparison of the side with it meets, at the same time.
func elements(fc Condition) []Condition {
	es := make([]Condition, len(fc.List))
	for i, e := range fc.List {
		es[i] = Condition{Column: fc.Column, Expression: fc.Expression, Operator: stmt.OpEqual, Value: e}
	}
	return es
}

// valueOf the condition for the row: the value of per or of a correlated subquery, or the value of the
// condition.
func (c condition) valueOf(row []*s4qlpb.Value) (scalar, error) {
	if c.lateral != nil {
		v, err := c.lateral.value(row)
		if err != nil {
			return scalar{}, err
		}
		return protoScalar(v)
	}
	if c.per == nil {
		return protoScalar(c.value)
	}
	v, err := c.per.Eval(row)
	if err != nil {
		return scalar{}, fromExpr(err)
	}
	return scalarOf(v)
}

// compare the values a and b, which are of one type and not NULL, as SQLite compares them: integers
// and reals by their number, with 0.0 the same as -0.0, and text and blobs by their bytes, as
// memcmp compares them, with the shorter first where it begins the other, as the collation BINARY
// compares text. It gives a negative number if a is less than b, 0 if they are equal, and a positive
// number otherwise.
func compare(a, b *s4qlpb.Value) (int, error) {
	if a.WhichKind() != b.WhichKind() {
		return 0, internalError("a comparison of a value of kind %v with one of kind %v", a.WhichKind(), b.WhichKind())
	}
	switch a.WhichKind() {
	case s4qlpb.Value_Integer_case:
		return cmp.Compare(a.GetInteger(), b.GetInteger()), nil
	case s4qlpb.Value_Real_case:
		return cmp.Compare(a.GetReal(), b.GetReal()), nil
	case s4qlpb.Value_Text_case:
		return strings.Compare(a.GetText(), b.GetText()), nil
	case s4qlpb.Value_Blob_case:
		return bytes.Compare(a.GetBlob(), b.GetBlob()), nil
	}
	return 0, internalError("a comparison of values of kind %v", a.WhichKind())
}

// limit gives the first n rows of its source, in the order of the source, and ends the loop over the
// source with the last of them, so the source reads no row after it. With an n of 0 it gives no row,
// and does not start the source, which then reads nothing.
type limit struct {
	src source
	n   int64
	// left is how many rows it takes yet, in the run that pass began last.
	left int64
}

func (l *limit) columns() []Column {
	return l.src.columns()
}

func (l *limit) scanned() *scan {
	return l.src.scanned()
}

func (l *limit) rows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	return passRows(ctx, l)
}

func (l *limit) below() source { return l.src }

func (l *limit) pass(ctx context.Context) (passing, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if l.n <= 0 {
		return nil, l.src.scanned().begin(ctx)
	}
	l.left = l.n
	return rowWork(func(row []*s4qlpb.Value) ([]*s4qlpb.Value, verdict, error) {
		if l.left--; l.left == 0 {
			return row, enough, nil
		}
		return row, goOn, nil
	}), nil
}

// insertCounts are what an insert counts for the event of its statement.
type insertCounts struct {
	// updated is how often its DO UPDATE changed a row, also before a row that fails.
	updated int64
	// failed is the number, from 1, of the row that failed, or 0.
	failed int
}

// insert writes each row of its source into a table as a new row, and fails with SQLite's error for a
// row whose key the table has, also one that an earlier row of the source wrote. Each row of the
// source has a value for each column of the table, in the order of the table, and for a column that the
// statement leaves out the literal of its default, or NULL without one, or no value yet where its
// default or the value that the statement gives is an expression, which the insert computes.
//
// Its check refuses a value of another type than its column, with "not supported", before the insert
// writes a row. SQLite's error for NULL in a column that does not take it, the key among them, comes
// before that for an insert of one row, and when its row is written for one of several rows, or that
// computes a value or a default, as [insert.check] says.
type insert struct {
	// kept receives checked expressions as the insert binds its rows.
	kept  *keptRun
	w     writer
	table *s4qlpb.CreateTable
	// key holds the positions of the columns of the primary key of the table, in key order.
	key []int
	src *values
	// exprs are the expressions that the values of each row of the source come from, in the order of
	// the table, with nil for a column that the statement leaves out, for the messages of the errors
	// of the check.
	exprs [][]Expr
	// positions are those of the columns of the values of a row, in the order of the text, args the
	// arguments of the statement, and values the expressions of each row, in the order of the text, once
	// [insert.bindValues] has bound them.
	positions []int
	args      []*s4qlpb.Value
	values    [][]boundValue
	// defaults holds, at the position of its column, the default of each column that the statement
	// leaves out and whose default is an expression, and nil for every other column. A row of the
	// source has nil for such a column, which [insert.complete] computes for the row that it writes.
	// bound holds the expressions that [insert.compute] has bound, and first the first row with its
	// defaults, once [insert.computeFirst] has computed them.
	defaults []*s4qlpb.Expression
	bound    []boundDefault
	first    []*s4qlpb.Value
	// readFirst reports whether the insert has several rows and a RETURNING, so that SQLite reads all
	// of them into a temporary table before it writes the first. held keeps the values of their
	// expressions from [insert.check] to [insert.complete], as [insert.hold] says, or is nil, and usage
	// is the budget of the statement that it counts against.
	readFirst bool
	held      *core.ReadSpool
	usage     *core.SpoolUsage
	insertCounts
	// limit is the length limit of the database, which no text that a default computes passes.
	limit int
	// env gives the time of the statement and the host's random bytes, which a default is computed
	// with as every other expression of the statement is.
	env expr.Env
	// ret holds the rows of its RETURNING, or is nil for an insert without one.
	ret *returning
	// skipUnique is the planted bug that writes a row without the check of its key, so that it
	// replaces the row with its key.
	skipUnique bool
	keyBugs    keyBugs
	// zeros are the planted bugs of a -0.0 in a REAL column.
	zeros zeroBugs
	// convertReal is the planted bug that stores a real that is a whole number in an INT or INTEGER
	// column as the integer.
	convertReal bool
	// uniqueFirst, defaultErrorNull, and operandsReversed are the planted bugs of their names: see
	// [bugs].
	uniqueFirst, defaultErrorNull, operandsReversed bool
	// keepDefaults is the engine of the planted bug defaultKept.
	keepDefaults *Engine
	// plantedForms changes a default for the planted bugs of [bugs.timeForms], or is nil.
	plantedForms func(stmt.Expression) stmt.Expression
	// planted are the planted bugs of several rows, and keys the keys that [insert.met] has seen.
	planted rowBugs
	keys    map[string]bool
	// wrong are the planted bugs of the expressions of VALUES.
	wrong valueBugs
	// e is the engine of the statement, or nil.
	e *Engine
	// valueEnv is env for the expressions of VALUES, which only a planted bug makes another.
	valueEnv expr.Env
	// query gives the rows of an insert of the rows of a select, whose src and exprs are empty, or is nil for one of
	// VALUES.
	query *selected
}

// check what fails before the insert writes a row. For an insert of one row that computes nothing,
// that is what SQLite's constraint checks find: first the NOT NULL of each column, in the order of the
// table, the key among them, and then the type of each column, in the order of the table, as
// [insert.checkTypes] says, where SQLite has its OP_TypeCheck, which comes before the check of the
// key. A NULL that the statement gives and one of a column that it leaves out are the same to both
// checks. An upsert with DO UPDATE checks the types before, when it is built, as [build.doUpdate]
// says, so that they come before anything is computed.
//
// With a RETURNING that has parts without a column, which [returning.before] computes, the expressions and
// the defaults of the first row and then those parts are computed before the NOT NULL too, as SQLite does it. A refusal of a type
// wins over an error of one of them, and no default is computed for an insert that is refused.
//
// Every other insert checks the types of all its rows first, so that every refusal comes before a
// value is computed and a row is written, and then computes the expressions and the defaults of its
// first row, as [insert.computeFirst] says. The NOT NULL of a row comes when the insert writes it, as
// [insert.complete] says, since a row before it may fail with another error first.
//
// With a RETURNING, SQLite reads the rows of an insert of several into a temporary table before it
// writes the first, so the errors of the expressions of every row, and its `string or blob too big` for
// a literal, or for the record of a row of that table, come before any other error of a row. Without
// one, they come when the row is written.
//
// An insert of the rows of a select computes them all here, as [insert.selectRows] says.
func (i *insert) check(ctx context.Context) error {
	if i.query != nil {
		return i.selectRows(ctx)
	}
	if len(i.src.data) != len(i.exprs) {
		return internalError("an insert of %v rows from %v rows of expressions", len(i.src.data), len(i.exprs))
	}
	if err := i.bindValues(); err != nil {
		return err
	}
	refused, notNullFirst := i.checkTypes(), len(i.src.data) == 1 && !i.computes() && !i.expressions()
	if i.ret.early() && (refused == nil || notNullFirst) {
		err := i.computeFirst()
		if err == nil {
			err = i.ret.before()
		}
		if err != nil {
			return cmp.Or(refused, err)
		}
	}
	if notNullFirst {
		if err := i.checkNotNull(0, i.src.data[0]); err != nil {
			i.failed = 1
			return err
		}
	}
	if refused != nil {
		return refused
	}
	if i.uniqueFirst && i.computes() && !slices.ContainsFunc(i.key, func(k int) bool {
		return i.exprs[0][k] == nil || i.src.data[0][k] == nil || i.src.data[0][k].HasNull()
	}) {
		// The planted bug: the key is looked for before the defaults are computed.
		old, err := i.w.get(ctx, i.table.GetTable(), valuesAt(i.src.data[0], i.key), nil)
		if err != nil {
			return err
		}
		if old != nil {
			return uniqueFailed(&core.UniqueError{PrimaryKey: true, Message: uniqueSet{columns: i.key}.failure(i.table)})
		}
	}
	if err := i.computeFirst(); err != nil {
		return err
	}
	if i.wrong.valuesAllFirst {
		// The planted bug.
		i.readFirst = true
	}
	if i.planted.rowsNotNullFirst {
		for n, row := range i.src.data {
			if err := i.checkNotNull(n, row); err != nil {
				return err
			}
		}
	}
	if !i.readFirst {
		return nil
	}
	read := false
	defer func() {
		// Also when the computation of a value panics.
		if !read {
			i.discardHeld(ctx)
		}
	}()
	if err := i.readRows(ctx); err != nil {
		return err
	}
	read = true
	return nil
}

// readRows computes the expressions of every row before the first is written, as SQLite does for an
// insert of several rows with a RETURNING, and holds the values of the rows after the first. Those
// of the first are in [insert.first].
func (i *insert) readRows(ctx context.Context) error {
	for n, row := range i.src.data {
		if err := i.checkLengths(n, row); err != nil {
			return err
		}
		if n == 0 && i.first != nil {
			row = i.first
		} else {
			var err error
			if row, err = i.computeValues(n, row); err != nil {
				return err
			}
		}
		var given []*s4qlpb.Value
		for position, v := range row {
			if i.exprs[n][position] != nil {
				given = append(given, v)
			}
		}
		if sorterLength(nil, given, nil, false, 0) > int64(i.limit) {
			return tooBig()
		}
		if n > 0 {
			if err := i.hold(ctx, n, row); err != nil {
				return err
			}
		}
	}
	if i.held != nil {
		return i.held.SealReturning(ctx)
	}
	return nil
}

// checkLengths of the n-th row: SQLite's `string or blob too big` for the first literal or argument of
// it that is longer than the length limit. An expression, which has no value yet, is passed over.
func (i *insert) checkLengths(n int, row []*s4qlpb.Value) error {
	for position, v := range row {
		if e := i.exprs[n][position]; e == nil || isExpression(e) {
			continue
		}
		if err := checkLength(v, i.limit); err != nil {
			return err
		}
	}
	return nil
}

// complete the n-th row of the source for its write: check the length of each literal and argument that
// the statement gives, compute its expressions and then the default of each column without a value, and
// check the NOT NULL of each column. That is the order in which SQLite builds a row and checks it, but
// for a blob literal, whose length SQLite finds last, in the record of the row. It leaves the row of the
// source as it is, so that the values that it computes live no longer than the row does. Where
// [insert.check] has computed the expressions of every row, it takes their values from there.
func (i *insert) complete(ctx context.Context, n int, row []*s4qlpb.Value) ([]*s4qlpb.Value, error) {
	if i.query != nil {
		return i.completeSelected(n, row)
	}
	if err := i.checkLengths(n, row); err != nil {
		return nil, err
	}
	if n == 0 && i.first != nil {
		row = i.first
	} else {
		var err error
		if i.readFirst {
			row, err = i.takeHeld(ctx, n, row)
		} else {
			row, err = i.computeValues(n, row)
		}
		if err != nil {
			return nil, err
		}
		if i.planted.rowsDefaultOnce && i.first != nil {
			// The planted bug.
			row = slices.Clone(row)
			for position, v := range row {
				if v == nil {
					row[position] = i.first[position]
				}
			}
		}
		if row, err = i.compute(row); err != nil {
			return nil, err
		}
	}
	return row, i.checkStored(n, row)
}

// checkStored makes the checks of the n-th row, complete, that come before the storage looks for its key:
// [insert.checkNotNull], and then [checkNegativeZero].
func (i *insert) checkStored(n int, row []*s4qlpb.Value) error {
	if err := i.checkNotNull(n, row); err != nil {
		return err
	}
	return checkNegativeZero(i.table, row, func(position int) bool {
		switch {
		case i.pending(position) && (i.query != nil || i.src.data[n][position] == nil):
			return i.zeros.negativeDefault
		case i.query != nil:
			return i.zeros.negativeSelected
		}
		return i.zeros.negativeInserted
	})
}

// checkNotNull of the n-th row, in the order of the table: SQLite's error for the first NULL in a
// column that does not take it, the key among them. A default that the insert has computed is checked
// as any other value, NULL that strftime gives among them; see [insert.compute]. A column without a
// value is passed over, since [insert.checkTypes] refuses it.
func (i *insert) checkNotNull(n int, row []*s4qlpb.Value) error {
	columns := i.table.GetColumns()
	exprs := len(columns)
	if i.query == nil {
		exprs = len(i.exprs[n])
	}
	if len(row) != len(columns) || exprs != len(columns) {
		return internalError("an insert of %v values from %v expressions into %v columns", len(row), exprs, len(columns))
	}
	for position, v := range row {
		if v.HasNull() && (i.keyBugs.checks(i.key, position) || !slices.Contains(i.key, position) && !columns[position].GetNullable()) {
			return notNullFailed(i.table.GetTable(), columns[position].GetName())
		}
	}
	return nil
}

// pending reports whether the column at position has a default that the insert has yet to compute.
func (i *insert) pending(position int) bool {
	return position < len(i.defaults) && i.defaults[position] != nil
}

// checkTypes of each row, in the order of the table: "not supported" for the first value other than
// NULL of another type than its column. It reads no row and computes nothing: an expression has the
// class that [insert.bindValues] found, and a default that the insert has yet to compute has the type of
// its column.
func (i *insert) checkTypes() error {
	columns := i.table.GetColumns()
	for n, row := range i.src.data {
		if n > 0 && i.planted.rowsTypeOfFirst {
			break
		}
		if len(row) != len(columns) || len(i.exprs[n]) != len(columns) {
			return internalError("an insert of %v values from %v expressions into %v columns", len(row), len(i.exprs[n]), len(columns))
		}
		for position, v := range row {
			if isExpression(i.exprs[n][position]) {
				if i.wrong.valuesUnchecked {
					// The planted bug.
					continue
				}
				if err := i.checkValueType(n, position); err != nil {
					return err
				}
				continue
			}
			if v == nil && i.pending(position) {
				continue
			}
			if v == nil {
				return internalError("an insert without a value for the column %v", columns[position].GetName())
			}
			typ := columns[position].GetType()
			if f := v.GetReal(); i.convertReal && v.HasReal() && (typ == s4qlpb.Type_TYPE_INT || typ == s4qlpb.Type_TYPE_INTEGER) &&
				f == math.Trunc(f) && math.Abs(f) < 1<<63 {
				// The planted bug: the real becomes the integer, as SQLite converts it.
				v = s4qlpb.Value_builder{Integer: new(int64(f))}.Build()
				row[position] = v
			}
			if err := checkType(i.table, position, v, i.exprs[n][position], "for"); err != nil {
				return err
			}
		}
	}
	return nil
}

// run writes the rows, each once it is complete, as [insert.complete] says, in the order of [insert.rows],
// so that the insert fails with the error of the first row that fails, and a row meets the key of an
// earlier one.
func (i *insert) run(ctx context.Context) (n int64, err error) {
	i.plantRows()
	defer i.discardHeld(ctx)
	defer func() {
		switch {
		case err != nil && (i.planted.rowsKeptOnError || i.wrong.valuesKeptOnError && errors.Is(err, expr.ErrEvaluation)) && n > 0:
			// The planted bug.
			err = nil
		case err != nil:
			i.failed = int(n) + 1
		}
	}()
	name := i.table.GetTable()
	for row, err := range i.rows(ctx) {
		if err != nil {
			return n, err
		}
		if row, err = i.complete(ctx, int(n), row); err != nil {
			return n, err
		}
		if i.skipUnique {
			// The planted bug: the row replaces the row with its key.
			if err := i.w.upsert(ctx, name, row); err != nil {
				return n, err
			}
			if err := i.ret.add(ctx, row); err != nil {
				return n, err
			}
			n++
			continue
		}
		// SQLite builds the record of the row before it looks for its key, so a row whose record is
		// too long gets `string or blob too big` before the `UNIQUE constraint failed` of the key, and after
		// that of unique columns that SQLite checks before the key. The storage
		// measures the row as SQLite does, and fails for the unique values of another row, also one
		// that an earlier row of the source wrote.
		_, err = i.w.insertNew(ctx, name, row, core.Conflict{})
		if met := i.met(row); met && i.planted.rowsBlind && collided(err) != nil {
			// The planted bug.
			err = i.w.upsert(ctx, name, row)
		}
		if err != nil {
			return n, err
		}
		if err := i.ret.add(ctx, row); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// sink of the plan p, whose insert is i, with the build b, once every name and every length of p is checked: i itself,
// or an [upsert] of its rows into the unique columns target with the columns at set of DO UPDATE.
func (i *insert) sink(ctx context.Context, b build, p *Insert, c *namedConflict) (sink, error) {
	if b.bugs.defaultKept {
		i.keepDefaults = b.how.e
	}
	if b.bugs.timeWithDate || b.bugs.timeYearUnsigned {
		i.plantedForms = b.bugs.timeForms
	}
	i.e, i.usage = b.how.e, b.how.usage
	i.kept = b.how.kept
	i.wrong, i.valueEnv = b.bugs.valueBugs, b.bugs.plantEnv(b.env, b.how.e, false)
	if b.bugs.timePerDefault {
		// The planted bug.
		i.env.Now = b.how.e.host.Wall
	}
	// The types of RETURNING, unless SQLite refuses the write of a read-only transaction before it
	// looks at a value.
	bind := func() error {
		if _, lookups := i.w.(readOnly); lookups {
			return nil
		}
		return i.ret.bind(b, true)
	}
	if p.Conflict == nil {
		return i, bind()
	}
	u := &upsert{insert: *i, target: c.target, nothing: p.Conflict.Action == stmt.DoNothing, bugs: b.bugs}
	if !u.nothing {
		// The rows that the upsert proposes: their types, those of RETURNING, and then the expressions
		// and the defaults of the first, which SQLite computes before the parts of DO UPDATE too.
		row := func() error {
			if err := u.bindValues(); err != nil {
				return err
			}
			if err := u.checkTypes(); err != nil {
				return err
			}
			if err := bind(); err != nil {
				return err
			}
			return u.computeFirst()
		}
		// Of the planted bugs, DO UPDATE takes only its own, and none of those of an update.
		update := b
		update.bugs = bugs{partsOnConflict: b.bugs.partsOnConflict}
		var err error
		if u.set, u.where, err = update.doUpdate(ctx, i.w, i.table, c, row); err != nil {
			return nil, err
		}
		if u.set.cascades, err = newCascades(ctx, i.w, i.table, c.positions, b.bugs.foreignKeyBugs); err != nil {
			return nil, err
		}
		return u, nil
	}
	return u, bind()
}

// createTable creates a table.
type createTable struct {
	w  writer
	ct *s4qlpb.CreateTable
}

func (c *createTable) check(context.Context) error { return nil }

func (c *createTable) run(ctx context.Context) (int64, error) {
	return 0, c.w.createTable(ctx, c.ct)
}

// dropTable drops a table.
type dropTable struct {
	w    writer
	name string
}

func (d *dropTable) check(context.Context) error { return nil }

func (d *dropTable) run(ctx context.Context) (int64, error) {
	return 0, d.w.dropTable(ctx, d.name)
}

// createIndex creates an index.
type createIndex struct {
	w  writer
	ci *s4qlpb.CreateIndex
}

func (c *createIndex) check(context.Context) error { return nil }

func (c *createIndex) run(ctx context.Context) (int64, error) {
	return 0, c.w.createIndex(ctx, c.ci)
}

// addColumn adds a column to a table, and fails with withRows if the table has a row that the column
// has no value for.
type addColumn struct {
	w        writer
	table    string
	column   *s4qlpb.Column
	keys     []*s4qlpb.ForeignKey
	withRows error
}

func (a *addColumn) check(context.Context) error { return nil }

func (a *addColumn) run(ctx context.Context) (int64, error) {
	return 0, a.w.addColumn(ctx, a.table, a.column, a.keys, a.withRows)
}

// renameColumn renames the column at position of a table, or fails with taken, if another column has the name.
type renameColumn struct {
	w         writer
	table, to string
	position  int
	taken     error
}

func (r *renameColumn) check(context.Context) error { return nil }

func (r *renameColumn) run(ctx context.Context) (int64, error) {
	if r.taken != nil {
		return 0, r.taken
	}
	return 0, r.w.renameColumn(ctx, r.table, r.position, r.to)
}

// renameTable renames a table.
type renameTable struct {
	w         writer
	table, to string
}

func (r *renameTable) check(context.Context) error { return nil }

func (r *renameTable) run(ctx context.Context) (int64, error) {
	return 0, r.w.renameTable(ctx, r.table, r.to)
}

// dropIndex drops an index.
type dropIndex struct {
	w    writer
	name string
}

func (d *dropIndex) check(context.Context) error { return nil }

func (d *dropIndex) run(ctx context.Context) (int64, error) {
	return 0, d.w.dropIndex(ctx, d.name)
}

// nothing is the sink of a statement of IF NOT EXISTS or IF EXISTS that does nothing, because its
// object is there, or not there: it writes nothing, and the statement is neither annotated nor
// committed, so that it leaves nothing in the log.
type nothing struct{}

func (nothing) check(context.Context) error { return nil }

func (nothing) run(context.Context) (int64, error) { return 0, nil }

// replaceTable is the planted bug replaceExisting: it drops the table of a create table with IF NOT
// EXISTS that exists, and creates the table of the statement in its place.
type replaceTable struct {
	drop   dropTable
	create createTable
}

func (r *replaceTable) check(context.Context) error { return nil }

func (r *replaceTable) run(ctx context.Context) (int64, error) {
	if _, err := r.drop.run(ctx); err != nil {
		return 0, err
	}
	return r.create.run(ctx)
}

// update sets columns of each row of its source: the rows that the statement finds, by a scan of a
// table, below a filter if the statement has a WHERE. It changes them as [changeRows] says, and fails,
// as SQLite fails the row that it changes, with `string or blob too big` for a row whose record is too
// long, and with SQLite's error of uniqueness for a row whose new key, or whose new values of another
// set of unique columns, another row has, also one that an earlier row of the statement wrote. Where
// SQLite changes the rows in the order of an index, as [changeOrder] says, the update changes them in the
// order of the key, and replays a run that fails for a row in SQLite's order, as [replayer] says, for
// SQLite's error. An update that draws or that sets a unique column runs once, in the order of [changeOrder].
type update struct {
	w     writer
	table *s4qlpb.CreateTable
	// key holds the positions of the columns of the primary key of the table, in key order.
	key []int
	src source
	// positions of the columns that the statement sets, in the order of the text, and the value of
	// each, and the expression that it comes from, for the messages of the errors of the check. The
	// value is nil for a value that is computed for each row: an arithmetic expression with a column,
	// whose bound expression is in computed, and a column alone, whose position is in copied. An
	// expression without a column has its bound expression in computed and its value in values.
	positions []int
	values    []*s4qlpb.Value
	exprs     []Expr
	computed  []*expr.Bound
	copied    []int
	// subqueries are the subqueries among the values, by the index of the value, or nil.
	subqueries map[int]*setSubquery
	// order holds the indexes of positions in the order of the table.
	order []int
	// changes is the order in which SQLite changes the rows, as [changeOrder] says, which the update
	// follows in its run where it is the order of the key, or the update draws or sets a unique column,
	// and otherwise in a replay.
	changes changeOrder
	// draws reports whether the update calls randomblob in SET, in its WHERE, or in a correlated subquery, whose values are new
	// at each call: it reads its rows once, in SQLite's order, and never again, since another read
	// would draw other values.
	draws bool
	// unique holds the sets of unique columns of the table, or none in a read-only transaction. An update that sets a column of one runs
	// once, in the order of changes, as one that draws does, since a row can have the values of another in one
	// order and not in the other.
	unique []uniqueSet
	// ret holds the rows of its RETURNING, or is nil for an update without one.
	ret *returning
	// cascades runs the actions of the foreign keys that reference the rows, or is nil where none has one for the
	// columns that the update sets.
	cascades *cascades
	// bugs planted in the update, for the tests of this package, and the clock and the binding of the
	// expression of SET at an index for each row, for timePerRow.
	bugs   bugs
	wall   func() time.Time
	rebind func(i int) error
}

// check the values that the update sets as SQLite's constraint checks do: the NOT NULL of each column
// that the update sets, in the order of the table, the key among them. SQLite checks NOT NULL on each
// row that it changes, so NULL for a column that does not take it fails only an update that finds a
// row, as check reads it from the source. An update with a value that is computed for each row checks
// the NOT NULL of every column that it sets on each row that it changes, in [update.newRow], instead,
// and so does an update that draws, whose rows a second read would not find again.
// The types of the values come before, when the statement is built, as [update.checkTypes] says.
func (u *update) check(ctx context.Context) error {
	if u.perRow() || u.draws {
		return nil
	}
	columns := u.table.GetColumns()
	for _, i := range u.order {
		position := u.positions[i]
		if !u.values[i].HasNull() || !slices.Contains(u.key, position) && columns[position].GetNullable() {
			continue
		}
		found, err := finds(ctx, u.src)
		if err != nil {
			return err
		}
		if found {
			return notNullFailed(u.table.GetTable(), columns[position].GetName())
		}
		break
	}
	return nil
}

// checkTypes of the values that the update sets, in the order of the table: "not supported" for the
// first of another type than its column, by s4ql's rule of the text, which holds whether the update
// finds a row or not. It reads no row and computes nothing, so it comes before the constants, the
// access, and NOT NULL: a literal or an argument alone has the type of its value, an expression the
// class of its bound expression, as [expressionClass] says, which the types of its leaves give, and a
// column alone that of its column.
func (u *update) checkTypes() error {
	columns := u.table.GetColumns()
	for _, i := range u.order {
		position := u.positions[i]
		into := columnClass(columns[position].GetType())
		switch {
		case u.copied[i] >= 0:
			// With the planted bug copyAcross, a copy is never refused.
			if columnClass(columns[u.copied[i]].GetType()) != into && !u.bugs.copyAcross {
				return fmt.Errorf("%w: %v for %v", stmt.ErrNotSupported, columnName(u.table, u.copied[i]), columnName(u.table, position))
			}
		case u.computed[i] != nil:
			arithmetic, ok := u.exprs[i].(*Arithmetic)
			if !ok {
				return internalError("a computed value of SET of type %T", u.exprs[i])
			}
			if c := expressionClass(arithmetic.Expression, u.computed[i]); !comparable(into, c) {
				return unmet(fmt.Sprintf("%v for %v", expressionName(c), columnName(u.table, position)))
			}
		case u.subqueries[i] != nil:
			if sub := u.subqueries[i]; !comparable(into, sub.class) {
				return unmet(fmt.Sprintf("%v for %v", sub.name, columnName(u.table, position)))
			}
		default:
			if err := checkType(u.table, position, u.values[i], u.exprs[i], "for"); err != nil {
				return err
			}
		}
	}
	return nil
}

// perRow reports whether a value of the update is computed for each row.
func (u *update) perRow() bool {
	for _, v := range u.values {
		if v == nil {
			return true
		}
	}
	return false
}

// newRow of the update from the row old, as it was before the statement: each value that it sets,
// in the order of the text, which computes those of each row from old; and then, if a value is
// computed for each row, SQLite's error for the first column, in the order of the table, that gets
// NULL and does not take it.
func (u *update) newRow(old []*s4qlpb.Value) ([]*s4qlpb.Value, error) {
	// Even an unassigned column goes into the new row and its constraint checks.
	for position, v := range old {
		if err := asked(v, position); err != nil {
			return nil, err
		}
	}
	row := slices.Clone(old)
	perRow := u.draws
	if u.bugs.setFromNew {
		// The planted bug: each value from the row as the assignments before it left it.
		old = row
	}
	for i, position := range u.positions {
		switch {
		case u.values[i] != nil:
			row[position] = u.values[i]
		case u.copied[i] >= 0:
			if u.copied[i] >= len(old) {
				return nil, internalError("a copy of the column at %v of a row of %v values", u.copied[i], len(old))
			}
			row[position], perRow = old[u.copied[i]], true
			if u.bugs.copySelf {
				// The planted bug.
				row[position] = old[position]
			}
		case u.computed[i] != nil:
			if u.bugs.timePerRow {
				// The planted bug.
				if err := u.rebind(i); err != nil {
					return nil, err
				}
			}
			v, err := u.computed[i].Eval(old)
			if err != nil {
				return nil, fromExpr(err)
			}
			row[position], perRow = v.Proto(), true
		case u.subqueries[i] != nil && u.subqueries[i].lateral != nil:
			v, err := u.subqueries[i].lateral.value(old)
			if err != nil {
				return nil, err
			}
			row[position], perRow = v, true
		default:
			return nil, internalError("an assignment of no value")
		}
	}
	if !perRow {
		return row, nil
	}
	if err := u.checkNotNull(row); err != nil {
		return nil, err
	}
	return row, nil
}

// checkNotNull returns SQLite's NOT NULL error for the first column of the update, in the order of
// the table, that has NULL in row when that column does not take NULL.
func (u *update) checkNotNull(row []*s4qlpb.Value) error {
	columns := u.table.GetColumns()
	for _, i := range u.order {
		position := u.positions[i]
		if row[position].HasNull() && (u.bugs.checks(u.key, position) || !slices.Contains(u.key, position) && !columns[position].GetNullable()) {
			return notNullFailed(u.table.GetTable(), columns[position].GetName())
		}
	}
	return nil
}

// run the update in the order of the key, or in SQLite's order where that is the order of the key
// too. Which rows fail does not depend on the order, so a run that changes every row is SQLite's,
// and one that fails for a row is replayed in SQLite's order, as [update.replays] says. That does not
// hold for an update that draws, nor for one that sets a unique column, whose rows can take the values of
// each other: it runs in the order of its changes, and is never replayed.
func (u *update) run(ctx context.Context) (int64, error) {
	o := u.changes
	if u.mayReplay() || u.bugs.uniqueKeyOrder {
		// With the planted bug uniqueKeyOrder, an update never runs in the order of an index.
		o = changeOrder{}
	}
	n, err := u.runIn(ctx, o)
	if errors.Is(err, errStopped) {
		return n, nil
	}
	if err != nil {
		return n, err
	}
	return u.cascades.counted(ctx, n)
}

func (u *update) mayReplay() bool { return u.changes.by != nil && !u.draws && !u.setsUnique() }

// replays reports whether the update, whose run failed with err, changes its rows in SQLite's order
// in another order than its run, and whether err is that of a row, as [failsRow] says: then another
// row may fail before it in SQLite's order, or that row may fail in its SET before the conditions
// of a later one fail. An error of anything else, such as the storage or the context, is not
// replayed.
func (u *update) replays(err error) bool { return u.mayReplay() && failsRow(err) }

// replay the update in SQLite's order, on the state before its run. It does not succeed: the rows of
// the run are those of the replay, the rows that the update finds do not depend on the order in
// which it changes them, and whether a row fails depends on that row alone, as SQLite reads it
// before the update, since an update in the order of an index sets no column of the key or of the
// index, and has no subquery: see [changeOrder]. So a replay without an error is a fault of the
// engine, which [runSink] gives as an internal error. With the planted bug evalStops, the replay
// ends with [errStopped] at its first evaluation error in SQLite's order.
func (u *update) replay(ctx context.Context) (int64, error) {
	return u.runIn(ctx, u.changes)
}

// failsRow reports whether err is an error that a row of an update gives, which SQLite gives for
// the first row that fails in its order: one of the conditions of the row, as [ofRow] says, or a
// constraint, a record that is too long, or an evaluation error of its SET, which [ofRow] tells too.
func failsRow(err error) bool {
	var e *sqlerr.Error
	return ofRow(err) || errors.As(err, &e) && (e.Code == sqlerr.CodeConstraint || e.Code == sqlerr.CodeTooBig)
}

// runIn changes the rows of the update in the order o, as [changeRows] says, and ends with
// [errStopped] where the planted bug evalStops stops it.
func (u *update) runIn(ctx context.Context, o changeOrder) (int64, error) {
	name := u.table.GetTable()
	return changeRows(ctx, u.w, name, u.key, u.src, o, u.bugs, u.setsKey(), func(found keySet, key []*s4qlpb.Value) error {
		if u.cascades != nil {
			u.cascades.found, u.cascades.at = found, key
		}
		old, err := u.w.get(ctx, name, key, nil)
		if err != nil {
			return err
		}
		if old == nil {
			return internalError("the row of a key that an update found is gone")
		}
		row, err := u.newRow(old)
		if err == nil {
			err = checkNegativeZero(u.table, row, func(int) bool { return u.bugs.negativeUpdated })
		}
		if err != nil {
			if u.bugs.evalStops && errors.Is(err, expr.ErrEvaluation) {
				// The planted bug: the update stops here and succeeds.
				return errStopped
			}
			return err
		}
		same, err := sameValues(row, old, u.key)
		if err != nil {
			return err
		}
		given := row
		if u.bugs.oldValues {
			// The planted bug: the row as it was.
			given = old
		}
		if u.ret != nil && u.bugs.returningOld {
			u.ret.was = old
		}
		if same {
			if err := u.w.upsert(ctx, name, row); err != nil {
				return err
			}
			if err := u.cascades.afterRow(ctx, old, row); err != nil {
				return err
			}
			return u.ret.add(ctx, given)
		}
		// A row under a new key is the old row deleted and the new one inserted, which the statement's
		// savepoint takes back if it fails. The storage measures the record of the new row before it
		// looks for its key, as SQLite does.
		if !u.bugs.keepOldKey && !(u.bugs.keyPartKept && slices.ContainsFunc(u.key, func(k int) bool { return equalValues(row[k], old[k]) })) {
			if _, err := u.w.delete(ctx, name, key); err != nil {
				return err
			}
		}
		// Else a planted bug: the row of the old key stays.
		if _, err := u.w.insertNew(ctx, name, row, core.Conflict{}); err != nil {
			return err
		}
		if err := u.cascades.afterRow(ctx, old, row); err != nil {
			return err
		}
		return u.ret.add(ctx, given)
	})
}

// setsKey reports whether the update sets a column of the primary key.
func (u *update) setsKey() bool {
	return slices.ContainsFunc(u.positions, func(p int) bool { return slices.Contains(u.key, p) })
}

// valuesAt the positions of the row, in the order of the positions.
func valuesAt(row []*s4qlpb.Value, positions []int) []*s4qlpb.Value {
	values := make([]*s4qlpb.Value, len(positions))
	for i, position := range positions {
		values[i] = row[position]
	}
	return values
}

// sameValues reports whether two rows of one table have equal values at each of the positions, whose
// columns take no NULL.
func sameValues(a, b []*s4qlpb.Value, positions []int) (bool, error) {
	for _, position := range positions {
		if n, err := compare(a[position], b[position]); n != 0 || err != nil {
			return false, err
		}
	}
	return true, nil
}

// errStopped ends an update with the planted bug evalStops, which then succeeds.
var errStopped = errors.New("stopped by the planted bug evalStops")

// remove deletes each row of its source, the rows that the statement finds, as for an [update], as
// [changeRows] says.
type remove struct {
	w     writer
	table *s4qlpb.CreateTable
	// key holds the positions of the columns of the primary key of the table, in key order.
	key []int
	src source
	// ret holds the rows of its RETURNING, or is nil for a delete without one.
	ret *returning
	// acts runs the actions of the foreign keys that reference the rows, or is nil where none has one.
	acts *actions
	// bugs planted in the delete, for the tests of this package.
	bugs bugs
}

func (r *remove) check(context.Context) error { return nil }

func (r *remove) run(ctx context.Context) (int64, error) {
	name := r.table.GetTable()
	// taken counts the rows that the delete found and an action deleted first, which SQLite neither counts
	// nor gives.
	var taken int64
	n, err := changeRows(ctx, r.w, name, r.key, r.src, changeOrder{}, r.bugs, false, func(_ keySet, key []*s4qlpb.Value) error {
		var old []*s4qlpb.Value
		if r.ret != nil || r.acts != nil {
			// The statement gives the values that the row had, and the actions look for them, so it reads them
			// before it deletes the row.
			var err error
			// Foreign-key actions may follow references through columns absent from the SQL.
			var columns []int
			if r.acts == nil {
				columns = r.src.scanned().access.columns
			}
			if old, err = r.w.get(ctx, name, key, columns); err != nil {
				return err
			}
			if old == nil && r.acts != nil && r.acts.deleted > 0 && !r.bugs.foreignTakenFails {
				taken++
				return nil
			}
			if old == nil {
				return internalError("the row of a key that a delete found is gone")
			}
		}
		found, err := r.w.delete(ctx, name, key)
		if err != nil {
			return err
		}
		if !found {
			return internalError("the row of a key that a delete found is gone")
		}
		if r.acts != nil {
			if err := r.acts.after(ctx, name, old, 0); err != nil {
				return err
			}
		}
		if !r.bugs.deleteNone {
			// Else the planted bug: the row is not given.
			return r.ret.add(ctx, old)
		}
		return nil
	})
	if r.acts != nil && r.bugs.foreignActionsCounted {
		// The planted bug.
		taken = -r.acts.deleted
	}
	return n - taken, err
}

// draws reports whether an expression of the assignments set or of the conditions of the filter f, if
// there is one, calls randomblob. A subquery does not count, and [subqueries.draws] tells it of one that is
// computed more than once.
func draws(set []Assignment, f *Filter) bool {
	random := func(e Expr) bool {
		a, ok := e.(*Arithmetic)
		return ok && a.Expression.Random()
	}
	for _, a := range set {
		if random(a.Value) {
			return true
		}
	}
	if f == nil {
		return false
	}
	for _, c := range leaves(f.Conditions) {
		if c.Expression.Random() || random(c.Value) || slices.ContainsFunc(c.List, random) {
			return true
		}
	}
	return false
}

// finds reports whether src gives a row, which it reads no further than the first.
func finds(ctx context.Context, src source) (bool, error) {
	for _, err := range src.rows(ctx) {
		return err == nil, err
	}
	return false, nil
}

// changeRows calls change with the set of the keys and the primary key of each row of src, the rows that a statement finds
// in the table with the name, whose key is the columns at the positions key, in the order that o
// says, and gives the number of rows. It adds the key of each row that src gives to a [keySet]
// first, and then calls change for each key of the set. So no cursor is open on the table while
// change changes it, which SQLite leaves undefined, and a row that change writes, also under a new
// key, is not in the set: each row that src gives is changed once, as SQLite changes each row that
// it finds once, also when change writes the columns that the conditions of src read. The storage
// bounds how many keys stay in memory, so a statement can change any number of rows. The bugs
// b are those planted in the statement.
//
// Where o is in one pass, an error of a row of src, of its conditions, comes after the changes of
// the rows that src gave before it, as SQLite gives it when it changes each row as it finds it:
// changeRows changes those rows first, in the order of o, and gives the error of the first of them
// that fails, or else that of src. Where the tests force a path whose scan finds the rows in another
// order than o, the rows before that row are those of the path, as the rows whose conditions are
// evaluated at all are.
func changeRows(ctx context.Context, w writer, name string, key []int, src source, o changeOrder, b bugs, updatesKey bool, change func(found keySet, key []*s4qlpb.Value) error) (int64, error) {
	if b.changeNothing {
		// The planted bug: the statement finds no row.
		return 0, nil
	}
	if f, ok := src.(*filter); ok && f.again != nil {
		return changedOneByOne(ctx, key, f, updatesKey, func(key []*s4qlpb.Value) error { return change(nil, key) })
	}
	var n int64
	err := w.keys(ctx, name, o.by, func(k keySet) error {
		var found error
		for row, err := range src.rows(ctx) {
			if err != nil {
				if !o.onePass || !ofRow(err) {
					return err
				}
				found = err
				break
			}
			values, err := o.keyOf(row, key)
			if err != nil {
				return err
			}
			if err := k.add(ctx, values); err != nil {
				return err
			}
		}
		for key, err := range k.all(ctx) {
			if err == nil {
				err = ctx.Err()
			}
			if err != nil {
				return err
			}
			if err := change(k, key); err != nil {
				return err
			}
			n++
		}
		return found
	})
	return n, err
}

// changeOrder is the order in which SQLite changes the rows that an update finds, which an update
// follows where it is the order of the key, or where the update draws or sets a unique column, and
// otherwise in a replay, as [update.run] says. SQLite
// changes each row as its access finds it, in one pass, unless the update sets a column of
// the primary key, of the index that the access reads by, or of a foreign key, its WHERE has a subquery, or it has
// RETURNING; and otherwise it collects the keys of the rows first and changes the rows in the order
// of the primary key. The access is the one that the rules choose, [chooseAccess], whatever path
// the tests force, so that the order does not depend on the path. The zero value is the order of
// the primary key, in which a delete deletes its rows, since no row of a delete fails on its own.
type changeOrder struct {
	// by is the key of the index whose order the rows change in, as [core.IndexKey] gives it, or nil
	// for the order of the primary key.
	by []core.KeyColumn
	// onePass is whether SQLite changes each row as it finds it, so that an error of the conditions
	// of a row comes after the changes of the rows before it, as [changeRows] says.
	onePass bool
}

// keyOf the row, whose primary key is the columns at the positions key, as the [keySet] of the order
// o takes it: the primary key, or the values of the columns of by.
func (o changeOrder) keyOf(row []*s4qlpb.Value, key []int) ([]*s4qlpb.Value, error) {
	n := len(key)
	if o.by != nil {
		n = len(o.by)
	}
	values := make([]*s4qlpb.Value, n)
	for i := range values {
		var position int
		if o.by == nil {
			position = key[i]
		} else {
			position = o.by[i].Position
		}
		if err := asked(row[position], position); err != nil {
			return nil, err
		}
		values[i] = row[position]
	}
	return values, nil
}

// ofRow reports whether err is an error of the conditions of one row: an evaluation error, or
// SQLite's `string or blob too big` of an expression that SQLite computes for each row.
func ofRow(err error) bool {
	var computed *stepError
	return errors.Is(err, expr.ErrEvaluation) || errors.As(err, &computed)
}

// changeOrder of an update of the table t, whose scan s finds its rows for a filter of the
// conditions, and that sets the columns at the positions, with RETURNING or a column of a foreign key if collected: SQLite's
// order, as [changeOrder] says, by the access of the rules, which is that of s where the tests force
// no path. Under a path that the tests force, it looks the indexes of the table up for the rules,
// unless no condition may serve an access, which reads every row by the primary key.
func (b build) changeOrder(ctx context.Context, t *s4qlpb.CreateTable, s *scan, conditions []condition, positions []int, collected bool) (changeOrder, error) {
	if collected || b.subs != nil || slices.ContainsFunc(positions, func(p int) bool { return slices.Contains(t.GetPrimaryKey(), uint32(p)) }) {
		return changeOrder{}, nil
	}
	a := s.access
	if b.how.path != (path{}) {
		a = access{}
		if len(bounds(conditions)) > 0 {
			rules := b
			rules.how.path = path{}
			var err error
			if a, err = rules.access(ctx, t, conditions); err != nil {
				return changeOrder{}, err
			}
		}
	}
	// An access of no row and of the row of a primary key names no index either.
	if a.index == "" {
		return changeOrder{onePass: true}, nil
	}
	indexes, err := b.r.indexes(ctx, t.GetTable())
	if err != nil {
		return changeOrder{}, err
	}
	if a.ranges != nil && !a.equals {
		// SQLite collects the keys of the rows that its searches of the index for the sides of an OR find. It takes an
		// OR of one = of the same column on each side for an IN, which is one search.
		return changeOrder{}, nil
	}
	i := slices.IndexFunc(indexes, func(ix *s4qlpb.CreateIndex) bool { return ix.GetIndex() == a.index })
	if i < 0 {
		return changeOrder{}, internalError("the access of an update by the index %v, which its table does not have", a.index)
	}
	for _, c := range indexes[i].GetColumns() {
		if slices.Contains(positions, int(c.GetColumn())) {
			return changeOrder{}, nil
		}
	}
	return changeOrder{by: core.IndexKey(t, indexes[i]), onePass: true}, nil
}

// buildQuery: the source of the rows of the plan q, in the transaction of r, with args for the
// parameters of q, and with limit for the length of a text or a blob. It fails with SQLite's errors
// in SQLite's order: for a table that does not exist, for a column of the select list that the table
// does not have, for a column of a condition that it does not have, for a column of the ORDER BY
// that it does not have, and for a value of a condition, and then an argument of the LIMIT, that is
// longer than limit, as SQLite gives it when it binds an argument; and then with "not supported" for
// the first value of a condition, in the order of the text, that is of another type than its column,
// and then for an argument of the LIMIT that is not an integer from 0, as [limitCount] says, and
// last for a LIMIT whose ORDER BY can tie, of a subquery and then of the select, as [build.totalOrder]
// says. Its scan reads the rows as [build.access] says, by the reading how.
//
// A query with subqueries looks the tables of its subqueries up after its own, in the order of
// the text, as SQLite finds every table of a select before any column, and the names of each
// subquery where the walk over its conditions reaches it, as [build.conditions] says. The lengths and
// the types of the values of a subquery are checked where its condition is in the text, and the
// value of each is computed after every check, before the access of the query is chosen; see
// [subqueries].
func buildQuery(ctx context.Context, r reader, q *Query, args []*s4qlpb.Value, limit int, env expr.Env, how reading) (source, error) {
	if q.WithError != nil {
		return nil, q.WithError
	}
	if src, err := how.kept.directly(ctx, r, args, limit, how); src != nil || err != nil {
		return src, err
	}
	res := how.kept.taken()
	var err error
	if res.query != nil {
		q = res.query
	} else if res.sel == nil {
		q, err = q.resolved(ctx, r, how.bugs.nameBugs)
		if err != nil {
			return nil, err
		}
	}
	b := build{r: r, args: args, limit: limit, env: env, how: how, unread: q.Unread, at: q.At}
	if q.Random {
		b.shuffle = &shuffle{how: how, random: how.e.host.Uint64}
	}
	var src source
	if res.sel != nil {
		src, err = b.selectAgain(ctx, res.sel, res.subs)
	} else if q.bodies() != nil {
		src, err = b.buildBodies(ctx, q)
	} else {
		b.subs = newSubqueries(q.Subqueries).plant(how.bugs)
		b.bindSets()
		src, err = b.node(ctx, q.Root)
	}
	if err == nil {
		b.keepDirect(q, src)
		how.kept.keep()
	}
	if err == nil && q.Random {
		if q, ok := src.(*named); ok {
			q.source = b.shuffle.of(q.source)
		} else {
			src = b.shuffle.of(src)
		}
	}
	if err == nil && how.returns && how.bugs.sequenceTurned && q.order() != nil {
		src = &turnedRows{source: src}
	}
	src, err = how.bugs.query(src, err, args, limit)
	return how.bugs.orderedQuery(src, err, q)
}

// build of the operators of a query, in the transaction of r, as [buildQuery] says.
type build struct {
	// without is the name of a unique index that [build.sequence] leaves out, or empty.
	without string
	// at is the offset of the select in the text.
	at int
	// joined is whether the rows are those of a join or of a body, which no key delivers in groups.
	joined bool
	// level of a query with a body, or of a body, that is built, or nil, and unread the parameters of
	// [Query.Unread].
	level  *level
	unread []int
	// item is the number of the item of FROM that is built, from 0, of a level that joins bodies, and held are the bodies
	// of the statement that it reads in more than one place.
	item  int
	held  map[*stmt.Body]*heldBody
	r     reader
	args  []*s4qlpb.Value
	limit int
	// env of the statement: its time, which every call of strftime of it reads, and the host's
	// random bytes, which every call of randomblob reads.
	env expr.Env
	how reading
	// bugs planted in an update and a delete, for the tests of this package.
	bugs bugs
	// order is the ORDER BY and the LIMIT of the query whose rows are built, which its access is
	// chosen for.
	order orderBy
	// subs are the subqueries of the statement, scalar or of EXISTS, or nil for a statement without one.
	subs *subqueries
	// assigned are those of them that are the values of SET.
	assigned []assigned
	// list is the select list of a query of [Project.Results], once its names are resolved, or nil.
	list *resultList
	// shown are the positions of the columns that the query gives, where list is nil, and pins the columns that its
	// conditions pin.
	shown []int
	pins  pins
	// agg is the [Aggregate] node of an aggregate query, whose WHERE resolves names with
	// aggregates allowed before failing with `misuse of aggregate`, or nil.
	agg *Aggregate
	// aggRefusal, when non-nil, ends the walk over WHERE at the first aggregate, as [resolver] says.
	aggRefusal error
	// none reports whether the statement reads nothing whatever its conditions, as with LIMIT 0.
	none bool
	// first gets the class of the first column of the subquery of IN that is built, whose ORDER BY
	// without a LIMIT decides nothing and is dropped; nil for a statement.
	first *firstColumn
	// returning reports whether the list is that of a RETURNING, in which SQLite finds an aggregate
	// only after every name, as [buildReturning] says.
	returning bool
	// columns is the number of the first parameter that stands for a column of the statement around the subquery
	// that is built, as [resolver.columns] says, or 0.
	columns int
	// shuffle of the rows of a statement in a random order, or nil. It has the LIMIT of the statement.
	shuffle *shuffle
}

// node: the source of the rows of the node n of a query.
func (b build) node(ctx context.Context, n Node) (source, error) {
	switch n := n.(type) {
	case *Scan:
		s := &scan{r: b.r}
		if from := b.level.reading(b.item); from != nil && from.from != nil {
			s.table, s.body, s.held, s.streams = from.from, from.body, from.held, true
		} else {
			t, err := b.r.table(ctx, n.Table.Value)
			if err != nil {
				return nil, err
			}
			if t == nil {
				return nil, noSuchTable(n.Table.Value)
			}
			s.table = t
			if from != nil && b.level.items != nil {
				from.table = t
			}
		}
		if n.Inner != nil || n.Qualified {
			if err := b.scope(ctx, n, s); err != nil {
				return nil, err
			}
		}
		return s, nil
	case *Filter:
		src, err := b.node(ctx, n.Source)
		if err != nil {
			return nil, err
		}
		return b.filter(ctx, n, src)
	case *Project:
		if c := b.how.kept.chosen(); c.sel != nil {
			return b.selectAgain(ctx, c.sel, c.subs)
		}
		if v, ok := n.Source.(*Values); ok {
			return b.withoutTable(ctx, n, v)
		}
		// SQLite resolves the names of the select list before those of the WHERE, and those before the
		// names of the ORDER BY, so the nodes below the projection are built after it, in that order.
		inner := n.Source
		l, limited := inner.(*Limit)
		if limited {
			inner = l.Source
		}
		o, ordered := inner.(*Order)
		if ordered {
			inner = o.Source
		}
		agg, aggregated := inner.(*Aggregate)
		if aggregated {
			if len(agg.Aggregates) == 0 && agg.GroupBy == nil && !agg.InvalidHaving {
				return nil, internalError("an aggregate of %v", agg.Aggregates)
			}
			inner = agg.Source
		}
		f, filtered := inner.(*Filter)
		if filtered {
			inner = f.Source
		}
		if aggregated && agg.GroupBy == nil && limited && !agg.InvalidHaving {
			return nil, internalError("an aggregate of a node of type %T", agg.Source)
		}
		table, ok := inner.(*Scan)
		if !ok {
			return nil, internalError("a projection of a node of type %T", inner)
		}
		for in := table.Inner; in != nil; in = in.Inner {
			if !in.Left {
				continue
			}
			var conditions []Condition
			if f != nil {
				conditions = f.Conditions
			}
			f = &Filter{Source: table, Conditions: slices.Concat(conditions, in.On)}
		}
		if table.Inner != nil && f != nil {
			// SQLite resolves the names of WHERE and then those of each ON, also for a left join.
			// ON and WHERE can share their backing array with a plan.
			f = &Filter{Source: f.Source, Conditions: slices.Clone(f.Conditions)}
			slices.SortStableFunc(f.Conditions, func(a, b Condition) int { return a.Join - b.Join })
			if b.how.bugs.chainLaterOnFirst {
				slices.SortStableFunc(f.Conditions, func(a, b Condition) int { return b.Join - a.Join })
			}
		}
		src, err := b.node(ctx, inner)
		if err != nil {
			return nil, err
		}
		var missing error
		if table.Inner != nil || table.Qualified {
			o = resolvedOrder(n, o, src.(*scan).table, true, b.how.bugs.nameBugs)
			n, missing = expandStars(n, src.(*scan).table)
		} else {
			o = resolvedOrder(n, o, src.(*scan).table, false, b.how.bugs.nameBugs)
		}
		if err := tooManyResults(n, len(src.columns())); err != nil {
			return nil, err
		}
		var conditions []Condition
		if f != nil {
			conditions = f.Conditions
		}
		if missing != nil {
			if err := b.firstSubqueryTable(ctx, conditions); err != nil {
				return nil, err
			}
			return nil, missing
		}
		b.subs.called(table)
		if err := b.subs.tables(ctx, b.r, src.(*scan).table, conditions, agg); err != nil {
			return nil, err
		}
		if b.level.reached(stageTables, src.(*scan).table, nil) {
			return nil, errStage
		}
		if aggregated {
			if n.Results == nil {
				return nil, internalError("an aggregate projection without results")
			}
			b.agg = agg
		}
		if n.Distinct || b.level != nil {
			n = n.listed()
		}
		from := src.(*scan)
		if n.Results != nil {
			list, err := newResultList(ctx, b, n, src.(*scan).table, nil)
			if err != nil {
				return nil, err
			}
			b.list = list
			if n.Distinct {
				b.order.distinct = newDistinct(n.DistinctAt, src.(*scan), list, b.how.bugs)
				b.order.distinct.limited = l != nil
				b.order.distinct.unkeyed = b.level != nil && b.level.unkeyed
				b.order.distinct.union = b.level.compound()
				b.order.distinct.extended = src.(*scan).join.extended()
			}
			b.subs.outerAliases(list.aliases)
		} else {
			var positions []int
			switch {
			case n.Star:
				for i := range from.table.GetColumns() {
					positions = append(positions, i)
				}
			case len(n.Columns) == 0:
				return nil, internalError("a projection of no columns")
			default:
				// SQLite resolves the names of the select list in their order, once it has found the table.
				of := columnPositions(from.table)
				for _, name := range n.Columns {
					position, ok := of[name.Fold()]
					if !ok {
						return nil, missingColumn(of, name)
					}
					positions = append(positions, position)
				}
			}
			b.typed(from.table, nil, positions)
			b.shown = positions
		}
		sel, err := b.named(ctx, from, f, o, l)
		if err != nil {
			return nil, err
		}
		if err := b.keepNames(ctx, table, sel); err != nil {
			return nil, err
		}
		return b.selected(ctx, sel)
	}
	return nil, internalError("a query of a node of type %T", n)
}

// named select over the scan s of a query, whose select list is resolved, with the filter f, the ORDER BY o,
// and the LIMIT l, each of which is nil for a query without its clause. It makes the checks of [buildQuery]
// after those of the names of the select list that depend on the text and the schema alone, in their order: the
// names of the conditions and then of the ORDER BY, and s4ql's refusals of a name of the conditions (an alias,
// then a correlated name, whichever comes first in the text).
func (b build) named(ctx context.Context, s *scan, f *Filter, o *Order, l *Limit) (*namedSelect, error) {
	var conditions []condition
	if f != nil {
		b.aggRefusal = b.subs.listedAggregate()
		var err error
		if _, conditions, err = b.conditions(ctx, f, s); err != nil {
			return nil, err
		}
	}
	// drawn is the LIMIT of a random order, which takes the first of the rows once they have that order.
	var drawn *Limit
	if b.shuffled() {
		drawn, l = l, nil
	}
	// total are the columns of the ORDER BY that decide whether its order is total, and keys those of
	// an ORDER BY of an expression, which [spooledRows] sorts by.
	var total []core.KeyColumn
	var keys []sortKey
	if b.how.bugs.nameGroupRange && b.agg != nil {
		// The planted bug: GROUP BY comes before ORDER BY, as in the text.
		for i, e := range b.agg.GroupBy {
			if err := misplacedGroup(e, i, len(b.list.results)); err != nil {
				return nil, err
			}
		}
		if err := failedGroups(b.agg, columnPositions(s.table), b.list.aliases, nil, len(b.list.results)); err != nil {
			return nil, err
		}
	}
	if o != nil {
		// SQLite looks the columns of the ORDER BY up in the order of the text.
		var columns []core.KeyColumn
		var err error
		if b.agg != nil && !b.agg.InvalidHaving {
			columns, err = b.list.groupKeys(s.table, nil, b.subs, o)
		} else if b.list != nil {
			columns, total, keys, err = b.list.orderKeys(s.table, o)
		} else {
			columns, err = orderColumns(s.table, nil, o, nil, nil)
			total = columns
		}
		if err != nil {
			return nil, err
		}
		b.order.columns = columns
	}
	if b.first != nil && b.how.bugs.inLimitDropped {
		l = nil
	}
	if b.first != nil && l == nil {
		if d := b.order.distinct; d != nil && !b.how.bugs.nestedOrderDropped {
			if err := d.outsideList(o, b.order.columns, keys); err != nil {
				refused, ok := err.(*stmt.NotSupportedError)
				if !ok {
					return nil, err
				}
				b.list.outside = refused
			}
		}
		b.order.columns, total, keys = nil, nil, nil
		if b.list != nil {
			b.list.keys = nil
			for i := range b.list.items {
				// The row holds no value of the ORDER BY that would serve the list.
				b.list.items[i].key = -1
			}
		}
	}
	d := b.order.distinct
	if d != nil {
		if err := b.list.orderDistinct(d, o, b.order.columns, keys, b.how.bugs.distinctOutsideTaken); err != nil {
			return nil, err
		}
		b.order.columns, keys = nil, nil
	}
	b.order.limited = l != nil
	b.joined = s.join != nil || s.streams
	if err := b.order.group(s.table, b.agg, b.list, nil, b); err != nil {
		return nil, err
	}
	if b.agg == nil {
		if err := orderedTwice(s.table, o, b.list); err != nil {
			return nil, err
		}
	}
	if b.level.reached(stageNames, s.table, b.list) {
		return nil, errStage
	}
	if b.agg != nil && b.agg.Refused == nil {
		if err := checkResolvedKeys(s.table, b.agg, o); err != nil {
			return nil, err
		}
	}
	if b.list.spooling() && len(b.list.keys)+len(b.order.columns)-b.order.explicit > core.MaxSpoolKeys {
		return nil, &stmt.NotSupportedError{What: "more than 999 sort keys including group tie-breakers", Offset: b.agg.GroupOffsets[0]}
	}
	b.order.turnMixed, b.order.ascendLast, b.order.skipGap = b.how.bugs.turnMixed, b.how.bugs.ascendLast, b.how.bugs.skipGap
	if s.join != nil {
		if err := s.join.checkOn(s.table, f.Conditions, conditions); err != nil {
			return nil, err
		}
	}
	if err := b.list.windowTerms(); err != nil {
		return nil, err
	}
	if err := b.refusedNames(); err != nil {
		return nil, err
	}

	if b.list != nil && b.first == nil && (b.level == nil || b.level.last) {
		// SQLite names no column of a subquery.
		if err := b.list.columnLengths(b.limit); err != nil {
			return nil, err
		}
	}
	if b.agg != nil && f != nil {
		if err := aggregateInFilter(f); err != nil {
			return nil, err
		}
	}
	if err := b.subs.aggregateMisuse(f, false); err != nil {
		return nil, err
	}
	if err := b.subs.setMisuse(b.list); err != nil {
		return nil, err
	}
	if b.level.reached(stagePrepared, s.table, b.list) {
		return nil, errStage
	}
	var columns []Column
	if b.list == nil {
		all := s.columns()
		for _, position := range b.shown {
			columns = append(columns, all[position])
		}
	}
	return &namedSelect{
		scan: s, filter: f, order: o, limit: l, drawn: drawn, agg: b.agg, list: b.list, shown: b.shown, columns: columns, by: b.order, joined: b.joined,
		conditions: conditions, total: total, keys: keys,
	}, nil
}

// ordered rows of the select sel: those that pass its filter, in its order, and the first of them that its LIMIT
// says. It makes the checks of [buildQuery] after those of [build.named], in their order: the lengths of the
// select list, of the values of the conditions, and of the argument
// of the LIMIT, the types of the select list, of the values of the conditions, and of the argument
// of the LIMIT, and the order under the LIMIT of each subquery and then of the select, as
// [build.totalOrder] says. Last it gives the scan its access, for the conditions, the ORDER BY, and the
// LIMIT. An aggregate sort uses [spooledGroups]. A non-aggregate sort by
// the alias of an expression uses [spooledRows].
func (b build) ordered(ctx context.Context, sel *namedSelect) (source, error) {
	s, f, o, l, drawn := sel.scan, sel.filter, sel.order, sel.limit, sel.drawn
	conditions, total, keys, d := sel.conditions, sel.total, sel.keys, sel.by.distinct
	if err := b.unreadLengths(); err != nil {
		return nil, err
	}
	if b.list != nil {
		if err := b.list.valueLengths(b); err != nil {
			return nil, err
		}
	}
	if f != nil {
		if err := b.values(f, conditions); err != nil {
			return nil, err
		}
	}
	var count *s4qlpb.Value
	counted := cmp.Or(l, drawn)
	if counted != nil {
		var err error
		if count, err = eval(counted.Count, b.args); err != nil {
			return nil, err
		}
		if err := checkLength(count, b.limit); err != nil {
			return nil, err
		}
	}
	if b.list != nil {
		if b.agg != nil {
			if err := b.list.bindAggregate(b, s.table, b.agg); err != nil {
				return nil, err
			}
		} else if err := b.list.bind(b, s.table); err != nil {
			return nil, err
		}
		b.typed(s.table, b.list, nil)
	}
	// Without a filter, there are no conditions, and types checks none.
	if err := b.types(f, s, conditions); err != nil {
		return nil, err
	}
	if b.agg != nil || b.level != nil || b.list.windowed() || !b.how.kept.chosen().ordered {
		b.pins = b.how.bugs.pinsOf(conditions)
	}
	var n int64
	if counted != nil {
		var err error
		if n, err = limitCount(counted.Count, count); err != nil {
			return nil, err
		}
	}
	if drawn != nil {
		b.shuffle.limited, b.shuffle.n = true, n
	}
	if err := b.totalSubqueries(ctx); err != nil {
		return nil, err
	}
	if err := b.orderSums(ctx, s, b.list, b.agg, false); err != nil {
		return nil, err
	}
	if d == nil {
		if err := b.orderWindows(ctx, s); err != nil {
			return nil, err
		}
		if s.streams && !b.order.grouped && max(len(keys), len(b.order.columns)) > core.MaxSpoolKeys {
			return nil, &stmt.NotSupportedError{What: "more than 999 sort keys over a CTE or a subquery in FROM", Offset: 0}
		}
	}
	if err := b.statedOnce(ctx, s, conditions, d, o, total, l); err != nil {
		return nil, err
	}
	if b.level.compound() {
		if err := b.level.oneTypeOfArms(d, o); err != nil {
			return nil, err
		}
	} else if (s.streams || s.join != nil && b.level != nil && b.level.items != nil) && !b.order.grouped {
		if err := oneType(s.table, b.list, d, o); err != nil {
			return nil, err
		}
	}
	if b.level != nil && b.level.stage == stageChecks {
		if err := b.decides(ctx, s, conditions, d, o, total); err != nil {
			return nil, err
		}
	}
	if b.level != nil && b.level.around != nil && b.level.stage == stageChecks && b.agg == nil && !s.streams {
		// What tells the rows of the level apart, for the level around it.
		var err error
		if b.level.keys, err = b.keysOf(ctx, s); err != nil {
			return nil, err
		}
	}
	if b.level.reached(stageChecks, s.table, b.list) {
		return nil, errStage
	}
	// The window functions see the rows forward and unsorted, and [build.windowRows] orders them.
	windowed, by := b.list.windowed() && b.agg == nil, keys
	if windowed {
		b.order, keys = orderBy{}, nil
	}
	ties, err := b.ties(ctx, s, conditions, o, total, by, l != nil, n)
	if err != nil {
		return nil, err
	}
	// kept is how many rows the sorts keep, or 0 for all.
	kept := n
	if drawn != nil {
		kept = 0
	}
	var places []place
	if s.join != nil {
		var err error
		if places, err = b.planOnce(ctx, s, f, conditions, keys); err != nil {
			return nil, err
		}
	}
	if b.level.reached(stagePlanned, s.table, b.list) {
		return nil, errStage
	}
	if f != nil || b.subs != nil {
		// The planted bug limitZeroComputes computes them also with LIMIT 0.
		if err := b.compute(ctx, f, s, conditions, counted != nil && n == 0 && !b.how.bugs.limitZeroComputes); err != nil {
			return nil, err
		}
		if err := b.how.bugs.eager(conditions); err != nil && (counted == nil || n != 0) {
			return nil, err
		}
	}
	if drawn != nil {
		n = 0
	}

	var src source = s
	b.order.end = b.list.endOf(s, b.order)
	if s.join != nil {
		var err error
		src, err = b.joinRows(ctx, s, conditions, places, keys, n)
		if err != nil {
			return nil, err
		}
		src, keys = b.level.taking(src), nil
	} else if s.streams {
		var err error
		if src, err = b.passing(s, conditions, keys, n); err != nil {
			return nil, err
		}
		keys = nil
	} else if f != nil || o != nil || b.order.grouped || b.order.end != nil || d != nil {
		if err := b.reach(ctx, s, conditions); err != nil {
			return nil, err
		}
	} else {
		s.access.columns = b.how.names.of(s.table)
	}
	if f != nil && s.join == nil && !s.streams {
		src = &filter{src: s, conditions: b.how.bugs.eagerly(b.how.bugs.unserved(s, b.how.bugs.unread(s, conditions))), limit: b.limit, bugs: b.how.bugs.ofRepeated(), crossed: b.how.bugs.crossedBugs}
	}
	if d != nil {
		var err error
		if src, err = b.distinctRows(ctx, src, d, l != nil, n); err != nil {
			return nil, err
		}
	}
	if windowed {
		_, ok, err := b.tells(ctx, s, positionsIn(total))
		if err != nil {
			return nil, err
		}
		src = b.windowRows(src, s, by, ok || b.list.numbersRows(s.table, o, total), l != nil, n, kept, ties)
	}
	if b.agg != nil {
		if b.how.bugs.countBeforeFilter {
			// The planted bug counts every row before filtering.
			src = s
		}
		a, err := b.groupedRows(ctx, src)
		if err != nil {
			return nil, err
		}
		src = a
		switch {
		case b.how.bugs.groupHavingZero && l != nil && n == 0:
			// The planted bug: evaluate constant HAVING before LIMIT 0.
			if _, err := a.passesHaving(a.having.constant, nil); err != nil {
				return nil, err
			}
		case b.how.bugs.groupLimitRejected && len(a.group) > 0 && l != nil && len(a.having.group) > 0:
			// The planted bug: limit completed groups before testing HAVING.
			src = &havingAfterLimit{aggregate: a, n: n}
		case b.how.bugs.groupErrorFirst && len(a.group) > 0 && l == nil:
			// The planted bug: read ahead before delivering a completed group.
			src = &groupAhead{source: a}
		}
		src = b.countGroups(src, l != nil)
	}
	if b.list.spooling() {
		if l != nil {
			switch {
			case b.how.bugs.groupRankZero && n == 0 && b.list.inputs != nil:
				// The planted bug computes input keys under an aggregate ORDER BY with LIMIT 0.
				for _, err := range src.rows(ctx) {
					if err != nil {
						return nil, err
					}
					break
				}
			case b.how.bugs.groupRankLimitFirst:
				// The planted bug stops before seeing a better group.
				src = &limit{src: src, n: n}
			case b.how.bugs.groupRankShort && n > 1:
				// The planted bug counts the first group twice.
				n--
			}
		}
		src = b.spoolGroups(src, s, l != nil, n)
	}
	if keys != nil {
		keep := kept
		if b.how.bugs.listBeforeLimit {
			// The planted bug keeps every row, so that it computes the select list of each.
			keep = 0
		}
		src = b.spoolRows(src, s, keys, keep, ties)
	}
	if ties != nil {
		if sorted, ok := src.(resultSorter); ok {
			sorted.sorter().ties = ties
			ties.tieResults(b, s, sorted.sorter().explicit)
		}
		ties.source, src = src, ties
	}
	switch {
	case l != nil && b.how.bugs.limitFirst && s.access.order == sorted && len(s.access.by) > 0:
		// The planted bug limitFirst: the first rows of the access, unsorted, sorted after the LIMIT.
		by := s.access.by
		s.access.by = nil
		src = &sortedAfter{src: &limit{src: src, n: n}, by: by}
	case l != nil && b.how.bugs.listBeforeLimit && b.list != nil:
		// The planted bug: the select list of every row is computed before the LIMIT.
		src = &limit{src: &listedAll{src: src, list: b.list}, n: n}
	case l != nil:
		src = &limit{src: src, n: n}
	}
	return src, nil
}

// filter of the rows of src, a scan, by the conditions of f: the names of [build.conditions], and
// then the values of [build.bind].
func (b build) filter(ctx context.Context, f *Filter, src source) (source, error) {
	s, conditions, err := b.conditions(ctx, f, src)
	if err != nil {
		return nil, err
	}
	return b.bind(ctx, f, s, conditions)
}

// conditions of the filter f of the rows of src, a scan, with the position of the column of each, and
// no value yet. It looks the columns of the conditions up as [build.walk] says.
func (b build) conditions(ctx context.Context, f *Filter, src source) (*scan, []condition, error) {
	s, ok := src.(*scan)
	if !ok {
		return nil, nil, internalError("a filter of a node of type %T", src)
	}
	conditions, err := b.walk(ctx, f, s.table, nil)
	if err != nil {
		return nil, nil, err
	}
	return s, conditions, nil
}

// walk over the conditions of the filter f of the rows of the table t: the conditions, with the
// position of the column of each, and no value yet. It looks the columns of the conditions up in the
// order of the text, as SQLite does: the first comparison of a column that the table does not have
// fails with `no such column`. A test for NULL of such a column does not stop SQLite, which goes on
// to the next condition with the error of that column: a later test for NULL of a column that the
// table does not have replaces the error, and the next comparison ends the walk with it, before
// SQLite looks its own column up.
//
// A comparison with a scalar subquery first fails, in a select, with SQLite's `row value misused` for
// a subquery of `*` of more than one column, as SQLite checks the widths of a comparison before its
// operands, and then looks the names of the subquery up where the text has it: before the column for
// a subquery on the left, and after it otherwise, as [subqueries.names] says.
//
// For the conditions of a select whose select list has aliases, a name that t does not have and that
// is an alias is taken as SQLite takes it, and refused later, as [resultList.lookup] says.
//
// A subquery looks up names in its own table and aliases before looking in outer.
// A name resolved in outer is correlated. SQLite takes it, so the walk goes on, and
// the subqueries refuse the statement once SQLite would have given every error of its names, as
// [build.refusedNames] says. Its position is -1. For the conditions of the statement outer is
// nil.
func (b build) walk(ctx context.Context, f *Filter, t, outer *s4qlpb.CreateTable) ([]condition, error) {
	of := columnPositions(t)
	return b.walkConditions(ctx, f.Conditions, outer, func(name stmt.Name, allowAgg bool) (int, error) {
		if b.list != nil {
			if _, alias := b.list.aliases[name.Fold()]; outer == nil || alias {
				return b.list.lookup(of, name, allowAgg)
			}
		}
		if position, ok := b.subs.lookup(of, outer, name); ok {
			return position, nil
		}
		return 0, missingScopedColumn(of, outer, name)
	})
}

// refusedNames refuses the first unsupported alias, ORDER BY, or use of a name of the statement in a
// subquery in text order, once SQLite has resolved the names of the statement.
func (b build) refusedNames() error {
	var first *stmt.NotSupportedError
	if b.list != nil {
		first = b.list.aliasRefusal
	}
	for _, in := range b.subs.all() {
		if in.list != nil && in.list.aliasRefusal != nil && (first == nil || in.list.aliasRefusal.Offset < first.Offset) {
			first = in.list.aliasRefusal
		}
		if in.outside != nil && (first == nil || in.outside.Offset < first.Offset) {
			first = in.outside
		}
		if l := in.lateral; l != nil && l.refused != nil && (first == nil || l.refused.Offset < first.Offset) {
			first = l.refused
		}
	}
	if b.list != nil && b.list.outside != nil && (first == nil || b.list.outside.Offset < first.Offset) {
		first = b.list.outside
	}
	b.refuseLaterals(func(what string, offset int) {
		if first == nil || offset < first.Offset {
			first = &stmt.NotSupportedError{What: what, Offset: offset}
		}
	})
	if first != nil {
		return first
	}
	return nil
}

// walkConditions resolves the column names of where in SQLite's order using lookup, returning the
// condition metadata (column position, operator, and side order) for each condition. It handles
// expressions in [stmt.OpIsNull] and [stmt.OpIsNotNull] (such as `excluded.c` in DO UPDATE) as
// well as subqueries, scalar or of EXISTS, when outer or [build.subs] is present.
func (b build) walkConditions(ctx context.Context, where []Condition, outer *s4qlpb.CreateTable, lookup func(stmt.Name, bool) (int, error)) ([]condition, error) {
	// n.pending is the error that the walk goes on with, of a test for NULL, of the argument of a
	// call, or of a misused aggregate, as [resolver] says, or nil.
	n := &resolver{
		lookup: func(name stmt.Name, allowAgg bool) error {
			_, err := lookup(name, allowAgg)
			return err
		},
		allowAgg:   b.agg != nil,
		aggRefusal: b.aggRefusal,
		columns:    b.columns,
	}
	where, back := b.how.bugs.onFirst(where)
	conditions, err := b.walkSide(ctx, n, where, outer, lookup)
	if err != nil {
		return nil, err
	}
	if n.pending != nil {
		return nil, n.pending
	}
	return back(conditions), nil
}

// walkSide goes on with the walk n of [build.walkConditions] over the conditions where, which AND joins:
// those of a statement, or those of a side of an OR.
func (b build) walkSide(ctx context.Context, n *resolver, where []Condition, outer *s4qlpb.CreateTable, lookup func(stmt.Name, bool) (int, error)) ([]condition, error) {
	conditions := make([]condition, len(where))
	for i, c := range where {
		if c.Grouped && n.pending != nil && !b.how.bugs.namePendingLost {
			return nil, n.pending
		}
		n.on = c.On
		if b.list != nil {
			b.list.inOn = c.On
		}
		// A condition that tests an expression has no column of its own: its names are those of the
		// expression, which come where the text has them. Nor has EXISTS, whose names are those of its
		// subquery.
		position := -1
		var colErr error
		if !c.Expression.Present() && c.Tested == nil && c.Operator != stmt.OpExists && c.Operator != stmt.OpOr {
			position, colErr = lookup(c.Column, n.allowAgg)
			colErr = n.placed(colErr)
		}
		if c.Tested != nil && !isLike(c.Operator) {
			if err := b.testedNames(ctx, n, c, outer); err != nil {
				return nil, err
			}
		}
		switch c.Operator {
		case stmt.OpOr:
			if len(c.Sides) < 2 || c.Value != nil || c.Tested != nil || c.Expression.Present() {
				return nil, internalError("an OR of %v sides", len(c.Sides))
			}
			or := condition{position: -1, op: c.Operator}
			for _, side := range c.Sides {
				// OR and AND are nodes that end the walk with a pending error.
				if n.pending != nil && (or.sides == nil || len(side) > 1) {
					return nil, n.pending
				}
				inside, err := b.walkSide(ctx, n, side, outer, lookup)
				if err != nil {
					return nil, err
				}
				or.sides = append(or.sides, inside)
			}
			conditions[i] = or
			continue
		case stmt.OpExists:
			e, ok := c.Value.(*Exists)
			if !ok || c.Expression.Present() || c.Column != (stmt.Name{}) {
				return nil, internalError("EXISTS of a value of type %T", c.Value)
			}
			if c.Not && n.pending != nil && !b.how.bugs.nestedNotGoesOn {
				// NOT is a node of its own, which ends the walk.
				return nil, n.pending
			}
			in, err := b.subs.existsAt(e, outer)
			if err != nil {
				return nil, err
			}
			// SQLite walks the subquery of EXISTS itself, also after a pending error, as it walks a
			// scalar subquery there, and then ends the walk with the pending error.
			if n.pending != nil {
				return nil, b.subs.pendingNames(ctx, b, in, n.pending)
			}
			if err := b.subs.names(ctx, b, in); err != nil {
				return nil, err
			}
			conditions[i] = condition{position: position, op: c.Operator, not: c.Not, lateral: in.lateral}
			continue
		case stmt.OpIsNull, stmt.OpIsNotNull:
			if c.Value != nil {
				return nil, internalError("a test for NULL with a value")
			}
			switch {
			case c.Tested != nil:
			case c.Expression.Present():
				if err := n.resolve(c.Expression); err != nil {
					if err == n.aggRefusal {
						return nil, err
					}
					n.pending = err
				}
			case colErr != nil:
				n.pending = colErr
			}
		case stmt.OpEqual, stmt.OpNotEqual, stmt.OpLess, stmt.OpLessOrEqual, stmt.OpGreater, stmt.OpGreaterOrEqual:
			if c.Value == nil {
				return nil, internalError("a comparison without a value")
			}
			sub, subquery := c.Value.(*Subquery)
			var in *inner
			if subquery {
				var err error
				if in, err = b.subs.at(sub, outer); err != nil {
					return nil, err
				}
				if in.width > 1 {
					// Only a select has found the table of a subquery, and so its width, before the walk
					// reaches it: an update and a delete find it after, as subqueries.names does, and
					// fail with subqueries.widths. SQLite gives the offset of the column on the left of
					// the comparison, and none (-1) for the subquery on the left.
					offset := c.Column.Offset
					switch {
					case c.ValueFirst || c.On:
						offset = -1
					case c.Expression.Present():
						offset = leftmostOffset(c.Expression)
					}
					return nil, rowValueMisused(offset)
				}
			}
			if n.pending != nil {
				return nil, n.pending
			}
			// SQLite resolves the names of the two sides of a comparison in the order of the text. A
			// subquery after a pending error looks its table and its column up, and then ends the walk
			// with the pending error, as [subqueries.pendingNames] says.
			subNames := func() error {
				if n.pending != nil {
					return b.subs.pendingNames(ctx, b, in, n.pending)
				}
				return b.subs.names(ctx, b, in)
			}
			if subquery && c.ValueFirst {
				if err := subNames(); err != nil {
					return nil, err
				}
			}
			arithmetic, _ := c.Value.(*Arithmetic)
			if arithmetic != nil && c.ValueFirst {
				if err := n.resolve(arithmetic.Expression); err != nil {
					return nil, err
				}
			}
			if c.Expression.Present() {
				if err := n.resolve(c.Expression); err != nil {
					return nil, err
				}
			}
			if colErr != nil {
				return nil, colErr
			}
			if arithmetic != nil && !c.ValueFirst {
				if err := n.resolve(arithmetic.Expression); err != nil {
					return nil, err
				}
			}
			if subquery && !c.ValueFirst {
				if err := subNames(); err != nil {
					return nil, err
				}
			}
			if plain := !subquery && arithmetic == nil && !n.column(c.Value); plain && !c.ValueFirst && n.pending != nil {
				// A literal or a parameter after a pending error ends the walk.
				return nil, n.pending
			}
		case stmt.OpLike, stmt.OpNotLike:
			if c.Value != nil || len(c.List) == 0 || len(c.List) > 2 || c.ValueFirst {
				return nil, internalError("LIKE with a value or with %v operands after it", len(c.List))
			}
			if err := n.like(c, colErr); err != nil {
				return nil, err
			}
			conditions[i] = condition{position: position, op: c.Operator, fixed: c.Tested != nil, list: make([]condition, len(c.List))}
			continue
		case stmt.OpIn, stmt.OpNotIn:
			// SQLite resolves the side that IN tests and then each element, in the order of the text,
			// as the two sides of a comparison.
			if sub, ok := c.Value.(*Subquery); ok && c.List == nil && !c.ValueFirst {
				if outer != nil {
					return nil, internalError("IN of a subquery in a subquery")
				}
				in, err := b.subs.setAt(sub.Number, c.Operator)
				if err != nil {
					return nil, err
				}
				if c.Operator == stmt.OpNotIn && n.pending != nil {
					// NOT is a node of its own, which ends the walk.
					return nil, n.pending
				}
				// SQLite walks the subquery before the side on the left.
				if err := b.subs.reach(ctx, b, in, n.pending); err != nil {
					return nil, err
				}
				if tested, ok := c.Tested.(*Subquery); ok {
					left, err := b.subs.at(tested, outer)
					if err != nil {
						return nil, err
					}
					if err := b.subs.reach(ctx, b, left, n.pending); err != nil {
						return nil, err
					}
				}
				if c.Expression.Present() {
					if err := n.resolve(c.Expression); err != nil {
						return nil, err
					}
				}
				if colErr != nil {
					return nil, colErr
				}
				conditions[i] = condition{position: position, op: c.Operator, fixed: c.Tested != nil, set: in.set, testedLateral: b.subs.lateralOf(c.Tested)}
				continue
			}
			if c.Value != nil || len(c.List) == 0 || c.ValueFirst {
				return nil, internalError("IN with a value or without a list")
			}
			if n.pending != nil {
				return nil, n.pending
			}
			if c.Expression.Present() {
				if err := n.resolve(c.Expression); err != nil {
					return nil, err
				}
			}
			if colErr != nil {
				return nil, colErr
			}
			list := make([]condition, len(c.List))
			for j, e := range c.List {
				if arithmetic, ok := e.(*Arithmetic); ok {
					// A single-element IN or NOT IN whose element is constant (no column, no
					// randomblob, no aggregate; parameters and lower/hex/strftime of constants
					// count as constant) is treated by SQLite as a comparison with a unary +,
					// which ends the walk on a pending error before visiting the element.
					if len(c.List) == 1 && n.constant(arithmetic.Expression) && n.pending != nil {
						return nil, n.pending
					}
					if err := n.resolve(arithmetic.Expression); err != nil {
						return nil, err
					}
				} else if n.pending != nil && !n.column(e) {
					// A literal or a parameter after a pending error ends the walk.
					return nil, n.pending
				}
				list[j] = condition{position: position, op: stmt.OpEqual}
			}
			conditions[i] = condition{position: position, op: c.Operator, fixed: c.Tested != nil, list: list, testedLateral: b.subs.lateralOf(c.Tested)}
			continue
		default:
			return nil, internalError("a condition with the operator %v", int(c.Operator))
		}
		conditions[i] = condition{position: position, op: c.Operator, fixed: c.Tested != nil, valueFirst: c.ValueFirst}
		conditions[i].lateral, conditions[i].testedLateral = b.subs.lateralOf(c.Value), b.subs.lateralOf(c.Tested)
		_, tested := c.Tested.(*Subquery)
		_, value := c.Value.(*Subquery)
		conditions[i].subqueries = tested && value
	}
	return conditions, nil
}

// testedNames of the condition c, which tests a value without a column: the names of its subquery,
// where SQLite looks them up, before those of the other side, and SQLite's error for the first that
// it does not find. A comparison and IN end a walk that has a pending error, as [resolver] says, and
// a test for NULL goes on with it, or with the error of its subquery.
//
// A subquery of `*` of more than one column is not supported there: SQLite gives an answer for two
// of them of one width, and for one alone an error that depends on where its plan codes it. A select
// knows the width here, and an update and a delete once the names are looked up, as
// [subqueries.widths] says.
func (b build) testedNames(ctx context.Context, n *resolver, c Condition, outer *s4qlpb.CreateTable) error {
	for _, sub := range c.subqueries() {
		in, err := b.subs.at(sub, outer)
		if err != nil {
			return err
		}
		if in.width > 1 && in.set == nil {
			return wideBesideValue(sub)
		}
	}
	if _, ok := c.Value.(*Subquery); ok && (c.Operator == stmt.OpIn || c.Operator == stmt.OpNotIn) {
		// Those of the subquery of IN come first: see [build.walkSide].
		return nil
	}
	null := c.Operator == stmt.OpIsNull || c.Operator == stmt.OpIsNotNull
	if n.pending != nil && !null {
		return n.pending
	}
	sub, ok := c.Tested.(*Subquery)
	if !ok {
		return nil
	}
	in, err := b.subs.at(sub, outer)
	if err != nil {
		return err
	}
	if n.pending != nil {
		err = b.subs.pendingNames(ctx, b, in, n.pending)
	} else {
		err = b.subs.names(ctx, b, in)
	}
	var named *sqlerr.Error
	if null && errors.As(err, &named) {
		n.pending, err = err, nil
	}
	return err
}

// wideBesideValue refuses the subquery sub of `*` of more than one column in a condition that tests
// a value without a column.
func wideBesideValue(sub *Subquery) error {
	return &stmt.NotSupportedError{What: "subquery of * of more than one column beside a value", Offset: sub.Offset}
}

// aggregateInFilter checks the conditions of f for [stmt.ExprAggregate], for an aggregate query:
// SQLite's `misuse of aggregate: <Name>()` if f holds one. The statement pass refuses any second
// outermost aggregate in WHERE, so f holds at most one.
func aggregateInFilter(f *Filter) error {
	e, on := aggregateOf(f)
	if !e.Present() {
		return nil
	}
	if on {
		// SQLite keeps no offset in ON.
		e.Name.Offset = -1
	}
	return misuseAggregate(e.Name)
}

// aggregateOf the conditions of f: the first [stmt.ExprAggregate], or the zero Expression, and whether it is in
// ON.
func aggregateOf(f *Filter) (found stmt.Expression, on bool) {
	var walk func(stmt.Expression)
	walk = func(e stmt.Expression) {
		if found.Present() {
			return
		}
		if e.Kind == stmt.ExprAggregate {
			found = e
			return
		}
		for _, o := range e.Operands {
			walk(o)
		}
	}
	walkExpr := func(v Expr) {
		if a, ok := v.(*Arithmetic); ok {
			walk(a.Expression)
		}
	}
	for _, c := range leaves(f.Conditions) {
		if c.ValueFirst {
			walkExpr(c.Value)
			if c.Expression.Present() {
				walk(c.Expression)
			}
		} else {
			if c.Expression.Present() {
				walk(c.Expression)
			}
			walkExpr(c.Value)
			for _, e := range c.List {
				walkExpr(e)
			}
		}
		if found.Present() {
			return found, c.On
		}
	}
	return stmt.Expression{}, false
}

// columnPositions of the table t, by the fold of the name of each column, as [positionsOf] gives
// them.
func columnPositions(t *s4qlpb.CreateTable) map[string]int {
	if len(t.GetColumns()) > 0 && strings.IndexByte(t.GetColumns()[0].GetName(), 0) > 0 {
		return scopedPositions(t)
	}
	var names []string
	for _, c := range t.GetColumns() {
		names = append(names, c.GetName())
	}
	return positionsOf(names)
}

// orderColumns of the ORDER BY o of a query of the table t: the position of each column and its
// direction, in the order of the text, or SQLite's `no such column` for the first that t does not
// have, and then SQLite's `too many terms in ORDER BY clause` above [maxResultColumns] terms. For a
// subquery, outer is the table of the statement, and a correlated column is taken as [build.walk]
// says, with the subqueries subs; for a statement outer and subs are nil. A term that is the position
// of a result column of results, the select list of a subquery of EXISTS, orders by that column, and
// by nothing if it is a value, since no order shows there. A position out of range has SQLite's error,
// as [Order.misplaced] says.
func orderColumns(t, outer *s4qlpb.CreateTable, o *Order, subs *subqueries, results []ResultColumn) ([]core.KeyColumn, error) {
	of := columnPositions(t)
	columns := []core.KeyColumn{}
	for i, c := range o.Columns {
		if c.Position != 0 {
			if err := o.misplaced(i); err != nil {
				return nil, err
			}
			continue
		}
		name := c.Column
		if c.Result > 0 {
			if results[c.Result-1].Value != nil {
				continue
			}
			name = results[c.Result-1].Column
		}
		position, ok := subs.lookup(of, outer, name)
		if !ok {
			return nil, missingScopedColumn(of, outer, name)
		}
		columns = append(columns, core.KeyColumn{Position: position, Descending: c.Descending})
	}
	if len(o.Columns) > maxResultColumns {
		return nil, tooManyOrderTerms()
	}
	return columns, o.beyond()
}

// bind the values of the conditions of the filter f to conditions, which [build.conditions] gave for
// the scan s, and give the filter of the rows of s. It evaluates each value, and gives SQLite's error
// for one that is longer than the limit, as [build.values] says, and then "not supported" for the
// first value, in the order of the text, that is of another type than its column, as [build.types]
// says. Then it computes the value of each subquery, as [build.compute] says. Last it gives the scan
// its access, as [build.reach] says, so the errors do not depend on the access.
func (b build) bind(ctx context.Context, f *Filter, s *scan, conditions []condition) (source, error) {
	if err := b.values(f, conditions); err != nil {
		return nil, err
	}
	if err := b.types(f, s, conditions); err != nil {
		return nil, err
	}
	return b.computeAndReach(ctx, f, s, conditions)
}

// computeAndReach is the end of [build.bind], once the values and their types are checked: it computes
// the constants and the subqueries, gives the scan its access, and gives the filter.
func (b build) computeAndReach(ctx context.Context, f *Filter, s *scan, conditions []condition) (source, error) {
	if err := b.compute(ctx, f, s, conditions, false); err != nil {
		return nil, err
	}
	if err := b.how.bugs.eager(conditions); err != nil {
		return nil, err
	}
	if err := b.reach(ctx, s, conditions); err != nil {
		return nil, err
	}
	filtered := &filter{src: s, conditions: b.how.bugs.eagerly(conditions), limit: b.limit, crossed: b.how.bugs.crossedBugs}
	if b.how.bugs.ownChanges && b.subs != nil || b.how.bugs.inOwnChanges && b.subs.ofSets() || b.how.bugs.existsAgain && b.subs.ofExists() || b.how.bugs.aggSubqueryOwnChanges && b.subs.ofAggregate() {
		// The planted bug: the subqueries are computed again, on the rows as the statement left them.
		filtered.again = func(ctx context.Context) error {
			if err := b.compute(ctx, f, s, conditions, false); err != nil {
				return err
			}
			return b.reach(ctx, s, conditions)
		}
	}
	return filtered, nil
}

// constants computes the value of each condition whose value is an expression without a column, in
// the order of the text: once for each run of the statement, after its checks, so that its value
// serves the access as an argument does, and its error comes also where no row is read: a text
// longer than the length limit gives SQLite's `string or blob too big` here, whatever the rows. For
// an IN or NOT IN condition, each constant text or blob element (literal, parameter, or constant
// expression) is also checked against SQLite's 1-column ephemeral index record length limit via
// [checkInRecordLength]. For LIKE and NOT LIKE it checks a pattern and an escape character that are
// constant, as [condition.likeConstants] says. The sink of a write that is built only to look its names up, in a
// [readOnly] transaction, computes and checks none, and each computed value is NULL.
//
// Last it tests the conditions between values without a subquery, as [build.settle] tests the others.
// What a condition inside an OR computes is left for the first row that reaches it, as [build.later]
// says, but for an OR between values, whose test here computes what it reaches.
func (b build) constants(conditions []condition) error {
	_, lookups := b.r.(readOnly)
	for i := range conditions {
		c := &conditions[i]
		if c.sides != nil && !lookups {
			if err := b.later(c); err != nil {
				return err
			}
			continue
		}
		if c.testedConstant != nil {
			if lookups {
				c.tested = null()
			} else {
				v, err := c.testedConstant.Eval(nil)
				if err != nil {
					return fromExpr(err)
				}
				c.tested = v.Proto()
			}
		}
		if c.list != nil {
			for j := range c.list {
				elem := &c.list[j]
				if elem.constant != nil {
					if lookups {
						elem.value = null()
						continue
					}
					v, err := elem.constant.Eval(nil)
					if err != nil {
						return fromExpr(err)
					}
					elem.value = compared(v.Proto())
				}
				if !lookups && elem.value != nil && !isLike(c.op) {
					if err := checkInRecordLength(elem.value, b.limit); err != nil {
						return err
					}
				}
			}
			if isLike(c.op) && !lookups {
				if err := c.likeConstants(); err != nil {
					return err
				}
			}
			if c.listed() {
				var err error
				if c.points, err = distinctOf(c.list); err != nil {
					return err
				}
				c.listNull = slices.ContainsFunc(c.list, func(e condition) bool { return e.value.HasNull() })
			}
			continue
		}
		if c.constant == nil {
			continue
		}
		if lookups {
			c.value = null()
			continue
		}
		v, err := c.constant.Eval(nil)
		if err != nil {
			return fromExpr(err)
		}
		c.value = compared(v.Proto())
	}
	return b.test(conditions, false)
}

// values of the conditions of the filter f, which it evaluates and puts in conditions: SQLite's error
// for the first, in the order of the text, that is longer than the limit. The values of a subquery
// are checked where it is, as [subqueries.lengths] says, and its own value is computed later. An
// expression is computed later, where a text that it makes may be too long, but the arguments of its
// parameters are checked here, on either side of the condition, as [argumentLengths] says.
func (b build) values(f *Filter, conditions []condition) error {
	for i, c := range f.Conditions {
		for j, side := range c.Sides {
			if err := b.values(&Filter{Conditions: side}, conditions[i].sides[j]); err != nil {
				return err
			}
		}
		if c.Tested != nil {
			v, err := b.plainValue(c.Tested)
			if err != nil {
				return err
			}
			conditions[i].tested = v
		}
		if c.List != nil {
			// Each element as the value of `x = element`, in the order of the text.
			if err := b.values(&Filter{Conditions: elements(c)}, conditions[i].list); err != nil {
				return err
			}
			continue
		}
		if !c.ValueFirst {
			if err := argumentLengths(c.Expression, b.args, b.limit); err != nil {
				return err
			}
		}
		switch value := c.Value.(type) {
		case nil:
		case *Exists:
			in, err := b.subs.existsAt(value, nil)
			if err != nil {
				return err
			}
			if err := b.subs.existsLengths(b, in); err != nil {
				return err
			}
		default:
			v, err := b.plainValue(value)
			if err != nil {
				return err
			}
			conditions[i].value = v
		}
		if c.ValueFirst {
			if err := argumentLengths(c.Expression, b.args, b.limit); err != nil {
				return err
			}
		}
	}
	return nil
}

// plainValue of the side e of a condition, a literal or a parameter, whose length it checks, or nil for
// a subquery or an expression, which is computed later: it checks the lengths of the values of the
// subquery and of the arguments of the expression.
func (b build) plainValue(e Expr) (*s4qlpb.Value, error) {
	switch e := e.(type) {
	case *Arithmetic:
		return nil, argumentLengths(e.Expression, b.args, b.limit)
	case *Subquery:
		return nil, b.subs.lengths(b, e)
	}
	v, err := eval(e, b.args)
	if err != nil {
		return nil, err
	}
	return v, checkValueLength(e, v, b.args, b.limit)
}

// ofJoin puts in c the join of the scan s whose ON has the condition fc, if one has it.
func (c *condition) ofJoin(fc Condition, s *scan) {
	if fc.On {
		c.on = fc.Join
		c.match = s.join.loops()[fc.Join-1].leftJoin
	}
}

// pair puts in c the column that the condition fc compares another column of the scan s with, where it compares the two alone, and
// reports whether it does. Two of the same class compare as in SQLite, with no conversion and no evaluator.
func (b build) pair(fc Condition, s *scan, c *condition) (bool, error) {
	arithmetic, _ := fc.Value.(*Arithmetic)
	if arithmetic == nil || arithmetic.Expression.Kind != stmt.ExprColumn || fc.Expression.Present() {
		return false, nil
	}
	pair, ok := b.positions(s.table)[arithmetic.Expression.Column.Fold()]
	if !ok {
		return false, internalError("a condition of the column %v, which the table %v does not have", arithmetic.Expression.Column.Value, s.table.GetTable())
	}
	if c.position < 0 {
		return false, internalError("a comparison with the column %v of a condition of no column", arithmetic.Expression.Column.Value)
	}
	columns := s.table.GetColumns()
	value, tested := columnClass(columns[pair].GetType()), columnClass(columns[c.position].GetType())
	if value != tested || value.several() {
		return false, unmet(fmt.Sprintf("%v compared with %v", columnName(s.table, pair), columnName(s.table, c.position)))
	}
	c.paired, c.pair, c.nullCompares = true, pair, b.how.bugs.nullCompares
	return true, nil
}

// types of the values of the conditions of the filter f of the scan s: "not supported" for the first
// value, in the order of the text, that is of another type than its column. A subquery is checked
// where it is, as [subqueries.types] says.
//
// An expression is checked and bound first, as [bindExpression] says, the side that the condition
// tests and its value in the order of the text, and then the class of its values must be that of the
// other side, as [comparable] says: so a column of type TEXT or BLOB compared with arithmetic is
// refused, whatever the arguments, where SQLite converts the number to text or a blob by the column's
// affinity, and a number compared with text, where SQLite orders a number before text. The
// expressions are put in conditions, to be computed later.
func (b build) types(f *Filter, s *scan, conditions []condition) error {
	for i := range conditions {
		c, fc := &conditions[i], f.Conditions[i]
		c.ofJoin(fc, s)
		if fc.Sides != nil {
			if err := b.orTypes(fc, s, c); err != nil {
				return err
			}
			continue
		}
		if c.fixed {
			if err := b.fixedTypes(fc, s.table, c); err != nil {
				return err
			}
			continue
		}
		if isLike(fc.Operator) {
			if err := b.likeTypes(fc, s.table, c); err != nil {
				return err
			}
			continue
		}
		if fc.List != nil {
			// Each element as the value of `x = element`, in the order of the text; the side that IN
			// tests is bound with each, and computed once for each row, by the binding of the first.
			if err := b.types(&Filter{Conditions: elements(fc)}, s, c.list); err != nil {
				return err
			}
			c.test = c.list[0].test
			continue
		}
		arithmetic, _ := fc.Value.(*Arithmetic)
		if paired, err := b.pair(fc, s, c); err != nil {
			return err
		} else if paired {
			continue
		}
		if fc.Expression.Present() || arithmetic != nil {
			if err := b.arithmetic(fc, s.table, c, arithmetic); err != nil {
				return err
			}
		}
		if e, ok := fc.Value.(*Exists); ok {
			in, err := b.subs.existsAt(e, nil)
			if err != nil {
				return err
			}
			if err := b.subs.existsTypes(b, in); err != nil {
				return err
			}
			continue
		}
		if sub, ok := fc.Value.(*Subquery); ok {
			tested := classAny
			if c.test != nil {
				tested = expressionClass(fc.Expression, c.test)
			}
			if err := b.subs.types(b, sub, s.table, c.position, c.test != nil, tested); err != nil {
				return err
			}
			continue
		}
		if arithmetic != nil || c.value == nil {
			continue
		}
		// A literal or a parameter compared with a column has the same
		// class each time for these types. The planted bug also trusts
		// the names alone, before seeing these argument types.
		if c.test == nil && b.how.kept.chosen().ordered || b.how.bugs.resolvedCheck && b.how.kept.taken().sel != nil {
			continue
		}
		if c.test != nil {
			if tested := expressionClass(fc.Expression, c.test); !comparable(valueClass(c.value), tested) {
				what, err := valueName(fc.Value, c.value)
				if err != nil {
					return err
				}
				return unmet(fmt.Sprintf("%v compared with %v", what, expressionName(tested)))
			}
			continue
		}
		if err := checkType(s.table, c.position, c.value, fc.Value, "compared with"); err != nil {
			return err
		}
	}
	return nil
}

// fixedTypes of the condition fc of the table t, which tests a value without a column: it binds what
// it tests and then its value or each element of its list, in the order of the text, into the
// condition c, and refuses the first that is not of the class of what the condition tests, as
// [comparable] says. SQLite compares two values without a column by no affinity but that of the
// column of a subquery, so it orders an integer before every text, or converts the one to the other:
// the rule refuses both. LIKE takes every type.
func (b build) fixedTypes(fc Condition, t *s4qlpb.CreateTable, c *condition) error {
	tested, name, err := b.side(fc.Tested, t, &condition{value: c.tested}, &c.testedConstant)
	if err != nil {
		return err
	}
	_, c.inLoop = fc.Tested.(*Subquery)
	c.once, c.matcher = !c.correlated(), b.env.Matcher()
	meet := func(e Expr, into *condition) error {
		class, what, err := b.side(e, t, into, &into.constant)
		if err != nil {
			return err
		}
		if !isLike(fc.Operator) && !comparable(tested, class) {
			return unmet(fmt.Sprintf("%v compared with %v", what, strings.TrimSuffix(name, ",")))
		}
		if _, ok := e.(*Subquery); ok {
			c.inLoop = true
		}
		c.once = c.once && into.per == nil
		return nil
	}
	for i, e := range fc.List {
		if err := meet(e, &c.list[i]); err != nil {
			return err
		}
	}
	if fc.Value == nil {
		return nil
	}
	return meet(fc.Value, c)
}

// side e of a condition of the table t that tests a value without a column: the class of its values,
// and its name in a message. It binds an expression into constant if it has one value for each run of
// the statement, and into the per of c otherwise, and a subquery into its place. The value of a
// literal or a parameter is that of c.
func (b build) side(e Expr, t *s4qlpb.CreateTable, c *condition, constant **expr.Bound) (class, string, error) {
	switch e := e.(type) {
	case *Arithmetic:
		bound, err := b.how.kept.bindExpression(t, b.positions(t), e.Expression, b.args, b.limit, b.env)
		if err != nil {
			return 0, "", err
		}
		if e.Expression.PerRow() {
			c.per = bound
		} else {
			*constant = bound
		}
		class := expressionClass(e.Expression, bound)
		if e.Expression.Kind == stmt.ExprColumn {
			position, ok := b.positions(t)[e.Expression.Column.Fold()]
			if !ok {
				return 0, "", internalError("a condition of the column %v, which the table %v does not have", e.Expression.Column.Value, t.GetTable())
			}
			return class, columnName(t, position), nil
		}
		return class, expressionName(class), nil
	case *Subquery:
		return b.subs.bind(b, e)
	}
	name, err := valueName(e, c.value)
	return valueClass(c.value), name, err
}

// arithmetic of the condition fc of the table t, whose value is the expression value or not an
// expression: it binds the side that fc tests and its value, in the order of the text, into the
// condition c, and refuses a value whose class is not that of the side that it is compared with.
func (b build) arithmetic(fc Condition, t *s4qlpb.CreateTable, c *condition, value *Arithmetic) error {
	var err error
	c.nullCompares, c.errorSkipsRow = b.how.bugs.nullCompares, b.how.bugs.errorSkipsRow
	defer func() { c.unserved = b.how.bugs.constantsServeNothing && c.constant != nil }()
	bindValue := func() error {
		if value == nil {
			return nil
		}
		bound, err := b.how.kept.bindExpression(t, b.positions(t), value.Expression, b.args, b.limit, b.env)
		if err != nil {
			return err
		}
		// An expression with a call of randomblob is computed for each row, also without a column, and
		// is never a bound of the access, but with the planted bug randomServes.
		if value.Expression.HasColumn() || value.Expression.Random() && !b.how.bugs.randomServes {
			c.per = bound
		} else {
			c.constant = bound
		}
		return nil
	}
	if fc.ValueFirst {
		if err := bindValue(); err != nil {
			return err
		}
	}
	if fc.Expression.Present() {
		if c.test, err = b.how.kept.bindExpression(t, b.positions(t), fc.Expression, b.args, b.limit, b.env); err != nil {
			return err
		}
	}
	if !fc.ValueFirst {
		if err := bindValue(); err != nil {
			return err
		}
	}
	if value == nil {
		return nil
	}
	bound := c.per
	if bound == nil {
		bound = c.constant
	}
	values := expressionClass(value.Expression, bound)
	var tested class
	var name string
	if c.test != nil {
		tested = expressionClass(fc.Expression, c.test)
		name = expressionName(tested)
	} else {
		tested, name = columnClass(t.GetColumns()[c.position].GetType()), columnName(t, c.position)
	}
	if comparable(tested, values) {
		return nil
	}
	return unmet(fmt.Sprintf("%v compared with %v", expressionName(values), name))
}

// reach the rows of the scan s for a filter of the conditions and the ORDER BY of the build: give the
// scan its access, as [build.access] says. An access that delivers the order of the ORDER BY reads in
// the direction that delivers it, and every other forward.
func (b build) reach(ctx context.Context, s *scan, conditions []condition) error {
	scanBuild := b
	if b.list != nil && b.list.inputs != nil {
		scanBuild.order = orderBy{}
	}
	a, err := scanBuild.access(ctx, s.table, conditions)
	if err != nil {
		return err
	}
	if a.order != delivered && a.end == nil && (b.how.bugs.forwardBackward || b.turned()) {
		a.backward = true
	}
	if b.how.bugs.distinctShowsLast && b.order.distinct != nil && a.order == sorted {
		// The planted bug visits the last row of each group first.
		a.backward = true
	}
	s.access = a
	return nil
}

// turned reports whether the tests have the scan of the statement read backward: of one whose answer does not depend on it.
func (b build) turned() bool {
	return b.how.path.direction == directionBackward && b.level == nil && b.agg == nil && b.order.distinct == nil && !b.order.limited && !b.list.windowed()
}

// access to the rows of the table t for a filter of the conditions and the ORDER BY and the LIMIT of
// the build: the one that [chooseAccess] gives, or the one of the path that the tests force, as
// [forcedAccess] gives it, for those of the conditions that may serve it; or no row, on every path,
// where [emptied] says so. It reads the indexes of the table only if the access depends on them, so
// the choice for a statement that the rules give no row, or the rows of whole primary keys, asks for none.
func (b build) access(ctx context.Context, t *s4qlpb.CreateTable, conditions []condition) (access, error) {
	if b.how.bugs.accessKept {
		if _, writing := b.r.(writer); !writing {
			// The planted bug chooses a read path by the old primary key.
			kept, _ := b.how.e.kept.LoadOrStore(keptAccess(t.GetTable()), t)
			t = kept.(*s4qlpb.CreateTable)
		}
	}
	p, o := b.how.path, b.order
	if emptied(conditions) {
		return o.sort(t, access{none: true}), nil
	}
	serving, err := servingSides(bounds(b.how.bugs.serving(conditions)), b.limit)
	if err != nil {
		return access{}, err
	}
	if o.end != nil {
		o.end = &endOf{position: o.end.position, min: o.end.min, filtered: len(serving) < len(conditions)}
	}
	conditions = serving
	if kept := b.how.kept.chosen().access; kept != nil && !never(t, conditions) {
		return kept.access(t, conditions)
	}
	names := b.how.names
	if names != nil && b.how.wholeRows {
		names = &textNames{star: true}
	}
	o.used = names.of(t)
	// rules is what the rules choose for: the statement without its ORDER BY, for a path that sorts.
	rules := o
	if p.sort {
		rules = orderBy{used: o.used}
	}
	switch p.kind {
	case pathFull:
		// Every row is read, also for a min or a max.
		o.end = nil
		return p.place(o, t, core.IndexKey(t, nil), conditions, access{columns: o.used}), nil
	case pathPrimary:
		a, _, err := forcedAccess(t, nil, conditions, o, p, b.how.bugs)
		return a, err
	case pathRules:
		a, err := chooseAccess(t, nil, conditions, rules, b.how.bugs)
		switch {
		case err != nil:
			return access{}, err
		case a.none, a.point != nil, p.sort && a.wholeKeys(t):
			a = o.sort(t, a)
			b.keepAccess(t, nil, a)
			return a, nil
		case a.wholeKeys(t):
			b.keepAccess(t, nil, a)
			return a, nil
		}
	}
	indexes, err := b.r.indexes(ctx, t.GetTable())
	if err != nil {
		return access{}, err
	}
	if b.how.bugs.indexesKept {
		if _, writing := b.r.(writer); !writing {
			// The planted bug chooses a read path from the first index list.
			kept, _ := b.how.e.kept.LoadOrStore(keptIndexes(t.GetTable()), indexes)
			indexes = kept.([]*s4qlpb.CreateIndex)
		}
	}
	if b.how.bugs.lastIndexWins {
		// The planted bug lastIndexWins.
		indexes = slices.Clone(indexes)
		slices.Reverse(indexes)
	}
	if b.how.bugs.uniqueOrderTotal && !p.sort {
		// The planted bug.
		o.columns = b.how.bugs.totalAfter(indexes, o.columns)
		rules = o
	}
	if p.kind == pathIndex {
		if a, ok, err := forcedAccess(t, indexes, conditions, o, p, b.how.bugs); err != nil || ok {
			return a, err
		}
	}
	a, err := chooseAccess(t, indexes, conditions, rules, b.how.bugs)
	if err == nil {
		b.keepAccess(t, indexes, a)
	}
	if err != nil || !p.sort {
		return a, err
	}
	return o.sort(t, a), nil
}

// buildValues: the source of the rows of v, with args for their parameters, and the expressions of
// each row. The value at the index i of a row of v is for the column at positions[i] of a table of
// the columns, and each row that it gives has a value for each column of the table, in the order of
// the table, with the default of a column that positions do not name, as SQLite gives a column that
// an insert leaves out, or NULL if the column has none. Its expression is nil. A NULL that the
// statement gives is NULL, whatever the default of its column. An expression, and a default that is
// one, is not computed here: the row has nil for its column, which [insert.computeValues] or
// [insert.compute] gives a value in the row that is written.
func buildValues(v *Values, args []*s4qlpb.Value, positions []int, columns []*s4qlpb.Column) (*values, [][]Expr, error) {
	src := &values{}
	var exprs [][]Expr
	width, absent := len(columns), null()
	for _, row := range v.Rows {
		if len(row) != len(positions) {
			return nil, nil, internalError("a row of %v values for %v columns", len(row), len(positions))
		}
		data, es := make([]*s4qlpb.Value, width), make([]Expr, width)
		for i, e := range row {
			if isExpression(e) {
				es[positions[i]] = e
				continue
			}
			value, err := eval(e, args)
			if err != nil {
				return nil, nil, err
			}
			data[positions[i]], es[positions[i]] = value, e
		}
		for position, value := range data {
			switch c := columns[position]; {
			case value != nil, es[position] != nil:
			case c.GetDefault().HasLiteral():
				data[position] = c.GetDefault().GetLiteral()
			case c.HasDefault():
			default:
				data[position] = absent
			}
		}
		src.data, exprs = append(src.data, data), append(exprs, es)
	}
	return src, exprs, nil
}

// eval the constant expression e, with args for its parameters, which the engine has counted.
func eval(e Expr, args []*s4qlpb.Value) (*s4qlpb.Value, error) {
	switch e := e.(type) {
	case *Integer:
		return s4qlpb.Value_builder{Integer: new(e.Value)}.Build(), nil
	case *Real:
		return s4qlpb.Value_builder{Real: new(e.Value)}.Build(), nil
	case *Text:
		return s4qlpb.Value_builder{Text: new(e.Value)}.Build(), nil
	case *Blob:
		if e.Value == nil {
			return nil, internalError("a blob literal of no bytes that is nil")
		}
		return s4qlpb.Value_builder{Blob: e.Value}.Build(), nil
	case *Null:
		return null(), nil
	case *Parameter:
		if e.Number < 1 || e.Number > len(args) {
			return nil, internalError("the parameter %v of a statement with %v arguments", e.Number, len(args))
		}
		return args[e.Number-1], nil
	}
	panic(fmt.Sprintf("engine: an expression of type %T", e))
}

// null is the value NULL.
func null() *s4qlpb.Value {
	return s4qlpb.Value_builder{Null: &s4qlpb.Null{}}.Build()
}

// insertTarget is the table of the insert p, which w reads, the positions of the columns of its key, and those of
// the columns of the list of p, in the order of the list, or nil without one, and whether the list has each column: SQLite's errors of
// the names of an insert that come before those of its rows. With the planted bugs of the errors of inserts, rows, the
// error of the rows or nil, comes after that of the table, and missing is an error of the list that comes later.
func insertTarget(ctx context.Context, w writer, p *Insert, b bugs, how reading, rows error) (t *s4qlpb.CreateTable, key, positions []int, named []bool, missing, err error) {
	t, err = w.table(ctx, p.Table.Value)
	if err != nil {
		return nil, nil, nil, nil, nil, err
	}
	if t == nil {
		return nil, nil, nil, nil, nil, noSuchTable(p.Table.Value)
	}
	if rows != nil {
		// The planted bug: the error of the rows comes after that of the table.
		return nil, nil, nil, nil, nil, rows
	}
	if how.bugs.tableKept {
		// The planted bug binds inserts against the first definition.
		kept, _ := how.e.kept.LoadOrStore(keptTable(p.Table.Fold()), t)
		t = kept.(*s4qlpb.CreateTable)
	}
	t = how.bugs.sameColumns(how.e, t)
	if p.Columns != nil {
		var names []string
		for _, c := range t.GetColumns() {
			names = append(names, c.GetName())
		}
		of := positionsOf(names)
		for _, c := range p.Columns {
			position, ok := of[c.Fold()]
			if !ok && (b.insertListLast || b.insertListLate) {
				// The planted bugs: the error is of the last name, or comes after the names of the rows.
				if missing == nil || b.insertListLast {
					missing = noSuchColumn(p.Table.Value, c.Value)
				}
				continue
			}
			if !ok {
				return nil, nil, nil, nil, nil, noSuchColumn(p.Table.Value, c.Value)
			}
			positions = append(positions, position)
		}
	}
	width := len(t.GetColumns())
	key = primaryKey(t)
	if len(key) == 0 || slices.Max(key) >= width {
		return nil, nil, nil, nil, nil, internalError("an insert into a table of %v columns with the key %v", width, key)
	}
	named = make([]bool, width)
	for _, position := range positions {
		if named[position] {
			return nil, nil, nil, nil, nil, internalError("an insert that names the column %v twice", t.GetColumns()[position].GetName())
		}
		named[position] = true
	}
	if b.listOrder {
		// The planted bug: the values go to the columns in the order of the list.
		for i := range positions {
			positions[i] = i
		}
	}
	return t, key, positions, named, missing, nil
}

// buildSink: the sink of the plan p, in the transaction of w, with args for the parameters of p, and
// with the planted bugs of b. It makes the checks that SQLite makes when it prepares the statement,
// in SQLite's order, and fails with SQLite's error: for CREATE TABLE, a table of the name, and then
// a column named twice, more columns than SQLite allows, or a default that is not constant, as
// [stmt.CreateTable.ColumnsError] says,
// and then a table that SQLite cannot write into its schema under limit, as [schemaTooBig] says;
// for DROP TABLE, no table of the name. With IF NOT EXISTS and a table of the name, or with IF
// EXISTS and none, the sink is [nothing], as SQLite does nothing there, so a CREATE TABLE then
// gives none of its later errors; but an index of the name still gives its error. For INSERT, no
// table of the name, then a column of its list that the table does not have, in the order of the
// list, then a name in its values, as [valueNames] says, then another number of values than the
// columns of its list, or than the columns of the table if it has no list, and then a column of its
// RETURNING that the table does not have, as [buildReturning] says; an upsert has the errors of the names of its clause before those of RETURNING,
// as [conflictNames] says, and those of the lengths of DO UPDATE after those of its row, as
// [build.doUpdate] says. For INSERT it then
// makes the check that SQLite makes when it binds the arguments: a text or a blob that is longer
// than limit bytes gets SQLite's `string or blob too big`. It checks a literal so too, which SQLite
// meets in its text only with a limit below the length of the text: see the README. For UPDATE and
// DELETE, see [build.change]; their scan reads the rows as [build.access] says, by the reading how.
// For CREATE INDEX, DROP INDEX, and the forms of ALTER TABLE, see [buildCreateIndex],
// [buildDropIndex], [buildAddColumn], [buildDropColumn], [buildRenameColumn], and [buildRenameTable].
func buildSink(ctx context.Context, w writer, p Plan, args []*s4qlpb.Value, b bugs, limit int, env expr.Env, how reading) (sink, error) {
	s, err := buildSinkOf(ctx, w, p, args, b, limit, env, how)
	if err == nil {
		how.kept.keep()
	}
	return s, err
}

// buildSinkOf is [buildSink], but for what the run leaves for the next.
func buildSinkOf(ctx context.Context, w writer, p Plan, args []*s4qlpb.Value, b bugs, limit int, env expr.Env, how reading) (sink, error) {
	_, updates := p.(*Update)
	if b.renamed != nil {
		// The planted bugs of a rename.
		w = staleWriter{w, b.renameBugs}
	}
	w = b.plantKeys(b.plantUnique(w, updates))
	switch p := p.(type) {
	case *Update:
		subqueries, err := resolvedSubqueries(ctx, w, p.Subqueries, b.nameBugs)
		if err != nil {
			return nil, err
		}
		return build{r: w, args: args, limit: limit, env: env, how: how, bugs: b, subs: newSubqueries(subqueries).plant(how.bugs), unread: p.Unread}.change(ctx, w, p.Source, p.Set, p.Returning, true)
	case *Delete:
		subqueries, err := resolvedSubqueries(ctx, w, p.Subqueries, b.nameBugs)
		if err != nil {
			return nil, err
		}
		return build{r: w, args: args, limit: limit, env: env, how: how, bugs: b, subs: newSubqueries(subqueries).plant(how.bugs), unread: p.Unread}.change(ctx, w, p.Source, nil, p.Returning, false)
	case *CreateIndex:
		return buildCreateIndex(ctx, w, p, limit, b)
	case *DropIndex:
		return buildDropIndex(ctx, w, p)
	case *AddColumn:
		return buildAddColumn(ctx, w, p, b, limit, env)
	case *DropColumn:
		return buildDropColumn(ctx, w, p, b)
	case *RenameColumn:
		return buildRenameColumn(ctx, w, p, limit)
	case *RenameTable:
		return buildRenameTable(ctx, w, p, limit)
	case *CreateTable:
		existing, err := w.table(ctx, p.Table.Value)
		if err != nil {
			return nil, err
		}
		replace := existing != nil && p.IfNotExists && b.replaceExisting
		switch {
		case replace:
			// The planted bug: the table that exists is replaced below.
		case existing != nil && p.IfNotExists:
			// SQLite stops at the table of the name, before it reads the columns of the statement. It still
			// binds the arguments of the parameters that its defaults hold, and checks the length of each.
			for _, v := range args {
				if err := checkLength(v, limit); err != nil {
					return nil, err
				}
			}
			return nothing{}, nil
		case existing != nil:
			return nil, tableExists(p.Table.Raw, p.Table.Offset)
		}
		index, err := w.index(ctx, p.Table.Value)
		if err != nil {
			return nil, err
		}
		if index != nil {
			return nil, indexNamed(p.Table.Value)
		}
		if err := columnsError(p); err != nil {
			return nil, err
		}
		if schemaTooBig(p.Table.Value, p.SQL, limit) {
			return nil, tooBig()
		}
		if len(p.PrimaryKey) == 0 {
			return nil, internalError("a table of %v columns with the key []", len(p.Columns))
		}
		ct := s4qlpb.CreateTable_builder{Table: new(p.Table.Value)}
		if ct.Unique, ct.UniqueBeforePrimaryKey, err = uniqueConstraints(p); err != nil {
			return nil, err
		}
		for _, position := range p.PrimaryKey {
			if position < 0 || position >= len(p.Columns) {
				return nil, internalError("a table of %v columns with the key %v", len(p.Columns), p.PrimaryKey)
			}
			if p.Columns[position].Nullable {
				return nil, internalError("a table whose key %v takes NULL", p.Columns[position].Name.Value)
			}
			ct.PrimaryKey = append(ct.PrimaryKey, uint32(position))
		}
		for _, c := range p.Columns {
			column, err := storedColumn(c, b, limit, env)
			if err != nil {
				return nil, err
			}
			ct.Columns = append(ct.Columns, column)
		}
		made := ct.Build()
		keys, err := foreignKeys(ctx, w, made, p.ForeignKeys)
		if err != nil {
			return nil, err
		}
		made.SetForeignKeys(keys)
		if b.defaultKept {
			how.e.kept.Delete(defaultTable(p.Table.Fold()))
		}
		create := createTable{w: w, ct: made}
		if replace {
			return &replaceTable{drop: dropTable{w: w, name: existing.GetTable()}, create: create}, nil
		}
		return &create, nil
	case *DropTable:
		t, err := w.table(ctx, p.Table.Value)
		if err != nil {
			return nil, err
		}
		switch {
		case t == nil && p.IfExists:
			// Also where an index has the name.
			return nothing{}, nil
		case t == nil:
			return nil, noSuchTable(p.Table.Value)
		}
		if err := referencedByOthers(ctx, w, t, p.Table); err != nil {
			return nil, err
		}
		if b.defaultKept {
			how.e.kept.Delete(defaultTable(p.Table.Fold()))
		}
		return &dropTable{w: w, name: t.GetTable()}, nil
	case *Insert:
		if p.Query != nil {
			return buildInsertSelect(ctx, w, p, args, b, limit, env, how)
		}
		v, ok := p.Source.(*Values)
		if !ok {
			return nil, internalError("an insert from a node of type %T", p.Source)
		}
		if len(v.Rows) == 0 {
			return nil, internalError("an insert of no rows")
		}
		kept := how.kept.taken().insert.clone()
		if kept == nil {
			rows := rowsError(v, b)
			if rows != nil && !b.insertTableFirst {
				return nil, rows
			}
			kept = &namedInsert{}
			var err error
			if kept.table, kept.key, kept.positions, kept.named, kept.missing, err = insertTarget(ctx, w, p, b, how, rows); err != nil {
				return nil, err
			}
		}
		t, key, positions, named, missing := kept.table, kept.key, kept.positions, kept.named, kept.missing
		width := len(t.GetColumns())
		if missing != nil && b.insertListLast {
			return nil, missing
		}
		n := len(v.Rows[0])
		var count error
		switch {
		case p.Columns == nil && n != width:
			count = valuesSupplied(p.Table.Value, width, n)
		case p.Columns != nil && n != len(p.Columns):
			count = valuesForColumns(n, len(p.Columns))
		}
		if count != nil && missing == nil && b.insertCountFirst {
			return nil, count
		}
		if !kept.done {
			if err := valueNames(v, b); err != nil {
				return nil, err
			}
		}
		if missing != nil {
			return nil, missing
		}
		if b.insertTargetFirst && p.Conflict != nil {
			if _, _, err := conflictNames(ctx, w, t, p.Conflict, b); err != nil {
				return nil, err
			}
		}
		if count != nil {
			return nil, count
		}
		if positions == nil {
			positions = make([]int, width)
			for i := range positions {
				positions[i] = i
			}
			kept.positions = positions
		}
		if b.insertReturningFirst {
			if _, err := buildReturning(ctx, build{r: w, args: args, limit: limit, env: env, how: how, bugs: b}, t, p.Returning); err != nil {
				return nil, err
			}
		}
		rb := build{r: w, args: args, limit: limit, env: env, how: how, bugs: b, unread: p.Unread}
		if !kept.done {
			var err error
			if p.Conflict != nil {
				if kept.conflict, err = rb.namedConflict(ctx, t, p.Conflict); err != nil {
					return nil, err
				}
			}
			if kept.ret, err = buildReturning(ctx, rb, t, p.Returning); err != nil {
				return nil, err
			}
			kept.done = true
			if err := how.kept.name(ctx, w, resolution{insert: kept.clone()}, resolvedTable{name: p.Table.Value, table: t, indexed: p.Conflict != nil}); err != nil {
				return nil, err
			}
		}
		ret := kept.ret
		src, exprs, err := buildValues(v, args, positions, t.GetColumns())
		if err != nil {
			return nil, err
		}
		if b.nullTakesDefault {
			// The planted bug: a NULL that the statement gives to a column whose default is an expression
			// leaves the default to compute.
			for n, row := range src.data {
				for position, c := range t.GetColumns() {
					if exprs[n][position] != nil && row[position].HasNull() && c.HasDefault() && !c.GetDefault().HasLiteral() {
						row[position], exprs[n][position] = nil, nil
					}
				}
			}
		}
		if p.Columns != nil {
			for position, c := range t.GetColumns() {
				for _, row := range src.data {
					switch {
					case named[position]:
					case b.zeroLeftOut && c.GetNullable() && !c.HasDefault():
						// The planted bug: a column that takes NULL, has no default, and that the list leaves
						// out gets the zero value of its type.
						row[position] = zeroOf(c.GetType())
					case b.nullDefault && c.HasDefault():
						// The planted bug: a column with a default that the list leaves out gets NULL.
						row[position] = null()
					}
				}
			}
		}
		// SQLite checks the length of an argument when it binds it, and that of a literal when it
		// builds its row: the first row here, and a later one in [insert.complete]. A default is only in
		// the record of the row, which the storage measures.
		for n, row := range src.data {
			for position, v := range row {
				if a, ok := exprs[n][position].(*Arithmetic); ok {
					// A literal of an expression is measured when the row is computed.
					if err := argumentLengths(a.Expression, args, limit); err != nil {
						return nil, err
					}
					continue
				}
				if _, argument := exprs[n][position].(*Parameter); exprs[n][position] == nil || !argument && n > 0 {
					continue
				}
				if err := checkValueLength(exprs[n][position], v, args, limit); err != nil {
					return nil, err
				}
			}
		}
		if err := ret.lengths(rb); err != nil {
			return nil, err
		}
		if err := rb.unreadLengths(); err != nil {
			return nil, err
		}
		// The defaults that are expressions, of the columns that still have no value: the insert
		// computes them for each row when it writes it, after its refusals.
		defaults := make([]*s4qlpb.Expression, width)
		for position, c := range t.GetColumns() {
			for n, row := range src.data {
				if row[position] == nil && exprs[n][position] == nil {
					defaults[position] = c.GetDefault()
					break
				}
			}
		}
		i := insert{w: w, table: t, key: key, src: src, exprs: exprs, positions: positions, args: args, defaults: defaults, readFirst: len(src.data) > 1 && p.Returning != nil, limit: limit, env: env, ret: ret, planted: b.rowBugs, keyBugs: b.keyBugs, zeros: b.zeroBugs, skipUnique: b.skipUnique, convertReal: b.convertReal,
			uniqueFirst: b.uniqueFirst && p.Conflict == nil, defaultErrorNull: b.defaultErrorNull, operandsReversed: b.operandsReversed}
		return i.sink(ctx, rb, p, kept.conflict)
	}
	return nil, internalError("a plan of type %T", p)
}

// change is the sink of an UPDATE, if isUpdate, with the assignments set, or of a DELETE, that
// changes the rows of from, a [*Scan], or a [*Filter] of one, in the transaction of w. It fails with
// SQLite's errors in SQLite's order: for a table that does not exist; for a column of the SET that
// the table does not have, the first in the order of the text, with the value of its name and
// nothing about quotes, as SQLite's update itself gives it; for a column of the WHERE, as
// [build.conditions] says; for a name of the RETURNING returning, as [buildReturning] says; and for
// a value of the SET, then of the WHERE, and then of the RETURNING that is longer than the limit, as
// SQLite gives it when it binds an argument, the first in the order of the text, which is the order of the
// parameters too, but for a literal inside an expression of the WHERE, which is measured where it is
// computed. Then it fails with "not supported" for a value of the SET of another type than its
// column, in a write transaction, as [update.checkTypes] says, for a value of the WHERE of another type
// than its column, as a select does, and for one of the RETURNING, as [returning.bind] says, before it
// computes anything or reads a row; and then it gives the scan its access, as [build.bind] says. A table
// without a WHERE is read as the reading says too.
//
// A scalar subquery of the WHERE looks its table and its names up where the walk over the WHERE
// reaches it, as [build.walk] says, and fails a subquery of `*` of more than one column after the
// names of the WHERE, before those of RETURNING, as [subqueries.widths] says; a correlated subquery
// is refused after RETURNING, and a subquery whose LIMIT is not under a total order after the types
// of the WHERE, as [build.totalOrder] says. Its value is computed before the change reads or changes a row, as
// [build.compute] says, so it is computed from the rows as they are before the statement.
func (b build) change(ctx context.Context, w writer, from Node, set []Assignment, returning *Returning, isUpdate bool) (sink, error) {
	f, filtered := from.(*Filter)
	b.how.wholeRows = true
	res := b.how.kept.taken()
	c := res.change.clone(b.r)
	if c != nil {
		b.subs = res.subs.clone(b.r, nil, c.conditions)
		b.bindSets()
		if err := b.subs.rebuild(ctx, b); err != nil {
			return nil, err
		}
	} else {
		var err error
		if c, err = b.namedChange(ctx, from, set, returning); err != nil {
			return nil, err
		}
	}
	s, t, key, of, positions, conditions, ret := c.scan, c.scan.table, c.key, c.of, c.positions, c.conditions, c.ret
	var src source = s
	cascades, err := newCascades(ctx, w, t, positions, b.bugs.foreignKeyBugs)
	if err != nil {
		return nil, err
	}
	if err := b.subs.ownRows(ctx, set, t, cascades); err != nil {
		return nil, err
	}
	u, err := b.newUpdate(w, t, key, positions, set, ret)
	if err != nil {
		return nil, err
	}
	u.cascades = cascades
	u.draws = draws(set, f) || b.subs.draws(nil)
	u.unique = c.unique
	_, lookups := w.(readOnly)
	if filtered {
		if err := b.values(f, conditions); err != nil {
			return nil, err
		}
	}
	if err := ret.lengths(b); err != nil {
		return nil, err
	}
	if err := b.unreadLengths(); err != nil {
		return nil, err
	}
	// The expressions of SET, in the order of the text, after the lengths of the statement, and then
	// the types of the values of SET, before those of WHERE, as DO UPDATE checks them: nothing is
	// computed and no row is read before a refusal. In a read-only transaction, SQLite refuses the write
	// before it looks at a value of SET, so the values of SET are neither checked nor computed there.
	if !lookups {
		if err := u.bind(of, set, b.args, b.limit, b.env, b.how.kept); err != nil {
			return nil, err
		}
		if err := u.bindSubqueries(b); err != nil {
			return nil, err
		}
		if err := u.checkTypes(); err != nil {
			return nil, err
		}
	}
	if filtered {
		if err := b.types(f, s, conditions); err != nil {
			return nil, err
		}
	}
	if !lookups {
		if err := ret.bind(b, isUpdate); err != nil {
			return nil, err
		}
	}
	if err := b.totalSubqueries(ctx); err != nil {
		return nil, err
	}
	// The expressions without a column of SET are computed once, after the checks, as those of WHERE
	// are, and before them. In a read-only transaction none is bound, and none is computed.
	if err := u.evalConstants(); err != nil {
		return nil, err
	}
	b.assigned = u.assigned()
	if filtered {
		if src, err = b.computeAndReach(ctx, f, s, conditions); err != nil {
			return nil, err
		}
	} else if b.subs != nil {
		if err := b.compute(ctx, nil, s, nil, false); err != nil {
			return nil, err
		}
	}
	if err := ret.before(); err != nil {
		return nil, err
	}
	if !isUpdate {
		s.access.columns = b.how.names.of(t)
		if ret != nil {
			ret.gone = b.bugs.returningGone
		}
		acts, err := newActions(ctx, w, t, b.bugs.foreignKeyBugs)
		if err != nil {
			return nil, err
		}
		return &remove{w: w, table: t, key: key, src: src, ret: ret, acts: acts, bugs: b.bugs}, nil
	}
	if len(set) == 0 {
		return nil, internalError("an update that sets no column")
	}
	u.src = src
	// SQLite changes the rows in the order of the key too where the update sets a column of a foreign key.
	keyed, err := setsForeignKey(ctx, w, t, positions)
	if err != nil {
		return nil, err
	}
	if u.changes, err = b.changeOrder(ctx, t, s, conditions, positions, returning != nil || keyed); err != nil {
		return nil, err
	}
	// A replay, or a write that follows an index, collects the entire index key, even its unnamed suffix.
	s.access.columns = b.how.names.withKey(t, u.changes.by)
	return u, nil
}

// namedChange of the rows of from with the assignments set and the RETURNING returning, as [build.change] has them: the first of
// its checks, up to those of the lengths of the values, all of which depend on the text and the schema alone.
func (b build) namedChange(ctx context.Context, from Node, set []Assignment, returning *Returning) (*namedChange, error) {
	f, filtered := from.(*Filter)
	inner := from
	if filtered {
		inner = f.Source
	}
	if _, ok := inner.(*Scan); !ok {
		return nil, internalError("a change of the rows of a node of type %T", inner)
	}
	src, err := b.node(ctx, inner)
	if err != nil {
		return nil, err
	}
	s := src.(*scan)
	t := s.table
	key := primaryKey(t)
	if len(key) == 0 || slices.Max(key) >= len(t.GetColumns()) {
		return nil, internalError("a change of a table of %v columns with the key %v", len(t.GetColumns()), key)
	}
	of := columnPositions(t)
	b.subs.from(t)
	positions, err := checkSetNames(t, of, set, func(sub *Subquery) error {
		in, err := b.subs.at(sub, nil)
		if err != nil {
			return err
		}
		in.value = sub
		return b.subs.names(ctx, b, in)
	})
	if err != nil {
		return nil, err
	}
	var conditions []condition
	if filtered {
		if _, conditions, err = b.conditions(ctx, f, s); err != nil {
			return nil, err
		}
	}
	if b.subs != nil {
		if b.subs.outerAggregates() {
			return nil, b.refusedNames()
		}
		if err := b.subs.aggregateMisuse(f, true); err != nil {
			return nil, err
		}
		if err := b.subs.widths(f, set); err != nil {
			return nil, err
		}
		if b.subs.mayMisuseAggregate() {
			return nil, b.refusedNames()
		}
	}
	ret, err := buildReturning(ctx, b, t, returning)
	if err != nil {
		return nil, err
	}
	if err := b.refusedNames(); err != nil {
		return nil, err
	}
	c := &namedChange{scan: s, key: key, of: of, positions: positions, conditions: conditions, ret: ret}
	// In a read-only transaction the update changes no row, whose unique values could meet another's.
	if _, lookups := b.r.(readOnly); len(set) > 0 && !lookups {
		if c.unique, err = uniqueSets(ctx, b.r, t); err != nil {
			return nil, err
		}
	}
	if b.how.kept != nil {
		raw := t
		if inner.(*Scan).Qualified {
			// The table of the scan has the columns with its name before theirs.
			raw = nil
		}
		saved := c.clone(nil)
		subs := b.subs.clone(nil, nil, saved.conditions)
		tables := b.subs.dependencies([]resolvedTable{{name: inner.(*Scan).Table.Value, table: raw, indexed: true}})
		if err := b.how.kept.name(ctx, b.r, resolution{change: saved, subs: subs}, tables...); err != nil {
			return nil, err
		}
	}
	return c, nil
}

// checkSetNames resolves the column names of set against the table t whose columns are in of, in
// SQLite's order (each assignment's value before its column), returning the position of each
// assigned column. subquery resolves those of a subquery that is a value.
func checkSetNames(t *s4qlpb.CreateTable, of map[string]int, set []Assignment, subquery func(*Subquery) error) ([]int, error) {
	columns := t.GetColumns()
	positions := make([]int, len(set))
	named := make([]bool, len(columns))
	found := func(name stmt.Name) bool { _, ok := of[name.Fold()]; return ok }
	for i, a := range set {
		// SQLite resolves the names of the value of an assignment before its column, as a select
		// resolves them, with the question about quotes.
		if arithmetic, ok := a.Value.(*Arithmetic); ok {
			n := &resolver{lookup: columnLookup(found)}
			if err := n.all(arithmetic.Expression); err != nil {
				return nil, err
			}
		}
		if sub, ok := a.Value.(*Subquery); ok {
			if subquery == nil {
				return nil, internalError("a subquery as the value of an assignment")
			}
			if err := subquery(sub); err != nil {
				return nil, err
			}
		}
		position, ok := of[a.Column.Fold()]
		if !ok {
			return nil, noSuchSetColumn(a.Column)
		}
		if named[position] {
			return nil, internalError("an update that sets the column %v twice", columns[position].GetName())
		}
		positions[i], named[position] = position, true
	}
	return positions, nil
}

// newUpdate prepares an [update] for the assignments set at positions of the table t with primary
// key at key, checking value lengths and argument lengths in SET and sorting order by column
// position.
func (b build) newUpdate(w writer, t *s4qlpb.CreateTable, key, positions []int, set []Assignment, ret *returning) (*update, error) {
	u := &update{w: w, table: t, key: key, positions: positions, values: make([]*s4qlpb.Value, len(set)), exprs: make([]Expr, len(set)),
		computed: make([]*expr.Bound, len(set)), copied: make([]int, len(set)), ret: ret, bugs: b.bugs}
	if b.bugs.timePerRow {
		u.wall = b.how.e.host.Wall
	}
	for i, a := range set {
		u.exprs[i], u.copied[i] = a.Value, -1
		if arithmetic, ok := a.Value.(*Arithmetic); ok {
			// An expression is computed later, but the arguments of its parameters are checked here.
			if err := argumentLengths(arithmetic.Expression, b.args, b.limit); err != nil {
				return nil, err
			}
			continue
		}
		if sub, ok := a.Value.(*Subquery); ok {
			// It is computed later too.
			if err := b.subs.lengths(b, sub); err != nil {
				return nil, err
			}
			continue
		}
		v, err := eval(a.Value, b.args)
		if err != nil {
			return nil, err
		}
		if err := checkValueLength(a.Value, v, b.args, b.limit); err != nil {
			return nil, err
		}
		u.values[i] = v
	}
	u.order = make([]int, len(u.positions))
	for i := range u.order {
		u.order[i] = i
	}
	slices.SortFunc(u.order, func(a, b int) int { return cmp.Compare(u.positions[a], u.positions[b]) })
	return u, nil
}

// evalConstants computes each expression of SET without a column and without a call of randomblob,
// once, in the order of the text: the first error, also SQLite's `string or blob too big` for a text
// longer than the length limit. An expression with a call of randomblob is computed for each row, as
// one with a column is.
func (u *update) evalConstants() error {
	for i, bound := range u.computed {
		if bound == nil {
			continue
		}
		// With the planted bug randomOnce, a call of randomblob without a column is computed here too.
		if e := u.exprs[i].(*Arithmetic).Expression; e.HasColumn() || e.Random() && !u.bugs.randomOnce || u.bugs.timePerRow {
			// Also every expression with the planted bug timePerRow.
			continue
		}
		v, err := bound.Eval(nil)
		if err != nil {
			return fromExpr(err)
		}
		u.values[i] = v.Proto()
	}
	return nil
}

// bind the values of the assignments set, whose columns are at the positions of the update in a table
// whose columns are of, that are expressions, in the order of the text: a column alone, as in `set a
// = b`, is copied from the row, and every other expression is checked and bound to the arguments args
// under the length limit, as [bindExpression] says.
func (u *update) bind(of map[string]int, set []Assignment, args []*s4qlpb.Value, limit int, env expr.Env, k *keptRun) error {
	for i, a := range set {
		arithmetic, ok := a.Value.(*Arithmetic)
		if !ok {
			continue
		}
		if e := arithmetic.Expression; e.Kind == stmt.ExprColumn {
			position, ok := of[e.Column.Fold()]
			if !ok {
				return internalError("an assignment of the column %v, which the table does not have", e.Column.Value)
			}
			u.copied[i] = position
			continue
		}
		bound, err := k.bindExpression(u.table, of, arithmetic.Expression, args, limit, env)
		if err != nil {
			return err
		}
		u.computed[i] = bound
	}
	if u.bugs.timePerRow {
		u.rebind = func(i int) (err error) {
			env.Now = u.wall
			u.computed[i], err = bindExpression(u.table, of, u.exprs[i].(*Arithmetic).Expression, args, limit, env)
			return err
		}
	}
	return nil
}

// buildCreateIndex is the sink of the plan p of a CREATE INDEX, in the transaction of w. It fails with
// SQLite's errors in SQLite's order: for a table that does not exist, with the name of the schema
// before the name of the table; for a table that has the name of the index, which a table and an
// index share; for an index that has it, on any table; for the first column, in the order of the
// text, that the table does not have; and for an index that SQLite cannot write into its schema
// under limit, as [indexTooBig] says. Then it fails with "not supported" for an index of more than
// [core.MaxIndexColumns] columns, which is what the storage holds where SQLite takes 2,000, at the
// first column beyond them. With IF NOT EXISTS and an index of the name, the sink is [nothing], after
// the errors of the table, as SQLite does nothing there, so none of the later errors and refusals is
// given. The run of the sink of a unique index fails for a table with two rows of the same values. The
// bugs b are those planted in it.
func buildCreateIndex(ctx context.Context, w writer, p *CreateIndex, limit int, b bugs) (sink, error) {
	t, err := w.table(ctx, p.Table.Value)
	if err != nil {
		return nil, err
	}
	if t == nil {
		return nil, noSuchTable("main." + p.Table.Value)
	}
	named, err := w.table(ctx, p.Index.Value)
	if err != nil {
		return nil, err
	}
	if named != nil {
		return nil, tableNamed(p.Index.Value)
	}
	existing, err := w.index(ctx, p.Index.Value)
	if err != nil {
		return nil, err
	}
	switch {
	case existing != nil && p.IfNotExists:
		// SQLite stops at the index of the name, on any table, before it reads the columns of the
		// statement.
		return nothing{}, nil
	case existing != nil:
		return nil, indexExists(p.Index.Value)
	}
	var names []string
	for _, c := range t.GetColumns() {
		names = append(names, c.GetName())
	}
	of := positionsOf(names)
	ci := s4qlpb.CreateIndex_builder{Index: new(p.Index.Value), Table: new(t.GetTable())}
	if p.Unique && !b.uniquePlain {
		// Only when it is true, as the storage gives the index back. The planted bug uniquePlain makes a
		// plain index.
		ci.Unique = new(true)
	}
	held := make([]bool, len(names))
	for _, c := range p.Columns {
		position, ok := of[c.Name.Fold()]
		if !ok {
			return nil, noSuchResultColumn(c.Name)
		}
		if held[position] {
			return nil, internalError("an index that names the column %v twice", names[position])
		}
		held[position] = true
		column := s4qlpb.IndexColumn_builder{Column: new(uint32(position))}
		if c.Descending {
			// Only when it is true, as the storage gives the index back.
			column.Descending = new(true)
		}
		ci.Columns = append(ci.Columns, column.Build())
	}
	if indexTooBig(p.Index.Value, t.GetTable(), p.SQL, limit) {
		return nil, tooBig()
	}
	if len(p.Columns) > core.MaxIndexColumns {
		return nil, &stmt.NotSupportedError{What: fmt.Sprint("index of more than ", core.MaxIndexColumns, " columns"), Offset: p.Columns[core.MaxIndexColumns].Name.Offset}
	}
	return &createIndex{w: w, ci: ci.Build()}, nil
}

// buildDropIndex is the sink of the plan p of a DROP INDEX, in the transaction of w. It fails with
// SQLite's error for no index of the name, also when a table has the name, or, with IF EXISTS, is
// [nothing] there. For the index of the primary key or of a constraint of uniqueness it fails with
// SQLite's error in both cases.
func buildDropIndex(ctx context.Context, w writer, p *DropIndex) (sink, error) {
	ix, err := w.index(ctx, p.Index.Value)
	if err != nil {
		return nil, err
	}
	if ix == nil {
		constraint, err := constraintIndex(ctx, w, p.Index.Value)
		if err != nil {
			return nil, err
		}
		if constraint {
			return nil, constraintIndexDropped()
		}
	}
	switch {
	case ix == nil && p.IfExists:
		// Also where a table has the name.
		return nothing{}, nil
	case ix == nil:
		return nil, noSuchIndex(p.Index.Value)
	}
	if err := indexReferenced(ctx, w, ix, p.Index); err != nil {
		return nil, err
	}
	return &dropIndex{w: w, name: ix.GetIndex()}, nil
}

// storedColumn is the column c as the storage holds it.
func storedColumn(c ColumnDef, b bugs, limit int, env expr.Env) (*s4qlpb.Column, error) {
	column := s4qlpb.Column_builder{Name: new(c.Name.Value), Type: new(c.Type)}
	if c.Nullable {
		// Only when it is true, as the storage gives the table back.
		column.Nullable = new(true)
	}
	switch d := c.Default.(type) {
	case nil:
	case *Arithmetic:
		// The expression of the DEFAULT, which the pass gives only of the type of its column,
		// as the tree that the commit format holds for it.
		e := d.Expression
		if b.timeDefaultFrozen {
			// The planted bug.
			var err error
			if e, err = frozenTime(e, limit, env); err != nil {
				return nil, err
			}
		}
		tree, err := storedDefault(e)
		if err != nil {
			return nil, err
		}
		column.Default = tree
	default:
		// The literal of the DEFAULT, which the pass gives only of the type of its column, or
		// NULL.
		v, err := eval(c.Default, nil)
		if err != nil {
			return nil, err
		}
		column.Default = s4qlpb.Expression_builder{Literal: v}.Build()
	}
	return column.Build(), nil
}

// buildAddColumn is the sink of the plan p of an ALTER TABLE ADD COLUMN, in the transaction of w. It
// fails with SQLite's errors in SQLite's order: for a table that does not exist, and for the column
// beside those that the table has, as [stmt.AddColumn.ColumnError] gives it, and then as [columnTooBig]
// says. The errors of the rows of the table come when the sink runs, as SQLite gives them when it steps
// the statement.
func buildAddColumn(ctx context.Context, w writer, p *AddColumn, b bugs, limit int, env expr.Env) (sink, error) {
	t, err := w.table(ctx, p.Table.Value)
	if err != nil {
		return nil, err
	}
	if t == nil {
		return nil, noSuchTable(p.Table.Value)
	}
	var names []string
	for _, c := range t.GetColumns() {
		names = append(names, c.GetName())
	}
	s := &stmt.AddColumn{Table: p.Table, Column: stmt.Column{Name: p.Column.Name, PrimaryKey: p.PrimaryKey, Default: notConstant(p.Column)}, ForeignKeys: p.ForeignKeys}
	if err := s.ColumnError(t.GetTable(), names); err != nil {
		return nil, err
	}
	column, err := storedColumn(p.Column, b, limit, env)
	if err != nil {
		return nil, err
	}
	if err := columnTooBig(t.GetTable(), p.Column.Name.Value, p.SQL, limit); err != nil {
		return nil, err
	}
	with := proto.CloneOf(t)
	with.SetColumns(append(with.GetColumns(), column))
	keys, err := foreignKeys(ctx, w, with, p.ForeignKeys)
	if err != nil {
		return nil, err
	}
	for _, k := range keys {
		// The storage takes the key of an added column without the position that the column gets.
		k.SetColumns(nil)
	}
	if b.addedNullable {
		// The planted bug.
		column.SetNullable(true)
	}
	if b.addedDefaultLost {
		// The planted bug.
		column.ClearDefault()
	}
	return &addColumn{w: w, table: t.GetTable(), column: column, keys: keys, withRows: p.WithRows}, nil
}

// buildRenameColumn is the sink of the plan p of an ALTER TABLE RENAME COLUMN, in the transaction of w. It
// fails with SQLite's errors in SQLite's order: for a table that does not exist, and for a column that it
// does not have. The error of a new name that another column has comes when the sink runs, as SQLite gives
// it when it steps the statement.
func buildRenameColumn(ctx context.Context, w writer, p *RenameColumn, limit int) (sink, error) {
	t, err := w.table(ctx, p.Table.Value)
	if err != nil {
		return nil, err
	}
	if t == nil {
		return nil, noSuchTable(p.Table.Value)
	}
	var names []string
	for _, c := range t.GetColumns() {
		names = append(names, c.GetName())
	}
	s := &stmt.RenameColumn{Table: p.Table, Column: p.Column, New: p.New}
	if err := s.ColumnError(names); err != nil {
		return nil, err
	}
	if err := renameTooBig("column", t.GetTable(), p.New.Value, limit); err != nil {
		return nil, err
	}
	r := &renameColumn{w: w, table: t.GetTable(), position: positionsOf(names)[p.Column.Fold()], to: p.New.Value}
	if err := s.NameError(t.GetTable(), names); err != nil {
		r.taken = err
	}
	return r, nil
}

// buildRenameTable is the sink of the plan p of an ALTER TABLE RENAME TO, in the transaction of w. It fails
// with SQLite's errors in SQLite's order: for a table that does not exist, and for a new name that a table,
// the renamed one too, or an index has. A name that [renameTooBig] refuses is refused before the
// second, also where it is taken.
func buildRenameTable(ctx context.Context, w writer, p *RenameTable, limit int) (sink, error) {
	t, err := w.table(ctx, p.Table.Value)
	if err != nil {
		return nil, err
	}
	if t == nil {
		return nil, noSuchTable(p.Table.Value)
	}
	if err := renameTooBig("table", t.GetTable(), p.New.Value, limit); err != nil {
		return nil, err
	}
	named, err := w.table(ctx, p.New.Value)
	if err != nil {
		return nil, err
	}
	ix, err := w.index(ctx, p.New.Value)
	if err != nil {
		return nil, err
	}
	if named != nil || ix != nil {
		return nil, (&stmt.RenameTable{Table: p.Table, New: p.New}).TakenError()
	}
	return &renameTable{w: w, table: t.GetTable(), to: p.New.Value}, nil
}

// columnsError of the plan p of a table that does not exist: SQLite's error for a column named twice,
// for more columns than SQLite allows, for a default that is not constant, or for a constraint of a
// column that the table does not have, as [stmt.CreateTable.ColumnsError] gives it, or nil.
func columnsError(p *CreateTable) error {
	s := &stmt.CreateTable{Table: p.Table, PrimaryKey: p.Key, Unique: p.Unique, ForeignKeys: p.ForeignKeys}
	for _, c := range p.Columns {
		s.Columns = append(s.Columns, stmt.Column{Name: c.Name, Default: notConstant(c)})
	}
	if err := s.ColumnsError(); err != nil {
		return err
	}
	return nil
}

// notConstant is the default of the column c as far as the errors of the columns need it.
func notConstant(c ColumnDef) stmt.Default {
	return stmt.Default{NotConstant: c.NotConstant, Span: stmt.Span{Start: c.DefaultStart}}
}

// positionsOf the columns of the names, by the fold of each name, as SQLite compares names: the
// position of the first column of each fold.
func positionsOf(names []string) map[string]int {
	positions := make(map[string]int, len(names))
	for i, name := range names {
		if _, ok := positions[fold(name)]; !ok {
			positions[fold(name)] = i
		}
	}
	return positions
}

// fold the ASCII letters of a name to lower case, as [stmt.Name.Fold] does.
func fold(name string) string {
	return stmt.Name{Value: name}.Fold()
}
