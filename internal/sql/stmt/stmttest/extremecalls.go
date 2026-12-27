package stmttest

import (
	"fmt"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// ExtremeCalls starts the refusal of two calls of min or max that SQLite can take for one or for two.
const ExtremeCalls = "min or max of two values that differ only in the join that they come from, with an expression in GROUP BY and a window function"

// ExtremeCallRefusals gives each message with [ExtremeCalls] with which s4ql may refuse the select s: at a call of min or
// max of the same value as an earlier one by another name, with a call of another value after that one. Both read a body
// on the right of a left join. Calls of one value alone decide on the same row of a group, whether SQLite takes them for
// one or for two.
//
// It looks at the select itself, whose bodies are subqueries in its FROM.
func ExtremeCallRefusals(s stmt.Statement) []string {
	q, ok := s.(*stmt.Select)
	if !ok || !ComputesGroups(q) {
		return nil
	}
	calls := q.Extrema()
	var values []string
	var outer []bool
	for _, c := range calls {
		value, right := valueIn(q, c)
		values, outer = append(values, value), append(outer, right)
	}
	var refusals []string
	for i, value := range values {
		for j := range i {
			if values[j] != value || calls[j].Same(calls[i]) || !outer[j] && !outer[i] {
				continue
			}
			if slices.ContainsFunc(values[j:i], func(other string) bool { return other != value }) {
				refusals = append(refusals, fmt.Sprintf("s4ql: not supported: %v (at offset %v)", ExtremeCalls, calls[i].Span.Start))
				break
			}
		}
	}
	return refusals
}

// ComputesGroups reports whether the select q computes the columns of a body in a term of its GROUP BY from the row that
// stands for each group, as it does for a window function, and a call of min or max decides on that row. An error of
// theirs is then due for that row alone.
func ComputesGroups(q *stmt.Select) bool {
	return q.HasWindow() && len(q.Extrema()) > 0 && slices.ContainsFunc(q.GroupBy, func(e stmt.Expression) bool { return aliased(q, e).Kind != stmt.ExprColumn })
}

// aliased gives the value of the result column of q whose alias the term e of its GROUP BY is, if it is one, and else e. A
// column of the FROM with that name comes first, which this does not look at.
func aliased(q *stmt.Select, e stmt.Expression) stmt.Expression {
	if e.Kind != stmt.ExprColumn || e.Column.Qualifier != "" {
		return e
	}
	for _, r := range q.Results {
		if r.Alias.Value == "" || !strings.EqualFold(r.Alias.Value, e.Column.Value) {
			continue
		}
		if r.Column.Raw != "" {
			return stmt.Expression{Kind: stmt.ExprColumn, Column: r.Column}
		}
		if r.Value.Expression.Present() {
			return r.Value.Expression
		}
	}
	return e
}

// valueIn writes the expression e of the select q with the values of its bodies in place of their columns, and reports
// whether one is of a body on the right of a left join.
func valueIn(q *stmt.Select, e stmt.Expression) (value string, right bool) {
	if e.Kind == stmt.ExprColumn {
		for i, b := range q.Bodies() {
			alias, left := q.Alias.Value, false
			if i > 0 {
				alias, left = q.Joins[i-1].Alias.Value, q.Joins[i-1].Left
			}
			if b == nil || e.Column.Qualifier != "" && !strings.EqualFold(e.Column.Qualifier, alias) {
				continue
			}
			for _, r := range b.Select.Results {
				name := r.Alias.Value
				if name == "" {
					name = r.Column.Value
				}
				if !strings.EqualFold(name, e.Column.Value) {
					continue
				}
				of := r.Value.Expression
				if r.Column.Raw != "" {
					of = stmt.Expression{Kind: stmt.ExprColumn, Column: r.Column}
				}
				value, _ := valueIn(b.Select, of)
				return fmt.Sprintf("%v.(%v)", i, value), left
			}
		}
		return e.Column.Fold(), false
	}
	value = fmt.Sprintf("%v %v %v %v %v %#v(", e.Kind, e.Function, e.Aggregate, e.Operator, e.Parameter, e.Value)
	for _, o := range e.Operands {
		inner, of := valueIn(q, o)
		value, right = value+inner+",", right || of
	}
	return value + ")", right
}
