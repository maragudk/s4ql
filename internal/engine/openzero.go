package engine

import (
	"context"
	"fmt"
	"iter"
	"math"
	"slices"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// An expression can give -0.0, which no column holds. Where 0.0 and -0.0 meet, the order in which the rows are read
// would decide which of the two shows, and that order is no part of a result:
//
//   - in the key of a group, of a DISTINCT, and of a UNION, and in a min or max whose least or greatest values are both;
//   - in rows that tie in the ORDER BY of the statement, whose order shows, or in that of a LIMIT that takes some of them;
//   - in rows that tie in the window of a row_number, which gives each its number.
//
// The value is an [expr.OpenZero] from there on, which counts as 0.0. A statement that gives one, or writes one into a
// column, fails, as [openZeroError] says, and one that only counts it, compares it, or adds to it runs.

// openZeroError is the error of a statement that shows an [expr.OpenZero]: "s4ql: 0.0 or -0.0 by the order of the rows in
// the result column 2", or, of a write, "... in the REAL column t.r". It matches [ErrOpenZero] and [expr.ErrEvaluation] with
// [errors.Is]. SQLite gives one of the two.
type openZeroError struct {
	// table and column of a write, or the number of the result column, from 1.
	table, column string
	result        int
}

func (e *openZeroError) Error() string {
	if e.result > 0 {
		return fmt.Sprintf("%v in the result column %v", ErrOpenZero, e.result)
	}
	return fmt.Sprintf("%v in the REAL column %v.%v", ErrOpenZero, e.table, e.column)
}

// Is reports whether target is [ErrOpenZero] or [expr.ErrEvaluation].
func (e *openZeroError) Is(target error) bool {
	return target == ErrOpenZero || target == expr.ErrEvaluation
}

// checkOpenZero of a row that a statement gives: the error of its first open zero.
func checkOpenZero(row []*s4qlpb.Value) error {
	if i := slices.IndexFunc(row, expr.IsOpenZero); i >= 0 {
		return &openZeroError{result: i + 1}
	}
	return nil
}

// isZero reports whether v is a real 0.0, -0.0, or open zero.
func isZero(v *s4qlpb.Value) bool {
	return v.HasReal() && v.GetReal() == 0
}

// oneZero reports whether the zeros a and b are the same.
func oneZero(a, b *s4qlpb.Value) bool {
	if expr.IsOpenZero(a) || expr.IsOpenZero(b) {
		x, _ := expr.ValueOf(a)
		y, _ := expr.ValueOf(b)
		return x == y
	}
	return math.Signbit(a.GetReal()) == math.Signbit(b.GetReal())
}

// meet gives the value that stands for a and b, which are equal: a, or an open zero for two zeros that differ. planted is
// whether a planted bug takes the first.
func (z zeroBugs) meet(a, b *s4qlpb.Value, planted bool) *s4qlpb.Value {
	if planted || !isZero(a) || !isZero(b) || oneZero(a, b) {
		return a
	}
	return expr.OpenZero()
}

// meetRow puts what [zeroBugs.meet] gives for the values of the row and of the equal row by into the row, up to the length
// of by, and reports whether that changes one.
func (z zeroBugs) meetRow(row, by []*s4qlpb.Value, planted bool) bool {
	changed := false
	for i := range by {
		if v := z.meet(row[i], by[i], planted); v != row[i] {
			row[i], changed = v, true
		}
	}
	return changed
}

// openTies are the rows of a source that is sorted by keys, with an open zero in place of each of the values in which rows that tie
// have 0.0 and -0.0. Rows that tie differ in nothing else that shows, by the rules of [build.sequence].
//
// It holds the rows that tie until the last of them, where the first has a zero there. With a limit it reads on to that
// row, so it gives no more than n rows. A sort that keeps the first n rows gives no others, and tells it of those that it
// leaves out ([openTies.bound], [openTies.leave]), whose zeros count where they tie with the last that it keeps.
type openTies struct {
	source
	// keys are the positions of the terms of the sort in the rows.
	keys    []int
	values  []tieValue
	list    *resultList
	limited bool
	n       int64
	how     reading
	// given are the columns of the rows that it gives, or 0 for all of them.
	given int
	// last is the last row that the sort holds, once it holds as many as it keeps, or nil until it is asked for. beyond are the
	// rows that it left out and that tie with the last of them.
	last   []*s4qlpb.Value
	beyond *tie
}

// bound tells the ties of the spool s of the sort, which keeps n rows, before [core.ReadSpool.Candidate] for a row with the values
// key of the terms, and reports whether the row ties with the last one of a full spool. evicted takes that one where the
// candidate gets its place.
func (o *openTies) bound(ctx context.Context, s *core.ReadSpool, n int64, key []*s4qlpb.Value) (bool, error) {
	if s.Rows() < n {
		return false, nil
	}
	if o.last == nil {
		var err error
		if o.last, err = s.Last(ctx); err != nil {
			return false, err
		}
	}
	for i, position := range o.keys {
		if c, err := compareKey(o.last[position], key[i]); err != nil || c != 0 {
			return false, err
		}
	}
	return true, nil
}

// evicted tells the ties that the last row of [openTies.bound], if there is one, left the spool.
func (o *openTies) evicted() error {
	last := o.last
	if last == nil {
		return nil
	}
	o.last = nil
	return o.leave(last)
}

// leave out the row, which ties with the last row of the spool or is it. The last rows go down in the order, so the rows
// that were left out before and do not tie with this one tie with none that the spool gives.
func (o *openTies) leave(row []*s4qlpb.Value) error {
	if o.beyond == nil {
		o.beyond = &tie{o: o}
	}
	same, err := o.beyond.has(row)
	if err != nil {
		return err
	}
	if !same {
		// Most of these rows tie with none that the spool gives in the end.
		o.beyond.first, o.beyond.alone = nil, row
		return nil
	}
	o.beyond.compute()
	if o.beyond.first != nil {
		// An error of a row that is left out is none of the statement.
		if values, _, err := o.shown(row); err == nil {
			o.beyond.meet(values)
		}
	}
	return nil
}

// tieValue is a value that the rows show: the one at the position or, below 0, that of the item, which the rows do not have.
type tieValue struct {
	position int
	item     *resultItem
	// computed is the expression of the value, or nil where it is that of a column, an aggregate, or a subquery that runs for each row.
	computed *stmt.Expression
}

func (o *openTies) rows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	return passRows(ctx, o)
}

func (o *openTies) below() source { return o.source }

func (o *openTies) pass(ctx context.Context) (passing, error) {
	usage := o.how.usage
	if usage == nil {
		usage = &core.SpoolUsage{}
	}
	o.last, o.beyond = nil, nil
	return &tie{o: o, ctx: ctx, usage: usage.Repeated()}, nil
}

// shown gives the values of the row, and the row with those that it computes after it, which serve [resultList.valueOf].
func (o *openTies) shown(row []*s4qlpb.Value) (values, with []*s4qlpb.Value, err error) {
	with = slices.Clip(row)
	for _, v := range o.values {
		if v.position >= 0 {
			values = append(values, row[v.position])
			continue
		}
		computed, err := o.list.valueOf(*v.item, row)
		if err != nil {
			return nil, nil, err
		}
		v.item.tied = len(with)
		values, with = append(values, computed), append(with, computed)
	}
	return values, with, nil
}

// tie is the work of an [openTies]: it holds a run of rows that tie.
type tie struct {
	o   *openTies
	ctx context.Context
	// last is the last row.
	last []*s4qlpb.Value
	// values are those of the first row, and open tells which are zeros that differ in a later one.
	values []*s4qlpb.Value
	open   []bool
	// alike has one number for the values that are the same zero in each row, and so have one sign in the end too.
	alike []int
	// first and held are the rows that the limit takes, and rows is their number. first is nil where no row is held.
	first []*s4qlpb.Value
	// alone is the first row of a tie that [openTies.leave] left out, until [tie.compute] starts the tie with it.
	alone []*s4qlpb.Value
	held  *core.ReadSpool
	rows  int64
	// over is whether the last row has begun the next tie, and the rows that are held are being given.
	over  bool
	given int64
	// usage is that of held, which gives its bytes back at the end of each tie.
	usage *core.SpoolUsage
}

func (t *tie) row(row []*s4qlpb.Value) ([]*s4qlpb.Value, verdict, error) {
	if !t.over {
		same, err := t.has(row)
		switch {
		case err != nil:
			return nil, goOn, err
		case same && t.first != nil:
			return nil, goOn, t.add(t.ctx, row)
		case same:
			// The rows of the tie are the same.
			return t.give(row, goOn)
		}
		t.over = true
	}
	held, err := t.flush(t.ctx)
	if err != nil {
		return nil, goOn, err
	}
	if held != nil {
		return t.give(held, again)
	}
	t.over = false
	if row = t.start(row); t.first != nil {
		return nil, goOn, nil
	}
	return t.give(row, goOn)
}

func (t *tie) end(err error) ([]*s4qlpb.Value, verdict, error) {
	if !t.enough() {
		held, failed := t.flush(t.ctx)
		if failed != nil {
			return nil, goOn, failed
		}
		if held != nil {
			out, _, _ := t.give(held, again)
			return out, again, nil
		}
	}
	return nil, goOn, err
}

// give the row, after which the work goes on as then says, unless the limit has its rows.
func (t *tie) give(row []*s4qlpb.Value, then verdict) ([]*s4qlpb.Value, verdict, error) {
	t.given++
	if t.o.given > 0 {
		row = row[:t.o.given:t.o.given]
	}
	if t.enough() {
		then = enough
	}
	return row, then, nil
}

// enough reports whether the limit has its rows.
func (t *tie) enough() bool { return t.o.limited && t.given >= t.o.n }

// has reports whether the row ties with those of t.
func (t *tie) has(row []*s4qlpb.Value) (bool, error) {
	last := t.last
	t.last = row
	if last == nil {
		return false, nil
	}
	for _, position := range t.o.keys {
		if c, err := compareKey(last[position], row[position]); err != nil || c != 0 {
			return false, err
		}
	}
	return true, nil
}

// start the tie of the row, its first, and give the row with its values. It holds the row if one is a zero. Where a value fails, the
// select list of the row has the error.
func (t *tie) start(row []*s4qlpb.Value) []*s4qlpb.Value {
	t.first, t.rows = nil, 0
	values, with, err := t.o.shown(row)
	if err != nil {
		return row
	}
	if row = with; !slices.ContainsFunc(values, isZero) {
		return row
	}
	t.values, t.open, t.alike = values, make([]bool, len(values)), make([]int, len(values))
	t.tell(values)
	t.first, t.rows = row, 1
	return row
}

// tell the values of a row that are not the same zero apart in alike.
func (t *tie) tell(values []*s4qlpb.Value) {
	type zero struct {
		alike int
		value expr.Value
	}
	seen := map[zero]int{}
	for i, v := range values {
		if !isZero(v) {
			continue
		}
		z := zero{alike: t.alike[i]}
		z.value, _ = expr.ValueOf(v)
		if _, ok := seen[z]; !ok {
			seen[z] = len(seen)
		}
		t.alike[i] = seen[z]
	}
}

// meet the values of another row of the tie.
func (t *tie) meet(values []*s4qlpb.Value) {
	for i := range values {
		if isZero(t.values[i]) && isZero(values[i]) && !oneZero(t.values[i], values[i]) {
			t.open[i] = true
		}
	}
	t.tell(values)
}

// compute the values of the row that is alone, if there is one.
func (t *tie) compute() {
	if t.alone != nil {
		t.start(t.alone)
		t.alone = nil
	}
}

// join the rows of the tie by, if they tie with those of t.
func (t *tie) join(by *tie) error {
	if by == nil {
		return nil
	}
	for _, position := range t.o.keys {
		if c, err := compareKey(t.first[position], by.last[position]); err != nil || c != 0 {
			return err
		}
	}
	if by.compute(); by.first == nil {
		return nil
	}
	t.meet(by.values)
	seen := map[[2]int]int{}
	for i := range t.alike {
		t.open[i] = t.open[i] || by.open[i]
		both := [2]int{t.alike[i], by.alike[i]}
		if _, ok := seen[both]; !ok {
			seen[both] = len(seen)
		}
		t.alike[i] = seen[both]
	}
	return nil
}

// add the row to the tie, and hold it where the limit takes it.
func (t *tie) add(ctx context.Context, row []*s4qlpb.Value) error {
	left := t.o.limited && t.given+t.rows == t.o.n
	values, row, err := t.o.shown(row)
	if err != nil {
		if left {
			err = nil
		}
		return err
	}
	t.meet(values)
	if left {
		return nil
	}
	t.rows++
	if t.held == nil {
		e := t.o.how.e
		if t.held, err = e.newBufferedSpool(ctx, []bool{false}, t.usage, e.sortBuffer, compareKey); err != nil {
			return err
		}
	}
	return t.held.Put(ctx, []*s4qlpb.Value{integerValue(t.rows)}, row)
}

// flush gives the next row of the tie that is held, or nil after the last.
func (t *tie) flush(ctx context.Context) ([]*s4qlpb.Value, error) {
	row := t.first
	if row != nil && !t.o.how.bugs.limitZeroHeld {
		if err := t.join(t.o.beyond); err != nil {
			return nil, err
		}
	}
	t.first = nil
	if row == nil && t.held != nil {
		var err error
		if row, err = t.held.Next(ctx); err != nil {
			return nil, err
		}
	}
	if row == nil {
		return nil, t.release(ctx)
	}
	row = slices.Clone(row)
	// Two rows can have different signs, so each has zeros of its own.
	zeros := map[int]*s4qlpb.Value{}
	computed := len(row)
	for _, v := range t.o.values {
		if v.position < 0 {
			computed--
		}
	}
	for i, v := range t.o.values {
		position := v.position
		if position < 0 {
			position = computed
			computed++
		}
		if !t.open[i] {
			continue
		}
		if zeros[t.alike[i]] == nil {
			zeros[t.alike[i]] = expr.OpenZero()
		}
		row[position] = zeros[t.alike[i]]
	}
	return row, nil
}

func (t *tie) close() { _ = t.release(t.ctx) }

// release the spool of the rows that are held.
func (t *tie) release(ctx context.Context) error {
	if t.held == nil {
		return nil
	}
	held := t.held
	t.held = nil
	err := held.Close(ctx)
	t.usage.EndRun()
	return err
}

// signed reports whether the expression e over the rows of the scan s can be -0.0, as [level.signed] says.
func (b build) signed(s *scan, e stmt.Expression) bool {
	l := level{table: s.table}
	if b.level != nil {
		// The level has the types of its columns once its checks are through, and the scan has them now.
		l = *b.level
		l.table = s.table
	}
	return l.hasReal(e) && l.signed(e)
}

// signedAt is [build.signed] for the column at the position.
func (b build) signedAt(s *scan, position int) bool {
	if b.level == nil {
		return false
	}
	l := *b.level
	l.table = s.table
	return l.signedAt(position)
}

// signedItem reports whether the item of the list, over the rows of the scan s or their groups, can be -0.0.
func (b build) signedItem(s *scan, it *resultItem) bool {
	switch {
	case it.window != nil:
		return false
	case it.lateral() != nil:
		return it.resultClass == classReal || it.resultClass.several() || it.resultClass == classAny
	case it.arithmetic != nil:
		return b.signed(s, it.arithmetic.Expression)
	case it.position < 0:
		return false
	case b.agg == nil:
		return b.signedAt(s, it.position)
	case it.position < len(b.agg.Aggregates):
		a := b.agg.Aggregates[it.position]
		return (a.Aggregate == stmt.AggMin || a.Aggregate == stmt.AggMax) && b.signed(s, a.Argument)
	}
	return b.signed(s, b.agg.GroupBy[it.position-len(b.agg.Aggregates)])
}

// tieValues gives the values that the select over the scan s shows and that can be -0.0.
func (b build) tieValues(s *scan) (values []tieValue) {
	if b.list == nil {
		for _, position := range b.shown {
			if b.signedAt(s, position) {
				values = append(values, tieValue{position: position})
			}
		}
		return values
	}
	for i := range b.list.items {
		it := &b.list.items[i]
		var computed *stmt.Expression
		if it.arithmetic != nil && it.lateral() == nil {
			computed = &it.arithmetic.Expression
		}
		switch {
		case !b.signedItem(s, it):
		case it.key >= 0:
			values = append(values, tieValue{position: it.key, computed: computed})
		case it.position >= 0:
			values = append(values, tieValue{position: it.position})
		case it.arithmetic == nil || !it.arithmetic.Expression.Random():
			values = append(values, tieValue{position: -1, item: it, computed: computed})
		}
	}
	return values
}

// numberedZeros gives the values in the rows that the windows of the scan s number that can be -0.0: its columns, and those that the
// list computes before its window functions.
func (b build) numberedZeros(s *scan) (values []tieValue) {
	for position := range s.table.GetColumns() {
		if b.signedAt(s, position) {
			values = append(values, tieValue{position: position})
		}
	}
	for i := range b.list.items {
		if it := &b.list.items[i]; it.carried && b.signedItem(s, it) {
			values = append(values, tieValue{position: it.key})
		}
	}
	return values
}

// ties gives the rows of the select over the scan s, before its limit, with an [openTies] where two that tie by the terms of keys, or by
// the columns of total, can have 0.0 and -0.0, and nil where none can. Only the rows of a statement and those under a limit need it.
func (b build) ties(ctx context.Context, s *scan, conditions []condition, order *Order, total []core.KeyColumn, keys []sortKey, limited bool, n int64) (*openTies, error) {
	ordered := b.how.returns && !b.how.stores && b.outermost() && !b.shuffled()
	if b.order.distinct != nil || !ordered && !limited || limited && n == 0 {
		return nil, nil
	}
	if ordered && b.how.bugs.tiesZeroFirst && !limited || limited && b.how.bugs.limitZeroFirst {
		return nil, nil
	}
	if b.agg != nil && (b.how.bugs.groupTiesZeroFirst || b.order.explicit == len(b.order.columns)) {
		// The ORDER BY has every term of the groups.
		return nil, nil
	}
	values := b.tieValues(s)
	if values == nil {
		return nil, nil
	}
	if b.agg == nil {
		if b.list.numbersRows(s.table, order, total) {
			return nil, nil
		}
		// A run that takes its order from an earlier one has no pins yet.
		b.pins = b.how.bugs.pinsOf(conditions)
		if _, ok, err := b.tells(ctx, s, positionsIn(total)); err != nil || ok && !b.alikeRows(s) {
			return nil, err
		}
		if b.level == nil {
			var err error
			if values, err = b.tiedValues(ctx, s, conditions, total, values); err != nil || values == nil {
				return nil, err
			}
		}
	}
	o := &openTies{values: values, list: b.list, limited: limited, n: n, how: b.how}
	if b.agg != nil && !b.list.spooling() {
		// The groups come by the terms of the ORDER BY, and then by the others.
		for _, k := range b.list.unsorted {
			o.keys = append(o.keys, len(b.agg.Aggregates)+k.group-1)
		}
		return o, nil
	}
	if keys == nil {
		for _, c := range total {
			o.keys = append(o.keys, c.Position)
		}
	}
	for _, k := range keys {
		o.keys = append(o.keys, k.position)
	}
	return o, nil
}

// tiedValues gives those of the values that can differ in two rows of the tables of the scan s that tie. The others are computed from
// columns that [tying] finds the same in the two, and a column of a table has one zero.
func (b build) tiedValues(ctx context.Context, s *scan, conditions []condition, total []core.KeyColumn, values []tieValue) ([]tieValue, error) {
	t, err := b.tying(ctx, s, conditions, positionsIn(total))
	if err != nil || t.apart() {
		return nil, err
	}
	of := columnPositions(s.table)
	var left []tieValue
	for _, v := range values {
		if v.computed == nil || v.computed.Random() || v.computed.HasSet() || slices.ContainsFunc(expressionPositions(*v.computed, of), func(position int) bool { return !t.same(position) }) {
			left = append(left, v)
		}
	}
	return left, nil
}

// compared gives the value v of a condition, for which an open zero is the 0.0 that it is equal to.
func compared(v *s4qlpb.Value) *s4qlpb.Value {
	if expr.IsOpenZero(v) {
		return s4qlpb.Value_builder{Real: new(0.0)}.Build()
	}
	return v
}

// alikeRows reports whether two rows of the scan s can be equal in what tells the rows of a body apart, as those of a UNION ALL.
func (b build) alikeRows(s *scan) bool {
	if b.level == nil {
		return false
	}
	return s.streams && b.level.alike || slices.ContainsFunc(b.level.items, func(it bodyRead) bool { return it.alike })
}

// tieResults turns the [openTies] of the rows of the scan s to the result columns, which a sort that computes them gives with
// the values of its first terms after them.
func (o *openTies) tieResults(b build, s *scan, terms int) {
	o.values, o.keys = nil, nil
	for i := range b.list.items {
		if b.signedItem(s, &b.list.items[i]) {
			o.values = append(o.values, tieValue{position: i})
		}
	}
	o.given = len(b.list.items)
	for i := range terms {
		o.keys = append(o.keys, o.given+i)
	}
}
