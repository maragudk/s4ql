package engine

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"
	"time"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/sqlerr"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// The subqueries of a statement: the scalar subqueries of slice 15, and those of EXISTS. A scalar
// subquery stands as the value of a comparison of the WHERE of a select, an update, or a delete. Its
// value is the value of its one column in the one row that it gives, or NULL if it gives none; a
// subquery that gives a second row fails with an evaluation error of s4ql's own, [ErrSubqueryRows],
// where SQLite takes its first row, which no order decides without a LIMIT.
//
// The subquery of EXISTS stands as a result column of a select, or as a condition of the WHERE of a
// select, an update, or a delete. Its value is 1 if a row of its table passes its WHERE, and 0
// otherwise, and it is read as [build.exists] says.
//
// The engine computes every subquery of a statement once for each run of the statement, in the order
// of the text, in the transaction of the statement, before the statement reads or changes a row of
// its own table, as [build.compute] says: so an update or a delete on the table that a subquery reads
// sees the rows as they were before it.
//
// Its operators are built as a query's are, by the rules of [chooseAccess] for its conditions, and for
// its ORDER BY where it has a LIMIT, which then decides its rows, as [build.totalOrder] says. It reads forward,
// and stops at its second result row. An aggregate reads all
// passing rows and gives exactly one result row. See [build.value].
//
// The build checks a subquery in SQLite's order of errors, which differs between a select and an
// update or a delete:
//
//   - In a select, SQLite finds every table of the statement before any column: its own, and then
//     those of its subqueries, in the order of the text, as [subqueries.tables] does. It expands `*`
//     of each subquery then, so a subquery of `*` of a table of more than one column fails with `row
//     value misused` at its comparison, as [build.walk] says.
//   - In an update and a delete, SQLite finds the table of a subquery when its walk over the WHERE
//     reaches it, and fails a subquery of `*` of more than one column after the names of the WHERE,
//     as [subqueries.widths] says.
//
// In both, [subqueries.names] resolves the select list, the conditions, and the ORDER BY of
// the subquery in that order. A reference to a column or alias of the outer query is correlated.
// [build.refusedNames] refuses it after name resolution. The lengths of the values of a subquery, its
// argument of LIMIT among them, are checked where it is in the text, as [subqueries.lengths] says,
// and so are their types, as [subqueries.types] says.

// subqueries of a statement, as the build of its operators finds them, one [inner] for each, in the
// order of the text. A nil *subqueries is the subqueries of a statement without one.
type subqueries struct {
	// order records the order of name resolution for the next build.
	order []int
	list  []*inner
	// outer is the table of the statement, once it is found.
	outer *s4qlpb.CreateTable
	// outerName is the name by which the statement calls its table, and changes whether it is an update
	// or a delete.
	outerName string
	changes   bool
	// aliases of the select list of the statement, by their folds, which SQLite takes in a subquery
	// for the values of their result columns, or nil.
	aliases map[string]resultAlias
	// bugs planted in the names of the subqueries, for the tests of this package.
	bugs bugs
}

// plant the bugs b in the names of the subqueries.
func (s *subqueries) plant(b bugs) *subqueries {
	if s != nil {
		s.bugs = b
	}
	return s
}

// outerAliases are the aliases of the select list of the statement, by their folds.
func (s *subqueries) outerAliases(aliases map[string]resultAlias) {
	if s != nil {
		s.aliases = aliases
	}
}

// values gives the aliases of the statement, on the table outer, that a subquery sees and that hold no column,
// so that an aggregate of one is of the subquery. An aggregate that one stands for is none in a larger expression.
func (s *subqueries) values(outer *s4qlpb.CreateTable) map[string]resultAlias {
	values := map[string]resultAlias{}
	if s == nil || outer == nil {
		return values
	}
	of := columnPositions(outer)
	for fold, alias := range s.aliases {
		if _, column := of[fold]; !column && !ambiguousColumn(of, stmt.Name{Value: fold}) && !alias.local && !alias.outer {
			values[fold] = resultAlias{name: alias.name}
		}
	}
	return values
}

// inner is a subquery that is being built: its plan, its parts, and what each step of the build has
// found.
type inner struct {
	number int
	// query is the plan of the subquery.
	query   *Query
	project *Project
	agg     *Aggregate
	list    *resultList
	filter  *Filter
	order   *Order
	limit   *Limit
	table   *Scan
	// s is the scan of its table, once the table is found.
	s *scan
	// position of its column in its table, and width, the number of columns that it gives: 1, or, for
	// `*`, the number of columns of its table.
	position, width int
	// stands is set where the column at position is in place of one of the statement around the subquery, as
	// [lateral.result] says, so that the subquery shows no column of its table.
	stands bool
	// conditions of its filter, its ORDER BY and LIMIT for the rules of its access, and the argument of
	// its LIMIT and its count.
	conditions []condition
	by         orderBy
	// outside refuses the ORDER BY, of a DISTINCT or of a column twice, or is nil.
	outside *stmt.NotSupportedError
	count   *s4qlpb.Value
	n       int64
	// named is set once its names are looked up.
	named bool
	// exists is set for the subquery of EXISTS, which an [*Exists] names, and whose select list is not
	// computed.
	exists bool
	// set is what the subquery of IN has in place of the rest, or nil for another subquery.
	set *inSet
	// lateral is what the subquery has where it is correlated, or nil.
	lateral *lateral
	// value is the subquery where it is a result column or the value of an assignment, or nil.
	value *Subquery
	// listed is the select list of the subquery of EXISTS, bound, which the planted bug
	// existsComputesList computes, or nil.
	listed []*expr.Bound
}

// newSubqueries of a statement whose subqueries are qs, or nil for a statement without one. It panics
// for a subquery of another shape than [Query] says.
func newSubqueries(qs []*Query) *subqueries {
	if qs == nil {
		return nil
	}
	s := &subqueries{}
	for i, q := range qs {
		in := &inner{number: i + 1, query: q}
		p, ok := q.Root.(*Project)
		if !ok || q.Subqueries != nil {
			panic(fmt.Sprintf("engine: a subquery of a root of type %T", q.Root))
		}
		in.project = p
		n := p.Source
		if l, ok := n.(*Limit); ok {
			in.limit, n = l, l.Source
		}
		if o, ok := n.(*Order); ok {
			in.order, n = o, o.Source
		}
		if q.Set {
			in.set = &inSet{}
			for in.table == nil {
				switch m := n.(type) {
				case *Aggregate:
					in.agg, n = m, m.Source
				case *Filter:
					in.filter, n = m, m.Source
				case *Scan:
					in.table = m
				default:
					panic(fmt.Sprintf("engine: a subquery of IN of a node of type %T", n))
				}
			}
			s.list = append(s.list, in)
			continue
		}
		if a, ok := n.(*Aggregate); ok {
			if len(a.Aggregates) == 0 && a.GroupBy == nil || len(p.Results) != 1 {
				panic(fmt.Sprintf("engine: invalid aggregate subquery (terms %v, results %v)", len(a.Aggregates), len(p.Results)))
			}
			in.agg, n = a, a.Source
		}
		if f, ok := n.(*Filter); ok {
			in.filter, n = f, f.Source
		}
		if in.table, ok = n.(*Scan); !ok {
			panic(fmt.Sprintf("engine: a subquery of a node of type %T", n))
		}
		s.list = append(s.list, in)
	}
	return s
}

// tables of the subqueries of a select, whose table is outer: each subquery looks its table up, in
// the order of the text, but a subquery in one of the conditions that is in ON after all others, and one of
// the HAVING of agg, which is nil without aggregates, after those. It fails with SQLite's `no such table`
// for one that does not exist, or with its `too many columns in result set` for a select list of more
// than 2,000 columns, as [inner.find] says. Each then has its width.
func (s *subqueries) tables(ctx context.Context, r reader, outer *s4qlpb.CreateTable, conditions []Condition, agg *Aggregate) error {
	if s == nil {
		return nil
	}
	if outer != nil {
		s.outer = scopedTable(s.outerName, outer)
	}
	late := lateSubqueries(conditions, agg)
	list := slices.Clone(s.list)
	slices.SortStableFunc(list, func(a, b *inner) int { return late[a.number] - late[b.number] })
	for i, in := range list {
		if err := in.find(ctx, r); err != nil {
			return err
		}
		if in.set == nil || in.set.star == nil {
			continue
		}
		// After an error of a *, SQLite looks at the tables of the next subquery, and at nothing else.
		if i+1 < len(list) {
			if err := list[i+1].itsTables(ctx, r); err != nil {
				return err
			}
		}
		return in.set.star
	}
	return nil
}

// itsTables gives SQLite's `no such table` for the first table of the subquery that does not exist, or nil.
func (in *inner) itsTables(ctx context.Context, r reader) error {
	for s := in.table; s != nil; s = s.Inner {
		t, err := r.table(ctx, s.Table.Value)
		if err != nil {
			return err
		}
		if t == nil {
			return noSuchTable(s.Table.Value)
		}
	}
	return nil
}

// from the table outer of an update or a delete, which its subqueries are correlated with.
func (s *subqueries) from(outer *s4qlpb.CreateTable) {
	if s != nil {
		s.outer, s.outerName, s.changes = scopedTable(outer.GetTable(), outer), outer.GetTable(), true
	}
}

// called gives the subqueries the name by which the statement calls its table, which n reads.
func (s *subqueries) called(n *Scan) {
	if s != nil {
		s.outerName = n.Table.Value
		if n.Alias.Raw != "" {
			s.outerName = n.Alias.Value
		}
	}
}

// find the table of the subquery in the transaction of r, unless it is found: SQLite's `no such
// table` if it does not exist, and then its `too many columns in result set` for a select list of
// more than 2,000 columns, as [tooManyResults] counts them, which only that of EXISTS can have.
func (in *inner) find(ctx context.Context, r reader) error {
	if in.s != nil {
		return nil
	}
	if in.set != nil {
		return in.findSet(ctx, r)
	}
	t, err := r.table(ctx, in.table.Table.Value)
	if err != nil {
		return err
	}
	if t == nil {
		return noSuchTable(in.table.Table.Value)
	}
	if err := tooManyResults(in.project, len(t.GetColumns())); err != nil {
		return err
	}
	if in.table.Qualified {
		src, err := build{r: r}.node(ctx, in.table)
		if err != nil {
			return err
		}
		in.s = src.(*scan)
	} else {
		in.s = &scan{r: r, table: t}
	}
	in.width = 1
	if in.project.Star {
		in.width = len(t.GetColumns())
	}
	return nil
}

// at gives the subquery that sub names, for a condition of the statement. A condition of a subquery,
// whose outer is not nil, holds none, and an internal error says so.
func (s *subqueries) at(sub *Subquery, outer *s4qlpb.CreateTable) (*inner, error) {
	if s == nil || outer != nil || sub.Number < 1 || sub.Number > len(s.list) {
		return nil, internalError("the subquery %v of a statement with %v", sub.Number, s.count())
	}
	return s.list[sub.Number-1], nil
}

// existsAt gives the subquery of EXISTS that e names, for a condition or a result column of the
// statement, and marks it as one. A condition of a subquery, whose outer is not nil, holds none, and
// an internal error says so, as for a subquery that a scalar subquery names.
func (s *subqueries) existsAt(e *Exists, outer *s4qlpb.CreateTable) (*inner, error) {
	in, err := s.at(&Subquery{Number: e.Number, Offset: e.Offset}, outer)
	if err != nil {
		return nil, err
	}
	in.exists = true
	return in, nil
}

// all the subqueries, in the order of the text, or none for a nil *subqueries.
func (s *subqueries) all() []*inner {
	if s == nil {
		return nil
	}
	return s.list
}

// pendingNames of the subquery in, in the transaction of the build b, where SQLite resolves its names
// with pending already failed, as [resolver] says: SQLite's error for the first of its names that
// SQLite looks up then, or else pending. A subquery whose table is not found yet, as in an update and
// a delete, checks only that its table exists (without checking its column limit) and looks none of
// its columns up, as SQLite resolves no names after an error; one whose table is found, as in a
// select, looks the column of its select list up with pending set, unless it has a LIMIT, which
// SQLite resolves before and stops at.
func (s *subqueries) pendingNames(ctx context.Context, b build, in *inner, pending error) error {
	if in.s == nil && in.set != nil {
		if err := in.find(ctx, b.r); err != nil {
			return err
		}
		return cmp.Or(in.set.star, pending)
	}
	if in.s == nil {
		name := in.table.Table.Value
		t, err := b.r.table(ctx, name)
		if err != nil {
			return err
		}
		if t == nil {
			return noSuchTable(name)
		}
		return pending
	}
	if in.limit == nil {
		if err := s.firstMissing(in, pending); err != nil {
			return err
		}
	}
	return pending
}

// firstMissing of the select list of the subquery in, whose table is found: the error that ends
// SQLite's walk over the first result column with pending already set, as [subqueries.lookup] looks
// names up, or nil. A `*` names columns of the table only.
func (s *subqueries) firstMissing(in *inner, pending error) error {
	of := columnPositions(in.s.table)
	found := func(name stmt.Name) bool {
		_, ok := s.lookup(of, s.outer, name)
		return ok
	}
	p := in.project
	switch {
	case len(p.Columns) > 0:
		if !found(p.Columns[0]) {
			return missingScopedColumn(of, s.outer, p.Columns[0])
		}
	case len(p.Results) > 0:
		return s.resultMissing(p.Results[0], of, pending, in.agg != nil)
	}
	return nil
}

// resultMissing of the result column c of a subquery, with local columns of and an optional
// pending error: the error that ends SQLite's walk over it, or nil. A literal, a parameter, and `*`
// name no column. Only an aggregate select list sets allowAgg.
func (s *subqueries) resultMissing(c ResultColumn, of map[string]int, pending error, allowAgg bool) error {
	lookup := func(name stmt.Name, _ bool) error {
		if _, ok := s.lookup(of, s.outer, name); !ok {
			return missingScopedColumn(of, s.outer, name)
		}
		return nil
	}
	switch v := c.Value.(type) {
	case nil:
		if !c.Star {
			return lookup(c.Column, false)
		}
	case *Arithmetic:
		n := &resolver{lookup: lookup, pending: pending, allowAgg: allowAgg}
		return n.all(v.Expression)
	}
	return nil
}

func (s *subqueries) count() int {
	if s == nil {
		return 0
	}
	return len(s.list)
}

// lookup the name, of a condition or an ORDER BY of a table whose columns are of, by its fold: the
// position of its column and true, or false if the table does not have it. For a subquery, outer is
// the table of the statement, and a name that the table does not have and outer has, or that is an
// alias of the select list of the statement, is correlated: lookup gives -1 and true, as SQLite takes
// it, for [subqueries.outside] to find.
func (s *subqueries) lookup(of map[string]int, outer *s4qlpb.CreateTable, name stmt.Name) (int, bool) {
	position, ok := of[name.Fold()]
	if ok {
		return position, ok
	}
	if ambiguousColumn(of, name) && (s == nil || !s.bugs.nestedNameOutward) {
		// SQLite looks no further out for a name that several tables of the subquery have.
		return 0, false
	}
	if _, found := s.lookupOuter(outer, name); found {
		return -1, true
	}
	return 0, false
}

// lookupOuter gives whether the statement has the correlated name, and its alias, if it is one.
// The outer table's columns take precedence over its aliases.
func (s *subqueries) lookupOuter(outer *s4qlpb.CreateTable, name stmt.Name) (resultAlias, bool) {
	if outer == nil || s == nil {
		return resultAlias{}, false
	}
	of := columnPositions(outer)
	if ambiguousColumn(of, name) {
		return resultAlias{}, false
	}
	_, inOuter := of[name.Fold()]
	alias, isAlias := s.aliases[name.Fold()]
	if !inOuter && !isAlias {
		return resultAlias{}, false
	}
	if inOuter {
		return resultAlias{}, true
	}
	return alias, true
}

// reach the names of the subquery in, where the walk over the statement of the build b has the error
// pending, or nil.
func (s *subqueries) reach(ctx context.Context, b build, in *inner, pending error) error {
	if pending != nil {
		return s.pendingNames(ctx, b, in, pending)
	}
	return s.names(ctx, b, in)
}

// names of the subquery in, which the walk over the conditions of the statement of the build b has
// reached: it finds the table of the subquery, unless the statement is a select, which has found it,
// and then looks up the column of its select list, the columns of its conditions, as [build.walk]
// does, and those of its ORDER BY, in that order, as SQLite resolves the names of a select, with
// SQLite's `no such column` for the first that neither its table nor the table of the statement has,
// nor an alias of the select list of the statement.
func (s *subqueries) names(ctx context.Context, b build, in *inner) error {
	if in.named {
		return internalError("the names of the subquery %v twice", in.number)
	}
	in.named = true
	if b.how.kept != nil {
		s.order = append(s.order, in.number)
	}
	if in.set != nil {
		return s.setNames(ctx, b, in)
	}
	if err := in.find(ctx, b.r); err != nil {
		return err
	}
	if err := s.itsNames(ctx, b, in); err != nil {
		return err
	}
	of := columnPositions(in.s.table)
	if names, _ := s.outside(in, of); names != nil {
		return s.correlate(ctx, b, in, of, names)
	}
	return nil
}

// itsNames looks the names of the subquery in up, whose table is found, as [subqueries.names] says.
func (s *subqueries) itsNames(ctx context.Context, b build, in *inner) error {
	t := in.s.table
	of := columnPositions(t)
	if names, _ := s.outside(in, of); names != nil {
		if err := s.unordered(in, names); err != nil {
			return err
		}
	}
	in.order = resolvedOrder(in.project, in.order, t, false, b.how.bugs.nameBugs)
	// Resolve the inner SELECT and WHERE with their own aliases and aggregate
	// scope. Only an unresolved name can refer to the outer query.
	outerBuild := b
	b.agg, b.list, b.aggRefusal = in.agg, nil, nil
	switch {
	case in.agg != nil:
		list, err := newResultList(ctx, b, in.project, t, s.outer)
		if err != nil {
			return err
		}
		in.list, b.list = list, list
		if names, _ := s.outside(in, of); names != nil && in.agg.GroupBy == nil && list.scope.outerAgg {
			// GROUP BY keeps aggregates allowed in SQLite's walk over WHERE.
			b.aggRefusal = outerAggregate(names)
		}
	case in.exists:
		// SQLite resolves the select list of EXISTS, in the order of the text, and does not compute it.
		found := func(name stmt.Name) bool {
			_, ok := s.lookup(of, s.outer, name)
			return ok
		}
		for _, name := range in.project.Columns {
			if !found(name) {
				return missingScopedColumn(of, s.outer, name)
			}
		}
		for _, c := range in.project.Results {
			if err := s.resultMissing(c, of, nil, false); err != nil {
				return err
			}
		}
	case in.project.Star:
	case len(in.project.Columns) != 1:
		return internalError("a subquery of %v columns", len(in.project.Columns))
	default:
		position, ok := s.lookup(of, s.outer, in.project.Columns[0])
		if !ok {
			return missingScopedColumn(of, s.outer, in.project.Columns[0])
		}
		in.position = position
	}
	if in.filter != nil {
		// b is the build of the statement, whose subqueries are s.
		conditions, err := b.walk(ctx, in.filter, t, s.outer)
		if err != nil {
			return err
		}
		in.conditions = conditions
	}
	if in.agg != nil {
		// As for other scalar subqueries, ORDER BY affects the scan only
		// with LIMIT. A grouping order is needed either way.
		if in.order != nil {
			columns, err := in.list.groupKeys(t, s.outer, s, in.order)
			if err != nil {
				return err
			}
			in.by.limited = in.limit != nil
			if in.by.limited {
				in.by.columns = columns
				if len(in.list.keys) > core.MaxSpoolKeys {
					return &stmt.NotSupportedError{What: "more than 999 sort keys including group tie-breakers", Offset: in.agg.GroupOffsets[0]}
				}
			}
		}
		in.by.scalar = s.outer != nil || !b.how.bugs.nestedScalarOrder
		if err := in.by.group(t, in.agg, in.list, s.outer, outerBuild); err != nil {
			return err
		}
		err := checkResolvedKeys(t, in.agg, in.order)
		if e, ok := err.(*stmt.NotSupportedError); ok {
			in.outside, err = e, nil
		}
		return err
	}
	if in.order != nil {
		columns, err := orderColumns(t, s.outer, in.order, s, in.project.Results)
		if err != nil {
			return err
		}
		in.by.columns = columns
		if !in.exists {
			err := orderedTwice(t, in.order, nil)
			if e, ok := err.(*stmt.NotSupportedError); ok {
				in.outside, err = e, nil
			}
			if err != nil {
				return err
			}
		}
	}
	if in.project.Distinct && !in.exists {
		return in.nameDistinct()
	}
	return nil
}

// widths of the subqueries of the conditions of the filter f of an update or a delete, once the
// names of its WHERE are looked up: for a subquery of `*` of a table of more than one column,
// SQLite's `sub-select returns %d columns - expected 1`, or `row value misused` for one on the left of
// != or <>, or on the left of an arithmetic expression that the condition tests, with any operator,
// which SQLite's code generator gives. With two or more such subqueries, which of them
// SQLite names depends on the order in which its plan codes the conditions, so the statement is not
// supported then, at the second.
func (s *subqueries) widths(f *Filter, set []Assignment) error {
	var conditions []Condition
	for _, a := range set {
		if sub, ok := a.Value.(*Subquery); ok {
			conditions = append(conditions, Condition{Value: sub})
		}
	}
	if f != nil {
		conditions = append(conditions, leaves(f.Conditions)...)
	}
	var wide []Condition
	for _, c := range conditions {
		for _, sub := range c.subqueries() {
			if s.list[sub.Number-1].width <= 1 {
				continue
			}
			if c.Tested != nil {
				return wideBesideValue(sub)
			}
			wide = append(wide, c)
		}
	}
	switch len(wide) {
	case 0:
		return nil
	case 1:
		c := wide[0]
		if c.ValueFirst && (c.Operator == stmt.OpNotEqual || c.Expression.Present()) {
			return rowValueMisused(-1)
		}
		return subSelectColumns(s.list[c.Value.(*Subquery).Number-1].width)
	}
	return &stmt.NotSupportedError{What: "second subquery of * of more than one column", Offset: wide[1].Value.(*Subquery).Offset}
}

// mayMisuseAggregate checks for a refusal before RETURNING. Only an aggregate
// alias in WHERE or inside a term of GROUP BY, or a call belonging to the
// statement around the subquery, can cause an earlier misuse.
func (s *subqueries) mayMisuseAggregate() bool {
	for _, in := range s.all() {
		if in.list != nil && (in.list.aggregateAliasMisused || in.list.scope.outerAgg) {
			return true
		}
	}
	return false
}

// aggregateMisuse checks aggregate subqueries after name resolution and before
// RETURNING or binding. SQLite generates the code for subqueries in plan order.
// Where two of them would fail then, refuse at the second, as [subqueries.widths]
// does for two wide stars. A wide star in a SELECT already failed in [build.walk].
//
// In a select, an aggregate of columns of the statement alone in the WHERE of a subquery of the select list is one
// of the statement, and no misuse: [outerAggregate] refuses it. changes is set for an update or a delete, where
// SQLite takes it for a misuse too, and [subqueries.widths] looks at the wide ones.
func (s *subqueries) aggregateMisuse(f *Filter, changes bool) error {
	if s == nil {
		return nil
	}
	var misuse error
	seenMisuse := false
	wide := false
	// listed is the number of columns of a wide subquery of the select list, or 0.
	listed := 0
	// SQLite resolves those of the select list and of SET before those of the WHERE.
	var subs []*Subquery
	if f != nil {
		for _, c := range leaves(f.Conditions) {
			subs = append(subs, c.subqueries()...)
		}
	}
	for _, in := range s.list {
		if in.value != nil {
			subs = append(subs, in.value)
		}
	}
	slices.SortStableFunc(subs, func(a, b *Subquery) int { return cmp.Compare(a.Number, b.Number) })
	for _, sub := range subs {
		in := s.list[sub.Number-1]
		var err error
		switch {
		case in.set != nil:
			err = in.set.misuse
		case in.agg != nil && in.filter != nil:
			if names := in.outerInFilter(); names != nil && in.value != nil && !changes {
				return outerAggregate(names)
			}
			err = aggregateInFilter(in.filter)
		}
		// An aggregate subquery's result alias in its WHERE or a term of its GROUP BY expands to an aggregate in SQLite and
		// competes with another subquery's misuse or width error in plan order on UPDATE/DELETE.
		// So does an aggregate of the statement in a grouped subquery.
		later := in.agg != nil && in.list != nil && (in.list.aggregateAliasMisused || in.agg.GroupBy != nil && in.list.scope.outerAgg)
		hasMisuse := err != nil || later
		isWide := in.set == nil && in.width > 1
		if err != nil && later || hasMisuse && (seenMisuse || wide) || isWide && seenMisuse {
			what := "competing subquery errors in WHERE"
			if in.value != nil {
				what = "competing subquery errors"
			}
			return &stmt.NotSupportedError{What: what, Offset: sub.Offset}
		}
		if err != nil {
			misuse = err
		}
		seenMisuse = seenMisuse || hasMisuse
		wide = wide || isWide
		if isWide && in.value != nil && listed == 0 {
			listed = in.width
		}
	}
	if misuse == nil && listed > 0 && !changes {
		return subSelectColumns(listed)
	}
	return misuse
}

// outerInFilter gives the columns of the aggregate in the WHERE of the subquery if none is of the subquery, or nil.
func (in *inner) outerInFilter() (names []outsideName) {
	if in.filter == nil {
		return nil
	}
	of, local := columnPositions(in.s.table), false
	e, _ := aggregateOf(in.filter)
	var walk func(stmt.Expression)
	walk = func(e stmt.Expression) {
		if e.Kind == stmt.ExprColumn {
			_, found := of[e.Column.Fold()]
			local = local || found
			names = append(names, outsideName{name: e.Column})
		}
		for _, o := range e.Operands {
			walk(o)
		}
	}
	walk(e)
	if local {
		return nil
	}
	return names
}

// lengths of the values of the subquery sub of the statement of the build b, where the statement
// checks the length of the value of its condition: the aggregate result expression,
// the conditions in text order, and the argument of LIMIT, as applicable.
func (s *subqueries) lengths(b build, sub *Subquery) error {
	in, err := s.at(sub, nil)
	if err != nil {
		return err
	}
	if in.lateral != nil {
		return in.lateral.lengths()
	}
	if in.set != nil {
		return in.set.long
	}
	if in.list != nil {
		if err := in.list.valueLengths(b); err != nil {
			return err
		}
	}
	return in.lengths(b)
}

// existsLengths of the subquery of EXISTS in, of the statement of the build b, where the statement
// checks the lengths of its values: SQLite's error for the first argument of its select list, in the
// order of the text, that is longer than the limit, as SQLite gives it when it binds the argument,
// and then the lengths of its conditions and of its argument of LIMIT, as [subqueries.lengths] checks
// them. A literal of its select list is not checked, since SQLite does not compute it.
func (s *subqueries) existsLengths(b build, in *inner) error {
	if in.lateral != nil {
		return in.lateral.lengths()
	}
	for _, c := range in.project.Results {
		switch v := c.Value.(type) {
		case *Parameter:
			if err := argumentLengths(stmt.Expression{Kind: stmt.ExprParameter, Parameter: v.Number}, b.args, b.limit); err != nil {
				return err
			}
		case *Arithmetic:
			if err := argumentLengths(v.Expression, b.args, b.limit); err != nil {
				return err
			}
		}
	}
	return in.lengths(b)
}

// lengths of the values of the conditions of the subquery in, of the statement of the build b, in the
// order of the text, and then of its argument of LIMIT, which it evaluates.
func (in *inner) lengths(b build) error {
	var err error
	if in.filter != nil {
		if err := b.values(in.filter, in.conditions); err != nil {
			return err
		}
	}
	if in.limit != nil {
		if in.count, err = eval(in.limit.Count, b.args); err != nil {
			return err
		}
		if err := checkLength(in.count, b.limit); err != nil {
			return err
		}
	}
	return nil
}

// bind the scalar subquery sub, and give the class of its result and its name in a message. A bare
// column has its STRICT type (INT and INTEGER agree). An aggregate expression
// has no SQLite affinity. The class counts even when no row passes
// and the result will be NULL.
func (s *subqueries) bind(b build, sub *Subquery) (class, string, error) {
	if b.how.bugs.timePerSubquery {
		// The planted bug.
		b.env.Now = b.how.e.host.Wall
	}
	in, err := s.at(sub, nil)
	if err != nil {
		return 0, "", err
	}
	if in.lateral != nil {
		in.lateral.offset = sub.Offset
		if in.set == nil {
			return in.lateral.bind(b, s.outer)
		}
	}
	if in.set != nil {
		return in.set.class, in.set.name, in.set.refused
	}
	if in.agg != nil {
		if err := in.list.bindAggregate(b, in.s.table, in.agg); err != nil {
			return 0, "", err
		}
	}
	// Without a filter, there are no conditions, and types checks none.
	if err := b.types(in.filter, in.s, in.conditions); err != nil {
		return 0, "", err
	}
	if in.limit != nil {
		if in.n, err = limitCount(in.limit.Count, in.count); err != nil {
			return 0, "", err
		}
	}
	if in.agg != nil {
		result := in.list.items[0].resultClass
		return result, fmt.Sprintf("subquery %v, of %v,", in.number, expressionName(result)), nil
	}
	columns := in.s.table.GetColumns()
	if in.position < 0 || in.position >= len(columns) {
		return 0, "", internalError("a subquery of the column at %v of a table of %v columns", in.position, len(columns))
	}
	return columnClass(columns[in.position].GetType()), fmt.Sprintf("subquery %v, of %v,", in.number, columnName(in.s.table, in.position)), nil
}

// types binds the scalar subquery and checks its result against the outer
// column at position, or against the class tested for an expression.
func (s *subqueries) types(b build, sub *Subquery, t *s4qlpb.CreateTable, position int, test bool, tested class) error {
	result, what, err := s.bind(b, sub)
	if err != nil {
		return err
	}
	name := expressionName(tested)
	if !test {
		if position < 0 || position >= len(t.GetColumns()) {
			return internalError("a subquery compared with the column at %v", position)
		}
		tested, name = columnClass(t.GetColumns()[position].GetType()), columnName(t, position)
	}
	if comparable(result, tested) {
		return nil
	}
	return unmet(fmt.Sprintf("%v compared with %v", what, name))
}

// existsTypes of the subquery of EXISTS in, of the statement of the build b, where the statement
// checks the types of its values: "not supported" for a value of its conditions of another type than
// its column, then for an argument of its LIMIT that is not an integer from 0, as a select refuses
// them, and then for an expression of its select list of a type that its place does not take, as
// [bindExpression] refuses it, in the order of the text. SQLite computes no value of the select list,
// but s4ql refuses what it would refuse anywhere, before any value is computed. The length of a
// literal of the select list is not checked there, as SQLite computes none.
func (s *subqueries) existsTypes(b build, in *inner) error {
	if in.lateral != nil {
		_, _, err := in.lateral.bind(b, s.outer)
		return err
	}
	if b.how.bugs.timePerSubquery {
		// The planted bug.
		b.env.Now = b.how.e.host.Wall
	}
	// Without a filter, there are no conditions, and types checks none.
	if err := b.types(in.filter, in.s, in.conditions); err != nil {
		return err
	}
	if in.limit != nil {
		var err error
		if in.n, err = limitCount(in.limit.Count, in.count); err != nil {
			return err
		}
	}
	// The select list of EXISTS is bound for its refusals only, and never computed, so it reads no
	// clock and draws no random bytes: the time it gets is never looked at, and its randomblob never
	// called.
	never := expr.Env{Now: func() time.Time { return time.Time{} }, Random: func([]byte) {}}
	for _, c := range in.project.Results {
		if a, ok := c.Value.(*Arithmetic); ok {
			bound, err := b.how.kept.bindExpression(in.s.table, b.positions(in.s.table), a.Expression, b.args, math.MaxInt, never)
			if err != nil {
				return err
			}
			if b.how.bugs.existsComputesList {
				// The planted bug keeps it, to compute it.
				in.listed = append(in.listed, bound)
			}
		}
	}
	return nil
}

// subqueryRead is what a subquery read, for the event of its statement: its access, as
// [access.describe] names an access, the index that it read by, how its rows came in the order of
// its ORDER BY, the rows that it read, and whether it found a row.
type subqueryRead struct {
	access, index, order string
	rows                 int64
	found                bool
	// set reports whether the subquery is of IN and was read, which gave as many distinct values, and a
	// NULL if null.
	set, null bool
	values    int64
	// correlated reports whether the subquery is one that names a column of the statement, which has run as
	// often as runs says. rows counts those of all runs then, found is set if any run found a row, set is not
	// set, and the others are those of the last run that read something.
	correlated bool
	runs       int64
	// of is the scan of the subquery, or nil for one that was not read.
	of *scan
}

// compute the value of each subquery of the statement, scalar or of EXISTS, once every check of the
// statement is made, each once, in the order of the text: those of EXISTS in the select list, and then
// those of the conditions of the filter f of the scan s. It puts the values of the conditions in
// conditions and those of the select list in the items of the list. A scalar subquery gets its access
// and its value as [build.value] says: the value of its column in its one row, NULL without a row or
// with a LIMIT of 0, which reads nothing, or the error of a second row. The subquery of EXISTS gets
// them as [build.exists] says. The first subquery that fails fails the statement, and those after it
// are not computed; none is skipped for the value of another, nor for another condition of the WHERE.
// What each read is recorded on s, in the order of the text, for the event of the statement. A query
// without a WHERE has a nil f.
//
// Two statements compute none, and each value is NULL, which reads nothing more: one whose statement
// says none, with none set, as a query with LIMIT 0 does; and the sink of a write that is built only
// to look its names up, in a [readOnly] transaction, and is not run.
//
// The expressions without a column of the conditions are computed before any subquery, also before an
// EXISTS of the select list, as [build.constants] says.
//
// A subquery of a condition inside an OR is not computed here, but when the first row reaches its
// condition, or never. Its read keeps its place in the text, with the access "skipped" until then.
func (b build) compute(ctx context.Context, f *Filter, s *scan, conditions []condition, none bool) error {
	b.none = none
	if err := b.constants(conditions); err != nil {
		return err
	}
	if b.subs == nil {
		return b.settle(conditions)
	}
	var where []Condition
	if f != nil {
		where = f.Conditions
	}
	listed := b.list.subqueryItems()
	// at is the place of the value of each subquery of the WHERE, by its number, offsets the offset of
	// each scalar one, and items the item of each subquery of the select list.
	at, offsets := make(map[int]subqueryPlace), make(map[int]int)
	for i, c := range where {
		if e, ok := c.Value.(*Exists); ok {
			in, err := b.subs.existsAt(e, nil)
			if err != nil {
				return err
			}
			at[in.number] = subqueryPlace{condition: &conditions[i]}
		}
		for _, sub := range c.subqueries() {
			in, err := b.subs.at(sub, nil)
			if err != nil {
				return err
			}
			at[in.number] = subqueryPlace{condition: &conditions[i], tested: Expr(sub) == c.Tested}
			offsets[in.number] = sub.Offset
		}
	}
	for _, sub := range b.assigned {
		at[sub.number], offsets[sub.number] = subqueryPlace{into: sub.into}, sub.offset
	}
	// reads are the places in the reads of s of the subqueries of the conditions inside an OR.
	reads := make(map[int]int)
	if _, lookups := b.r.(readOnly); !none && !lookups {
		if err := b.subqueriesLater(ctx, s, where, conditions, reads); err != nil {
			return err
		}
	} else {
		for _, c := range leaves(where) {
			if c.Operator == stmt.OpExists {
				reads[c.Value.(*Exists).Number] = -1
			}
			for _, sub := range c.subqueries() {
				reads[sub.Number] = -1
			}
		}
	}
	later := make(map[int]bool)
	b.list.sets(func(e stmt.Expression, inOr bool) { later[e.Subquery] = inOr })
	items := make(map[int]*resultItem)
	for _, it := range listed {
		items[it.subquery.number] = it
		if it.scalar {
			offsets[it.subquery.number] = it.offset
		}
	}
	for _, in := range b.subs.all() {
		_, inList := items[in.number]
		_, inWhere := at[in.number]
		_, inOr := reads[in.number]
		_, inHaving := later[in.number]
		if !inList && !inWhere && !inOr && !inHaving {
			return internalError("the subquery %v in neither the select list, SET, the WHERE, nor the HAVING", in.number)
		}
	}
	if _, lookups := b.r.(readOnly); none || lookups {
		for _, p := range at {
			p.set(null())
		}
		for _, it := range listed {
			it.value = null()
		}
		return b.settle(conditions)
	}
	for _, in := range b.subs.all() {
		if later[in.number] || in.lateral != nil {
			if err := b.atStart(in); err != nil {
				return err
			}
		}
	}
	var values []*s4qlpb.Value
	// scalars are the places of the scalar subqueries, in the order of the text, and matches those
	// of the planted bug noRowMatches.
	var scalars, matches []subqueryPlace
	all := b.subs.all()
	if b.how.bugs.subqueriesReversed {
		// The planted bug: the last in the text first.
		all = slices.Clone(all)
		slices.Reverse(all)
	}
	for _, in := range all {
		it, inList := items[in.number]
		p := at[in.number]
		if in.lateral != nil {
			in.lateral.start(ctx, b, s)
			continue
		}
		if _, inOr := reads[in.number]; inOr {
			reads[in.number] = len(s.subqueries)
			s.subqueries = append(s.subqueries, subqueryRead{access: "skipped"})
			continue
		}
		if later[in.number] {
			// Inside an OR of HAVING, for the first group that reaches it.
			at := len(s.subqueries)
			s.subqueries = append(s.subqueries, subqueryRead{access: "skipped"})
			in.set.first = func() (err error) {
				s.subqueries[at], err = b.readSet(ctx, in)
				return err
			}
			continue
		}
		if in.set != nil {
			read, err := b.readSet(ctx, in)
			if err != nil {
				return err
			}
			s.subqueries = append(s.subqueries, read)
			continue
		}
		if in.exists {
			v, read, err := b.exists(ctx, in)
			if err != nil {
				return err
			}
			s.subqueries = append(s.subqueries, read)
			if inList {
				it.value = v
			} else {
				p.set(v)
			}
			continue
		}
		if inList {
			p = subqueryPlace{into: func(v *s4qlpb.Value) { it.value = v }}
		}
		v, read, err := b.value(ctx, in, offsets[in.number])
		if err != nil {
			return err
		}
		if b.how.bugs.keepValue && b.how.e != nil {
			// The planted bug: the value of the last run of a statement whose plan prints alike.
			key := fmt.Sprint(in.number, "\n", Format(in.query))
			if kept, ok := b.how.e.kept.Load(key); ok {
				v = kept.(*s4qlpb.Value)
			}
			b.how.e.kept.Store(key, v)
		}
		if b.how.bugs.noRowMatches && !read.found {
			matches = append(matches, p)
		}
		s.subqueries = append(s.subqueries, read)
		values, scalars = append(values, v), append(scalars, p)
	}
	if b.how.bugs.subqueriesReversed {
		// The values in the order of the text again, so that only the order of their computation is the
		// planted bug's.
		slices.Reverse(values)
		slices.Reverse(scalars)
	}
	if b.how.bugs.swapSubqueries && len(values) > 1 {
		// The planted bug: the first subquery gets the value of the second, and the second that of the
		// first.
		values[0], values[1] = values[1], values[0]
	}
	if b.how.observe != nil {
		// The hook of the tests, which may give other values.
		values = b.how.observe(ctx, values)
	}
	for j, p := range scalars {
		p.set(values[j])
	}
	if err := b.settle(conditions); err != nil {
		return err
	}
	for _, p := range matches {
		c := p.condition
		if c == nil {
			continue
		}
		if c.once {
			c.outcome = true
			continue
		}
		// The planted bug: no row makes the comparison true of every row whose column is not NULL.
		c.op, c.value, c.test = stmt.OpIsNotNull, nil, nil
		if c.position < 0 {
			// A condition that tests an expression has no column; the bug makes it true of every row.
			c.op, c.position = stmt.OpIsNotNull, 0
		}
	}
	return nil
}

// subqueryPlace is where the value of a subquery of the WHERE goes: what its condition tests, if
// tested, and otherwise the value that the condition compares it with; or, for one of the select list or
// SET, what into does with it.
type subqueryPlace struct {
	condition *condition
	tested    bool
	into      func(v *s4qlpb.Value)
}

// assigned is the subquery of the number that is a value of SET, and stands at the offset, before it is
// computed.
type assigned struct {
	number, offset int
	into           func(v *s4qlpb.Value)
}

// set the value of the subquery to v.
func (p subqueryPlace) set(v *s4qlpb.Value) {
	if p.into != nil {
		p.into(v)
		return
	}
	if p.tested {
		p.condition.tested = v
		return
	}
	p.condition.value = compared(v)
}

// exists of the subquery of EXISTS in, and what it read: the integer 1 if a row of its table passes
// its conditions, and 0 if none does, or if its LIMIT is 0, which reads nothing. Its rows come forward
// by the access of its conditions, as [reading.inner] says, and it evaluates the conditions of each
// row in that order up to the first row that passes them, and stops there: so an evaluation error of
// a row before that one fails the statement, and one of a row after it does not come. Its select
// list is not computed, and its ORDER BY is looked up and checked, and not built: SQLite drops the
// ORDER BY of EXISTS, and so does s4ql, since a LIMIT of 1 or more keeps the first row that passes
// whatever the order, which can thus tie.
func (b build) exists(ctx context.Context, in *inner) (*s4qlpb.Value, subqueryRead, error) {
	if in.limit != nil && in.n == 0 {
		return truth(false), subqueryRead{access: "none"}, nil
	}
	// The expressions without a column of its conditions are computed when the subquery is.
	if err := b.constants(in.conditions); err != nil {
		return nil, subqueryRead{}, err
	}
	if err := b.settle(in.conditions); err != nil {
		return nil, subqueryRead{}, err
	}
	if in.filter != nil {
		inside := build{r: b.r, how: b.how.inner(in.number)}
		if err := inside.reach(ctx, in.s, in.conditions); err != nil {
			return nil, subqueryRead{}, err
		}
	} else {
		in.s.access.columns = b.how.names.of(in.s.table)
	}
	var src source = in.s
	if in.filter != nil {
		src = &filter{src: src, conditions: in.conditions, limit: b.limit}
	}
	read := readOf(in.s.access)
	read.of = in.s
	before := b.r.rowsRead()
	for row, err := range src.rows(ctx) {
		if err != nil {
			read.rows = b.r.rowsRead() - before
			return nil, read, err
		}
		for _, bound := range in.listed {
			// The planted bug existsComputesList.
			if _, err := bound.Eval(row); err != nil {
				return nil, subqueryRead{}, fromExpr(err)
			}
		}
		read.found = true
		if !b.how.bugs.existsReadsOn {
			break
		}
	}
	read.rows = b.r.rowsRead() - before
	// The planted bug existsAlways gives 1 also without a row.
	return truth(read.found || b.how.bugs.existsAlways), read, nil
}

// ofExists reports whether a statement of the subqueries s has a subquery of EXISTS; false for nil
// subqueries.
func (s *subqueries) ofExists() bool {
	return slices.ContainsFunc(s.all(), func(in *inner) bool { return in.exists })
}

// ofSets reports whether a statement of the subqueries s has IN of a subquery; false for nil subqueries.
func (s *subqueries) ofSets() bool {
	return slices.ContainsFunc(s.all(), func(in *inner) bool { return in.set != nil })
}

// ofAggregate reports whether a statement of the subqueries s has an aggregate scalar subquery;
// false for nil subqueries.
func (s *subqueries) ofAggregate() bool {
	return slices.ContainsFunc(s.all(), func(in *inner) bool { return in.agg != nil })
}

// truth of b as SQLite gives it: the integer 1 for true, and 0 for false.
func truth(b bool) *s4qlpb.Value {
	if b {
		return s4qlpb.Value_builder{Integer: new(int64(1))}.Build()
	}
	return s4qlpb.Value_builder{Integer: new(int64(0))}.Build()
}

// value of the subquery in, whose opening parenthesis is at offset in the text, and what it read:
// its single result, NULL without a row, and a [subqueryRowsError] once it finds
// a second row, which it stops at, unless its LIMIT is 1, which stops it at its first. Its rows come
// forward by its access, as [reading.inner] says, and in the order of its ORDER BY where it has a
// LIMIT, which then decides them. Without a LIMIT, the order of its rows decides nothing but which
// error it gives, so its access is that of its conditions alone, and it sorts nothing: an ORDER BY
// without LIMIT is looked up and checked, and not built. So a statement whose subquery fails gives
// the same error on every run: the evaluation error of a row before its second, in that order, or
// else the error of the second row.
func (b build) value(ctx context.Context, in *inner, offset int) (*s4qlpb.Value, subqueryRead, error) {
	if in.limit != nil && in.n == 0 && !b.how.bugs.limitZeroRow {
		// LIMIT 0 gives no row, and reads none; the planted bug limitZeroRow reads the first.
		return null(), subqueryRead{access: "none"}, nil
	}
	// The subquery's arguments are bound already. A sort by an aggregate
	// still needs the length limit for each finished group's sort record.
	// The expressions without a column of its conditions are computed when the subquery is.
	if err := b.constants(in.conditions); err != nil {
		return nil, subqueryRead{}, err
	}
	if err := b.settle(in.conditions); err != nil {
		return nil, subqueryRead{}, err
	}
	inside := build{r: b.r, how: b.how.inner(in.number), limit: b.limit, list: in.list}
	if in.by.grouped || in.limit != nil && !b.how.bugs.orderIgnored {
		// Else the planted bug orderIgnored: the access of the conditions alone, whose first row is
		// taken.
		inside.order = in.by
	}
	inside.order.limited = in.limit != nil
	inside.order.turnMixed, inside.order.ascendLast, inside.order.skipGap = inside.how.bugs.turnMixed, inside.how.bugs.ascendLast, inside.how.bugs.skipGap
	inside.order.end = in.list.endOf(in.s, inside.order)
	if in.filter != nil || inside.order.columns != nil || inside.order.distinct != nil || inside.order.end != nil {
		if err := inside.reach(ctx, in.s, in.conditions); err != nil {
			return nil, subqueryRead{}, err
		}
	} else {
		in.s.access.columns = b.how.names.of(in.s.table)
	}
	// stop is the number of rows that the subquery gives at most: one with LIMIT 1, and else two, the
	// second of which fails it. A LIMIT of 0 reads nothing, but with the planted bug limitZeroRow,
	// which reads its first row. The planted bug firstOfSeveral stops at the first row always.
	stop := 2
	if in.limit != nil && in.n < 2 || b.how.bugs.firstOfSeveral || b.how.bugs.groupScalarFirst && in.by.grouped {
		// The planted bug groupScalarFirst stops at the first passing group.
		stop = 1
	}
	var src source = in.s
	if b.how.outside != nil {
		// The planted bug outsideTx: the scan reads the newest state that is committed.
		outside := *in.s
		outside.r = b.how.outside
		src = &outside
	} else if in.agg != nil && b.how.aggSubOutside != nil && (b.how.bugs.aggSubqueryOutsideTx || in.by.grouped) {
		// The planted bug aggSubqueryOutsideTx reads committed state for every aggregate
		// subquery. With groupScalarOutside alone, only grouped subqueries do.
		outside := *in.s
		outside.r = b.how.aggSubOutside
		src = &outside
	}
	if in.filter != nil {
		src = &filter{src: src, conditions: in.conditions, limit: b.limit}
	}
	if in.agg != nil {
		// Project after the aggregate so the scalar row limit never truncates its input.
		a, err := inside.groupedRows(ctx, src)
		if err != nil {
			return nil, subqueryRead{}, err
		}
		src = a
		if in.list.spooling() {
			if b.how.bugs.groupRankLast && in.n == 1 {
				// The planted bug retains the last group under LIMIT 1.
				for i := range in.list.keys {
					in.list.keys[i].descending = !in.list.keys[i].descending
				}
			}
			src = inside.spoolGroups(src, in.s, true, in.n)
		} else {
			src = &resultRows{src: src, list: in.list}
		}
	}
	position := in.position
	if in.by.distinct != nil {
		var err error
		if src, err = inside.distinctRows(ctx, src, in.by.distinct, in.limit != nil, in.n); err != nil {
			return nil, subqueryRead{}, err
		}
		position = 0
	}
	read := readOf(in.s.access)
	read.of = in.s
	before := b.r.rowsRead()
	failed := func(err error) (*s4qlpb.Value, subqueryRead, error) {
		read.rows = b.r.rowsRead() - before
		return nil, read, err
	}
	v := null()
	var found int
	for row, err := range src.rows(ctx) {
		if err != nil {
			return failed(err)
		}
		if position < 0 || position >= len(row) {
			return nil, subqueryRead{}, internalError("a subquery of the column at %v of a row of %v values", position, len(row))
		}
		if err := asked(row[position], position); err != nil {
			return failed(err)
		}
		if b.how.bugs.firstNotNull && row[position].HasNull() {
			// The planted bug: a row whose value is NULL is passed over.
			continue
		}
		found++
		if b.how.bugs.lastRow {
			// The planted bug: every row is read, past a LIMIT and past a second row, and the last gives
			// the value.
			v, read.found = row[position], true
			continue
		}
		if found == 2 {
			return failed(&subqueryRowsError{offset: offset})
		}
		v, read.found = row[position], true
		if found == stop {
			break
		}
	}
	read.rows = b.r.rowsRead() - before
	if b.how.bugs.aggSubqueryNullZero && in.agg != nil && v.HasNull() && len(in.list.items) == 1 && in.list.items[0].resultClass == classInteger {
		// The planted bug: NULL result of an integer aggregate subquery treated as 0.
		v = s4qlpb.Value_builder{Integer: new(int64(0))}.Build()
	}
	return v, read, nil
}

// readOf the access a, as the event of a statement names it: its access, its index, and its order.
func readOf(a access) subqueryRead {
	kind, index, order := a.describe()
	return subqueryRead{access: kind, index: index, order: order}
}

// rowValueMisused is SQLite's `row value misused`, of a subquery of more than one column compared
// with a column, at the offset of the left side of the comparison, or -1 where SQLite gives none.
func rowValueMisused(offset int) error {
	return &sqlerr.Error{Code: sqlerr.CodeError, ExtendedCode: sqlerr.CodeError, Message: "row value misused", Offset: offset}
}

// subSelectColumns is SQLite's `sub-select returns %d columns - expected 1`, of a subquery of n
// columns compared with a column in an update or a delete.
func subSelectColumns(n int) error {
	return &sqlerr.Error{Code: sqlerr.CodeError, ExtendedCode: sqlerr.CodeError, Message: fmt.Sprintf("sub-select returns %v columns - expected 1", n), Offset: -1}
}
