package stmttest

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// The model of IN and NOT IN of a subquery is that of IN of a list: [JoinModel] models the subquery as a
// statement of its own, and writes the values that it gives as the list, so that nothing in it looks a
// value up in a set.

// HasSet reports whether s has IN or NOT IN of a subquery.
func HasSet(s stmt.Statement) bool {
	has := func(qs []stmt.Select) bool {
		return slices.ContainsFunc(qs, func(q stmt.Select) bool { return q.Set })
	}
	switch s := s.(type) {
	case *stmt.Select:
		return has(s.Subqueries)
	case *stmt.Update:
		return has(s.Subqueries)
	case *stmt.Delete:
		return has(s.Subqueries)
	}
	return false
}

// FormOf gives the prefix of the kinds of the statement s that [JoinModel] and [OrWrite] judge for its
// conditions: "in: " for one with IN of a subquery, "like: " for another one with a LIKE, "or: " for one with an OR alone, and
// "" for any other.
func FormOf(s stmt.Statement) string {
	switch {
	case HasSet(s):
		return "in: "
	case HasFilter(s):
		return FilterWord(s) + ": "
	}
	return ""
}

// joinSet is what the subquery of an IN gives.
type joinSet struct {
	// text of the values as a list, or an expression of SQLite that raises the error of the subquery.
	text string
	// values are those that are not NULL, each once, as SQL writes them.
	values map[string]bool
	// null reports whether one is NULL, and twice whether a value or a NULL is given again.
	null, twice bool
	// lazy is set for one in an OR, which a row can leave uncomputed.
	lazy bool
	// failed is the error of one in an OR, or "".
	failed string
}

func (s *joinSet) empty() bool { return len(s.values) == 0 && !s.null }

// setModel models the subquery of an IN: it gives its refusal, or "", and its outcome.
type setModel interface {
	Refusal() string
	setOutcome() (JoinOutcome, error)
}

func (m *JoinModel) setOutcome() (JoinOutcome, error) { return m.Outcome(nil) }

func (d *DistinctModel) setOutcome() (JoinOutcome, error) {
	o, _, _, err := d.Outcome(false)
	return o, err
}

// plans models each subquery of an IN as a statement of its own, which reads forward, before the select that
// has it, whose refusals are those of its subqueries too. A correlated one is a [joinLateral].
func (m *JoinModel) plans() error {
	if err := m.planLaterals(); err != nil || m.refusals != nil {
		return err
	}
	m.planned = make([]setModel, len(m.q.Subqueries))
	for i := range m.q.Subqueries {
		q := &m.q.Subqueries[i]
		if !q.Set || !m.has(i) || m.lateralAt(i) != nil {
			continue
		}
		tables := []JoinTable{m.tables[0].Others(q.Table)}
		for _, j := range q.Joins {
			tables = append(tables, m.tables[0].Others(j.Table))
		}
		if n := setWidth(q, tables); n != 1 {
			m.wide, m.Failed = true, fmt.Sprintf("1/1: sub-select returns %v columns - expected 1", n)
			continue
		}
		q = Named(q, ColumnsOf(tables)...)
		if q.Limit.Span == (stmt.Span{}) {
			// The order decides nothing, but one outside the list of a DISTINCT is refused.
			if q.Distinct && q.OrderBy != nil {
				if d, err := PlanDistinct(q, m.args, tables, nil, m.query); err == nil && strings.Contains(d.Refusal(), outsideDistinct) {
					m.refusals = append(m.refusals, d.Refusal())
				}
			}
			ordered := *q
			ordered.OrderBy = nil
			q = &ordered
		}
		var err error
		if q.Distinct {
			m.planned[i], err = PlanDistinct(q, m.args, tables, nil, m.query)
		} else {
			m.planned[i], err = PlanJoin(q, m.args, tables, nil, m.query)
		}
		if err != nil {
			return fmt.Errorf("the subquery %v of IN: %w", i+1, err)
		}
		if refusal := m.planned[i].Refusal(); refusal != "" {
			m.refusals = append(m.refusals, refusal)
		}
	}
	return nil
}

// setRefusal gives the refusal of a subquery of IN that got is, where the subqueries have several, and else
// refusal. Which of them comes first is not a rule.
func (m *JoinModel) setRefusal(refusal, got string) string {
	if len(m.refusals) < 2 || m.wide {
		return refusal
	}
	for _, r := range m.refusals {
		if refusedWith(got, r) {
			return r
		}
	}
	return refusal
}

// setWidth gives the number of columns of the subquery q of IN, of the tables of its FROM.
func setWidth(q *stmt.Select, tables []JoinTable) int {
	names := []stmt.Name{q.Alias}
	if q.Alias.Raw == "" {
		names[0] = q.Table
	}
	for _, j := range q.Joins {
		name := j.Alias
		if name.Raw == "" {
			name = j.Table
		}
		names = append(names, name)
	}
	all := 0
	for _, t := range tables {
		all += len(t.Columns)
	}
	if q.Columns == nil && q.Results == nil {
		return all
	}
	n := len(q.Columns)
	for _, c := range q.Results {
		switch {
		case !c.Star:
			n++
		case c.StarTable == (stmt.Name{}):
			n += all
		default:
			for i, name := range names {
				if c.StarTable.Fold() == name.Fold() {
					n += len(tables[i].Columns)
				}
			}
		}
	}
	return n
}

// set computes the subquery number i, from 0, of an IN, and puts its text in values. later are the numbers
// of the subqueries in an OR of WHERE and ON. An error of one in an OR comes with the first row that
// reaches it, and of another one before any row: it sets m.Failed.
func (m *JoinModel) set(i int, later map[int]bool, values []*string) error {
	s := &joinSet{text: "(null)", values: map[string]bool{}, lazy: later[i]}
	var inOr func(e stmt.Expression, or bool)
	inOr = func(e stmt.Expression, or bool) {
		if e.Kind == stmt.ExprIn && e.Subquery == i+1 {
			s.lazy = or
		}
		for _, o := range e.Operands {
			inOr(o, or || e.Kind == stmt.ExprOr)
		}
	}
	for _, h := range m.q.Having {
		inOr(h, false)
	}
	m.sets[i], values[i] = s, &s.text
	if m.limit == 0 {
		// The engine computes none.
		m.Unsure = true
		return nil
	}
	if m.planned == nil {
		return fmt.Errorf("the subquery %v of IN beside what this model adds to a join", i+1)
	}
	got, err := m.planned[i].setOutcome()
	if err != nil {
		return fmt.Errorf("the subquery %v of IN: %w", i+1, err)
	}
	if got.Err != "" {
		if !s.lazy {
			m.Failed = got.Err
			return nil
		}
		s.failed, s.text = got.Err, m.raiseText(got.Err, 0)
		return nil
	}
	var list []string
	for _, row := range got.Rows {
		v := literalSQL(row)
		list = append(list, v)
		if v == "null" {
			s.twice = s.twice || s.null
			s.null = true
			continue
		}
		s.twice = s.twice || s.values[v]
		s.values[v] = true
	}
	s.text = "(" + strings.Join(list, ", ") + ")"
	if len(list) == 0 {
		// SQLite does not compute the left side of IN of a list without an element.
		s.text = "(select 1 where 0)"
	}
	return nil
}

// inSet writes the condition e of HAVING, an IN of a subquery, for SQLite. The error of the
// subquery comes before that of the left side. SQLite tests a condition with a subquery on the groups, and
// one with a list alone on the rows, before it computes an aggregate, so the text has an aggregate.
func (m *JoinModel) inSet(e stmt.Expression) string {
	if m.wide {
		// No set is computed, and the text shows the statement alone.
		return "null"
	}
	s := m.sets[e.Subquery-1]
	if s.failed != "" {
		return s.text
	}
	return "(" + m.expression(e.Operands[0]) + " " + e.Operator.String() + " " + s.text + " or count(*) < 0)"
}

// setEvent puts in want what the event says of the values of the subqueries of IN, where the statement
// computed each, and adds them to the rows of the spool, which keeps them too.
func (m *JoinModel) setEvent(want map[string]string) {
	n, null, computed := 0, false, false
	for i, s := range m.sets {
		if q := m.q.Subqueries[i]; s != nil && s.lazy || q.Distinct || q.GroupBy != nil || q.OrderBy != nil {
			// A subquery that sorts keeps rows in the spool too.
			delete(want, "statement.spool_rows")
		}
		if s == nil {
			continue
		}
		if s.lazy {
			return
		}
		n, null, computed = n+len(s.values), null || s.null, true
	}
	switch {
	case !computed || m.limit == 0:
		want["statement.in.values"], want["statement.in.null"] = "", ""
	default:
		want["statement.in.values"], want["statement.in.null"] = fmt.Sprint(n), fmt.Sprint(null)
		if rows, ok := want["statement.spool_rows"]; ok && n > 0 {
			sorted, _ := strconv.Atoi(rows)
			want["statement.spool_rows"] = fmt.Sprint(sorted + n)
		}
	}
}

// setKinds counts what the select with an IN of a subquery, which SQLite answered with the outcome o,
// reached.
func (m *JoinModel) setKinds(o JoinOutcome, count func(string)) error {
	from := "one table"
	if !m.one {
		from = map[bool]string{true: "a left join", false: "an inner join"}[m.matches()]
	}
	count("in in a select of " + from)
	if HasOr(m.q) {
		count("in beside or")
	}
	if o.Err != "" {
		failure, _, _ := strings.Cut(o.Err, " in ")
		failure, _, _ = strings.Cut(failure, " (at ")
		count("in beside an error: " + failure)
		if len(o.Rows) > 0 {
			count("rows before the error of a select with in")
		}
		return nil
	}
	if m.limit == 0 {
		count("in under LIMIT 0")
		return nil
	}
	m.bodies(count)
	switch {
	case m.aggregated():
		count("in with an aggregate or GROUP BY")
	case m.Order != "" && len(o.Rows) > 1:
		count("in in " + m.Order + " order")
	}
	if m.limit > 0 && int64(len(o.Rows)) == m.limit {
		count("in with a LIMIT that ends it")
	}
	var having func(e stmt.Expression, or string)
	having = func(e stmt.Expression, or string) {
		if e.Kind == stmt.ExprIn && e.Subquery > 0 {
			count(setName(e.Operator) + " in HAVING" + or)
		}
		for _, o := range e.Operands {
			if e.Kind == stmt.ExprOr {
				or = " in an OR"
			}
			having(o, or)
		}
	}
	for _, h := range m.q.Having {
		having(h, "")
	}
	if len(m.tables) > 2 {
		// The questions below are those of one join.
		for c := range m.each() {
			for _, leaf := range Leaves([]stmt.Condition{c.Condition}) {
				if isIn(leaf) && leaf.Value.Subquery > 0 {
					count("in in " + m.place(c) + " of a join of three tables")
				}
			}
		}
		return nil
	}
	if m.Empty || m.limit >= 0 {
		// The questions below read rows that the statement does not.
		return nil
	}
	for c := range m.each() {
		if c.sides != nil {
			for _, leaf := range Leaves([]stmt.Condition{c.Condition}) {
				if isIn(leaf) && leaf.Value.Subquery > 0 {
					count(setName(leaf.Operator) + " in an OR of " + m.place(c))
				}
			}
			continue
		}
		if !isIn(c.Condition) || c.Value.Subquery == 0 {
			continue
		}
		name := setName(c.Operator)
		count(name + " in " + m.place(c))
		if c.constant() {
			count(name + " of a value that is " + c.outcome)
			continue
		}
		if err := m.setRows(c, name, count); err != nil {
			return err
		}
	}
	return nil
}

func setName(op stmt.Operator) string {
	return map[bool]string{true: "NOT IN", false: "IN"}[op == stmt.OpNotIn]
}

// setRows counts what the rows gave the condition c, an IN of a subquery called name.
func (m *JoinModel) setRows(c *joinCondition, name string, count func(string)) error {
	s := m.sets[c.Value.Subquery-1]
	what := " beside values"
	switch {
	case s.empty():
		what = " beside no value"
	case s.null:
		what = " beside a NULL"
	}
	at := strings.LastIndex(c.text, " "+c.Operator.String()+" "+s.text)
	left := c.text[:at]
	others := m.rejects(c)
	if others {
		count("row that " + name + what + " leaves out")
	}
	for _, q := range []struct{ kind, test string }{
		{"row that " + name + what + " lets through", "1"},
		{"NULL that " + name + what + " lets through", left + " is null"},
	} {
		ok, err := m.passes(c, q.test)
		if err != nil {
			return err
		}
		if ok {
			count(q.kind)
		}
	}
	return nil
}

// bodies counts the forms of the subqueries of IN, and what they gave.
func (m *JoinModel) bodies(count func(string)) {
	for i, s := range m.sets {
		if s == nil {
			continue
		}
		q := m.q.Subqueries[i]
		switch {
		case s.failed != "":
			count("subquery that fails in an OR that no row reaches")
			continue
		case s.empty():
			count("subquery without a row")
		case len(s.values) == 0:
			count("subquery of NULL alone")
		case s.null:
			count("subquery with a NULL")
		}
		if s.twice {
			count("subquery with a value twice")
		}
		form := "a plain subquery"
		switch {
		case q.Distinct:
			form = "a subquery with DISTINCT"
		case len(q.Joins) > 1:
			form = "a subquery of a join of three tables"
		case q.Joins != nil && q.Joins[0].Left:
			form = "a subquery of a left join"
		case q.Joins != nil:
			form = "a subquery of an inner join"
		case q.GroupBy != nil:
			form = "a subquery with GROUP BY"
		case q.HasAggregate():
			form = "a subquery with an aggregate"
		case q.Limited():
			form = "a subquery with ORDER BY and LIMIT"
		case q.OrderBy != nil:
			form = "a subquery with ORDER BY alone"
		}
		count(form)
		if asciiFold(q.Table.Value) == asciiFold(m.q.Table.Value) {
			count("subquery of the table of the statement")
		}
	}
}

// HasSetInOr reports whether the select s has IN of a subquery in an OR of its WHERE, its ON, or its HAVING.
func HasSetInOr(s *stmt.Select) bool {
	for _, c := range slices.Concat(s.Where, s.On()) {
		if c.Sides != nil && slices.ContainsFunc(Leaves([]stmt.Condition{c}), func(c stmt.Condition) bool { return isIn(c) && c.Value.Subquery > 0 }) {
			return true
		}
	}
	var in func(e stmt.Expression, or bool) bool
	in = func(e stmt.Expression, or bool) bool {
		return or && e.Kind == stmt.ExprIn && e.Subquery > 0 || slices.ContainsFunc(e.Operands, func(o stmt.Expression) bool { return in(o, or || e.Kind == stmt.ExprOr) })
	}
	return slices.ContainsFunc(s.Having, func(e stmt.Expression) bool { return in(e, false) })
}
