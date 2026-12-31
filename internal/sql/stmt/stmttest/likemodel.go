package stmttest

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// isLike reports whether op is LIKE or NOT LIKE.
func isLike(op stmt.Operator) bool { return op == stmt.OpLike || op == stmt.OpNotLike }

// hasLike reports whether e is or holds a LIKE or a NOT LIKE.
func hasLike(e stmt.Expression) bool {
	return e.Kind == stmt.ExprLike || slices.ContainsFunc(e.Operands, hasLike)
}

// HasLike reports whether s has a LIKE or a NOT LIKE: in WHERE, in ON, in HAVING, in the select list, in
// GROUP BY, in the WHERE of DO UPDATE, or in a subquery.
func HasLike(s stmt.Statement) bool {
	in := func(cs []stmt.Condition) bool {
		return slices.ContainsFunc(Leaves(cs), func(c stmt.Condition) bool { return isLike(c.Operator) })
	}
	inside := func(qs []stmt.Select) bool {
		return slices.ContainsFunc(qs, func(q stmt.Select) bool { return HasLike(&q) })
	}
	switch s := s.(type) {
	case *stmt.Select:
		return in(s.Where) || in(s.On()) || inside(s.Subqueries) || slices.ContainsFunc(slices.Concat(s.Having, s.GroupBy), hasLike) ||
			slices.ContainsFunc(s.Results, func(r stmt.ResultColumn) bool { return hasLike(r.Value.Expression) })
	case *stmt.Update:
		return in(s.Where) || inside(s.Subqueries)
	case *stmt.Delete:
		return in(s.Where) || inside(s.Subqueries)
	case *stmt.Insert:
		return in(s.Conflict.Where)
	}
	return false
}

// HasFilter reports whether s has an OR or a LIKE, which [JoinModel] judges in a statement of one table
// too.
func HasFilter(s stmt.Statement) bool { return HasOr(s) || HasLike(s) }

// FilterWord is what the kinds of the statement s with an OR or a LIKE are counted under: "like" for one
// with a LIKE, and "or" for any other.
func FilterWord(s stmt.Statement) string {
	if HasLike(s) {
		return "like"
	}
	return "or"
}

// holdsTypes gives an error for a statement that names a column of REAL or BLOB outside of the operands of
// LIKE, the select list, and the terms of ORDER BY, also one that a subquery reads from the statement around it, where the model has the
// texts and the integers of [Joins] alone.
func (m *JoinModel) holdsTypes() error {
	var failed error
	see := func(n stmt.Name) {
		if side, position, err := m.resolve(n); err == nil && !m.tables[side].holds(m.tables[side].Columns[position]) {
			failed = errors.New("a column of the type " + m.tables[side].Columns[position].Type + " outside of LIKE")
		}
	}
	var names func(e stmt.Expression)
	// operand sees the columns of e, but not the one that e is or is the least or the greatest of.
	operand := func(e stmt.Expression) {
		if e.Kind == stmt.ExprAggregate && (e.Aggregate == stmt.AggMin || e.Aggregate == stmt.AggMax) {
			e = e.Operands[0]
		}
		if e.Kind != stmt.ExprColumn {
			names(e)
		}
	}
	names = func(e stmt.Expression) {
		if e.Kind == stmt.ExprColumn {
			see(e.Column)
		}
		for _, o := range e.Operands {
			if e.Kind == stmt.ExprLike {
				operand(o)
			} else {
				names(o)
			}
		}
	}
	for _, c := range Leaves(slices.Concat(m.q.Where, m.q.On())) {
		like := isLike(c.Operator)
		if c.Column.Raw != "" && !like {
			see(c.Column)
		}
		names(c.Expression)
		for _, t := range append([]stmt.Term{c.Tested, c.Value}, c.List...) {
			if like {
				operand(t.Expression)
			} else {
				names(t.Expression)
			}
		}
	}
	for _, r := range m.q.Results {
		if r.Value.Expression.Kind != stmt.ExprColumn {
			names(r.Value.Expression)
		}
	}
	for _, e := range slices.Concat(m.q.GroupBy, m.q.Having) {
		names(e)
	}
	for _, o := range m.q.OrderBy {
		names(o.Expression)
	}
	for _, l := range m.laterals {
		for i := 0; l != nil && i < len(l.names); i++ {
			if t := m.tables[l.names[i].side]; !t.holds(t.Columns[l.names[i].position]) {
				failed = errors.New("a column of the type " + t.Columns[l.names[i].position].Type + " in a subquery")
			}
		}
	}
	return failed
}

// holdsPlain is [JoinModel.holds] for a model that compares the values of the select list itself, and so has no
// table with a column of BLOB, or of REAL unless it is one of [JoinTable.Reals].
func (m *JoinModel) holdsPlain() error {
	for _, t := range m.tables {
		for _, c := range t.Columns {
			if !t.holds(c) {
				return fmt.Errorf("a column of the type %v", c.Type)
			}
		}
	}
	return m.holds()
}

// holds reports whether the model of joins has the column c of the table everywhere.
func (t JoinTable) holds(c TableColumn) bool { return plainType(c.Type) || t.Reals && c.Type == "REAL" }

// plainType reports whether the declared type is one of those that the model of joins has everywhere.
func plainType(declared string) bool {
	return slices.Contains([]string{"INT", "INTEGER", "TEXT"}, strings.ToUpper(declared))
}

// likeText writes left LIKE or NOT LIKE, by op, the pattern and the escape character of list. SQLite
// computes the pattern before the left side and s4ql in the order of the text, so where the pattern or the
// escape is computed all of them are computed in that order first: a typeof is never NULL.
func likeText(left string, op stmt.Operator, list []string, computed bool) string {
	text := left + " " + op.String() + " " + list[0]
	if len(list) > 1 {
		text += " escape " + list[1]
	}
	if !computed {
		return "(" + text + ")"
	}
	first := "typeof(" + left + ")"
	for _, e := range list {
		first += " || typeof(" + e + ")"
	}
	return "(case when " + first + " is null then null else " + text + " end)"
}

// likeConstants gives the error of the pattern or of the escape character of c, "" for none and for a
// condition that is no LIKE: s4ql checks one that is the same for every row before it reads any.
func (m *JoinModel) likeConstants(c stmt.Condition) string {
	if !isLike(c.Operator) {
		return ""
	}
	text, bound := likeConstants(c, m.args)
	if _, err := m.query("select "+text+" as v", bound); err != nil {
		return joinError(err)
	}
	return ""
}

// likeConstants of the LIKE c with the arguments args of its statement: an expression of SQLite, and its
// arguments, that fails where the pattern or the escape character fails for every row. An operand that is
// computed for each row is NULL in it.
func likeConstants(c stmt.Condition, args []any) (string, []any) {
	text, bound := "null", []any(nil)
	for i, t := range c.List {
		operand, operandArgs := "null", []any(nil)
		if !t.Expression.PerRow() {
			operand, operandArgs = TermText(t, nil, args)
		}
		text += []string{" like ", " escape "}[i] + operand
		bound = append(bound, operandArgs...)
	}
	return text, bound
}

// scansByKey reports whether the engine reads the table of the subquery q by its primary key, for a
// WHERE with a LIKE whose other conditions are LIKEs too or have no column, in an OR or outside one.
func scansByKey(q stmt.Select) bool {
	where := Leaves(q.Where)
	return slices.ContainsFunc(where, func(c stmt.Condition) bool { return isLike(c.Operator) }) &&
		!slices.ContainsFunc(where, func(c stmt.Condition) bool {
			return !isLike(c.Operator) && !c.TestsValue()
		})
}

// LikeConstants gives a condition of SQLite, and its arguments, for each LIKE and NOT LIKE of s that s4ql
// checks whatever the rows are, with the arguments args of s: it fails where the pattern or the escape
// character fails for every row. Such a LIKE is in a WHERE or an ON and in no OR, and the subquery that has
// it is there too or in the select list, unless that or s gives no row by its LIMIT, or the subquery names a
// column outside it, so that a row must reach it. table gives the columns of a table. If later, it gives instead
// those of the subqueries in an OR, which s4ql checks when it computes the subquery. The conditions of a body in FROM are
// among them, but where the LIMIT gives no row: then only those of a body that s4ql merges for certain, since a
// streamed one does not start. [MergedLikeConstants] gives those of the bodies that it can merge.
func LikeConstants(s stmt.Statement, args []any, later bool, table func(stmt.Name) []TableColumn) (texts []string, bound [][]any) {
	add := func(cs []stmt.Condition) {
		for _, c := range cs {
			if isLike(c.Operator) {
				text, operands := likeConstants(c, args)
				texts, bound = append(texts, text), append(bound, operands)
			}
		}
	}
	none := func(limit stmt.Term) bool { return BoundValue(limit, args) == int64(0) }
	var where []stmt.Condition
	var subqueries []stmt.Select
	var results []stmt.ResultColumn
	switch s := s.(type) {
	case *stmt.Select:
		where, results = slices.Concat(s.Where, s.On()), s.Results
		if !none(s.Limit) {
			subqueries = s.Subqueries
		}
	case *stmt.Update:
		where, subqueries = s.Where, s.Subqueries
	case *stmt.Delete:
		where, subqueries = s.Where, s.Subqueries
	case *stmt.Insert:
		where = s.Conflict.Where
	}
	if later {
		where, results = insideOr(where), nil
	} else {
		add(where)
	}
	for i, q := range subqueries {
		if !none(q.Limit) && !dependent(s, q, table) && (usesSubquery(where, i+1) || slices.ContainsFunc(results, func(r stmt.ResultColumn) bool { return r.Value.Expression.Subquery == i+1 })) {
			add(q.Where)
		}
	}
	switch sel, ok := s.(*stmt.Select); {
	case !ok || sel.Body == nil:
	case !none(sel.Limit):
		more, operands := LikeConstants(sel.Body.Select, args, later, table)
		texts, bound = append(texts, more...), append(bound, operands...)
	case !later:
		add(mergedConditions(sel, true))
	}
	return texts, bound
}

// MergedLikeConstants is [LikeConstants] of the conditions of the bodies in the FROM of s that s4ql can merge into s, and so
// checks also where the LIMIT of s gives no row. It holds the bodies of a join and those that compute a value too, of
// which s4ql streams some.
func MergedLikeConstants(s stmt.Statement, args []any) (texts []string, bound [][]any) {
	sel, ok := s.(*stmt.Select)
	if !ok {
		return nil, nil
	}
	for _, c := range mergedConditions(sel, false) {
		if isLike(c.Operator) {
			text, operands := likeConstants(c, args)
			texts, bound = append(texts, text), append(bound, operands)
		}
	}
	return texts, bound
}

// mergedConditions gives the conditions of the bodies of s that s4ql can merge into it, and of the bodies in those: of a body
// with a FROM and without an aggregate, GROUP BY, HAVING, DISTINCT, LIMIT, or window function. If certain, it gives
// only those of a body that s4ql always merges: the one of a select without a join, an aggregate, and a subquery, which can
// name a column of the body, whose list, and those of the bodies in it, have columns alone.
func mergedConditions(s *stmt.Select, certain bool) []stmt.Condition {
	var conditions []stmt.Condition
	for _, b := range s.Bodies() {
		if b == nil || s.Compound || len(b.Arms) > 0 || certain && (len(s.Joins) > 0 || len(s.Subqueries) > 0 || s.HasAggregate()) {
			continue
		}
		body := b.Select
		if !body.HasTable() || body.HasAggregate() || body.GroupBy != nil || body.Having != nil || body.Distinct || body.Limited() || body.HasWindow() {
			continue
		}
		if certain && computes(body) {
			continue
		}
		conditions = append(append(append(conditions, body.Where...), body.On()...), mergedConditions(body, certain)...)
	}
	return conditions
}

// computes reports whether the select lists a value that it computes, or takes its rows from a body that does.
func computes(s *stmt.Select) bool {
	return slices.ContainsFunc(s.Results, func(r stmt.ResultColumn) bool { return !r.Star && r.Column == (stmt.Name{}) }) ||
		slices.ContainsFunc(s.Bodies(), func(b *stmt.Body) bool { return b != nil && computes(b.Select) })
}

// dependent reports whether the subquery q of s names a column of s, whose tables table gives, or one of the body of s
// by its alias.
func dependent(s stmt.Statement, q stmt.Select, table func(stmt.Name) []TableColumn) bool {
	switch outer := s.(type) {
	case *stmt.Select:
		if outer.Body != nil {
			named := false
			q.WithArguments(func(n stmt.Name) int {
				named = named || n.Qualifier != "" && strings.EqualFold(n.Qualifier, outer.Alias.Value)
				return 0
			})
			return named
		}
		alone := *outer
		alone.Subqueries = []stmt.Select{q}
		s = &alone
	case *stmt.Update:
		s = &stmt.Select{Table: outer.Table, Subqueries: []stmt.Select{q}}
	case *stmt.Delete:
		s = &stmt.Select{Table: outer.Table, Subqueries: []stmt.Select{q}}
	}
	return Correlated(s, table)
}

// insideOr gives the conditions of where that are in an OR.
func insideOr(where []stmt.Condition) []stmt.Condition {
	return Leaves(slices.DeleteFunc(slices.Clone(where), func(c stmt.Condition) bool { return c.Sides == nil }))
}

// usesSubquery reports whether one of the conditions has the subquery of the number n.
func usesSubquery(conditions []stmt.Condition, n int) bool {
	return slices.ContainsFunc(conditions, func(c stmt.Condition) bool {
		return c.Tested.Subquery == n || c.Value.Subquery == n || c.Value.Expression.Subquery == n
	})
}

// LikeInOr reports whether s has a LIKE in an OR, or in a subquery of one, and no other whose escape
// character can differ from row to row. An error of LIKE that SQLite gives and s4ql does not is then of a
// side of an OR, if no text of [LikeConstants] fails.
func LikeInOr(s stmt.Statement) bool {
	var where []stmt.Condition
	var subqueries []stmt.Select
	switch s := s.(type) {
	case *stmt.Select:
		where, subqueries = slices.Concat(s.Where, s.On()), s.Subqueries
	case *stmt.Update:
		where, subqueries = s.Where, s.Subqueries
	case *stmt.Delete:
		where, subqueries = s.Where, s.Subqueries
	}
	inside, outside := insideOr(where), slices.DeleteFunc(slices.Clone(where), func(c stmt.Condition) bool { return c.Sides != nil })
	conditions := slices.Clone(inside)
	for i, q := range subqueries {
		if usesSubquery(conditions, i+1) {
			inside = append(inside, Leaves(q.Where)...)
		} else {
			outside = append(outside, Leaves(q.Where)...)
		}
	}
	return slices.ContainsFunc(inside, func(c stmt.Condition) bool { return isLike(c.Operator) }) &&
		!slices.ContainsFunc(outside, func(c stmt.Condition) bool {
			return isLike(c.Operator) && len(c.List) == 2 && c.List[1].Expression.PerRow()
		})
}

// likeKinds counts what the LIKEs of the select, whose rows are known, reached.
func (m *JoinModel) likeKinds(count func(string)) {
	for c := range m.each() {
		if !isLike(c.Operator) || c.constant() {
			continue
		}
		op, where := strings.ToLower(c.Operator.String()), m.place(c)
		for _, q := range []struct{ kind, test string }{
			{"row that " + op + " lets through, in " + where, c.text},
			{"NULL that " + op + " leaves out, in " + where, c.text + " is null"},
		} {
			// An error is one of another LIKE that this one guards.
			if ok, err := m.passes(c, q.test); err == nil && ok {
				count(q.kind)
			}
		}
		if m.rejects(c) {
			count("row that " + op + " alone leaves out, in " + where)
		}
	}
}

// likeShapes counts how the LIKEs of the select are written, and where.
func (m *JoinModel) likeShapes(count func(string)) {
	for c := range m.each() {
		place := m.place(c)
		for _, leaf := range Leaves([]stmt.Condition{c.Condition}) {
			if !isLike(leaf.Operator) {
				continue
			}
			if c.sides != nil {
				count("like in an or")
			} else {
				count("like in " + place)
				if !m.one && c.named[0] && c.named[1] {
					count("like over both tables")
				}
				if c.constant() {
					count("like between values that is " + c.outcome)
				}
			}
			x := leaf.Expression
			switch {
			case leaf.Column.Raw != "":
				x = stmt.Expression{Kind: stmt.ExprColumn, Column: leaf.Column}
			case !x.Present():
				x = expressionOf(leaf.Tested)
			}
			operands := []stmt.Expression{x}
			for _, t := range leaf.List {
				operands = append(operands, expressionOf(t))
			}
			m.likeOperands(leaf.Operator, operands, count)
		}
	}
	var walk func(place string, e stmt.Expression)
	walk = func(place string, e stmt.Expression) {
		if e.Kind == stmt.ExprLike {
			count("like in " + place)
			m.likeOperands(e.Operator, e.Operands, count)
			return
		}
		for _, o := range e.Operands {
			walk(place, o)
		}
	}
	for _, r := range m.q.Results {
		walk("the select list", r.Value.Expression)
	}
	for _, e := range m.q.GroupBy {
		walk("GROUP BY", e)
	}
	for _, e := range m.q.Having {
		walk("HAVING", e)
	}
	if slices.ContainsFunc(m.q.Subqueries, func(q stmt.Select) bool { return HasLike(&q) }) {
		count("like in a subquery")
	}
}

// expressionOf the term t, which is no subquery.
func expressionOf(t stmt.Term) stmt.Expression {
	switch {
	case t.Expression.Present():
		return t.Expression
	case t.Parameter > 0:
		return stmt.Expression{Kind: stmt.ExprParameter, Parameter: t.Parameter}
	}
	return stmt.Expression{Kind: stmt.ExprValue, Value: t.Value}
}

// likeOperands counts the operands of a LIKE: what it tests, the pattern, and the escape character if
// there is one.
func (m *JoinModel) likeOperands(op stmt.Operator, operands []stmt.Expression, count func(string)) {
	if op == stmt.OpNotLike {
		count("not like")
	}
	for i, e := range operands {
		name := []string{"tested value", "pattern", "escape"}[i]
		switch e.Kind {
		case stmt.ExprColumn:
			if side, position, err := m.resolve(e.Column); err == nil {
				count(name + " of a column of " + strings.ToLower(m.tables[side].Columns[position].Type))
			}
		case stmt.ExprValue, stmt.ExprParameter:
			t := stmt.Term{Value: e.Value, Parameter: e.Parameter}
			kind := "NULL"
			switch BoundValue(t, m.args).(type) {
			case int64, float64:
				kind = "number"
			case string:
				kind = "text"
			case []byte:
				kind = "blob"
			}
			count(name + map[bool]string{true: " as an argument: ", false: " as a literal: "}[e.Kind == stmt.ExprParameter] + kind)
		default:
			count(name + " that is computed")
		}
	}
}
