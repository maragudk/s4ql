package stmttest

import (
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// This file has the rules of the roadmap for the LIMIT that the text decides, as the models judge them: from the statement,
// the columns, and the unique sets alone.

// columnSet reports whether a column at a position is in a set.
type columnSet func(position int) bool

// or is the set of the columns that one of the two has.
func (s columnSet) or(other columnSet) columnSet {
	return func(position int) bool { return s(position) || other(position) }
}

// pinned gives the columns of the table at side that have one value, never NULL, in every row that the conditions of the
// select leave: = compares them with a value that is the same for the whole run, outside any OR, in WHERE or in the ON of a
// join that is not a left one.
func (m *JoinModel) pinned(side int) columnSet {
	if t := m.tables[side]; t.Pinned != nil {
		return t.Pinned
	}
	where := slices.Clone(m.q.Where)
	for _, j := range m.q.Joins {
		if !j.Left {
			where = append(where, j.On...)
		}
	}
	pinned := map[int]bool{}
	for _, c := range where {
		if c.Operator != stmt.OpEqual || c.Value.Subquery > 0 && m.correlates(c.Value.Subquery) || c.Tested.Subquery > 0 && m.correlates(c.Tested.Subquery) {
			continue
		}
		// The two sides, each as an expression; a plain value is the zero one.
		tested := c.Expression
		if c.Column.Raw != "" {
			tested = stmt.Expression{Kind: stmt.ExprColumn, Column: c.Column}
		}
		for _, pair := range [][2]stmt.Expression{{tested, c.Value.Expression}, {c.Value.Expression, tested}} {
			if pair[0].Kind != stmt.ExprColumn || !m.knows(pair[0].Column) || !m.steady(pair[1]) {
				continue
			}
			if of, position, err := m.resolve(pair[0].Column); err == nil && of == side {
				pinned[position] = true
			}
		}
	}
	return func(position int) bool { return pinned[position] }
}

// steady reports whether the expression has one value for every row of the select: it reads no column of its tables, since
// one that they do not have is of the statement around it, has no correlated subquery, and calls no randomblob.
func (m *JoinModel) steady(e stmt.Expression) bool {
	if e.Kind == stmt.ExprColumn {
		return !m.knows(e.Column)
	}
	if e.Subquery > 0 && m.correlates(e.Subquery) {
		return false
	}
	return e.Kind != stmt.ExprWindow && !e.Random() && !slices.ContainsFunc(e.Operands, func(o stmt.Expression) bool { return !m.steady(o) })
}

// constantUnder reports whether the column at a position of the table at side is the same, bit for bit, in all rows that
// tie under an ORDER BY with the columns of ordered: it is ordered or pinned, and no REAL, whose zeros are equal.
func (m *JoinModel) constantUnder(side int, ordered columnSet) columnSet {
	pinned, t := m.pinned(side), m.tables[side]
	return func(position int) bool {
		return (ordered(position) || pinned(position)) && !strings.EqualFold(t.Columns[position].Type, "REAL") && !slices.Contains(t.Signed, position)
	}
}

// showsAlike reports whether rows that tie under an ORDER BY with the columns of ordered, by the table at a side, give the
// same result: each column that the select list reads is constant under it, or of a table whose rows the order and the
// pinned columns tell apart. It gives the unique indexes that this needs, as [JoinModel.Needs]. lateral reports whether
// the subquery of a number is correlated.
func (m *JoinModel) showsAlike(ordered func(side int) columnSet, lateral func(subquery int) bool) (needs string, ok bool) {
	if slices.ContainsFunc(m.tables, func(t JoinTable) bool { return t.Body != nil || t.Pinned != nil }) {
		return "", false
	}
	ok = true
	column := func(side, position int) {
		if m.constantUnder(side, ordered(side))(position) {
			return
		}
		index, apart := m.tables[side].tellsApart(ordered(side), m.pinned(side))
		if ok = ok && apart; apart {
			needs = addNeed(needs, index)
		}
	}
	named := func(n stmt.Name) {
		if !m.knows(n) {
			return
		}
		side, position, err := m.resolve(n)
		if ok = ok && err == nil; ok {
			column(side, position)
		}
	}
	var within func(e stmt.Expression)
	within = func(e stmt.Expression) {
		switch {
		case e.Kind == stmt.ExprColumn:
			named(e.Column)
			return
		case e.Kind == stmt.ExprWindow, e.Kind == stmt.ExprIn && e.Subquery > 0, e.Subquery > 0 && lateral(e.Subquery):
			ok = false
			return
		}
		for _, o := range e.Operands {
			within(o)
		}
	}
	star := func(table stmt.Name) {
		for side, t := range m.tables {
			for position := range t.Columns {
				if table.Raw == "" || asciiFold(table.Value) == m.names[side] {
					column(side, position)
				}
			}
		}
	}
	if m.q.Results == nil && m.q.Columns == nil {
		star(stmt.Name{})
	}
	for _, n := range m.q.Columns {
		named(n)
	}
	for _, r := range m.q.Results {
		e := r.Value.Expression
		switch {
		case r.Star:
			star(r.StarTable)
		case r.Column.Raw != "":
			named(r.Column)
		case r.Value.Subquery > 0 && lateral(r.Value.Subquery), e.Random():
			return "", false
		default:
			within(e)
		}
	}
	if !ok {
		return "", false
	}
	return needs, true
}

// correlates reports whether the subquery of a number of the select is a correlated one.
func (m *JoinModel) correlates(subquery int) bool {
	if m.outside != nil {
		return m.outside(subquery)
	}
	if m.laterals == nil && m.tables[0].Others != nil && subquery <= len(m.q.Subqueries) {
		return outside(&m.q.Subqueries[subquery-1], m.tables[0].Others)
	}
	return m.lateralAt(subquery-1) != nil
}

// pinnedAt gives the places in from, the columns of the FROM of the select s of a body, that its conditions pin, as
// [JoinModel.pinned] says.
func (b *BodyModel) pinnedAt(s *stmt.Select, from []bodyColumn) columnSet {
	if t := b.segments[0].tables[0]; t.Pinned != nil {
		return t.Pinned
	}
	t := JoinTable{}
	for _, c := range from {
		t.Columns = append(t.Columns, TableColumn{Name: c.name})
	}
	return newJoinModel(s, []JoinTable{t}).pinned(0)
}

// outside reports whether the subquery q names a column that none of its tables has, as table gives them.
func outside(q *stmt.Select, table func(stmt.Name) JoinTable) bool {
	return namesOutside(&stmt.Select{Subqueries: []stmt.Select{*q}}, table)
}
