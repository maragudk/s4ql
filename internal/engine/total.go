package engine

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// The order under a LIMIT must be total, a trial agreed on 2026-11-30: a LIMIT, of a select or of a
// scalar subquery, is refused unless its ORDER BY leaves no two rows tied, so that the rows that it
// gives are the same on every run and on every instance, whichever way the engine reads them. A
// LIMIT without ORDER BY is refused, as an order that ties every row.
//
// The rule is decided from the text and the schema, never from the rows: an ORDER BY is total if its
// columns hold every column of the primary key of the table, in any place and in either direction.
// A condition that pins the key to one row does not make an order total, and neither does LIMIT 0.
// The columns of a constraint of uniqueness or of a unique index would make it total too where none of
// them takes NULL, but the rule does not count them, and asks for the primary key there too. A term of an ORDER BY is a column or the
// alias of a result column: the alias of a plain column counts as that column, and the alias of an
// expression counts as no column, so an expression never makes an order total.
//
// [orderBy.total] applies the rule for groups and [totalOrder] for ordinary rows. The build checks it once SQLite would have given every
// error of the statement that comes before its rows, and after s4ql's other refusals of the
// statement: the types of its values and the argument of its LIMIT; see [build.ordered] and
// [build.change]. The subqueries come first, in the order of the text, and then the select.

// totalOrder refuses the LIMIT l of a query of the scan s, whose ORDER BY has the columns by, or none
// for a query without ORDER BY, unless the order is total, as the comment above says: "not supported",
// at the count of the LIMIT, with what to write instead. It is nil for a query without LIMIT, l nil.
// An alias of the select list, results, can hide a column of the key, which the advice then writes with
// its table.
func totalOrder(s *scan, by []core.KeyColumn, l *Limit, results []ResultColumn) error {
	t, joins := s.table, s.join.count()
	if l == nil {
		return nil
	}
	if holdsPrimaryKey(t, by) {
		return nil
	}
	// key holds the columns of the key, and missing those that the order does not hold.
	var key, missing []string
	for _, position := range t.GetPrimaryKey() {
		// In a join and in a select that qualifies its columns, the name of the table comes first.
		words := strings.Split(t.GetColumns()[position].GetName(), "\x00")
		if len(words) == 1 && hides(results, words[0]) {
			words = []string{s.name, words[0]}
		}
		for i, word := range words {
			words[i] = identifier(word)
		}
		name := strings.Join(words, ".")
		key = append(key, name)
		if !slices.ContainsFunc(by, func(c core.KeyColumn) bool { return c.Position == int(position) }) {
			missing = append(missing, name)
		}
	}
	named := strings.Join(key, ", ")
	if joins > 0 {
		which := "both"
		if joins > 1 {
			which = "all"
		}
		return &stmt.NotSupportedError{Offset: l.Offset, What: fmt.Sprintf("LIMIT on a join without ORDER BY on %v primary keys; include %v", which, named)}
	}
	if by == nil {
		return &stmt.NotSupportedError{Offset: l.Offset,
			What: fmt.Sprintf("LIMIT without ORDER BY; add an ORDER BY that holds the columns of a unique key of %v, such as its primary key %v", t.GetTable(), named)}
	}
	if len(missing) < len(key) {
		return &stmt.NotSupportedError{Offset: l.Offset,
			What: fmt.Sprintf("LIMIT under an ORDER BY that can tie; add %v to the ORDER BY, so that it holds the primary key %v of %v", strings.Join(missing, ", "), named, t.GetTable())}
	}
	return &stmt.NotSupportedError{Offset: l.Offset,
		What: fmt.Sprintf("LIMIT under an ORDER BY that can tie; add the columns of a unique key of %v to the ORDER BY, such as its primary key %v", t.GetTable(), named)}
}

// hides reports whether the bare name of the column is an alias of the select list that ORDER BY does not
// take for the column, or may not, beside a star.
func hides(results []ResultColumn, column string) bool {
	i := slices.IndexFunc(results, func(r ResultColumn) bool { return r.Alias.Raw != "" && r.Alias.Fold() == fold(column) })
	return i >= 0 && (results[i].Column.Fold() != fold(column) || slices.ContainsFunc(results, func(r ResultColumn) bool { return r.Star }))
}

func holdsPrimaryKey(t *s4qlpb.CreateTable, by []core.KeyColumn) bool {
	for _, position := range t.GetPrimaryKey() {
		if !slices.ContainsFunc(by, func(c core.KeyColumn) bool { return c.Position == int(position) }) {
			return false
		}
	}
	return true
}

// total refuses the first subquery, in the order of the text, whose LIMIT is not under a total order,
// as [totalOrder] says, once the names of each are looked up.
func (s *subqueries) total() error {
	for _, in := range s.all() {
		if in.s == nil || in.set != nil {
			// The build of the subquery of IN has checked it.
			continue
		}
		if in.lateral != nil {
			if err := in.lateral.checked.subs.total(); err != nil {
				return err
			}
			continue
		}
		if d := in.by.distinct; d != nil {
			if err := d.total(in.limit); err != nil {
				return err
			}
			continue
		}
		if in.exists && in.project.Distinct {
			// No order decides whether there is a row.
			continue
		}
		// An alias in its select list comes only with an aggregate, whose order this does not judge.
		if err := in.by.total(in.s, in.by.columns, in.limit, nil); err != nil {
			return err
		}
	}
	return nil
}

// total checks a limit against just the explicit ORDER BY. The scan's
// additional grouping columns do not make a partial order total.
func (o orderBy) total(s *scan, by []core.KeyColumn, l *Limit, results []ResultColumn) error {
	if !o.grouped {
		return totalOrder(s, by, l, results)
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
		names := resolver{allowAgg: true, lookup: func(n stmt.Name, allowAgg bool) error {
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
	keys := list.keys
	if outer != nil && !o.limited {
		list.keys = nil
	}
	separate := len(keys) > 0 && len(keys) != len(a.GroupBy)
	for i, k := range keys {
		separate = separate || k.group != i+1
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
		list.keys = nil
	}
	// Even a matching multi-column order may need a second sort
	// when an index keeps groups together in a different order.
	if len(list.keys) == 0 && (separate || list.inputs == nil && len(keys) > 1) {
		list.record = &groupResultRecord{
			keys: keys, limited: o.limited || outer != nil, limit: b.limit,
			optional: !separate, offset: a.GroupOffsets[0],
		}
	}
	o.explicit = len(o.columns)
	// signed reports whether two rows of a group can show different keys: equal values of a column of another
	// type are the same value.
	var signed bool
	for i, e := range a.GroupBy {
		pos := of[e.Column.Fold()]
		signed = signed || e.Kind != stmt.ExprColumn || t.GetColumns()[pos].GetType() == s4qlpb.Type_TYPE_REAL
		if list.inputs != nil || signed {
			list.extremum = a.Extremum
		}
		if list.inputs != nil {
			pos = list.inputs.width + i
		}
		list.group = append(list.group, pos)
		if !slices.ContainsFunc(o.columns, func(c core.KeyColumn) bool { return c.Position == pos }) {
			o.columns = append(o.columns, core.KeyColumn{Position: pos})
		}
	}
	if signed && a.Extremum != 0 && b.level != nil && b.level.sharedExtremum() {
		list.refuse(&stmt.NotSupportedError{Offset: b.level.query.Body.Offset,
			What: "MIN or MAX of a column of a subquery with the value of an earlier one and another MIN or MAX between them; name the earlier column"})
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
