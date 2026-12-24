package stmttest

import (
	"encoding/hex"
	"errors"
	"fmt"
	"iter"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// The model of a correlated subquery is a table of what it gives: [JoinModel] models the subquery as a
// statement of its own, with an argument in place of each column of the statement around it, once for each
// combination of values that those columns have in their tables. It writes the subquery as a CASE that finds
// the values of the row, so that SQLite never runs one that is correlated, and an error of the subquery comes with
// the first row that reaches it.

// joinLateral is a correlated subquery.
type joinLateral struct {
	// names are the columns of the statement that the subquery names, in the order of their parameters after
	// those of the statement.
	names []joinColumn
	// query is the subquery with those parameters, of the tables.
	query  *stmt.Select
	tables []JoinTable
	exists bool
	// offset of the subquery in the text.
	offset int
	// cases are what it gives for each combination of values.
	cases []lateralCase
}

// lateralCase is what a correlated subquery gives for the rows of the statement that meet when.
type lateralCase struct {
	when string
	// text of the value, or of the list of the values for IN.
	text string
	// err is the error of the subquery, or "".
	err string
	// null, empty, and several say of the values that one is NULL, that there is none, and that there are two or
	// more.
	null, empty, several bool
}

// The starts of the refusals of a correlated subquery.
const (
	refusedLateralAlias    = "alias of the select list in a subquery; write the column or the expression that it names in its place"
	refusedLateralOrder    = "column outside a subquery in its ORDER BY; leave it out, as it orders nothing"
	refusedLateralGroup    = "column outside a subquery in its GROUP BY; leave it out, or write HAVING count(*) > 0 in place of a GROUP BY of nothing else"
	refusedLateralDistinct = "DISTINCT of a column outside a subquery; leave DISTINCT out, and write ORDER BY with the primary key of the table of the subquery and LIMIT 1"
	refusedLateralHaving   = "correlated subquery in HAVING; write the SELECT with its GROUP BY, without this condition, as a subquery in FROM"
	refusedLateralGrouped  = "correlated subquery in the select list beside an aggregate or a GROUP BY; write the SELECT without it as a subquery in FROM"
	refusedLateralSet      = "correlated subquery in SET that reads the table of the update; select the primary keys and the values first, and write SET c = CASE k WHEN ? THEN ? ... END WHERE k IN (?, ...)"
	refusedLateralUnique   = "correlated subquery in the select list of a SELECT DISTINCT; write the SELECT without DISTINCT as a subquery in FROM"
)

// lateral gives the subquery number i, from 0, of the tables, if it names a column of the statement, or nil.
// It adds a refusal of how it does.
func (m *JoinModel) lateral(i int, tables []JoinTable) *joinLateral {
	q := &m.q.Subqueries[i]
	inner := newJoinModel(q, tables)
	own, outer := map[string]bool{}, map[string]bool{}
	for _, r := range q.Results {
		if r.Alias.Raw != "" {
			own[r.Alias.Fold()] = true
		}
	}
	for _, r := range m.q.Results {
		if r.Alias.Raw != "" {
			outer[r.Alias.Fold()] = true
		}
	}
	l := &joinLateral{tables: tables}
	// number of the parameter in place of the name n, or 0.
	number := func(n stmt.Name) int {
		if inner.knows(n) || own[n.Fold()] {
			return 0
		}
		side, position, err := m.resolve(n)
		if err != nil {
			if outer[n.Fold()] {
				m.refusals = append(m.refusals, refusedLateralAlias)
			}
			return 0
		}
		at := slices.Index(l.names, joinColumn{side, position})
		if at < 0 {
			at = len(l.names)
			l.names = append(l.names, joinColumn{side, position})
		}
		return len(m.args) + at + 1
	}
	refused := func(n stmt.Name, refusal string) {
		if n.Raw != "" && !own[n.Fold()] && !inner.knows(n) {
			m.refusals = append(m.refusals, refusal)
		}
	}
	if q.Distinct && len(q.Columns) == 1 && !q.Set {
		refused(q.Columns[0], refusedLateralDistinct)
	}
	for _, o := range q.OrderBy {
		if o.Result == 0 && o.Position == 0 {
			refused(o.Name, refusedLateralOrder)
		}
	}
	for _, g := range q.GroupBy {
		if g.Kind == stmt.ExprColumn {
			refused(g.Column, refusedLateralGroup)
		}
	}
	l.query = q.WithArguments(number)
	if len(l.names) == 0 {
		return nil
	}
	return l
}

// knows reports whether a table of the select has a column of the name n.
func (m *JoinModel) knows(n stmt.Name) bool {
	for i, t := range m.tables {
		if (n.Qualifier == "" || asciiFold(n.Qualifier) == m.names[i]) && ColumnOf(t.Columns, stmt.Name{Value: n.Value}) >= 0 {
			return true
		}
	}
	return false
}

// planLaterals finds the correlated subqueries and their refusals, which come whatever the rows are.
func (m *JoinModel) planLaterals() error {
	m.laterals, m.used = make([]*joinLateral, len(m.q.Subqueries)), make([]bool, len(m.q.Subqueries))
	terms := slices.Collect(eachTerm(m.q))
	for _, t := range terms {
		m.used[t.subquery-1] = true
	}
	if m.tables[0].Others == nil {
		return nil
	}
	for i := range m.q.Subqueries {
		q := &m.q.Subqueries[i]
		if q.Table.Raw == "" || !m.used[i] {
			continue
		}
		tables := []JoinTable{m.tables[0].Others(q.Table)}
		for _, j := range q.Joins {
			tables = append(tables, m.tables[0].Others(j.Table))
		}
		if m.laterals[i] = m.lateral(i, tables); m.laterals[i] == nil {
			continue
		}
		m.correlated = true
	}
	if !m.correlated {
		return nil
	}
	for _, t := range terms {
		if l := m.laterals[t.subquery-1]; l != nil {
			l.offset, l.exists = t.offset, t.exists
		}
	}
	for _, r := range m.q.Results {
		if m.lateralOf(r.Value) == nil {
			continue
		}
		switch {
		case m.aggregated():
			m.refusals = append(m.refusals, refusedLateralGrouped)
		case m.q.Distinct:
			m.refusals = append(m.refusals, refusedLateralUnique)
		}
	}
	for _, t := range terms {
		if t.having && m.laterals[t.subquery-1] != nil {
			m.refusals = append(m.refusals, refusedLateralHaving)
		}
	}
	if m.refusals != nil {
		return nil
	}
	for i, l := range m.laterals {
		if l == nil {
			continue
		}
		var values []any
		for _, n := range l.names {
			values = append(values, placeholder(m.tables[n.side].Columns[n.position]))
		}
		plan, err := m.planLateral(l, values)
		if err != nil {
			return fmt.Errorf("the subquery %v: %w", i+1, err)
		}
		if refusal := plan.Refusal(); refusal != "" {
			m.refusals = append(m.refusals, refusal)
		}
	}
	return nil
}

// subqueryTerm is where a select has the subquery of a number.
type subqueryTerm struct {
	subquery, offset int
	exists, having   bool
}

// eachTerm gives the terms of q that are a subquery.
func eachTerm(q *stmt.Select) iter.Seq[subqueryTerm] {
	return func(yield func(subqueryTerm) bool) {
		more := true
		give := func(t subqueryTerm) {
			if t.subquery > 0 && more {
				more = yield(t)
			}
		}
		var within func(e stmt.Expression, having bool)
		within = func(e stmt.Expression, having bool) {
			give(subqueryTerm{subquery: e.Subquery, offset: e.Span.Start, exists: e.Kind == stmt.ExprExists, having: having})
			for _, o := range e.Operands {
				within(o, having)
			}
		}
		for _, r := range q.Results {
			give(subqueryTerm{subquery: r.Value.Subquery, offset: r.Value.Span.Start})
			within(r.Value.Expression, false)
		}
		for _, c := range Leaves(slices.Concat(q.Where, q.On())) {
			for _, t := range []stmt.Term{c.Tested, c.Value} {
				give(subqueryTerm{subquery: t.Subquery, offset: t.Span.Start, exists: c.Operator == stmt.OpExists})
			}
		}
		for _, h := range q.Having {
			within(h, true)
		}
	}
}

// planLateral models the subquery l for the values of its names.
func (m *JoinModel) planLateral(l *joinLateral, values []any) (setModel, error) {
	q := new(*l.query)
	if l.exists && !q.HasAggregate() && q.GroupBy == nil {
		// SQLite computes no result column of EXISTS, and s4ql neither.
		q.Distinct, q.Columns = false, nil
		q.Results = []stmt.ResultColumn{{Value: LiteralTerm(int64(1))}}
	}
	q = Named(q, ColumnsOf(l.tables)...)
	if !q.Limited() {
		// The order decides nothing.
		q = new(*q)
		q.OrderBy = nil
	}
	args := append(slices.Clip(m.args), values...)
	forced := m.path
	if forced != nil && !forced.Full && !slices.ContainsFunc(l.tables[0].Indexes, func(ix TableIndex) bool { return ix.Name == forced.Index }) {
		forced = nil
	}
	if q.Distinct {
		return PlanDistinct(q, args, l.tables, forced, m.query)
	}
	return PlanJoin(q, args, l.tables, forced, m.query)
}

// computeLateral computes what the subquery number i, from 0, gives for each combination of the values of its
// names, and puts the text of one that is a value in values.
func (m *JoinModel) computeLateral(i int, values []*string) error {
	l := m.laterals[i]
	if m.limit == 0 {
		// The engine reads no row.
		values[i] = new("null")
		return nil
	}
	combinations, err := m.combinations(l)
	if err != nil {
		return err
	}
	if len(combinations) == 0 {
		// No row has a value.
		values[i] = new("null")
		return nil
	}
	last := 0
	for _, n := range l.names {
		last = max(last, n.side)
	}
	text := "(case"
	for _, combination := range combinations {
		var args []any
		var when []string
		for k, v := range combination {
			a, err := parseLiteral(v)
			if err != nil {
				return fmt.Errorf("a column outside a subquery that has the value %v", v)
			}
			args = append(args, a)
			when = append(when, m.column(l.names[k].side, l.names[k].position)+" is "+v)
		}
		plan, err := m.planLateral(l, args)
		if err != nil {
			return err
		}
		got, err := plan.setOutcome()
		if err != nil {
			return err
		}
		c := lateralCase{when: strings.Join(when, " and "), err: got.Err, empty: len(got.Rows) == 0, several: len(got.Rows) > 1}
		c.null = slices.Contains(got.Rows, "null")
		switch {
		case m.q.Subqueries[i].Set:
			var list []string
			for _, row := range got.Rows {
				list = append(list, literalSQL(row))
			}
			c.text = "(" + strings.Join(list, ", ") + ")"
			if c.empty {
				c.text = "(select 1 where 0)"
			}
		case l.exists:
			// The first row decides.
			c.text = map[bool]string{true: "0", false: "1"}[c.empty]
			if !c.empty {
				c.err = ""
			}
		case c.several:
			c.err = fmt.Sprintf("%v (at offset %v)", JoinTwoRows, l.offset)
		case c.empty:
			c.text = "null"
		default:
			c.text = literalSQL(got.Rows[0])
			if _, err := parseLiteral(c.text); err != nil {
				return fmt.Errorf("a subquery that gives %v", got.Rows[0])
			}
		}
		if c.err != "" {
			c.text = m.raiseText(c.err, last)
		}
		l.cases = append(l.cases, c)
		text += " when " + c.when + " then " + c.text
	}
	values[i] = new(text + " end)")
	return nil
}

// sortedBefore gives the outcome of a select of one table that sorts and fails: the engine computes a subquery of the
// select list that no term of ORDER BY names when it gives the row, after the sort, and SQLite before it.
func (m *JoinModel) sortedBefore(drawn []bool) (JoinOutcome, error) {
	soft := *m
	soft.soft = true
	got, err := soft.Outcome(drawn)
	if err != nil || got.Err != "" {
		return got, err
	}
	for i, row := range got.Rows {
		if raised := raisedPattern.FindString(row); raised != "" {
			// The first of the row, of which the pattern finds the longest.
			raised, _, _ = strings.Cut(raised, " here")
			return JoinOutcome{Rows: got.Rows[:i], Err: strings.TrimPrefix(raised, "s4ql raises ")}, nil
		}
	}
	return got, nil
}

// combinations gives the values that the names of l can have in one row of the statement, as SQL writes them:
// each combination of the rows of their tables, and NULL for a table of a join without a row.
func (m *JoinModel) combinations(l *joinLateral) ([][]string, error) {
	all := [][]string{make([]string, len(l.names))}
	for side, t := range m.tables {
		var columns []string
		var at []int
		for k, n := range l.names {
			if n.side == side {
				columns, at = append(columns, "hex(quote("+Quote(t.Columns[n.position].Name)+"))"), append(at, k)
			}
		}
		if columns == nil {
			continue
		}
		table := m.q.Table
		if side > 0 {
			table = m.loops[side-1].Table
		}
		rows, err := m.query("select distinct "+strings.Join(columns, ", ")+" from "+Quote(table.Value), nil)
		if err != nil {
			return nil, err
		}
		var next [][]string
		add := func(vs []string) {
			for _, c := range all {
				c = slices.Clone(c)
				for i, k := range at {
					c[k] = vs[i]
				}
				next = append(next, c)
			}
		}
		none := make([]string, len(at))
		for i := range none {
			none[i] = "null"
		}
		seen := false
		for _, row := range rows {
			// Hexadecimal digits have no comma and no quote.
			vs := strings.Split(row, ",")
			for i, v := range vs {
				text, err := hex.DecodeString(strings.Trim(v, `"'`))
				if err != nil {
					return nil, err
				}
				if vs[i] = string(text); vs[i] == "NULL" {
					vs[i] = "null"
				}
			}
			seen = seen || slices.Equal(vs, none)
			add(vs)
		}
		if side > 0 && !seen {
			add(none)
		}
		if all = next; len(all) > 400 {
			return nil, errors.New("a correlated subquery with too many combinations of values")
		}
	}
	return all, nil
}

// lateralIn writes IN or NOT IN of the subquery l for SQLite, whose left side is left. An error of the
// subquery comes before that of the left side.
func (m *JoinModel) lateralIn(l *joinLateral, left string, op stmt.Operator) string {
	if m.limit == 0 || len(l.cases) == 0 {
		return "null"
	}
	text := "(case"
	for _, c := range l.cases {
		then := c.text
		if c.err == "" {
			then = left + " " + op.String() + " " + c.text
		}
		text += " when " + c.when + " then " + then
	}
	return text + " end)"
}

// lateralOf gives the correlated subquery of the term t, or nil.
func (m *JoinModel) lateralOf(t stmt.Term) *joinLateral {
	return m.lateralAt(subqueryOf(t) - 1)
}

// lateralAt gives the subquery number i, from 0, if it is a correlated one, or nil.
func (m *JoinModel) lateralAt(i int) *joinLateral {
	if i < 0 || m.laterals == nil {
		return nil
	}
	return m.laterals[i]
}

// has reports whether the select has the subquery number i, from 0, and not only the write whose rows it reads.
func (m *JoinModel) has(i int) bool { return m.used == nil || m.used[i] }

// subqueryOf gives the number of the subquery that the term t is, scalar or of EXISTS, or 0.
func subqueryOf(t stmt.Term) int {
	if k := t.Expression.Kind; k == stmt.ExprSubquery || k == stmt.ExprExists {
		return t.Expression.Subquery
	}
	return t.Subquery
}

// ofLateral reports whether a value of the condition c is a correlated subquery.
func (m *JoinModel) ofLateral(c stmt.Condition) bool {
	return m.lateralOf(c.Tested) != nil || m.lateralOf(c.Value) != nil
}

// lateralEvent puts in want what the event says of the correlated subqueries of a select that read all its rows
// without an error: how often they ran, where the model can tell it. Their spools count as the most that one
// run held.
func (m *JoinModel) lateralEvent(want map[string]string) error {
	if !m.correlated {
		return nil
	}
	for i, l := range m.laterals {
		if q := m.q.Subqueries[i]; l != nil && (q.Set || q.Distinct || q.HasAggregate() || q.GroupBy != nil || q.OrderBy != nil) {
			delete(want, "statement.spool_rows")
		}
	}
	if !m.one || m.limit >= 0 || m.Unsure || m.Empty {
		return nil
	}
	runs, before, listed := int64(0), []string(nil), 0
	for _, r := range m.q.Results {
		if m.lateralOf(r.Value) != nil {
			listed++
		}
	}
	for c := range m.each() {
		if c.sides != nil && slices.ContainsFunc(Leaves([]stmt.Condition{c.Condition}), m.ofLateral) {
			// The sides before the subquery decide.
			return nil
		}
		for i, t := range []stmt.Term{c.Tested, c.Value} {
			if m.lateralOf(t) != nil {
				reach := before
				if c.first != "" && (i == 1 || subqueryOf(c.Value) == 0) {
					reach = append(slices.Clone(before), "("+c.first+") is not null")
				}
				n, err := m.numberOf(1, "count(*)", nil, reach)
				if err != nil {
					return err
				}
				runs += n
			}
		}
		before = append(before, c.text)
	}
	if listed > 0 {
		n, err := m.numberOf(1, "count(*)", nil, before)
		if err != nil {
			return err
		}
		runs += int64(listed) * n
	}
	want["statement.subqueries.runs"] = fmt.Sprint(runs)
	return nil
}

// lateralKinds counts what the select with a correlated subquery, which SQLite answered with the outcome o,
// reached.
func (m *JoinModel) lateralKinds(o JoinOutcome, count func(string)) error {
	from := "one table"
	switch {
	case len(m.tables) > 2:
		from = "a join of three tables"
	case !m.one:
		from = map[bool]string{true: "a left join", false: "an inner join"}[m.matches()]
	}
	count("select of " + from)
	if o.Err != "" {
		failure, _, _ := strings.Cut(o.Err, " in ")
		failure, _, _ = strings.Cut(failure, " (at ")
		count("beside an error: " + failure)
		if len(o.Rows) > 0 {
			count("rows before an error")
		}
		return nil
	}
	if m.limit == 0 {
		count("under LIMIT 0")
		return nil
	}
	for c := range m.each() {
		for _, leaf := range Leaves([]stmt.Condition{c.Condition}) {
			if !m.ofLateral(leaf) {
				continue
			}
			name := "scalar subquery"
			switch {
			case leaf.Operator == stmt.OpExists:
				name = map[bool]string{true: "NOT EXISTS", false: "EXISTS"}[leaf.Not]
			case isIn(leaf) && m.lateralOf(leaf.Value) != nil:
				name = setName(leaf.Operator)
			}
			at := " in "
			if c.sides != nil {
				at = " in an OR of "
			}
			count(name + at + m.place(c))
		}
		if c.sides == nil && m.ofLateral(c.Condition) && m.limit < 0 && !m.Empty && len(m.tables) < 3 && m.rejects(c) {
			count("row that a correlated subquery leaves out")
		}
	}
	for _, r := range m.q.Results {
		if m.lateralOf(r.Value) != nil {
			count("scalar subquery in the select list")
		}
	}
	for _, b := range m.q.OrderBy {
		if b.Result > 0 && m.lateralOf(m.q.Results[b.Result-1].Value) != nil && len(o.Rows) > 1 {
			count("order by the value of a correlated subquery")
		}
	}
	m.lateralForms(count)
	return nil
}

// lateralForms counts the forms of the correlated subqueries, and what they give for the values of their names.
func (m *JoinModel) lateralForms(count func(string)) {
	for i, l := range m.laterals {
		if l == nil {
			continue
		}
		q := m.q.Subqueries[i]
		form := "plain"
		switch {
		case len(q.Joins) > 0:
			form = "of a join"
		case q.Distinct:
			form = "with DISTINCT"
		case q.GroupBy != nil:
			form = "with GROUP BY"
		case q.HasAggregate():
			form = "with an aggregate"
		case q.Limited():
			form = "with ORDER BY and LIMIT"
		}
		count("subquery " + form)
		if asciiFold(q.Table.Value) == asciiFold(m.q.Table.Value) {
			count("subquery of the table of the statement")
		}
		if len(l.names) > 1 {
			count("subquery that names two columns")
		}
		if slices.ContainsFunc(l.names, func(n joinColumn) bool { return n.side != l.names[0].side }) {
			count("subquery that names columns of two tables")
		}
		nothing, null, differs := false, false, false
		for _, c := range l.cases {
			nothing, null = nothing || c.empty, null || c.null
			differs = differs || c.text != l.cases[0].text
			if strings.HasSuffix(c.when, " is null") && c.err == "" {
				count("subquery for a NULL of the statement")
			}
		}
		if nothing {
			count("subquery without a row for a row")
		}
		if null {
			count("subquery that gives a NULL")
		}
		if differs {
			count("subquery that differs from row to row")
		}
	}
}

// Lateral reports whether s has a form that runs with a correlated subquery, whether or not its own is one:
// a subquery as the value of a result column or of SET, or NOT EXISTS; or whether it is [Correlated]. table is
// as for that.
func Lateral(s stmt.Statement, table func(stmt.Name) []TableColumn) bool {
	var results []stmt.ResultColumn
	var set []stmt.Assignment
	var on []stmt.Condition
	switch s := s.(type) {
	case *stmt.Select:
		results, on = s.Results, s.On()
	case *stmt.Update:
		set = s.Set
	case *stmt.Delete:
	default:
		return false
	}
	where, _ := whereOf(s)
	return slices.ContainsFunc(results, func(r stmt.ResultColumn) bool { return r.Value.Expression.Kind == stmt.ExprSubquery }) ||
		slices.ContainsFunc(set, func(a stmt.Assignment) bool { return a.Value.Subquery > 0 }) ||
		slices.ContainsFunc(Leaves(slices.Concat(on, where)), func(c stmt.Condition) bool { return c.Not }) ||
		Correlated(s, table)
}

// namesOutside reports whether a subquery of s has a name that none of its tables has, as table gives them, and
// no alias of its own.
func namesOutside(s *stmt.Select, table func(stmt.Name) JoinTable) bool {
	return slices.ContainsFunc(s.Subqueries, func(q stmt.Select) bool {
		if q.Table.Raw == "" {
			return false
		}
		tables := []JoinTable{table(q.Table)}
		for _, j := range q.Joins {
			tables = append(tables, table(j.Table))
		}
		if slices.ContainsFunc(tables, func(t JoinTable) bool { return t.Columns == nil }) {
			return false
		}
		inner, outside := newJoinModel(&q, tables), false
		q.WithArguments(func(n stmt.Name) int {
			outside = outside || !inner.knows(n) && !slices.ContainsFunc(q.Results, func(r stmt.ResultColumn) bool { return r.Alias.Raw != "" && r.Alias.Fold() == n.Fold() })
			return 0
		})
		return outside
	})
}

// Correlated reports whether a subquery of the select, the update, or the delete s names a column of the
// statement, whose tables and those of its subqueries table gives. One of a table that table does not know
// names none.
func Correlated(s stmt.Statement, table func(stmt.Name) []TableColumn) bool {
	sel := &stmt.Select{}
	switch s := s.(type) {
	case *stmt.Select:
		sel = s
	case *stmt.Update:
		sel.Table, sel.Subqueries = s.Table, s.Subqueries
	case *stmt.Delete:
		sel.Table, sel.Subqueries = s.Table, s.Subqueries
	}
	if sel.Table.Raw == "" {
		return false
	}
	of := func(q *stmt.Select) *JoinModel {
		tables := []JoinTable{{Columns: table(q.Table)}}
		for _, j := range q.Joins {
			tables = append(tables, JoinTable{Columns: table(j.Table)})
		}
		return newJoinModel(q, tables)
	}
	outer := of(sel)
	return slices.ContainsFunc(sel.Subqueries, func(q stmt.Select) bool {
		if table(q.Table) == nil {
			return false
		}
		inner, correlated := of(&q), false
		q.WithArguments(func(n stmt.Name) int {
			correlated = correlated || !inner.knows(n) && outer.knows(n)
			return 0
		})
		return correlated
	})
}
