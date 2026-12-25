package engine

import (
	"context"
	"iter"
	"math"
	"slices"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// returning holds the rows that an insert, an update, or a delete with RETURNING gives: for each row
// that the statement inserts, updates, or deletes, the values of the result columns of its RETURNING,
// over the values that the table stores for it. Its sink adds each row once it has written it, so a
// row is held only for a change that succeeded, and the statement drops them all if it fails. The
// spool shares the budget of the statement and its subqueries.
//
// SQLite runs RETURNING as a trigger after each row. So the expressions of a row are computed in the
// order of the text once the row is written and before the next one is, and an error of one comes
// before any error of a later row. It fails the statement, of which nothing stays then, and no row is
// given. The parts of [returning.eachEarly] are computed before the statement writes a row.
type returning struct {
	// table whose rows the statement changes, for the columns of the rows that it gives. Where a
	// column of RETURNING names its table, its columns have the names of [build.scope].
	table *s4qlpb.CreateTable
	// positions of the columns of RETURNING in the table, in their order, each as often as the clause
	// names it.
	positions []int
	// list holds the result columns where they are more than that, or is nil.
	list *resultList
	// first holds the parts of the list that are computed before the first row, in the order of the text.
	first []*expr.Bound
	// dropped reports whether no one takes the rows, so that they are computed and not held.
	dropped bool
	// report supplies the spool factory and statement budget. An engine
	// without the factory keeps its rows in rows, without a limit.
	report *report
	spool  *core.ReadSpool
	rows   [][]*s4qlpb.Value

	// planted are the planted bugs of a RETURNING that computes values; was is the row before an update, and
	// gone is set for a delete; drawn holds the values of returningDrawsOnce, and late the error of
	// returningErrorLate.
	planted returningBugs
	was     []*s4qlpb.Value
	gone    bool
	drawn   map[int]*s4qlpb.Value
	late    error
	// swaps is set by the planted bugs that swap the first two rows, of which held is the first until the second is
	// there and second is set from then on, and forward by the one that gives the rows forward.
	swaps, second, forward bool
	held                   []*s4qlpb.Value
}

// plant sets what the bugs b do to the rows of the RETURNING of the plan p.
func (r *returning) plant(b orderedBugs, p Plan) {
	r.swaps, r.forward = b.swaps(p), b.returningForward
}

// defaultReturningMemory is the number of bytes that the rows of a RETURNING take in Go before they
// move to a temporary database, as [core.ReadSpool.Bytes] counts them. It is smaller than
// [defaultSortBuffer] because the rows stay until they are read or closed, however long that takes.
const defaultReturningMemory = 64 << 10

// buildReturning is the [returning] of a statement with the RETURNING r on the table t, which SQLite
// resolves once it has resolved every other name of the statement: `too many columns in result set`
// above [maxResultColumns] of them, each * counting as the columns of the table; then `no such column`
// for the first, in the order of the text, that the table does not have, as for a select list; then
// `string or blob too big` for a name longer than the length limit; and then `misuse of aggregate` for
// the first aggregate. It gives nil for a statement without RETURNING.
func buildReturning(ctx context.Context, b build, t *s4qlpb.CreateTable, r *Returning) (*returning, error) {
	if r == nil {
		return nil, nil
	}
	p := &Project{Star: r.Star, Columns: r.Columns, Results: r.Results}
	if err := tooManyResults(p, len(t.GetColumns())); err != nil {
		return nil, err
	}
	if r.Results != nil {
		return b.returnedList(ctx, t, p, r.Qualified)
	}
	ret := &returning{table: t}
	columns := t.GetColumns()
	switch {
	case r.Star && b.bugs.starKeyFirst:
		// The planted bug: the key first, and then the other columns in the order of the table.
		key := primaryKey(t)
		ret.positions = append(ret.positions, key...)
		for i := range columns {
			if !slices.Contains(key, i) {
				ret.positions = append(ret.positions, i)
			}
		}
	case r.Star:
		for i := range columns {
			ret.positions = append(ret.positions, i)
		}
	case len(r.Columns) == 0:
		return nil, internalError("a RETURNING of no columns")
	default:
		if r.Qualified {
			if err := b.qualify(ctx, ret); err != nil {
				return nil, err
			}
		}
		of := columnPositions(ret.table)
		for _, name := range r.Columns {
			position, ok := of[name.Fold()]
			if !ok {
				return nil, missingColumn(of, name)
			}
			ret.positions = append(ret.positions, position)
		}
	}
	return ret, nil
}

// qualify the columns of the table of ret, so that a name finds one with the name of the table before
// it too, as [build.scope] says.
func (b build) qualify(ctx context.Context, ret *returning) error {
	s := &scan{r: b.r, table: ret.table}
	if err := b.scope(ctx, &Scan{Qualified: true}, s); err != nil {
		return err
	}
	ret.table = s.table
	return nil
}

// returnedList is the [returning] of the list of p, [Project.Results], as [buildReturning] says.
func (b build) returnedList(ctx context.Context, t *s4qlpb.CreateTable, p *Project, qualified bool) (*returning, error) {
	ret := &returning{table: t, planted: b.bugs.returningBugs}
	if ret.planted != (returningBugs{}) {
		p.Results = ret.planted.plantResults(p.Results)
	}
	if qualified {
		if err := b.qualify(ctx, ret); err != nil {
			return nil, err
		}
	}
	// No name of the list is one of a subquery of the WHERE.
	b.agg, b.subs, b.returning = nil, nil, true
	var err error
	if ret.list, err = newResultList(ctx, b, p, ret.table, nil); err != nil {
		return nil, err
	}
	if err := ret.list.columnLengths(b.limit); err != nil {
		return nil, err
	}
	// SQLite resolves the list a second time, for the trigger, in which no aggregate may stand.
	found := &resolver{lookup: func(stmt.Name, bool) error { return nil }}
	for _, it := range ret.list.items {
		if it.arithmetic == nil {
			continue
		}
		if err := found.all(it.arithmetic.Expression); err != nil {
			return nil, err
		}
	}
	return ret, nil
}

// lengths checks the literals and the arguments of the list, with those of the build b: SQLite's `string
// or blob too big` for one longer than the length limit, which comes before every refusal of a type in
// the statement. It does nothing on a nil returning.
func (r *returning) lengths(b build) error {
	if r == nil || r.list == nil {
		return nil
	}
	return r.list.valueLengths(b)
}

// bind the expressions of the list with the arguments of the build b, after [returning.lengths]: "not
// supported" for a type that its place does not take, as in a select list. It computes nothing. It does
// nothing on a nil returning. writes reports whether the statement writes the rows, as an insert and an update
// do, and does not delete them.
func (r *returning) bind(b build, writes bool) error {
	if r == nil || r.list == nil {
		return nil
	}
	if r.planted.returningClock {
		b.env.Now = b.how.e.host.Wall
	}
	if err := r.list.bind(b, r.table); err != nil {
		return err
	}
	for _, it := range r.list.items {
		if it.arithmetic == nil {
			continue
		}
		if writes && !r.planted.returningWholeReal {
			if err := wholeReal(r.table, it.arithmetic.Expression); err != nil {
				return err
			}
		}
		if err := r.eachEarly(it.arithmetic.Expression, func(e stmt.Expression) error {
			bound, err := bindExpression(r.table, e, b.args, b.limit, b.env)
			r.first = append(r.first, bound)
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

// wholeReal refuses the value e of a RETURNING of an insert or an update of the table t that is that of a
// column of type REAL, as a CASE or a function that gives one of its arguments chose it. There SQLite gives a
// whole number of up to 48 bits as an integer: `returning r` gives 3.0, and `returning coalesce(r, 0.5)` gives
// 3. A delete gives a real for both, and so does arithmetic.
func wholeReal(t *s4qlpb.CreateTable, e stmt.Expression) error {
	if !e.Chooses() {
		return nil
	}
	for _, i := range e.Choices() {
		o := e.Operands[i]
		if o.Kind != stmt.ExprColumn {
			if err := wholeReal(t, o); err != nil {
				return err
			}
			continue
		}
		position, ok := columnPositions(t)[o.Column.Fold()]
		if !ok {
			return internalError("an expression of the column %v, which the table %v does not have", o.Column.Value, t.GetTable())
		}
		if t.GetColumns()[position].GetType() == s4qlpb.Type_TYPE_REAL {
			return &stmt.NotSupportedError{What: "REAL column as a value of CASE or of a function in RETURNING, where SQLite gives a whole number as an integer; write r + 0.0 for a column r, which gives a real", Offset: o.Span.Start}
		}
	}
	return nil
}

// eachEarly calls bind for the parts of e that SQLite computes before the first row, in the order of the
// text, until it fails: the largest operators without a column and without a call. SQLite computes a constant
// with a call whole, when it reaches the first row, and what is inside it too. The same holds for what is
// left of an IN with a column, unless its list is one constant, which SQLite reads as an equality, and for
// the elements of its list where they are more than two and none has a column or a call of randomblob: SQLite
// puts those in a table with the first row, once it has the parts inside them. Of a CASE, a function that
// gives one of its arguments, and conditions joined by AND, only the operands that are computed for every row
// have such parts, as [stmt.Expression.Always] says, and the conditions joined by AND are none themselves.
func (r *returning) eachEarly(e stmt.Expression, bind func(stmt.Expression) error) error {
	if calls := r.planted.calls(e); !e.PerRow() && e.Kind != stmt.ExprAnd && (!calls || !r.planted.returningPartEarly) {
		if len(e.Operands) == 0 || calls {
			return nil
		}
		return bind(e)
	}
	operands, table := e.Operands[:e.Always()], false
	if e.Kind == stmt.ExprIn && (len(operands) > 2 || operands[1].PerRow()) {
		operands = operands[1:]
		table = len(operands) > 2 && !slices.ContainsFunc(operands, stmt.Expression.PerRow)
	}
	for _, o := range operands {
		inside := []stmt.Expression{o}
		for table && o.Function.Cast() != 0 {
			// SQLite computes what is in a CAST where it computes the CAST.
			o = o.Operands[0]
		}
		switch {
		case table && o.Kind == stmt.ExprCall:
			continue
		case table:
			inside = o.Operands
		}
		for _, o := range inside {
			if err := r.eachEarly(o, bind); err != nil {
				return err
			}
		}
	}
	return nil
}

// before computes the parts of [returning.eachEarly], once, before the statement writes its first row and
// whether it finds one or not. It comes after the defaults of the first row of an insert, the parts of DO
// UPDATE, and the constants of SET and of WHERE. The first error fails the statement. It does nothing on a
// nil returning.
func (r *returning) before() error {
	if r == nil || r.planted.returningConstantLate {
		return nil
	}
	for _, e := range r.first {
		if _, err := e.Eval(nil); err != nil {
			return fromExpr(err)
		}
	}
	return nil
}

// early reports whether [returning.before] computes anything.
func (r *returning) early() bool {
	return r != nil && len(r.first) > 0
}

// computes reports whether the rows have a value that is computed, which can fail.
func (r *returning) computes() bool {
	return r.list != nil && slices.ContainsFunc(r.list.items, func(it resultItem) bool { return it.bound != nil })
}

// add the row, which the statement has written into its table or deleted from it, with a value for
// each column of the table, to the rows that it gives, and compute what the list has of it, in the
// order of the text. A real that is -0.0 is read as 0.0, which is what the table stores for it. It does
// nothing on a nil returning, of a statement without RETURNING.
func (r *returning) add(ctx context.Context, row []*s4qlpb.Value) error {
	if r == nil {
		return nil
	}
	var out []*s4qlpb.Value
	if r.list == nil {
		out = make([]*s4qlpb.Value, len(r.positions))
		for i, position := range r.positions {
			out[i] = stored(row[position])
		}
	} else {
		written := make([]*s4qlpb.Value, len(row))
		for i, v := range row {
			written[i] = stored(v)
		}
		out = make([]*s4qlpb.Value, len(r.list.items))
		for i, it := range r.list.items {
			var err error
			if r.planted != (returningBugs{}) {
				out[i], err = r.plantItem(i, it, written)
			} else {
				out[i], err = r.list.valueOf(it, written)
			}
			if err == errLeftOut {
				return nil
			}
			if err != nil {
				return err
			}
		}
	}
	if r.dropped {
		return nil
	}
	if r.swaps && !r.second {
		if r.held == nil {
			r.held = out
			return nil
		}
		// The planted bug: the second row before the first.
		r.second = true
		if err := r.keep(ctx, out); err != nil {
			return err
		}
		out = r.held
	}
	return r.keep(ctx, out)
}

// keep the row out of the result columns until the statement has ended.
func (r *returning) keep(ctx context.Context, out []*s4qlpb.Value) error {
	if r.report == nil || r.report.e.newReturning == nil {
		r.rows = append(r.rows, out)
		return nil
	}
	if r.spool == nil {
		s, err := r.report.e.newReturning(&r.report.spool, r.report.e.returningMemory)
		if err != nil {
			return err
		}
		r.spool = s
	}
	return r.spool.Put(ctx, nil, out)
}

// stored is what a table stores for the value v: 0.0 for -0.0, and v for any other.
func stored(v *s4qlpb.Value) *s4qlpb.Value {
	if f := v.GetReal(); v.HasReal() && f == 0 && math.Signbit(f) {
		return s4qlpb.Value_builder{Real: new(0.0)}.Build()
	}
	return v
}

// discard closes the spool on failure, including a failed commit or a
// panic. On success [newReturned] takes ownership.
func (r *returning) discard(ctx context.Context) {
	if r.spool != nil {
		_ = r.spool.Close(ctx)
	}
}

func (r *returning) seal(ctx context.Context, backward bool) error {
	if r != nil && r.late != nil {
		return r.late
	}
	if r != nil && r.held != nil && !r.second {
		if err := r.keep(ctx, r.held); err != nil {
			return err
		}
	}
	if r == nil || r.spool == nil {
		return nil
	}
	return r.spool.SealReturning(ctx, backward && !r.forward)
}

// columns of the rows, as a select of the same result columns gives them: for a column of the table
// its name as the table stores it and its declared type.
func (r *returning) columns() []Column {
	if r.list != nil {
		return r.list.columns
	}
	all := tableColumns(r.table)
	cs := make([]Column, len(r.positions))
	for i, position := range r.positions {
		cs[i] = all[position]
	}
	return cs
}

// returnsOf the sink s: the rows of its RETURNING, or nil for a statement without one.
func returnsOf(s sink) *returning {
	switch s := s.(type) {
	case *insert:
		return s.ret
	case *upsert:
		return s.ret
	case *update:
		return s.ret
	case *remove:
		return s.ret
	}
	return nil
}

// dropReturns of the sink s, whose rows of RETURNING no one takes, as for [Conn.Exec]: it holds none
// of them. The names of its RETURNING are resolved all the same, when the sink is built. A RETURNING that
// computes a value computes it for each row, so the statement fails as through [Conn.Query], and without
// one a delete reads no row again to give its values.
func dropReturns(s sink) {
	if r := returnsOf(s); r != nil && r.computes() && !r.planted.returningExecBlind {
		r.dropped = true
		return
	}
	switch s := s.(type) {
	case *insert:
		s.ret = nil
	case *upsert:
		s.ret = nil
	case *update:
		s.ret = nil
	case *remove:
		s.ret = nil
	}
}

// returned owns the completed statement's private spool until the rows end.
type returned struct {
	// tx is the explicit transaction, if any, and db its database. Both can
	// end under the open rows, by the loss of the lease or by a stop.
	tx       writeTx
	db       database
	data     [][]*s4qlpb.Value
	spool    *core.ReadSpool
	cols     []Column
	backward bool
	dropLast bool
}

func newReturned(r *returning, how reading) *returned {
	out := &returned{spool: r.spool, data: r.rows, cols: r.columns(), backward: how.backward, dropLast: how.bugs.dropLast}
	r.spool = nil
	if out.backward && !r.forward {
		slices.Reverse(out.data)
	}
	return out
}

func (r *returned) end(ctx context.Context) error {
	r.data = nil
	if r.spool != nil {
		return r.spool.Close(ctx)
	}
	return nil
}

func (r *returned) columns() []Column {
	return r.cols
}

// scanned is nil: the rows read no table.
func (r *returned) scanned() *scan {
	return nil
}

// ended is the error of the end of the explicit transaction of the rows by a stop of the instance or
// else by the loss of its lease. The rows of a statement of its own belong to a commit, which
// neither takes back.
func (r *returned) ended() error {
	if r.tx == nil {
		return nil
	}
	return first(r.db.stopped(), r.tx.lost())
}

// rows remain readable when the statement's context ends. The statement
// has already run, and the scan needs no access to the cache. Before each
// row, and after the last, they end with the error of [returned.ended].
func (r *returned) rows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	return func(yield func([]*s4qlpb.Value, error) bool) {
		n := int64(len(r.data))
		if r.spool != nil {
			n = r.spool.Rows()
		}
		for i := int64(0); ; i++ {
			if err := r.ended(); err != nil {
				yield(nil, err)
				return
			}
			if i == n {
				return
			}
			var row []*s4qlpb.Value
			if r.spool != nil {
				var err error
				row, err = r.spool.Next(ctx)
				if err != nil {
					yield(nil, err)
					return
				}
			} else {
				row = r.data[i]
			}
			// The planted bug omits the last row in change order.
			if r.dropLast && n > 1 && (r.backward && i == 0 || !r.backward && i == n-1) {
				continue
			}
			if !yield(row, nil) {
				return
			}
		}
	}
}
