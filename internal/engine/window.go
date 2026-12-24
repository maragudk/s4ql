package engine

import (
	"context"
	"fmt"
	"iter"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/core"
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
//   - So nothing comes out before every row is read, and an error of a row comes before the first one.
//     Every spool is charged to the one budget of the statement, in either direction of its draw.
//   - The columns that neither the select list nor an order reads are left out of the spools.
//
// With GROUP BY, count(*) over () counts the groups that pass HAVING, and a spool holds them all.
//
// A row_number whose window can tie would give numbers that depend on the plan. So its PARTITION BY
// and ORDER BY must hold the primary key of each table as plain columns, by the rule of a LIMIT, which
// [totalOrder] has. The numbers are then the same on every run, and the draw of the direction decides
// only the order in which the rows come.

// window is one of the window functions of a [resultList].
type window struct {
	expression stmt.Expression
	// position of its value in a row.
	position int
	// keys sort the rows by the terms of PARTITION BY, the first of them, and of ORDER BY.
	keys []sortKey
}

// windowCounts counts the rows that the window functions of a statement see.
type windowCounts struct {
	// functions is the number of window functions.
	functions int
	rows      int64
	// drawn is whether the drawn direction decides the order of the rows.
	drawn bool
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
	return n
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
		k := sortKey{descending: i >= w.expression.Window.Partitions && w.expression.Window.Descending[i-w.expression.Window.Partitions]}
		if e.Kind == stmt.ExprColumn {
			k.position = of[e.Column.Fold()]
			w.keys = append(w.keys, k)
			continue
		}
		bound, err := bindExpression(t, e, b.args, b.limit, b.env)
		if err != nil {
			return err
		}
		if expressionClass(e, bound).several() {
			clause := "ORDER BY"
			if i < w.expression.Window.Partitions {
				clause = "PARTITION BY"
			}
			return severalIn(clause, e.Span.Start)
		}
		k.item = &resultItem{bound: bound}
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

// orderWindows refuses the first row_number whose window can leave two rows of the table t tied.
func (r *resultList) orderWindows(t *s4qlpb.CreateTable) error {
	if r == nil {
		return nil
	}
	of := columnPositions(t)
	for _, w := range r.windows {
		if w.expression.Window.Function != stmt.WindowRowNumber {
			continue
		}
		var missing []string
		for _, position := range t.GetPrimaryKey() {
			if !slices.ContainsFunc(w.expression.Operands, func(e stmt.Expression) bool {
				return e.Kind == stmt.ExprColumn && of[e.Column.Fold()] == int(position)
			}) {
				missing = append(missing, qualifiedColumn(t, int(position)))
			}
		}
		if missing != nil {
			return &stmt.NotSupportedError{Offset: w.expression.Span.Start,
				What: fmt.Sprintf("row_number under an ORDER BY that can tie; add %v to the ORDER BY of its window", strings.Join(missing, ", "))}
		}
	}
	return nil
}

// numbersRows reports whether the ORDER BY o leaves no two rows of the table t tied because it has the
// alias of a row_number, whose numbers differ within a partition, and as total each term of its
// PARTITION BY, a column.
func (r *resultList) numbersRows(t *s4qlpb.CreateTable, o *Order, total []core.KeyColumn) bool {
	if !r.windowed() || o == nil {
		return false
	}
	of := columnPositions(t)
	return slices.ContainsFunc(o.Columns, func(c OrderColumn) bool {
		if c.Result == 0 || r.items[c.Result-1].window == nil {
			return false
		}
		return !slices.ContainsFunc(r.items[c.Result-1].window.expression.PartitionBy(), func(e stmt.Expression) bool {
			return e.Kind != stmt.ExprColumn || !slices.ContainsFunc(total, func(k core.KeyColumn) bool { return k.Position == of[e.Column.Fold()] })
		})
	})
}

// qualifiedColumn is the name of the column of t at position as a statement can write it, with the
// name of its table where t is that of a join or of a select that qualifies its columns.
func qualifiedColumn(t *s4qlpb.CreateTable, position int) string {
	words := strings.Split(t.GetColumns()[position].GetName(), "\x00")
	for i, word := range words {
		words[i] = identifier(word)
	}
	return strings.Join(words, ".")
}

// windowRows gives the rows of src, those of the scan s that pass the conditions, with the value of
// each window function: in the order of keys, those of the ORDER BY of the statement, and, limited, at
// most the first n. Without a total order, the rows that tie turn with backward, and so do all of them
// without keys.
func (b build) windowRows(src source, s *scan, keys []sortKey, total, limited bool, n int64, backward bool) source {
	r := b.list
	width := len(s.table.GetColumns())
	at := src.scanned()
	at.windows = &windowCounts{functions: len(r.windows)}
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
	in := &windowInput{source: src, counts: at.windows, width: width, windows: len(r.windows), used: used}
	if how.bugs.windowCountUnfiltered && s.join == nil {
		// The planted bug counts the rows that the scan reads.
		in.source, in.unfiltered = src, s
	}
	src = in
	length := b.lengthOf(used)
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
		sorted := &spooledRows{source: src, keys: by, dirs: dirs, how: charge(), check: length}
		if how.bugs.windowNullsLast {
			sorted.compare = compareNullsLast
		}
		src = &windowNumbers{source: sorted, keys: by[:partitions], width: width + len(r.windows) + 1, position: w.position, bugs: how.bugs}
	}
	at.access.order = 0
	if len(keys) > 0 {
		at.access.order = sorted
	}
	last := slices.Clip(keys)
	at.windows.drawn = !total
	switch {
	case !at.windows.drawn:
	case len(keys) == 0:
		last = []sortKey{{position: width + len(r.windows), descending: backward}}
	default:
		for _, position := range s.table.GetPrimaryKey() {
			last = append(last, sortKey{position: int(position), descending: backward})
		}
	}
	dirs := make([]bool, len(last))
	for i, k := range last {
		dirs[i] = k.descending
	}
	src = &windowTotals{source: &spooledRows{source: src, keys: last, dirs: dirs, n: n, how: charge(), check: length}, list: r, counts: at.windows, limited: limited, n: n}
	if apart != nil {
		return &windowUncharged{source: src, apart: apart, usage: b.how.usage}
	}
	return src
}

// usedColumns of the table t: whether the select list, a window, or an ORDER BY of keys reads each.
func (r *resultList) usedColumns(t *s4qlpb.CreateTable, keys []sortKey) []bool {
	used := make([]bool, len(t.GetColumns()))
	of := columnPositions(t)
	for _, it := range r.items {
		if it.position >= 0 && it.position < len(used) {
			used[it.position] = true
		}
		if it.arithmetic != nil {
			for _, position := range expressionPositions(it.arithmetic.Expression, of) {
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

// lengthOf gives a check of the rows that a spool of the window functions takes, of the columns that
// used reports: "not supported" for one whose longest record in a plan of SQLite can be over the
// length limit, that is the keys of a sort with the columns and the values of the window functions, or
// with the select list. It computes the list only for a row that is long enough.
func (b build) lengthOf(used []bool) func(key, row []*s4qlpb.Value) error {
	r, limit := b.list, int64(b.limit)
	// A number takes at most nine bytes, for each function and for the sequence of the row.
	numbers := int64(9 * (len(r.windows) + 1))
	growth := b.windowGrowth()
	return func(key, row []*s4qlpb.Value) error {
		var columns []*s4qlpb.Value
		for i, u := range used {
			if u {
				columns = append(columns, row[i])
			}
		}
		// SQLite sorts by the terms of a window and has them among the columns of the row too.
		size := sorterLength(slices.Concat(key, key), columns, nil, false, 0) + numbers
		if size <= limit && size > limit/growth {
			var list []*s4qlpb.Value
			for i := range r.items {
				// An error comes with the row, if the statement gives it.
				if v, err := r.items[i].groupValue(row); err == nil {
					list = append(list, v)
				}
			}
			size = max(size, sorterLength(key, list, nil, false, 0)+numbers)
		}
		if size <= limit {
			return nil
		}
		return &stmt.NotSupportedError{What: "window function over a row over the length limit; leave out a long column", Offset: r.windows[0].expression.Span.Start}
	}
}

// windowGrowth bounds how many times longer than the columns that it reads the select list is.
func (b build) windowGrowth() int64 {
	const most = 1 << 30
	var of func(e stmt.Expression) int64
	of = func(e stmt.Expression) int64 {
		n := int64(1)
		for _, o := range e.Operands {
			n = min(n+of(o), most)
		}
		switch e.Kind {
		case stmt.ExprCall:
			switch e.Function {
			case stmt.FuncLower:
			case stmt.FuncHex:
				n = min(2*n, most)
			default:
				n = most
			}
		case stmt.ExprValue, stmt.ExprParameter:
			if v, err := eval(term(stmt.Term{Value: e.Value, Parameter: e.Parameter}), b.args); err == nil {
				n += int64(len(v.GetText()) + len(v.GetBlob()))
			}
		}
		return n
	}
	growth := int64(1)
	for _, it := range b.list.items {
		n := int64(1)
		switch {
		case it.plain != nil:
			n += int64(len(it.value.GetText()) + len(it.value.GetBlob()))
		case it.arithmetic != nil:
			n = of(it.arithmetic.Expression)
		}
		growth = min(growth+n, most)
	}
	return growth
}

// windowInput counts the rows of its source, and gives each with room for the values of the window
// functions, and its number in the order of the source.
type windowInput struct {
	source
	counts         *windowCounts
	width, windows int
	used           []bool
	// unfiltered are the rows that the planted bug windowCountUnfiltered counts, or nil.
	unfiltered source
}

func (w *windowInput) rows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	return func(yield func([]*s4qlpb.Value, error) bool) {
		for row, err := range w.source.rows(ctx) {
			if err != nil {
				yield(nil, err)
				return
			}
			w.counts.rows++
			wide := make([]*s4qlpb.Value, w.width+w.windows+1)
			for i := range wide {
				if i < w.width && w.used[i] {
					wide[i] = row[i]
				} else {
					wide[i] = null()
				}
			}
			wide[w.width+w.windows] = integerValue(w.counts.rows)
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
	length func(key, row []*s4qlpb.Value) error
	how    reading
}

// sortKeys that a plan of SQLite can hold beside the row of a group: the terms of GROUP BY, and those of
// ORDER BY, each of which it copies for itself also where the select list has the same expression.
func (w *windowGroups) sortKeys(row []*s4qlpb.Value) []*s4qlpb.Value {
	keys := slices.Clone(row[len(w.list.aggTerms):])
	for _, k := range w.list.keys {
		// An error comes with the sort of the groups.
		switch {
		case k.result > 0:
			if v, err := w.list.items[k.result-1].groupValue(row); err == nil {
				keys = append(keys, v)
			}
		case k.bound != nil:
			if v, err := k.bound.Eval(row); err == nil {
				keys = append(keys, v.Proto())
			}
		default:
			keys = append(keys, row[k.position])
		}
	}
	return keys
}

// countGroups counts the groups of src for the window functions of the select list, if it has any.
func (b build) countGroups(src source) source {
	if !b.list.windowed() {
		return src
	}
	at := src.scanned()
	at.windows = &windowCounts{functions: len(b.list.windows), drawn: true}
	used := make([]bool, len(b.list.aggTerms)+len(b.list.group))
	for i := range used {
		used[i] = true
	}
	return &windowGroups{source: src, list: b.list, counts: at.windows, length: b.lengthOf(used), how: b.how}
}

func (w *windowGroups) rows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	position := w.list.windows[0].position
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
		if err := w.length(w.sortKeys(row), row); err != nil {
			return err
		}
		return s.Put(ctx, []*s4qlpb.Value{integerValue(w.counts.rows)}, row)
	}
	return func(yield func([]*s4qlpb.Value, error) bool) {
		for row, err := range readSpoolFrom(ctx, w.source, open, put) {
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
