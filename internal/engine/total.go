package engine

import (
	"context"
	"maps"
	"slices"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// The order under a LIMIT must be total, a trial agreed on 2026-11-30: a LIMIT, of a select or of a
// scalar subquery, is refused unless its ORDER BY leaves no two rows tied, so that the rows that it
// gives are the same on every run and on every instance, whichever way the engine reads them. A
// LIMIT without ORDER BY is an order that ties every row. The conditions can complete an order, and rows
// can tie that show the same: those are the two rules in pins.go.
//
// The rule is decided from the text and the schema, never from the rows: an ORDER BY is total if its
// columns hold, for each table, every column of the primary key, or every column of one constraint of
// uniqueness or of one unique index of which no column takes NULL, in any place and in either direction.
// Rows with NULL in a unique column are distinct, so a unique column that takes NULL can tie, and the
// columns of the key must follow it. The indexes are those of the transaction of the statement, so the
// statement is refused once a unique index that it needs is dropped.
// LIMIT 0 needs an order as any other.
// A term of an ORDER BY is a column or the alias of a result column: the alias of a plain column counts as
// that column, and the alias of an expression counts as no column, so an expression never makes an order total,
// but for the number of a row_number over the rows of the statement; see [resultList.numbersRows].
//
// [build.keysOf] finds the keys, and [rowKeys.apart] is the rule, which every order that has to be total asks:
// that of a LIMIT, of a select, a subquery, or a body, and that of the window of a row_number.
// [build.total] applies the rule for groups and [build.totalOrder] for ordinary rows. The build checks it once
// SQLite would have given every error of the statement that comes before its rows, and after s4ql's other
// refusals of the statement: the types of its values and the argument of its LIMIT; see [build.ordered] and
// [build.change]. The subqueries come first, in the order of the text, and then the select.

// rowKeys are what tells the rows of a scan apart: the keys of each of its tables. A row of a join is that of
// one row of each table, or of none in a left join, whose columns are then NULL.
type rowKeys []tableKeys

// tableKeys are the sets of columns of a table of which no two of its rows have the same values, without
// NULL: its primary key first, and then those of its indexes, in the order of [reader.indexes].
type tableKeys struct {
	// from and to are the positions of the columns that the rows of the table decide, up to but not to, in the
	// rows of the scan.
	from, to int
	sets     []uniqueSet
	// nullable are the unique sets of which a column takes NULL, by the positions of those columns. Such a set
	// tells apart the rows alone in which none of them is NULL, as in those of a condition that pins them.
	nullable []nullableSet
}

// nullableSet is a set of [tableKeys] with columns that take NULL, at the positions of nulls.
type nullableSet struct {
	uniqueSet
	nulls []int
}

// joinsBodies reports whether the scan s is a join with a body among its items.
func (b build) joinsBodies(s *scan) bool {
	return s.join != nil && b.level != nil && b.level.items != nil
}

// keysOf the scan s: those of its tables, or, for the rows of a body, those that the body shows. It is nil for a join of
// a body that does not show what tells its rows apart.
func (b build) keysOf(ctx context.Context, s *scan) (rowKeys, error) {
	if s.streams {
		return b.level.keys, nil
	}
	if s.join == nil {
		return keysOfTables(ctx, b.r, b.how.bugs, s.table)
	}
	if b.joinsBodies(s) {
		return b.level.keysOfItems(ctx, b.r, b.how.bugs)
	}
	tables := []*s4qlpb.CreateTable{s.join.first().outer.table}
	for _, l := range s.join.loops() {
		tables = append(tables, l.inner.table)
	}
	return keysOfTables(ctx, b.r, b.how.bugs, tables...)
}

// keysOfItems of a join, whose columns follow each other in its rows: those of each table and of each body, or nil if a
// body does not show what tells its rows apart.
func (l *level) keysOfItems(ctx context.Context, r reader, bugs bugs) (rowKeys, error) {
	if l.unkeyed {
		return nil, nil
	}
	var all rowKeys
	first := 0
	for i := range l.items {
		it := &l.items[i]
		keys := it.keys
		if it.from == nil {
			var err error
			if keys, err = keysOfTables(ctx, r, bugs, it.table); err != nil {
				return nil, err
			}
		} else if keys == nil {
			keys = rowKeys{{to: it.width(), sets: []uniqueSet{it.given(primaryKey(it.from))}}}
		}
		all, first = append(all, keys.moved(first)...), first+it.width()
	}
	return all, nil
}

// moved gives the keys in rows that have so many columns before those of the scan.
func (k rowKeys) moved(columns int) rowKeys {
	sets := func(sets []uniqueSet) []uniqueSet {
		var all []uniqueSet
		for _, s := range sets {
			to := uniqueSet{index: s.index, zeros: s.zeros}
			for _, position := range s.columns {
				to.columns = append(to.columns, position+columns)
			}
			all = append(all, to)
		}
		return all
	}
	var all rowKeys
	for _, t := range k {
		of := tableKeys{from: t.from + columns, to: t.to + columns, sets: sets(t.sets)}
		for _, s := range t.nullable {
			nulls := sets([]uniqueSet{{columns: s.nulls}})[0].columns
			of.nullable = append(of.nullable, nullableSet{uniqueSet: sets([]uniqueSet{s.uniqueSet})[0], nulls: nulls})
		}
		all = append(all, of)
	}
	return all
}

// keysOfTables whose columns follow each other in the rows of a scan.
func keysOfTables(ctx context.Context, r reader, bugs bugs, tables ...*s4qlpb.CreateTable) (rowKeys, error) {
	var keys rowKeys
	at := 0
	for _, t := range tables {
		sets, err := uniqueSets(ctx, r, t)
		if err != nil {
			return nil, err
		}
		if sets, err = bugs.plantSets(ctx, r, t, sets); err != nil {
			return nil, err
		}
		of := tableKeys{from: at, to: at + len(t.GetColumns())}
		for _, set := range sets {
			var nulls []int
			for i, position := range set.columns {
				if t.GetColumns()[position].GetNullable() && !slices.Contains(t.GetPrimaryKey(), uint32(position)) {
					nulls = append(nulls, position+at)
				}
				set.columns[i] += at
			}
			if nulls != nil && !bugs.orderNullable {
				of.nullable = append(of.nullable, nullableSet{uniqueSet: set, nulls: nulls})
				continue
			}
			of.sets = append(of.sets, set)
		}
		keys, at = append(keys, of), of.to
	}
	return keys, nil
}

// apart reports whether columns tell the rows of every table apart, where holds reports whether the column at a
// position is one of them, and pins are those that conditions pin, which count too. It gives the names of the unique
// indexes that it needs for that: not one of a table of which they have another set too.
func (k rowKeys) apart(holds func(position int) bool, pins pins) (indexes []string, ok bool) {
	for _, t := range k {
		held := slices.DeleteFunc(slices.Clone(t.sets), func(s uniqueSet) bool { return !pins.hold(s, holds) })
		for _, s := range t.nullable {
			// Two rows can have NULL in a column that the order alone has, and none has it in one that a condition pins.
			if pins.hold(s.uniqueSet, holds) && (pins.bugs.pinNullable || !slices.ContainsFunc(s.nulls, func(position int) bool { return !pins.has(position) })) {
				held = append(held, s.uniqueSet)
			}
		}
		if len(held) == 0 {
			return nil, false
		}
		if len(held) == 1 && held[0].index != "" {
			indexes = append(indexes, held[0].index)
		}
		if len(t.sets) == 1 && t.sets[0].index != "" && (len(held) > 1 || held[0].index != t.sets[0].index) {
			// A body that shows this set without NULL alone tells its rows apart by another only as long as it is there.
			indexes = append(indexes, t.sets[0].index)
		}
	}
	return indexes, len(k) > 0
}

// needs keeps the names of the unique indexes for the event of the statement, which is refused without any one
// of them.
func (r reading) needs(indexes []string) {
	if r.ordered == nil {
		return
	}
	for i, index := range indexes {
		if i > 0 && r.bugs.orderFirstNamed {
			break
		}
		if !slices.Contains(*r.ordered, index) {
			*r.ordered = append(*r.ordered, index)
		}
	}
}

// eitherNeeds gives the indexes that a statement needs that one of two ways decides, each with those that it needs itself:
// without an index that both need, neither does.
func eitherNeeds(a []string, aOK bool, b []string, bOK bool) (indexes []string, ok bool) {
	switch {
	case !aOK:
		return b, bOK
	case !bOK:
		return a, true
	}
	return slices.DeleteFunc(slices.Clone(a), func(index string) bool { return !slices.Contains(b, index) }), true
}

// at gives the keys of the table whose rows decide the column at the position. In a body that is a join, each
// table can.
func (k rowKeys) at(position int) rowKeys {
	return slices.DeleteFunc(slices.Clone(k), func(t tableKeys) bool { return position < t.from || t.to <= position })
}

// tells reports whether columns tell the rows of the scan apart, where holds reports whether the column at a
// position is one of them, beside those that the conditions pin, and gives the names of the unique indexes that it
// needs for that.
func (b build) tells(ctx context.Context, s *scan, holds func(position int) bool) (indexes []string, ok bool, err error) {
	if s.streams {
		indexes, ok = b.level.apart(holds, b.pins)
		return indexes, ok, nil
	}
	if b.joinsBodies(s) && b.level.unkeyed {
		return nil, false, nil
	}
	all := uniqueSet{columns: primaryKey(s.table)}
	all.zeros = b.joinsBodies(s) && slices.ContainsFunc(all.columns, func(position int) bool { return !oneSpelling(s.table.GetColumns()[position].GetType()) })
	key := b.pins.hold(all, holds)
	if key && !b.joinsBodies(s) {
		return nil, true, nil
	}
	// The key of a body can be a set of an index, which its own keys name.
	keys, err := b.keysOf(ctx, s)
	if err != nil {
		return nil, false, err
	}
	indexes, ok = b.how.bugs.apartAny(keys, holds, b.pins)
	return indexes, ok || key, nil
}

// held gives the first set of the table of which holds has every column, or false if there is none.
func (t tableKeys) held(holds func(position int) bool) (uniqueSet, bool) {
	i := slices.IndexFunc(t.sets, func(s uniqueSet) bool { return s.held(holds) })
	if i < 0 {
		return uniqueSet{}, false
	}
	return t.sets[i], true
}

// held reports whether holds has every column of the set.
func (s uniqueSet) held(holds func(position int) bool) bool {
	return !slices.ContainsFunc(s.columns, func(position int) bool { return !holds(position) })
}

// positionsIn reports whether one of the columns by is at a position.
func positionsIn(by []core.KeyColumn) func(position int) bool {
	return func(position int) bool {
		return slices.ContainsFunc(by, func(c core.KeyColumn) bool { return c.Position == position })
	}
}

// shownBy gives the keys of the table in the rows of a select list of width columns, where at gives the place of a
// column there, or -1: the sets of which the list shows every column.
func (t tableKeys) shownBy(at func(position int) int, width int, bugs bugs) tableKeys {
	shown := func(sets []uniqueSet) []uniqueSet {
		var all []uniqueSet
		for _, s := range sets {
			some := bugs.orderPartShown && s.index != "" && slices.ContainsFunc(s.columns, func(position int) bool { return at(position) >= 0 })
			if !some && !s.held(func(position int) bool { return at(position) >= 0 }) {
				continue
			}
			in := uniqueSet{index: s.index, zeros: s.zeros}
			for _, position := range s.columns {
				if at(position) >= 0 {
					in.columns = append(in.columns, at(position))
				}
			}
			all = append(all, in)
		}
		return all
	}
	of := tableKeys{to: width, sets: shown(t.sets)}
	for _, s := range t.nullable {
		if in := shown([]uniqueSet{s.uniqueSet}); in != nil {
			set := nullableSet{uniqueSet: in[0]}
			for _, position := range s.nulls {
				set.nulls = append(set.nulls, at(position))
			}
			of.nullable = append(of.nullable, set)
		}
	}
	return of
}

// totalOrder refuses the LIMIT l of a query of the scan s, whose ORDER BY has the columns by, or none
// for a query without ORDER BY, unless the order is total by the keys of the scan, as the comment above says: "not supported",
// at the count of the LIMIT. It is nil for a query without LIMIT, l nil.
func (b build) totalOrder(ctx context.Context, s *scan, by []core.KeyColumn, l *Limit) error {
	if l == nil {
		return nil
	}
	indexes, ok, err := b.tells(ctx, s, positionsIn(by))
	if err != nil {
		return err
	}
	if !ok || len(indexes) > 0 {
		shown, alike, err := b.decided(ctx, s, positionsIn(by))
		if err != nil {
			return err
		}
		indexes, ok = eitherNeeds(indexes, ok, shown, alike)
	}
	if ok {
		b.how.needs(indexes)
		return nil
	}
	what := "LIMIT under an ORDER BY that can tie"
	switch {
	case s.join.count() > 0:
		what = "LIMIT on a join without ORDER BY on all primary keys"
	case by == nil:
		what = "LIMIT without ORDER BY"
	}
	return &stmt.NotSupportedError{Offset: l.Offset, What: what}
}

func holdsPrimaryKey(t *s4qlpb.CreateTable, by []core.KeyColumn) bool {
	for _, position := range t.GetPrimaryKey() {
		if !slices.ContainsFunc(by, func(c core.KeyColumn) bool { return c.Position == int(position) }) {
			return false
		}
	}
	return true
}

// totalSubqueries refuses the first subquery, in the order of the text, whose LIMIT is not under a total order,
// as [build.totalOrder] says, once the names of each are looked up.
func (b build) totalSubqueries(ctx context.Context) error {
	for _, in := range b.subs.all() {
		if in.s == nil || in.set != nil {
			// The build of the subquery of IN has checked it.
			continue
		}
		if in.exists {
			// A LIMIT of 1 or more leaves a row wherever there is one, and one of 0 leaves none, whatever the order.
			continue
		}
		if in.lateral != nil {
			if err := in.lateral.checked.totalSubqueries(ctx); err != nil {
				return err
			}
			continue
		}
		b.list, b.pins, b.shown = in.list, b.how.bugs.pinsOf(in.conditions), []int{in.position}
		if err := b.orderSums(ctx, in.s, in.list, in.agg, true); err != nil {
			return err
		}
		if in.stands && !b.how.bugs.tiedStandIn {
			// A column of the statement around the subquery has one value for its run, by rule 2.
			b.shown = []int{}
		}
		if d := in.by.distinct; d != nil {
			if err := b.totalDistinct(ctx, in.s, d, in.limit); err != nil {
				return err
			}
			continue
		}
		// An alias in its select list comes only with an aggregate, whose order this does not judge.
		if err := b.total(ctx, in.by, in.s, in.by.columns, in.limit); err != nil {
			return err
		}
	}
	return nil
}

// total checks a limit against just the explicit ORDER BY. The scan's
// additional grouping columns do not make a partial order total.
func (b build) total(ctx context.Context, o orderBy, s *scan, by []core.KeyColumn, l *Limit) error {
	if !o.grouped {
		return b.totalOrder(ctx, s, by, l)
	}
	if l != nil && o.explicit < len(o.columns) {
		return &stmt.NotSupportedError{What: "LIMIT without ORDER BY on every GROUP BY column", Offset: l.Offset}
	}
	return nil
}

// group extends an explicit order with any grouping columns it omitted.
// Their positions in the finished row still follow GROUP BY text order.
func (o *orderBy) group(t *s4qlpb.CreateTable, a *Aggregate, list *resultList, outer *s4qlpb.CreateTable, b build) error {
	if a == nil || len(a.GroupBy) == 0 {
		return nil
	}
	of := columnPositions(t)
	// aggregateAlias reports whether a term is an alias of an aggregate. Inside a larger term, SQLite lets one pass here.
	var aggregateAlias bool
	values := b.subs.values(outer)
	aliases := maps.Clone(values)
	maps.Copy(aliases, list.aliases)
	for i, e := range a.GroupBy {
		if err := misplacedGroup(e, i, len(list.results)); err != nil {
			return err
		}
		if e.Kind == stmt.ExprWindow && a.GroupResults[i] == 0 {
			for _, c := range list.results {
				if v, ok := c.Value.(*Arithmetic); ok && v.Expression.Span == e.Span {
					return misuseAliasedWindow(c.Alias.Value)
				}
			}
		}
		names := resolver{allowAgg: true, columns: b.columns, lookup: func(n stmt.Name, allowAgg bool) error {
			if _, ok := of[n.Fold()]; ok {
				return nil
			}
			if ambiguousColumn(of, n) {
				return missingColumn(of, n)
			}
			if alias, ok := list.aliases[n.Fold()]; ok && !a.copied(i) {
				if alias.window {
					return misuseAliasedWindow(alias.name)
				}
				if !allowAgg && alias.agg {
					return misuseAliasedAggregate(alias.name)
				}
				list.aggregateAliasMisused = list.aggregateAliasMisused || alias.agg
				aggregateAlias = aggregateAlias || alias.agg && e.Kind == stmt.ExprColumn
				if a.Refused == nil {
					list.refuseAlias(n, "GROUP BY")
				}
				return nil
			}
			if alias, found := b.subs.lookupOuter(outer, n); found {
				aggregateAlias = aggregateAlias || alias.agg && e.Kind == stmt.ExprColumn
				return nil
			}
			return missingScopedColumn(of, outer, n)
		}}
		if err := names.all(e); err != nil {
			return err
		}
		list.scope.outerAgg = list.scope.outerAgg || aliasScope(e, of, aliases).outerAgg
	}
	if err := failedGroups(a, of, aliases, values, len(list.results)); err != nil {
		return err
	}
	if a.Refused != nil {
		list.refuse(a.Refused)
	}
	o.grouped = true
	// SQLite counts ORDER BY fields in both sorter records even in
	// a scalar subquery, where it adds LIMIT 1. Without an explicit
	// LIMIT the engine still visits groups in GROUP BY order.
	if b.how.bugs.groupRepeatedOnce {
		for i := range list.keys {
			list.keys[i].repeated = 0
		}
	}
	keys := list.keys
	if o.scalar && !o.limited {
		list.keys = nil
	}
	separate := len(keys) > 0 && len(keys) != len(a.GroupBy)
	for i, k := range keys {
		separate = separate || k.group != i+1
	}
	// SQLite compares the terms of the text, and a merged term does not say how the others stood.
	if !b.how.bugs.groupRepeatedOnce && slices.ContainsFunc(a.GroupRepeated, func(n int) bool { return n > 0 }) {
		list.repeatedTerms = a.GroupRepeated
	}
	if b.joined || slices.ContainsFunc(a.GroupBy, func(e stmt.Expression) bool { return e.Kind != stmt.ExprColumn }) {
		if len(a.GroupBy) > core.MaxSpoolKeys {
			return &stmt.NotSupportedError{What: "more than 999 grouping keys", Offset: a.GroupOffsets[core.MaxSpoolKeys]}
		}
		list.inputs = &groupInputs{keys: a.GroupBy, width: len(t.GetColumns()), sortKeys: keys}
		// Computed keys occupy slots after the table columns. Only the
		// spool sees this order. The access reads in its own forward order.
		o.columns = nil
		// SQLite can emit a matching ORDER BY directly from the grouping
		// sort. A separate sort computes the ordered results again.
		if separate {
			list.inputs.sortedResults = map[int]bool{}
			for _, k := range keys {
				list.inputs.sortedResults[k.result] = true
			}
		}
		for i, k := range list.keys {
			if k.group != 0 {
				pos := list.inputs.width + k.group - 1
				list.keys[i].position = pos
				o.columns = append(o.columns, core.KeyColumn{Position: pos, Descending: k.descending})
			}
		}
	}
	if len(o.columns) == len(list.keys) {
		list.unsorted = list.keys
		list.keys = nil
	}
	// Even a matching multi-column order may need a second sort
	// when an index keeps groups together in a different order.
	if !b.how.bugs.longGroupsGiven && len(list.keys) == 0 && (separate || len(keys) > 1 || len(keys) > 0 && list.repeatedTerms != nil) {
		list.record = &groupResultRecord{
			keys: keys, limited: o.limited || o.scalar, limit: b.limit,
			repeated: list.repeatedTerms, refused: b.how.bugs.longGroupsRefused,
		}
	}
	o.explicit = len(o.columns)
	for i, e := range a.GroupBy {
		pos := of[e.Column.Fold()]
		if list.inputs != nil || t.GetColumns()[pos].GetType() == s4qlpb.Type_TYPE_REAL {
			// Equal values of a column of another type are the same value.
			list.extremum = b.level.extremum(a)
		}
		if list.inputs != nil {
			pos = list.inputs.width + i
		}
		list.group = append(list.group, pos)
		if !slices.ContainsFunc(o.columns, func(c core.KeyColumn) bool { return c.Position == pos }) {
			o.columns = append(o.columns, core.KeyColumn{Position: pos})
		}
	}
	// SQLite rejects an aggregate in GROUP BY after resolving every
	// grouping term, before returning to the outer name walk.
	if aggregateAlias {
		return aggregateInGroupBy()
	}
	return nil
}

// reverseGroups turns all omitted terms together. The explicit terms
// and the order of the inputs within a group stay as in a forward scan.
func (o orderBy) reverseGroups(t *s4qlpb.CreateTable, a *access, bugs *bugs) {
	if o.explicit == len(o.columns) || a.atMostOne(t) {
		return
	}
	// The planted bugs either turn the entire grouping key, or skip
	// the reversal in one of the three partial-order paths.
	switch {
	case bugs.groupReverseExplicit:
		o.explicit = 0
	case bugs.groupSortForward && o.explicit > 0 && a.order == sorted:
		return
	case bugs.groupPrefixForward && a.order == delivered && o.explicit > len(a.equal):
		return
	case bugs.groupPinForward && a.order == delivered && o.explicit > 0 && o.explicit <= len(a.equal):
		return
	}
	if a.order == sorted {
		a.by = slices.Clone(a.by)
		for i := o.explicit; i < len(a.by); i++ {
			a.by[i].Descending = !a.by[i].Descending
		}
		return
	}
	if len(a.equal) >= len(o.columns) {
		return
	}
	// A group holding the primary key has at most one row. With
	// no varying explicit terms the whole scan can run backward.
	// The planted bug groupReverseRows also runs a non-unique key
	// backward, reversing the aggregate inputs within each group.
	if o.explicit <= len(a.equal) && (bugs.groupReverseRows || holdsPrimaryKey(t, o.columns)) {
		a.backward = true
		return
	}
	a.reverseFrom, a.reverseTo = o.explicit, len(o.columns)
}
