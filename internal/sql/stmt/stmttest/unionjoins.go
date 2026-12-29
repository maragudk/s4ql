package stmttest

import (
	"fmt"
	"math"
	"slices"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// UnionJoined ends the name of a refusal of [UnionJoinRefusals].
const UnionJoined = " over a join of a UNION ALL whose order shows"

// UnionJoinRefusals gives each message with which s4ql may refuse the statement s since it takes a row by the order of a
// join with a UNION ALL, which SQLite writes once for each arm: at a LIMIT, a row_number, or the select that returns the rows, of a join of two, or of a
// compound or a body in which one stands after the first item, and at a DISTINCT, a GROUP BY, an aggregate, or a UNION
// over such a body. What it shows can be -0.0, or is a sum. columnsOf is as for [MergedRefusals].
//
// These are all that a refusal can be, and not all of them are due: a statement that s4ql answers is judged by its rows.
func UnionJoinRefusals(s stmt.Statement, columnsOf func(name string) (string, []TableColumn)) []string {
	return unionJoinsOf(s, columnsOf).refusals
}

// ZeroKeyRefusals gives each message with which s4ql may refuse the statement s for the zero that a group shows, with
// [MixedZeros]: at a term of a GROUP BY that can be -0.0 by its text. As for [UnionJoinRefusals], not all of them are due.
func ZeroKeyRefusals(s stmt.Statement, columnsOf func(name string) (string, []TableColumn)) []string {
	return unionJoinsOf(s, columnsOf).keys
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

// unionJoinsOf reads the selects of the statement s.
func unionJoinsOf(s stmt.Statement, columnsOf func(name string) (string, []TableColumn)) *unionJoins {
	u := &unionJoins{columnsOf: columnsOf}
	u.returned, _ = s.(*stmt.Select)
	for _, q := range selectsOf(s) {
		u.read(q)
	}
	return u
}

type unionJoins struct {
	columnsOf func(name string) (string, []TableColumn)
	// returned is the select whose rows the statement returns, or nil.
	returned *stmt.Select
	refusals []string
	// keys are the messages of [ZeroKeyRefusals].
	keys []string
}

// unionRows are the rows that a select or a body gives.
type unionRows struct {
	// alike is whether two can be equal as those of a UNION ALL, armed whether they come out of a join with one after
	// its first item, and turned whether out of one of two.
	alike, armed, turned bool
	// signed says of each name of a column whether it can be -0.0. In a FROM it has the name with its table too, as
	// [stmt.Name.Fold] writes it.
	signed map[string]bool
}

func (u *unionJoins) refuse(offset int, what string) {
	u.refusals = append(u.refusals, fmt.Sprintf("s4ql: not supported: %v%v (at offset %v)", what, UnionJoined, offset))
}

// body gives the rows of b, whose first arm names the columns.
func (u *unionJoins) body(b *stmt.Body) unionRows {
	rows := u.read(b.Select)
	for i, a := range b.Arms {
		arm := u.read(a.Select)
		rows.armed, rows.turned = rows.armed || arm.armed, rows.turned || arm.turned
		if arm.any() {
			// A column of the arm has the place of another name.
			for name := range rows.signed {
				rows.signed[name] = true
			}
		}
		rows.alike = !a.Union
		if a.Union && rows.armed && rows.any() {
			u.refuse(b.Arms[i].Offset, "UNION")
		}
	}
	if b.Columns != nil && rows.any() {
		for _, n := range b.Columns {
			rows.signed[asciiFold(n.Value)] = true
		}
	}
	return rows
}

// any reports whether a column can be -0.0.
func (r unionRows) any() bool {
	for _, signed := range r.signed {
		if signed {
			return true
		}
	}
	return false
}

// add puts the columns of an item of a FROM into r, the FROM.
func (r *unionRows) add(item string, signed map[string]bool) {
	for name, is := range signed {
		r.signed[name] = r.signed[name] || is
		r.signed[stmt.Name{Qualifier: item, Value: name}.Fold()] = is
	}
}

// can reports whether the column n of the FROM r can be -0.0.
func (r unionRows) can(n stmt.Name) bool {
	if is, ok := r.signed[n.Fold()]; ok {
		return is
	}
	return r.signed[asciiFold(n.Value)]
}

// read gives the rows of the select q, once its own refusals are known.
func (u *unionJoins) read(q *stmt.Select) unionRows {
	var from unionRows
	from.signed = map[string]bool{}
	// within is whether a body has the order of such a join, and tied whether rows of it can tie.
	within, tied := false, false
	for i, b := range q.Bodies() {
		table, item := q.Table, q.Alias.Value
		if i > 0 {
			table, item = q.Joins[i-1].Table, q.Joins[i-1].Alias.Value
		}
		if item == "" {
			item = table.Value
		}
		if b == nil {
			signed := map[string]bool{}
			_, columns := u.columnsOf(table.Value)
			for _, c := range columns {
				signed[asciiFold(c.Name)] = ColumnClass(c.Type) == "real"
			}
			from.add(item, signed)
			continue
		}
		rows := u.body(b)
		within, tied = within || rows.armed, tied || rows.armed && rows.alike
		from.armed, from.turned = from.armed || rows.armed || i > 0 && rows.alike, from.turned || rows.turned || from.alike && rows.alike
		from.alike = from.alike || rows.alike
		from.add(item, rows.signed)
	}
	grouped := q.HasAggregate() || q.GroupBy != nil
	if from.any() && (from.turned || tied) {
		number := func(e stmt.Expression) {
			if e.Kind == stmt.ExprWindow && e.Window.Function == stmt.WindowRowNumber {
				u.refuse(e.Span.Start, "row_number")
			}
		}
		for _, r := range q.Results {
			eachExpression(r.Value.Expression, number)
		}
		for _, c := range q.OrderBy {
			eachExpression(c.Expression, number)
		}
		if q.Limited() && !q.Distinct && !grouped {
			u.refuse(q.Limit.Span.Start, "LIMIT")
		} else if q == u.returned && !q.Distinct && !grouped {
			u.refuse(q.Span.Start, "SELECT")
		}
	}
	if within {
		for i, e := range q.GroupBy {
			if e = aliased(q, e); q.HasWindow() && e.Kind != stmt.ExprColumn || signs(e, from) {
				u.refuse(q.GroupOffsets[i], "GROUP BY")
			}
		}
		for _, e := range aggregatesOf(q, func(a stmt.Aggregate) bool {
			return a == stmt.AggMin || a == stmt.AggMax
		}) {
			if signs(e.Operands[0], from) {
				u.refuse(e.Span.Start, "aggregate")
			}
		}
	}
	for i, e := range q.GroupBy {
		if signs(aliased(q, e), from) || signs(e, from) {
			u.keys = append(u.keys, fmt.Sprintf("s4ql: not supported: %v (at offset %v)", MixedZeros, q.GroupOffsets[i]))
		}
	}
	out := unionRows{alike: from.alike && !q.Distinct && !grouped, signed: map[string]bool{}}
	// SQLite merges the arms of a UNION in an order of its own.
	merged := q.Compound && slices.ContainsFunc(q.Body.Arms, func(a stmt.Arm) bool { return a.Union })
	if !grouped && !merged {
		out.armed, out.turned = from.armed, from.turned
	}
	for _, c := range q.Columns {
		out.signed[asciiFold(c.Value)] = from.can(c)
	}
	if q.Results == nil && q.Columns == nil || slices.ContainsFunc(q.Results, func(r stmt.ResultColumn) bool { return r.Star }) {
		for name, signed := range from.signed {
			out.signed[name] = signed
		}
	}
	for _, r := range q.Results {
		if r.Star {
			continue
		}
		e, name := r.Value.Expression, r.Alias.Value
		switch {
		case r.Column.Raw != "":
			e = stmt.Expression{Kind: stmt.ExprColumn, Column: r.Column}
			if name == "" {
				name = r.Column.Value
			}
		case !e.Present():
			e = stmt.Expression{Kind: stmt.ExprValue, Value: r.Value.Value}
		}
		if name == "" {
			name = r.Text
		}
		out.signed[asciiFold(name)] = signs(e, from)
	}
	if within && q.Distinct && !q.Compound && out.any() {
		u.refuse(q.DistinctAt, "DISTINCT")
	}
	return out
}

// eachExpression calls visit with e and each expression in it.
func eachExpression(e stmt.Expression, visit func(stmt.Expression)) {
	visit(e)
	for _, o := range e.Operands {
		eachExpression(o, visit)
	}
}

// signs reports whether e may be -0.0, over the columns of from. The sum of a value and 0.0 never is.
func signs(e stmt.Expression, from unionRows) bool {
	switch e.Kind {
	case stmt.ExprColumn:
		return from.can(e.Column)
	case stmt.ExprValue:
		_, real := e.Value.(stmt.Real)
		return real
	case stmt.ExprAdd:
		return !slices.ContainsFunc(e.Operands, func(o stmt.Expression) bool {
			v, real := o.Value.(stmt.Real)
			return !signs(o, from) || real && !math.Signbit(float64(v))
		})
	case stmt.ExprSubtract:
		// The difference is -0.0 for -0.0 and a zero alone.
		if v, ok := e.Operands[1].Value.(stmt.Integer); ok && v != 0 {
			return false
		}
		if v, ok := e.Operands[1].Value.(stmt.Real); ok && v != 0 {
			return false
		}
		return signs(e.Operands[0], from)
	case stmt.ExprNegate:
		return false
	case stmt.ExprAggregate:
		if e.Aggregate == stmt.AggAvg || e.Aggregate == stmt.AggTotal {
			return true
		}
	case stmt.ExprCall:
		switch e.Function {
		case stmt.FuncAbs, stmt.FuncRound:
			return false
		case stmt.FuncCastReal:
			return true
		}
	}
	return slices.ContainsFunc(e.Operands, func(o stmt.Expression) bool { return signs(o, from) })
}
