package engine

import (
	"context"
	"iter"
	"slices"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// SELECT DISTINCT groups the rows of a query by every column of its select list, with the grouping
// operator, [aggregate], and gives the first row of each group. It runs for every such query, also
// where a key in the list makes the rows differ already.
//
// Two rows are equal if their columns are, as a GROUP BY compares them: NULL equals NULL, and the two
// zeros are equal, and the two of one row are an open zero, as [zeroBugs.meet] says. The select list is
// computed for every row before the rows are compared, so an expression that fails on a duplicate
// fails the statement.
//
// The rows reach the operator with equal ones side by side. An access whose key holds them so, as
// [distinct.delivers] says, streams them: a LIMIT stops the scan, and the rows before an error are
// given. Otherwise a spool sorts them, and holds the first row of each group alone.
//
// The order of the rows is that of the ORDER BY, whose terms the select list must hold. The columns
// that it leaves out order the rows that tie, ascending, or as the key of a streaming access holds them.

// distinct is the DISTINCT of a query, or of a scalar subquery.
type distinct struct {
	// offset of DISTINCT in the text.
	offset int
	// table that the positions of the keys are in, with both tables of a join.
	table *s4qlpb.CreateTable
	// firsts are the positions of the first column of each table of a join after the first, in their order.
	// Two tables can have one alias, so the names do not tell them apart.
	firsts []int
	// keys are the columns to compare: the first explicit ones are the terms of the ORDER BY, and the
	// rest the other columns of the select list, each once.
	keys     []distinctKey
	explicit int
	// items of the select list, whose values make up a row, or nil for the one column of a subquery.
	items []resultItem
	// resolved holds the expression of each item that has one, with the positions of its columns in place of
	// their names, so that `a + 1` and `p.a + 1` are one key.
	resolved map[int]stmt.Expression
	// spelled is the planted bug nestedSpellings, and ascending nestedAscending.
	spelled, ascending bool
	// limited is whether a LIMIT counts the rows.
	limited bool
	// union is whether the rows are those of the arms of a compound, which name no column in a message.
	union bool
	// tables are the keys of the tables of the rows, for the order under a LIMIT, or nil.
	tables rowKeys
	// unkeyed is whether the rows come from a body that does not show what tells them apart.
	unkeyed bool
	// extended are the columns of each body that is read as the right of a left join, with the number of the columns before those of
	// the body.
	extended map[int]int
	// terms of the ORDER BY as written, also those that order nothing, for the length of a record.
	terms []distinctKey
	// sources are the columns that the expressions of the list read, or none where the ORDER BY is not the
	// whole list in its order.
	sources []int
	// rows is the number of rows that were compared, for the event of the statement.
	rows int64
}

// distinctKey is a column to compare: that of the table at position, or, for a position of -1, the
// expression of the item of the select list. descending is its direction under the ORDER BY.
type distinctKey struct {
	position, item int
	descending     bool
}

// newDistinct of the select list for the DISTINCT at offset, of the scan s, before its ORDER BY is
// known. A value without a column is the same in every row, so it is no key.
func newDistinct(offset int, s *scan, list *resultList, planted bugs) *distinct {
	t := s.table
	d := &distinct{offset: offset, table: t, items: list.items, resolved: map[int]stmt.Expression{}, spelled: planted.nestedSpellings, ascending: planted.nestedAscending}
	for _, j := range s.join.loops() {
		d.firsts = append(d.firsts, j.width())
	}
	of := columnPositions(t)
	for i, it := range list.items {
		switch {
		case it.position >= 0:
			d.add(distinctKey{position: it.position})
		case it.arithmetic != nil && it.arithmetic.Expression.PerRow():
			d.resolved[i] = d.expression(it.arithmetic.Expression, of)
			if d.computed(d.resolved[i]) < 0 {
				d.keys = append(d.keys, distinctKey{position: -1, item: i})
			}
			for _, position := range expressionPositions(it.arithmetic.Expression, of) {
				if !slices.Contains(d.sources, position) {
					d.sources = append(d.sources, position)
				}
			}
		}
	}
	return d
}

// expressionPositions of the columns of e in the table whose columns are of.
func expressionPositions(e stmt.Expression, of map[string]int) []int {
	var positions []int
	if e.Kind == stmt.ExprColumn {
		positions = append(positions, of[e.Column.Fold()])
	}
	for _, o := range e.Operands {
		positions = append(positions, expressionPositions(o, of)...)
	}
	return positions
}

// add the key of a column, unless it is one already.
func (d *distinct) add(k distinctKey) {
	if d.find(k.position) < 0 {
		d.keys = append(d.keys, k)
	}
}

// find the key of the column at the position of the table, or -1.
func (d *distinct) find(position int) int {
	return slices.IndexFunc(d.keys, func(k distinctKey) bool { return k.position == position })
}

// expression is e with the positions of its columns, which of gives, in place of their names.
func (d *distinct) expression(e stmt.Expression, of map[string]int) stmt.Expression {
	if d.spelled {
		return e
	}
	return resolvedExpression(e, of)
}

// computed finds the key of the expression e, a resolved one, which the select list may hold several times,
// or -1.
func (d *distinct) computed(e stmt.Expression) int {
	return slices.IndexFunc(d.keys, func(k distinctKey) bool { return k.position < 0 && d.resolved[k.item].Equal(e) })
}

// outsideList refuses the first term on a column of the ORDER BY o that the select list does not hold, where the
// terms are those of [distinct.order]. The rows of a subquery of IN without a LIMIT have no order, so that
// drops them.
func (d *distinct) outsideList(o *Order, columns []core.KeyColumn, keys []sortKey) error {
	for _, c := range columns {
		keys = append(keys, sortKey{position: c.Position})
	}
	for _, k := range keys {
		if k.item == nil && d.find(k.position) < 0 {
			return d.outside(o, k.position)
		}
	}
	return nil
}

// order the keys by the ORDER BY o, whose terms, but for those of one value in every row, are the
// columns, or the keys of a sort for one with an expression, as [resultList.orderKeys] gives them.
// It refuses the first term that the select list does not hold.
func (d *distinct) order(o *Order, columns []core.KeyColumn, keys []sortKey) error {
	for _, c := range columns {
		keys = append(keys, sortKey{position: c.Position, descending: c.Descending})
	}
	of := columnPositions(d.table)
	for _, k := range keys {
		if k.item != nil && k.item.arithmetic == nil {
			// A correlated subquery, which the statement is refused for.
			continue
		}
		var at int
		if k.item != nil {
			at = d.computed(d.expression(k.item.arithmetic.Expression, of))
		} else {
			at = d.find(k.position)
		}
		switch {
		case at < 0 && k.item != nil:
			// An expression without a column orders nothing.
			continue
		case at < 0:
			return d.outside(o, k.position)
		case at < d.explicit:
			continue
		}
		key := d.keys[at]
		key.descending = k.descending && (!d.ascending || d.limited)
		d.keys = slices.Insert(slices.Delete(d.keys, at, at+1), d.explicit, key)
		d.explicit++
	}
	return nil
}

// outside refuses the first term of the ORDER BY o on the column at position, which the select list
// does not hold. SQLite takes it, and the order is then that of the row of each group that its plan
// visits first.
func (d *distinct) outside(o *Order, position int) error {
	of := columnPositions(d.table)
	for _, c := range o.Columns {
		if at, ok := of[c.Column.Fold()]; ok && at == position && c.Result == 0 {
			return &stmt.NotSupportedError{Offset: c.Column.Offset, What: "ORDER BY outside the list of SELECT DISTINCT"}
		}
	}
	return internalError("an ORDER BY of the column at %v without a term", position)
}

// orderedAsListed reports whether the terms of the ORDER BY are the items of the select list, in its
// order. It takes any two items that are the same in every row for equal, since SQLite reduces some of them,
// such as `1 is null` to 0, before it compares the lists. So it misses no list that SQLite finds equal,
// and takes some for equal that SQLite does not.
func (d *distinct) orderedAsListed() bool {
	if len(d.terms) != len(d.items) {
		return false
	}
	of := columnPositions(d.table)
	constant := func(it resultItem) bool {
		return it.position < 0 && (it.arithmetic == nil || !it.arithmetic.Expression.PerRow())
	}
	for i, term := range d.terms {
		it, by := d.items[i], resultItem{position: term.position}
		if term.position < 0 {
			by = d.items[term.item]
		}
		if constant(it) && constant(by) {
			continue
		}
		if it.position != by.position || constant(it) || constant(by) {
			return false
		}
		if it.position < 0 && !resolvedExpression(it.arithmetic.Expression, of).Equal(resolvedExpression(by.arithmetic.Expression, of)) {
			return false
		}
	}
	return true
}

// place the items of the select list in the rows that the operator gives, which hold the keys.
func (d *distinct) place() {
	for i := range d.items {
		it := &d.items[i]
		switch it.key = -1; {
		case it.position >= 0:
			it.key = d.find(it.position)
		case it.arithmetic != nil:
			it.key = d.computed(d.resolved[i])
		}
	}
}

// tooMany refuses more keys than a spool can sort by.
func (d *distinct) tooMany() error {
	if len(d.keys) > core.MaxSpoolKeys {
		if d.union {
			return &stmt.NotSupportedError{What: "UNION of more than 999 columns", Offset: d.offset}
		}
		return &stmt.NotSupportedError{What: "SELECT DISTINCT of more than 999 columns", Offset: d.offset}
	}
	return nil
}

// totalDistinct refuses the LIMIT l of the DISTINCT d of the rows of s unless the ORDER BY leaves no two distinct
// rows tied. It does not if it holds every key, or if it holds the primary key, or the columns of a unique index
// without NULL, of each table that the keys it leaves out read, and for a body on the right of a left join also those of the
// tables before it. A column that a condition pins counts as one of the ORDER BY, and a key that reads only
// columns of tables that are the same in all rows that tie, as [build.fixed] says, needs nothing.
func (b build) totalDistinct(ctx context.Context, s *scan, d *distinct, l *Limit) error {
	if l == nil {
		return nil
	}
	if !d.union && d.explicit < len(d.keys) {
		if s.streams {
			// What tells the rows of a body apart does so for each of its columns.
			if indexes, ok := b.level.apart(d.orders, b.pins); ok {
				b.how.needs(indexes)
				return nil
			}
		}
		var err error
		if d.tables, err = b.keysOf(ctx, s); err != nil {
			return err
		}
	}
	return d.total(b, l, !s.streams && !b.joinsBodies(s))
}

// orders reports whether the ORDER BY of the DISTINCT has the column at position.
func (d *distinct) orders(position int) bool {
	at := d.find(position)
	return at >= 0 && at < d.explicit
}

// total is the rule of [build.totalDistinct], once the keys of the tables are known. tables reports whether every row is
// of tables, and none of a body.
func (d *distinct) total(b build, l *Limit, tables bool) error {
	if d.union {
		var by []int
		for _, k := range d.keys[:d.explicit] {
			by = append(by, k.position)
		}
		return totalCompound(len(d.items), by, l)
	}
	alone := b
	alone.pins = pins{off: true, bugs: b.pins.bugs}
	indexes, tied := d.ties(alone, false)
	if tied || len(indexes) > 0 {
		shown, more := d.ties(b, tables)
		var ok bool
		indexes, ok = eitherNeeds(indexes, !tied, shown, !more)
		tied = !ok
	}
	switch {
	case !tied:
		b.how.needs(indexes)
		return nil
	case len(d.terms) > 0:
		return &stmt.NotSupportedError{What: "LIMIT on SELECT DISTINCT under an ORDER BY that can tie", Offset: l.Offset}
	}
	return &stmt.NotSupportedError{What: "LIMIT on SELECT DISTINCT without ORDER BY", Offset: l.Offset}
}

// ties reports whether two rows of the DISTINCT that its ORDER BY and the pins of b tie can differ, or else gives the
// unique indexes that say so. fixes is whether the columns that [build.fixed] says are the same in them count.
func (d *distinct) ties(b build, fixes bool) (indexes []string, tied bool) {
	of := columnPositions(d.table)
	for _, k := range d.keys[d.explicit:] {
		read := []int{k.position}
		if k.position < 0 {
			read = expressionPositions(d.items[k.item].arithmetic.Expression, of)
		}
		// A row without a match has the NULLs that the key of a body can have, or the body has no key. The rows before it
		// tell the two apart.
		apart := func(position int) bool {
			before, ok := d.extended[position]
			return !ok || !slices.ContainsFunc(primaryKey(d.table), func(k int) bool { return k < before && !d.orders(k) })
		}
		read = slices.DeleteFunc(read, func(position int) bool {
			if fixes && b.fixed(d.table, position, d.orders) {
				return true
			}
			if !apart(position) {
				return false
			}
			by, held := d.tables.at(position).apart(d.orders, b.pins)
			for i := 0; b.how.bugs.orderDistinctAny && !held && i < len(d.tables); i++ {
				// The planted bug.
				by, held = d.tables[i:i+1].apart(d.orders, b.pins)
			}
			indexes = append(indexes, by...)
			return held
		})
		tied = tied || d.unkeyed || slices.ContainsFunc(read, func(position int) bool {
			return !apart(position) || slices.ContainsFunc(d.primaryOf(position), func(key int) bool { return !d.orders(key) && !b.pins.has(key) })
		})
	}
	return indexes, tied
}

// primaryOf gives the positions of the primary key of the table that has the column at position, or those of the
// first unique index without NULL that the select list holds, if it does not hold the key.
func (d *distinct) primaryOf(position int) []int {
	if tables := d.tables.at(position); len(tables) > 0 {
		var key []int
		for _, t := range tables {
			set, listed := t.held(func(position int) bool { return d.find(position) >= 0 })
			if !listed {
				set = t.sets[0]
			}
			key = append(key, set.columns...)
		}
		return key
	}
	table := func(i int) int {
		n, _ := slices.BinarySearch(d.firsts, i+1)
		return n
	}
	var key []int
	for _, k := range primaryKey(d.table) {
		if table(k) == table(position) {
			key = append(key, k)
		}
	}
	return key
}

// delivers reports whether a scan in the order of the key, for a filter of the conditions, gives
// equal rows side by side and in the order of the ORDER BY, and whether it reads backward for that
// order. The columns that the conditions pin order
// nothing. After the terms of the ORDER BY, the key must hold the other columns of the select list, in any
// order, or the select list must hold the whole primary key, which leaves no two rows equal.
func (d *distinct) delivers(t *s4qlpb.CreateTable, key []core.KeyColumn, conditions []condition) (ok, backward bool) {
	var by []core.KeyColumn
	left := map[int]bool{}
	computed := false
	for i, k := range d.keys {
		switch {
		case k.position >= 0 && pinOf(t, k.position, conditions) != nil:
		case k.position >= 0:
			left[k.position] = true
			if i < d.explicit {
				by = append(by, core.KeyColumn{Position: k.position, Descending: k.descending})
			}
		case i < d.explicit:
			return false, false
		default:
			computed = true
		}
	}
	if ok, backward = delivers(t, key, conditions, by); !ok {
		return false, false
	}
	unique := map[int]bool{}
	for _, position := range primaryKey(t) {
		if pinOf(t, position, conditions) == nil {
			unique[position] = true
		}
	}
	for _, c := range key {
		if len(unique) == 0 || !left[c.Position] && pinOf(t, c.Position, conditions) == nil {
			break
		}
		delete(left, c.Position)
		delete(unique, c.Position)
	}
	return len(unique) == 0 || len(left) == 0 && !computed, backward
}

// placeDistinct places the rows of the access a, a scan by the key for a filter of the conditions, as
// [orderBy.place] does for an ORDER BY.
func (o orderBy) placeDistinct(t *s4qlpb.CreateTable, key []core.KeyColumn, conditions []condition, a access) access {
	ok, backward := o.distinct.delivers(t, key, conditions)
	if !ok {
		return o.sortDistinct(t, a)
	}
	a.order, a.backward = delivered, backward
	return a
}

// sortDistinct leaves the sort of the rows of the access a to the spool of [distinctRows], as
// [orderBy.sort] does to the storage.
func (o orderBy) sortDistinct(t *s4qlpb.CreateTable, a access) access {
	a.backward = false
	if a.order = sorted; a.atMostOne(t) || len(o.distinct.keys) == 0 {
		a.order = delivered
	}
	return a
}

// distinctRows are the rows that the [aggregate] of a DISTINCT groups. Each holds the keys alone, in
// their order.
type distinctRows struct {
	source
	d     *distinct
	limit int
	// sort is whether a spool sorts the rows, by dirs, and keeps the first n of them under a LIMIT.
	sort    bool
	dirs    []bool
	limited bool
	n       int64
	engine  *Engine
	usage   *core.SpoolUsage
	// signed is whether a key can be -0.0.
	signed bool
	// arrives is whether the rows come in the order in which the first of each came.
	arrives bool
	// bugs planted in the engine, for the tests of this package.
	bugs bugs
}

// arrives reports whether the rows of the DISTINCT of the level have to come in the order in which the first of each came: it is a body, and
// the order of its rows tells which stands for a group, of which SQLite computes a column, as [level.computesGroups] says.
func (l *level) arrives(d *distinct) bool {
	if l == nil || l.last || d.union || d.items == nil || l.query.Select.OrderBy != nil {
		return false
	}
	root := l
	for root.around != nil {
		root = root.around
	}
	return slices.ContainsFunc(root.each(), (*level).computesGroups)
}

// distinctRows groups the rows of src, whose scan has its access: the first row of each group, as the
// keys of d, in the order of the ORDER BY.
func (b build) distinctRows(ctx context.Context, src source, d *distinct, limited bool, n int64) (source, error) {
	s := src.scanned()
	s.distinct = d
	r := &distinctRows{source: src, d: d, limit: b.limit, sort: s.access.order == sorted, limited: limited, n: n, engine: b.how.e, usage: b.how.usage, bugs: b.how.bugs}
	r.signed = slices.ContainsFunc(d.keys, func(k distinctKey) bool {
		if k.position < 0 {
			return b.signed(s, d.items[k.item].arithmetic.Expression)
		}
		return b.signedAt(s, k.position)
	})
	r.arrives = r.sort && b.level.arrives(d)
	group := make([]int, len(d.keys))
	for i, k := range d.keys {
		group[i] = i
		r.dirs = append(r.dirs, k.descending)
	}
	if b.how.bugs.distinctUnsorted {
		// The planted bug finds only the duplicates that come side by side.
		r.sort = false
	}
	if b.how.bugs.distinctLastLeftOut && len(group) > 1 {
		// The planted bug compares the other columns alone.
		group = group[:len(group)-1]
	}
	dropped, err := b.dropsDistinct(ctx, s, d)
	if err != nil {
		return nil, err
	}
	if dropped {
		r.bugs.distinctEveryRow = true
		return r, nil
	}
	a := &aggregate{src: r, group: group, firstRow: true, signed: r.signed, bugs: b.how.bugs}
	if d.union && b.how.bugs.unionNulls {
		r.bugs.distinctNulls, a.bugs.distinctNulls = true, true
	}
	// The planted bug distinctNulls compares as groupNull does.
	a.bugs.groupNull = a.bugs.groupNull || a.bugs.distinctNulls
	return a, nil
}

// dropsDistinct reports whether a planted bug takes the rows of the scan s for distinct already, by a
// key that does not make them so.
func (b build) dropsDistinct(ctx context.Context, s *scan, d *distinct) (bool, error) {
	if b.how.bugs.distinctSubquery && d.items == nil || (b.how.bugs.unionKeeps || b.how.bugs.unionWithinArms) && d.union {
		return true, nil
	}
	if key := primaryKey(s.table); b.how.bugs.keyDistinctPart && s.join == nil && len(key) > 1 && slices.ContainsFunc(d.keys, func(k distinctKey) bool { return k.position == key[0] }) {
		return true, nil
	}
	if b.how.bugs.distinctKeyDropsJoin && s.join != nil && slices.ContainsFunc(d.keys, func(k distinctKey) bool {
		return k.position >= 0 && slices.Contains(d.primaryOf(k.position), k.position)
	}) {
		return true, nil
	}
	if b.how.bugs.distinctIndexUnique && s.join == nil {
		cis, err := b.r.indexes(ctx, s.table.GetTable())
		if err != nil {
			return false, err
		}
		for _, ix := range cis {
			if !slices.ContainsFunc(indexKey(s.table, ix)[:len(ix.GetColumns())], func(position int) bool { return d.find(position) < 0 }) {
				return true, nil
			}
		}
	}
	return false, nil
}

func (r *distinctRows) columns() []Column {
	return make([]Column, len(r.d.keys))
}

func (r *distinctRows) rows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	if r.sort {
		return cursorRows(r.spooled(ctx))
	}
	return passRows(ctx, r)
}

func (r *distinctRows) below() source { return r.source }

func (r *distinctRows) pass(context.Context) (passing, error) {
	var sequence int64
	return rowWork(func(row []*s4qlpb.Value) ([]*s4qlpb.Value, verdict, error) {
		key, err := r.key(row, sequence)
		if err != nil {
			return nil, goOn, err
		}
		if sequence++; r.bugs.distinctLimitFirst && r.limited && sequence == r.n {
			// The planted bug counts every row against the LIMIT.
			return key, enough, nil
		}
		return key, goOn, nil
	}), nil
}

// spooled is the cursor of the rows that a spool sorts.
func (r *distinctRows) spooled(ctx context.Context) *spoolCursor {
	readAhead(r.source, everyRow)
	rows := bufferedSpool(ctx, r.source, r.engine, r.usage, r.dirs, r.put)
	if !r.arrives {
		return rows
	}
	// Each has the number of its arrival after it.
	return bufferedSpool(ctx, rowSequence(cursorRows(rows)), r.engine, r.usage, []bool{false}, func(ctx context.Context, s *core.ReadSpool, row []*s4qlpb.Value, _ int64) error {
		n := len(row) - 1
		return s.Put(ctx, row[n:], row[:n:n])
	})
}

// rowSequence is a source of rows alone.
type rowSequence iter.Seq2[[]*s4qlpb.Value, error]

func (r rowSequence) rows(context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	return iter.Seq2[[]*s4qlpb.Value, error](r)
}

// key of the row, the number sequence of those that are compared. It computes the expressions of the
// select list in the order of the text.
func (r *distinctRows) key(row []*s4qlpb.Value, sequence int64) ([]*s4qlpb.Value, error) {
	d := r.d
	key := make([]*s4qlpb.Value, len(d.keys))
	var out []*s4qlpb.Value
	for i := range d.items {
		v, err := d.items[i].groupValue(row)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	for i, k := range d.keys {
		if k.position >= 0 {
			key[i] = row[k.position]
			if err := asked(key[i], k.position); err != nil {
				return nil, err
			}
		} else {
			key[i] = out[k.item]
		}
	}
	if d.items == nil {
		out = key
	}
	// SQLite makes a record of the row to compare it, but not where a key or an index keeps the rows
	// apart. Where it sorts, the record is longer: it holds the columns that the expressions read, or
	// each term of the ORDER BY beside the row, and the number of the row. So a row between the
	// shortest and the longest fails by SQLite's plan alone.
	grouped, sorted := slices.Clone(out), slices.Clone(out)
	for _, position := range d.sources {
		// SQLite groups in place of a DISTINCT for such an ORDER BY, and its record has these columns.
		grouped = append(grouped, row[position])
	}
	for _, k := range d.terms {
		if k.position >= 0 {
			sorted = append(sorted, row[k.position])
		} else {
			sorted = append(sorted, out[k.item])
		}
	}
	if max(sorterLength(grouped, nil, nil, true, sequence), sorterLength(sorted, nil, nil, true, sequence)) > int64(r.limit) {
		return nil, &stepError{err: tooBig()}
	}
	d.rows++
	return key, nil
}

// put the row in the spool, unless it holds a row with the same key. Equal values are the same but for 0.0 and -0.0, of
// which that row then has an open zero.
func (r *distinctRows) put(ctx context.Context, s *core.ReadSpool, row []*s4qlpb.Value, sequence int64) error {
	key, err := r.key(row, sequence)
	if err != nil {
		return err
	}
	if r.bugs.distinctLimitFirst && r.limited && sequence >= r.n {
		return nil
	}
	by := r.compared(key)
	if !r.bugs.distinctEveryRow && (!r.bugs.distinctEvicts || !r.limited) && (!r.bugs.distinctNulls || !slices.ContainsFunc(key, (*s4qlpb.Value).HasNull)) {
		// The planted bugs of the condition put a duplicate in the spool.
		held, err := s.Held(ctx, by)
		if err != nil {
			return err
		}
		switch {
		case held && r.signed && slices.ContainsFunc(key, isZero):
			return s.Replace(ctx, by, func(row []*s4qlpb.Value) []*s4qlpb.Value {
				if !r.bugs.meetRow(row, key, !r.d.union && r.bugs.distinctZeroFirst || r.d.union && r.bugs.unionZeroFirst) {
					return nil
				}
				return row
			})
		case held:
			return nil
		}
	}
	if r.limited {
		if keep, err := s.Candidate(ctx, by, r.n); err != nil || !keep {
			return err
		}
	}
	// The spool holds the values of a row in Go, which can be parts of longer ones.
	key = cloneValues(key)
	by = r.compared(key)
	if r.arrives {
		key = append(slices.Clip(key), integerValue(sequence))
	}
	return s.Put(ctx, by, key)
}

// compared gives the values of the row key by which the spool finds it.
func (r *distinctRows) compared(key []*s4qlpb.Value) []*s4qlpb.Value {
	if r.bugs.distinctLastLeftOut && len(key) > 1 {
		return append(slices.Clone(key[:len(key)-1]), null())
	}
	return key
}

// firstRows is the work of an [aggregate] that gives the first row of each group: as soon as it arrives, so that a LIMIT stops
// the source there, or once its last has arrived where the first has a zero and another can have the other one.
type firstRows struct {
	a *aggregate
	// first is a copy of the first row of the last group, once a row was found, and held that row until the last of the
	// group, or nil.
	first, held []*s4qlpb.Value
	found       bool
}

func (f *firstRows) row(row []*s4qlpb.Value) ([]*s4qlpb.Value, verdict, error) {
	if f.found {
		same, err := f.a.sameGroup(f.first, row)
		if err != nil {
			return f.end(err)
		}
		if same {
			if f.held != nil {
				f.a.bugs.meetRow(f.held, row, f.a.bugs.distinctZeroFirst)
			}
			return nil, goOn, nil
		}
		if held := f.held; held != nil {
			// The next call has the same row, and begins the next group.
			f.held, f.found = nil, false
			return held, again, nil
		}
	}
	f.first, f.found = f.first[:0], true
	for _, v := range row {
		f.first = append(f.first, cloneValue(v))
	}
	if f.a.signed && slices.ContainsFunc(row, isZero) {
		f.held = slices.Clone(f.first)
		return nil, goOn, nil
	}
	return row, goOn, nil
}

func (f *firstRows) end(err error) ([]*s4qlpb.Value, verdict, error) {
	held := f.held
	f.held = nil
	return held, goOn, err
}

func (f *firstRows) close() {}

// listed gives the projection with a [ResultColumn] for each column of its select list.
func (p *Project) listed() *Project {
	if p.Results != nil {
		return p
	}
	project := *p
	project.Star, project.Columns = false, nil
	if p.Star {
		project.Results = []ResultColumn{{Star: true}}
	}
	for _, name := range p.Columns {
		project.Results = append(project.Results, ResultColumn{Column: name})
	}
	return &project
}

// orderDistinct gives d its order, as [distinct.order] does, and the items of the list their places in
// its rows. It keeps the refusal of a term outside the list until every name is looked up. The
// planted bug taken drops the refusal.
func (r *resultList) orderDistinct(d *distinct, o *Order, columns []core.KeyColumn, keys []sortKey, taken bool) error {
	err := d.order(o, columns, keys)
	if e, ok := err.(*stmt.NotSupportedError); ok {
		if r.outside, err = e, nil; taken {
			// The planted bug orders by the terms before it.
			r.outside = nil
		}
	}
	if err != nil {
		return err
	}
	if o != nil {
		of := columnPositions(d.table)
		for _, c := range o.Columns {
			term := distinctKey{position: of[c.Column.Fold()]}
			if c.Result != 0 {
				if term.item, err = r.item(c.Result); err != nil {
					return err
				}
				term.position = -1
			}
			d.terms = append(d.terms, term)
		}
	}
	if !d.orderedAsListed() {
		d.sources = nil
	}
	d.place()
	return d.tooMany()
}

// nameDistinct sets up the DISTINCT of a scalar subquery once its names are looked up: its one column
// is the only key.
func (in *inner) nameDistinct() error {
	d := &distinct{offset: in.project.DistinctAt, table: in.s.table, limited: in.limit != nil}
	if in.project.Star {
		for position := range in.s.table.GetColumns() {
			d.add(distinctKey{position: position})
		}
	} else if in.position >= 0 {
		d.add(distinctKey{position: in.position})
	}
	by := slices.DeleteFunc(slices.Clone(in.by.columns), func(c core.KeyColumn) bool { return c.Position < 0 })
	for _, c := range by {
		d.terms = append(d.terms, distinctKey{position: c.Position})
	}
	err := d.order(in.order, by, nil)
	if e, ok := err.(*stmt.NotSupportedError); ok {
		in.outside, err = e, nil
	}
	in.by.columns, in.by.distinct = nil, d
	return err
}
