package stmttest

import (
	"fmt"
	"slices"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// UnionJoined is the name of a refusal of [UnionJoinRefusals].
const UnionJoined = "GROUP BY over a join of a UNION ALL whose order shows"

// Resorted is the name of the other.
const Resorted = "GROUP BY over a GROUP BY whose order shows"

// UnionJoinRefusals gives each message with which s4ql may refuse the statement s since the order of the rows of a body tells for which row
// SQLite computes a column: at a computed term of a GROUP BY beside a window function, over a body with a join in which a UNION ALL stands
// after the first item, which SQLite writes once for each arm, or over a join or a body with the groups of rows with an ORDER BY or of several terms.
//
// These are all that a refusal can be, and not all of them are due: a statement that s4ql answers is judged by its rows.
func UnionJoinRefusals(s stmt.Statement) []string {
	var u unionJoins
	for _, q := range selectsOf(s) {
		u.read(q)
	}
	return u.refusals
}

// selectsOf gives the select of the statement s and its subqueries: s itself, or that of an insert.
func selectsOf(s stmt.Statement) []*stmt.Select {
	var sel *stmt.Select
	switch s := s.(type) {
	case *stmt.Select:
		sel = s
	case *stmt.Insert:
		sel = s.Select
	}
	if sel == nil {
		return nil
	}
	selects := []*stmt.Select{sel}
	for i := range sel.Subqueries {
		selects = append(selects, &sel.Subqueries[i])
	}
	return selects
}

// ReadsBody reports whether the select s, or that of the insert s, reads a CTE or a subquery in FROM.
func ReadsBody(s stmt.Statement) bool {
	return slices.ContainsFunc(selectsOf(s), func(q *stmt.Select) bool { return q.Body != nil })
}

type unionJoins struct {
	refusals []string
}

// unionRows are the rows that a select or a body gives: alike is whether two can be equal as those of a UNION ALL, and armed whether
// they come out of a join with one after its first item.
//
// sorted is whether they are in the order of an ORDER BY, and resorted whether a GROUP BY gives them another.
type unionRows struct{ alike, armed, sorted, resorted bool }

// read gives the rows of the select q, once its own refusals are known.
func (u *unionJoins) read(q *stmt.Select) unionRows {
	var from unionRows
	// within is whether a body has the order of such a join.
	within := false
	for i, b := range q.Bodies() {
		if b == nil {
			continue
		}
		rows := u.read(b.Select)
		for _, a := range b.Arms {
			arm := u.read(a.Select)
			rows.armed, rows.resorted, rows.sorted = arm.armed || rows.armed, arm.resorted || rows.resorted, arm.sorted || rows.sorted
			rows.alike = !a.Union
		}
		within = within || rows.armed
		from.armed = from.armed || rows.armed || i > 0 && rows.alike
		from.alike = from.alike || rows.alike
		from.sorted, from.resorted = from.sorted || rows.sorted, from.resorted || rows.resorted
	}
	for i, e := range q.GroupBy {
		if !q.HasWindow() || aliased(q, e).Kind == stmt.ExprColumn {
			continue
		}
		if from.resorted {
			u.refusals = append(u.refusals, fmt.Sprintf("s4ql: not supported: %v (at offset %v)", Resorted, q.GroupOffsets[i]))
		}
		if within {
			u.refusals = append(u.refusals, fmt.Sprintf("s4ql: not supported: %v (at offset %v)", UnionJoined, q.GroupOffsets[i]))
		}
	}
	grouped := q.HasAggregate() || q.GroupBy != nil
	// SQLite merges the arms of a UNION in an order of its own.
	merged := q.Compound && slices.ContainsFunc(q.Body.Arms, func(a stmt.Arm) bool { return a.Union })
	return unionRows{
		alike: from.alike && !q.Distinct && !grouped, armed: from.armed && !grouped && !merged,
		sorted: q.OrderBy != nil || from.sorted, resorted: grouped && from.sorted || len(q.GroupBy) > 1 || from.resorted,
	}
}

// eachExpression calls visit with e and each expression in it.
func eachExpression(e stmt.Expression, visit func(stmt.Expression)) {
	visit(e)
	for _, o := range e.Operands {
		eachExpression(o, visit)
	}
}
