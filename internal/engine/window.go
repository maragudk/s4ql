package engine

import (
	"context"
	"iter"
	"slices"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// The window functions count(*) over () and row_number() over (...), each a result column of its own,
// as the statement pass takes them ([stmt.Window]).
//
// They see the rows that the select has after its WHERE, and before its ORDER BY and its LIMIT:
//
//   - The rows pass through one spool for each window of row_number, sorted by the terms of PARTITION
//     BY and then of ORDER BY, and get their number on the way out. Two calls with one window share it.
//   - A last spool holds the rows in the order of the statement, only the first of them under a LIMIT.
//     Once it is full, the number of the rows is known, which is the value of count(*) over ().
//   - So nothing comes out before every row is read, and an error of WHERE or of a term of a window comes
//     before the first row. The select list is computed as the rows come out, with its errors.
//     Every spool is charged to the one budget of the statement.
//   - The spools have NULL for a column that neither the select list nor an order reads, but for one of
//     the primary key.
//   - A computed column of a merged body that the select list or the ORDER BY names is computed for every row,
//     before its windows, as SQLite does ([stmt.Select.Carried]). So its error comes also where a coalesce or
//     a LIMIT leaves it out. One that is a result column has its value in the spools.
//
// With GROUP BY, count(*) over () counts the groups that pass HAVING, and a spool holds them all.
//
// A row_number whose window can tie would give numbers that depend on the plan. So its PARTITION BY
// and ORDER BY must hold a key of each table as plain columns, by the rule of a LIMIT, which
// [build.totalOrder] has. Only the rows that a UNION ALL gives twice are then left to tie, and [build.numbersZeros]
// refuses the select where it shows which of them has which number.

// window is one of the window functions of a [resultList].
type window struct {
	expression stmt.Expression
	// position of its value in a row.
	position int
	// keys sort the rows by the terms of PARTITION BY, the first of them, and of ORDER BY.
	keys []sortKey
}

// windowCounts counts the rows that the window functions of a select see.
type windowCounts struct {
	rows int64
	// carried is the number of the values of [stmt.Select.Carried].
	carried int
}

// values is the number of the values that the select carried, which is 0 where it saw no row.
func (w *windowCounts) values() int {
	if w.rows == 0 {
		return 0
	}
	return w.carried
}

// windowed reports whether the list has a window function.
func (r *resultList) windowed() bool {
	return r != nil && len(r.windows) > 0
}

// sortWidth is the number of values in a row of the table t before those that a sort computes: the
// columns, and with window functions their values and the number of the row.
func (r *resultList) sortWidth(t *s4qlpb.CreateTable) int {
	n := len(t.GetColumns())
	if len(r.windows) > 0 {
		n += len(r.windows) + 1
	}
	for _, c := range r.carried {
		if c.item != nil {
			n++
		}
	}
	return n
}

// carried is a value of [stmt.Select.Carried]: that of an item of the list, or that of an operand, of which only
// the error and the length matter.
type carried struct {
	item       *resultItem
	expression stmt.Expression
	bound      *expr.Bound
	// lengthOnly is whether only the bytes count, and constant the item of the list that is a value of the
	// statement, or nil.
	lengthOnly bool
	// of is the number, from 1, of an earlier one that has the value, or 0.
	of       int
	constant *resultItem
}

// carry gives the list the values that it computes before its window functions, for each row of the table t or,
// grouped, for each group. The items of the list are complete by then.
func (r *resultList) carry(values []stmt.Carried, t *s4qlpb.CreateTable, grouped bool) {
	for _, v := range values {
		c := carried{expression: v.Expression, lengthOnly: v.LengthOnly}
		switch {
		case r.bugs.carriedLazy && v.Result == 0, r.bugs.carriedLate && v.Result > 0:
			// The planted bugs leave a value to the expression around it, or to the row that is given.
			continue
		}
		if v.LengthOnly {
			c.of = 1 + slices.IndexFunc(r.carried, func(c carried) bool { return c.expression.Equal(v.Expression) })
		}
		switch v.Expression.Kind {
		case stmt.ExprValue, stmt.ExprParameter:
			c.constant = &r.items[r.starts[v.Result-1]]
			r.carried = append(r.carried, c)
			continue
		}
		if v.Result > 0 && !grouped && v.Expression.Kind != stmt.ExprColumn {
			c.item = &r.items[r.starts[v.Result-1]]
			c.item.key, c.item.carried = r.sortWidth(t), true
		}
		r.carried = append(r.carried, c)
	}
}

// computed is the number of the values that the list carries for their errors, each once.
func (r *resultList) computed() int {
	n := 0
	for _, c := range r.carried {
		if !c.lengthOnly {
			n++
		}
	}
	return n
}

// compute the value for the row.
func (c *carried) compute(row []*s4qlpb.Value) (*s4qlpb.Value, error) {
	if c.constant != nil {
		return c.constant.value, nil
	}
	if c.item != nil && c.item.bound == nil && c.item.lateral() == nil {
		return c.item.value, nil
	}
	if c.item != nil {
		return c.item.compute(row)
	}
	v, err := c.bound.Eval(row)
	if err != nil {
		return nil, fromExpr(err)
	}
	return v.Proto(), nil
}

// addWindow gives the list the window function e over the rows of the table t, for its next item.
func (r *resultList) addWindow(e stmt.Expression, t *s4qlpb.CreateTable) *window {
	w := &window{expression: e, position: len(t.GetColumns()) + len(r.windows)}
	r.windows = append(r.windows, w)
	return w
}

// bind the terms of w on the table t: "not supported" for a term with values of several types.
func (w *window) bind(b build, t *s4qlpb.CreateTable) error {
	of := columnPositions(t)
	for i, e := range w.expression.Operands {
		k := sortKey{descending: i >= w.expression.Window.Partitions && w.expression.Descending[i-w.expression.Window.Partitions]}
		var class class
		if e.Kind == stmt.ExprColumn {
			k.position = of[e.Column.Fold()]
			// A column of a body can have values of several types.
			class = columnClass(t.GetColumns()[k.position].GetType())
		} else {
			bound, err := bindExpression(t, b.positions(t), e, b.args, b.limit, b.env)
			if err != nil {
				return err
			}
			class, k.item = expressionClass(e, bound), &resultItem{bound: bound}
		}
		if class.several() {
			clause := "ORDER BY"
			if i < w.expression.Window.Partitions {
				clause = "PARTITION BY"
			}
			return severalIn(clause, e.Span.Start)
		}
		w.keys = append(w.keys, k)
	}
	return nil
}

// windowTerms gives SQLite's `too many terms in ORDER BY clause` for a window with more than
// [maxResultColumns] terms, those of PARTITION BY and of ORDER BY together.
func (r *resultList) windowTerms() error {
	if r == nil {
		return nil
	}
	for _, w := range r.windows {
		if len(w.expression.Operands) > maxResultColumns {
			return tooManyOrderTerms()
		}
	}
	return nil
}

// orderWindows refuses the first row_number whose window can leave two rows of the scan s tied, which are
// those of a body where the level streams them.
func (b build) orderWindows(ctx context.Context, s *scan) error {
	r := b.list
	if r == nil || len(r.windows) == 0 {
		return nil
	}
	t := s.table
	of := columnPositions(t)
	for _, w := range r.windows {
		if w.expression.Window.Function != stmt.WindowRowNumber {
			continue
		}
		terms := w.expression.Operands
		if b.how.bugs.orderPartitionLeft {
			terms = terms[w.expression.Window.Partitions:]
		}
		holds := func(position int) bool {
			return slices.ContainsFunc(terms, func(e stmt.Expression) bool { return e.Kind == stmt.ExprColumn && of[e.Column.Fold()] == position })
		}
		if s.streams {
			if err := b.level.orderWindow(b.how, w.expression.Span.Start, holds, b.pins); err != nil {
				return err
			}
			if b.numbersZeros(s) {
				return &stmt.NotSupportedError{Offset: w.expression.Span.Start, What: "row_number over a CTE or a subquery in FROM whose rows can tie in the ORDER BY of its window"}
			}
			continue
		}
		joined := &stmt.NotSupportedError{Offset: w.expression.Span.Start, What: "row_number over a join of a CTE or a subquery in FROM whose rows can tie in the ORDER BY of its window"}
		if s.join != nil && b.level != nil && b.level.unkeyed {
			return joined
		}
		indexes, ok, err := b.tells(ctx, s, holds)
		if err != nil {
			return err
		}
		switch {
		case !ok:
			return &stmt.NotSupportedError{Offset: w.expression.Span.Start, What: "row_number under an ORDER BY that can tie"}
		case b.numbersZeros(s):
			return joined
		}
		b.how.needs(indexes)
	}
	return nil
}

// numbersZeros reports whether the select over the scan s shows, beside the numbers of a row_number, in which two rows can differ that every
// window ties: those that a UNION ALL gives twice, of which one has 0.0 where the other has -0.0. They are equal in all that a window can
// name, so which of them has the lower number would be open, and with it the zero beside each number, whatever reads the two.
//
// Equal values are the same bytes but for these zeros, also those that an expression computes from them, so nothing but a
// real can show which row it is. It is decided on the columns that the text of the bodies names, as in [build.stated].
func (b build) numbersZeros(s *scan) bool {
	if b.level == nil || b.level.stage != stageChecks || b.how.bugs.numbersZeros {
		return false
	}
	var ties []int
	at := 0
	add := func(of *bodyRead, width int) {
		for position := at; position < at+width; position++ {
			if of.alike && b.level.signedAt(position) {
				ties = append(ties, position)
			}
		}
		at += width
	}
	if s.streams {
		add(&b.level.bodyRead, len(s.table.GetColumns()))
	} else {
		for i := range b.level.items {
			add(&b.level.items[i], b.level.items[i].width())
		}
	}
	// The level has the types of the columns once its checks are through, and the scan has them now.
	typed := *b.level
	typed.table = s.table
	return ties != nil && slices.ContainsFunc(b.list.items, func(it resultItem) bool {
		switch {
		case it.window != nil, it.plain != nil, b.spelled(s.table, it):
			return false
		case it.subquery != nil:
			// An EXISTS is an integer.
			return it.scalar && it.lateral() != nil && slices.ContainsFunc(it.lateral().columns, func(position int) bool { return slices.Contains(ties, position) })
		case it.position >= 0:
			return slices.Contains(ties, it.position)
		}
		return typed.showsZero(it.arithmetic.Expression, ties)
	})
}

// numbersRows reports whether the ORDER BY o leaves no two rows of the table t tied because it has the
// alias of a row_number, whose numbers differ within a partition, and each term of its PARTITION BY: a
// column in total, or an expression that o has too, by an alias or a column of a merged body.
func (r *resultList) numbersRows(t *s4qlpb.CreateTable, o *Order, total []core.KeyColumn) bool {
	if !r.windowed() || o == nil {
		return false
	}
	of := columnPositions(t)
	return slices.ContainsFunc(o.Columns, func(c OrderColumn) bool {
		if c.Result == 0 {
			return false
		}
		w := r.items[r.starts[c.Result-1]].window
		return w != nil && w.expression.Window.Function == stmt.WindowRowNumber && !slices.ContainsFunc(w.expression.PartitionBy(), func(e stmt.Expression) bool {
			if e.Kind == stmt.ExprColumn {
				return !slices.ContainsFunc(total, func(k core.KeyColumn) bool { return k.Position == of[e.Column.Fold()] })
			}
			e = resolvedExpression(e, of)
			return !slices.ContainsFunc(o.Columns, func(c OrderColumn) bool {
				if c.Result == 0 {
					return false
				}
				a := r.items[r.starts[c.Result-1]].arithmetic
				return a != nil && resolvedExpression(a.Expression, of).Equal(e)
			})
		})
	})
}

// windowRows gives the rows of src, those of the scan s that pass the conditions, with the value of
// each window function: in the order of keys, those of the ORDER BY of the statement, and, limited, at
// most the first n. Without a total order, those of a table that tie come in the order of its key, and those of a body in its
// order. The rows of a select that is itself a body or an arm come in the order of the window of its first
// row_number, as in SQLite.
func (b build) windowRows(src source, s *scan, keys []sortKey, total, limited bool, n int64) source {
	r := b.list
	width := len(s.table.GetColumns())
	at := src.scanned()
	at.windows = &windowCounts{carried: r.computed()}
	how := b.how
	// apart are the budgets that the planted bug windowUncharged gives the spools, one for each.
	var apart []*core.SpoolUsage
	charge := func() reading {
		if how.bugs.windowUncharged {
			how.usage = &core.SpoolUsage{}
			apart = append(apart, how.usage)
		}
		return how
	}
	used := r.usedColumns(s.table, keys)
	length := b.windowLength(limited)
	in := &windowInput{source: src, counts: at.windows, width: width, sequence: width + len(r.windows), total: r.sortWidth(s.table), used: used, carried: r.carried, length: length, bugs: how.bugs}
	if how.bugs.windowCountUnfiltered && s.join == nil && !s.streams {
		// The planted bug counts the rows that the scan reads.
		in.source, in.unfiltered = src, s
	}
	if len(r.carried) > 0 && s.join == nil && !s.streams {
		in.scan = s
	}
	src = in
	columns := func(row []*s4qlpb.Value) []*s4qlpb.Value {
		var columns []*s4qlpb.Value
		for i, u := range used {
			if u {
				columns = append(columns, row[i])
			}
		}
		return append(columns, row[in.sequence+1:in.total]...)
	}
	var numbered []*window
	for _, w := range r.windows {
		if w.expression.Window.Function != stmt.WindowRowNumber {
			continue
		}
		if i := slices.IndexFunc(numbered, func(o *window) bool {
			// The planted bug gives every row_number the window of the first.
			return o.expression.Equal(w.expression) || how.bugs.windowSecondShared
		}); i >= 0 {
			src = &windowCopy{source: src, from: numbered[i].position, to: w.position}
			continue
		}
		numbered = append(numbered, w)
		by, partitions := w.keys, w.expression.Window.Partitions
		if how.bugs.windowPartitionLost {
			by, partitions = by[partitions:], 0
		}
		if how.bugs.windowStatementOrder && len(keys) > 0 {
			// The planted bug numbers the rows of a partition in the order of the statement.
			by = slices.Concat(by[:partitions:partitions], keys)
		}
		dirs := make([]bool, len(by))
		for i, k := range by {
			// The planted bug takes every term ascending.
			dirs[i] = k.descending && !how.bugs.windowDescAscends
		}
		sorted := &spooledRows{source: src, keys: by, dirs: dirs, how: charge(), check: func(key, row []*s4qlpb.Value) error {
			return length.columns(key, columns(row))
		}}
		if how.bugs.windowNullsLast {
			sorted.compare = compareNullsLast
		}
		src = &windowNumbers{source: sorted, keys: by[:partitions], width: in.total, position: w.position, bugs: how.bugs}
	}
	at.access.order = 0
	if len(keys) > 0 {
		at.access.order = sorted
	}
	last := slices.Clip(keys)
	// within is whether the rows are those of a body or an arm, which come in the order of the first of its numbers in the list,
	// the window that SQLite computes last.
	within := len(keys) == 0 && len(numbered) > 0 && b.level != nil && !b.level.last && !how.bugs.windowBodyScanned
	if within {
		last = append(last, numbered[0].keys...)
	}
	switch {
	case within:
		// Equal rows of a UNION ALL tie.
		last = append(last, sortKey{position: width + len(r.windows)})
	case s.streams:
		// The rows of a body keep its order where they tie.
		last = append(last, sortKey{position: width + len(r.windows)})
	case total:
	case len(keys) == 0:
		last = []sortKey{{position: width + len(r.windows)}}
	default:
		for _, position := range s.table.GetPrimaryKey() {
			last = append(last, sortKey{position: int(position)})
		}
	}
	dirs := make([]bool, len(last))
	for i, k := range last {
		// The planted bug descAscends takes descending keys ascending.
		dirs[i] = k.descending && !how.bugs.descAscends
	}
	totals := &windowTotals{source: &spooledRows{source: src, keys: last, dirs: dirs, n: n, how: charge(), check: func(key, row []*s4qlpb.Value) error {
		var repeated []*s4qlpb.Value
		if within {
			// SQLite has no sort of its own for it.
			return length.results(key[len(key)-1:], nil, columns(row), row, 0)
		}
		for i, k := range last {
			repeated = append(repeated, slices.Repeat(key[i:i+1], k.repeated)...)
		}
		return length.results(key, repeated, columns(row), row, 0)
	}}, list: r, counts: at.windows, limited: limited, n: n}
	if b.level != nil {
		totals.counted = b.level.counted
	}
	src = totals
	if apart != nil {
		return &windowUncharged{source: src, apart: apart, usage: b.how.usage}
	}
	return src
}

// usedColumns of the table t: whether the select list, a window, or an ORDER BY of keys reads each, or it is
// one of the primary key, which breaks ties.
func (r *resultList) usedColumns(t *s4qlpb.CreateTable, keys []sortKey) []bool {
	used := make([]bool, len(t.GetColumns()))
	of := columnPositions(t)
	for _, it := range r.items {
		if it.position >= 0 && it.position < len(used) {
			used[it.position] = true
		}
		if it.carried {
			continue
		}
		if it.arithmetic != nil {
			for _, position := range expressionPositions(it.arithmetic.Expression, of) {
				used[position] = true
			}
		}
		if l := it.lateral(); l != nil {
			for _, position := range l.columns {
				used[position] = true
			}
		}
	}
	for _, k := range keys {
		if k.item == nil && k.position < len(used) {
			used[k.position] = true
		}
	}
	for _, position := range t.GetPrimaryKey() {
		used[position] = true
	}
	return used
}

// windowLength refuses a row whose longest record in a sort of SQLite, in some plan, can be over the
// length limit.
type windowLength struct {
	list *resultList
	// limit is the length limit, and beside the most bytes of the numbers and other values beside a row.
	limit, beside int64
	// held is the most bytes of the values beside a row that [windowLength.hold] has seen.
	held int64
	// growths bounds each result column, and growth all of them.
	growths []windowGrowth
	growth  windowGrowth
	// limited reports whether the statement has a LIMIT, which can drop a row that SQLite computed the
	// select list of.
	limited bool
}

// windowGrowth bounds the bytes of a value, with every value that is computed for it, by those of the
// columns that it is computed from: times as many, and more.
type windowGrowth struct {
	times, more int64
}

// of bounds the value for columns of size bytes.
func (g windowGrowth) of(size int64) int64 {
	return size*g.times + g.more
}

func (b build) windowLength(limited bool) *windowLength {
	// A number takes at most nine bytes, for each function and for the sequence of the row.
	l := &windowLength{list: b.list, limit: int64(b.limit), beside: int64(9 * (len(b.list.windows) + 1)), limited: limited}
	for _, it := range b.list.items {
		g := windowGrowth{times: 1}
		switch {
		case it.plain != nil:
			// A field has at most nine bytes in the header, and a number eight in the body.
			g = windowGrowth{more: 17 + int64(len(it.value.GetText())+len(it.value.GetBlob()))}
		case it.arithmetic != nil:
			g = b.windowGrowth(it.arithmetic.Expression)
		}
		l.growths = append(l.growths, g)
		l.growth.times = min(l.growth.times+g.times, 1<<30)
		l.growth.more = min(l.growth.more+g.more, 1<<30)
	}
	return l
}

// columns refuses a row by the record of the terms key of a sort with columns, which SQLite can have the
// same terms among.
func (l *windowLength) columns(key, columns []*s4qlpb.Value) error {
	if l.size(slices.Concat(key, key), columns) > l.limit {
		return l.refusal()
	}
	return nil
}

// results refuses a row by the record of columns, as [windowLength.columns] does, and by that of key with
// the select list of row and with repeated, the values of the terms that sort by the value of an earlier one, which SQLite's
// sort has too. unknown bounds the bytes of the terms of the sort that key leaves out. It computes
// the list, without the bytes of a randomblob, only for a row that is long enough. Two kinds of values
// count as the longest that they can be: one whose length the random bytes can decide, and one that s4ql
// has no answer for.
func (l *windowLength) results(key, repeated, columns, row []*s4qlpb.Value, unknown int64) error {
	if err := l.columns(key, columns); err != nil {
		return err
	}
	size := l.size(slices.Concat(key, key, repeated), columns)
	if size+l.growth.of(size)+unknown <= l.limit {
		return nil
	}
	key = slices.Concat(key, repeated)
	var list []*s4qlpb.Value
	for i, it := range l.list.items {
		if it.arithmetic != nil && !fixedLength(it.arithmetic.Expression) {
			if unknown += l.growths[i].of(size); l.size(key, list)-l.held+unknown > l.limit {
				return l.refusal()
			}
			continue
		}
		v, err := it.withoutRandom().groupValue(row)
		switch {
		case err == nil:
			list = append(list, v)
		case l.limited && isTooBig(err):
			// SQLite computes the list of a row that a later one can drop.
			return l.refusal()
		case l.limited:
			// SQLite can go on after an error of s4ql, such as a division by zero, which gives NULL.
			unknown += l.growths[i].of(size)
		default:
			// The error comes with the row.
		}
		if l.size(key, list)-l.held+unknown > l.limit {
			return l.refusal()
		}
	}
	return nil
}

// longest gives the length of a record of the longest of the values alone.
func longest(values []*s4qlpb.Value) int64 {
	var n int64
	for _, v := range values {
		n = max(n, sorterLength([]*s4qlpb.Value{v}, nil, nil, false, 0))
	}
	return n
}

func (l *windowLength) size(key, columns []*s4qlpb.Value) int64 {
	return sorterLength(key, columns, nil, false, 0) + l.beside + l.held
}

// hold counts the bytes of values that SQLite has beside a row and s4ql has not.
func (l *windowLength) hold(bytes int64) {
	l.held = max(l.held, bytes)
}

// withoutRandom gives a copy of the result column with zeros for the bytes of a randomblob, so that it
// can be computed without a draw.
func (it *resultItem) withoutRandom() *resultItem {
	if it.bound == nil {
		return it
	}
	other := *it
	other.bound = new(it.bound.WithRandom(func([]byte) {}))
	return &other
}

func (l *windowLength) refusal() error {
	return &stmt.NotSupportedError{What: "window function over a row over the length limit", Offset: l.list.windows[0].expression.Span.Start}
}

// fixedLength reports whether the length of the value of e is the same with other bytes of its randomblobs.
func fixedLength(e stmt.Expression) bool {
	switch {
	case !e.Random(), e.Kind == stmt.ExprAggregate:
		// A row has the value of an aggregate.
		return true
	case e.Function == stmt.FuncNullif, e.Function == stmt.FuncMin, e.Function == stmt.FuncMax:
		// The random bytes choose.
		return false
	case e.Chooses():
		// Such a value is never NULL by its random bytes, so they do not choose.
		choices := e.Choices()
		for i, o := range e.Operands {
			if o.Random() && (!slices.Contains(choices, i) || !fixedLength(o)) {
				return false
			}
		}
		return true
	case slices.Contains([]stmt.ExpressionKind{stmt.ExprConcat, stmt.ExprCompare, stmt.ExprIsNull, stmt.ExprIn, stmt.ExprAnd, stmt.ExprOr}, e.Kind), e.Function == stmt.FuncHex, e.Function == stmt.FuncLower:
		return !slices.ContainsFunc(e.Operands, func(o stmt.Expression) bool { return !fixedLength(o) })
	}
	return e.Function == stmt.FuncRandomblob && !e.Operands[0].Random()
}

// windowGrowth bounds the value of e, and what SQLite allocates to compute it.
func (b build) windowGrowth(e stmt.Expression) windowGrowth {
	// number is the most bytes of the text of a number, and of what a function of date and time or a
	// specifier of strftime gives.
	const most, number = 1 << 30, 64
	value := func(e stmt.Expression) *s4qlpb.Value {
		if e.Kind != stmt.ExprValue && e.Kind != stmt.ExprParameter {
			return nil
		}
		v, err := eval(term(stmt.Term{Value: e.Value, Parameter: e.Parameter}), b.args)
		if err != nil {
			return nil
		}
		return v
	}
	g := windowGrowth{more: number}
	if v := value(e); v != nil {
		g.more += int64(len(v.GetText()) + len(v.GetBlob()))
	}
	if e.Kind == stmt.ExprColumn || e.Kind == stmt.ExprAggregate {
		g.times = 1
		return g
	}
	var last windowGrowth
	for _, o := range e.Operands {
		of := b.windowGrowth(o)
		last = of
		g.times += of.times
		g.more += of.more
	}
	factor := int64(1)
	switch e.Function {
	case stmt.FuncHex:
		factor = 2
	case stmt.FuncStrftime:
		factor = number
	case stmt.FuncReplace:
		// Each byte of the first operand can become all of the third.
		if factor = most; last.times == 0 {
			factor = min(1+last.more, most)
		}
	case stmt.FuncTrim, stmt.FuncLtrim, stmt.FuncRtrim:
		// SQLite allocates 12 bytes for each character of the set.
		factor = 12
	case stmt.FuncRandomblob:
		n := int64(most)
		if v := value(e.Operands[0]); v != nil && v.HasInteger() {
			n = min(max(v.GetInteger(), 0), most)
		}
		g.more += n
	}
	return windowGrowth{times: min(g.times*factor, most), more: min(g.more*factor, most)}
}

// windowInput counts the rows of its source, and gives each with room for the values of the window
// functions, and its number in the order of the source.
type windowInput struct {
	source
	counts *windowCounts
	// width is that of the table, sequence the position of the number of the row, after the values of the
	// window functions, and total the width of a row, with the values of carried that are result columns last.
	width, sequence, total int
	used                   []bool
	carried                []carried
	// length counts the longest values of carried that no row holds.
	length *windowLength
	bugs   bugs
	// unfiltered are the rows that the planted bug windowCountUnfiltered counts, or nil, and scan those that
	// carriedUnfiltered computes, or nil.
	unfiltered, scan source
}

func (w *windowInput) rows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	return func(yield func([]*s4qlpb.Value, error) bool) {
		if w.bugs.carriedUnfiltered && w.scan != nil {
			// The planted bug computes them for every row that the scan reads.
			for row, err := range w.scan.rows(ctx) {
				if err == nil {
					err = w.carry(row, make([]*s4qlpb.Value, w.total))
				}
				if err != nil {
					yield(nil, err)
					return
				}
			}
		}
		// first is the first row, for the planted bug carriedOnce.
		var first []*s4qlpb.Value
		for row, err := range w.source.rows(ctx) {
			if err != nil {
				yield(nil, err)
				return
			}
			w.counts.rows++
			wide := make([]*s4qlpb.Value, w.total)
			for i := range wide {
				if i < w.width && w.used[i] {
					wide[i] = row[i]
				} else {
					wide[i] = null()
				}
			}
			wide[w.sequence] = integerValue(w.counts.rows)
			if w.bugs.carriedOnce && w.counts.rows > 1 {
				// The planted bug: every row has the values of the first.
				copy(wide[w.sequence+1:], first[w.sequence+1:])
			} else if err := w.carry(row, wide); err != nil {
				yield(nil, err)
				return
			}
			if first == nil {
				first = wide
			}
			if !yield(wide, nil) {
				return
			}
		}
		if w.unfiltered == nil {
			return
		}
		w.counts.rows = 0
		for _, err := range w.unfiltered.rows(ctx) {
			if err != nil {
				yield(nil, err)
				return
			}
			w.counts.rows++
		}
	}
}

// carry computes the values of carried for the row, and gives wide those of the result columns.
func (w *windowInput) carry(row, wide []*s4qlpb.Value) error {
	var operands []*s4qlpb.Value
	values := make([]*s4qlpb.Value, len(w.carried))
	at := w.sequence + 1
	for i := range w.carried {
		c := &w.carried[i]
		var v *s4qlpb.Value
		var err error
		if c.of > 0 {
			v = values[c.of-1]
		} else {
			v, err = c.compute(row)
		}
		switch {
		case err != nil && w.bugs.carriedErrorLost:
			// The planted bug: a value that fails is NULL.
			v = null()
		case err != nil:
			return err
		}
		values[i] = v
		if c.item == nil {
			operands = append(operands, v)
			continue
		}
		wide[at] = v
		at++
	}
	if operands != nil {
		w.length.hold(sorterLength(operands, nil, nil, false, 0))
	}
	return nil
}

// integerValue of n.
func integerValue(n int64) *s4qlpb.Value {
	return s4qlpb.Value_builder{Integer: new(n)}.Build()
}

// windowNumbers numbers the rows of its source from 1 in each partition, whose rows have equal keys and
// come together, and drops the values that the sort computed, which are those from width.
type windowNumbers struct {
	source
	keys            []sortKey
	width, position int
	bugs            bugs
}

func (w *windowNumbers) rows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	return func(yield func([]*s4qlpb.Value, error) bool) {
		var number int64
		var before []*s4qlpb.Value
		for row, err := range w.source.rows(ctx) {
			if err != nil {
				yield(nil, err)
				return
			}
			partition := make([]*s4qlpb.Value, len(w.keys))
			computed := w.width
			for i, k := range w.keys {
				if k.item == nil {
					partition[i] = row[k.position]
					continue
				}
				partition[i] = row[computed]
				computed++
			}
			same := before != nil && !w.bugs.windowRestartAlways
			for i := 0; same && i < len(partition); i++ {
				c, err := compareKey(before[i], partition[i])
				if err != nil {
					yield(nil, err)
					return
				}
				// The planted bug starts a partition at each NULL.
				same = c == 0 && (!w.bugs.windowPartitionNull || !partition[i].HasNull())
			}
			if !same {
				number = 0
			}
			number++
			before = partition
			row = row[:w.width]
			row[w.position] = integerValue(number)
			if !yield(row, nil) {
				return
			}
		}
	}
}

// windowCopy gives the rows of its source with the value at from also at to.
type windowCopy struct {
	source
	from, to int
}

func (w *windowCopy) rows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	return func(yield func([]*s4qlpb.Value, error) bool) {
		for row, err := range w.source.rows(ctx) {
			if err != nil {
				yield(nil, err)
				return
			}
			row[w.to] = row[w.from]
			if !yield(row, nil) {
				return
			}
		}
	}
}

// windowTotals gives the rows of its source, which reads every row before it gives one, with the
// number of all of them as each count(*) over ().
type windowTotals struct {
	source
	list   *resultList
	counts *windowCounts
	// limited and n are the LIMIT, for the planted bugs.
	limited bool
	n       int64
	// counted is that of the [level], or nil.
	counted *int64
}

func (w *windowTotals) rows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	return func(yield func([]*s4qlpb.Value, error) bool) {
		var given int64
		for row, err := range w.source.rows(ctx) {
			if err != nil {
				yield(nil, err)
				return
			}
			given++
			count := w.counts.rows
			switch {
			case w.list.bugs.windowCountAfterLimit && w.limited:
				// The planted bug counts the rows that the LIMIT leaves.
				count = min(count, w.n)
			case w.list.bugs.windowCountRunning:
				// The planted bug counts the rows up to this one.
				count = given
			}
			if w.counted != nil {
				count = min(count, *w.counted)
			}
			for _, f := range w.list.windows {
				switch {
				case f.expression.Window.Function == stmt.WindowCount:
					row[f.position] = integerValue(count)
				case w.list.bugs.windowOutputOrder:
					// The planted bug numbers the rows as they come.
					row[f.position] = integerValue(given)
				}
			}
			if !yield(row, nil) {
				return
			}
		}
	}
}

// windowUncharged gives usage only the numbers of the spools apart, whose budgets are their own: the
// planted bug windowUncharged.
type windowUncharged struct {
	source
	apart []*core.SpoolUsage
	usage *core.SpoolUsage
}

func (w *windowUncharged) rows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	return func(yield func([]*s4qlpb.Value, error) bool) {
		name := func() {
			w.usage.Used, w.usage.Rows, w.usage.Bytes = false, 0, 0
			for _, u := range w.apart {
				w.usage.Used, w.usage.Rows, w.usage.Bytes = w.usage.Used || u.Used, w.usage.Rows+u.Rows, w.usage.Bytes+u.Bytes
			}
		}
		w.source.rows(ctx)(func(row []*s4qlpb.Value, err error) bool {
			name()
			return yield(row, err)
		})
		name()
	}
}

// compareNullsLast is [compareKey] with NULL after every value, for the planted bug windowNullsLast.
func compareNullsLast(a, b *s4qlpb.Value) (int, error) {
	c, err := compareKey(a, b)
	if a.HasNull() != b.HasNull() {
		c = -c
	}
	return c, err
}

// windowGroups gives the groups of src, in its order, with the number of all of them as each
// count(*) over ().
type windowGroups struct {
	source
	list   *resultList
	counts *windowCounts
	// copies are the positions of the aggregates in the select list and in ORDER BY, each as often as it
	// stands there: SQLite takes a value for each.
	copies []int
	length *windowLength
	// drawn bounds each term of ORDER BY whose length random bytes can decide, and is nil for the others. The
	// terms that break ties, which are columns, come after them.
	drawn []*windowGrowth
	how   reading
}

// sortKeys that a plan of SQLite can hold beside the row of a group: the terms of GROUP BY, and those of
// ORDER BY, each of which it copies for itself also where the select list has the same expression. unknown
// bounds the bytes of those whose length random bytes can decide. repeated are the values of the terms that sort by the value
// of an earlier one.
func (w *windowGroups) sortKeys(row []*s4qlpb.Value) (keys, repeated []*s4qlpb.Value, unknown int64) {
	keys = slices.Clone(row[len(w.list.aggTerms):])
	for i, k := range w.list.keys {
		before := len(keys)
		// An error comes with the sort of the groups.
		switch {
		case i < len(w.drawn) && w.drawn[i] != nil:
			unknown += w.drawn[i].of(w.length.size(row, nil))
		case k.result > 0:
			if v, err := w.list.items[k.result-1].withoutRandom().groupValue(row); err == nil {
				keys = append(keys, v)
			}
		case k.bound != nil:
			if v, err := k.bound.WithRandom(func([]byte) {}).Eval(row); err == nil {
				keys = append(keys, v.Proto())
			}
		default:
			keys = append(keys, row[k.position])
		}
		for range k.repeated {
			repeated = append(repeated, keys[before:]...)
		}
	}
	for _, k := range w.list.unsorted {
		// The value is that of a term of GROUP BY.
		if k.repeated > 0 && k.group > 0 {
			repeated = append(repeated, slices.Repeat(row[len(w.list.aggTerms)+k.group-1:][:1], k.repeated)...)
		}
	}
	return keys, repeated, unknown
}

// countGroups counts the groups of src for the window functions of the select list, if it has any.
func (b build) countGroups(src source, limited bool) source {
	if !b.list.windowed() {
		return src
	}
	at := src.scanned()
	at.windows = &windowCounts{carried: b.list.computed()}
	w := &windowGroups{source: src, list: b.list, counts: at.windows, length: b.windowLength(limited), how: b.how}
	var walk func(e stmt.Expression)
	walk = func(e stmt.Expression) {
		if e.Kind == stmt.ExprAggregate {
			if i := aggregateTermIndex(b.agg.Aggregates, aggregateTermOf(e)); i >= 0 {
				w.copies = append(w.copies, i)
			}
			return
		}
		for _, o := range e.Operands {
			walk(o)
		}
	}
	for _, it := range b.list.items {
		if it.arithmetic != nil {
			walk(it.arithmetic.Expression)
		}
	}
	for _, k := range b.list.keys {
		e := k.expression
		if k.result > 0 && b.list.items[k.result-1].arithmetic != nil {
			e = &b.list.items[k.result-1].arithmetic.Expression
		}
		var drawn *windowGrowth
		if e != nil && !fixedLength(*e) {
			drawn = new(b.windowGrowth(*e))
		}
		w.drawn = append(w.drawn, drawn)
		for range 1 + k.repeated {
			if e != nil {
				walk(*e)
			}
		}
	}
	return w
}

// repeated bounds the bytes of the columns of a body that the select names beside those of a group whose terms
// are plain columns: each is a constant or one of these columns again.
func (w *windowGroups) repeated(terms []*s4qlpb.Value) int64 {
	var constants []*s4qlpb.Value
	var columns int64
	most := longest(terms)
	for _, c := range w.list.carried {
		if c.constant != nil {
			constants = append(constants, c.constant.value)
		} else {
			columns += most
		}
	}
	return sorterLength(constants, nil, nil, false, 0) + columns
}

func (w *windowGroups) rows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	position, numbers := w.list.windows[0].position, w.length.beside
	open := func() (*core.ReadSpool, error) {
		e := w.how.e
		if e == nil || e.newBufferedSpool == nil {
			return nil, internalError("missing read spool")
		}
		return e.newBufferedSpool(ctx, []bool{false}, w.how.usage, e.sortBuffer, compareKey)
	}
	var total int64
	put := func(ctx context.Context, s *core.ReadSpool, row []*s4qlpb.Value, _ int64) error {
		w.counts.rows++
		total += row[position].GetInteger()
		columns := slices.Clone(row)
		for _, i := range w.copies {
			columns = append(columns, row[i])
		}
		if in := w.list.inputs; in != nil {
			// Every row is grouped by now.
			w.length.beside = numbers + in.longest
		} else if w.list.carried != nil {
			w.length.beside = numbers + w.repeated(row[len(w.list.aggTerms):])
		}
		keys, repeated, unknown := w.sortKeys(row)
		if err := w.length.results(keys, repeated, columns, row, unknown); err != nil {
			return err
		}
		return s.Put(ctx, []*s4qlpb.Value{integerValue(w.counts.rows)}, row)
	}
	return func(yield func([]*s4qlpb.Value, error) bool) {
		for row, err := range cursorRows(&spoolCursor{ctx: ctx, src: w.source, open: open, put: put}) {
			if err != nil {
				yield(nil, err)
				return
			}
			count := w.counts.rows
			if w.list.bugs.windowCountGroupRows {
				// The planted bug counts the rows of the groups.
				count = total
			}
			row[position] = integerValue(count)
			if !yield(row, nil) {
				return
			}
		}
	}
}
