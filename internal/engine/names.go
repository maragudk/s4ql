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
	if q.bodies() != nil {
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
	root := levelsOf(q)
	levels := root.each()
	if slices.ContainsFunc(levels, func(l *level) bool { return l.query.aliased != nil }) {
		// selects holds that of each level, resolved.
		selects := map[*level]*stmt.Select{}
		// bodies are those of the levels, resolved, so that two reads of one stay two reads of one.
		bodies := map[*stmt.Body]*stmt.Body{}
		for _, l := range levels {
			if err := (build{r: r}).check(ctx, l, stageTables); err != nil {
				// The build of the query gives the error.
				return q, nil
			}
			s := *l.query.Select
			if l.items != nil {
				s.Joins = slices.Clone(s.Joins)
				for _, in := range l.in {
					of := &s.Body
					if in.item > 0 {
						of = &s.Joins[in.item-1].Body
					}
					if bodies[*of] == nil {
						body := **of
						body.Select = selects[in]
						bodies[*of] = &body
					}
					*of = bodies[*of]
				}
			} else if l.in != nil {
				if bodies[s.Body] == nil {
					body := *s.Body
					body.Select, body.Arms = selects[l.in[0]], slices.Clone(body.Arms)
					for i := range body.Arms {
						body.Arms[i].Select = selects[l.in[i+1]]
					}
					bodies[s.Body] = &body
				}
				s.Body = bodies[s.Body]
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
			if err != nil && !errors.As(err, &l.refused) {
				return nil, err
			}
			if selects[l] = resolved; err != nil {
				selects[l] = &s
			}
			if l.first {
				if err := l.show(); err != nil {
					return q, nil
				}
			}
		}
		planned := selectOf(selects[root])
		planned.Unread, planned.WithError, planned.Select = q.Unread, q.WithError, selects[root]
		q = planned
	}
	streams, err := q.streamed(ctx, r)
	if streams == nil || err != nil {
		return q, err
	}
	for i, l := range levels {
		l.streams = streams[i]
	}
	return q.resolvedLevel(ctx, r, root, b)
}

// streamed reports for each level of the query q, in the order of [level.each], whether a subquery of it names a
// column of what the level reads. No such name of a body survives in a select that the body is merged into, and none
// of a table in a join that the select is merged into, which gives the table another name. So the level does not merge
// its bodies, and no join merges the level. It gives nil where the build of the query gives an error.
func (q *Query) streamed(ctx context.Context, r reader) ([]bool, error) {
	levels := levelsOf(q).each()
	streams := make([]bool, len(levels))
	if !slices.ContainsFunc(levels, func(l *level) bool { return (l.query.bodies() != nil || l.around != nil) && l.query.Subqueries != nil }) {
		return streams, nil
	}
	for i, l := range levels {
		if err := (build{r: r}).check(ctx, l, stageTables); err != nil {
			return nil, nil
		}
		var err error
		if streams[i], err = l.correlated(ctx, r); err != nil {
			return nil, err
		}
		if l.first {
			if err := l.show(); err != nil {
				return nil, nil
			}
		}
	}
	return streams, nil
}

// resolvedLevel gives the query q of the level l with the subqueries of each level resolved, and with the
// refusal of what is not supported in the GROUP BY of each.
func (q *Query) resolvedLevel(ctx context.Context, r reader, l *level, b nameBugs) (*Query, error) {
	resolved := *q
	var err error
	if resolved.Subqueries, err = resolvedSubqueries(ctx, r, q.Subqueries, b); err != nil {
		return nil, err
	}
	if resolved.aliased = nil; l.refused != nil {
		a, _ := resolved.aggregate()
		a.Refused = l.refused
	}
	if q.Items != nil {
		resolved.Items = slices.Clone(q.Items)
		for _, in := range l.in {
			body := *q.Items[in.item]
			if body.Query, err = body.Query.resolvedLevel(ctx, r, in, b); err != nil {
				return nil, err
			}
			// The join gives the tables of its bodies other names, which a subquery of one would not find.
			body.Merged = body.Merged && !l.streams && !slices.ContainsFunc(in.each(), func(l *level) bool { return l.streams })
			resolved.Items[in.item] = &body
		}
	}
	if q.Body == nil {
		return &resolved, nil
	}
	body := *q.Body
	body.Merged = body.Merged && !l.streams
	resolved.Body = &body
	if body.Query, err = body.Query.resolvedLevel(ctx, r, l.in[0], b); err != nil {
		return nil, err
	}
	body.Arms = slices.Clone(body.Arms)
	for i, a := range body.Arms {
		if body.Arms[i].Query, err = a.Query.resolvedLevel(ctx, r, l.in[i+1], b); err != nil {
			return nil, err
		}
	}
	return &resolved, nil
}

// correlated reports whether a subquery of the level, whose table is found, names a column of that table, or of
// one of the items of a join.
func (l *level) correlated(ctx context.Context, r reader) (bool, error) {
	s, from := newSubqueries(l.query.Subqueries), l.query.scan()
	if s == nil || from == nil {
		// A select without FROM has no column.
		return false, nil
	}
	s.called(from)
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
