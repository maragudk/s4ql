package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/sqlerr"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// What a name or a position in ORDER BY and GROUP BY stands for is SQLite's: a name of ORDER BY is
// the first result column of that name, where the columns of a * have their own names, before it is a
// column of the table, and a name of GROUP BY is a column of the table before it is an alias. The
// statement pass resolves what the text alone tells, and the functions here the rest, once the tables
// are known.

// resolved gives the plan of the query with each alias in its GROUP BY, and in those of its subqueries,
// resolved on the tables of r, as [stmt.Select.ResolveGroups] says, or with the refusal of what is not
// supported then in [Aggregate.Refused]. A query of a table that does not exist stays as it is, since SQLite's `no such table`
// comes before every name.
func (q *Query) resolved(ctx context.Context, r reader, b nameBugs) (*Query, error) {
	if q.Body != nil {
		return q.resolvedBodies(ctx, r, b)
	}
	subqueries, err := resolvedSubqueries(ctx, r, q.Subqueries, b)
	if err != nil {
		return nil, err
	}
	resolved := *q
	resolved.Subqueries = subqueries
	s, err := resolvedGroups(ctx, r, q.aliased, b)
	if refused, ok := err.(*stmt.NotSupportedError); ok {
		resolved.Root, resolved.aliased = rootOf(q.aliased), nil
		a, _ := resolved.aggregate()
		a.Refused = refused
		return &resolved, nil
	}
	if err != nil {
		return nil, err
	}
	if s != nil {
		resolved.Root, resolved.aliased = rootOf(s), nil
		if q.Select != nil {
			resolved.Select = s
		}
	}
	return &resolved, nil
}

// resolvedBodies gives the query q with a body as [Query.resolved] does: each alias of a level resolved on
// the columns of the body that the level reads. The query is planned again then, since the terms of a GROUP BY
// decide with the others whether a level holds its body.
func (q *Query) resolvedBodies(ctx context.Context, r reader, b nameBugs) (*Query, error) {
	levels := []*level{{query: q, last: true}}
	aliased, correlated := q.aliased != nil, q.Body.Merged && q.Subqueries != nil
	for in := q.Body; in != nil; in = in.Query.Body {
		levels = append(levels, &level{query: in.Query})
		aliased = aliased || in.Query.aliased != nil
		correlated = correlated || in.Query.Body != nil && in.Query.Body.Merged && in.Query.Subqueries != nil
	}
	slices.Reverse(levels)
	// refused holds what is not supported in the GROUP BY of each level.
	refused := make([]*stmt.NotSupportedError, len(levels))
	if aliased {
		var inner *stmt.Select
		for i, l := range levels {
			if err := (build{r: r}).check(ctx, l, stageTables); err != nil {
				// The build of the query gives the error.
				return q, nil
			}
			s := *l.query.Select
			if i > 0 {
				body := *s.Body
				body.Select = inner
				s.Body = &body
			}
			of := columnPositions(l.table)
			resolved, err := s.ResolveGroups(func(name stmt.Name) int {
				switch _, ok := of[name.Fold()]; {
				case b.nameGroupAlias:
					// The planted bug: the alias wins.
					return 0
				case ok:
					return 1
				case ambiguousColumn(of, name):
					return 2
				}
				return 0
			})
			if err != nil && !errors.As(err, &refused[i]) {
				return nil, err
			}
			if inner = resolved; err != nil {
				inner = &s
			}
			if !l.last {
				if err := l.show(levels[i+1]); err != nil {
					return q, nil
				}
			}
		}
		planned := selectOf(inner)
		planned.Unread, planned.WithError, planned.Select = q.Unread, q.WithError, inner
		q = planned
	}

	// streams tells the levels with a subquery that names a column of their body. No such name survives in a
	// merged select, so the level streams its body.
	streams := make([]bool, len(levels))
	if correlated {
		for i, l := range levels {
			if err := (build{r: r}).check(ctx, l, stageTables); err != nil {
				return q, nil
			}
			names, err := l.correlated(ctx, r)
			if err != nil {
				return nil, err
			}
			streams[i] = names
			if !l.last {
				if err := l.show(levels[i+1]); err != nil {
					return q, nil
				}
			}
		}
	}

	resolved := *q
	at := &resolved
	for i := len(levels) - 1; ; i-- {
		var err error
		if at.Subqueries, err = resolvedSubqueries(ctx, r, at.Subqueries, b); err != nil {
			return nil, err
		}
		if at.aliased = nil; refused[i] != nil {
			a, _ := at.aggregate()
			a.Refused = refused[i]
		}
		if at.Body == nil {
			return &resolved, nil
		}
		body := *at.Body
		body.Merged = body.Merged && !streams[i]
		query := *body.Query
		body.Query, at.Body = &query, &body
		at = &query
	}
}

// correlated reports whether a subquery of the level, whose table is found, names a column of that table.
func (l *level) correlated(ctx context.Context, r reader) (bool, error) {
	s := newSubqueries(l.query.Subqueries)
	if s == nil || l.query.Body == nil {
		return false, nil
	}
	s.called(l.query.scan())
	s.outer = scopedTable(s.outerName, l.table)
	for _, in := range s.list {
		if err := in.find(ctx, r); err != nil {
			return false, err
		}
		if names, _ := s.outside(in, columnPositions(in.s.table)); names != nil {
			return true, nil
		}
	}
	return false, nil
}

// resolvedSubqueries gives the plans qs as [Query.resolved] does, for each its own table only.
func resolvedSubqueries(ctx context.Context, r reader, qs []*Query, b nameBugs) ([]*Query, error) {
	if !slices.ContainsFunc(qs, func(q *Query) bool { return q.aliased != nil }) {
		return qs, nil
	}
	resolved := make([]*Query, len(qs))
	for i, q := range qs {
		var err error
		if resolved[i], err = q.resolved(ctx, r, b); err != nil {
			return nil, err
		}
	}
	return resolved, nil
}

// resolvedGroups gives the select s with its grouping terms resolved, or nil if s is nil or a table of it
// does not exist.
func resolvedGroups(ctx context.Context, r reader, s *stmt.Select, b nameBugs) (*stmt.Select, error) {
	if s == nil {
		return nil, nil
	}
	names := []stmt.Name{s.Table}
	for _, j := range s.Joins {
		names = append(names, j.Table)
	}
	var tables []map[string]int
	for _, name := range names {
		t, err := r.table(ctx, name.Value)
		if err != nil {
			return nil, err
		}
		if t == nil {
			return nil, nil
		}
		tables = append(tables, columnPositions(t))
	}
	return s.ResolveGroups(func(name stmt.Name) int {
		n := 0
		if b.nameGroupAlias {
			// The planted bug: the alias wins.
			return n
		}
		for _, of := range tables {
			if _, ok := of[name.Fold()]; ok {
				n++
			}
		}
		return n
	})
}

// listed is a result column as ORDER BY finds it by its position and its name, with each * in the place
// of its columns.
type listed struct {
	name string // Folded, or "" for one without an alias.
	// column of a *, or the zero Name.
	column stmt.Name
	// result is the number, from 1, of any other result column.
	result int
}

// listedColumns of the projection p of the table t, where expanded says that [expandStars] writes each *
// as its columns, which counts in the numbers of the result columns after it. It stops after more columns
// than SQLite takes.
func listedColumns(p *Project, t *s4qlpb.CreateTable, expanded bool) []listed {
	results := p.Results
	if p.Star {
		results = []ResultColumn{{Star: true}}
	}
	var list []listed
	for i, c := range results {
		if !c.Star {
			l := listed{result: i + 1}
			if expanded {
				l.result = len(list) + 1
			}
			if c.Alias != (stmt.Name{}) {
				l.name = c.Alias.Fold()
			}
			list = append(list, l)
			continue
		}
		for _, column := range t.GetColumns() {
			table, name, joined := strings.Cut(column.GetName(), "\x00")
			ref := stmt.Name{Qualifier: table, Value: name, Raw: name}
			if !joined {
				ref = stmt.Name{Value: table, Raw: table}
			}
			if joined && c.StarTable.Raw != "" && c.StarTable.Fold() != fold(table) {
				continue
			}
			list = append(list, listed{name: fold(ref.Value), column: ref})
		}
		if len(list) > maxResultColumns {
			break
		}
	}
	return list
}

// resolvedOrder gives the ORDER BY o of the projection p of the table t with each term resolved that names a
// result column of a select list with a *, by its position or by its name: to the column of the *, or
// to the number of the result column. It keeps a position that no result column has, for
// [Order.misplaced] and [Order.beyond]. o is nil for a query without ORDER BY.
func resolvedOrder(p *Project, o *Order, t *s4qlpb.CreateTable, expanded bool, b nameBugs) *Order {
	if o == nil {
		return nil
	}
	order := *b.order(p, o, t)
	o = &order
	if !p.Star && !slices.ContainsFunc(p.Results, func(c ResultColumn) bool { return c.Star }) {
		order.width = max(len(p.Columns), len(p.Results))
		return &order
	}
	list := listedColumns(p, t, expanded)
	order.width = len(list)
	order.Columns = slices.Clone(o.Columns)
	for i, c := range order.Columns {
		list := b.listed(list, c)
		at := c.Position - 1
		if c.Position == 0 {
			if c.Expression.Present() || c.Column.Qualifier != "" || c.Result > 0 && !starBefore(p, c.Result) {
				// The pass has resolved it.
				continue
			}
			at = slices.IndexFunc(list, func(l listed) bool { return l.name != "" && l.name == c.Column.Fold() })
		}
		if at < 0 || at >= len(list) {
			continue
		}
		order.Columns[i].Position, order.Columns[i].Result = 0, list[at].result
		if column := list[at].column; column != (stmt.Name{}) {
			column.Offset = c.Column.Offset
			order.Columns[i].Column = column
		}
	}
	return &order
}

// starBefore reports whether a * comes before the result column of the number k, from 1, of p.
func starBefore(p *Project, k int) bool {
	return slices.ContainsFunc(p.Results[:k-1], func(c ResultColumn) bool { return c.Star })
}

// maxPosition is the largest position that SQLite holds. It refuses a larger one at once, as one below 1.
const maxPosition = 65535

// misplaced gives SQLite's error for the position of the term i of the ORDER BY, from 0, if no select list
// has it, which SQLite gives where it reads the term. A position after the end of the list only has
// the error of [Order.beyond].
func (o *Order) misplaced(i int) error {
	c := o.Columns[i]
	if c.Position >= 1 && c.Position <= maxPosition {
		return nil
	}
	return outOfRange(i, "ORDER", o.width, c.Column.Offset)
}

// beyond gives SQLite's error for the first position after the end of the select list, which comes after
// every name of the ORDER BY, or nil.
func (o *Order) beyond() error {
	for i, c := range o.Columns {
		if c.Position != 0 {
			return outOfRange(i, "ORDER", o.width, -1)
		}
	}
	return nil
}

// misplacedGroup gives the error of [Order.misplaced] for the grouping term e, at the index i, of a list of
// width result columns, or nil for a term that is no such position.
func misplacedGroup(e stmt.Expression, i, width int) error {
	if p, ok := e.Value.(stmt.Integer); !ok || e.Kind != stmt.ExprValue || p >= 1 && p <= maxPosition {
		return nil
	}
	return outOfRange(i, "GROUP", width, e.Span.Start)
}

// failedGroups gives SQLite's error for the grouping terms of a that comes after every name of them: for more
// terms than [maxResultColumns], for the first position after the end of the list of
// width result columns, or else for an aggregate of the select, whose table has the columns of. A term as
// it is written sees the aliases, and one that stands for a result column the values of the outer query.
func failedGroups(a *Aggregate, of map[string]int, aliases, values map[string]resultAlias, width int) error {
	keys := a.GroupBy
	if len(keys) > maxResultColumns {
		return &sqlerr.Error{Code: sqlerr.CodeError, ExtendedCode: sqlerr.CodeError, Message: "too many terms in GROUP BY clause", Offset: -1}
	}
	for i, e := range keys {
		if e.Kind == stmt.ExprValue {
			return outOfRange(i, "GROUP", width, -1)
		}
	}
	for i, e := range keys {
		seen := aliases
		if a.copied(i) {
			seen = values
		}
		// An aggregate that an alias inside a larger term stands for is none here.
		var aggregates func(e stmt.Expression) bool
		aggregates = func(e stmt.Expression) bool {
			return e.Kind == stmt.ExprAggregate && aliasScope(e, of, seen).agg || slices.ContainsFunc(e.Operands, aggregates)
		}
		if aggregates(e) {
			return aggregateInGroupBy()
		}
	}
	return nil
}

// copied reports whether the grouping term i is the expression of a result column, which a position or an
// alias stands for. SQLite has resolved its names in the select list, before that has aliases.
func (a *Aggregate) copied(i int) bool {
	return a.GroupBy[i].Span.Start < a.GroupOffsets[i]
}

func aggregateInGroupBy() error {
	return &sqlerr.Error{Code: sqlerr.CodeError, ExtendedCode: sqlerr.CodeError, Message: "aggregate functions are not allowed in the GROUP BY clause", Offset: -1}
}

// outOfRange is SQLite's error for the term i, from 0, of the clause, ORDER or GROUP, of a select list of
// width result columns.
func outOfRange(i int, clause string, width, offset int) error {
	return &sqlerr.Error{Code: sqlerr.CodeError, ExtendedCode: sqlerr.CodeError, Offset: offset,
		Message: fmt.Sprintf("%v %v BY term out of range - should be between 1 and %v", ordinal(i+1), clause, width)}
}

// ordinal of n as SQLite writes it, such as 1st, 12th, and 22nd.
func ordinal(n int) string {
	suffix := "th"
	if n/10%10 != 1 {
		switch n % 10 {
		case 1:
			suffix = "st"
		case 2:
			suffix = "nd"
		case 3:
			suffix = "rd"
		}
	}
	return fmt.Sprint(n, suffix)
}

// orderedTwice refuses the first term of the ORDER BY o of the table t that orders by what a term before it
// orders by, where only the table tells: a column with its table and without, or one of a * by its
// position and by its name. list is the select list of a query of [Project.Results], or nil.
func orderedTwice(t *s4qlpb.CreateTable, o *Order, list *resultList) error {
	if o == nil {
		return nil
	}
	of := columnPositions(t)
	seen := map[int]bool{}
	for _, c := range o.Columns {
		if c.Expression.Present() {
			continue
		}
		target, found := of[c.Column.Fold()]
		if c.Result > 0 && list != nil {
			i, err := list.item(c.Result)
			if err != nil {
				return err
			}
			if target = list.items[i].position; target < 0 {
				target = -i - 1
			}
		}
		if !found && c.Result == 0 {
			// A column of the statement around a subquery.
			continue
		}
		if seen[target] {
			return &stmt.NotSupportedError{What: "column named twice in ORDER BY; leave out the later one", Offset: c.Column.Offset}
		}
		seen[target] = true
	}
	return nil
}
