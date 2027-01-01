package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// A correlated subquery names columns of the statement around it, and so has a value for each row of
// that statement. It runs as the same subquery with a ? in place of each of those columns, with the
// values of the row as the arguments, whenever a row reaches the condition, the result column, or the
// assignment that has it. So its keys and its indexes serve those values as they serve any argument,
// and each run has the access, the order, and the errors of [build.value], [build.exists], or
// [build.readSet].
//
// The names are resolved once, as the text has them, by [subqueries.names]. The build of the statement
// then checks the subquery with the parameters, each with a value of the type of its column that is not
// NULL, so that every refusal comes before any row is read and does not depend on a row.

// lateral is a correlated subquery.
type lateral struct {
	in *inner
	// query is the subquery with a parameter for each of columns, which are the positions of the columns of
	// the statement that it names, in the order of their parameters after those of the statement.
	query   *Query
	columns []int
	// names of those columns, and of aliases of the statement, as the subquery writes them.
	names []outsideName
	// result is the position of the column of the statement that is the one result column of a scalar
	// subquery, or -1. The query then gives a column of the key of its table in its place.
	result int
	// refused is what is not supported in how the subquery names a column of the statement, or nil.
	refused *stmt.NotSupportedError
	// checked is the build of the subquery with the values that stand for any row.
	checked build
	// template holds the rewritten names before any row binds them.
	template *subqueries
	// kinds of the parameters standing for the outer row during checking.
	kinds []byte
	// run of the subquery reads in the context of the statement, records what it reads in the reads of the scan,
	// at the place at, and gives an error of its rows the offset.
	ctx    context.Context
	scan   *scan
	at     int
	offset int
	// tables of the subquery, which no run looks up again.
	tables *tableCache
	// usage of the spools of the runs, or nil before the first.
	usage *core.SpoolUsage
	// kept is the row of the planted bugs of [lateral.lateralRow], and last the value of lateralRowKept.
	kept []*s4qlpb.Value
	last *s4qlpb.Value
}

// outsideName is a name in a subquery that the statement around it has, the column at position, or an
// alias of its select list, for a position of -1.
type outsideName struct {
	name     stmt.Name
	at       clause
	position int
}

// outside gives the names of the subquery in that only the statement around it has, in the order of their
// clauses, and those that are ambiguous there. A name that is an alias of the subquery itself is one
// of the statement only in its select list.
func (s *subqueries) outside(in *inner, of map[string]int) (names []outsideName, ambiguous []stmt.Name) {
	if s.outer == nil {
		return nil, nil
	}
	outer := columnPositions(s.outer)
	own := in.aliases()
	namesOf(in.query, func(n stmt.Name, at clause) {
		if _, local := of[n.Fold()]; local && !s.bugs.outward(in, n, outer) || ambiguousColumn(of, n) || at != inList && own[n.Fold()] {
			return
		}
		position, found := outer[n.Fold()]
		switch _, alias := s.aliases[n.Fold()]; {
		case ambiguousColumn(outer, n):
			ambiguous = append(ambiguous, n)
		case found:
			names = append(names, outsideName{name: n, at: at, position: position})
		case alias:
			names = append(names, outsideName{name: n, at: at, position: -1})
		}
	})
	return names, ambiguous
}

// aliases of the select list of the subquery, by their folds.
func (in *inner) aliases() map[string]bool {
	aliases := map[string]bool{}
	for _, c := range in.project.Results {
		if c.Alias != (stmt.Name{}) {
			aliases[c.Alias.Fold()] = true
		}
	}
	return aliases
}

// outerAggregate refuses an aggregate of columns outside a subquery alone, where names are those that only the
// statement around it has.
func outerAggregate(names []outsideName) *stmt.NotSupportedError {
	return &stmt.NotSupportedError{What: "aggregate of columns outside a subquery alone", Offset: names[0].name.Offset}
}

// outerAggregates reports whether a subquery has an aggregate that [outerAggregate] refuses. SQLite takes it for
// one of the statement, whose misuse it gives in an order of its own.
func (s *subqueries) outerAggregates() bool {
	return slices.ContainsFunc(s.all(), func(in *inner) bool {
		return in.lateral != nil && in.agg != nil && s.hasOuterAggregate(in)
	})
}

// hasOuterAggregate reports whether the subquery in, whose table is found, has an aggregate that [outerAggregate] refuses.
func (s *subqueries) hasOuterAggregate(in *inner) bool {
	of := columnPositions(in.s.table)
	names, _ := s.outside(in, of)
	return in.outerAggregate(s.known(in, of, names))
}

// known gives the columns of the subquery in, whose names of the statement are names, and each name that neither
// the subquery nor the statement has, which makes no aggregate one of the statement.
func (s *subqueries) known(in *inner, of map[string]int, names []outsideName) map[string]int {
	known, own := maps.Clone(of), in.aliases()
	namesOf(in.query, func(n stmt.Name, _ clause) {
		fold := n.Fold()
		if _, local := of[fold]; !local && !own[fold] && !slices.ContainsFunc(names, func(o outsideName) bool { return o.name.Fold() == fold }) {
			known[fold] = -1
		}
	})
	return known
}

// unordered refuses the subquery in, whose names of the statement around it are names, where SQLite gives its
// errors in an order of their own, or gives nil. SQLite takes a subquery for one without an aggregate that is one
// of the statement, has errors of its own for an alias of an aggregate or of a window function, and tells an alias
// of the statement from one of the subquery with the same name. The refusal comes before any other error of the
// subquery, and any later one of the statement.
func (s *subqueries) unordered(in *inner, names []outsideName) error {
	for _, n := range names {
		switch alias := s.aliases[n.name.Fold()]; {
		case n.position >= 0:
		case alias.window, in.set != nil && alias.agg:
			// Written in place of its alias, the aggregate or window function could read the rows of the subquery.
			return &stmt.NotSupportedError{What: "alias of an aggregate or a window function of the select list in a subquery", Offset: n.name.Offset}
		case in.set != nil && in.aliases()[n.name.Fold()]:
			return aliasOutside(n.name.Offset)
		}
	}
	if in.agg != nil && names != nil && (in.set != nil || in.agg.GroupBy == nil && len(in.agg.Having) > 0) && s.hasOuterAggregate(in) {
		return outerAggregate(names)
	}
	return nil
}

// aliasOutside refuses the alias of the statement in a subquery, where it stands at the offset.
func aliasOutside(offset int) *stmt.NotSupportedError {
	return &stmt.NotSupportedError{What: "alias of the select list in a subquery", Offset: offset}
}

// listedAggregate refuses an aggregate of the columns of the statement alone in a subquery of its select list, or
// gives nil. SQLite takes the statement for one of an aggregate then, whose errors have another text.
func (s *subqueries) listedAggregate() error {
	for _, in := range s.all() {
		if in.lateral == nil || in.agg == nil || in.value == nil {
			continue
		}
		names := in.outerInFilter()
		if names == nil && s.hasOuterAggregate(in) {
			names, _ = s.outside(in, columnPositions(in.s.table))
		}
		if names != nil {
			return outerAggregate(names)
		}
	}
	return nil
}

// outerAggregate reports whether the subquery, whose table has the columns of, has an aggregate of columns of the
// statement around it alone, but for one in its WHERE.
func (in *inner) outerAggregate(of map[string]int) bool {
	if in.list != nil {
		return in.list.scope.outerAgg
	}
	aliases := map[string]resultAlias{}
	var scope expressionScope
	for _, c := range in.project.Results {
		var item expressionScope
		if a, ok := c.Value.(*Arithmetic); ok {
			item = aliasScope(a.Expression, of, nil)
		} else if c.Value == nil && !c.Star {
			item = aliasScope(stmt.Expression{Kind: stmt.ExprColumn, Column: c.Column}, of, nil)
		}
		scope.include(item)
		if _, ok := aliases[c.Alias.Fold()]; !ok && c.Alias != (stmt.Name{}) {
			aliases[c.Alias.Fold()] = resultAlias{expressionScope: item}
		}
	}
	for _, e := range slices.Concat(in.agg.GroupBy, in.agg.Having) {
		scope.include(aliasScope(e, of, aliases))
	}
	if in.order != nil {
		for _, c := range in.order.Columns {
			scope.include(aliasScope(c.Expression, of, aliases))
		}
	}
	return scope.outerAgg
}

// draws reports whether a subquery that runs for each row of the statement around it, and of whose number counts, or nil for all, says so, calls
// randomblob.
func (s *subqueries) draws(counts func(number int) bool) bool {
	random := false
	for _, in := range s.all() {
		if in.lateral != nil && (counts == nil || counts(in.number)) {
			expressionsOf(in.query, func(e stmt.Expression, _ clause) { random = random || e.Random() })
		}
	}
	return random
}

// refuse the subquery for what the text has at the offset, unless it is refused for something before it.
func (l *lateral) refuse(what string, offset int) {
	if l.refused == nil || offset < l.refused.Offset {
		l.refused = &stmt.NotSupportedError{What: what, Offset: offset}
	}
}

// correlate the subquery in, whose names are resolved, with the statement around it, where names are those
// that only the statement has: it plans the subquery with parameters, and builds it with the values that
// stand for any row.
func (s *subqueries) correlate(ctx context.Context, b build, in *inner, of map[string]int, names []outsideName) error {
	if in.set != nil {
		if err := s.unordered(in, names); err != nil {
			return err
		}
	}
	l := &lateral{in: in, result: -1, names: names}
	in.lateral = l
	outer := columnPositions(s.outer)
	own, listed, numbers := in.aliases(), map[string]bool{}, map[int]int{}
	// alias refuses the first alias of the statement. SQLite looks every other name up before that.
	var alias *stmt.NotSupportedError
	for _, n := range names {
		listed[n.name.Fold()] = listed[n.name.Fold()] || n.at == inList
		if n.position < 0 {
			if alias == nil || n.name.Offset < alias.Offset {
				alias = aliasOutside(n.name.Offset)
			}
		} else if columnClass(s.outer.GetColumns()[n.position].GetType()).several() {
			l.refused = severalIn("a column outside a subquery", n.name.Offset).(*stmt.NotSupportedError)
		}
		if numbers[n.position] == 0 {
			l.columns = append(l.columns, n.position)
			numbers[n.position] = len(b.args) + len(l.columns)
		}
	}
	namesOf(in.query, func(n stmt.Name, at clause) {
		if at != inList && own[n.Fold()] && listed[n.Fold()] {
			l.refuse("column outside a subquery that has the name of an alias in it", n.Offset)
		}
	})
	// outside reports whether a term of the ORDER BY or of the GROUP BY is a name that only the statement has.
	outside := func(n stmt.Name) bool {
		_, local := of[n.Fold()]
		_, found := outer[n.Fold()]
		_, aliased := s.aliases[n.Fold()]
		return !local && !ambiguousColumn(of, n) && !own[n.Fold()] && (found || aliased && !ambiguousColumn(outer, n))
	}
	if in.order != nil {
		for _, c := range in.order.Columns {
			if c.Result == 0 && c.Position == 0 && outside(c.Column) {
				l.refuse("column outside a subquery in its ORDER BY", c.Column.Offset)
			}
		}
	}
	if n, ok := sharedName(in, of, outside); ok {
		l.refuse("column of a table outside a subquery that has the name of a table in it, beside a column in the subquery of the same name", n.Offset)
	}
	if in.agg != nil {
		for _, e := range in.agg.GroupBy {
			if e.Kind == stmt.ExprColumn && outside(e.Column) {
				l.refuse("column outside a subquery in its GROUP BY", e.Column.Offset)
			}
		}
		if s.hasOuterAggregate(in) {
			refused := outerAggregate(names)
			l.refuse(refused.What, refused.Offset)
		}
	}

	selected := in.query.Select
	if in.set == nil && !in.exists && in.agg == nil && len(in.project.Columns) == 1 {
		if name := in.project.Columns[0]; in.position < 0 {
			if in.project.Distinct {
				l.refuse("DISTINCT of a column outside a subquery", in.project.DistinctAt)
			}
			if l.refused == nil {
				l.result = outer[name.Fold()]
			}
			// The key is not NULL, and has a value in every row.
			key := displayName(in.s.table.GetColumns()[primaryKey(in.s.table)[0]].GetName())
			selected = new(*selected)
			selected.Columns = []stmt.Name{{Raw: identifier(key), Value: key}}
		}
	}
	refused := l.refused
	switch {
	case refused == nil:
		l.refused = alias
	case in.set == nil || s.bugs.nestedNamesLost:
		return nil
	default:
		// SQLite's errors of the other names come before a refusal, and those of a subquery of IN are not looked
		// up yet.
		selected = localTerms(selected, in.s.table, outside)
	}
	selected = selected.WithArguments(func(n stmt.Name) int {
		if _, local := of[n.Fold()]; local && !s.bugs.outward(in, n, outer) || ambiguousColumn(of, n) && !s.bugs.nestedNameArgument || own[n.Fold()] && !listed[n.Fold()] {
			return 0
		}
		position, ok := outer[n.Fold()]
		if !ok {
			if _, alias := s.aliases[n.Fold()]; !alias {
				return 0
			}
			position = -1
		}
		return numbers[position]
	})
	if b.how.bugs.lateralTurned && !in.exists && len(selected.OrderBy) > 0 {
		selected.OrderBy = slices.Clone(selected.OrderBy)
		selected.OrderBy[0].Descending = !selected.OrderBy[0].Descending
	}
	l.query = queryOf(selected)
	l.query.Set, l.query.Select = in.query.Set, selected
	if a, _ := l.query.aggregate(); a != nil && in.set != nil {
		// Nothing else has looked at what the aliases in its GROUP BY decide.
		a.Refused = in.agg.Refused
	}
	l.query.nameParameters(func(number int) string {
		if at := number - len(b.args) - 1; at >= 0 && at < len(l.columns) {
			return l.nameOf(s.outer, at)
		}
		return ""
	})

	return s.checkLateral(ctx, b, l, refused)
}

// checkLateral binds the rewritten query to this run's arguments and the
// types of the outer columns. A row can supply NULL in place of any value.
func (s *subqueries) checkLateral(ctx context.Context, b build, l *lateral, refused *stmt.NotSupportedError) error {
	l.tables = &tableCache{reader: b.r}
	if _, writes := b.r.(writer); writes && b.how.bugs.lateralCommitted {
		l.tables.reader = committedReader{reader: b.r, db: b.how.e.db}
	}
	values := make([]*s4qlpb.Value, len(s.outer.GetColumns()))
	for _, position := range l.columns {
		if position >= 0 {
			values[position] = anyValue(s.outer.GetColumns()[position].GetType())
			if b.level.onlyNull(position) {
				values[position] = s4qlpb.Value_builder{Null: &s4qlpb.Null{}}.Build()
			}
		}
	}
	l.checked = l.build(b, values)
	l.checked.how.kept = b.how.kept.part(part{lateral: l.in.number})
	if l.checked.how.kept != nil {
		l.kinds = typesOf(l.checked.args[len(b.args):])
	}
	in := l.checked.subs.list[0]
	in.stands = l.result >= 0
	err := l.resolve(ctx, l.checked, in)
	if err == nil && l.template == nil && l.checked.how.kept != nil {
		l.template = l.checked.subs.clone(nil, nil, nil)
	}
	if refused != nil {
		l.refused = refused
		if _, ok := errors.AsType[*stmt.NotSupportedError](err); ok {
			return nil
		}
		return err
	}
	if err != nil {
		return l.keep(err)
	}
	if err := l.checked.refusedNames(); err != nil {
		return l.keep(err)
	}
	if in.set != nil {
		// An error of the values that stand for any row is none of a row.
		set := l.in.set
		set.lateral, set.class, set.name = l, in.set.class, in.set.name
		set.misuse, set.long, set.refused = in.set.misuse, in.set.long, l.named(b, s.outer, in.set.refused)
	}
	return nil
}

// sharedName gives the first name in the terms of the subquery in that has a table before it which the subquery
// has too, but without the column, so that it is one of the statement, where another name there is without a
// table and that of a column of the subquery. Terms that differ in the two names alone can have one group, one
// aggregate, or one result column in a [stmt.Select]. A subquery of EXISTS, and one without DISTINCT,
// an ORDER BY, and an aggregate, compares no terms.
func sharedName(in *inner, of map[string]int, outside func(stmt.Name) bool) (stmt.Name, bool) {
	if in.exists || in.agg == nil && in.order == nil && !in.project.Distinct {
		return stmt.Name{}, false
	}
	shares := func(n stmt.Name) bool {
		table := stmt.Name{Value: n.Qualifier}.Fold() + "\x00"
		for name := range of {
			if n.Qualifier != "" && strings.HasPrefix(name, table) {
				return true
			}
		}
		return false
	}
	var names []stmt.Name
	var walk func(e stmt.Expression)
	walk = func(e stmt.Expression) {
		if e.Kind == stmt.ExprColumn {
			names = append(names, e.Column)
		}
		for _, o := range e.Operands {
			walk(o)
		}
	}
	s := in.query.Select
	for _, c := range s.Results {
		walk(c.Value.Expression)
	}
	for _, e := range slices.Concat(s.GroupBy, s.Having) {
		walk(e)
	}
	for _, c := range s.OrderBy {
		walk(c.Expression)
	}
	for _, n := range names {
		bare := stmt.Name{Value: n.Value, Raw: n.Raw}
		if _, local := of[bare.Fold()]; local && outside(n) && shares(n) && slices.ContainsFunc(names, func(o stmt.Name) bool { return o.Qualifier == "" && o.Fold() == bare.Fold() }) {
			return n, true
		}
	}
	return stmt.Name{}, false
}

// localTerms gives the select s of a refused subquery, whose table is t, with a column of the table in place of
// each term of its ORDER BY and its GROUP BY that is a name outside the subquery, so that the other names can
// be looked up. Where no name is of one column, a term of the ORDER BY becomes the first result column, so that
// the terms after it keep their numbers.
func localTerms(s *stmt.Select, t *s4qlpb.CreateTable, outside func(stmt.Name) bool) *stmt.Select {
	of, own := columnPositions(t), stmt.Name{}
	for _, c := range t.GetColumns() {
		n := stmt.Name{Value: displayName(c.GetName()), Raw: identifier(displayName(c.GetName()))}
		if table, _, scoped := strings.Cut(c.GetName(), "\x00"); scoped {
			n.Qualifier = table
		}
		if !ambiguousColumn(of, n) {
			own = n
			break
		}
	}
	out := *s
	out.OrderBy, out.GroupBy = nil, slices.Clone(s.GroupBy)
	for _, c := range s.OrderBy {
		if c.Result == 0 && c.Position == 0 && outside(c.Name) {
			if c.Name = own; own == (stmt.Name{}) {
				c.Result = 1
			}
		}
		out.OrderBy = append(out.OrderBy, c)
	}
	for i, e := range out.GroupBy {
		if e.Kind == stmt.ExprColumn && outside(e.Column) && own != (stmt.Name{}) {
			out.GroupBy[i].Column = own
		}
	}
	return &out
}

// nameOf the column of the statement, whose table is outer, that the parameter at i stands for, in a message.
func (l *lateral) nameOf(outer *s4qlpb.CreateTable, i int) string {
	if l.columns[i] < 0 {
		return "an alias"
	}
	return columnName(outer, l.columns[i])
}

// refuseLaterals refuses the correlated subqueries that would run on groups or on the rows of a DISTINCT: those
// of the select list, and those of IN in HAVING.
func (b build) refuseLaterals(refuse func(what string, offset int)) {
	if b.agg == nil && b.order.distinct == nil || b.list == nil {
		return
	}
	for _, it := range b.list.subqueryItems() {
		switch {
		case it.subquery.lateral == nil:
		case b.agg != nil:
			if what, offset := b.ungrouped(it.subquery.lateral); what != "" {
				refuse(what, offset)
				continue
			}
			refuse("correlated subquery in the select list beside an aggregate or a GROUP BY", it.offset)
		default:
			refuse("correlated subquery in the select list of a SELECT DISTINCT", it.offset)
		}
	}
	b.list.sets(func(e stmt.Expression, _ bool) {
		l := b.subs.list[e.Subquery-1].lateral
		if l != nil {
			if what, offset := b.ungrouped(l); what != "" {
				refuse(what, offset)
				return
			}
			refuse("correlated subquery in HAVING", e.Span.Start)
		}
	})
}

// ungrouped names the first column of the statement in the subquery of l that has no one value for a group, with its
// offset, or gives "". SQLite takes its value from a row of the group that it chooses. A column in an expression of
// GROUP BY passes, since the subquery can have the whole expression.
func (b build) ungrouped(l *lateral) (what string, offset int) {
	of := columnPositions(b.subs.outer)
	grouped := func(position int) bool {
		var has func(e stmt.Expression) bool
		has = func(e stmt.Expression) bool {
			return e.Kind == stmt.ExprColumn && of[e.Column.Fold()] == position || slices.ContainsFunc(e.Operands, has)
		}
		return slices.ContainsFunc(b.agg.GroupBy, has)
	}
	for _, n := range l.names {
		if n.position >= 0 && !grouped(n.position) && (what == "" || n.name.Offset < offset) {
			what, offset = "column outside GROUP BY in a correlated subquery", n.name.Offset
			if len(b.agg.GroupBy) == 0 {
				what = "column beside an aggregate in a correlated subquery"
			}
		}
	}
	return what, offset
}

// keep the refusal err of the checked subquery for its time, or give any other error, which its names have
// had already.
func (l *lateral) keep(err error) error {
	if refused, ok := errors.AsType[*stmt.NotSupportedError](err); ok {
		l.refuse(refused.What, refused.Offset)
		return nil
	}
	return err
}

// anyValue is a value of the type of a column that is not NULL.
func anyValue(t s4qlpb.Type) *s4qlpb.Value {
	switch t {
	case s4qlpb.Type_TYPE_REAL:
		return s4qlpb.Value_builder{Real: new(1.0)}.Build()
	case s4qlpb.Type_TYPE_TEXT:
		return s4qlpb.Value_builder{Text: new("")}.Build()
	case s4qlpb.Type_TYPE_BLOB:
		return s4qlpb.Value_builder{Blob: []byte{}}.Build()
	}
	return s4qlpb.Value_builder{Integer: new(int64(1))}.Build()
}

// nameParameters names each parameter of the query that name gives a name for.
func (q *Query) nameParameters(name func(number int) string) {
	named := func(e Expr) {
		if p, ok := e.(*Parameter); ok {
			p.column = name(p.Number)
		}
	}
	conditions := func(cs []Condition) {
		for _, c := range leaves(cs) {
			named(c.Tested)
			named(c.Value)
			for _, e := range c.List {
				named(e)
			}
		}
	}
	n := q.Root
	for n != nil {
		switch at := n.(type) {
		case *Project:
			n = at.Source
		case *Limit:
			n = at.Source
		case *Order:
			n = at.Source
		case *Aggregate:
			n = at.Source
		case *Filter:
			conditions(at.Conditions)
			n = at.Source
		case *Scan:
			for ; at != nil; at = at.Inner {
				conditions(at.On)
			}
			n = nil
		default:
			n = nil
		}
	}
}

// named gives the refusal err of the checked subquery with the name of the column of the statement, whose
// table is outer, in place of the argument that its message names.
func (l *lateral) named(b build, outer *s4qlpb.CreateTable, err error) error {
	refused, ok := errors.AsType[*stmt.NotSupportedError](err)
	if !ok {
		return err
	}
	for i := range l.columns {
		if rest, ok := strings.CutPrefix(refused.What, fmt.Sprintf("argument %v ", len(b.args)+i+1)); ok {
			return &stmt.NotSupportedError{What: l.nameOf(outer, i) + " " + rest, Offset: refused.Offset}
		}
	}
	return err
}

// build of the subquery for the row, whose plan and names it does not look at yet.
func (l *lateral) build(b build, row []*s4qlpb.Value) build {
	args := slices.Clip(b.args)
	for _, position := range l.columns {
		if position < 0 {
			// An alias, which is refused.
			args = append(args, null())
			continue
		}
		args = append(args, row[position])
	}
	if own := len(b.args); b.how.bugs.paramOuterCollides && own >= len(l.columns) {
		copy(args[own-len(l.columns):own], args[own:])
	}
	query := l.query
	if b.how.bugs.lateralNullMatches {
		query = nullMatched(query, args)
	}
	r := build{r: l.tables, args: args, limit: b.limit, env: b.env, how: b.how, columns: len(b.args) + 1}
	r.env.Set = nil
	r.how.kept = nil
	// A correlated set closes with its row. The statement must not retain it.
	r.how.sets = nil
	if l.template != nil {
		r.subs = l.template.clone(l.tables, nil, nil)
		return r
	}
	if b.how.bugs.nestedColumnEnds {
		r.columns = 0
	}
	r.subs = newSubqueries([]*Query{query})
	r.subs.outer = &s4qlpb.CreateTable{}
	in := r.subs.list[0]
	in.number, in.exists = l.in.number, l.in.exists
	if in.set != nil {
		in.set.not = l.in.set.not
	}
	return r
}

// resolve the names once. The rewritten query holds no other
// subqueries, but the rows of an IN still need a fresh source.
func (l *lateral) resolve(ctx context.Context, b build, in *inner) error {
	if l.template == nil {
		return b.subs.names(ctx, b, in)
	}
	if in.set != nil {
		return b.subs.buildSet(ctx, b, in)
	}
	return nil
}

// lengths of the values of the subquery, as [subqueries.lengths] and [subqueries.existsLengths] check them.
func (l *lateral) lengths() error {
	b := l.checked
	if in := b.subs.list[0]; in.exists {
		return b.subs.existsLengths(b, in)
	}
	return b.subs.lengths(b, &Subquery{Number: 1})
}

// bind the subquery for its refusals, and give the class and the name of its values, as [subqueries.bind]
// does and [subqueries.existsTypes].
func (l *lateral) bind(b build, outer *s4qlpb.CreateTable) (class, string, error) {
	c := l.checked
	if in := c.subs.list[0]; in.exists {
		return classInteger, "", l.named(b, outer, c.subs.existsTypes(c, in))
	}
	class, name, err := c.subs.bind(c, &Subquery{Number: 1})
	if l.result >= 0 {
		class = columnClass(outer.GetColumns()[l.result].GetType())
		name = fmt.Sprintf("subquery %v, of %v,", l.in.number, columnName(outer, l.result))
	}
	return class, name, l.named(b, outer, err)
}

// start of the statement: the subquery reads nothing yet, and has its place in the reads of the scan s.
func (l *lateral) start(ctx context.Context, b build, s *scan) {
	l.ctx, l.scan, l.at = ctx, s, len(s.subqueries)
	kept := l.checked.how.kept
	l.checked.args, l.checked.how = b.args, b.how
	l.checked.how.kept = kept
	s.subqueries = append(s.subqueries, subqueryRead{access: "skipped", correlated: true})
	switch {
	case b.how.usage == nil:
	case b.how.bugs.lateralUncharged:
		l.usage = (&core.SpoolUsage{}).Repeated()
	case b.how.bugs.lateralKeepsCharge:
		l.usage = b.how.usage
	default:
		l.usage = b.how.usage.Repeated()
	}
}

// prepared gives the build of the subquery for the row, with its names and values.
func (l *lateral) prepared(row []*s4qlpb.Value) (build, *inner, error) {
	if l.ctx == nil {
		return build{}, nil, internalError("a run of the subquery %v before the statement starts", l.in.number)
	}
	outer := l.lateralRow(row)
	for _, position := range l.columns {
		if position >= 0 {
			if err := asked(outer[position], position); err != nil {
				return build{}, nil, err
			}
		}
	}
	b := l.build(l.checked, outer)
	b.how.usage = l.usage
	b.how.bugs.firstOfSeveral = b.how.bugs.firstOfSeveral || b.how.bugs.lateralFirstTaken
	in := b.subs.list[0]
	// A NULL in the outer row can change both types and access. Use
	// the choice only on rows of the types that stood for the columns.
	k := l.checked.how.kept
	if k != nil {
		for i, kind := range l.kinds {
			if byte(b.args[len(l.checked.args)+i].WhichKind()) != kind {
				k = nil
				break
			}
		}
	}
	// The check of the statement has already saved its programs.
	// Never add another copy for every row of the first run.
	if k != nil && k.of != nil {
		b.how.kept = k
	}
	err := l.resolve(l.ctx, b, in)
	switch {
	case err != nil:
	case in.set != nil:
		err = errors.Join(in.set.misuse, in.set.long, in.set.refused)
	case in.exists:
		if err = b.subs.existsLengths(b, in); err == nil {
			err = b.subs.existsTypes(b, in)
		}
	default:
		if err = b.subs.lengths(b, &Subquery{Number: 1}); err == nil {
			_, _, err = b.subs.bind(b, &Subquery{Number: 1})
		}
	}
	b.how.kept = k
	if checked := l.checked.subs.list[0].list; err == nil && in.list != nil && checked != nil {
		for i := range in.list.aggTerms {
			in.list.aggTerms[i].order.settled = checked.aggTerms[i].order.settled
		}
	}
	if errors.Is(err, stmt.ErrNotSupported) {
		// The check of the statement has given every refusal.
		return b, in, internalError("a run of the subquery %v: %v", l.in.number, err)
	}
	return b, in, err
}

// value of the subquery for the row: that of a scalar one, or 1 or 0 for EXISTS.
func (l *lateral) value(row []*s4qlpb.Value) (*s4qlpb.Value, error) {
	b, in, err := l.prepared(row)
	if err != nil {
		return nil, err
	}
	var v *s4qlpb.Value
	var read subqueryRead
	if in.exists {
		v, read, err = b.exists(l.ctx, in)
	} else {
		v, read, err = b.value(l.ctx, in, l.offset)
	}
	l.record(read)
	l.endRun()
	if err == nil && l.result >= 0 && read.found {
		v = row[l.result]
		err = asked(v, l.result)
	}
	if b.how.bugs.lateralRowKept && err == nil && !in.exists {
		if !read.found && l.last != nil {
			v = l.last
		}
		l.last = cloneValue(v)
	}
	return v, err
}

// holds reports whether the value x is in the values of the subquery of IN for the row, or, for NOT IN, not in
// them.
func (l *lateral) holds(x scalar, row []*s4qlpb.Value) (ok bool, err error) {
	b, in, err := l.prepared(row)
	if err != nil {
		return false, err
	}
	defer func() {
		// Also when an operator of the subquery panics.
		if values := in.set.values; values != nil && values.held != nil {
			err = errors.Join(err, values.close(l.ctx))
		}
		l.endRun()
	}()
	read, err := b.readSet(l.ctx, in)
	l.record(read)
	if err != nil {
		return false, err
	}
	return in.set.holds(x)
}

// endRun of the subquery, whose spools are closed.
func (l *lateral) endRun() {
	if l.usage != nil && !l.checked.how.bugs.lateralKeepsCharge {
		l.usage.EndRun()
	}
}

// record what a run read.
func (l *lateral) record(read subqueryRead) {
	all := &l.scan.subqueries[l.at]
	rows, runs, found := all.rows+read.rows, all.runs+1, all.found || read.found
	if all.access != "skipped" && read.access == "none" {
		// A run that reads nothing does not hide how the others read.
		read = *all
	}
	*all = read
	all.rows, all.runs, all.found, all.correlated = rows, runs, found, true
	all.values, all.null, all.set = 0, false, false
}

// uses reports whether the subquery has a column of the statement at a position that in accepts; false for nil.
func (l *lateral) uses(in func(position int) bool) bool {
	return l != nil && slices.ContainsFunc(l.columns, in)
}

// lateralOf gives the lateral of the scalar subquery e, whose names are looked up, or nil for any other
// expression and for a subquery that is not correlated.
func (s *subqueries) lateralOf(e Expr) *lateral {
	if sub, ok := e.(*Subquery); ok && s != nil && sub.Number >= 1 && sub.Number <= len(s.list) {
		return s.list[sub.Number-1].lateral
	}
	return nil
}

// ownRows refuses a correlated subquery of the assignments set that reads the table t, which the update
// changes, or a table that its cascades c change, which can be nil. SQLite runs it for each row in turn, on the
// rows as the update has left them by then.
func (s *subqueries) ownRows(ctx context.Context, set []Assignment, t *s4qlpb.CreateTable, c *cascades) error {
	for _, a := range set {
		sub, ok := a.Value.(*Subquery)
		if !ok || s.list[sub.Number-1].lateral == nil {
			continue
		}
		for n := s.list[sub.Number-1].table; n != nil; n = n.Inner {
			if c != nil && fold(n.Table.Value) != fold(t.GetTable()) {
				reached, err := c.reached(ctx)
				if err != nil {
					return err
				}
				if reached[fold(n.Table.Value)] {
					return &stmt.NotSupportedError{What: "correlated subquery in SET that reads a table whose rows ON UPDATE CASCADE of the update changes", Offset: sub.Offset}
				}
			}
			if fold(n.Table.Value) == fold(t.GetTable()) {
				return &stmt.NotSupportedError{What: "correlated subquery in SET that reads the table of the update", Offset: sub.Offset}
			}
		}
	}
	return nil
}

// setSubquery is a subquery that is the value of an assignment, with the class and the name in a message of
// its value, and its lateral where it is correlated.
type setSubquery struct {
	class   class
	name    string
	lateral *lateral
}

// bindSubqueries of SET, in the order of the text, as [subqueries.bind] does.
func (u *update) bindSubqueries(b build) error {
	for i, e := range u.exprs {
		sub, ok := e.(*Subquery)
		if !ok {
			continue
		}
		class, name, err := b.subs.bind(b, sub)
		if err != nil {
			return err
		}
		if u.subqueries == nil {
			u.subqueries = map[int]*setSubquery{}
		}
		u.subqueries[i] = &setSubquery{class: class, name: strings.TrimSuffix(name, ","), lateral: b.subs.lateralOf(sub)}
	}
	return nil
}

// assigned gives the subqueries of SET that [build.compute] computes, or leaves for each row.
func (u *update) assigned() []assigned {
	var all []assigned
	for i, e := range u.exprs {
		if sub, ok := e.(*Subquery); ok {
			all = append(all, assigned{number: sub.Number, offset: sub.Offset, into: func(v *s4qlpb.Value) { u.values[i] = v }})
		}
	}
	return all
}

// tableCache gives the tables and the indexes of a transaction as they were when first asked for.
type tableCache struct {
	reader
	tables map[string]*s4qlpb.CreateTable
	lists  map[string][]*s4qlpb.CreateIndex
}

func (c *tableCache) table(ctx context.Context, name string) (*s4qlpb.CreateTable, error) {
	if t, ok := c.tables[name]; ok {
		return t, nil
	}
	t, err := c.reader.table(ctx, name)
	if err != nil {
		return nil, err
	}
	if c.tables == nil {
		c.tables = map[string]*s4qlpb.CreateTable{}
	}
	c.tables[name] = t
	return t, nil
}

func (c *tableCache) indexes(ctx context.Context, name string) ([]*s4qlpb.CreateIndex, error) {
	if ixs, ok := c.lists[name]; ok {
		return ixs, nil
	}
	ixs, err := c.reader.indexes(ctx, name)
	if err != nil {
		return nil, err
	}
	if c.lists == nil {
		c.lists = map[string][]*s4qlpb.CreateIndex{}
	}
	c.lists[name] = ixs
	return ixs, nil
}
