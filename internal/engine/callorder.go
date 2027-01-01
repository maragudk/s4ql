package engine

import (
	"context"
	"slices"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// The order in which a sum, an avg, or a total adds the rows of a group.
//
// The last bits of a sum of reals depend on that order, and so does whether one of integers overflows on the way. The
// order is that of the ORDER BY in the call, as in sum(price order by id), agreed on 2026-12-28, and never that in which
// the engine reads the rows:
//
//   - One whose argument can be a real, by the types of its columns and of the arguments of the statement, is
//     refused unless its rows can be added in one way only: the ORDER BY in the call leaves no two rows of a group tied, by
//     the test of a LIMIT in total.go, or the rows that tie add the same.
//   - One of integers needs no order. Without one that settles its rows it fails with an integer overflow where any
//     order of them overflows, and is exact otherwise. With one that does, it adds them in that order, as SQLite does.
//
// Rows that tie add the same where the argument has one value in them. The columns of the ORDER BY in the call and of the
// GROUP BY have, and those that a condition pins, but for a REAL, which can be 0.0 in one and -0.0 in the other. So has a part of
// the argument that is such a term and no real. An argument that is itself such a term adds the same also then: SQLite's sum starts at 0.0 with a correction of 0.0, no
// step makes either of them -0.0, and a step by either zero then changes neither. 1 and 1.0 would tie too and be added in
// two ways, but nothing orders, groups, or compares an argument that mixes integers and reals.
//
// SQLite 3.55.0 adds the rows in the order in the call under every plan: see
// docs/research/aggregate-order-by-2026-12-28.md.

// callOrder is the ORDER BY in the call of an [aggInput] that adds.
type callOrder struct {
	keys []sortKey
	// settled is whether the values are added in the one way that the statement leaves open. A sum of integers that is not settled
	// takes them as they come, and overflows where any order of them does.
	settled bool
}

// bindCallOrder binds the terms of the ORDER BY in the call of the term at on the table t.
func bindCallOrder(b build, t *s4qlpb.CreateTable, of map[string]int, at AggregateTerm) (callOrder, error) {
	var o callOrder
	for i, e := range at.Order {
		k := sortKey{descending: at.Descending[i]}
		var class class
		if e.Kind == stmt.ExprColumn {
			position, ok := of[e.Column.Fold()]
			if !ok {
				return callOrder{}, internalError("a column %v in the ORDER BY of a call that the table %v does not have", e.Column.Value, t.GetTable())
			}
			k.position, class = position, columnClass(t.GetColumns()[position].GetType())
		} else {
			bound, err := b.how.kept.bindExpression(t, b.positions(t), e, b.args, b.limit, b.env)
			if err != nil {
				return callOrder{}, err
			}
			k.item, class = &resultItem{bound: bound}, expressionClass(e, bound)
		}
		if class.several() {
			return callOrder{}, severalIn("ORDER BY", e.Span.Start)
		}
		o.keys = append(o.keys, k)
	}
	return o, nil
}

// orderSums decides for each sum, avg, and total of the aggregate agg over the scan s, which list computes, whether the rows of a
// group can be added in one way only, and refuses the first one that needs that and has it not. One of integers without an ORDER BY
// in its call needs nothing. The names and the types of the select and its conditions are settled by then. inSubquery is
// whether the select is a scalar subquery.
func (b build) orderSums(ctx context.Context, s *scan, list *resultList, agg *Aggregate, inSubquery bool) error {
	if agg == nil || list.aggTerms == nil {
		// In a read-only transaction, the values of a SET are not bound: SQLite refuses the write before it looks at them.
		return nil
	}
	of := b.positions(s.table)
	for i, t := range agg.Aggregates {
		if !t.Aggregate.Adds() {
			continue
		}
		in := &list.aggTerms[i]
		if t.Order == nil && !in.canBeReal(b.how.bugs.callOrderMixed) {
			continue
		}
		indexes, ok, err := b.addsOneWay(ctx, s, of, agg, t)
		if err != nil {
			return err
		}
		if ok {
			b.how.needs(indexes)
			in.order.settled = true
			continue
		}
		if !in.canBeReal(b.how.bugs.callOrderMixed) || b.how.bugs.free(s, list, agg, t, inSubquery) {
			continue
		}
		return &stmt.NotSupportedError{What: openOrder(t), Offset: t.Span.Start}
	}
	return nil
}

// openOrder names the term t of reals whose rows can be added in several ways.
func openOrder(t AggregateTerm) string {
	switch ordered := t.Order != nil; {
	case t.Aggregate == stmt.AggAvg && ordered:
		return "avg of a REAL under an ORDER BY in the call that can tie"
	case t.Aggregate == stmt.AggAvg:
		return "avg of a REAL without ORDER BY in the call"
	case t.Aggregate == stmt.AggTotal && ordered:
		return "total of a REAL under an ORDER BY in the call that can tie"
	case t.Aggregate == stmt.AggTotal:
		return "total of a REAL without ORDER BY in the call"
	case ordered:
		return "sum of a REAL under an ORDER BY in the call that can tie"
	}
	return "sum of a REAL without ORDER BY in the call"
}

// addsOneWay reports whether the rows of a group can be added in one way only by the term t, and gives
// the names of the unique indexes that it needs for that.
func (b build) addsOneWay(ctx context.Context, s *scan, of map[string]int, agg *Aggregate, t AggregateTerm) (indexes []string, ok bool, err error) {
	terms := slices.Concat(t.Order, agg.GroupBy)
	holds := func(position int) bool {
		return slices.ContainsFunc(terms, func(e stmt.Expression) bool { return e.Kind == stmt.ExprColumn && of[e.Column.Fold()] == position })
	}
	argument := resolvedExpression(t.Argument, of)
	if !argument.Random() {
		if slices.ContainsFunc(terms, func(e stmt.Expression) bool { return resolvedExpression(e, of).Equal(argument) }) {
			return nil, true, nil
		}
		if t.Argument.Kind == stmt.ExprColumn && b.pins.has(of[t.Argument.Column.Fold()]) {
			return nil, true, nil
		}
	}
	reads := expressionPositions(t.Argument, of)
	random := t.Argument.Random() || t.Argument.HasSet()
	if !random {
		if reads, err = b.readsBeside(s.table, of, terms, t.Argument); err != nil {
			return nil, false, err
		}
	}
	if !random && !slices.ContainsFunc(reads, func(position int) bool { return !b.fixed(s.table, position, holds) }) {
		return nil, true, nil
	}
	indexes, ok, err = b.tells(ctx, s, holds)
	if err != nil || ok && len(indexes) == 0 || random || s.streams || b.joinsBodies(s) || b.pins.off {
		return indexes, ok, err
	}
	shown, alike, err := b.alike(ctx, s, reads, holds)
	if err != nil {
		return nil, false, err
	}
	indexes, ok = eitherNeeds(indexes, ok, shown, alike)
	return indexes, ok, nil
}

// readsBeside gives the positions of the columns that the argument e reads outside each part of it that is one of the terms and no real,
// which has one value in the rows that tie, bit for bit.
func (b build) readsBeside(t *s4qlpb.CreateTable, of map[string]int, terms []stmt.Expression, e stmt.Expression) ([]int, error) {
	whole := resolvedExpression(e, of)
	for _, term := range terms {
		if term.Kind == stmt.ExprColumn || !resolvedExpression(term, of).Equal(whole) {
			continue
		}
		bound, err := b.how.kept.bindExpression(t, b.positions(t), term, b.args, b.limit, b.env)
		if err != nil {
			return nil, err
		}
		switch expressionClass(term, bound) {
		case classInteger, classText, classBlob:
			return nil, nil
		}
	}
	if e.Kind == stmt.ExprColumn {
		return []int{of[e.Column.Fold()]}, nil
	}
	var positions []int
	for _, o := range e.Operands {
		of, err := b.readsBeside(t, of, terms, o)
		if err != nil {
			return nil, err
		}
		positions = append(positions, of...)
	}
	return positions, nil
}

// canBeReal reports whether a value of the argument can be a real. The planted bug mixed takes one that can be an integer
// too for one that cannot.
func (a aggInput) canBeReal(mixed bool) bool {
	return a.typ != expr.TypeInteger && a.typ != expr.TypeNull && (!mixed || a.typ != expr.TypeNumber)
}

// orderedSums adds the values of the sums, averages, and totals of an [aggregate] in the order of their calls. It holds those
// of the group that it reads in a spool for each call until the group ends, unless the rows come in the order of the call. All are
// charged to the budget of the statement. A nil one is of an aggregate without any.
type orderedSums struct {
	engine *Engine
	// usage is of the values of one group at a time, which give their bytes back when it ends.
	usage *core.SpoolUsage
	// limit is the length limit of the database.
	limit int
	bugs  *bugs
	// calls are by the index of the term.
	calls []orderedCall
	// key is that of the last row.
	key []*s4qlpb.Value
}

// orderedCall is the state of one call of [orderedSums].
type orderedCall struct {
	// asCome is whether the values are added as the rows come, and unread whether nothing has to look at the key for that.
	asCome, unread bool
	// rows is the number of the rows of the group.
	rows int64
	// spool of the values, or nil before the first one that is held, and held whether it has any of the group.
	spool *core.NumberSpool
	held  bool
	// integers is the sum of the values that are held, if none of them is a real, as real says.
	integers sum
	real     bool
}

// orderingSums gives the aggregate a over the rows of src with what its sums need to add in the order of their calls, if it
// has one.
func (b build) orderingSums(ctx context.Context, a *aggregate, src source) (*aggregate, error) {
	if !slices.ContainsFunc(a.terms, func(t aggInput) bool { return len(t.order.keys) > 0 }) {
		return a, nil
	}
	usage := b.how.usage
	if usage == nil {
		usage = &core.SpoolUsage{}
	}
	o := &orderedSums{engine: b.how.e, usage: usage.Repeated(), limit: b.limit, bugs: &a.bugs, calls: make([]orderedCall, len(a.terms))}
	a.sorted = o
	for i, t := range a.terms {
		if len(t.order.keys) == 0 {
			continue
		}
		// The planted bug callOrderIgnored adds the values as they come.
		asCome := !t.order.settled || a.bugs.callOrderIgnored
		if !asCome {
			var err error
			if asCome, err = b.comesInOrder(ctx, src, a.group, t.order); err != nil {
				return nil, err
			}
		}
		o.calls[i].asCome, o.calls[i].unread = asCome, asCome && t.order.short(src, b.limit)
	}
	return a, nil
}

// short reports whether every term is a column of numbers of the one table that the rows of src are of, which cannot fail, and whose records are never over
// the limit.
func (o callOrder) short(src source, limit int) bool {
	s := src.scanned()
	if s == nil || s.join != nil || s.streams {
		// The rows have the columns of every table of a join, and those of a body have any values.
		return false
	}
	for _, k := range o.keys {
		if k.item != nil {
			return false
		}
		switch columnClass(s.table.GetColumns()[k.position].GetType()) {
		case classInteger, classReal:
		default:
			return false
		}
	}
	// The record has the terms, the number of the row, and the argument: at most nine bytes each, and two for the header.
	return 9*(len(o.keys)+2)+2 <= limit
}

// comesInOrder reports whether the rows of src that are of one group by the columns at the positions of group come in the order
// of the call, so that nothing has to sort them. That is so where the key that a scan of one table reads in holds them in it.
func (b build) comesInOrder(ctx context.Context, src source, group []int, o callOrder) (bool, error) {
	if f, ok := src.(*filter); ok {
		src = f.src
	}
	s, ok := src.(*scan)
	if !ok || s.join != nil || s.streams || s.distinct != nil || s.access.end != nil || b.how.bugs.sumReverse || b.list.bugs.groupUnstable {
		// The planted bugs turn the order, or that of the rows.
		return false, nil
	}
	var by []core.KeyColumn
	for _, k := range o.keys {
		if k.item != nil {
			return false, nil
		}
		by = append(by, core.KeyColumn{Position: k.position, Descending: k.descending})
	}
	a := s.access
	if a.atMostOne(s.table) {
		return true, nil
	}
	// same are the columns with one value in the rows of a group.
	var same []condition
	hold := func(position int) {
		same = append(same, condition{position: position, op: stmt.OpEqual, value: null()})
	}
	for _, position := range group {
		hold(position)
	}
	var key []core.KeyColumn
	switch {
	case a.order == sorted:
		// The rows that tie come in the order of the primary key.
		if slices.ContainsFunc(a.by, func(c core.KeyColumn) bool { return !slices.Contains(group, c.Position) }) {
			return false, nil
		}
		key = core.IndexKey(s.table, nil)
	case a.index == "" || b.how.bugs.callOrderByKey:
		// The planted bug takes the rows of every index for those of the primary key.
		key = core.IndexKey(s.table, nil)
	default:
		indexes, err := b.r.indexes(ctx, s.table.GetTable())
		if err != nil {
			return false, err
		}
		i := slices.IndexFunc(indexes, func(ix *s4qlpb.CreateIndex) bool { return ix.GetIndex() == a.index })
		if i < 0 {
			return false, nil
		}
		key = core.IndexKey(s.table, indexes[i])
	}
	if a.order != sorted && !b.how.bugs.callOrderByKey {
		for _, c := range key[:len(a.equal)] {
			hold(c.Position)
		}
	}
	ok, backward := delivers(s.table, key, same, by)
	// The planted bug callOrderTurned leaves the direction out.
	return ok && (backward == a.backward || b.how.bugs.callOrderTurned), nil
}

// of the row by the ORDER BY of the call, in the room of key.
func (o callOrder) of(key, row []*s4qlpb.Value) ([]*s4qlpb.Value, error) {
	key = key[:0]
	for _, k := range o.keys {
		if k.item == nil {
			if err := asked(row[k.position], k.position); err != nil {
				return nil, err
			}
			key = append(key, row[k.position])
			continue
		}
		v, err := k.item.compute(row)
		if err != nil {
			return nil, err
		}
		key = append(key, v)
	}
	return key, nil
}

// keyOf the row for the term at i, or nil for one whose values are added as they come whatever the key. SQLite computes the
// key before the argument.
func (o *orderedSums) keyOf(i int, term aggInput, row []*s4qlpb.Value) ([]*s4qlpb.Value, error) {
	if len(term.order.keys) == 0 || o.calls[i].unread {
		return nil, nil
	}
	key, err := term.order.of(o.key, row)
	if err == nil {
		o.key = key
	}
	return key, err
}

// add the value v of a row with the key of [orderedSums.keyOf] for the term at i, and report whether it is held until the
// group ends. SQLite makes a record of the row to sort it.
func (o *orderedSums) add(ctx context.Context, i int, term aggInput, key []*s4qlpb.Value, v *s4qlpb.Value) (bool, error) {
	if key == nil {
		return false, nil
	}
	c := &o.calls[i]
	if sorterLength(key, []*s4qlpb.Value{v}, nil, true, c.rows) > int64(o.limit) {
		return false, &stepError{err: tooBig()}
	}
	c.rows++
	if c.asCome {
		return false, nil
	}
	if v.HasNull() {
		return true, nil
	}
	if c.spool == nil {
		if o.engine == nil || o.engine.newNumberSpool == nil {
			return false, internalError("missing read spool")
		}
		dirs := make([]bool, len(term.order.keys))
		for i, k := range term.order.keys {
			// The planted bug adds the values from the last to the first.
			dirs[i] = k.descending != o.bugs.sumReverse
		}
		var err error
		if c.spool, err = o.engine.newNumberSpool(dirs, o.usage, o.engine.sortBuffer); err != nil {
			return false, err
		}
	}
	c.held = true
	if v.HasReal() {
		c.real = true
	} else {
		c.integers.addInAnyOrder(v)
	}
	return true, c.spool.Put(ctx, key, v)
}

// finish the sum s of the term at i with the values that are held for it.
func (o *orderedSums) finish(ctx context.Context, i int, s *sum) error {
	if o == nil || !o.calls[i].held {
		return nil
	}
	c := &o.calls[i]
	if !c.real && !c.integers.unsafe {
		// Integers of which no order overflows add up to the same in every one.
		*s = c.integers
		return nil
	}
	for {
		n, ok, err := c.spool.Next(ctx)
		if err != nil || !ok {
			return err
		}
		if n.IsReal {
			s.addRealValue(n.Real)
		} else {
			s.addInteger(n.Integer)
		}
	}
}

// reset lets go of the values of the group.
func (o *orderedSums) reset(ctx context.Context) error {
	if o == nil {
		return nil
	}
	var err error
	held := false
	for i := range o.calls {
		c := &o.calls[i]
		if c.spool != nil {
			err, held = first(err, c.spool.Reset(ctx)), held || c.held
		}
		c.rows, c.held, c.integers, c.real = 0, false, sum{}, false
	}
	if held {
		o.usage.EndRun()
	}
	return err
}
